//go:build unix

package reconcile_test

//ci:reads packages/envoy/internal/intake/github/testdata/head-two-pages-* TestTheReconcileRepairsAMissedCheckOnAnOpenHead proctest.GitHubCapture reads the captured answers of a head whose check runs take two pages
//ci:reads packages/envoy/internal/intake/github/testdata/head-merged-* TestTheReconcileRepairsAMissedCheckOnAMergedHead proctest.GitHubCapture reads the captured answers of a merged head
//ci:reads packages/envoy/internal/intake/github/testdata/head-status-history-* TestTheReconcileRecordsEachStatusWithItsCreator proctest.GitHubCapture reads the captured statuses of one head
//ci:reads packages/envoy/internal/intake/github/testdata/ratelimit-* TestTheReconcileWaitsForRetryAfterAndTheRateLimitReset proctest.GitHubCapture reads the captured rate-limit answers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// dispatchToken is the fake credential the reconcile presents to the fake Dispatch, a test value.
const dispatchToken = "intake-account-entry-test-token"

// installations is the hook list's installations of the accounts the rows' repositories are of.
var installations = map[string]string{"acme": "11", "cybermonklabs": "12", "kubernetes": "13"}

// start is the moment the rows' clock starts at: before the captured heads' answers, after their
// pull requests closed.
var start = time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)

// world is a row's reconcile: envoy_ci_state and envoy_intake_state on a JetStream account of the
// row's own, the fake GitHub, a fake Dispatch that serves the covered-repositories answers
// captured from Dispatch, and the reconcile over the processor's own writer of the fold.
type world struct {
	t         *testing.T
	ctx       context.Context
	clock     *clocktest.Fake
	github    *proctest.FakeGitHub
	dispatch  *httptest.Server
	ci        bus.KeyValue
	state     bus.KeyValue
	logs      *logtest.Buffer
	pulls     *reads.Pulls
	reconcile *reconcile.Reconciler
	// pages is the captured answer of each offset of the route, refusal its answer to every read
	// where set, and read the offsets read.
	pages    map[int]string
	refusal  string
	readFrom []int
	// covered, when non-nil, is a row's repository list in place of a captured page.
	covered []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return newWorldWithInstallations(t, installations)
}

func newWorldWithInstallations(t *testing.T, installations map[string]string) *world {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, ctx: t.Context(), clock: clocktest.New(start), logs: &logtest.Buffer{}, pages: map[int]string{}}
	w.github = proctest.NewFakeGitHub(t, w.clock.Now)
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: nats.FileStorage, Replicas: 1, TTL: 7 * 24 * time.Hour})
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage, Replicas: 1})
	giveUp := testwait.Context(t)
	if w.ci, err = bus.OpenKeyValue(giveUp, conn, js, bus.CIStateBucket); err != nil {
		t.Fatal(err)
	}
	if w.state, err = bus.OpenKeyValue(giveUp, conn, js, bus.IntakeStateBucket); err != nil {
		t.Fatal(err)
	}
	w.dispatch = httptest.NewServer(http.HandlerFunc(w.serveDispatch))
	t.Cleanup(w.dispatch.Close)
	logger := slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	budget, err := reads.NewBudget(reads.BudgetConfig{State: w.state, Installations: installations, Clock: w.clock, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: installations, Clock: w.clock, Logger: logger})
	caller := func(loop reads.Loop, call string) *reads.Caller {
		c, err := reads.NewCaller(reads.CallerConfig{Loop: loop, Call: call,
			Grants: func(string) (http.RoundTripper, bool) { return w.github.Transport(), true }, Recorder: recorder, Budget: budget,
			Installations: installations, APIBase: w.github.URL, Clock: w.clock, PerSecond: 1000})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	watch := cistore.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() { watch.End(testnats.Context(t)) })
	open := func() (reads.Writer, error) {
		return cistore.OpenWriter(conn, js, logging.New("writer"), watch, cistore.WithWriterClock(w.clock))
	}
	w.pulls = reads.NewPulls()
	answers, err := reads.New(reads.Config{Open: open, GitHub: caller(reads.LoopReads, github.CallRead), Pulls: w.pulls, Budget: budget, Clock: w.clock, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	covered := reconcile.Dispatch{URL: w.dispatch.URL, Transport: bearer{base: w.dispatch.Client().Transport}}
	w.reconcile, err = reconcile.New(reconcile.Config{Covered: covered.Covered, GitHub: caller(reads.LoopReconcile, github.CallReconcile),
		Reads: answers, Open: open, Pulls: w.pulls, State: w.state, Budget: budget, Clock: w.clock, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// bearer presents dispatchToken, as the processor's Dispatch credential presents its token.
type bearer struct{ base http.RoundTripper }

func (b bearer) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+dispatchToken)
	return b.base.RoundTrip(request)
}

// serveDispatch answers the covered-repositories route from the captured answers of
// testdata: the page of the asked offset, or the row's refusal.
func (w *world) serveDispatch(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path != reconcile.CoveredRoute || r.Header.Get("Authorization") != "Bearer "+dispatchToken {
		http.Error(rw, `{"code":"NO_IDENTITY","error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if w.covered != nil {
		items := make([]map[string]string, 0, len(w.covered))
		for _, repository := range w.covered {
			items = append(items, map[string]string{"repo": repository})
		}
		rw.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rw).Encode(map[string]any{"items": items, "total": len(items), "limit": 100, "offset": 0}); err != nil {
			w.t.Errorf("serve covered repositories: %v", err)
		}
		return
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	w.readFrom = append(w.readFrom, offset)
	status, file := http.StatusOK, w.pages[offset]
	switch w.refusal {
	case "403":
		status, file = http.StatusForbidden, "covered-repositories-403.json"
	case "401":
		status, file = http.StatusUnauthorized, "covered-repositories-401.json"
	}
	body, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_, _ = rw.Write(body)
}

// head is one captured head of a repository, its pull request and its captures by list.
type head struct {
	contracts.CIHead
	runs, suites, statuses string
}

// serve has the fake GitHub serve h's captured answers, and its pull request in the listing
// of its repository, open or closed an hour ago.
func (w *world) serve(h head, open bool) {
	commits := "/repos/" + h.Owner + "/" + h.Repo + "/commits/" + h.SHA
	for list, file := range map[string]string{"/check-runs": h.runs, "/check-suites": h.suites, "/statuses": h.statuses} {
		if file != "" {
			w.github.Capture(commits+list, 1, file)
		}
	}
	number, _ := strconv.ParseInt(h.Number, 10, 64)
	listed := proctest.ListedPull{Number: number, State: "open", SHA: h.SHA, UpdatedAt: w.clock.Now().Add(-time.Hour)}
	if !open {
		listed.State, listed.ClosedAt = "closed", w.clock.Now().Add(-time.Hour)
	}
	w.github.SetListed(h.Owner, h.Repo, listed)
}

// record is h's record in the fold, nil where it holds none.
func (w *world) record(h contracts.CIHead) *cistore.State {
	w.t.Helper()
	entry, err := w.ci.Get(cistore.Key(h.Owner, h.Repo, h.Number, h.SHA))
	if err != nil {
		return nil
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		w.t.Fatal(err)
	}
	return &state
}

// captured is the body of a captured answer of internal/intake/github/testdata.
func captured(t *testing.T, file string) []byte {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(proctest.GitHubCapture(file))), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

// runNames is the check names of the runs of the captured answers files.
func runNames(t *testing.T, files ...string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, file := range files {
		var list struct {
			CheckRuns []struct {
				Name string `json:"name"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(captured(t, file), &list); err != nil {
			t.Fatal(err)
		}
		for _, run := range list.CheckRuns {
			names[run.Name] = true
		}
	}
	return names
}

// requireRuns requires that h's record holds a check of each name of names, and no other.
func (w *world) requireRuns(h contracts.CIHead, names map[string]bool) {
	w.t.Helper()
	state := w.record(h)
	if state == nil {
		w.t.Fatalf("the fold holds no record of %s#%s: the reconcile repaired nothing", h.Repo, h.Number)
	}
	if len(state.Checks) != len(names) {
		w.t.Fatalf("the record holds %d checks, want the %d names of GitHub's runs", len(state.Checks), len(names))
	}
	for name := range names {
		if _, ok := state.Checks[name]; !ok {
			w.t.Fatalf("the record lacks the check %q GitHub holds", name)
		}
	}
}

// The reconcile reads Dispatch's covered-repositories route, paged by offset to its total, with the
// broker token of intake's account entry, decoded with a struct of its own, from the answers
// captured from a Dispatch server of cybermonklabs/legion#6989's head (R10, R13): two pages, an
// empty list, the 403 SERVICE_CALLER_REQUIRED a machine login's token gets, and the 401. A list it
// cannot read leaves it covering nothing and calling GitHub not at all.
func TestTheReconcileReadsTheCoveredRepositoriesRoute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		pages    map[int]string
		refusal  string
		want     []string
		readFrom []int
		status   int
		code     string
	}{
		{name: "two pages", pages: map[int]string{0: "covered-repositories-page1.json", 1: "covered-repositories-page2.json"},
			want: []string{"acme/alpha", "acme/beta"}, readFrom: []int{0, 1}},
		{name: "an empty list", pages: map[int]string{0: "covered-repositories-empty.json"}, readFrom: []int{0}},
		{name: "the 403", refusal: "403", status: http.StatusForbidden, code: "SERVICE_CALLER_REQUIRED", readFrom: []int{0}},
		{name: "the 401", refusal: "401", status: http.StatusUnauthorized, code: "NO_IDENTITY", readFrom: []int{0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.pages, w.refusal = row.pages, row.refusal
			listed, err := reconcile.Dispatch{URL: w.dispatch.URL, Transport: bearer{base: w.dispatch.Client().Transport}}.Covered(w.ctx)
			var refused *reconcile.RefusedError
			switch {
			case row.status != 0:
				if !errors.As(err, &refused) || refused.Status != row.status || refused.Code != row.code {
					t.Fatalf("the refused read answered %v, want %d %s", err, row.status, row.code)
				}
			case err != nil || !slices.Equal(listed, row.want):
				t.Fatalf("the route read %v (%v), want %v", listed, err, row.want)
			}
			if !slices.Equal(w.readFrom, row.readFrom) {
				t.Fatalf("the route was read at the offsets %v, want %v", w.readFrom, row.readFrom)
			}
			w.reconcile.Pass(w.ctx)
			for _, repository := range []string{"acme/alpha", "acme/beta"} {
				covered := slices.Contains(row.want, repository)
				if got := w.github.Count("/repos/" + repository + "/pulls"); (got > 0) != covered {
					t.Fatalf("the reconcile listed %s's pull requests %d times; covered by the list: %v", repository, got, covered)
				}
				owner, name, _ := cutRepository(repository)
				if w.reconcile.Covers(owner, name) != covered {
					t.Fatalf("the reconcile covers %s: %v, want %v", repository, !covered, covered)
				}
			}
		})
	}
}

func cutRepository(repository string) (string, string, bool) {
	for i := range repository {
		if repository[i] == '/' {
			return repository[:i], repository[i+1:], true
		}
	}
	return repository, "", false
}

// A covered repository's open head whose check runs take two pages, of which the fold holds
// nothing, every webhook of it lost: the reconcile reads each page and the fold holds each check
// GitHub holds (R10).
func TestTheReconcileRepairsAMissedCheckOnAnOpenHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.pages[0] = "covered-repositories-page1.json"
	h := head{CIHead: contracts.CIHead{Owner: "cybermonklabs", Repo: "legion", Number: "7700", SHA: "8aef1e2f9b9ff40615df2ab3e08c6da8276f681f"},
		runs: "head-two-pages-check-runs-page-1.txt", suites: "head-two-pages-check-suites.txt", statuses: "head-two-pages-statuses.txt"}
	w.serve(h, true)
	w.github.Capture("/repositories/1146927990/commits/"+h.SHA+"/check-runs", 2, "head-two-pages-check-runs-page-2.txt")
	w.reconcile = withCovered(t, w, "cybermonklabs/legion")
	w.reconcile.Pass(w.ctx)
	if got := w.github.Count("/repositories/1146927990/commits/" + h.SHA + "/check-runs"); got != 1 {
		t.Fatalf("the reconcile read the second page of check runs %d times, want once", got)
	}
	w.requireRuns(h.CIHead, runNames(t, "head-two-pages-check-runs-page-1.txt", "head-two-pages-check-runs-page-2.txt"))
	if !w.reconcile.Covers("cybermonklabs", "legion") {
		t.Fatal("the finished reconcile does not cover the repository")
	}
}

// A covered repository's merged head, closed within the record's seven days, of which the fold
// holds nothing: the reconcile reads it from the listing of closed pull requests and the fold
// holds each check GitHub holds (R10).
func TestTheReconcileRepairsAMissedCheckOnAMergedHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := head{CIHead: contracts.CIHead{Owner: "cybermonklabs", Repo: "legion", Number: "5874", SHA: "1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b"},
		runs: "head-merged-check-runs.txt", suites: "head-merged-check-suites.txt", statuses: "head-merged-statuses.txt"}
	w.serve(h, false)
	w.reconcile = withCovered(t, w, "cybermonklabs/legion")
	w.reconcile.Pass(w.ctx)
	w.requireRuns(h.CIHead, runNames(t, "head-merged-check-runs.txt"))
	if pull, ok, _ := w.pulls.Pull(h.Owner, h.Repo, h.Number); !ok || pull.Open {
		t.Fatalf("the listing wrote %+v (%v) of the merged pull request, want it closed", pull, ok)
	}
}

// A covered repository's open head whose one context holds a pending, a success and a failure, read
// from the statuses list GitHub answers in any state with its created_at and its creator (a head of
// kubernetes/kubernetes, captured): the reconcile reads the list, and the fold of this branch holds
// each context's newest terminal status with its created_at. Recording every status, the pending
// one included, with its creator is INFRA-8376's evidence fold, which this branch does not hold.
func TestTheReconcileRecordsEachStatusWithItsCreator(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := head{CIHead: contracts.CIHead{Owner: "kubernetes", Repo: "kubernetes", Number: "135000", SHA: "0313e485ce721a36c07d1b1f41a108c3620adecb"},
		statuses: "head-status-history-statuses.txt"}
	w.serve(h, true)
	w.reconcile = withCovered(t, w, "kubernetes/kubernetes")
	w.reconcile.Pass(w.ctx)
	if got := w.github.Count("/repos/kubernetes/kubernetes/commits/" + h.SHA + "/statuses"); got != 1 {
		t.Fatalf("the reconcile read the statuses %d times, want once", got)
	}
	var statuses []struct {
		Context   string `json:"context"`
		State     string `json:"state"`
		CreatedAt string `json:"created_at"`
		Creator   struct {
			Login string `json:"login"`
		} `json:"creator"`
	}
	if err := json.Unmarshal(captured(t, "head-status-history-statuses.txt"), &statuses); err != nil {
		t.Fatal(err)
	}
	newest := map[string]int{}
	states := map[string]map[string]bool{}
	for i, status := range statuses {
		if states[status.Context] == nil {
			states[status.Context] = map[string]bool{}
		}
		states[status.Context][status.State] = true
		if _, seen := newest[status.Context]; !seen && contracts.TerminalStatusState(status.State) {
			newest[status.Context] = i
		}
	}
	if !states["tide"]["pending"] || !states["tide"]["success"] {
		t.Fatalf("the capture's context tide holds the states %v, want a pending and a success", states["tide"])
	}
	state := w.record(h.CIHead)
	if state == nil || len(state.Statuses) != len(newest) {
		t.Fatalf("the record holds %v, want the newest terminal status of each of %d contexts", state, len(newest))
	}
	for context, i := range newest {
		got, ok := state.Statuses[context]
		if !ok || got.State != statuses[i].State || got.CreatedAt != statuses[i].CreatedAt {
			t.Fatalf("the record holds %+v of %s, want its newest terminal status %+v", got, context, statuses[i])
		}
	}
	t.Run("each status in any state with its creator", func(t *testing.T) {
		t.Skip("waits on INFRA-8376: cistore.Status keeps no creator and no pending status; its evidence fold records each status with its creator")
	})
}

// A rate limit GitHub names holds the reconcile until GitHub's time, and every caller of the
// installation with it (R10): a 429 with Retry-After on the listing of pull requests, and an
// answer that leaves no request before its X-RateLimit-Reset. A pass before the time GitHub names
// calls GitHub not at all; the pass at that time reconciles the repository.
func TestTheReconcileWaitsForRetryAfterAndTheRateLimitReset(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait time.Duration
		plan func(w *world)
	}{
		{name: "Retry-After", wait: 60 * time.Second, plan: func(w *world) {
			w.github.Capture("/repos/acme/alpha/pulls", 1, "ratelimit-429.txt")
		}},
		{name: "the rate-limit reset", wait: 30 * time.Second, plan: func(w *world) {
			reset := w.clock.Now().Add(30 * time.Second).Unix()
			w.github.SetRate(func() http.Header {
				header := http.Header{}
				header.Set("X-RateLimit-Limit", "15000")
				header.Set("X-RateLimit-Used", "15000")
				header.Set("X-RateLimit-Remaining", "0")
				header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
				return header
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.reconcile = withCovered(t, w, "acme/alpha")
			row.plan(w)
			limitedAt := w.clock.Now()
			w.reconcile.Pass(w.ctx)
			if got := len(w.github.Received()); got != 1 {
				t.Fatalf("GitHub received %d requests of the limited pass, want the one it limited", got)
			}
			entry, err := w.state.Get(reads.BackoffKey("11"))
			if err != nil {
				t.Fatalf("the limit was not held for the installation: %v", err)
			}
			var held struct {
				Until time.Time `json:"until"`
			}
			if err := json.Unmarshal(entry.Value(), &held); err != nil || !held.Until.Equal(limitedAt.Add(row.wait)) {
				t.Fatalf("the installation is held until %s (%v), want %s", held.Until, err, limitedAt.Add(row.wait))
			}
			w.github.Capture("/repos/acme/alpha/pulls", 1, "")
			w.github.SetRate(nil)
			w.clock.Set(limitedAt.Add(row.wait - time.Second))
			w.reconcile.Pass(w.ctx)
			if got := len(w.github.Received()); got != 1 {
				t.Fatalf("GitHub received %d requests before the time it named, want none more", got)
			}
			w.clock.Set(limitedAt.Add(row.wait))
			w.reconcile.Pass(w.ctx)
			if got := w.github.Count("/repos/acme/alpha/pulls"); got != 3 || !w.reconcile.Covers("acme", "alpha") {
				t.Fatalf("the pass at the time GitHub named listed the pull requests %d times in all and covers the repository: %v; want both listings read and the repository covered",
					got, w.reconcile.Covers("acme", "alpha"))
			}
		})
	}
}

// withCovered is w's reconcile with a covered list that names repository alone, over the same
// budget, record and fold.
func withCovered(t *testing.T, w *world, repository string) *reconcile.Reconciler {
	t.Helper()
	w.pages = map[int]string{}
	w.dispatch.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		body, _ := json.Marshal(map[string]any{"items": []map[string]string{{"repo": repository}}, "total": 1, "limit": 100, "offset": 0})
		_, _ = rw.Write(body)
	})
	return w.reconcile
}
