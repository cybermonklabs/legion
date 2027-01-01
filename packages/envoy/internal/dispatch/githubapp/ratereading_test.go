package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

type rateGitHub struct {
	mu            sync.Mutex
	app           string
	appStatus     int
	listings      int
	installed     []int64
	minted        int
	limitedPath   string
	secondaryPath string
	requests      []string
	reset         int64
	permissions   string
	granted       string
	mintStatus    int
}

func (g *rateGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/app":
		if g.appStatus != 0 {
			w.WriteHeader(g.appStatus)
		}
		_, _ = fmt.Fprint(w, g.app)
		return
	case r.URL.Path == "/app/installations":
		g.listings++
		var listed []string
		if r.URL.Query().Get("page") == "1" {
			for _, id := range g.installed {
				listed = append(listed, fmt.Sprintf(`{"id":%d,"app_slug":"example-app","account":{"login":"acme"}}`, id))
			}
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(listed, ",")+"]")
		return
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation":
		_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
		return
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		grant := g.granted
		if grant == "" {
			grant = `{"actions":"read","checks":"read","contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"read"}`
		}
		_, _ = fmt.Fprintf(w, `{"permissions":%s}`, grant)
		return
	case strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		g.minted++
		if g.mintStatus != 0 {
			w.WriteHeader(g.mintStatus)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
		w.WriteHeader(http.StatusCreated)
		permissions := ""
		if g.permissions != "" {
			permissions = `,"permissions":` + g.permissions
		}
		_, _ = fmt.Fprintf(w, `{"token":"ghs_rate_%s_%d","expires_at":%q%s}`, id, g.minted, time.Now().Add(time.Hour).UTC().Format(time.RFC3339), permissions)
		return
	}
	resource := githubrate.Core
	if r.URL.Path == "/graphql" {
		resource = githubrate.GraphQL
	}
	header := w.Header()
	header.Set("X-RateLimit-Resource", resource)
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset, 10))
	if r.URL.Path == g.limitedPath {
		header.Set("X-RateLimit-Used", "5000")
		header.Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		return
	}
	if r.URL.Path == g.secondaryPath {
		header.Set("X-RateLimit-Used", "10")
		header.Set("X-RateLimit-Remaining", "4990")
		githubtest.WriteSecondaryLimit(w, "90")
		return
	}
	header.Set("X-RateLimit-Used", "10")
	header.Set("X-RateLimit-Remaining", "4990")
	if r.URL.Path == "/graphql" {
		_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"example-app[bot]"}}}`)
		return
	}
	_, _ = fmt.Fprint(w, `{"state":"open"}`)
}

func startRateGitHub(t *testing.T, options ...Option) (*rateGitHub, *Client) {
	t.Helper()
	fake := &rateGitHub{app: `{"id":4242,"slug":"example-app"}`, installed: []int64{7}, reset: time.Now().Add(time.Hour).Unix()}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.serve})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.rate", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	return fake, client
}

func (g *rateGitHub) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

func (g *rateGitHub) answerPermissions(permissions string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.permissions = permissions
}

func (g *rateGitHub) answerGrant(granted string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.granted = granted
}

// A client built with a Counter counts each call made with a token it minted under the token's
// installation, by the counter GitHub's answer names and the caller kind the call's context
// carries, and one untagged as other. A call under the App's JWT and a call with a token the client
// did not mint are in neither of the installation's own counts: the Counter counts the first among
// the App's calls (Counter.AppJWT, the reading's app_jwt_own) and the second under installation
// none, and tells its recorder of both, as of every call, for the series on /metrics.
func TestARateCounterCountsAMintedTokensCallsUnderItsInstallationAndKind(t *testing.T) {
	counter := githubrate.NewCounter()
	_, client := startRateGitHub(t, WithRateCounter(counter))
	ctx := context.Background()
	token, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	for range 2 {
		if _, status, _, err := client.Read(githubrate.WithCaller(ctx, "api"), token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
			t.Fatalf("read as the API: status %d, %v", status, err)
		}
	}
	if _, status, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
		t.Fatalf("query with no caller: status %d, %v", status, err)
	}
	if _, err := client.ReadInstallations(githubrate.WithCaller(ctx, "api")); err != nil {
		t.Fatalf("list the installations under the App's JWT: %v", err)
	}
	if _, _, _, err := client.Read(githubrate.WithCaller(ctx, "api"), "ghs_not_minted_here", "/repos/acme/web/pulls/1"); err != nil {
		t.Fatalf("read with a token the client did not mint: %v", err)
	}
	core, graphql, _, _ := client.OwnCalls(7)
	if fmt.Sprint(core) != "map[api:2]" || fmt.Sprint(graphql) != "map[UNKNOWN:1]" {
		t.Errorf("installation 7's own calls are core %v and GraphQL %v, want map[api:2] and map[UNKNOWN:1]", core, graphql)
	}
	if core, graphql := counter.Own("7"); fmt.Sprint(core) != "map[api:2]" || fmt.Sprint(graphql) != "map[UNKNOWN:1]" {
		t.Errorf("the Counter holds core %v and GraphQL %v for installation 7, want what OwnCalls answers", core, graphql)
	}
}

func TestLocalMintRefusalKeepsTheRepositoryInstallation(t *testing.T) {
	t.Parallel()
	const lookup, mint = "GET /repos/acme/web/installation", "POST /app/installations/7/access_tokens"
	ctx := t.Context()
	fake, client := startRateGitHub(t)
	if _, err := client.RepositoryToken(ctx, "acme", "web"); err != nil {
		t.Fatal(err)
	}
	expire := func() {
		client.mu.Lock()
		aged := client.tokens[7]
		aged.expires = client.now()
		client.tokens[7] = aged
		client.mu.Unlock()
	}
	expire()
	sent := len(fake.sent())
	spent := errors.New("local catch-up allowance spent")
	denied := WithRESTRequestPermit(ctx, func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
		return nil, nil, spent
	})
	if _, err := client.RepositoryToken(denied, "acme", "web"); !errors.Is(err, spent) {
		t.Fatalf("local refusal: got %v, want %v", err, spent)
	}
	if got := fake.sent()[sent:]; len(got) != 0 {
		t.Fatalf("the local refusal sent %q, want nothing", got)
	}
	if _, err := client.RepositoryToken(ctx, "acme", "web"); err != nil {
		t.Fatal(err)
	}
	if got := fake.sent()[sent:]; len(got) != 1 || got[0] != mint {
		t.Fatalf("after a local refusal GitHub got %q, want just the mint", got)
	}

	expire()
	fake.mu.Lock()
	fake.mintStatus = http.StatusNotFound
	fake.mu.Unlock()
	if _, err := client.RepositoryToken(ctx, "acme", "web"); err == nil {
		t.Fatal("GitHub's mint refusal was hidden")
	}
	fake.mu.Lock()
	fake.mintStatus = 0
	fake.mu.Unlock()
	sent = len(fake.sent())
	if _, err := client.RepositoryToken(ctx, "acme", "web"); err != nil {
		t.Fatal(err)
	}
	if got := fake.sent()[sent:]; len(got) != 2 || got[0] != lookup || got[1] != mint {
		t.Fatalf("after GitHub refused the mint it got %q, want the lookup and mint", got)
	}
}

func TestRefusedRESTPermitRecordsNoGitHubRequest(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	fake, client := startRateGitHub(t, WithRateCounter(counter))
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		resource string
		read     func(context.Context) (int, error)
	}{
		{githubrate.Core, func(ctx context.Context) (int, error) {
			_, status, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1")
			return status, err
		}},
		{githubrate.GraphQL, func(ctx context.Context) (int, error) {
			_, status, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
			return status, err
		}},
	} {
		t.Run(row.resource, func(t *testing.T) {
			var calls []githubrate.Call
			counter.SetRecorder(func(call githubrate.Call) { calls = append(calls, call) })
			sentBefore := len(fake.sent())
			ctx, attempt := githubreads.Begin(githubreads.WithBudget(t.Context(), 1), githubreads.CIReconcile)
			spent := errors.New("the local allowance is spent")
			for _, ends := range []bool{false, true} {
				asked, end := context.WithCancel(ctx)
				defer end()
				denied := WithRESTRequestPermit(asked, func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
					if ends {
						end()
					}
					return nil, nil, spent
				})
				if _, err := row.read(denied); !errors.Is(err, spent) {
					t.Fatalf("the refused read, its context ended by the permit: %v, returned %v, want the permit refusal", ends, err)
				}
			}
			if got := len(fake.sent()); got != sentBefore {
				t.Fatalf("the refused read sent %d requests, want none", got-sentBefore)
			}
			if len(calls) != 0 {
				t.Fatalf("the refused read recorded %d GitHub request metric events, want none", len(calls))
			}
			if sent, failed, _ := attempt.Outcome(); sent || failed {
				t.Fatalf("the refused read marked a GitHub attempt: sent=%v failed=%v", sent, failed)
			}
			if left, _ := githubreads.Remaining(ctx); left != 1 {
				t.Fatalf("the refused read spent its budget: %d of 1 left", left)
			}
			allowed := WithRESTRequestPermit(t.Context(), func(_ context.Context, _ RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
				return func(bool) {}, nil, held()
			})
			if status, err := row.read(allowed); err != nil || status != http.StatusOK {
				t.Fatalf("the allowed read returned status %d, %v", status, err)
			}
			if len(calls) != 1 || calls[0].Installation != "7" || calls[0].Resource != row.resource || calls[0].Duration <= 0 {
				t.Fatalf("the allowed read's recorder events were %v; want one timed %s request", calls, row.resource)
			}
		})
	}
}

func TestSharedTransportStopsCanceledPermitBeforeAttempt(t *testing.T) {
	for _, useGraphQL := range []bool{false, true} {
		method, path := http.MethodGet, "/repos/acme/widgets/pulls/1"
		response := `{"state":"open"}`
		if useGraphQL {
			method, path = http.MethodPost, "/graphql"
			response = `{"data":{"viewer":{"login":"fixture"}}}`
		}
		t.Run(method, func(t *testing.T) {
			attempts := 0
			client, err := NewRepositoryReader("https://fixture.invalid", func(context.Context, string, string) (string, int64, time.Time, error) {
				return "fixture-token", 7, time.Now().Add(time.Hour), nil
			}, WithHTTPClient(&http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				attempts++
				if request.Method != method || request.URL.Path != path {
					t.Errorf("request %s %s, want %s %s", request.Method, request.URL.Path, method, path)
				}
				if request.Body != nil {
					defer request.Body.Close()
				}
				if err := request.Context().Err(); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}, nil
			})}))
			if err != nil {
				t.Fatal(err)
			}
			read := func(ctx context.Context) (int, error) {
				if useGraphQL {
					_, status, _, err := client.GraphQL(ctx, "fixture-token", "query { viewer { login } }", nil)
					return status, err
				}
				_, status, _, err := client.Read(ctx, "fixture-token", path)
				return status, err
			}
			live := WithRESTRequestPermit(t.Context(), func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
				return func(bool) {}, nil, nil
			})
			if status, err := read(live); err != nil || status != http.StatusOK || attempts != 1 {
				t.Fatalf("live control returned status=%d err=%v attempts=%d, want 200 and one attempt", status, err, attempts)
			}
			budget := githubreads.WithBudget(t.Context(), 1)
			canceled, cancel := context.WithCancel(budget)
			defer cancel()
			permitted := WithRESTRequestPermit(canceled, func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
				cancel()
				return func(bool) {}, nil, nil
			})
			status, err := read(permitted)
			if status != 0 || !errors.Is(err, context.Canceled) {
				t.Errorf("canceled request status=%d err=%v, want status 0 and context.Canceled", status, err)
			}
			if attempts != 1 {
				t.Errorf("canceled request entered the underlying transport %d times, want zero", attempts-1)
			}
			if !useGraphQL {
				if status, err := read(budget); err != nil || status != http.StatusOK {
					t.Errorf("live REST follow-up could not spend its reserved request: status=%d err=%v", status, err)
				}
			}
		})
	}
}

// A hold recorded while a request waits for its permit refuses that request: the permit checks
// the recorded holds last, once the request's turn has come, just before the request goes out, for
// a REST read and for a GraphQL query alike. The permit records the installation's hold, as
// another process that met GitHub's limit would while this request waited its turn; the request
// answers the held limit and sends nothing. The controls: a transport that checked a REST read's
// holds only before the permit sends the read, and a GraphQL query that gave the permit no check
// of its holds sends the query.
func TestAHoldRecordedWhileThePermitWaitsRefusesTheRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		scope string
		send  func(ctx context.Context, client *Client, token string) error
	}{
		{name: "REST", scope: InstallationScope(7), send: func(ctx context.Context, client *Client, token string) error {
			_, _, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1")
			return err
		}},
		{name: "GraphQL", scope: graphQLScope(InstallationScope(7)), send: func(ctx context.Context, client *Client, token string) error {
			_, _, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			limits := &holdingLimits{}
			fake, client := startRateGitHub(t, WithLimits(limits))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			sentBefore := len(fake.sent())
			ctx := WithRESTRequestPermit(t.Context(), func(_ context.Context, _ RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
				limits.held = row.scope
				return func(bool) {}, nil, held()
			})
			err = row.send(ctx, client, token)
			if limited, ok := AsRateLimit(err); !ok || !limited.Held {
				t.Fatalf("the request under a hold recorded during its permit returned %v, want the held limit", err)
			}
			if got := len(fake.sent()); got != sentBefore {
				t.Errorf("the held request sent %d requests, want none", got-sentBefore)
			}
		})
	}
}

// The transport tells the permit the installation whose token signs each attempt and the rate
// budget the attempt draws on, the REST core window for a REST read and the GraphQL window for a
// query, reads no shared hold after the permit returns, and ends the attempt after the Counter counted
// its answer. The controls: a transport that named the core budget for every attempt names it for the
// query; one that read the shared holds after the permit returned reads one after it; and one that ended
// the attempt when the permit admitted it ends it before its answer was counted.
func TestThePermitIsToldTheBudgetAndTheAttemptEndsAfterItsAnswerIsCounted(t *testing.T) {
	t.Parallel()
	read := func(ctx context.Context, client *Client, token string) error {
		_, _, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1")
		return err
	}
	query := func(ctx context.Context, client *Client, token string) error {
		_, _, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
		return err
	}
	for _, row := range []struct {
		name     string
		resource string
		send     func(ctx context.Context, client *Client, token string) error
	}{
		{name: "REST", resource: githubrate.Core, send: read},
		{name: "GraphQL", resource: githubrate.GraphQL, send: query},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counter := githubrate.NewCounter()
			limits := &countingLimits{holdingLimits: &holdingLimits{}}
			_, client := startRateGitHub(t, WithRateCounter(counter), WithLimits(limits))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var counted int
			counter.SetRecorder(func(githubrate.Call) {
				mu.Lock()
				counted++
				mu.Unlock()
			})
			var attempts []RequestAttempt
			var readsAtAdmission, ends int
			endedAfter, sent := -1, false
			ctx := WithRESTRequestPermit(githubrate.WithCaller(t.Context(), "test"), func(_ context.Context, attempt RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
				attempts = append(attempts, attempt)
				if err := held(); err != nil {
					return nil, nil, err
				}
				readsAtAdmission = int(limits.reads.Load())
				return func(went bool) {
					mu.Lock()
					ends, endedAfter, sent = ends+1, counted, went
					mu.Unlock()
				}, nil, nil
			})
			if err := row.send(ctx, client, token); err != nil {
				t.Fatal(err)
			}
			if want := (RequestAttempt{Installation: 7, Resource: row.resource}); !slices.Equal(attempts, []RequestAttempt{want}) {
				t.Errorf("the permit was asked for %v, want one attempt %v", attempts, want)
			}
			if after := int(limits.reads.Load()); after != readsAtAdmission {
				t.Errorf("the transport read the holds %d times after the permit returned, want none", after-readsAtAdmission)
			}
			mu.Lock()
			defer mu.Unlock()
			if ends != 1 || endedAfter != 1 || !sent {
				t.Errorf("the attempt ended %d times, the last after %d counted answers, sent %t; want once, after its answer was counted, sent",
					ends, endedAfter, sent)
			}
		})
	}
}

// Each wire attempt of a request carries a charge of its own, a redirect hop's included. With
// installation 7's core counter at 5 of 5,000, a read is answered 302 with no rate headers, so its
// charge stays pending, and the hop it names is admitted with a charge of its own: while the hop is
// at GitHub, the Counter holds 2 charges. The hop's answer reports 10 used, a rise of its own, which
// settles its charge and leaves the first hop's pending: 1. The control: a transport that put the
// first hop's ticket on the redirect hop holds 1 charge while the hop is at GitHub.
func TestEachRedirectHopTakesItsOwnCharge(t *testing.T) {
	t.Parallel()
	fake := &rateGitHub{app: `{"id":4242,"slug":"example-app"}`, installed: []int64{7}, reset: time.Now().Add(time.Hour).Unix()}
	reached, release := make(chan struct{}, 1), make(chan struct{})
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hop/1":
			http.Redirect(w, r, githubtest.URL(r, "/hop/2"), http.StatusFound)
		case "/hop/2":
			reached <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			fake.serve(w, r)
		default:
			fake.serve(w, r)
		}
	}})
	counter := githubrate.NewCounter()
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.rate", PEM: pemText}, base, WithRateCounter(counter))
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := counter.Observe("7", githubrate.Core, githubrate.Bucket{Used: 5, Limit: 5000, Reset: time.Unix(fake.reset, 0)}); err != nil {
		t.Fatal(err)
	}
	ceiling := func(githubrate.Window) int { return 3000 }
	ctx := WithRESTRequestPermit(githubrate.WithCaller(t.Context(), "test"), func(_ context.Context, attempt RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
		if err := held(); err != nil {
			return nil, nil, err
		}
		ticket, admitted := client.RateAdmit(attempt.Installation, attempt.Resource, ceiling, time.Minute, false)
		if admitted.Verdict != githubrate.Admitted {
			return nil, nil, fmt.Errorf("the Counter answered %v for %+v", admitted.Verdict, attempt)
		}
		return ticket.End, ticket, nil
	})
	type ended struct {
		status int
		err    error
	}
	read := make(chan ended, 1)
	go func() {
		_, status, _, err := client.Read(ctx, token, "/hop/1")
		read <- ended{status, err}
	}()
	testwait.Receive(t, "the redirect hop reaching GitHub", reached)
	if _, charges, _ := client.RateRepairCount(7, githubrate.Core); charges != 2 {
		t.Errorf("while the redirect hop is at GitHub the Counter holds %d charges, want 2: the first hop's pending and the hop's own", charges)
	}
	close(release)
	got := testwait.Receive(t, "the read's end", read)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the read through the redirect answered %d, %v, want 200", got.status, got.err)
	}
	if w, charges, _ := client.RateRepairCount(7, githubrate.Core); w.Used != 10 || charges != 1 {
		t.Errorf("after the hop's answer of 10 used the Counter holds %d used and %d charges, want 10 and the first hop's 1", w.Used, charges)
	}
}

type countingLimits struct {
	*holdingLimits
	reads atomic.Int64
}

func (l *countingLimits) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.reads.Add(1)
	return l.holdingLimits.Wait(ctx, scope)
}

func (l *countingLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.reads.Add(1)
	return l.holdingLimits.SharedWait(ctx, scope)
}

// A client given a Counter and an HTTP client of its caller's (WithHTTPClient) counts each call
// sent through that HTTP client, whichever of the two options came first, and leaves the HTTP
// client as the caller passed it: New wraps the transport of a copy of it.
func TestARateCounterCountsThroughAGivenHTTPClientInEitherOrder(t *testing.T) {
	for _, row := range []struct {
		name    string
		options func(counter *githubrate.Counter, given *http.Client) []Option
	}{
		{name: "the counter first", options: func(counter *githubrate.Counter, given *http.Client) []Option {
			return []Option{WithRateCounter(counter), WithHTTPClient(given)}
		}},
		{name: "the HTTP client first", options: func(counter *githubrate.Counter, given *http.Client) []Option {
			return []Option{WithHTTPClient(given), WithRateCounter(counter)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			counter, given := githubrate.NewCounter(), &http.Client{}
			_, client := startRateGitHub(t, row.options(counter, given)...)
			ctx := githubrate.WithCaller(context.Background(), "api")
			token, err := client.Token(ctx, 7)
			if err != nil {
				t.Fatalf("mint installation 7's token: %v", err)
			}
			if _, status, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
				t.Fatalf("read as the API: status %d, %v", status, err)
			}
			if core, graphql, _, _ := client.OwnCalls(7); fmt.Sprint(core) != "map[api:1]" || len(graphql) != 0 {
				t.Errorf("installation 7's own calls are core %v and GraphQL %v, want map[api:1] and none: the read sent through the given HTTP client, counted", core, graphql)
			}
			if given.Transport != nil {
				t.Errorf("the given HTTP client's transport is a %T after New, want the nil it was passed with: the counter wraps a copy of it", given.Transport)
			}
		})
	}
}

// A client built without a Counter reads as before and counts nothing: its OwnCalls answers four
// empty maps, never nil, as does a nil client's.
func TestAClientWithoutARateCounterReadsAndCountsNothing(t *testing.T) {
	_, client := startRateGitHub(t)
	ctx := context.Background()
	token, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	body, status, _, err := client.Read(githubrate.WithCaller(ctx, "api"), token, "/repos/acme/web/pulls/1")
	if err != nil || status != http.StatusOK || string(body) != `{"state":"open"}` {
		t.Fatalf("read: %d %q %v, want GitHub's 200 answer", status, body, err)
	}
	for name, own := range map[string]*Client{"a client without a Counter": client, "a nil client": nil} {
		core, graphql, points, bound := own.OwnCalls(7)
		if core == nil || graphql == nil || points == nil || bound == nil || len(core) != 0 || len(graphql) != 0 || len(points) != 0 || len(bound) != 0 {
			t.Errorf("%s's own calls are %#v and %#v, and their GraphQL points %#v and point bound %#v, want four empty maps, never nil", name, core, graphql, points, bound)
		}
	}
}

// ReadInstallations asks GitHub at each call, so it names an installation added since the call
// before, and leaves ListInstallations' cache as it was: the list the cache took stays its answer
// for the cache's ten minutes, read from no request.
func TestReadInstallationsAsksGitHubEachCallAndLeavesTheCacheAsItWas(t *testing.T) {
	fake, client := startRateGitHub(t)
	ctx := context.Background()
	ids := func(installations []Installation, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("list the installations: %v", err)
		}
		var listed []string
		for _, installation := range installations {
			listed = append(listed, strconv.FormatInt(installation.ID, 10)+"@"+installation.AccountLogin)
		}
		return strings.Join(listed, ",")
	}
	if cached := ids(client.ListInstallations(ctx)); cached != "7@acme" {
		t.Fatalf("ListInstallations answered %s, want 7@acme", cached)
	}
	fake.mu.Lock()
	fake.installed = []int64{7, 8}
	fake.mu.Unlock()
	for range 2 {
		if read := ids(client.ReadInstallations(ctx)); read != "7@acme,8@acme" {
			t.Errorf("ReadInstallations answered %s, want GitHub's list now, 7@acme,8@acme", read)
		}
	}
	if cached := ids(client.ListInstallations(ctx)); cached != "7@acme" {
		t.Errorf("ListInstallations answered %s after ReadInstallations, want its cached 7@acme", cached)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.listings != 3 {
		t.Errorf("GitHub listed the installations %d times, want 3: one for the cache and one for each ReadInstallations", fake.listings)
	}
}

// A listed installation holds every permission GitHub's GET /app/installations named for it, as
// GitHub named it, those the client reads nothing of among them (Granted), and the ones the client
// reads as before (Permissions), and the App's id the list names for it. An installation listed
// with no permissions holds an empty map.
func TestAListedInstallationHoldsEveryPermissionGitHubNamed(t *testing.T) {
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations" {
			githubtest.Unexpected(t, w, r)
			return
		}
		listed := `[]`
		if r.URL.Query().Get("page") == "1" {
			listed = `[{"id":7,"app_id":4242,"app_slug":"example-app","account":{"login":"acme"},
				"permissions":{"contents":"read","checks":"write","administration":"read","pull_requests":"write"}},
				{"id":8,"app_slug":"example-app","account":{"login":"example-org"}}]`
		}
		_, _ = fmt.Fprint(w, listed)
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.rate", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	installations, err := client.ReadInstallations(context.Background())
	if err != nil || len(installations) != 2 {
		t.Fatalf("ReadInstallations = %v, %v; want two installations", installations, err)
	}
	if got, want := fmt.Sprint(installations[0].Granted), "map[administration:read checks:write contents:read pull_requests:write]"; got != want {
		t.Errorf("installation 7 grants %s, want every permission GitHub named, %s", got, want)
	}
	if got := installations[0].Permissions; got.Contents != "read" || got.PullRequests != "write" {
		t.Errorf("installation 7's read permissions are %+v, want contents read and pull requests write", got)
	}
	if installations[0].AppID != 4242 || installations[1].AppID != 0 {
		t.Errorf("the listed App ids are %d and %d, want the list's 4242, and 0 where it names none", installations[0].AppID, installations[1].AppID)
	}
	if got := installations[1].Granted; got == nil || len(got) != 0 {
		t.Errorf("installation 8, listed with no permissions, grants %#v, want an empty map", got)
	}
}

// A permission GitHub names with a value that is no string fails no decode of an installation:
// the list keeps the permissions whose access is a string, and the repository's installation
// lookup, behind RepositoryToken, DeliveryPermissions, CheckSource and Installed, answers as
// before.
func TestAPermissionThatIsNoStringFailsNoDecode(t *testing.T) {
	permissions := `{"contents":"read","some_future_flag":true,"limits":{"rate":5}}`
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations" && r.URL.Query().Get("page") == "1":
			_, _ = fmt.Fprintf(w, `[{"id":7,"app_slug":"example-app","account":{"login":"acme"},"permissions":%s}]`, permissions)
		case r.URL.Path == "/app/installations":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/repos/acme/widgets/installation":
			_, _ = fmt.Fprintf(w, `{"id":7,"app_slug":"example-app","permissions":%s}`, permissions)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.rate", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	installations, err := client.ReadInstallations(context.Background())
	if err != nil || len(installations) != 1 {
		t.Fatalf("ReadInstallations = %v, %v; want the one installation", installations, err)
	}
	if got := fmt.Sprint(installations[0].Granted); got != "map[contents:read]" {
		t.Errorf("installation 7 grants %s, want the permissions whose access is a string, map[contents:read]", got)
	}
	if installed, err := client.Installed(context.Background(), "acme", "widgets"); err != nil || !installed {
		t.Errorf("Installed = %t, %v; want true", installed, err)
	}
}

func TestAGrantEncodesOnlyThePermissionsWhoseAccessIsAString(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ permissions, want string }{
		{`{"some_future_permission":"admin","contents":"read","blank":"","flag":true,"level":2,"limits":{"rate":5},"hosts":["a"],"issues":null,"gone":null}`, `{"blank":"","contents":"read","some_future_permission":"admin"}`},
		{`{"flag":true,"gone":null}`, `{}`},
		{`{}`, `{}`},
		{`null`, `{}`},
	} {
		var payload installationPayload
		if err := json.Unmarshal([]byte(`{"id":7,"permissions":`+row.permissions+`}`), &payload); err != nil {
			t.Fatalf("decode the grant %s: %v", row.permissions, err)
		}
		if got, err := json.Marshal(payload.installation().Granted); err != nil || string(got) != row.want {
			t.Errorf("the grant %s encodes as %s, %v; want exactly %s", row.permissions, got, err, row.want)
		}
	}
}

func TestAGrantThatDoesNotDecodeKeepsItsErrorText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, permissions, want string }{
		{"a grant that is no object", `"read"`, "decode installation: json: cannot unmarshal string into Go value of type auth.AppPerms"},
		{"a permission the client reads that is no string", `{"contents":5}`, "decode installation: json: cannot unmarshal number into Go struct field AppPerms.contents of type string"},
		{"another permission at a number past float64", `{"contents":"read","some_future_level":1e999}`, "decode installation: json: cannot unmarshal number 1e999 into Go struct field .some_future_level of type float64"},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"id":7,"permissions":%s}`, row.permissions)
			})
			if installed, err := client.Installed(t.Context(), "acme", "widgets"); installed || err == nil || err.Error() != row.want {
				t.Fatalf("Installed = %t, %v; want the error %s", installed, err, row.want)
			}
		})
	}
}

// SecondaryUntil is the end of the secondary limit the client's Counter noted for an installation
// (githubrate.Counter.SecondaryUntil), and the zero time for a client with no Counter.
func TestSecondaryUntilIsTheCountersNote(t *testing.T) {
	counter := githubrate.NewCounter()
	fake, client := startRateGitHub(t, WithRateCounter(counter))
	fake.secondaryPath = "/repos/acme/web/actions/workflows"
	ctx := context.Background()
	token, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	before := time.Now()
	if _, status, _, err := client.ReadPastHold(ctx, token, "/repos/acme/web/actions/workflows?per_page=1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("ReadPastHold = %d, %v; want GitHub's 403", status, err)
	}
	if until := client.SecondaryUntil(7); until.Before(before.Add(90*time.Second)) || until.After(time.Now().Add(90*time.Second)) {
		t.Errorf("SecondaryUntil(7) = %s, want 90 s after the answer", until)
	}
	if until := (*Client)(nil).SecondaryUntil(7); !until.IsZero() {
		t.Errorf("a nil client's SecondaryUntil = %s, want zero", until)
	}
	_, without := startRateGitHub(t)
	if until := without.SecondaryUntil(7); !until.IsZero() {
		t.Errorf("a client with no Counter's SecondaryUntil = %s, want zero", until)
	}
}

// AppIdentity is the id and slug GitHub's GET /app answers to the App's JWT; a refused answer and
// an answer that names no id or no slug are errors, never a zero id or an empty slug.
func TestAppIdentityIsTheIDAndSlugGitHubAnswers(t *testing.T) {
	for _, row := range []struct {
		name    string
		status  int
		body    string
		refused string
	}{
		{"an answer", 0, `{"id":4242,"slug":"example-app","name":"Example App"}`, ""},
		{"a refusal", http.StatusUnauthorized, `{"message":"A JSON web token could not be decoded"}`, "401"},
		{"an answer with no slug", 0, `{"id":4242}`, "no App id or slug"},
		{"an answer with no id", 0, `{"slug":"example-app"}`, "no App id or slug"},
		{"an answer that is no JSON", 0, `<html>`, "decode the App"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake, client := startRateGitHub(t)
			fake.app, fake.appStatus = row.body, row.status
			id, slug, err := client.AppIdentity(context.Background())
			if row.refused == "" {
				if err != nil || id != 4242 || slug != "example-app" {
					t.Fatalf("AppIdentity = %d, %q, %v; want 4242, example-app", id, slug, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.refused) {
				t.Fatalf("AppIdentity = %d, %q, %v; want an error naming %q", id, slug, err, row.refused)
			}
		})
	}
	if _, _, err := (*Client)(nil).AppIdentity(context.Background()); !errors.Is(err, ErrNoAppKey) {
		t.Errorf("a nil client's AppIdentity: %v, want ErrNoAppKey", err)
	}
}

// ReadPastHold is sent while the shared ledger holds the token's installation for a REST call's
// primary limit, where Read is not sent at all, and it answers GitHub's refusal at the limit as an
// answer, with the headers that name the counter. The limit it met is noted on the attempt its
// context carries and recorded under the installation's scope, as Read's would be, so every other
// REST read of the installation holds. An answer under the limit is the answer GitHub gave. A
// hold of every transport, a secondary limit or one whose kind no reader can tell, holds
// ReadPastHold as it holds Read: GitHub asks a client to send nothing while a secondary limit
// holds.
func TestReadPastHoldIsSentWhileTheSharedLimitHoldsAndRecordsTheLimitItMeets(t *testing.T) {
	limits := &holdingLimits{held: InstallationScope(7), restOnly: true}
	fake, client := startRateGitHub(t, WithLimits(limits))
	fake.limitedPath = "/repos/acme/web/actions/workflows"
	ctx := context.Background()
	token, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	if _, _, _, err := client.Read(ctx, token, "/repos/acme/web/actions/workflows?per_page=1"); err == nil {
		t.Fatal("control: Read was not held by the limit the ledger holds on installation 7")
	}
	if sent := fake.sent(); strings.Contains(strings.Join(sent, "\n"), "/actions/workflows") {
		t.Fatalf("control: Read was sent while the ledger held the installation: %v", sent)
	}

	attempted, attempt := githubreads.Begin(ctx, githubreads.CIReconcile)
	body, status, header, err := client.ReadPastHold(attempted, token, "/repos/acme/web/actions/workflows?per_page=1")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("ReadPastHold = %d %q %v, want GitHub's 403 answered", status, body, err)
	}
	if bucket, err := githubrate.CoreBucket(header); err != nil || bucket.Used != 5000 || bucket.Limit != 5000 {
		t.Errorf("the refusal's headers read as %+v, %v; want the core counter at 5000 of 5000", bucket, err)
	}
	if want := []string{InstallationScope(7)}; fmt.Sprint(limits.recordedScopes()) != fmt.Sprint(want) {
		t.Errorf("the ledger was asked to record %v, want the limit GitHub answered under %v", limits.recordedScopes(), want)
	}
	if _, failed, cause := attempt.Outcome(); !failed || !strings.Contains(cause, "rate-limited by GitHub (status 403)") {
		t.Errorf("the attempt failed %t with %q, want the limit GitHub answered noted", failed, cause)
	}

	body, status, _, err = client.ReadPastHold(ctx, token, "/rate_limit")
	if err != nil || status != http.StatusOK || string(body) != `{"state":"open"}` {
		t.Errorf("ReadPastHold of an answer under the limit = %d %q %v, want GitHub's 200 answer", status, body, err)
	}
	limits.restOnly = false
	sent := len(fake.sent())
	_, _, _, err = client.ReadPastHold(ctx, token, "/rate_limit")
	if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != InstallationScope(7) {
		t.Errorf("ReadPastHold while the ledger holds every transport of installation 7: %v, want that hold", err)
	}
	if after := fake.sent(); len(after) != sent {
		t.Errorf("ReadPastHold was sent while the ledger held every transport of installation 7: %v", after[sent:])
	}
	if _, _, _, err := (*Client)(nil).ReadPastHold(ctx, token, "/rate_limit"); !errors.Is(err, ErrNoAppKey) {
		t.Errorf("a nil client's ReadPastHold: %v, want ErrNoAppKey", err)
	}
}

// A token can expire and be removed by another mint while its last request is still in flight.
// The refusal belongs to the installation that sent the request even after that cache cleanup.
// GitHub holds the request while the row mints anew, however long that takes.
// githubtest.RequestDeadlineAtTheGiveUp ends the held call at the test's deadline.
// RequestTimeout would end the held request as GitHub's failure.
func TestReadPastHoldRecordsALimitAfterTheTokensScopeIsPruned(t *testing.T) {
	limits := &holdingLimits{}
	fake := &rateGitHub{limitedPath: "/repos/acme/web/actions/workflows", reset: time.Now().Add(time.Hour).Unix()}
	started, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	defer released.Do(func() { close(release) })
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fake.limitedPath {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		fake.serve(w, r)
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.rate", PEM: pemText}, base, WithLimits(limits),
		WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{now: time.Now()}
	client.now = clock.Now
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, status, _, err := client.ReadPastHold(t.Context(), token, fake.limitedPath)
		if err == nil && status != http.StatusForbidden {
			err = fmt.Errorf("ReadPastHold status %d, want 403", status)
		}
		done <- err
	}()
	testwait.Until(t, "ReadPastHold's request to reach GitHub, which holds it while the row expires its token", func() ([]string, bool) {
		answered := fake.sent()
		select {
		case <-started:
			return answered, true
		default:
			return answered, false
		}
	})
	clock.advance(time.Hour + time.Second)
	if _, err := client.Token(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if scope := client.TokenScope(token); scope != "" {
		t.Fatalf("control: the expired token still has scope %q after the mint", scope)
	}
	released.Do(func() { close(release) })
	if err := testwait.Receive(t, "ReadPastHold's answer once GitHub's hold on it is released", done); err != nil {
		t.Fatal(err)
	}
	if got := limits.recordedScopes(); len(got) != 1 || got[0] != InstallationScope(7) {
		t.Errorf("the in-flight refusal recorded scopes %v, want installation:7", got)
	}
}

type holdingLimits struct {
	held     string
	restOnly bool
	mu       sync.Mutex
	recorded []string
	waits    map[string]time.Duration
}

func (l *holdingLimits) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	if scope == l.held {
		return 30 * time.Minute, time.Now().Add(-time.Minute), nil
	}
	return 0, time.Time{}, nil
}

func (l *holdingLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	if l.restOnly {
		return 0, time.Time{}, nil
	}
	return l.Wait(ctx, scope)
}

func (l *holdingLimits) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recorded = append(l.recorded, scope)
	if l.waits == nil {
		l.waits = map[string]time.Duration{}
	}
	l.waits[scope] = wait
	return ratelimit.Limit{Scope: scope, Wait: wait}, nil
}

func (l *holdingLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func (l *holdingLimits) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func (l *holdingLimits) recordedScopes() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.recorded...)
}

func (l *holdingLimits) recordedWait(scope string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	wait, ok := l.waits[scope]
	return wait, ok
}
