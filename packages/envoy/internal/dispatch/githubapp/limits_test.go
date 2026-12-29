package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

type limitGitHub struct {
	server *httptest.Server

	mu             sync.Mutex
	installationID int64
	mints          int
	limitPath      string
	limitAnswer    func(http.ResponseWriter)
	requests       []string
	mintsAwaited   int
	mintsArrived   chan struct{}
	graphQL        *graphQLAnswer
	windows        *githubratetest.RateWindows
	elsewhere      string
}

const movedAway = "/repos/acme/moved/"

type graphQLAnswer struct {
	status int
	header map[string]string
	body   string
	write  func(http.ResponseWriter)
}

func (f *limitGitHub) answerGraphQL(answer graphQLAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.graphQL = &answer
}

func startLimitGitHub(t *testing.T) *limitGitHub {
	t.Helper()
	fake := &limitGitHub{installationID: 7}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	return fake
}

func (f *limitGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	limited, answer := r.URL.Path == f.limitPath, f.limitAnswer
	installationID := f.installationID
	var held chan struct{}
	if !limited && strings.HasSuffix(r.URL.Path, "/access_tokens") {
		f.mints++
		if f.mintsArrived != nil {
			held = f.mintsArrived
			if f.mintsAwaited--; f.mintsAwaited == 0 {
				close(f.mintsArrived)
				f.mintsArrived = nil
			}
		}
	}
	mints := f.mints
	query := f.graphQL
	windows, elsewhere := f.windows, f.elsewhere
	f.mu.Unlock()
	if elsewhere != "" && strings.HasPrefix(r.URL.Path, movedAway) {
		http.Redirect(w, r, elsewhere+r.URL.Path, http.StatusFound)
		return
	}
	if held != nil {
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
	}
	if limited && answer != nil {
		answer(w)
		return
	}
	if limited {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", stagedRetryAfter)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return
	}
	if windows != nil && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") {
		if windows.Answer(w, r) {
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" && query == nil {
			_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"acme-bot"}}}`)
			return
		}
	}
	if query != nil && r.URL.Path == "/graphql" {
		if query.write != nil {
			query.write(w)
			return
		}
		for name, value := range query.header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(query.status)
		fmt.Fprint(w, query.body)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": installationID, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read"}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"id": installationID, "permissions": map[string]string{"contents": "read", "metadata": "read"}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_%s_%d", id, mints), "expires_at": time.Now().Add(time.Hour)})
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": installationID, "app_slug": "dispatch-test", "account": map[string]string{"login": "acme"}}})
	case strings.HasPrefix(r.URL.Path, renamedRepository):
		http.Redirect(w, r, githubtest.URL(r, "/repositories/9/"+strings.TrimPrefix(r.URL.Path, renamedRepository)), http.StatusMovedPermanently)
	default:
		fmt.Fprint(w, `{"state":"open"}`)
	}
}

const renamedRepository = "/repos/acme/old/"

func (f *limitGitHub) limit(path string) {
	f.limitWith(path, nil)
}

func (f *limitGitHub) limitWith(path string, answer func(http.ResponseWriter)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitPath, f.limitAnswer = path, answer
}

func (f *limitGitHub) holdMints(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mintsAwaited = n
	f.mintsArrived = make(chan struct{})
}

func (f *limitGitHub) moveInstallation(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installationID = id
}

func (f *limitGitHub) count(parts ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, request := range f.requests {
		matched := true
		for _, part := range parts {
			matched = matched && strings.Contains(request, part)
		}
		if matched {
			n++
		}
	}
	return n
}

func (f *limitGitHub) newClient(t *testing.T, options ...Option) *Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.limits", PEM: pemText}, f.server.URL, options...)
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

func twoProcesses(t *testing.T, fake *limitGitHub, options ...Option) (database *store.Store, a, b *Client) {
	t.Helper()
	database = storetest.Open(t)
	a = fake.newClient(t, append([]Option{WithLimits(ratelimit.New(database.Pool))}, options...)...)
	b = fake.newClient(t, append([]Option{WithLimits(ratelimit.New(storetest.SecondProcess(t, database).Pool))}, options...)...)
	return database, a, b
}

func TestIncompleteRESTRefusalsKeepTheirRateSignal(t *testing.T) {
	const path = "/repos/acme/web/commits/123/check-runs"
	for _, test := range []struct {
		name     string
		status   int
		headers  map[string]string
		oversize bool
		typed    bool
		wantHold bool
		window   string
	}{
		{"typed 429", 429, map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"}, false, true, true, ""},
		{"raw 429", 429, map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"}, false, false, true, ""},
		{"oversize 429", 429, map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"}, true, false, true, ""},
		{"primary-shaped 403", 403, map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "0", "X-RateLimit-Resource": "core", "X-RateLimit-Reset": "2000000000"}, false, false, true, "/core/2000000000"},
		{"permission 403", 403, nil, false, false, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			fake.mu.Lock()
			fake.limitPath = path
			fake.limitAnswer = func(w http.ResponseWriter) {
				for key, value := range test.headers {
					w.Header().Set(key, value)
				}
				if test.oversize {
					w.WriteHeader(test.status)
					fmt.Fprint(w, strings.Repeat("x", responseLimit+1))
				} else {
					cutLimitAnswer(w, test.status)
				}
			}
			fake.mu.Unlock()
			db := storetest.Open(t)
			ledger := ratelimit.New(db.Pool)
			client := fake.newClient(t, WithLimits(ledger))
			ctx := t.Context()
			token, err := client.RepositoryToken(ctx, "acme", "web")
			if err != nil {
				t.Fatal(err)
			}
			if test.typed {
				_, err = client.CommitCheckRuns(ctx, token, "acme", "web", "123", 1, nil)
			} else {
				body, status, header, readErr := client.Read(ctx, token, path)
				if body != nil || status != 0 || header != nil {
					t.Fatalf("raw read returned incomplete data: %d bytes, status %d, headers %v", len(body), status, header)
				}
				err = readErr
			}
			var incomplete *ResponseReadError
			if !errors.As(err, &incomplete) || incomplete.Status != test.status || NoAnswer(err) {
				t.Fatalf("got %v; want a ResponseReadError carrying answered status %d", err, test.status)
			}
			if test.oversize {
				var large *ResponseTooLargeError
				if !errors.As(err, &large) || large.Limit != responseLimit {
					t.Fatalf("got %v; want a ResponseTooLargeError with limit %d", err, responseLimit)
				}
			} else if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("got %v; want unexpected EOF", err)
			}
			const installation = "installation:7"
			scope := installation + test.window
			rows, readErr := ledger.Held(ctx, scope)
			if readErr != nil {
				t.Fatal(readErr)
			}
			limited, isLimit := AsRateLimit(err)
			if !test.wantHold {
				if isLimit || len(rows) != 0 {
					t.Fatalf("permission refusal: rate error %v, rows %v; want neither", limited, rows)
				}
				return
			}
			if !isLimit || limited.Scope != scope || limited.Status != test.status || limited.Wait != 2*time.Hour {
				t.Errorf("rate error = %+v; want status %d and a two-hour limit on %s", limited, test.status, scope)
			}
			if len(rows) != 1 || rows[0].Scope != scope || rows[0].Wait < 119*time.Minute || rows[0].Wait > 2*time.Hour {
				t.Fatalf("rows = %+v; want one two-hour row on %s", rows, scope)
			}
			if test.window != "" {
				if _, found, err := ledger.InForce(ctx, installation); err != nil || found {
					t.Fatalf("a cut-short refusal with no requests remaining on its window held the whole installation: found %t, err %v", found, err)
				}
			}
		})
	}
}

func cutLimitAnswer(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Length", "100")
	w.WriteHeader(status)
	fmt.Fprint(w, `{"message":"cut`)
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func cutAnswer(w http.ResponseWriter, status int, prefix string) {
	w.Header().Set("Content-Length", strconv.Itoa(len(prefix)+100))
	w.WriteHeader(status)
	fmt.Fprint(w, prefix)
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

// A GraphQL refusal whose body is cut short keeps the rate signal its status and headers carry, on
// queries alone where the bytes received do not name a secondary limit. A 429 with Retry-After and
// requests remaining reads secondary by its status and headers, but a whole answer with those
// headers and a RATE_LIMITED entry is a limit on the GraphQL points, and the cut may have taken
// that entry: the answer is ambiguous, and holds the installation's queries, not its REST calls.
func TestIncompleteGraphQLRefusalKeepsItsRateSignal(t *testing.T) {
	ctx := t.Context()
	fake := startLimitGitHub(t)
	fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "7200")
		w.Header().Set("X-RateLimit-Remaining", "10")
		cutLimitAnswer(w, http.StatusTooManyRequests)
	}})
	ledger := ratelimit.New(storetest.Open(t).Pool)
	client := fake.newClient(t, WithLimits(ledger))
	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	const query = "query { viewer { login } }"
	body, status, header, err := client.GraphQL(ctx, token, query, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || status != http.StatusTooManyRequests ||
		header.Get("Retry-After") != "7200" || string(body) != `{"message":"cut` {
		t.Fatalf("query returned %q, %d, %v, %v; want the cut answer beside the read error", body, status, header, err)
	}
	limited, ok := AsRateLimit(err)
	if !ok || limited.Scope != "graphql:installation:7" || limited.Wait != 2*time.Hour {
		t.Fatalf("rate error = %+v; want a two-hour GraphQL installation limit", limited)
	}
	limit, found, err := ledger.InForce(ctx, "graphql:installation:7")
	if err != nil || !found || limit.Wait < 119*time.Minute || limit.Wait > 2*time.Hour {
		t.Errorf("GraphQL ledger = %+v, %t, %v; want a two-hour limit", limit, found, err)
	}
	if !limited.Until.Equal(limit.Until) {
		t.Errorf("query rate error ends %v; want the ledger's deadline %v", limited.Until, limit.Until)
	}
	if _, found, err := ledger.Get(ctx, "installation:7"); err != nil || found {
		t.Errorf("REST ledger found = %t, err = %v; want no row: the answer may have been a limit on the points", found, err)
	}
	_, _, _, err = client.GraphQL(ctx, token, query, nil)
	held, ok := AsRateLimit(err)
	if !ok || !held.Held || held.Scope != limit.Scope || !held.Until.Equal(limit.Until) {
		t.Errorf("next query: %v; want the pre-send hold ending %v", err, limit.Until)
	}
	if got := fake.count("POST /graphql"); got != 1 {
		t.Errorf("GitHub got %d queries; want only the refused one", got)
	}
}

// A GraphQL limit answer cut short holds the installation's queries alone, where the whole answer
// it was cut from may hold every call of the installation. Each pair is one answer, whole and cut
// short in transit, with the same status and headers:
//   - GitHub's own secondary error, in the top-level message: whole, the installation; cut, queries
//     alone, since the cut takes the field the wording is attributed by.
//   - The same words in a repository's own data at 200 with no requests remaining: whole and cut,
//     queries alone, since no answer reads `data`.
//   - A 429 with Retry-After, requests remaining and no wording: whole, the installation by its
//     status and headers; cut, queries alone, since the cut may have taken a RATE_LIMITED entry.
//   - A 200 with Retry-After and a RATE_LIMITED entry: whole, queries alone by that entry; cut
//     before the envelope, queries alone.
func TestAGraphQLLimitCutShortHoldsQueriesWhereTheWholeAnswerMayHoldTheInstallation(t *testing.T) {
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	const dataPhrase = `{"data":{"repository":{"issue":{"title":"You have exceeded a secondary rate limit","body":"steps to reproduce"}}}}`
	const rateLimited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`
	whole := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	cut := func(status int, body string, at int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { cutAnswer(w, status, body[:at]) }
	}
	for _, row := range []struct {
		name    string
		headers map[string]string
		write   func(http.ResponseWriter)
		want    string
	}{
		{"GitHub's secondary error, whole", map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"},
			whole(http.StatusForbidden, secondary), "installation:7"},
		{"GitHub's secondary error, cut inside its message", map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"},
			cut(http.StatusForbidden, secondary, 60), "graphql:installation:7"},
		{"a repository's data phrase at 200 with none remaining, whole", map[string]string{"X-RateLimit-Remaining": "0"},
			whole(http.StatusOK, dataPhrase), "graphql:installation:7"},
		{"a repository's data phrase at 200 with none remaining, cut after the phrase", map[string]string{"X-RateLimit-Remaining": "0"},
			cut(http.StatusOK, dataPhrase, 90), "graphql:installation:7"},
		{"a 429 with Retry-After and no wording, whole", map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"},
			whole(http.StatusTooManyRequests, `{"message":"slow down"}`), "installation:7"},
		{"a 429 with Retry-After and no wording, cut", map[string]string{"Retry-After": "7200", "X-RateLimit-Remaining": "10"},
			cut(http.StatusTooManyRequests, `{"message":"slow down"}`, 12), "graphql:installation:7"},
		{"a 200 with Retry-After and RATE_LIMITED, whole", map[string]string{"Retry-After": "600"},
			whole(http.StatusOK, rateLimited), "graphql:installation:7"},
		{"a 200 with Retry-After and RATE_LIMITED, cut before its envelope", map[string]string{"Retry-After": "600"},
			cut(http.StatusOK, rateLimited, 16), "graphql:installation:7"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			fake := startLimitGitHub(t)
			fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) {
				for name, value := range row.headers {
					w.Header().Set(name, value)
				}
				w.Header().Set("Content-Type", "application/json")
				row.write(w)
			}})
			ledger := ratelimit.New(storetest.Open(t).Pool)
			client := fake.newClient(t, WithLimits(ledger))
			token, err := client.RepositoryToken(ctx, "acme", "web")
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, err = client.GraphQL(ctx, token, "query { viewer { login } }", nil)
			limited, ok := AsRateLimit(err)
			if !ok || limited.Scope != row.want {
				t.Fatalf("rate error = %v (%+v); want a limit on %s", err, limited, row.want)
			}
			other := "installation:7"
			if row.want == other {
				other = "graphql:installation:7"
			}
			if _, found, err := ledger.Get(ctx, other); err != nil || found {
				t.Errorf("the ledger holds a row under %s (%v), want only %s", other, err, row.want)
			}
		})
	}
}

// A GraphQL refusal cut short whose status and headers say only that the installation's points are
// spent, a 403 with no requests remaining and no Retry-After, holds its queries alone, as a whole
// answer that names no secondary limit does: the installation's REST calls are sent.
func TestIncompleteGraphQLPrimaryRefusalHoldsQueriesAlone(t *testing.T) {
	ctx := t.Context()
	fake := startLimitGitHub(t)
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Resource", githubrate.GraphQL)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		cutLimitAnswer(w, http.StatusForbidden)
	}})
	ledger := ratelimit.New(storetest.Open(t).Pool)
	client := fake.newClient(t, WithLimits(ledger))
	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = client.GraphQL(ctx, token, "query { viewer { login } }", nil)
	limited, ok := AsRateLimit(err)
	if !ok || limited.Scope != "graphql:installation:7" {
		t.Fatalf("rate error = %+v; want a limit on the installation's GraphQL points", limited)
	}
	if _, found, err := ledger.Get(ctx, "installation:7"); err != nil || found {
		t.Errorf("installation ledger found = %t, err = %v; want no row: spent points hold no REST call", found, err)
	}
}

// The other process writes its row only after the request has passed admission.
func TestAnAnsweredRefusalReturnsTheLedgersDeadline(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			ctx := t.Context()
			fake := startLimitGitHub(t)
			db, client, other := twoProcesses(t, fake)
			ledger := ratelimit.New(db.Pool)
			token, err := client.RepositoryToken(ctx, "acme", "web")
			if err != nil {
				t.Fatal(err)
			}
			const scope, path = "installation:7", "/repos/acme/web/pulls/1"
			type writeResult struct {
				row limitstate.Limit
				err error
			}
			planted := make(chan writeResult, 1)
			fake.mu.Lock()
			fake.limitPath = path
			fake.limitAnswer = func(w http.ResponseWriter) {
				if existing {
					row, err := other.limits.Record(ctx, scope, 2*time.Hour, githubrate.CauseSecondaryLimit)
					planted <- writeResult{row, err}
				}
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"message":"rate limit"}`)
			}
			fake.mu.Unlock()
			body, status, header, err := client.ReadLimited(ctx, token, path)
			var prior limitstate.Limit
			if existing {
				select {
				case result := <-planted:
					if result.err != nil {
						t.Fatal(result.err)
					}
					prior = result.row
				default:
					t.Fatal("the request did not reach the server to plant the longer hold")
				}
			}
			limited, ok := err.(*RateLimitError)
			if !ok || limited.Held || limited.Scope != scope || status != http.StatusTooManyRequests ||
				string(body) != `{"message":"rate limit"}` || header.Get("Retry-After") != "600" {
				t.Fatalf("ReadLimited: body %q status %d headers %v error %v; want GitHub's refusal and its limit", body, status, header, err)
			}
			row, found, err := ledger.Get(ctx, scope)
			if err != nil || !found || !limited.Until.Equal(row.Until) {
				t.Fatalf("refusal deadline %v, row %+v, found %t, err %v", limited.Until, row, found, err)
			}
			if existing {
				if !limited.Until.Equal(prior.Until) || limited.Wait < 119*time.Minute || limited.Wait > 2*time.Hour {
					t.Errorf("refusal waits %v until %v; want the other process's deadline %v and about two hours", limited.Wait, limited.Until, prior.Until)
				}
			} else if limited.Wait != 10*time.Minute {
				t.Errorf("refusal waits %v; want GitHub's ten minutes", limited.Wait)
			}
			body, status, header, err = client.ReadLimited(ctx, token, path)
			held, ok := err.(*RateLimitError)
			if !ok || !held.Held || !held.Until.Equal(row.Until) || held.Scope != scope ||
				body != nil || status != 0 || header != nil {
				t.Errorf("pre-send result = %q, %d, %v, %+v; want a hold ending %v", body, status, header, err, row.Until)
			}
			if got := fake.count(path); got != 1 {
				t.Errorf("GitHub got %d reads; want only the first read", got)
			}
		})
	}
}

func TestReadLimitedReturnsTheAuthenticatedWindowRefusal(t *testing.T) {
	rig := newWindowRig(t)
	ctx := t.Context()
	body, status, header, err := rig.a.ReadLimited(ctx, rig.tokenA, "/repos/acme/web/pulls/1")
	if status != http.StatusOK || err != nil || string(body) != `{"state":"open"}` {
		t.Fatalf("unheld route returned %q, %d, %v; want the 200 answer", body, status, err)
	}
	body, status, header, err = rig.a.ReadLimited(ctx, rig.tokenA, "/repos/acme/web/issues/1")
	limited, ok := err.(*RateLimitError)
	if status != http.StatusForbidden || len(body) == 0 || header.Get("X-RateLimit-Resource") != "core" || !ok || limited.Held {
		t.Fatalf("refused route returned %q, %d, %v, %v; want the 403 and its rate error", body, status, header, err)
	}
	scope := WindowScope("installation:7", "core", rig.x)
	row, found, err := ratelimit.New(rig.database.Pool).Get(ctx, scope)
	if err != nil || !found || limited.Scope != scope || !limited.Until.Equal(row.Until) {
		t.Errorf("refusal scope %q, deadline %v; want the recorded row %+v, found %t, err %v", limited.Scope, limited.Until, row, found, err)
	}
}

const stagedAhead = 24 * time.Hour

const stagedRetryAfter = "3600"

func requireHeld(t *testing.T, err error, what string) {
	t.Helper()
	limited, ok := AsRateLimit(err)
	if !ok || !limited.Held || limited.Wait <= 0 {
		t.Fatalf("%s: err = %v, want the recorded limit, held without a request", what, err)
	}
}

// Which scope a rate-limited query is recorded under is which of GitHub's two limits it is.
//
// A primary limit is the installation's GraphQL points spent, which GitHub budgets apart from the
// REST calls made with the same token and apart from the App's other installations: it holds every
// process's queries with that installation's tokens and leaves every process's REST reads going.
// A secondary limit -- too many points a minute, too many requests at once --
// GitHub shares between REST and GraphQL, so it holds the installation whose token met it,
// REST reads and all, and it is recorded with the doubling backoff GitHub asks of a client that
// keeps meeting one (a strike), where a primary limit ends at GitHub's own reset.
//
// Each shape here is one GitHub answers a limited query with, at either status. A 3,600-second
// Retry-After is staged state long enough for the other process to read the hold. Where GitHub
// names no wait, the row checks the recorded minute and then holds it for stagedAhead
// (ratelimittest.HoldLimits).
func TestAGraphQLLimitIsRecordedUnderTheScopeGitHubBudgetsIt(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	primary := `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`
	wording := `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`
	cases := []struct {
		name      string
		answer    graphQLAnswer
		secondary bool
		unnamed   bool
	}{{
		name:   "the budget spent, at 200",
		answer: graphQLAnswer{status: http.StatusOK, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, body: primary},
	}, {
		name:   "the budget spent, at 403",
		answer: graphQLAnswer{status: http.StatusForbidden, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, body: primary},
	}, {
		name:      "a secondary limit with a retry-after, at 200",
		answer:    graphQLAnswer{status: http.StatusOK, header: map[string]string{"Retry-After": stagedRetryAfter}, body: wording},
		secondary: true,
	}, {
		name:      "a secondary limit worded alone, at 403",
		answer:    graphQLAnswer{status: http.StatusForbidden, body: wording},
		secondary: true,
		unnamed:   true,
	}, {
		name:      "a secondary limit in the body's own message, at 403",
		answer:    graphQLAnswer{write: func(w http.ResponseWriter) { githubtest.WriteSecondaryLimit(w, "") }},
		secondary: true,
		unnamed:   true,
	}}
	for _, shape := range cases {
		t.Run(shape.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			database, a, b := twoProcesses(t, fake)
			ctx := context.Background()
			tokenA, err := a.Token(ctx, 7)
			if err != nil {
				t.Fatalf("A's token: %v", err)
			}
			tokenB, err := b.Token(ctx, 7)
			if err != nil {
				t.Fatalf("B's token: %v", err)
			}
			installation := InstallationScope(7)
			want := GraphQLInstallationScope(7)
			if shape.secondary {
				want = installation
			}

			fake.answerGraphQL(shape.answer)
			_, _, _, err = a.GraphQL(ctx, tokenA, "query { viewer { login } }", nil)
			limited, ok := AsRateLimit(err)
			if !ok || limited.Held || limited.Wait <= 0 {
				t.Fatalf("A's limited query: err = %v, want GitHub's own answer as a *RateLimitError", err)
			}
			if limited.Scope != want {
				t.Errorf("the limit names scope %q, want %q", limited.Scope, want)
			}

			limits := ratelimit.New(database.Pool)
			recorded, found, err := limits.Get(ctx, want)
			if err != nil || !found {
				t.Fatalf("github_rate_limits holds no limit under %s: %v, %v", want, found, err)
			}
			if !limited.Until.Equal(recorded.Until) {
				t.Errorf("query rate error ends %v; want the ledger's deadline %v", limited.Until, recorded.Until)
			}
			if wait := ratelimittest.RecordedWait(t, database, want); wait <= 0 {
				t.Errorf("the limit under %s was recorded for %s, want GitHub's own wait", want, wait)
			}
			wantStrikes := 0
			if shape.secondary {
				wantStrikes = 1
			}
			if recorded.Strikes != wantStrikes {
				t.Errorf("the limit under %s records %d strikes, want %d: a secondary limit is struck, so the next one doubles its wait, and a primary limit is recorded and ends at GitHub's own reset",
					want, recorded.Strikes, wantStrikes)
			}
			for _, other := range []string{GraphQLScope, installation, GraphQLInstallationScope(7)} {
				if other == want || (shape.secondary && other == GraphQLScope) {
					continue
				}
				if _, found, err := limits.Get(ctx, other); err != nil || found {
					t.Errorf("the limit was recorded under %s as well: %v, %v; a secondary limit is the installation's and the App's, shared with the installation's REST calls, and a primary one the installation's GraphQL budget alone",
						other, found, err)
				}
			}
			if shape.unnamed {
				ratelimittest.HoldLimits(t, database, stagedAhead)
			}

			_, status, _, err := b.Read(ctx, tokenB, "/repos/acme/web/issues/2")
			if shape.secondary {
				requireHeld(t, err, "B's REST read inside a secondary limit of the installation")
			} else if err != nil || status != http.StatusOK {
				t.Fatalf("B's REST read inside a primary GraphQL limit: status %d, %v; want GitHub's own answer", status, err)
			}
			_, _, _, err = b.GraphQL(ctx, tokenB, "query { viewer { login } }", nil)
			requireHeld(t, err, "B's query inside the limit A met")
		})
	}
}

// A primary GraphQL limit is held for the installation whose token met it, as GitHub counts the
// points: per installation (client.go's recordGraphQLLimit names the sources). Its scope is
// `graphql:installation:<id>`, a key every process and every release reads in
// github_rate_limits, so the row pins it. The other process's query with that installation's
// token is held, and its query with another installation's token is sent. A limit met with a
// token this client did not mint names no installation, so it still holds the App's scope,
// GraphQLScope, and with it every query, the other installation's too. Negative control: a
// primary limit recorded under GraphQLScope again holds installation 8's query, and the row
// fails.
func TestAGraphQLLimitHoldsTheInstallationScopeOfTheTokenThatMetIt(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	spent := graphQLAnswer{status: http.StatusOK, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
		body: `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`}
	answered := graphQLAnswer{status: http.StatusOK, body: `{"data":{"viewer":{"login":"dispatch"}}}`}
	const query = "query { viewer { login } }"
	for _, row := range []struct {
		name      string
		minted    bool
		scope     string
		heldOther bool
	}{
		{name: "met with installation 7's token", minted: true, scope: "graphql:installation:7"},
		{name: "met with a token that names no installation", scope: GraphQLScope, heldOther: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			database, a, b := twoProcesses(t, fake)
			ctx := context.Background()
			tokenA := "ghs_not_minted_here"
			if row.minted {
				var err error
				if tokenA, err = a.Token(ctx, 7); err != nil {
					t.Fatalf("A's token of installation 7: %v", err)
				}
			}
			seven, err := b.Token(ctx, 7)
			if err != nil {
				t.Fatalf("B's token of installation 7: %v", err)
			}
			eight, err := b.Token(ctx, 8)
			if err != nil {
				t.Fatalf("B's token of installation 8: %v", err)
			}

			fake.answerGraphQL(spent)
			_, _, _, err = a.GraphQL(ctx, tokenA, query, nil)
			if limited, ok := AsRateLimit(err); !ok || limited.Held {
				t.Fatalf("A's limited query: err = %v, want GitHub's own limit", err)
			} else if limited.Scope != row.scope {
				t.Errorf("A's limit names scope %q, want %q", limited.Scope, row.scope)
			}
			limits := ratelimit.New(database.Pool)
			for _, scope := range []string{GraphQLScope, "graphql:installation:7", "graphql:installation:8", InstallationScope(7)} {
				_, found, err := limits.Get(ctx, scope)
				if err != nil {
					t.Fatalf("read the limit under %s: %v", scope, err)
				}
				if found != (scope == row.scope) {
					t.Errorf("github_rate_limits holds a limit under %s: %v; want one under %s alone", scope, found, row.scope)
				}
			}

			fake.answerGraphQL(answered)
			_, _, _, err = b.GraphQL(ctx, seven, query, nil)
			requireHeld(t, err, "B's query with installation 7's token")
			sent := fake.count("POST /graphql", eight)
			_, status, _, err := b.GraphQL(ctx, eight, query, nil)
			if row.heldOther {
				requireHeld(t, err, "B's query with installation 8's token, inside a limit no installation names")
				if got := fake.count("POST /graphql", eight); got != sent {
					t.Fatalf("GitHub got %d queries with installation 8's token inside the App's limit, want none", got-sent)
				}
				return
			}
			if err != nil || status != http.StatusOK {
				t.Fatalf("B's query with installation 8's token: status %d, %v; want GitHub's own answer, since installation 7's limit is not installation 8's", status, err)
			}
			if got := fake.count("POST /graphql", eight); got != sent+1 {
				t.Fatalf("GitHub got %d queries with installation 8's token, want the one B sent", got-sent)
			}
		})
	}
}

// Every rate limit a request meets is noted on the attempt its context carries (githubreads),
// with the error its caller is given: a limit already recorded, which holds a REST request in
// send and a query in GraphQL before it is sent, and is noted though nothing was sent; and a limit
// GraphQLRateLimit reads in a query's answer, which GitHub gives with status 200, named with the
// query's method and target. That limit is noted once it is recorded, so a secondary limit's
// cause carries the wait its strike holds every process to, past GitHub's own. A limit read in a
// 200 holds GitHub's own wording of it in place of the answer's body, which is the query's data
// (GitHub answers the request that spends the last point with its data), since GET /healthz
// serves the cause with no credential: the envelope's entries that name the limit, or, where it
// holds none, the headers that name the limit, and never any of the data or an entry about
// something else. The note carries that wording, and so does the error its caller is given, which
// a loop notes wrapped. A query GitHub answers is not noted.
func TestEveryRateLimitARequestMeetsIsNotedOnItsAttempt(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(90*time.Second).Unix(), 10)
	spent := `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`
	dataMarker := "a-private-repositorys-own-data-4324"
	lastPoint := `{"data":{"viewer":{"login":"` + dataMarker + `"}}}`
	secondaryWithData := `{"data":{"viewer":{"login":"` + dataMarker + `"}},"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`
	limitedInData := `{"data":{"t":"RATE_LIMITED secret"},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name 'acme/x'."}]}`
	read := func(ctx context.Context, client *Client, token string) error {
		_, _, _, err := client.Read(ctx, token, "/repos/acme/web/issues/2")
		return err
	}
	query := func(ctx context.Context, client *Client, token string) error {
		_, _, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
		return err
	}
	held := func(scope string) func(*limitGitHub, error) string {
		return func(_ *limitGitHub, err error) string {
			if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != scope {
				return fmt.Sprintf("(want a limit held under %s, got %v)", scope, err)
			}
			return err.Error()
		}
	}
	answeredAt200 := func(body, wording string) func(*limitGitHub, error) string {
		return func(fake *limitGitHub, err error) string {
			limited, ok := AsRateLimit(err)
			if !ok || limited.Held || limited.Status != http.StatusOK || limited.Body != "" || limited.wording != wording ||
				err.Error() != fmt.Sprintf("rate-limited by GitHub (status 200), next request in %s: %s", limited.Wait, wording) {
				return fmt.Sprintf("(want GitHub's own 200 as a limit carrying GitHub's wording %q of it in place of its body %s, got %v)", wording, body, err)
			}
			return fmt.Sprintf("POST %s/graphql: rate-limited by GitHub (status 200), next request in %s: %s", fake.server.URL, limited.Wait, wording)
		}
	}
	cases := []struct {
		name    string
		prepare func(t *testing.T, limits *ratelimit.Store, fake *limitGitHub)
		request func(ctx context.Context, client *Client, token string) error
		sent    bool
		cause   func(fake *limitGitHub, err error) string
		absent  []string
	}{{
		name: "a REST request a recorded limit holds",
		prepare: func(t *testing.T, limits *ratelimit.Store, _ *limitGitHub) {
			if _, err := limits.Record(context.Background(), InstallationScope(7), stagedAhead, githubrate.CausePrimaryLimit); err != nil {
				t.Fatalf("record the installation's limit: %v", err)
			}
		},
		request: read,
		cause:   held(InstallationScope(7)),
	}, {
		name: "a query a recorded GraphQL limit holds before it is sent",
		prepare: func(t *testing.T, limits *ratelimit.Store, _ *limitGitHub) {
			if _, err := limits.Record(context.Background(), GraphQLScope, stagedAhead, githubrate.CausePrimaryLimit); err != nil {
				t.Fatalf("record the GraphQL limit: %v", err)
			}
		},
		request: query,
		cause:   held(GraphQLScope),
	}, {
		name: "a query GitHub answers 200 with its budget spent",
		prepare: func(_ *testing.T, _ *ratelimit.Store, fake *limitGitHub) {
			fake.answerGraphQL(graphQLAnswer{status: http.StatusOK, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, body: spent})
		},
		request: query,
		sent:    true,
		cause:   answeredAt200(spent, "RATE_LIMITED: API rate limit exceeded for installation"),
	}, {
		name: "a query GitHub answers 200 with its data and a secondary limit in its errors",
		prepare: func(_ *testing.T, _ *ratelimit.Store, fake *limitGitHub) {
			fake.answerGraphQL(graphQLAnswer{status: http.StatusOK, body: secondaryWithData})
		},
		request: query,
		sent:    true,
		cause:   answeredAt200(secondaryWithData, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."),
		absent:  []string{dataMarker},
	}, {
		name: "a query GitHub answers 200 with its data and its last point spent",
		prepare: func(_ *testing.T, _ *ratelimit.Store, fake *limitGitHub) {
			fake.answerGraphQL(graphQLAnswer{status: http.StatusOK, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, body: lastPoint})
		},
		request: query,
		sent:    true,
		cause:   answeredAt200(lastPoint, "X-RateLimit-Remaining: 0; X-RateLimit-Reset: "+reset),
		absent:  []string{dataMarker},
	}, {
		name: "a query GitHub answers 200 with its last point spent and the limit's type in its data beside another error",
		prepare: func(_ *testing.T, _ *ratelimit.Store, fake *limitGitHub) {
			fake.answerGraphQL(graphQLAnswer{status: http.StatusOK, header: map[string]string{"X-RateLimit-Remaining": "0"}, body: limitedInData})
		},
		request: query,
		sent:    true,
		cause:   answeredAt200(limitedInData, "X-RateLimit-Remaining: 0"),
		absent:  []string{"secret", "NOT_FOUND"},
	}, {
		name: "a query GitHub answers 403 with a secondary limit, which its strike holds past GitHub's own wait",
		prepare: func(_ *testing.T, _ *ratelimit.Store, fake *limitGitHub) {
			fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) { githubtest.WriteSecondaryLimit(w, "1") }})
		},
		request: query,
		sent:    true,
		cause: func(fake *limitGitHub, err error) string {
			if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Scope != InstallationScope(7) || limited.Wait <= time.Second {
				return fmt.Sprintf("(want GitHub's 403 as a secondary limit struck under %s past GitHub's own second, got %v)", InstallationScope(7), err)
			}
			return "POST " + fake.server.URL + "/graphql: " + err.Error()
		},
	}, {
		name:    "a query GitHub answers",
		prepare: func(*testing.T, *ratelimit.Store, *limitGitHub) {},
		request: query,
		sent:    true,
		cause:   func(*limitGitHub, error) string { return "" },
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			limits := ratelimit.New(storetest.Open(t).Pool)
			client := fake.newClient(t, WithLimits(limits))
			token, err := client.Token(context.Background(), 7)
			if err != nil {
				t.Fatalf("token: %v", err)
			}
			tc.prepare(t, limits, fake)
			requests := fake.count()

			ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
			err = tc.request(ctx, client, token)
			sentRequests := 0
			if tc.sent {
				sentRequests = 1
			}
			if got := fake.count() - requests; got != sentRequests {
				t.Fatalf("GitHub got %d requests, want %d", got, sentRequests)
			}
			want := tc.cause(fake, err)
			sent, failed, cause := attempt.Outcome()
			if sent != tc.sent || failed != (want != "") || cause != want {
				t.Fatalf("the request answered %v: sent %v, failed %v, cause %q; want sent %v and cause %q", err, sent, failed, cause, tc.sent, want)
			}
			for _, text := range tc.absent {
				if strings.Contains(cause, text) {
					t.Fatalf("the cause %q holds %q, which is GitHub's answer and names no limit", cause, text)
				}
			}
		})
	}
}

// A limit GitHub answered a query with at 200 is noted with GitHub's wording of the limit alone,
// whatever builds the note: the body of such an answer is the query's data, which GET /healthz
// would serve with no credential. GraphQLRateLimit builds such a limit with that wording and no
// Body, and limitNoted, the client's note of a limit GitHub answered, which GraphQL
// notes every limit it reads with (TestEveryRateLimitARequestMeetsIsNotedOnItsAttempt), carries
// the limit's text; here it is given each limit as GraphQLRateLimit reads it from the header and
// the body the query was answered with. At any other status the body is GitHub's refusal, which
// Body and the note carry whole, and a refusal with no body leaves the note ending at the wait.
func TestALimitNotedAt200NeverCarriesTheQuerysData(t *testing.T) {
	const marker = "a-private-repositorys-own-data-4324"
	const target = "https://api.github.com/graphql"
	rows := []struct {
		name    string
		status  int
		header  http.Header
		body    string
		wording string
	}{{
		name:    "the last point spent, with the query's data",
		status:  http.StatusOK,
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1800000000"}},
		body:    `{"data":{"viewer":{"login":"` + marker + `"}}}`,
		wording: "X-RateLimit-Remaining: 0; X-RateLimit-Reset: 1800000000",
	}, {
		name:    "a secondary limit beside the query's data",
		status:  http.StatusOK,
		body:    `{"data":{"viewer":{"login":"` + marker + `"}},"errors":[{"message":"You have exceeded a secondary rate limit."}]}`,
		wording: "You have exceeded a secondary rate limit.",
	}, {
		name:    "the limit's type in the query's data, beside another error",
		status:  http.StatusOK,
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}},
		body:    `{"data":{"t":"RATE_LIMITED ` + marker + `"},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository with the name 'acme/x'."}]}`,
		wording: "X-RateLimit-Remaining: 0",
	}, {
		name:    "GitHub's refusal at 403",
		status:  http.StatusForbidden,
		body:    `{"message":"You have exceeded a secondary rate limit."}`,
		wording: `{"message":"You have exceeded a secondary rate limit."}`,
	}, {
		name:   "a refusal with no body",
		status: http.StatusTooManyRequests,
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			limited, _ := GraphQLRateLimit(row.status, row.header, []byte(row.body))
			body, wording := row.wording, ""
			if row.status/100 == 2 {
				body, wording = "", row.wording
			}
			if limited == nil || limited.Status != row.status || limited.Body != body || limited.wording != wording {
				t.Fatalf("GraphQLRateLimit read %v, want a limit at %d whose Body is %q and whose wording is %q", limited, row.status, body, wording)
			}
			want := fmt.Sprintf("POST %s: rate-limited by GitHub (status %d), next request in %s", target, row.status, limited.Wait)
			if row.wording != "" {
				want += ": " + row.wording
			}
			if cause := limitNoted(http.MethodPost, target, limited).Error(); cause != want || strings.Contains(cause, marker) {
				t.Fatalf("the note reads %q, want %q, which holds nothing of the query's data", cause, want)
			}
		})
	}
}

// RateLimitError is an exported struct any package can build, and its
// text reaches GET /healthz as a cause, served with no credential, however a loop wraps and notes
// it. At a 2xx status a Body is the data the request asked for -- a private repository's, or an
// installation token the mint answers 201 with -- so neither the error's text nor the client's
// note of it (limitNoted) carries Body there, whoever filled it. At 403 Body is GitHub's refusal,
// which the text and both notes end with, so no row passes by printing no body anywhere.
func TestARateLimitErrorAt2xxPrintsNoBodyWhoeverBuildsIt(t *testing.T) {
	const marker = "ghs_an-installation-token-4324"
	const refusal = `{"message":"API rate limit exceeded for installation ID 7."}`
	const target = "https://api.github.com/app/installations/7/access_tokens"
	rows := []struct {
		status int
		body   string
		detail string
	}{
		{status: http.StatusOK, body: marker},
		{status: http.StatusCreated, body: marker},
		{status: http.StatusNoContent, body: marker},
		{status: http.StatusForbidden, body: refusal, detail: refusal},
	}
	for _, row := range rows {
		t.Run(strconv.Itoa(row.status), func(t *testing.T) {
			limited := &RateLimitError{Status: row.status, Wait: time.Minute, Body: row.body}
			want := fmt.Sprintf("rate-limited by GitHub (status %d), next request in 1m0s", row.status)
			if row.detail != "" {
				want += ": " + row.detail
			}
			if text := limited.Error(); text != want || strings.Contains(text, marker) {
				t.Fatalf("the limit reads %q, want %q, which holds no 2xx body", text, want)
			}

			ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
			githubreads.NoteFailure(ctx, limited)
			if _, failed, cause := attempt.Outcome(); !failed || cause != want || strings.Contains(cause, marker) {
				t.Fatalf("the attempt failed %v with the cause %q, want the limit's text %q, which holds no 2xx body", failed, cause, want)
			}

			noted := "POST " + target + ": " + want
			ctx, attempt = githubreads.Begin(context.Background(), githubreads.CIReconcile)
			githubreads.NoteFailure(ctx, limitNoted(http.MethodPost, target, limited))
			if _, failed, cause := attempt.Outcome(); !failed || cause != noted || strings.Contains(cause, marker) {
				t.Fatalf("the attempt failed %v with the client's note %q, want %q, which holds no 2xx body", failed, cause, noted)
			}
		})
	}
}

// A loop notes the error it gave up on in words of its own around it (delivery's recordRead,
// "<step>: %w"), and where that note is the first on its attempt, before any note the client
// makes, the error's own text is the cause GET /healthz serves with no credential. A limit GitHub
// answered a query with at 200 is such an error, and the body of that answer is the query's data.
// The error holds GitHub's wording of the limit in place of that body, so neither
// its text nor the cause carries the data whichever note comes first, and the loop still finds
// the limit and its wait in the chain.
func TestA200LimitALoopNotesWrappedBeforeTheClientNeverCarriesTheQuerysData(t *testing.T) {
	const marker = "a-private-repositorys-own-data-4324"
	const step = "reconcile merged pull requests"
	rows := []struct {
		name    string
		header  http.Header
		body    string
		wording string
	}{{
		name:    "the last point spent, with the query's data",
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}},
		body:    `{"data":{"search":{"nodes":[{"title":"` + marker + `"}]}}}`,
		wording: "X-RateLimit-Remaining: 0",
	}, {
		name:    "a secondary limit beside the query's data",
		header:  http.Header{},
		body:    `{"data":{"search":{"nodes":[{"title":"` + marker + `"}]}},"errors":[{"message":"You have exceeded a secondary rate limit."}]}`,
		wording: "You have exceeded a secondary rate limit.",
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			limited, _ := GraphQLRateLimit(http.StatusOK, row.header, []byte(row.body))
			if limited == nil {
				t.Fatalf("GraphQLRateLimit read no limit in %s", row.body)
			}
			err := fmt.Errorf("%s: %w", step, limited)
			ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
			githubreads.NoteFailure(ctx, err)

			want := fmt.Sprintf("%s: rate-limited by GitHub (status 200), next request in %s: %s", step, limited.Wait, row.wording)
			if text := err.Error(); text != want || strings.Contains(text, marker) {
				t.Fatalf("the wrapped limit reads %q, want %q, which holds nothing of the query's data", text, want)
			}
			if _, failed, cause := attempt.Outcome(); !failed || cause != want || strings.Contains(cause, marker) {
				t.Fatalf("the attempt failed %v with the cause %q, want the loop's note %q, which holds nothing of the query's data", failed, cause, want)
			}
			if found, ok := AsRateLimit(err); !ok || found.Wait != limited.Wait || found.Wait <= 0 {
				t.Fatalf("the wrapped error %v holds no limit with GitHub's wait %s", err, limited.Wait)
			}
		})
	}
}

// GitHub budgets an installation, not a process. A limit one process meets reading under an
// installation's token holds the other process's reads under that installation, with no request,
// and leaves the App's own calls alone; once the limit's end has passed, the other reads again.
//
// Whether it holds the other process's GraphQL queries too depends on the limit. GitHub budgets an
// installation's REST calls apart from its GraphQL points ("The REST API also has a separate
// primary rate limit", https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api),
// so a primary REST limit, answered 403 or 429, leaves the queries going. A secondary limit,
// which GitHub shares between the two, holds them for its own wait, however long a primary REST
// limit beside it lasts; GitHub's secondary wording makes a limit secondary with no requests
// remaining too. A limit whose kind no reader can tell, one the build before this one recorded,
// holds them as well. That build reads the installation's row before its REST calls and its
// queries, and a limit of either kind that this build records holds it there.
//
// Each row runs twice: on an empty ledger, and on a row of the installation that the build before
// this one recorded and whose limit has passed, as a roll can leave it. A passed limit of unknown
// kind holds nothing. A live one holds B's query whatever this build met: the build before this
// one records it while A's 429 primary limit is on its way, or after it is recorded.
func TestAnInstallationsLimitMetByOneProcessHoldsTheOthersReads(t *testing.T) {
	const query = "query { viewer { login } }"
	const path = "/repos/acme/web/pulls/1"
	secondary := func(remaining bool) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			if remaining {
				w.Header().Set("X-RateLimit-Remaining", "0")
			}
			githubtest.WriteSecondaryLimit(w, stagedRetryAfter)
		}
	}
	primary429 := func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", stagedRetryAfter)
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	}
	for _, row := range []struct {
		name      string
		meet      func(t *testing.T, fake *limitGitHub, database *store.Store, a *Client, tokenA string)
		queries   bool
		queryWait time.Duration
	}{{
		name: "a primary limit on a REST read",
		meet: func(t *testing.T, fake *limitGitHub, _ *store.Store, a *Client, tokenA string) {
			fake.limit(path)
			readLimited(t, a, tokenA, http.StatusForbidden)
		},
		queries: true,
	}, {
		name: "a primary limit GitHub answers 429",
		meet: func(t *testing.T, fake *limitGitHub, _ *store.Store, a *Client, tokenA string) {
			fake.limitWith(path, primary429)
			readLimited(t, a, tokenA, http.StatusTooManyRequests)
		},
		queries: true,
	}, {
		name: "a secondary limit on a REST read",
		meet: func(t *testing.T, fake *limitGitHub, _ *store.Store, a *Client, tokenA string) {
			fake.limitWith(path, secondary(false))
			readLimited(t, a, tokenA, http.StatusForbidden)
		},
	}, {
		name: "a secondary limit on a REST read with no requests remaining",
		meet: func(t *testing.T, fake *limitGitHub, _ *store.Store, a *Client, tokenA string) {
			fake.limitWith(path, secondary(true))
			readLimited(t, a, tokenA, http.StatusForbidden)
		},
	}, {
		name: "a primary limit on a REST read, then a shorter secondary limit on a query",
		meet: func(t *testing.T, fake *limitGitHub, _ *store.Store, a *Client, tokenA string) {
			fake.limit(path)
			readLimited(t, a, tokenA, http.StatusForbidden)
			fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) { githubtest.WriteSecondaryLimit(w, "600") }})
			_, _, _, err := a.GraphQL(context.Background(), tokenA, query, nil)
			if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Wait > 600*time.Second {
				t.Fatalf("A's query inside the primary REST limit: err = %v, want GitHub's secondary limit of at most 600s, not the REST limit's", err)
			}
		},
		queryWait: 600 * time.Second,
	}, {
		name: "a limit the build before this one recorded",
		meet: func(t *testing.T, _ *limitGitHub, database *store.Store, _ *Client, _ string) {
			ratelimittest.RecordAsTheEarlierRelease(t, database.Pool, InstallationScope(7), stagedAhead)
		},
	}, {
		name: "a primary limit GitHub answers 429 while a limit the build before this one recorded is live",
		meet: func(t *testing.T, fake *limitGitHub, database *store.Store, a *Client, tokenA string) {
			fake.limitWith(path, func(w http.ResponseWriter) {
				ratelimittest.RecordAsTheEarlierRelease(t, database.Pool, InstallationScope(7), stagedAhead)
				primary429(w)
			})
			readLimited(t, a, tokenA, http.StatusTooManyRequests)
		},
	}, {
		name: "a primary limit GitHub answers 429, then a limit the build before this one recorded",
		meet: func(t *testing.T, fake *limitGitHub, database *store.Store, a *Client, tokenA string) {
			fake.limitWith(path, primary429)
			readLimited(t, a, tokenA, http.StatusTooManyRequests)
			ratelimittest.RecordAsTheEarlierRelease(t, database.Pool, InstallationScope(7), stagedAhead)
		},
	}} {
		for _, passed := range []bool{false, true} {
			name := row.name
			if passed {
				name += ", over a limit the build before this one recorded that passed"
			}
			t.Run(name, func(t *testing.T) {
				fake := startLimitGitHub(t)
				database, a, b := twoProcesses(t, fake)
				ctx := context.Background()
				tokenA, err := a.Token(ctx, 7)
				if err != nil {
					t.Fatalf("A's token: %v", err)
				}
				tokenB, err := b.Token(ctx, 7)
				if err != nil {
					t.Fatalf("B's token: %v", err)
				}
				if passed {
					ratelimittest.RecordAsTheEarlierRelease(t, database.Pool, InstallationScope(7), time.Minute)
					ratelimittest.PassLimits(t, database)
				}

				row.meet(t, fake, database, a, tokenA)
				_, _, _, err = b.Read(ctx, tokenB, "/repos/acme/web/issues/2")
				requireHeld(t, err, "B's read under the same installation")
				read, _ := AsRateLimit(err)
				_, status, _, err := b.GraphQL(ctx, tokenB, query, nil)
				queries := 0
				if row.queries {
					queries = 1
					if err != nil || status != http.StatusOK {
						t.Fatalf("B's query inside a primary REST limit: status %d, %v; want GitHub's 200", status, err)
					}
				} else {
					requireHeld(t, err, "B's query under the same installation")
				}
				if held, _ := AsRateLimit(err); row.queryWait > 0 && (held.Wait > row.queryWait || read.Wait <= row.queryWait) {
					t.Fatalf("B's query is held %s and its REST read %s; want the query held at most the secondary limit's %s, and the read longer",
						held.Wait, read.Wait, row.queryWait)
				}
				if recorded := ratelimittest.RecordedSharedWait(t, database, InstallationScope(7)); row.queryWait > 0 && recorded != row.queryWait {
					t.Fatalf("the installation's shared end was recorded with a wait of %s; want exactly the secondary limit's %s", recorded, row.queryWait)
				}
				if got, sent := fake.count("Bearer "+tokenB), fake.count("POST /graphql", "Bearer "+tokenB); got != queries || sent != queries {
					t.Fatalf("GitHub got %d requests under B's token inside the installation's limit, %d of them queries; want %d, a query", got, sent, queries)
				}
				if wait := ratelimittest.WaitAsTheEarlierRelease(t, database, InstallationScope(7)); wait <= 0 {
					t.Fatalf("the build before this one reads a wait of %s on the installation's row; want the limit, which holds its REST calls and queries", wait)
				}
				if _, err := b.ListInstallations(ctx); err != nil {
					t.Fatalf("B's App call inside an installation's limit: %v, want GitHub's answer", err)
				}

				fake.limit("")
				ratelimittest.PassLimits(t, database)
				if _, status, _, err := b.Read(ctx, tokenB, "/repos/acme/web/issues/2"); err != nil || status != http.StatusOK {
					t.Fatalf("B's read once the limit passed: status %d, %v; want GitHub's 200", status, err)
				}
				if got := fake.count("GET /repos/acme/web/issues/2 Bearer " + tokenB); got != 1 {
					t.Fatalf("GitHub got B's read %d times once the limit passed, want once", got)
				}
			})
		}
	}
}

func readLimited(t *testing.T, a *Client, token string, status int) {
	t.Helper()
	if _, got, _, err := a.Read(context.Background(), token, "/repos/acme/web/pulls/1"); err != nil || got != status {
		t.Fatalf("A's limited read: status %d, %v; want GitHub's %d", got, err, status)
	}
}

// A token stays under its installation's limit until it expires, whatever mints after it: a
// caller still holding the token from before another caller refreshed the installation's (an
// architecture import mid-sync) is held by the installation's limit, with no request.
func TestATokenMintedBeforeARefreshStaysUnderItsInstallationsLimit(t *testing.T) {
	fake := startLimitGitHub(t)
	_, a, b := twoProcesses(t, fake)
	clock := &testClock{now: time.Now()}
	a.now = clock.Now
	ctx := context.Background()
	held, err := a.Token(ctx, 7)
	if err != nil {
		t.Fatalf("A's first token: %v", err)
	}
	clock.advance(time.Hour - tokenExpirySlack + time.Minute)
	refreshed, err := a.Token(ctx, 7)
	if err != nil || refreshed == held {
		t.Fatalf("A's refreshed token %q (first %q), %v; want a new token", refreshed, held, err)
	}
	tokenB, err := b.Token(ctx, 7)
	if err != nil {
		t.Fatalf("B's token: %v", err)
	}

	fake.limit("/repos/acme/web/pulls/1")
	if _, status, _, err := b.Read(ctx, tokenB, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("B's limited read: status %d, %v; want GitHub's 403", status, err)
	}
	_, _, _, err = a.Read(ctx, held, "/repos/acme/web/issues/2")
	requireHeld(t, err, "A's read under the token minted before the refresh")
	_, _, _, err = a.Read(ctx, refreshed, "/repos/acme/web/issues/2")
	requireHeld(t, err, "A's read under the refreshed token")
	if got := fake.count("Bearer " + held); got != 0 {
		t.Fatalf("GitHub got %d requests under the token minted before the refresh inside the installation's limit, want none", got)
	}
}

// Two callers that find no token for an installation at once both mint, and each token is under
// the installation's limit: the second mint to land does not drop the first's scope. GitHub holds
// the first mint until the second arrives, however late a loaded machine starts the second, so
// A's calls end at the shared wait's give-up (githubtest.RequestDeadlineAtTheGiveUp), not at
// RequestTimeout, which would end the held mint as GitHub's failure.
func TestTwoConcurrentFirstMintsForOneInstallationAreBothUnderItsLimit(t *testing.T) {
	fake := startLimitGitHub(t)
	_, a, b := twoProcesses(t, fake, WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	ctx := context.Background()
	fake.holdMints(2)
	tokens := make([]string, 2)
	errs := make([]error, 2)
	var minting sync.WaitGroup
	for i := range tokens {
		minting.Go(func() { tokens[i], errs[i] = a.Token(ctx, 7) })
	}
	minted := make(chan struct{})
	go func() {
		minting.Wait()
		close(minted)
	}()
	testwait.Receive(t, "both of A's concurrent mints to answer, which GitHub holds until two have arrived", minted)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("A's concurrent mint %d: %v", i, err)
		}
	}
	if got := fake.count("POST /app/installations/7/access_tokens"); got != 2 {
		t.Fatalf("mints that reached GitHub = %d, want both callers' (tokens %q)", got, tokens)
	}
	tokenB, err := b.Token(ctx, 7)
	if err != nil {
		t.Fatalf("B's token: %v", err)
	}

	fake.limit("/repos/acme/web/pulls/1")
	if _, status, _, err := b.Read(ctx, tokenB, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("B's limited read: status %d, %v; want GitHub's 403", status, err)
	}
	for _, token := range tokens {
		_, _, _, err = a.Read(ctx, token, "/repos/acme/web/issues/2")
		requireHeld(t, err, "A's read under the token "+token)
		if got := fake.count("Bearer " + token); got != 0 {
			t.Fatalf("GitHub got %d requests under %s inside the installation's limit, want none", got, token)
		}
	}
}

// The client remembers a token's installation only until the token expires: the next mint forgets
// every expired token, of any installation, so a long-running process holds no more than the
// tokens still valid.
func TestAnExpiredTokensInstallationIsForgottenAtTheNextMint(t *testing.T) {
	fake := startLimitGitHub(t)
	client := fake.newClient(t)
	clock := &testClock{now: time.Now()}
	client.now = clock.Now
	ctx := context.Background()
	var expired []string
	for _, installation := range []int64{7, 9} {
		token, err := client.Token(ctx, installation)
		if err != nil {
			t.Fatalf("token for installation %d: %v", installation, err)
		}
		expired = append(expired, token)
	}
	clock.advance(time.Hour + time.Minute)
	current, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("token past the first ones' expiry: %v", err)
	}
	for _, token := range expired {
		if scope := client.TokenScope(token); scope != "" {
			t.Fatalf("expired token %s still answers scope %q", token, scope)
		}
	}
	if scope := client.TokenScope(current); scope != InstallationScope(7) {
		t.Fatalf("current token's scope = %q, want %q", scope, InstallationScope(7))
	}
}

// A limit one process meets on the App's own calls (installation lookups, token mints, the
// installation list) holds the other process's App calls, with no request. A rate-limited mint is
// the typed *RateLimitError, so every caller tells it from a refusal.
func TestTheAppsLimitMetByOneProcessHoldsTheOthersAppCalls(t *testing.T) {
	fake := startLimitGitHub(t)
	database, a, b := twoProcesses(t, fake)
	ctx := context.Background()
	tokenB, err := b.Token(ctx, 7)
	if err != nil {
		t.Fatalf("B's token: %v", err)
	}

	fake.limit("/app/installations/9/access_tokens")
	_, err = a.Token(ctx, 9)
	if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Status != http.StatusForbidden || limited.Wait != time.Hour {
		t.Fatalf("A's limited mint: err = %v, want GitHub's own 403 as a *RateLimitError of an hour", err)
	}
	requests := fake.count()
	_, err = b.Token(ctx, 9)
	requireHeld(t, err, "B's token mint")
	_, err = b.ListInstallations(ctx)
	requireHeld(t, err, "B's installation list")
	_, err = b.Installation(ctx, "acme", "web")
	requireHeld(t, err, "B's installation lookup")
	if got := fake.count(); got != requests {
		t.Fatalf("GitHub got %d more requests inside the App's limit, want none", got-requests)
	}
	if _, status, _, err := b.Read(ctx, tokenB, "/repos/acme/web/issues/2"); err != nil || status != http.StatusOK {
		t.Fatalf("B's read under an installation's token inside the App's limit: status %d, %v; want GitHub's 200", status, err)
	}

	fake.limit("")
	ratelimittest.PassLimits(t, database)
	if _, err := b.Token(ctx, 9); err != nil {
		t.Fatalf("B's token mint once the limit passed: %v", err)
	}
	if installations, err := b.ListInstallations(ctx); err != nil || len(installations) != 1 {
		t.Fatalf("B's installation list once the limit passed: %v, %v", installations, err)
	}
}

type endingLimits struct {
	Limits
	end context.CancelFunc
}

func (l endingLimits) Record(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	l.end()
	return l.Limits.Record(ctx, scope, wait, cause)
}

func (l endingLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	l.end()
	return l.Limits.RecordRESTPrimary(ctx, scope, wait, cause)
}

// A limit GitHub answers reaches the ledger every process shares even when its caller's time
// ends while it is recorded. The answer is a fact about the App's budget, not about the caller,
// and a limit left out of the ledger lets every other process ask GitHub inside it.
func TestALimitGitHubAnsweredIsRecordedWhenTheCallersTimeEnds(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	ctx, end := context.WithCancel(context.Background())
	defer end()
	a := fake.newClient(t, WithLimits(endingLimits{Limits: ratelimit.New(database.Pool), end: end}))
	b := fake.newClient(t, WithLimits(ratelimit.New(storetest.SecondProcess(t, database).Pool)))

	fake.limit("/app/installations/9/access_tokens")
	_, err := a.Token(ctx, 9)
	if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Status != http.StatusForbidden {
		t.Fatalf("A's limited mint: err = %v, want GitHub's own 403 as a *RateLimitError", err)
	}
	if ctx.Err() == nil {
		t.Fatal("A's context did not end while the limit was recorded, so this test proves nothing")
	}
	requests := fake.count()
	_, err = b.Token(context.Background(), 9)
	requireHeld(t, err, "B's token mint after A's time ended as A recorded the limit")
	if got := fake.count(); got != requests {
		t.Fatalf("GitHub got %d more requests inside the limit A met, want none", got-requests)
	}
}

// The webhook redelivery sweep's own backoff doubles to 64 minutes under its own scope; the App's
// token mints obey only GitHub's own wait, so a strike against redelivery never holds them.
func TestARedeliveryStrikeDoesNotHoldATokenMint(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	ctx := context.Background()
	for range 7 {
		if _, err := limits.Strike(ctx, "redelivery", time.Minute, githubrate.CauseOwnBackoff); err != nil {
			t.Fatalf("strike: %v", err)
		}
	}
	client := fake.newClient(t, WithLimits(limits))
	if _, err := client.Token(ctx, 7); err != nil {
		t.Fatalf("token mint under a redelivery backoff: %v", err)
	}
	if got := fake.count("POST /app/installations/7/access_tokens"); got != 1 {
		t.Fatalf("token mints that reached GitHub = %d, want 1", got)
	}
}

// A shared limit that cannot be read leaves the request to GitHub, whose own answer still limits
// it: the database failing never stops every GitHub call.
func TestAnUnreadableLimitLetsTheRequestGo(t *testing.T) {
	fake := startLimitGitHub(t)
	gone := storetest.SecondProcess(t, storetest.Open(t))
	testwait.Returns(t, "every connection of the second process's pool to come back, so the pool closes", gone.Pool.Close)
	client := fake.newClient(t, WithLimits(ratelimit.New(gone.Pool)))
	if _, err := client.Token(context.Background(), 7); err != nil {
		t.Fatalf("token mint with the limits unreadable: %v", err)
	}
	if got := fake.count("POST /app/installations/7/access_tokens"); got != 1 {
		t.Fatalf("token mints that reached GitHub = %d, want 1", got)
	}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A repository's installation is remembered for installationsCacheTTL and no longer: an App moved
// to another installation is found by every process within ten minutes, not only once a token for
// the old installation fails to mint (it still mints here: the old installation exists).
func TestARepositorysInstallationIsLookedUpAgainAfterTheTTL(t *testing.T) {
	fake := startLimitGitHub(t)
	client := fake.newClient(t)
	clock := &testClock{now: time.Now()}
	client.now = clock.Now
	ctx := context.Background()

	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil || !strings.HasPrefix(token, "ghs_7_") {
		t.Fatalf("first token %q, %v; want installation 7's", token, err)
	}
	fake.moveInstallation(8)
	clock.advance(installationsCacheTTL - time.Minute)
	if token, err := client.RepositoryToken(ctx, "acme", "web"); err != nil || !strings.HasPrefix(token, "ghs_7_") {
		t.Fatalf("token inside the TTL %q, %v; want installation 7's, from the remembered installation", token, err)
	}
	if got := fake.count("GET /repos/acme/web/installation"); got != 1 {
		t.Fatalf("installation lookups inside the TTL = %d, want 1", got)
	}

	clock.advance(2 * time.Minute)
	if token, err := client.RepositoryToken(ctx, "acme", "web"); err != nil || !strings.HasPrefix(token, "ghs_8_") {
		t.Fatalf("token past the TTL %q, %v; want installation 8's, looked up again", token, err)
	}
	if got := fake.count("GET /repos/acme/web/installation"); got != 2 {
		t.Fatalf("installation lookups past the TTL = %d, want 2", got)
	}
}

// As a precaution, Dispatch pauses every installation's GraphQL reads for GitHub's indicated
// wait after an installation meets a secondary limit. This is not a claim about GitHub's scope.
// Without the shared cooldown, B's request with installation 8's token would be sent.
func TestASecondaryLimitHoldsEveryReadersQueries(t *testing.T) {
	wording := `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`
	for _, row := range []struct {
		name   string
		answer graphQLAnswer
		wait   time.Duration
	}{
		{"with a retry-after", graphQLAnswer{status: http.StatusOK, header: map[string]string{"Retry-After": stagedRetryAfter}, body: wording}, time.Hour},
		{"worded alone", graphQLAnswer{status: http.StatusForbidden, body: wording}, time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			database, a, b := twoProcesses(t, fake)
			ctx := context.Background()
			tokenA, err := a.Token(ctx, 7)
			if err != nil {
				t.Fatalf("A's token: %v", err)
			}
			tokenB, err := b.Token(ctx, 8)
			if err != nil {
				t.Fatalf("B's token: %v", err)
			}
			fake.answerGraphQL(row.answer)
			if _, _, _, err := a.GraphQL(ctx, tokenA, "query { viewer { login } }", nil); err == nil {
				t.Fatal("A's query met no limit; want GitHub's secondary limit")
			}
			if wait := ratelimittest.RecordedWait(t, database, GraphQLScope); wait < row.wait-time.Minute/2 || wait > row.wait+time.Minute/2 {
				t.Fatalf("the App's scope %s holds %s, want about %s, GitHub's own wait", GraphQLScope, wait, row.wait)
			}
			fake.answerGraphQL(graphQLAnswer{status: http.StatusOK, body: `{"data":{"viewer":{"login":"dispatch"}}}`})
			sent := fake.count("POST /graphql", tokenB)
			_, _, _, err = b.GraphQL(ctx, tokenB, "query { viewer { login } }", nil)
			requireHeld(t, err, "B's query with installation 8's token inside A's secondary limit")
			if got := fake.count("POST /graphql", tokenB); got != sent {
				t.Fatalf("GitHub got %d queries with installation 8's token inside the secondary limit, want none", got-sent)
			}
		})
	}
}

type countedLimits struct {
	holdingLimits
	looks   atomic.Int64
	stalled bool
	readErr error
}

func (l *countedLimits) Held(ctx context.Context, scope string) ([]limitstate.Limit, error) {
	l.looks.Add(1)
	if l.readErr != nil {
		return nil, l.readErr
	}
	return l.holdingLimits.Held(ctx, scope)
}

func (l *countedLimits) SharedInForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	l.looks.Add(1)
	return l.holdingLimits.SharedInForce(ctx, scopes...)
}

func (l *countedLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	if l.stalled {
		<-ctx.Done()
		return limitstate.Limit{}, ctx.Err()
	}
	limit, err := l.holdingLimits.RecordRESTPrimary(ctx, scope, wait, cause)
	limit.RESTOnly = true
	return limit, err
}

func inMemoryLimitedClient(t *testing.T, pemText string, options ...Option) (*limitGitHub, *countedLimits, *Client) {
	t.Helper()
	fake, limits := &limitGitHub{installationID: 7}, &countedLimits{}
	client, err := New(&auth.AppConfig{ClientID: "Iv1.limits", PEM: pemText}, "https://github.test",
		append([]Option{WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake}}), WithLimits(limits)}, options...)...)
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return fake, limits, client
}

func waitForRESTTurn(t *testing.T, reads ...func(context.Context) error) (turn func(), answers <-chan error) {
	t.Helper()
	var waiting atomic.Int64
	granted := make(chan struct{})
	turn = sync.OnceFunc(func() { close(granted) })
	t.Cleanup(turn)
	permitted := WithRESTRequestPermit(t.Context(), func(context.Context) error {
		waiting.Add(1)
		<-granted
		return nil
	})
	answered := make(chan error, len(reads))
	for _, read := range reads {
		go func() { answered <- read(permitted) }()
	}
	synctest.Wait()
	if got := waiting.Load(); got != int64(len(reads)) {
		t.Fatalf("%d reads wait for their REST turn, want all %d past their own look in the ledger", got, len(reads))
	}
	return turn, answered
}

func refusedCalls(tally *githubrate.Accumulator, message string) int {
	refused := 0
	callers, _ := tally.Take(message)
	for _, caller := range callers {
		for _, counted := range caller.Calls {
			if counted.StatusClass == githubrate.StatusRefused {
				refused += counted.Count
			}
		}
	}
	return refused
}

type learnHold func(t *testing.T, fake *limitGitHub, limits *countedLimits, client *Client, token string)

func learnRESTLimit(answer func(http.ResponseWriter)) learnHold {
	return func(t *testing.T, fake *limitGitHub, _ *countedLimits, client *Client, token string) {
		t.Helper()
		fake.limitWith("/repos/acme/web/pulls/1", answer)
		readLimited(t, client, token, http.StatusForbidden)
	}
}

func learnQueryLimit(answer graphQLAnswer, scope string) learnHold {
	return func(t *testing.T, fake *limitGitHub, _ *countedLimits, client *Client, token string) {
		t.Helper()
		fake.answerGraphQL(answer)
		_, _, _, err := client.GraphQL(t.Context(), token, "query { viewer { login } }", nil)
		if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Scope != scope {
			t.Fatalf("the limited query: err = %v, want GitHub's own limit of %s", err, scope)
		}
	}
}

func learnAppLimit(t *testing.T, fake *limitGitHub, _ *countedLimits, client *Client, _ string) {
	t.Helper()
	fake.limit("/app/installations/9/access_tokens")
	_, err := client.Token(t.Context(), 9)
	if limited, ok := AsRateLimit(err); !ok || limited.Held {
		t.Fatalf("the limited mint: err = %v, want GitHub's own limit of the App", err)
	}
}

func secondaryLimitFor(seconds string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { githubtest.WriteSecondaryLimit(w, seconds) }
}

func TestAHoldAClientLearnsStopsItsCallsThatWaitForARESTTurn(t *testing.T) {
	t.Parallel()
	const waiting = 8
	_, pemText := githubtest.Key(t)
	installation, app := InstallationScope(7), githubrate.AppKey("Iv1.limits")
	read := func(ctx context.Context, client *Client, token string, number int) error {
		_, _, _, err := client.Read(ctx, token, fmt.Sprintf("/repos/acme/web/issues/%d", number))
		return err
	}
	readPastPrimary := func(ctx context.Context, client *Client, token string, number int) error {
		_, _, _, err := client.ReadPastHold(ctx, token, fmt.Sprintf("/repos/acme/web/issues/%d", number))
		return err
	}
	lookUp := func(ctx context.Context, client *Client, _ string, _ int) error {
		_, err := client.Installation(ctx, "acme", "web")
		return err
	}
	for _, row := range []struct {
		name           string
		learn          learnHold
		passed         time.Duration
		call           func(ctx context.Context, client *Client, token string, number int) error
		scope, message string
	}{{
		name:  "GitHub answers a REST read with its primary limit",
		learn: learnRESTLimit(nil),
		call:  read, scope: installation, message: "7",
	}, {
		name:  "GitHub answers a REST read with its secondary limit",
		learn: learnRESTLimit(secondaryLimitFor(stagedRetryAfter)),
		call:  read, scope: installation, message: "7",
	}, {
		name:  "GitHub answers a query with its secondary limit",
		learn: learnQueryLimit(graphQLAnswer{write: secondaryLimitFor(stagedRetryAfter)}, installation),
		call:  read, scope: installation, message: "7",
	}, {
		name: "a read finds the limit another process recorded",
		learn: func(t *testing.T, _ *limitGitHub, limits *countedLimits, client *Client, token string) {
			limits.held = installation
			_, _, _, err := client.Read(t.Context(), token, "/repos/acme/web/pulls/1")
			requireHeld(t, err, "the read that finds the other process's limit")
		},
		call: read, scope: installation, message: "7",
	}, {
		name: "a shorter secondary limit follows a primary limit that lasts",
		learn: func(t *testing.T, fake *limitGitHub, limits *countedLimits, client *Client, token string) {
			learnRESTLimit(nil)(t, fake, limits, client, token)
			learnQueryLimit(graphQLAnswer{write: secondaryLimitFor("600")}, installation)(t, fake, limits, client, token)
		},
		passed: 11 * time.Minute,
		call:   read, scope: installation, message: "7",
	}, {
		name:  "GitHub's secondary limit stops the reads sent past a primary limit",
		learn: learnRESTLimit(secondaryLimitFor(stagedRetryAfter)),
		call:  readPastPrimary, scope: installation, message: "7",
	}, {
		name:  "GitHub answers a token mint with the App's limit",
		learn: learnAppLimit,
		call:  lookUp, scope: AppScope, message: app,
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				tally, counter := githubrate.NewAccumulator(), githubrate.NewCounter()
				counter.SetAccumulator(tally, false)
				fake, limits, client := inMemoryLimitedClient(t, pemText, WithRateCounter(counter))
				token, err := client.Token(t.Context(), 7)
				if err != nil {
					t.Fatalf("installation 7's token: %v", err)
				}
				calls := make([]func(context.Context) error, waiting)
				for i := range calls {
					calls[i] = func(ctx context.Context) error { return row.call(ctx, client, token, i+1) }
				}
				turn, answers := waitForRESTTurn(t, calls...)

				row.learn(t, fake, limits, client, token)
				time.Sleep(row.passed)
				tally.Take(row.message)
				sent, looked := fake.count(), limits.looks.Load()
				turn()
				synctest.Wait()

				if got := fake.count() - sent; got != 0 {
					t.Errorf("GitHub got %d of the %d calls whose REST turn came inside the limit their client had learned, want none", got, waiting)
				}
				if got := limits.looks.Load() - looked; got != 0 {
					t.Errorf("the calls looked in the shared ledger %d times after their REST turn, want none", got)
				}
				if refused := refusedCalls(tally, row.message); refused != waiting {
					t.Errorf("the message of %s counts %d refused calls, want the %d whose REST turn came inside the limit", row.message, refused, waiting)
				}
				for range waiting {
					err := <-answers
					requireHeld(t, err, "a call whose REST turn came inside the limit")
					if limited, _ := AsRateLimit(err); limited.Scope != row.scope {
						t.Errorf("the held call names scope %q, want %q", limited.Scope, row.scope)
					}
				}
			})
		})
	}
}

func TestAWindowRefusalStopsOnlyMatchingReadsWaitingForARESTTurn(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake, limits, client := inMemoryLimitedClient(t, pemText, WithRateCounter(githubrate.NewCounter()))
		token, err := client.Token(t.Context(), 7)
		if err != nil {
			t.Fatal(err)
		}
		x, y := time.Now().Add(30*time.Minute), time.Now().Add(50*time.Minute)
		fake.windows = githubratetest.NewRateWindows(func(req *http.Request) string {
			if strings.HasPrefix(req.URL.Path, "/repos/acme/web/issues/") {
				return "X"
			}
			return "Y"
		}, nil, map[string]githubratetest.RateWindow{
			"X": {Limit: 1, Reset: x},
			"Y": {Limit: 10, Reset: y},
		})
		issues := "/repos/acme/web/issues/"
		pulls := "/repos/acme/web/pulls/"
		for _, path := range []string{issues + "1", pulls + "1"} {
			if _, status, _, err := client.Read(t.Context(), token, path); err != nil || status != http.StatusOK {
				t.Fatalf("name the route's window with %s: status %d, error %v", path, status, err)
			}
		}
		read := func(path string) func(context.Context) error {
			return func(ctx context.Context) error {
				_, _, _, err := client.ReadLimited(ctx, token, path)
				return err
			}
		}
		turnX, answerX := waitForRESTTurn(t, read(issues+"2"))
		turnY, answerY := waitForRESTTurn(t, read(pulls+"2"))
		limits.stalled = true
		refused := make(chan error, 1)
		go func() { refused <- read(issues + "3")(t.Context()) }()
		synctest.Wait()
		if got := fake.count(issues + "3"); got != 1 || len(refused) != 0 {
			t.Fatalf("the refusal reached GitHub %d times and completed %d ledger writes, want 1 call and 0 completed writes", got, len(refused))
		}

		turnX()
		turnY()
		held, ok := AsRateLimit(<-answerX)
		scope := WindowScope(InstallationScope(7), githubrate.Core, x)
		if got := fake.count(issues + "2"); !ok || !held.Held || held.Scope != scope || got != 0 {
			t.Errorf("the queued X read returned %v and sent %d requests, want a local hold on %s and 0 requests", held, got, scope)
		}
		if err := <-answerY; err != nil || fake.count(pulls+"2") != 1 {
			t.Errorf("the queued Y read sent %d requests with error %v, want one successful request", fake.count(pulls+"2"), err)
		}
		if answer, ok := AsRateLimit(<-refused); !ok || answer.Held || answer.Scope != scope {
			t.Errorf("GitHub's answered refusal returned %v, want an answered refusal on %s", answer, scope)
		}
	})
}

func TestAHoldTheLedgerHasNotTakenStopsItsClientsReadsAtTheirRESTTurn(t *testing.T) {
	t.Parallel()
	const limitedPath = "/repos/acme/web/pulls/1"
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name   string
		passed time.Duration
		failed bool
	}{
		{name: "its write is stalled"},
		{name: "its write has failed", passed: LimitRecordTimeout, failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fake, limits, client := inMemoryLimitedClient(t, pemText)
				token, err := client.Token(t.Context(), 7)
				if err != nil {
					t.Fatalf("installation 7's token: %v", err)
				}
				read := func(path string) func(context.Context) error {
					return func(ctx context.Context) error {
						_, _, _, err := client.Read(ctx, token, path)
						return err
					}
				}
				fake.limit(limitedPath)
				limits.stalled = true

				turnBefore, before := waitForRESTTurn(t, read("/repos/acme/web/issues/1"))
				limited := make(chan error, 1)
				go func() { limited <- read(limitedPath)(t.Context()) }()
				t.Cleanup(func() {
					if err := <-limited; err != nil {
						t.Errorf("read GitHub's rate-limit answer: %v", err)
					}
				})
				synctest.Sleep(row.passed)
				if ended := len(limited) == 1; ended != row.failed || fake.count(limitedPath) != 1 {
					t.Fatalf("GitHub's limit was answered %d times and its ledger write had ended: %v; want one answer and %v", fake.count(limitedPath), ended, row.failed)
				}
				turnAfter, after := waitForRESTTurn(t, read("/repos/acme/web/issues/2"))
				sent := fake.count()
				turnBefore()
				turnAfter()
				synctest.Wait()

				if got := fake.count() - sent; got != 0 {
					t.Errorf("GitHub got %d of the 2 reads whose REST turn came inside a limit the ledger does not hold, want none", got)
				}
				requireHeld(t, <-before, "the read that looked in the ledger before GitHub's limit")
				requireHeld(t, <-after, "the read that looked in the ledger after GitHub's limit")
			})
		})
	}
}

func TestAHoldInTheLedgerStopsAReadAtItsRESTTurnWhoseOwnLookInTheLedgerFailed(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		tally, counter := githubrate.NewAccumulator(), githubrate.NewCounter()
		counter.SetAccumulator(tally, false)
		fake, limits, client := inMemoryLimitedClient(t, pemText, WithRateCounter(counter))
		token, err := client.Token(t.Context(), 7)
		if err != nil {
			t.Fatalf("installation 7's token: %v", err)
		}
		read := func(ctx context.Context) error {
			_, _, _, err := client.Read(ctx, token, "/repos/acme/web/issues/1")
			return err
		}
		limits.held = InstallationScope(7)
		requireHeld(t, read(t.Context()), "the read that finds the limit in the ledger")
		limits.readErr = context.DeadlineExceeded

		turn, answers := waitForRESTTurn(t, read)
		tally.Take("7")
		sent := fake.count()
		turn()
		err = <-answers

		if got := fake.count() - sent; got != 0 {
			t.Errorf("GitHub got %d reads inside a limit their client knew when its look in the ledger failed, want none", got)
		}
		if refused := refusedCalls(tally, "7"); refused != 1 {
			t.Errorf("installation 7's message counts %d refused reads, want the one whose REST turn came inside the limit", refused)
		}
		requireHeld(t, err, "the read whose look in the ledger failed")
	})
}

func TestAReadIsSentAtItsRESTTurnUnlessAHoldItsClientLearnedStopsIt(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/web/issues/1"
	_, pemText := githubtest.Key(t)
	pointsSpent := graphQLAnswer{
		status: http.StatusOK,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": stagedRetryAfter},
		body:   `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`,
	}
	for _, row := range []struct {
		name    string
		learn   learnHold
		dropped bool
		passed  time.Duration
		read    func(*Client, context.Context, string, string) ([]byte, int, http.Header, error)
	}{{
		name: "the limit is another installation's",
		learn: func(t *testing.T, fake *limitGitHub, limits *countedLimits, client *Client, _ string) {
			eight, err := client.Token(t.Context(), 8)
			if err != nil {
				t.Fatalf("installation 8's token: %v", err)
			}
			learnRESTLimit(nil)(t, fake, limits, client, eight)
		},
		read: (*Client).Read,
	}, {
		name:  "the limit is the App's",
		learn: learnAppLimit,
		read:  (*Client).Read,
	}, {
		name:  "the limit is the installation's GraphQL points",
		learn: learnQueryLimit(pointsSpent, GraphQLInstallationScope(7)),
		read:  (*Client).Read,
	}, {
		name:  "the read goes past a REST primary limit",
		learn: learnRESTLimit(nil),
		read:  (*Client).ReadPastHold,
	}, {
		name:   "the limit has ended",
		learn:  learnRESTLimit(nil),
		passed: time.Hour,
		read:   (*Client).Read,
	}, {
		name:    "the ledger had dropped the limit when the read looked",
		learn:   learnRESTLimit(nil),
		dropped: true,
		read:    (*Client).Read,
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fake, limits, client := inMemoryLimitedClient(t, pemText)
				token, err := client.Token(t.Context(), 7)
				if err != nil {
					t.Fatalf("installation 7's token: %v", err)
				}
				if row.dropped {
					row.learn(t, fake, limits, client, token)
					time.Sleep(time.Second)
				}
				turn, answers := waitForRESTTurn(t, func(ctx context.Context) error {
					_, _, _, err := row.read(client, ctx, token, path)
					return err
				})
				if !row.dropped {
					row.learn(t, fake, limits, client, token)
				}
				time.Sleep(row.passed)
				turn()

				if err := <-answers; err != nil {
					t.Fatalf("the read at its REST turn: %v, want GitHub's answer", err)
				}
				if got := fake.count("GET " + path + " "); got != 1 {
					t.Fatalf("GitHub got the read %d times, want once", got)
				}
			})
		})
	}
}
