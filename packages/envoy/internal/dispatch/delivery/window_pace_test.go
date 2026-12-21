package delivery

// The merge window reconcile's pace: each GraphQL query is followed by a wait that holds the
// reconcile to its share of GitHub's processing time.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	windowHeavyWidgetsPages = 9
	windowHeavyOtherPages   = 8
	windowHeavyQueries      = windowHeavyWidgetsPages + windowHeavyOtherPages + 2 // one queue read per repo
	// With the shallow census, 19 queries at 3.5 s each plus their waits take
	// 199.5 s at the ordinary share, still exercising the 204 s bound.
	windowHeavyTook = 3500 * time.Millisecond
)

// At the window's share of 20 s a minute (WindowGraphQLTimePerMinute), each query of a pass is
// followed by a wait of twice its duration.
func TestEachWindowQueryWaitsTwiceItsDuration(t *testing.T) {
	t.Parallel()
	heavy := windowHeavyPass(t, WindowGraphQLTimePerMinute)
	if heavy.err != nil || len(heavy.waits) != windowHeavyQueries {
		t.Fatalf("the pass made %d queries, each followed by its wait, and returned %v, want %d and no error", len(heavy.waits), heavy.err, windowHeavyQueries)
	}
	for i, wait := range heavy.waits {
		if wait != 2*windowHeavyTook {
			t.Fatalf("query %d took %s and was followed by a wait of %s, want %s", i+1, windowHeavyTook, wait, 2*windowHeavyTook)
		}
	}
}

func TestEachReadinessSweepQueryWaitsItsOwnShare(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	ctx := t.Context()
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("prime the repository with the ordinary pass: %v", err)
	}

	// At 18 s a minute, a 6 s query waits 14 s. The ordinary 20 s share
	// would wait 12 s and must not be used by the independent sweep.
	pace := newWindowPace(t, 6*time.Second)
	r.clock = pace.clock
	fake.mu.Lock()
	fake.beforeQuery = pace.query
	fake.mu.Unlock()
	waits, _, err := pace.runWithTimeout(t, windowReadinessSweepTimeout, func() error {
		return r.sweepGitHubReadiness(ctx)
	})
	if err != nil || len(waits) != 3 {
		t.Fatalf("the readiness sweep made %d queries and returned %v, want the queue, subject list, and candidate batch with no error", len(waits), err)
	}
	for i, wait := range waits {
		if wait != 14*time.Second {
			t.Fatalf("readiness sweep query %d waited %s, want 14s", i+1, wait)
		}
	}
	if got := readGitHubReadinessTest(t, r); got["head"] != "head-7" || got["conflict"] != "MERGEABLE" {
		t.Fatalf("the paced sweep did not record readiness for head-7: %v", got)
	}
}

// The heavy complete pass takes no more than 204 s on the fake clock. Negative control: the same
// pass at a share of 5 s a minute runs past the 4-minute pass deadline, where its own deadline
// (windowPassTimeout), on the clock its pace runs on, ends it before it finishes.
func TestAHeavyCompletePassStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	paced := windowHeavyPass(t, WindowGraphQLTimePerMinute)
	if paced.err != nil || len(paced.waits) != windowHeavyQueries {
		t.Fatalf("the complete pass made %d queries and returned %v, want %d and no error", len(paced.waits), paced.err, windowHeavyQueries)
	}
	if paced.took > 204*time.Second {
		t.Fatalf("the complete pass took %s, want at most 204s", paced.took)
	}
	control := windowHeavyPass(t, 5*time.Second)
	if control.took <= windowPassTimeout {
		t.Fatalf("control: the same pass at a share of 5 s a minute took %s, want more than %s", control.took, windowPassTimeout)
	}
	if !errors.Is(control.err, context.DeadlineExceeded) || len(control.waits) >= windowHeavyQueries {
		t.Fatalf("control: the same pass at a share of 5 s a minute made %d queries and returned %v, want its own %s deadline to end it before all %d queries",
			len(control.waits), control.err, windowPassTimeout, windowHeavyQueries)
	}
}

// windowHeavyRead is what windowHeavyPass answers of its pass: the span of each wait the pace
// armed after a query, in order, one for each query the pass made (windowPace.run fails the row at
// a query whose wait is never armed), the pass's time on the reconcile's clock, and what Pass
// returned.
type windowHeavyRead struct {
	waits []time.Duration
	took  time.Duration
	err   error
}

// windowHeavyPass runs a heavy complete pass with the reconcile paced to share, on a fake clock
// the row moves (windowPace). The two queues and the 9 and 8 shallow list pages
// are paced. The 720 rollback approval rows must not add any direct reads.
func windowHeavyPass(t *testing.T, share time.Duration) windowHeavyRead {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for _, repo := range []string{"acme/widgets", "acme/other"} {
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select $1, n, 'alice', n, 'APPROVED', 'head-' || n, now() from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
	}
	pace := newWindowPace(t, windowHeavyTook)
	var mu sync.Mutex
	pages := map[string]int{}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		pace.query()
		mu.Lock()
		defer mu.Unlock()
		name := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"])
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"nameWithOwner": name, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}}, "mergeQueue": nil}
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			pages[name]++
			last := windowHeavyWidgetsPages
			if name == "acme/other" {
				last = windowHeavyOtherPages
			}
			if !strings.Contains(body.Query, "first:100") || strings.Contains(body.Query, "latestOpinionatedReviews") ||
				strings.Contains(body.Query, "approvalCheck:") || strings.Contains(body.Query, "statusCheckRollup") ||
				strings.Contains(body.Query, "potentialMergeCommit") {
				t.Errorf("ordinary census of %s did not use a shallow list page: %s", name, body.Query)
			}
			data["repository"] = map[string]any{"nameWithOwner": name,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[name] < last, "endCursor": fmt.Sprint(pages[name])}, "nodes": []any{}}}
		default:
			t.Errorf("unexpected GraphQL read in the ordinary census of %s: %s", name, body.Query)
		}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
	r := NewWindowReconcile(pool, fake.newHoldingClient(), &windowTestCI{present: true}, []string{"acme/widgets", "acme/other"}, nil).
		WithGitHubReadiness([]string{"acme/widgets"})
	r.share, r.clock = share, pace.clock
	waits, took, err := pace.run(t, func() error { return r.Pass(ctx) })
	return windowHeavyRead{waits: waits, took: took, err: err}
}

// windowPace is the GraphQL pace of a reconcile whose clock is a fake only the row moves
// (WindowReconcile.clock), which stands at windowTestStart until then. The row's fake GitHub calls
// query as it begins to answer each query, which moves the fake by took, that query's time; run
// runs a Pass or a Refresh, and moves the fake forward past the wait the pace arms after each query
// (WindowReconcile.query, githubapp.GraphQLWait) once the reconcile has armed it. So each query's
// time is a move of the reconcile's own clock, and each wait is a timer the pace armed on it. The
// reconcile's GitHub client ends each call only at the test's give-up
// (githubtest.RequestDeadlineAtTheGiveUp: windowHeavyPass's newHoldingClient, a row's
// newWindowTestReconcile), because query holds each call until run takes its step, which on a
// loaded machine can come later than the client's own 20 s (githubapp.RequestTimeout) and would
// end the call as GitHub's own failure.
type windowPace struct {
	clock *clocktest.Fake
	took  time.Duration
	// steps carries, in the order they came, each query the fake GitHub began to answer and the
	// return of run's call.
	steps chan windowPaceStep
	// ended is closed once the row has ended, so a step nobody takes any more is dropped.
	ended <-chan struct{}
	// returned is set once run's call has returned, before its step is sent; each run clears it.
	returned atomic.Bool
}

// windowPaceStep is one step of a paced call: a query the fake GitHub began to answer, with at the
// moment its time moved the fake to (query), or, with returned set, the call's return and its
// error.
type windowPaceStep struct {
	at       time.Time
	returned bool
	err      error
}

// newWindowPace is a pace whose queries each take took, on a fake clock at windowTestStart.
func newWindowPace(t *testing.T, took time.Duration) *windowPace {
	return &windowPace{clock: clocktest.New(windowTestStart), took: took, steps: make(chan windowPaceStep), ended: t.Context().Done()}
}

// query is the fake GitHub's part of one query, made as it begins to answer it: it moves the fake
// by the query's time and tells run, with the moment that move reached, that a query was asked,
// whose wait the pace arms once the reconcile has its answer.
func (p *windowPace) query() {
	p.clock.Advance(p.took)
	select {
	case p.steps <- windowPaceStep{at: p.clock.Now()}:
	case <-p.ended:
	}
}

func (p *windowPace) run(t *testing.T, call func() error) ([]time.Duration, time.Duration, error) {
	t.Helper()
	return p.runWithTimeout(t, windowPassTimeout, call)
}

// runWithTimeout runs the paced call on a goroutine of its own. After each query it waits
// until the pace has armed its wait on the fake beside the call's own deadline,
// then moves the fake forward to that wait's end
// with Advance, which leaves the fake past that end when the reconcile the wait woke has begun its
// next query and moved the fake on; a Set would move it back, and undo that query's time. It
// returns once call has, with the span of each wait it moved past, in order, the call's time on
// the fake, and what call returned. A call that returns after a query without arming that query's
// wait, and a query that begins before the wait of the one before it is armed, fail the row at
// once, by name. A query whose wait is never armed while the call goes on, and a call that never
// returns, fail the row at the shared wait's give-up, naming what they waited for.
func (p *windowPace) runWithTimeout(t *testing.T, timeout time.Duration, call func() error) ([]time.Duration, time.Duration, error) {
	t.Helper()
	start := p.clock.Now()
	deadline := start.Add(timeout)
	p.returned.Store(false)
	go func() {
		err := call()
		// A move to the fake's present, under its lock, signals every wait on what is armed.
		p.returned.Store(true)
		p.clock.SetWhen(func(now time.Time, _ []time.Time) (time.Time, bool) { return now, true })
		select {
		case p.steps <- windowPaceStep{returned: true, err: err}:
		case <-p.ended:
		}
	}()
	var waits []time.Duration
	for {
		step := testwait.Receive(t, "the paced call's next query, or its return", p.steps)
		if step.returned {
			return waits, p.clock.Now().Sub(start), step.err
		}
		// The wait and the deadline, or a change of the fake that comes before them only on a
		// defect: a returning call marks its return on the fake before its step is sent, and a
		// query that begins moves the fake (query), so the wait wakes on the fake's own change in
		// both. A change counts from the moment this step's query reached (step.at), so it includes
		// a next query that moved the fake before this step was received.
		now := step.at
		changed := func() bool {
			return p.returned.Load() || !p.clock.Now().Equal(now)
		}
		armed := p.clock.AwaitArmedWhere(t, "the pace's wait after a query, beside the call's own deadline (at least 2 timers armed on the fake clock)", func(armed []time.Time) bool {
			return len(armed) >= 2 || changed()
		})
		if changed() || len(armed) < 2 {
			next := testwait.Receive(t, "the paced call's step that came before the pace's wait", p.steps)
			if next.returned {
				t.Fatalf("the paced call returned %v after a query without arming that query's wait (armed on the fake: %v, the fake at %v)", next.err, p.clock.Armed(), p.clock.Now())
			}
			t.Fatalf("a query began before the pace armed the wait of the one before it (armed on the fake: %v, the fake at %v)", p.clock.Armed(), p.clock.Now())
		}
		// Earliest first: the wait, unless it ends at or past the deadline. end is after the fake's
		// present: every pending deadline is, since a timer due by the present has fired, and nothing
		// has moved the fake since now, since the reconcile sleeps on its wait until this move.
		end := armed[0]
		if end.Equal(deadline) {
			end = armed[1]
		}
		span := end.Sub(p.clock.Now())
		waits = append(waits, span)
		p.clock.Advance(span)
	}
}
