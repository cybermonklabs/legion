//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// heldCount is what one path of a held task-head return costs: the GitHub requests of the
// settler's client, charged (every answer but 304) and in total (304 answers included), the calls
// to the conflict worker, and join's decision at the end.
type heldCount struct {
	charged, total, worker int
	decision               string
}

// heldMainRequests is what each path cost on main 8e7b3e53c66a0a7f7a26d5f277467887ba3f6010, measured
// with this file: a held return read GitHub's branch head again on each step of the settler's
// backoff.
var heldMainRequests = map[string]heldCount{
	"base_push_after_5s":           {charged: 3, total: 5, worker: 2, decision: "pass"},
	"base_push_after_20m":          {charged: 3, total: 10, worker: 2, decision: "pass"},
	"nothing_moves":                {charged: 3, total: 18, worker: 0, decision: "pass"},
	"push_burst":                   {charged: 5, total: 7, worker: 4, decision: "pass"},
	"revert_then_reconcile":        {charged: 4, total: 6, worker: 1, decision: "stale"},
	"lost_event_reconcile_repairs": {charged: 3, total: 8, worker: 2, decision: "pass"},
	"branch_read_fails_100s":       {charged: 6, total: 10, worker: 2, decision: "pass"},
	"unrelated_owe_while_held":     {charged: 3, total: 17, worker: 3, decision: "pass"},
	"own_commit_then_base_push":    {charged: 3, total: 7, worker: 1, decision: "stale"},
}

// TestAHeldReturnReadsGitHubNoMoreThanMain runs case 9b of
// TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain (a merge of a main newer than the
// recorded base, so GitHub's branch head is not the recorded base and the return is held) through
// two hours on each path below, on a clock that the test moves by moving the stored times of the
// check-states marks back. It counts every request of the settler's GitHub client and every call
// to its conflict worker, and requires each count no larger than main's (heldMainRequests), and
// join's decision at the end the same as main's.
func TestAHeldReturnReadsGitHubNoMoreThanMain(t *testing.T) {
	t.Parallel()
	for _, path := range heldPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			run := newHeldRun(t, path)
			run.until(t, 2*time.Hour)
			got := run.count(t)
			t.Logf("%s: charged %d, total %d, worker %d, branch reads at %v, decision %s",
				path.name, got.charged, got.total, got.worker, run.github.branchReads(), got.decision)
			main, measured := heldMainRequests[path.name]
			switch {
			case !measured:
				t.Errorf("no count of main for %s: this head is %+v", path.name, got)
			case got.charged > main.charged || got.total > main.total || got.worker > main.worker:
				t.Errorf("%s costs %+v; main costs %+v", path.name, got, main)
			case got.decision != main.decision:
				t.Errorf("%s ends with join's receipt %q; main ends with %q", path.name, got.decision, main.decision)
			}
		})
	}
}

// TestAHeldReturnWaitsForTheBaseWrite holds the return (case 9b) and requires that it reads
// GitHub's branch head again only after a write of the recorded base or at the backstop.
//
//   - nothing_moves: in three hours with no write of the base, and with the issue owed again for
//     another reason after two minutes, the settler reads the branch head once when the head
//     moves, and then at most once an hour (the backstop, CheckStatesSchedule.HeldBackstop).
//   - base_push_returns: the head is an own commit after the merge, so the return is due once the
//     record catches up. The base write five minutes later makes the next settle read again and
//     send join's delivery back, within the backoff step that main would have read at.
func TestAHeldReturnWaitsForTheBaseWrite(t *testing.T) {
	t.Parallel()
	t.Run("nothing_moves", func(t *testing.T) {
		t.Parallel()
		run := newHeldRun(t, heldPath{name: "nothing_moves", events: []heldEvent{{2 * time.Minute, heldOwe}}})
		run.until(t, 3*time.Hour)
		reads := run.github.branchReads()
		if len(reads) == 0 || reads[0] > time.Minute {
			t.Fatalf("the branch head was read at %v; want a read when the head moved", reads)
		}
		for index := 1; index < len(reads); index++ {
			if reads[index]-reads[index-1] < time.Hour {
				t.Fatalf("with nothing moved the branch head was read at %v: two reads less than an hour apart", reads)
			}
		}
		if decision := run.r.Decision(t); decision != "pass" {
			t.Fatalf("join's receipt is %q after three held hours; want pass", decision)
		}
	})
	t.Run("base_push_returns", func(t *testing.T) {
		t.Parallel()
		run := newHeldRun(t, heldPath{name: "base_push_returns", ownCommit: true, events: []heldEvent{{5 * time.Minute, heldBasePush(1)}}})
		run.until(t, 10*time.Minute)
		reads := run.github.branchReads()
		if len(reads) < 2 || reads[1] < 5*time.Minute || reads[1] > 7*time.Minute+35*time.Second {
			t.Fatalf("the branch head was read at %v; want a read when the head moved and the next one after the base write at 5m, by main's backoff step at 7m30s", reads)
		}
		if decision := run.r.Decision(t); decision != "stale" {
			t.Fatalf("join's receipt is %q ten minutes after the head moved and five after the base write; want stale", decision)
		}
	})
}

type heldPath struct {
	name      string
	ownCommit bool
	failFor   time.Duration
	events    []heldEvent
}

type heldEvent struct {
	at time.Duration
	do func(t *testing.T, run *heldRun)
}

func heldPaths() []heldPath {
	return []heldPath{
		{name: "base_push_after_5s", events: []heldEvent{{5 * time.Second, heldBasePush(1)}}},
		{name: "base_push_after_20m", events: []heldEvent{{20 * time.Minute, heldBasePush(1)}}},
		{name: "nothing_moves"},
		{name: "push_burst", events: []heldEvent{
			{5 * time.Second, heldBasePush(1)}, {6 * time.Second, heldTip(2)}, {7 * time.Second, heldBasePush(2)},
			{8 * time.Second, heldTip(3)}, {9 * time.Second, heldBasePush(3)},
		}},
		{name: "revert_then_reconcile", events: []heldEvent{{3 * time.Minute, heldTip(0)}, {5 * time.Minute, heldReconcile}}},
		{name: "lost_event_reconcile_repairs", events: []heldEvent{{5 * time.Minute, heldReconcile}}},
		{name: "branch_read_fails_100s", failFor: 100 * time.Second, events: []heldEvent{{20 * time.Minute, heldBasePush(1)}}},
		{name: "unrelated_owe_while_held", events: []heldEvent{{2 * time.Minute, heldOwe}, {20 * time.Minute, heldBasePush(1)}}},
		{name: "own_commit_then_base_push", ownCommit: true, events: []heldEvent{{5 * time.Minute, heldBasePush(1)}}},
	}
}

// heldBasePush is the push event of main at mains[n]: Dispatch records it as the base.
func heldBasePush(n int) func(t *testing.T, run *heldRun) {
	return func(t *testing.T, run *heldRun) {
		run.r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, run.mains[n], mergewindowtest.Repo)
	}
}

// heldTip moves GitHub's head of main to mains[n] with no event.
func heldTip(n int) func(t *testing.T, run *heldRun) {
	return func(t *testing.T, run *heldRun) { run.github.setTip(run.mains[n]) }
}

// heldReconcile is the window reconcile's pass: it writes GitHub's head of main as the base, also
// where the record holds it already.
func heldReconcile(t *testing.T, run *heldRun) {
	run.r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, run.github.currentTip(), mergewindowtest.Repo)
}

// heldOwe owes the issue's check states again for a reason other than its head or base.
func heldOwe(t *testing.T, run *heldRun) {
	run.r.h.Exec(`select check_states_owe($1)`, run.r.f.Issue.Key)
}

type heldRun struct {
	r       *approvalCommitRig
	path    heldPath
	settler *api.CheckStatesSettlerForTest
	github  *heldGitHub
	worker  *heldWorker
	mains   []string
	start   time.Time
	shifted atomic.Int64
	next    int
}

// newHeldRun builds the approval-commit rig, a settler whose GitHub client and conflict worker
// count what they are asked, and the commits of main the path uses: mains[0] is the recorded base,
// and mains[1..3] each move main past the one before. Then the pull request's head moves to a
// merge of mains[1], an own commit after it where the path says so, and GitHub's head of main is
// mains[1] while the record holds mains[0].
func newHeldRun(t *testing.T, path heldPath) *heldRun {
	t.Helper()
	r := newApprovalCommitRig(t)
	run := &heldRun{r: r, path: path, mains: []string{r.base}}
	for n := 1; n <= 3; n++ {
		run.mains = append(run.mains, r.h.Origin.Commit(t, r.worktree, run.mains[n-1], fmt.Sprintf("main moves to %d", n),
			map[string]string{fmt.Sprintf("main_%d.txt", n): "moved\n"}))
	}
	run.github = &heldGitHub{tip: r.base, clock: run.clock, failFor: path.failFor}
	joined := &apitest.JoinedContentGitTransport{Dir: r.worktree, Env: r.h.Origin.Environment(), Compared: make(map[[2]string]int)}
	run.github.next = joined
	deps := (*api.ServerDepsForTest(r.f.Served))
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: run.github}))
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	joined.ContentsToken = token
	run.worker = &heldWorker{next: conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)}
	server := httptest.NewServer(run.worker)
	t.Cleanup(server.Close)
	deps.ConflictWorker = conflicts.NewClient(server.URL, server.Client())
	run.settler = api.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})

	tree := r.git(t, "merge-tree", "--write-tree", run.mains[1], r.reported)
	head := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", run.mains[1], "-m", "Merge a main newer than the recorded base")
	r.h.Origin.Push(t, r.worktree, head)
	if path.ownCommit {
		head = r.h.Origin.Commit(t, r.worktree, head, "An own commit after the merge", map[string]string{"own.txt": "own\n"})
	}
	run.github.reset()
	run.worker.reset()
	run.github.setTip(run.mains[1])
	r.readHead(t, head, "main")
	run.start = time.Now()
	return run
}

func (run *heldRun) clock() time.Duration {
	return time.Since(run.start) + time.Duration(run.shifted.Load())
}

// until settles the issue whenever a mark of it is due, applies each event of the path at its
// time, and moves the clock to the next of those, up to horizon.
func (run *heldRun) until(t *testing.T, horizon time.Duration) {
	t.Helper()
	for {
		for run.next < len(run.path.events) && run.path.events[run.next].at <= run.clock() {
			run.path.events[run.next].do(t, run)
			run.next++
		}
		settleRounds(t, run.settler, run.r.f.Issue.Key)
		now := run.clock()
		step := horizon - now
		if run.next < len(run.path.events) {
			step = min(step, run.path.events[run.next].at-now)
		}
		if due, held := run.nextDue(t); held {
			step = min(step, max(due, time.Millisecond))
		}
		if step <= 0 {
			return
		}
		run.shift(t, step)
		run.shifted.Add(int64(step))
	}
}

func (run *heldRun) nextDue(t *testing.T) (time.Duration, bool) {
	t.Helper()
	var seconds *float64
	if err := run.r.f.Database.Pool.QueryRow(t.Context(), `select extract(epoch from min(due_at) - now())::float8
		from check_states_owed where issue_key = $1`, run.r.f.Issue.Key).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if seconds == nil {
		return 0, false
	}
	return time.Duration(*seconds * float64(time.Second)), true
}

// shift moves every stored time of the check-states marks back by by, which reads to the settler
// as the clock moving on by by. It finds the columns in the catalog, so it moves the marks of
// main's schema and of any table a later schema adds to them.
func (run *heldRun) shift(t *testing.T, by time.Duration) {
	t.Helper()
	rows, err := run.r.f.Database.Pool.Query(t.Context(), `select table_name::text, column_name::text, data_type = 'ARRAY'
		from information_schema.columns where table_schema = 'public'
		  and table_name in ('check_states_owed', 'check_states_base_waits')
		  and (data_type = 'timestamp with time zone' or udt_name = '_timestamptz')
		order by table_name, column_name`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct {
		table, name string
		array       bool
	}
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.table, &c.name, &c.array); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("the catalog names no time column of the check-states marks, so the clock cannot move")
	}
	for _, c := range columns {
		moved := fmt.Sprintf(`%s - make_interval(secs => $1)`, c.name)
		if c.array {
			moved = fmt.Sprintf(`array(select at - make_interval(secs => $1) from unnest(%s) with ordinality as step (at, n) order by step.n)`, c.name)
		}
		run.r.h.Exec(fmt.Sprintf(`update %s set %s = %s`, c.table, c.name, moved), by.Seconds())
	}
}

func (run *heldRun) count(t *testing.T) heldCount {
	t.Helper()
	charged, total := run.github.counts()
	return heldCount{charged: charged, total: total, worker: run.worker.count(), decision: run.r.Decision(t)}
}

// heldGitHub counts every request of the settler's GitHub client. It answers GitHub's exact read
// of main's head with tip, with tip as its ETag and 304 to a request that names that ETag, and
// with 500 while the clock is below failFor; it passes every other request on.
type heldGitHub struct {
	next    http.RoundTripper
	clock   func() time.Duration
	failFor time.Duration

	mu             sync.Mutex
	tip            string
	charged, total int
	reads          []time.Duration
}

func (g *heldGitHub) RoundTrip(request *http.Request) (*http.Response, error) {
	branch := request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/repos/"+mergewindowtest.Repo+"/git/ref/heads/main")
	g.mu.Lock()
	g.total++
	tip := g.tip
	if branch {
		g.reads = append(g.reads, g.clock())
	}
	g.mu.Unlock()
	if !branch {
		response, err := g.next.RoundTrip(request)
		if err == nil && response.StatusCode != http.StatusNotModified {
			g.charge()
		}
		return response, err
	}
	answer := httptest.NewRecorder()
	etag := `"` + tip + `"`
	switch {
	case g.clock() < g.failFor:
		g.charge()
		answer.WriteHeader(http.StatusInternalServerError)
	case request.Header.Get("If-None-Match") == etag:
		answer.Header().Set("ETag", etag)
		answer.WriteHeader(http.StatusNotModified)
	default:
		g.charge()
		answer.Header().Set("Content-Type", "application/json")
		answer.Header().Set("ETag", etag)
		fmt.Fprintf(answer, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, tip)
	}
	return answer.Result(), nil
}

func (g *heldGitHub) charge() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.charged++
}

func (g *heldGitHub) setTip(tip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tip = tip
}

func (g *heldGitHub) currentTip() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tip
}

func (g *heldGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.charged, g.total, g.reads = 0, 0, nil
}

func (g *heldGitHub) counts() (charged, total int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.charged, g.total
}

func (g *heldGitHub) branchReads() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Duration(nil), g.reads...)
}

// heldWorker counts the calls to the conflict worker.
type heldWorker struct {
	next  http.Handler
	mu    sync.Mutex
	calls int
}

func (w *heldWorker) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	w.mu.Lock()
	w.calls++
	w.mu.Unlock()
	w.next.ServeHTTP(response, request)
}

func (w *heldWorker) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = 0
}

func (w *heldWorker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}
