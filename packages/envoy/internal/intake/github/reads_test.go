//go:build unix

package github_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// coveredList is a covered-repositories list a test changes, read as ReadGrants reads Dispatch's.
type coveredList struct {
	mu   sync.Mutex
	list []string
}

func (c *coveredList) Set(list ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list = slices.Clone(list)
}

func (c *coveredList) Read(context.Context) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.list), nil
}

// location is a repository's location as a request's signed object names it.
func location(repository string) string { return "https://github.com/" + repository }

// requestsOf is each request's locations whose first names account.
func requestsOf(wire *sessionWire, account string) [][]string {
	var named [][]string
	for _, locations := range wire.Requests() {
		if len(locations) > 0 && strings.HasPrefix(locations[0], location(account)+"/") {
			named = append(named, locations)
		}
	}
	return named
}

// grantOf is the grant id of the last served answer line whose target holds repository.
func grantOf(t testing.TB, log *lineLog, repository string) string {
	t.Helper()
	answers := log.Lines(t, github.GrantLine, github.KindAnswer)
	for i := len(answers) - 1; i >= 0; i-- {
		target, _ := answers[i]["target"].(map[string]any)
		repositories, _ := target["repositories"].([]any)
		if id, served := answers[i]["grant_id"].(string); served && slices.Contains(repositories, any(repository)) {
			return id
		}
	}
	t.Fatalf("no served answer line names %s", repository)
	return ""
}

// readThrough reads repository's metadata through the transport of the grant that names via.
func readThrough(t *testing.T, reads *github.ReadGrants, via, repository string) (github.Answer, error) {
	t.Helper()
	transport, ok := reads.Transport(via)
	if !ok {
		t.Fatalf("no read grant names %s", via)
	}
	recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
	client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(transport, github.CallRead, github.AuthInstallationToken), APIBase: rigAPI})
	if err != nil {
		t.Fatal(err)
	}
	account, _, _ := strings.Cut(repository, "/")
	return client.Get(testwait.Context(t), "/repos/{owner}/{repo}", account, "/repos/"+repository)
}

// The read entry's grants name tracked repositories (R13), run against Cipher's rig: from a covered
// list of 151 repositories of one account, 2 of another, one of an account the profile does not
// serve and one of an account the installations do not name, each request names repositories of
// one account, at most 100, each on the list, and never a whole account; the account the
// installations do not name gets no request and is counted once as no_installation. A grant names
// only its own repositories: a read through it of another is refused by GitHub. Cipher's refusal of
// a request is counted and is no permanent exclusion: the request is made again after the Keeper's
// wait. A read through a grant Cipher revoked reaches no GitHub, leaves its repositories uncovered,
// is counted, and a new grant is asked for. A changed list is asked again, and each grant is asked
// again before the end Cipher's answer gives.
func TestTheReadGrantNamesTrackedRepositories(t *testing.T) {
	rig := intakeRig(t, true)
	cipher, wire := processorCipher(t, rig)
	start := time.Now()
	clk := clocktest.New(start)
	log := &lineLog{}
	registry := metrics.New()
	counts := github.NewMetrics(registry)
	var list []string
	for i := range 150 {
		list = append(list, fmt.Sprintf("acme/repo-%03d", i))
	}
	list = append(list, "acme/proofs", "ada/one", "ada/two", "cybermonklabs/legion", "nobody/thing", "acme/proofs")
	covered := &coveredList{}
	covered.Set(list...)
	installations := map[string]string{"acme": "1", "ada": "2", "cybermonklabs": "3"}
	reads, err := github.NewReadGrants(github.ReadGrantsConfig{
		Cipher: cipher, Entry: readEntry, Installations: installations, Covered: covered.Read,
		Clock: clk, Logger: log.Logger(), Metrics: counts,
	})
	if err != nil {
		t.Fatal(err)
	}
	run(t, reads.Run)
	testwait.Until(t, "the covered repositories' read grants", func() ([]string, bool) {
		return nil, reads.Covers("acme/proofs") && reads.Covers("acme/repo-000") && reads.Covers("ada/one")
	})
	listed := map[string]bool{}
	for _, repository := range list {
		listed[location(repository)] = true
	}
	requests := wire.Requests()
	if len(requests) < 4 {
		t.Fatalf("sent %d requests, want one for each of acme's two groups, ada's and cybermonklabs'", len(requests))
	}
	for _, locations := range requests {
		if len(locations) == 0 || len(locations) > cipherclient.MaxTargetRepositories {
			t.Fatalf("a request names %d repositories, want 1 to %d", len(locations), cipherclient.MaxTargetRepositories)
		}
		account, _, _ := strings.Cut(strings.TrimPrefix(locations[0], "https://github.com/"), "/")
		for _, named := range locations {
			if !listed[named] {
				t.Errorf("a request names %s, which the covered list does not name", named)
			}
			if !strings.HasPrefix(named, location(account)+"/") {
				t.Errorf("a request names %s beside %s: a request names one account's repositories, never a whole account", named, account)
			}
		}
	}
	if n := len(requestsOf(wire, "acme")); n != 2 {
		t.Errorf("sent %d requests for acme's 151 repositories, want 2", n)
	}
	if reads.Covers("nobody/thing") || len(requestsOf(wire, "nobody")) != 0 {
		t.Error("the account the installations do not name was asked for or covered")
	}
	uncovered := func(reason string) int {
		return counted(t, registry, github.ReadGrantRefusalsMetric)[`{reason="`+reason+`"}`]
	}
	if n := uncovered(github.ReasonNoInstallation); n != 1 {
		t.Errorf("counted no_installation %d times, want once", n)
	}

	// A grant names its own repositories alone.
	read, err := readThrough(t, reads, "acme/proofs", "acme/proofs")
	if err != nil || read.Status != http.StatusOK {
		t.Fatalf("a read of acme/proofs through its grant answered %d, %v", read.Status, err)
	}
	if read, err := readThrough(t, reads, "acme/proofs", "ada/one"); err != nil || read.Status != http.StatusNotFound {
		t.Errorf("a read of ada/one through acme's grant answered %d, %v; want GitHub's 404 for a repository the token does not reach", read.Status, err)
	}

	// Cipher refuses cybermonklabs' request, which is counted and asked again after the wait.
	testwait.Until(t, "the refused request counted", func() (int, bool) {
		n := uncovered(github.ReasonRefused)
		return n, n >= 1
	})
	if reads.Covers("cybermonklabs/legion") {
		t.Fatal("a refused request's repository is covered")
	}
	clk.Advance(5 * time.Second)
	testwait.Until(t, "the refused request asked again", func() (int, bool) {
		n := len(requestsOf(wire, "cybermonklabs"))
		return n, n >= 2
	})

	// A read through a grant Cipher revoked reaches no GitHub and leaves the grant's repositories
	// uncovered until a new grant is served.
	revoked := grantOf(t, log, "ada/one")
	if err := cipher.Session.RevokeGrant(testwait.Context(t), cipher.Signer, revoked); err != nil {
		t.Fatal(err)
	}
	before := len(callsMade(rig.GitHubCalls()))
	adaRequests := len(requestsOf(wire, "ada"))
	if _, err := readThrough(t, reads, "ada/one", "ada/one"); !errors.Is(err, cipherclient.ErrProxyRefusedGrant) {
		t.Fatalf("a read through the revoked grant answered %v, want the proxy's refusal of the grant", err)
	}
	if after := len(callsMade(rig.GitHubCalls())); after != before {
		t.Fatal("a read through the revoked grant reached GitHub")
	}
	testwait.Until(t, "the read on the revoked grant counted", func() (int, bool) {
		n := uncovered(github.ReasonRevoked)
		return n, n == 1
	})
	testwait.Until(t, "a new grant for ada's repositories", func() (string, bool) {
		return "", len(requestsOf(wire, "ada")) > adaRequests && reads.Covers("ada/one") && grantOf(t, log, "ada/one") != revoked
	})

	// A changed list is asked again.
	covered.Set(slices.Concat(slices.DeleteFunc(slices.Clone(list), func(r string) bool { return r == "ada/two" }), []string{"ada/three"})...)
	clk.Advance(github.ReadsEvery)
	testwait.Until(t, "the changed list's request", func() ([][]string, bool) {
		ada := requestsOf(wire, "ada")
		return ada, slices.Equal(ada[len(ada)-1], []string{location("ada/one"), location("ada/three")})
	})
	testwait.Until(t, "the changed list covered", func() (string, bool) {
		return "", reads.Covers("ada/three") && !reads.Covers("ada/two")
	})

	// Each grant is asked again before the end Cipher's answer gives.
	answers := log.Lines(t, github.GrantLine, github.KindAnswer)
	var end time.Time
	for _, answer := range answers {
		if at, ok := answer["expires_at"].(string); ok {
			parsed, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				t.Fatal(err)
			}
			if end.IsZero() || parsed.Before(end) {
				end = parsed
			}
		}
	}
	if end.IsZero() {
		t.Fatal("no answer line gives a grant's end")
	}
	asked := len(wire.Requests())
	clk.Set(end.Add(-time.Second))
	testwait.Until(t, "a request before the first grant's end", func() (int, bool) {
		n := len(wire.Requests())
		return n, n > asked
	})
	if !clk.Now().Before(end) {
		t.Fatal("the request came at or after the grant's end")
	}
}

// grantRow is one row of TestTheProcessorsGrantStateTable.
type grantRow struct {
	name string
	// secret is whether the rig's store holds the entries' App at the row's start, and options
	// are the rig's beside the processor's own.
	secret  bool
	options []ciphertest.Option
	run     func(t *testing.T, env *grantEnv)
}

// grantEnv is one row's processor: its rig, its route to Cipher with the calls it sent, its clock,
// its lines and counts, and each uncovered event its Keeper told.
type grantEnv struct {
	rig    *ciphertest.Rig
	cipher *github.Cipher
	wire   *sessionWire
	clk    *clocktest.Fake
	log    *lineLog
	counts *metrics.Registry
	live   *github.Live

	mu      sync.Mutex
	reasons []string
}

func (e *grantEnv) uncovered(reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reasons = append(e.reasons, reason)
}

// Reasons is each uncovered event told so far.
func (e *grantEnv) Reasons() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.reasons)
}

// keeper is a running Keeper of the read entry for acme/proofs on the row's processor.
func (e *grantEnv) keeper(t *testing.T) *github.Keeper {
	t.Helper()
	return keeperOn(t, e.cipher, e.live, readEntry, github.Target{Account: "acme", Repositories: []string{"acme/proofs"}}, e.clk, e.log, github.NewMetrics(e.counts), e.uncovered)
}

// requests is how many requests the row's processor sent.
func (e *grantEnv) requests() int { return e.wire.Count(http.MethodPost + " /v1/requests") }

// The processor's grant states (R13), each row on Cipher's rig with the processor's clock its own:
// a first grant served covers its repositories; a refused request leaves them uncovered, is
// counted, and is asked again until a grant is served; a grant whose renewal Cipher refuses leaves
// them uncovered at that answer (refused), while one whose renewal no decision answers stays in use;
// a grant whose end passes, or that Cipher revokes, while its renewal waits for an answer leaves
// them uncovered then (ended, revoked), and no call goes through it; a call the proxy refuses for a
// grant Cipher revoked leaves them uncovered at once (revoked) and a new grant is asked for; a
// grant a read of the live grants no longer lists before its end, one moved to another enrollment
// among them, leaves them uncovered (ended_early) and a new grant is asked for; a grant is asked
// again before its end as its successor, naming it and its lifetime, and a live read lists the
// successor beside it; a request refused with a lifetime bound is counted and asked again at once
// within it; one refused GRANT_REQUIRES_LIFETIME naming no bound is asked again after the backoff
// with no lifetime guessed, until Cipher names one; a successor that would not end later is counted,
// leaves the grant in use, and is asked again after the backoff, before the grant's end; a cap
// lowered below the held grant's lifetime has a grant of the Keeper's own asked at once at the bound
// while the held grant stays in use, and that grant's own successor names the bound; and a
// successor of a grant Cipher revoked drops it as revoked and has a grant of the Keeper's own asked
// at once. Every refused or unserved answer is counted, and logged at ERROR once.
func TestTheProcessorsGrantStateTable(t *testing.T) {
	for _, row := range []grantRow{
		{name: "first grant", secret: true, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			if !keeper.Covered() || env.requests() != 1 || len(env.Reasons()) != 0 {
				t.Fatalf("covered %v after %d requests, uncovered %v; want covered after one", keeper.Covered(), env.requests(), env.Reasons())
			}
		}},
		{name: "refused, then served", secret: false, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			env.clk.AwaitArmed(t, "the wait after the refusal", 1)
			if keeper.Covered() || !slices.Equal(env.Reasons(), []string{github.ReasonRefused}) {
				t.Fatalf("covered %v, uncovered %v after a refusal; want uncovered, refused", keeper.Covered(), env.Reasons())
			}
			putApp(t, env.rig, 0)
			env.clk.Advance(5 * time.Second)
			waitServed(t, keeper)
		}},
		{name: "renewal refused", secret: true, options: []ciphertest.Option{ciphertest.WithAnswerIDs()}, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			end := servedEnd(t, env.log)
			env.rig.Secrets.Delete(policytest.ID(rigApp))
			if err := env.rig.Policy.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			env.clk.Set(end.Add(-time.Minute))
			testwait.Until(t, "the renewal's request", func() (int, bool) { return env.requests(), env.requests() >= 2 })
			armedWhere(t, env.clk, "the wait after the refused renewal", func(at time.Time) bool { return at.Before(end) })
			if n := counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`]; keeper.Covered() || !slices.Equal(env.Reasons(), []string{github.ReasonRefused}) || n != 1 {
				t.Fatalf("a renewal Cipher refused left covered %v, uncovered %v, counted %d; want uncovered at that answer, refused, counted once", keeper.Covered(), env.Reasons(), n)
			}
		}},
		{name: "renewal no decision answers", secret: true, run: func(t *testing.T, env *grantEnv) {
			// The broker itself answers, with its answer id, but decides nothing.
			var unavailable atomic.Bool
			env.wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
				if !unavailable.Load() || request.Method != http.MethodPost || request.URL.Path != "/v1/requests" {
					return http.DefaultTransport.RoundTrip(request)
				}
				if request.Body != nil {
					_ = request.Body.Close()
				}
				body := `{"code":"UNAVAILABLE","error":"the broker cannot decide the request now"}`
				header := http.Header{"Content-Type": {"application/json"}, cipherclient.AnswerIDHeader: {"answer-unavailable"}}
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: header, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: request}, nil
			})
			keeper := env.keeper(t)
			waitServed(t, keeper)
			end := servedEnd(t, env.log)
			unavailable.Store(true)
			env.clk.Set(end.Add(-time.Minute))
			testwait.Until(t, "the renewal's request", func() (int, bool) { return env.requests(), env.requests() >= 2 })
			retry := armedWhere(t, env.clk, "the wait after the undecided renewal, before the grant's end", func(at time.Time) bool { return at.Before(end) })
			if n := counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`]; !keeper.Covered() || len(env.Reasons()) != 0 || n != 1 {
				t.Fatalf("an undecided renewal left covered %v, uncovered %v, counted %d, asking again at %s; want the grant in use, counted once", keeper.Covered(), env.Reasons(), n, retry)
			}
		}},
		{name: "a renewal still unanswered at the grant's end", secret: true, run: func(t *testing.T, env *grantEnv) {
			renewal, held := holdRenewal(t, env)
			keeper := env.keeper(t)
			waitServed(t, keeper)
			end := servedEnd(t, env.log)
			renewal.Store(true)
			env.clk.Set(end.Add(-renewLead))
			testwait.Receive(t, "the renewal held on its way to Cipher", held)
			env.clk.Set(end)
			// Read before any lookup: Covered and a call would drop the ended grant themselves.
			if reasons := env.Reasons(); !slices.Equal(reasons, []string{github.ReasonEnded}) {
				t.Fatalf("at its end, with its renewal unanswered, the grant told uncovered %v before any lookup; want ended", reasons)
			}
			if keeper.Covered() {
				t.Fatal("at its end, with its renewal unanswered, the grant left covered")
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, rigAPI+"/repos/acme/proofs", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := keeper.Transport().RoundTrip(request); !errors.Is(err, cipherclient.ErrNoGrant) {
				t.Fatalf("a call after the grant's end answered %v; want %v, sent through no grant", err, cipherclient.ErrNoGrant)
			}
		}},
		{name: "a renewal answered after expiry before its end callback runs", secret: true, run: func(t *testing.T, env *grantEnv) {
			var renewal atomic.Bool
			held := make(chan struct{}, 1)
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			env.wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
				response, err := http.DefaultTransport.RoundTrip(request)
				if err != nil || !renewal.Load() || request.Method != http.MethodPost || request.URL.Path != "/v1/requests" {
					return response, err
				}
				held <- struct{}{}
				select {
				case <-resume:
					return response, nil
				case <-request.Context().Done():
					response.Body.Close()
					return nil, request.Context().Err()
				}
			})
			keeper := env.keeper(t)
			waitServed(t, keeper)
			first, end := servedGrant(t, env.log), servedEnd(t, env.log)
			renewal.Store(true)
			env.clk.Set(end.Add(-renewLead))
			testwait.Receive(t, "the successor's answer held on its way from Cipher", held)
			// Advance the time read by Now without firing timers: the expiry callback has not run.
			env.clk.StepWall(renewLead)
			if reasons := env.Reasons(); len(reasons) != 0 {
				t.Fatalf("before the answer or expiry callback ran, uncovered %v", reasons)
			}
			release()
			testwait.Until(t, "the elapsed end reported before any coverage lookup", func() ([]string, bool) {
				reasons := env.Reasons()
				return reasons, slices.Equal(reasons, []string{github.ReasonEnded})
			})
			testwait.Until(t, "the successor in use after reporting the gap", func() (bool, bool) {
				covered := keeper.Covered()
				return covered, covered && servedGrant(t, env.log) != first
			})
			if reasons := env.Reasons(); !slices.Equal(reasons, []string{github.ReasonEnded}) {
				t.Fatalf("the successor left uncovered %v; want only the predecessor's ended event", reasons)
			}
		}},
		{name: "a grant revoked while its renewal is unanswered", secret: true, run: func(t *testing.T, env *grantEnv) {
			renewal, held := holdRenewal(t, env)
			keeper := env.keeper(t)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			renewal.Store(true)
			env.clk.Set(servedEnd(t, env.log).Add(-renewLead))
			testwait.Receive(t, "the renewal held on its way to Cipher", held)
			if err := env.cipher.Session.RevokeGrant(testwait.Context(t), env.cipher.Signer, first); err != nil {
				t.Fatal(err)
			}
			recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
			client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(keeper.Transport(), github.CallRead, github.AuthInstallationToken), APIBase: rigAPI})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); !errors.Is(err, cipherclient.ErrProxyRefusedGrant) {
				t.Fatalf("a read through the revoked grant answered %v", err)
			}
			if keeper.Covered() || !slices.Equal(env.Reasons(), []string{github.ReasonRevoked}) {
				t.Fatalf("a grant revoked while its renewal waits left covered %v, uncovered %v; want uncovered at once, revoked", keeper.Covered(), env.Reasons())
			}
		}},
		{name: "revoked", secret: true, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			if err := env.cipher.Session.RevokeGrant(testwait.Context(t), env.cipher.Signer, servedGrant(t, env.log)); err != nil {
				t.Fatal(err)
			}
			recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
			client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(keeper.Transport(), github.CallRead, github.AuthInstallationToken), APIBase: rigAPI})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); !errors.Is(err, cipherclient.ErrProxyRefusedGrant) {
				t.Fatalf("a read through the revoked grant answered %v", err)
			}
			testwait.Until(t, "the revoked grant dropped", func() ([]string, bool) {
				reasons := env.Reasons()
				return reasons, len(reasons) > 0 && reasons[0] == github.ReasonRevoked
			})
			testwait.Until(t, "a new grant", func() (int, bool) { return env.requests(), env.requests() >= 2 && keeper.Covered() })
		}},
		{name: "ended early", secret: true, run: func(t *testing.T, env *grantEnv) {
			env.live = github.NewLive(github.LiveConfig{Cipher: env.cipher, Clock: env.clk, Logger: env.log.Logger()})
			keeper := env.keeper(t)
			run(t, env.live.Run)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			if err := env.cipher.Session.RevokeGrant(testwait.Context(t), env.cipher.Signer, first); err != nil {
				t.Fatal(err)
			}
			env.clk.Advance(github.LiveEvery)
			testwait.Until(t, "the grant named ended early and a new one served", func() ([]string, bool) {
				return env.Reasons(), slices.Contains(env.Reasons(), github.ReasonEndedEarly) && keeper.Covered() && servedGrant(t, env.log) != first
			})
		}},
		{name: "moved to another enrollment", secret: true, run: func(t *testing.T, env *grantEnv) {
			env.live = github.NewLive(github.LiveConfig{Cipher: env.cipher, Clock: env.clk, Logger: env.log.Logger()})
			keeper := env.keeper(t)
			run(t, env.live.Run)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			other, _ := env.rig.NewSession(t, env.rig.Operator)
			if _, err := env.rig.Store.Pool.Exec(t.Context(), "update grants set enrollment_id = $1 where id = $2", other, first); err != nil {
				t.Fatal(err)
			}
			env.clk.Advance(github.LiveEvery)
			testwait.Until(t, "the moved grant named ended early and a new one served", func() ([]string, bool) {
				return env.Reasons(), slices.Contains(env.Reasons(), github.ReasonEndedEarly) && keeper.Covered() && servedGrant(t, env.log) != first
			})
		}},
		{name: "asked again before its end as its successor", secret: true, run: func(t *testing.T, env *grantEnv) {
			env.live = github.NewLive(github.LiveConfig{Cipher: env.cipher, Clock: env.clk, Logger: env.log.Logger()})
			keeper := env.keeper(t)
			run(t, env.live.Run)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			stated := answersAfter(t, env.log, 1)[0]["grant_lifetime_seconds"]
			end := servedEnd(t, env.log)
			env.clk.Set(end.Add(-renewLead))
			testwait.Until(t, "the request before the end", func() (int, bool) { return env.requests(), env.requests() >= 2 })
			renewal := answersAfter(t, env.log, 2)[1]
			successor, _ := renewal["grant_id"].(string)
			if stated == nil || renewal["replaces"] != first || renewal["lifetime_seconds"] != stated || renewal["code"] != "granted" || successor == "" || successor == first {
				t.Fatalf("the request before the end answered %v; want a successor of %s at its lifetime %v, served as another grant", renewal, first, stated)
			}
			testwait.Until(t, "a live read listing the successor beside the grant it replaces", func() ([]map[string]any, bool) {
				lines := env.log.Lines(t, github.GrantLine, github.KindLive)
				return lines, slices.ContainsFunc(lines, func(line map[string]any) bool {
					listed := liveGrants(line)["acme"]
					return slices.Contains(listed, successor) && slices.Contains(listed, first)
				})
			})
			if !keeper.Covered() || len(env.Reasons()) != 0 {
				t.Fatalf("a renewal before the end left covered %v, uncovered %v", keeper.Covered(), env.Reasons())
			}
		}},
		{name: "refused with a bound, then asked again within it", secret: false, run: func(t *testing.T, env *grantEnv) {
			putApp(t, env.rig, time.Hour)
			keeper := env.keeper(t)
			env.clk.AwaitArmed(t, "the Keeper's first wait", 1)
			answers := env.log.Lines(t, github.GrantLine, github.KindAnswer)
			if !keeper.Covered() || len(answers) != 2 ||
				answers[0]["code"] != cipherclient.GrantRequiresLifetimeCode || answers[0]["lifetime_seconds"] != nil || answers[0]["max_lifetime_seconds"] != float64(3600) ||
				answers[1]["code"] != "granted" || answers[1]["lifetime_seconds"] != float64(3600) || answers[1]["grant_lifetime_seconds"] != float64(3600) {
				t.Fatalf("covered %v with the answers %v; want a refusal naming 3600 seconds, then a grant of 3600 seconds asked at once", keeper.Covered(), answers)
			}
			if n := counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`]; n != 1 || refusedAtError(t, env.log) != 1 || !slices.Equal(env.Reasons(), []string{github.ReasonRefused}) {
				t.Fatalf("the refusal naming its bound was counted %d times, logged at ERROR %d times and told %v; want counted and logged once, and refused", n, refusedAtError(t, env.log), env.Reasons())
			}
		}},
		{name: "refused naming no bound, then within the bound Cipher names", secret: false, run: func(t *testing.T, env *grantEnv) {
			putApp(t, env.rig, time.Hour)
			// A broker from before max_lifetime_seconds: its GRANT_REQUIRES_LIFETIME names no bound.
			var unbounded atomic.Bool
			unbounded.Store(true)
			env.wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
				response, err := http.DefaultTransport.RoundTrip(request)
				if err != nil || !unbounded.Load() || request.URL.Path != "/v1/requests" || response.StatusCode != http.StatusBadRequest {
					return response, err
				}
				var refusal map[string]any
				err = json.NewDecoder(response.Body).Decode(&refusal)
				_ = response.Body.Close()
				if err != nil {
					return nil, err
				}
				delete(refusal, "max_lifetime_seconds")
				body, err := json.Marshal(refusal)
				if err != nil {
					return nil, err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				response.ContentLength = int64(len(body))
				return response, nil
			})
			keeper := env.keeper(t)
			refusals := `{entry="` + readEntry + `"}`
			for i, backoff := range []time.Duration{5 * time.Second, 10 * time.Second} {
				armed := env.clk.AwaitArmed(t, "the wait after a refusal naming no bound", 1)
				if gap := armed[0].Sub(env.clk.Now()); gap != backoff || keeper.Covered() || counted(t, env.counts, github.GrantRefusalsMetric)[refusals] != i+1 {
					t.Fatalf("refusal %d waits %s, covered %v, counted %d; want a wait of %s, uncovered and counted", i+1, gap, keeper.Covered(), counted(t, env.counts, github.GrantRefusalsMetric)[refusals], backoff)
				}
				if i == 0 {
					env.clk.Advance(backoff)
				}
			}
			for _, line := range env.log.Lines(t, github.GrantLine, github.KindAnswer) {
				if line["code"] != cipherclient.GrantRequiresLifetimeCode || line["lifetime_seconds"] != nil || line["max_lifetime_seconds"] != nil {
					t.Fatalf("the answer line is %v; want the refusal naming no bound, and no lifetime asked", line)
				}
			}
			errorLines := 0
			for _, line := range env.log.Lines(t, grantRefusedLine, "") {
				if line["level"] == "ERROR" {
					errorLines++
				}
			}
			if errorLines != 1 || !slices.Equal(env.Reasons(), []string{github.ReasonRefused, github.ReasonRefused}) {
				t.Fatalf("logged the refusal at ERROR %d times and told %v; want once, and refused for each", errorLines, env.Reasons())
			}
			unbounded.Store(false)
			env.clk.Advance(10 * time.Second)
			env.clk.AwaitArmed(t, "the wait of the grant served within the bound", 1)
			answers := env.log.Lines(t, github.GrantLine, github.KindAnswer)
			if !keeper.Covered() || len(answers) != 4 || answers[2]["max_lifetime_seconds"] != float64(3600) ||
				answers[3]["code"] != "granted" || answers[3]["lifetime_seconds"] != float64(3600) || counted(t, env.counts, github.GrantRefusalsMetric)[refusals] != 3 {
				t.Fatalf("covered %v with the answers %v; want the bound Cipher names asked within at once, and each of the three refusals counted", keeper.Covered(), answers)
			}
		}},
		{name: "a successor that would not end later", secret: true, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			end := servedEnd(t, env.log)
			// Cipher's grant now ends an hour past the end its release stated, later than a
			// successor asked now would end.
			if _, err := env.rig.Store.Pool.Exec(t.Context(), "update grants set expires_at = expires_at + interval '1 hour' where id = $1", first); err != nil {
				t.Fatal(err)
			}
			env.clk.Set(end.Add(-renewLead))
			for i, backoff := range []time.Duration{5 * time.Second, 10 * time.Second} {
				retry := armedWhere(t, env.clk, "the wait after a successor that would not end later, before the replaced grant's end", func(at time.Time) bool { return at.Before(end) })
				if gap := retry.Sub(env.clk.Now()); gap != backoff {
					t.Fatalf("the successor %d waits %s, until %s; want %s", i+1, gap, retry, backoff)
				}
				if i == 0 {
					env.clk.Advance(backoff)
				}
			}
			for _, line := range env.log.Lines(t, github.GrantLine, github.KindAnswer)[1:] {
				if line["code"] != cipherclient.SuccessorNotLaterCode || line["replaces"] != first || line["grant_id"] != nil {
					t.Fatalf("the successor's answer line is %v; want %s naming %s", line, cipherclient.SuccessorNotLaterCode, first)
				}
			}
			if n := counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`]; n != 2 || refusedAtError(t, env.log) != 1 || !keeper.Covered() || len(env.Reasons()) != 0 {
				t.Fatalf("the successors that would not end later were counted %d times and logged at ERROR %d times, and left covered %v, uncovered %v; want each counted, logged once, and the grant in use", n, refusedAtError(t, env.log), keeper.Covered(), env.Reasons())
			}
		}},
		{name: "the cap lowered below the held grant's lifetime", secret: true, options: []ciphertest.Option{ciphertest.WithGrantLifetime(30 * time.Minute)}, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			stated := answersAfter(t, env.log, 1)[0]["grant_lifetime_seconds"]
			putApp(t, env.rig, time.Hour)
			firstEnd := servedEnd(t, env.log)
			env.clk.Set(firstEnd.Add(-renewLead))
			bounded := answersAfter(t, env.log, 2)[1]
			if stated == nil || bounded["replaces"] != first || bounded["lifetime_seconds"] != stated || bounded["code"] != cipherclient.GrantRequiresLifetimeCode || bounded["max_lifetime_seconds"] != float64(3600) {
				t.Fatalf("the successor's answer line is %v; want %s naming %s at its lifetime %v and the bound of 3600 seconds", bounded, cipherclient.GrantRequiresLifetimeCode, first, stated)
			}
			own := answersAfter(t, env.log, 3)[2]
			second, _ := own["grant_id"].(string)
			if own["replaces"] != nil || own["lifetime_seconds"] != float64(3600) || own["code"] != "granted" || own["grant_lifetime_seconds"] != float64(3600) || second == "" || second == first {
				t.Fatalf("the request after the lowered cap answered %v; want a grant of the Keeper's own of 3600 seconds, asked at once", own)
			}
			renewal := armedWhere(t, env.clk, "the renewal of the grant within the cap", func(at time.Time) bool { return !at.Equal(firstEnd) })
			if !keeper.Covered() || len(env.Reasons()) != 0 || counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`] != 1 {
				t.Fatalf("the lowered cap left covered %v, uncovered %v; want the held grant in use until the new one was served, and the bounded successor counted once", keeper.Covered(), env.Reasons())
			}
			env.clk.Set(renewal)
			successor := answersAfter(t, env.log, 4)[3]
			if successor["replaces"] != second || successor["lifetime_seconds"] != float64(3600) || successor["code"] != "granted" {
				t.Fatalf("the renewal of the grant within the cap answered %v; want a successor of %s at its 3600 seconds", successor, second)
			}
		}},
		{name: "a successor of a revoked grant", secret: true, run: func(t *testing.T, env *grantEnv) {
			keeper := env.keeper(t)
			waitServed(t, keeper)
			first := servedGrant(t, env.log)
			if err := env.cipher.Session.RevokeGrant(testwait.Context(t), env.cipher.Signer, first); err != nil {
				t.Fatal(err)
			}
			env.clk.Set(servedEnd(t, env.log).Add(-renewLead))
			unknown := answersAfter(t, env.log, 2)[1]
			if unknown["replaces"] != first || unknown["code"] != "NOT_FOUND" || unknown["grant_id"] != nil {
				t.Fatalf("the successor's answer line is %v; want NOT_FOUND naming %s", unknown, first)
			}
			own := answersAfter(t, env.log, 3)[2]
			if own["replaces"] != nil || own["code"] != "granted" || own["grant_id"] == first {
				t.Fatalf("the request after the unknown grant answered %v; want a grant of the Keeper's own, asked at once", own)
			}
			testwait.Until(t, "the new grant in use", func() (bool, bool) { return keeper.Covered(), keeper.Covered() })
			if !slices.Equal(env.Reasons(), []string{github.ReasonRevoked}) || counted(t, env.counts, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`] != 1 {
				t.Fatalf("the unknown grant was told %v; want it dropped once as revoked, and its refused successor counted once", env.Reasons())
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := intakeRig(t, row.secret, row.options...)
			cipher, wire := processorCipher(t, rig)
			row.run(t, &grantEnv{rig: rig, cipher: cipher, wire: wire, clk: clocktest.New(time.Now()), log: &lineLog{}, counts: metrics.New()})
		})
	}
}

// answersAfter waits until log holds at least n answer lines, and answers each, in order.
func answersAfter(t *testing.T, log *lineLog, n int) []map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d answer lines", n), func() ([]map[string]any, bool) {
		answers := log.Lines(t, github.GrantLine, github.KindAnswer)
		return answers, len(answers) >= n
	})
}

// refusedAtError is how many grant refusals log holds at ERROR.
func refusedAtError(t testing.TB, log *lineLog) int {
	t.Helper()
	n := 0
	for _, line := range log.Lines(t, grantRefusedLine, "") {
		if line["level"] == "ERROR" {
			n++
		}
	}
	return n
}

// holdRenewal makes env's route to Cipher hold each request once the returned flag is set, until
// the request's context ends, so a renewal waits for its answer for as long as the row runs. The
// channel takes a value as each held request reaches the hold.
func holdRenewal(t *testing.T, env *grantEnv) (*atomic.Bool, <-chan struct{}) {
	t.Helper()
	hold := &atomic.Bool{}
	held := make(chan struct{}, 8)
	env.wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
		if !hold.Load() || request.Method != http.MethodPost || request.URL.Path != "/v1/requests" {
			return http.DefaultTransport.RoundTrip(request)
		}
		select {
		case held <- struct{}{}:
		default:
		}
		<-request.Context().Done()
		return nil, request.Context().Err()
	})
	return hold, held
}

// armedWhere waits until a timer whose deadline holds is armed on clk and returns the earliest such
// deadline. While a request waits for Cipher's answer the Keeper also arms a timer at the held
// grant's end, so a row reads its wait by its deadline rather than by the count armed.
func armedWhere(t *testing.T, clk *clocktest.Fake, what string, holds func(time.Time) bool) time.Time {
	t.Helper()
	armed := clk.AwaitArmedWhere(t, what, func(armed []time.Time) bool { return slices.ContainsFunc(armed, holds) })
	return armed[slices.IndexFunc(armed, holds)]
}

// renewLead is how long before a grant's end of 12 hours the Keeper asks again.
const renewLead = 5 * time.Minute

// servedGrant is the grant id of the last served answer line.
func servedGrant(t testing.TB, log *lineLog) string {
	t.Helper()
	answers := log.Lines(t, github.GrantLine, github.KindAnswer)
	for i := len(answers) - 1; i >= 0; i-- {
		if id, ok := answers[i]["grant_id"].(string); ok {
			return id
		}
	}
	t.Fatal("no answer line names a served grant")
	return ""
}

// servedEnd is the end the last served answer line gives.
func servedEnd(t testing.TB, log *lineLog) time.Time {
	t.Helper()
	answers := log.Lines(t, github.GrantLine, github.KindAnswer)
	for i := len(answers) - 1; i >= 0; i-- {
		if at, ok := answers[i]["expires_at"].(string); ok {
			end, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				t.Fatal(err)
			}
			return end
		}
	}
	t.Fatal("no answer line gives a served grant's end")
	return time.Time{}
}
