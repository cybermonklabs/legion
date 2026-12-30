//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const poolHoldBound = 5 * time.Second

const poolQuietSpan = 500 * time.Millisecond

const poolQuietWhy = "a channel shows the calls it holds, not the calls waiting on it, so a call let past the pool shows itself only " +
	"by a network trip to the stand-in, and network I/O cannot run in a synctest bubble"

const poolCIHeads = core.ResultsReadConcurrencyForTest

func poolRepositoryKey(repo string) string { return "the repository " + repo }

type poolGitHub struct {
	mu       sync.Mutex
	owners   map[string]string
	held     map[string]bool
	waiting  map[string]chan struct{}
	runs     map[string]int64
	inFlight map[string]int
	peaks    map[string]int
	total    int
	peak     int
	arrived  chan string
}

func newPoolGitHub(t *testing.T) *poolGitHub {
	t.Helper()
	g := &poolGitHub{
		owners: map[string]string{}, held: map[string]bool{}, waiting: map[string]chan struct{}{}, runs: map[string]int64{},
		inFlight: map[string]int{}, peaks: map[string]int{}, arrived: make(chan string, 512),
	}
	testcleanup.Add(t, g.letGo)
	return g
}

func (g *poolGitHub) upstream(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(parityInstallation, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc(parityCommit, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc(parityRepository, g.call(func(r *http.Request) string { return poolRepositoryKey(standInRepo(r)) },
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, standInRepo(r))
		}))
	mux.HandleFunc(parityPulls, g.call(func(r *http.Request) string { return r.PathValue("sha") },
		func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) }))
	mux.HandleFunc(parityCompare, g.call(func(r *http.Request) string {
		base, head := compareSides(r)
		if base == "main" {
			return head
		}
		return base
	}, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"diverged"}`) }))
	checks := checkRunsRoute(g.call(func(r *http.Request) string { return r.PathValue("sha") }, g.serveCheckRuns))
	mux.HandleFunc(checks.Pattern, checks.Handler)
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func (g *poolGitHub) serveCheckRuns(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	id, set := g.runs[r.PathValue("sha")]
	g.mu.Unlock()
	runs := []map[string]any{}
	if set && r.URL.Query().Get("page") == "1" {
		runs = append(runs, apitest.CompletedRun(id, apitest.CiCheckRun, "success"))
	}
	body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func (g *poolGitHub) call(keyOf func(*http.Request) string, answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := keyOf(r)
		g.mu.Lock()
		read := g.owners[key]
		g.inFlight[read]++
		g.peaks[read] = max(g.peaks[read], g.inFlight[read])
		g.total++
		g.peak = max(g.peak, g.total)
		var wait chan struct{}
		if g.held[read] {
			wait = make(chan struct{})
			g.waiting[key] = wait
		}
		g.mu.Unlock()
		defer func() {
			g.mu.Lock()
			g.inFlight[read]--
			g.total--
			g.mu.Unlock()
		}()
		if wait != nil {
			g.arrived <- key
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			}
		}
		answer(w, r)
	}
}

func (g *poolGitHub) owns(read string, keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, key := range keys {
		g.owners[key] = read
	}
}

func (g *poolGitHub) passesAt(sha string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = id
}

func (g *poolGitHub) hold(reads ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, read := range reads {
		g.held[read] = true
	}
}

func (g *poolGitHub) letGo() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, wait := range g.waiting {
		close(wait)
		delete(g.waiting, key)
	}
	g.held = map[string]bool{}
}

func (g *poolGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.peaks, g.peak = map[string]int{}, g.total
}

func (g *poolGitHub) awaitHeld(count int) ([]string, bool) {
	var keys []string
	for range count {
		key, came := testwait.Within(g.arrived, poolHoldBound)
		if !came {
			return keys, false
		}
		keys = append(keys, key)
	}
	return keys, true
}

func (g *poolGitHub) mostInFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

func (g *poolGitHub) peakOf(read string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peaks[read]
}

type poolRig struct {
	handler  http.Handler
	served   *api.ServerForTest
	deps     core.Deps
	github   *poolGitHub
	listener *apitest.ListenerCIRig
	issues   int
}

func newPoolRig(t *testing.T) *poolRig {
	t.Helper()
	github := newPoolGitHub(t)
	listener := apitest.NewListenerCIRig(t)
	options := testserver.TestServerOptions{
		GithubTestOptions: apitest.GithubTestOptions{
			App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
			GithubAPIBase: github.upstream(t),
		},
	}
	options.StagedCI, options.CiRecords = true, listener.Reader
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, options)
	standingResultsClock(served)
	warmDefaultBranch(t, served, parityRepo)
	return &poolRig{handler: handler, served: served, deps: deps, github: github, listener: listener}
}

func warmDefaultBranch(t *testing.T, served *api.ServerForTest, repo string) {
	t.Helper()
	if err := delivery.RecordDefaultBranch(t.Context(), served.Deps.Store.Pool, repo, "main", served.ResultsNow(), "repository_read"); err != nil {
		t.Fatalf("store main as the default branch of %s: %v", repo, err)
	}
}

type poolRead struct {
	name, issue  string
	commits, ids []string
}

func (r *poolRig) issue(t *testing.T, name, project, repo, verification, check string, count int) poolRead {
	t.Helper()
	issue := testserver.IssueInRepository(t, r.handler, project, repo, "Reads that share the process's calls")
	apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r.issues++
	read := poolRead{name: name, issue: issue.Key}
	for index := range count {
		sha := fmt.Sprintf("%02x%038x", 0xa0+r.issues, index)
		response := testserver.RecordResult(t, r.handler, issue.Key, apitest.ResultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record a pass of %s at %s: status=%d body=%s", check, sha, response.Code, response.Body.String())
		}
		read.commits = append(read.commits, sha)
		read.ids = append(read.ids, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
	}
	r.github.owns(name, read.commits...)
	testserver.AwaitBackgroundWrites(t, r.served)
	return read
}

func (r *poolRig) ciIssue(t *testing.T, name, project string, heads int) poolRead {
	t.Helper()
	read := r.issue(t, name, project, parityRepo, apitest.CiCheckBlock("c1", apitest.CiCheckKept), "c1", 0)
	for index := range heads {
		sha := fmt.Sprintf("c1%038x", r.issues*100+index)
		apitest.WriteHead(t, r.deps.Store, parityRepo, 100+index, sha, "open", read.issue)
		r.github.passesAt(sha, int64(5000+index))
		apitest.DeliverListenerCIRuns(t, r.listener, parityRepo, 100+index, sha, []map[string]any{apitest.CompletedRun(int64(5000+index), apitest.CiCheckRun, "success")})
		read.commits = append(read.commits, sha)
	}
	r.github.owns(name, read.commits...)
	return read
}

func (r *poolRig) warmCIRead(t *testing.T, read poolRead) {
	t.Helper()
	r.github.hold(read.name)
	answered := r.start(t, read)
	_, arrived := r.github.awaitHeld(1)
	r.github.letGo()
	if !arrived || r.github.peakOf(read.name) == 0 {
		t.Fatalf("the warm read of %s sent GitHub no calls for its heads with the pool available", read.issue)
	}
	ciEachHeadSubjectsOf(t, read.issue, testwait.Receive(t, "the warm check-run read to answer", answered))
}

func (r *poolRig) start(t *testing.T, read poolRead) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+read.issue+"/results", nil, "alice").WithContext(t.Context())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func holdEveryCall(t *testing.T, served *api.ServerForTest) func() {
	t.Helper()
	var releases []func()
	giveBack := sync.OnceFunc(func() {
		for _, release := range releases {
			release()
		}
	})
	testcleanup.Add(t, giveBack)
	for range core.ResultsCallPoolSizeForTest {
		release, err := core.TakeResultsCallForTest(served.Server, t.Context())
		if err != nil {
			t.Fatalf("take a call of the pool: %v", err)
		}
		releases = append(releases, release)
	}
	return giveBack
}

// TestCheckRunReadsTakeTheirCallsFromThePool: every one of the pool's calls is held while a read of
// the check runs of a check CI proves at ciHeadReadConcurrency open heads runs. Each head's read
// begins and takes no call while the pool is full, so none of the read's calls reaches GitHub, and
// once the calls are let go the check-run read takes them and answers each head inside its bound
// (CiReadDeadline), which the server's real clock runs.
func TestCheckRunReadsTakeTheirCallsFromThePool(t *testing.T) {
	t.Parallel()
	rig := newPoolRig(t)
	checks := rig.ciIssue(t, "the check-run read", "POOLCI", poolCIHeads)
	rig.warmCIRead(t, checks)
	began := make(chan struct{}, 2*poolCIHeads)
	rig.served.CiReadHold = func(ctx context.Context) (context.Context, context.CancelFunc) {
		began <- struct{}{}
		return rig.served.Clock().WithTimeout(ctx, core.CiReadDeadline)
	}
	rig.github.reset()
	letGo := holdEveryCall(t, rig.served)
	answered := rig.start(t, checks)
	for range 1 + poolCIHeads {
		testwait.Receive(t, "the check-run read and each head's read to begin", began)
	}
	testwait.Span(t, poolQuietSpan, poolQuietWhy)
	if made := rig.github.peakOf(checks.name); made != 0 {
		t.Errorf("%d of the check-run read's calls reached GitHub while the pool was full, want none", made)
	}
	letGo()
	subjects := ciEachHeadSubjectsOf(t, checks.issue, testwait.Receive(t, "the check-run read to answer", answered))
	for _, head := range checks.commits {
		ciEachHeadWants(t, "a head whose read took its call once the pool had one", subjects, head, "yes", "")
	}
	if peak := rig.github.mostInFlight(); peak > core.ResultsCallPoolSizeForTest {
		t.Errorf("%d of the process's results calls were in flight at once, want at most the pool's %d", peak, core.ResultsCallPoolSizeForTest)
	}
}

// TestACheckRunWaitEndsAtItsOwnBound: the pool stays full, every call held by the test, until the
// request has answered. The check-run read of a check CI proves at two open heads begins, and no
// call of it reaches GitHub while the pool is full. Its bound (HoldCIReadBounds) then ends as
// CiReadDeadline would: each head's wait for a call ends with it, so each head reads unknown for
// read_failed, naming that deadline, and the request answers without waiting for a call.
func TestACheckRunWaitEndsAtItsOwnBound(t *testing.T) {
	t.Parallel()
	rig := newPoolRig(t)
	checks := rig.ciIssue(t, "the check-run read", "POOLCW", 2)
	rig.warmCIRead(t, checks)
	bounds := testserver.HoldCIReadBounds(t, rig.served)
	began := make(chan struct{}, 8)
	hold := rig.served.CiReadHold
	rig.served.CiReadHold = func(ctx context.Context) (context.Context, context.CancelFunc) {
		began <- struct{}{}
		return hold(ctx)
	}
	rig.github.reset()
	giveBack := holdEveryCall(t, rig.served)
	answered := rig.start(t, checks)
	for range 1 + len(checks.commits) {
		testwait.Receive(t, "the check-run read and each head's read to begin", began)
	}
	testwait.Span(t, poolQuietSpan, poolQuietWhy)
	if made := rig.github.peakOf(checks.name); made != 0 {
		t.Errorf("%d of the check-run read's calls reached GitHub while the pool was full, want none", made)
	}
	bounds.Expire(t)
	response, came := testwait.Within(answered, poolHoldBound)
	giveBack()
	if !came {
		t.Errorf("the request had not answered %s after its check-run read's bound ended, while the pool stayed full: it waited for a call", poolHoldBound)
		response = testwait.Receive(t, "the read once the pool had calls again", answered)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s: status=%d body=%s", checks.issue, response.Code, response.Body.String())
	}
	subjects := map[string]model.PassStandsSubject{}
	for _, subject := range apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c1").PassStands.Subjects {
		subjects[subject.Basis.Commit] = subject
	}
	for _, head := range checks.commits {
		subject, named := subjects[head]
		if !named || subject.Answer != model.PassStandsUnknown || subject.Reason != model.PassSubjectReasonReadFailed ||
			subject.CI == nil || !strings.Contains(subject.CI.Detail, "no answer within "+core.CiReadDeadline.String()) {
			t.Errorf("the head at %s reads %+v, want unknown for read_failed, its detail naming no answer within %s", head, subject, core.CiReadDeadline)
		}
	}
}
