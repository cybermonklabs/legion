package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The budget tests hold the fake clock and move it only in their hooks, and tune each allowance and
// bound in whole seconds of it: every real statement timeout they meet is that bound turned into
// statement_timeout, and every barrier they release lands a second or more from the bound it tests.

// filteredBudgetLockKey is the advisory lock a test holds so that an item whose batch first waits
// for it ends in SQLSTATE 55P03 at the queue's lock bound (meaningArmsLockWait) and is handed to the
// first helper. Each test's database is its own, and so are its advisory locks.
const filteredBudgetLockKey = 7302001

// filteredBudgetStep is what a test does to one item of a filtered search: the attempt-th item of
// path in project ("" for the pass) that the queue takes, or the attempt-th of its statements that
// starts (0 for each), on a connection of roles (any where none is named).
type filteredBudgetStep struct {
	path    meaningFilteredPath
	project string
	attempt int
	roles   []meaningRole
	// left sets the fake clock so that much of the search's bound is left; advance moves it on.
	left, advance time.Duration
	// sleep and lock each put a statement first in the item's batch, under its allowance: select
	// pg_sleep(sleep), or a wait for filteredBudgetLockKey, which the test holds.
	sleep time.Duration
	lock  bool
	// hold keeps the item at a Go barrier, before its allowance is fixed, until the test lets it go.
	hold bool
	// opens and awaits name a gate of the search: the item that opens one lets go each item that
	// awaits it, which waits for it at a Go barrier before its allowance is fixed.
	opens, awaits string
}

var filteredBudgetPathNames = map[meaningFilteredPath]string{
	meaningFilteredPass:        "pass",
	meaningFilteredCode:        "code read",
	meaningFilteredWalk:        "walk",
	meaningFilteredFallback:    "fallback",
	meaningFilteredFirstSearch: "first-search walk",
}

func (step filteredBudgetStep) String() string {
	return fmt.Sprintf("%s of %q, attempt %d", filteredBudgetPathNames[step.path], step.project, step.attempt)
}

func (step filteredBudgetStep) matches(key filteredBudgetKey, attempt int, role meaningRole, anyRole bool) bool {
	return step.path == key.path && step.project == key.project && (step.attempt == 0 || step.attempt == attempt) &&
		(anyRole || len(step.roles) == 0 || slices.Contains(step.roles, role))
}

// filteredBudgetPlan is one search's steps: before each item's allowance is fixed
// (server.beforeMeaningItem), and once a statement of it starts under its allowance
// (server.meaningFilteredSeen).
type filteredBudgetPlan struct {
	before, started []filteredBudgetStep
}

type filteredBudgetKey struct {
	path    meaningFilteredPath
	project string
}

// filteredBudgetRun is a plan installed on a world's server for its next search, with what its
// hooks saw: how many items and statement starts of each path and project, which steps fired, and
// for each fallback start the count of its slice's fallback starts up to it, read before its batch
// is sent and so before its slice's deadline.
type filteredBudgetRun struct {
	w        *filteredWorld
	plan     filteredBudgetPlan
	start    time.Time
	bound    time.Duration
	arrived  chan struct{}
	release  func()
	proceeds chan struct{}

	mu           sync.Mutex
	taken        map[filteredBudgetKey]int
	starts       map[filteredBudgetKey]int
	beforeFired  []bool
	startedFired []bool
	fallbacks    map[string][]int
	gates        map[string]chan struct{}
	openGate     map[string]func()
}

// budgetRun installs plan for w's next search. The fake clock stands where that search starts, so
// a step's left counts from its deadline.
func (w *filteredWorld) budgetRun(t *testing.T, plan filteredBudgetPlan) *filteredBudgetRun {
	t.Helper()
	run := &filteredBudgetRun{
		w: w, plan: plan, start: w.clock.Now(), bound: w.served.searchBound,
		arrived: make(chan struct{}, 1), proceeds: make(chan struct{}),
		taken: map[filteredBudgetKey]int{}, starts: map[filteredBudgetKey]int{},
		beforeFired: make([]bool, len(plan.before)), startedFired: make([]bool, len(plan.started)),
		fallbacks: map[string][]int{}, gates: map[string]chan struct{}{}, openGate: map[string]func(){},
	}
	run.release = sync.OnceFunc(func() { close(run.proceeds) })
	testcleanup.Add(t, run.release)
	for _, step := range plan.before {
		for _, name := range []string{step.opens, step.awaits} {
			if _, made := run.gates[name]; name == "" || made {
				continue
			}
			gate := make(chan struct{})
			run.gates[name], run.openGate[name] = gate, sync.OnceFunc(func() { close(gate) })
			testcleanup.Add(t, run.openGate[name])
		}
	}
	w.served.beforeMeaningItem = run.beforeItem
	w.served.meaningFilteredSeen = run.seen
	return run
}

func (r *filteredBudgetRun) beforeItem(_ context.Context, seen meaningItemSeen) []string {
	if seen.filtered == 0 {
		return nil
	}
	key := filteredBudgetKey{seen.filtered, seen.project}
	var extra []string
	var awaits []chan struct{}
	hold := false
	r.mu.Lock()
	r.taken[key]++
	attempt := r.taken[key]
	for at, step := range r.plan.before {
		if !step.matches(key, attempt, seen.role, false) {
			continue
		}
		r.beforeFired[at] = true
		if step.left > 0 {
			r.w.clock.Set(r.start.Add(r.bound - step.left))
		}
		if step.advance > 0 {
			r.w.clock.Advance(step.advance)
		}
		if step.lock {
			extra = append(extra, fmt.Sprintf("select pg_advisory_xact_lock(%d)", filteredBudgetLockKey))
		}
		if step.sleep > 0 {
			extra = append(extra, fmt.Sprintf("select pg_sleep(%.3f)", step.sleep.Seconds()))
		}
		hold = hold || step.hold
		if step.opens != "" {
			r.openGate[step.opens]()
		}
		if step.awaits != "" {
			awaits = append(awaits, r.gates[step.awaits])
		}
	}
	r.mu.Unlock()
	if hold {
		r.arrived <- struct{}{}
		<-r.proceeds
	}
	for _, gate := range awaits {
		<-gate
	}
	return extra
}

// seen records event as the fixture's hook does. A pass's end arrives under its queue's lock, so
// nothing here waits.
func (r *filteredBudgetRun) seen(event meaningFilteredEvent) {
	r.w.mu.Lock()
	r.w.events = append(r.w.events, event)
	r.w.mu.Unlock()
	if !event.started {
		return
	}
	key := filteredBudgetKey{event.path, event.project}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts[key]++
	attempt := r.starts[key]
	if event.path == meaningFilteredFallback {
		r.fallbacks[event.project] = append(r.fallbacks[event.project], attempt)
	}
	for at, step := range r.plan.started {
		if step.matches(key, attempt, 0, true) {
			r.startedFired[at] = true
			r.w.clock.Advance(step.advance)
		}
	}
}

// requireFired fails t for each step of the plan its search never reached.
func (r *filteredBudgetRun) requireFired(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for at, step := range r.plan.before {
		if !r.beforeFired[at] {
			t.Errorf("the search took no %s", step)
		}
	}
	for at, step := range r.plan.started {
		if !r.startedFired[at] {
			t.Errorf("the search started no statement of the %s", step)
		}
	}
}

// fallbackStarts is each start of project's fallback, as the count of its fallback starts so far.
func (r *filteredBudgetRun) fallbackStarts(project string) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fallbacks[project])
}

// budgetStarted is the projects of the last search's statement starts on path, in order.
func (w *filteredWorld) budgetStarted(path meaningFilteredPath) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var projects []string
	for _, event := range w.events {
		if event.started && event.path == path {
			projects = append(projects, event.project)
		}
	}
	return projects
}

// filteredDependents is the dependent slices of a search of project, in the order the queue takes
// them: for every project, each project the reader reads.
func filteredDependents(project string) []string {
	if project == "" {
		return []string{filteredFar, filteredNear}
	}
	return []string{project}
}

// filteredLast is the dependent slice of a search of project that the queue takes last.
func filteredLast(project string) string {
	dependents := filteredDependents(project)
	return dependents[len(dependents)-1]
}

// filteredWaiting is how many dependent slices of a search of project wait when the queue takes
// target's, target's own among them.
func filteredWaiting(project, target string) int {
	dependents := filteredDependents(project)
	return len(dependents) - slices.Index(dependents, target)
}

// filteredLeft is the time a search must have left for an item that starts with waiting items
// waiting, its own among them, among takers connections taking items, to have share as its share
// of it (meaningShareReserve kept for the search's final work).
func filteredLeft(share time.Duration, waiting, takers int) time.Duration {
	return meaningShareReserve + time.Duration((waiting+takers-1)/takers)*share
}

// requireFilteredDependents fails t unless the last search's code reads started on the dependent
// slices in the order filteredDependents gives, which the expected shares count on.
func (w *filteredWorld) requireFilteredDependents(t *testing.T, project string) {
	t.Helper()
	if got, want := slices.Compact(w.budgetStarted(meaningFilteredCode)), filteredDependents(project); !slices.Equal(got, want) {
		t.Fatalf("fixture: the search's code reads started on %v, want the dependent slices in the queue's order %v", got, want)
	}
}

// budgetAnswer is the answer of a search of project whose slices of kind each hand up what read
// hands up of them, but omitted's, which are left out.
func (w *filteredWorld) budgetAnswer(kind, project string, filter filteredFilter, read func(kind, project string, filter filteredFilter) []filteredRow, omitted ...string) []string {
	var handed [][]filteredRow
	for _, from := range filteredProjects(project) {
		if !slices.Contains(omitted, from) {
			handed = append(handed, read(kind, from, filter))
		}
	}
	return w.answer(project, handed...)
}

// filteredBudgetFilter is the filter every budget search sets: author, which reads its own index.
func filteredBudgetFilter(t *testing.T) filteredFilter {
	t.Helper()
	at := slices.IndexFunc(filteredFilters, func(filter filteredFilter) bool { return filter.name == "author" })
	if at < 0 {
		t.Fatal("the fixture has no author filter")
	}
	return filteredFilters[at]
}

// budgetSearch is the budget tests' search of kind in project: every dependent slice at or below T,
// with R ample, so no row bound moves a path.
func (w *filteredWorld) budgetSearch(t *testing.T, kind, project string) filteredSearchOf {
	t.Helper()
	filter := filteredBudgetFilter(t)
	return filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)}
}

// tuneFilteredBudget gives each kind's filtered work the allowance A_f, and where fraction is not
// 0 its pass that fraction f of it, beside the R and T each of the fixture's searches sets.
func tuneFilteredBudget(w *filteredWorld, allowance time.Duration, fraction float64) {
	w.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		w.mu.Lock()
		defer w.mu.Unlock()
		budget.allowance, budget.passRows, budget.exactWindows = allowance, w.passRows, w.exact
		if fraction != 0 {
			budget.passFraction = fraction
		}
		return budget
	}
}

// filteredOnConn0 has conn 0 take every item alone, so the share divides by one connection.
func filteredOnConn0(w *filteredWorld) {
	w.served.meaningArmsInline = true
}

// filteredBesideFirstHelper has conn 0 take every item of the shared queue beside a first helper
// that takes only the items handed to it, and so takes each item a lock wait ends on conn 0 again;
// both count among the connections taking items. The helper waits for its connection as long as
// the machine's load needs.
func filteredBesideFirstHelper(w *filteredWorld) {
	w.served.meaningQueueHelpers, w.served.meaningFirstHelperOffShared, w.served.meaningArmsAcquire = 1, true, time.Minute
}

// filteredOnOtherHelper has another helper, neither conn 0 nor the first helper, take every item of
// the shared queue.
func filteredOnOtherHelper(w *filteredWorld) {
	w.served.meaningQueueHelpers, w.served.meaningArmsAcquire = 2, time.Minute
	w.served.meaningFirstHelperOffShared, w.served.meaningConn0OffShared = true, true
}

// holdFilteredBudgetLock holds filteredBudgetLockKey on a connection of the test's own, until the
// test ends.
func holdFilteredBudgetLock(t *testing.T, w *filteredWorld) {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to hold the advisory lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "select pg_advisory_lock($1)", filteredBudgetLockKey); err != nil {
		t.Fatalf("hold the advisory lock: %v", err)
	}
}

// eachFilteredBudget runs check for each kind, on a search of FFAR and on one of every project the
// reader reads, one after the other on one world.
func eachFilteredBudget(t *testing.T, check func(t *testing.T, kind, project string)) {
	t.Helper()
	for _, kind := range filteredKinds {
		for _, project := range []string{filteredFar, ""} {
			t.Run(fmt.Sprintf("%s, %s", kind, filteredScope(project)), func(t *testing.T) {
				check(t, kind, project)
			})
		}
	}
}

// requireFilteredBoundary runs of twice, with target's work held by a barrier the plan places,
// released a second before share, the bound that work's statement runs under, and a second past
// it: before, the search answers every slice's code read, unmarked; past, it leaves target's slice
// out, marked filter_budget.
func (w *filteredWorld) requireFilteredBoundary(t *testing.T, of filteredSearchOf, target string, share time.Duration, plan func(sleep time.Duration) filteredBudgetPlan) {
	t.Helper()
	t.Run("released before the boundary", func(t *testing.T) {
		run := w.budgetRun(t, plan(share-time.Second))
		got := w.search(t, of)
		run.requireFired(t)
		w.requireFilteredDependents(t, of.project)
		w.requireAnswer(t, got, w.exactCodeAnswer(of.kind, of.project, of.filter), "")
	})
	t.Run("released past it", func(t *testing.T) {
		run := w.budgetRun(t, plan(share+time.Second))
		got := w.search(t, of)
		run.requireFired(t)
		w.requireAnswer(t, got, w.budgetAnswer(of.kind, of.project, of.filter, w.code, target), searchCauseFilterBudget)
	})
}

// A filtered slice's work runs under the smaller of what its kind's allowance leaves and its share
// of the search's time left: (time left − meaningShareReserve) ÷ ⌈items waiting, its own among
// them, ÷ connections taking items⌉, read at each of its statements' starts. Each row puts the
// share below A_f by the time left, the items waiting or the connections taking them, and releases
// a barrier on the slice's work on either side of the share it computes: before, the slice's rows
// are in the answer; past, they are not, and the answer, its record and the degraded counter mark
// it meaning_partial with filter_budget. The clock moves while the slices wait for their pass, or
// while the slice waits for its connection.
func TestFilteredSliceUsesRemainingDeadlineShare(t *testing.T) {
	t.Parallel()
	const allowance = 30 * time.Second
	t.Run("the time left and the slices waiting", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		filteredOnConn0(w)
		tuneFilteredBudget(w, allowance, 0)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			const share = 2 * time.Second
			left := filteredLeft(share, filteredWaiting(project, filteredFar), 1)
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, share, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredPass, attempt: 1, left: left},
					{path: meaningFilteredCode, project: filteredFar, attempt: 1, sleep: sleep},
				}}
			})
		})
	})
	t.Run("two connections taking items", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		filteredBesideFirstHelper(w)
		tuneFilteredBudget(w, allowance, 0)
		holdFilteredBudgetLock(t, w)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			// With two slices waiting, the share one connection would leave at this time left is
			// 2 s, a second below the barrier released before the boundary.
			share := 4 * time.Second
			if project != "" {
				share = 2 * time.Second
			}
			left := filteredLeft(share, filteredWaiting(project, filteredFar), 2)
			// The pass's first statement waits for the lock on conn 0 and goes to the first helper,
			// which so takes an item from inside its loop of taking items, where it stays while any
			// item waits; conn 0 then waits at a gate that only the helper's retry of the pass opens
			// before it reads FFAR's share, so the helper counts among the connections taking items.
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, share, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredPass, attempt: 1, roles: []meaningRole{meaningConn0}, left: left, lock: true},
					{path: meaningFilteredPass, attempt: 2, roles: []meaningRole{meaningFirstHelper}, opens: "the first helper takes items"},
					{path: meaningFilteredCode, project: filteredFar, attempt: 1, roles: []meaningRole{meaningConn0}, awaits: "the first helper takes items", sleep: sleep},
				}}
			})
		})
	})
	t.Run("no share left", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		filteredOnConn0(w)
		tuneFilteredBudget(w, allowance, 0)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			of, target := w.budgetSearch(t, kind, project), filteredLast(project)
			run := w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
				{path: meaningFilteredCode, project: target, attempt: 1, left: meaningShareReserve},
			}})
			got := w.search(t, of)
			run.requireFired(t)
			if started := slices.Index(w.budgetStarted(meaningFilteredCode), target); started >= 0 {
				t.Errorf("%s started %s's code read with no share left", got.what, target)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, target), searchCauseFilterBudget)
		})
	})
	t.Run("a share that tightens between two statements of one slice", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		filteredBesideFirstHelper(w)
		tuneFilteredBudget(w, allowance, 0)
		holdFilteredBudgetLock(t, w)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			// The slice's first statement starts with 6 s of share, waits for the lock and goes to
			// the first helper; its second starts 3 s later with 3 s of share.
			const first, moved = 7 * time.Second, 3 * time.Second
			target := filteredLast(project)
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), target, first-moved-meaningShareReserve, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredPass, attempt: 1, left: first},
					{path: meaningFilteredCode, project: target, attempt: 1, roles: []meaningRole{meaningConn0}, lock: true},
					{path: meaningFilteredCode, project: target, attempt: 2, roles: []meaningRole{meaningFirstHelper}, left: first - moved, sleep: sleep},
				}}
			})
		})
	})
	t.Run("an allowance smaller than the share", func(t *testing.T) {
		t.Parallel()
		const allowance = 2 * time.Second
		w := newFilteredWorld(t)
		filteredOnConn0(w)
		tuneFilteredBudget(w, allowance, 0)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, allowance, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredCode, project: filteredFar, attempt: 1, sleep: sleep},
				}}
			})
		})
	})
}

// A filtered search's pass and a dependent slice's code read each run under a bound of their own,
// and a real statement timeout of either rolls its connection back to the item's savepoint and the
// search goes on: with live rows below R and every count at or below T, so no row bound moves a
// path, a pass held past its box proves no count, and each dependent slice's fallback walk answers
// within its allowance, marked filter_budget; a code read held past its slice's deadline leaves its
// slice out, marked, and starts no fallback. Each time the other slices and the page answer their
// known rows, and a later search answers every slice's code read. Each runs on conn 0 and, with
// its barrier on another helper alone, there too. A search whose caller ends it while its pass
// waits answers nothing, as before.
func TestFilteredPassAndExactReadTimeoutsRecover(t *testing.T) {
	t.Parallel()
	const allowance = 4 * time.Second
	for _, on := range []struct {
		name  string
		role  meaningRole
		serve func(*filteredWorld)
	}{
		{"on conn 0", meaningConn0, filteredOnConn0},
		{"on another helper", meaningOtherHelper, filteredOnOtherHelper},
	} {
		t.Run("the pass times out "+on.name, func(t *testing.T) {
			t.Parallel()
			w := newFilteredWorld(t)
			on.serve(w)
			// The pass's box is half the allowance, 2 s, and its barrier a second longer.
			tuneFilteredBudget(w, allowance, 0.5)
			eachFilteredBudget(t, func(t *testing.T, kind, project string) {
				of := w.budgetSearch(t, kind, project)
				run := w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredPass, attempt: 1, roles: []meaningRole{on.role}, sleep: 3 * time.Second},
				}})
				got := w.search(t, of)
				run.requireFired(t)
				w.requireAnswer(t, got, w.walkAnswer(kind, project, of.filter), searchCauseFilterBudget)
				requireFilteredPass(t, got, kind, meaningFilteredTimedOut)
				if far := w.row(t, kind, filteredFar, filteredFarFrom).label(); slices.Contains(got.named, far) {
					t.Errorf("%s answered %s, which only the timed-out pass's code read hands up", got.what, far)
				}
				if starts, want := w.budgetStarted(meaningFilteredFallback), filteredDependents(project); !slices.Equal(starts, want) {
					t.Errorf("%s started fallbacks on %v, want one on each dependent slice %v", got.what, starts, want)
				}
				w.requireLaterFilteredSearch(t, of)
			})
		})
		t.Run("the code read times out "+on.name, func(t *testing.T) {
			t.Parallel()
			w := newFilteredWorld(t)
			on.serve(w)
			tuneFilteredBudget(w, allowance, 0)
			eachFilteredBudget(t, func(t *testing.T, kind, project string) {
				of := w.budgetSearch(t, kind, project)
				run := w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
					{path: meaningFilteredCode, project: filteredFar, attempt: 1, roles: []meaningRole{on.role}, sleep: allowance + time.Second},
				}})
				got := w.search(t, of)
				run.requireFired(t)
				w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, filteredFar), searchCauseFilterBudget)
				requireFilteredPass(t, got, kind, meaningFilteredComplete)
				if starts := w.budgetStarted(meaningFilteredFallback); len(starts) != 0 {
					t.Errorf("%s started fallbacks on %v after a code read timed out, want none", got.what, starts)
				}
				w.requireLaterFilteredSearch(t, of)
			})
		})
	}
	t.Run("a caller cancellation", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		filteredOnConn0(w)
		// The pass's box, 30 s, outlasts its barrier, so the caller's end is what ends it.
		tuneFilteredBudget(w, time.Minute, 0.5)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
				{path: meaningFilteredPass, attempt: 1, sleep: 20 * time.Second},
			}})
			got, record, before := w.cancelledSearch(t, w.budgetSearch(t, kind, project))
			if got.err == nil || len(got.answer.Results) != 0 || got.answer.Degraded != "" {
				t.Errorf("the abandoned search returned %d results marked %q, %v, want no answer", len(got.answer.Results), got.answer.Degraded, got.err)
			}
			if record.Status != searchOutcomeCanceled || record.Degraded != nil || record.DegradedCause != nil {
				t.Errorf("the abandoned search's record holds status %q, degraded %q and cause %q, want canceled and no mark",
					record.Status, deref(record.Degraded), deref(record.DegradedCause))
			}
			requireSearchDegradedCountChange(t, w.registry, before, "", "", 0)
		})
	})
}

// requireLaterFilteredSearch fails t unless of, run again with no barrier, answers every slice's
// code read, unmarked, from a complete pass.
func (w *filteredWorld) requireLaterFilteredSearch(t *testing.T, of filteredSearchOf) {
	t.Helper()
	w.budgetRun(t, filteredBudgetPlan{})
	got := w.search(t, of)
	w.requireAnswer(t, got, w.exactCodeAnswer(of.kind, of.project, of.filter), "")
	requireFilteredPass(t, got, of.kind, meaningFilteredComplete)
}

// cancelledSearch runs of through runSearch as filteredReader, as search does, and ends the
// search's context once a barrier's pg_sleep runs: what it returned, its record through
// /api/v2/search-records and the degraded counter before it.
func (w *filteredWorld) cancelledSearch(t *testing.T, of filteredSearchOf) (filteredRan, searchRecordRead, map[string]int64) {
	t.Helper()
	w.mu.Lock()
	w.searches++
	w.exact, w.passRows, w.events = of.exact, cmp.Or(of.rows, filteredAmpleRows), nil
	searches := w.searches
	w.mu.Unlock()
	kinds, known := parseSearchKinds([]string{of.kind})
	if !known {
		t.Fatalf("no search kind %q", of.kind)
	}
	parameters := searchParameters{text: fmt.Sprintf("%s fqrun%d", filteredQuery, searches), project: of.project, kinds: kinds,
		limit: searchMaxLimit, viewer: filteredReader, who: model.Actor{Kind: "user", ID: filteredAuthor}, clock: w.clock}
	of.filter.set(&parameters)
	before := searchDegradedCounts(t, w.registry)
	ctx, cancel := context.WithCancel(withHeldViewer(t.Context(), parameters.viewer))
	defer cancel()
	answered := make(chan filteredRan, 1)
	go func() {
		answer, err := w.served.runSearch(ctx, directSearchOrigin(), parameters)
		answered <- filteredRan{answer, err}
	}()
	awaitFilteredSleep(t, w.database)
	cancel()
	got := testwait.Receive(t, "the abandoned search's return", answered)
	w.served.detached.Wait()
	record := searchRecordThroughAPI(t, w.handler, oneSearchRecord(t, w.database, "words = $1", parameters.text).ID)
	return got, record, before
}

// A filtered search runs one count pass per kind, whatever its dependent slices, and charges its
// time P once: each slice's allowance is A_f − P from the slice's own first statement, held to the
// share of the time left then, and the search's deadline is not moved by P. The pass waits at a
// barrier with the slices behind it, and takes P = 2 s of the fake clock; then, of a search of
// every project, FFAR's code read runs within A_f − P = 5 s, under a share of 8 s, and FNEAR's,
// queued behind it, starts once the clock has moved on to 4 s before the deadline, with a share of
// 3 s, though an A_f deadline counted from the pass's start has long passed. A barrier on each
// slice's work released on either side of its bound keeps its rows or leaves them out, marked. The
// pass ends once per kind with its P, its record holds one filtered_pass step, and when both slices
// fit every one answers the code read of the one counted set.
func TestFilteredSlicesShareOnePreparationPass(t *testing.T) {
	t.Parallel()
	const allowance, preparation = 7 * time.Second, 2 * time.Second
	type budgetSide struct {
		name      string
		far, near time.Duration
		omitted   []string
	}
	for _, project := range []string{filteredFar, ""} {
		t.Run(filteredScope(project), func(t *testing.T) {
			t.Parallel()
			w := newFilteredWorld(t)
			filteredOnConn0(w)
			tuneFilteredBudget(w, allowance, 0)
			sides := []budgetSide{
				{name: "within A_f − P", far: 4 * time.Second},
				{name: "past A_f − P", far: 6 * time.Second, omitted: []string{filteredFar}},
			}
			if project == "" {
				sides = []budgetSide{
					{name: "both slices within their allowances", far: 4 * time.Second, near: 2 * time.Second},
					{name: "the first slice past A_f − P", far: 6 * time.Second, near: 2 * time.Second, omitted: []string{filteredFar}},
					{name: "the later slice past its share", far: 4 * time.Second, near: 4 * time.Second, omitted: []string{filteredNear}},
				}
			}
			for _, kind := range filteredKinds {
				for _, side := range sides {
					t.Run(kind+", "+side.name, func(t *testing.T) {
						plan := filteredBudgetPlan{
							before: []filteredBudgetStep{
								// FFAR, the first of two slices on one connection, then has a share of
								// (19 s − P − 1 s) ÷ 2 = 8 s.
								{path: meaningFilteredPass, attempt: 1, left: 19 * time.Second, hold: true},
								{path: meaningFilteredCode, project: filteredFar, attempt: 1, sleep: side.far},
							},
							started: []filteredBudgetStep{{path: meaningFilteredPass, attempt: 1, advance: preparation}},
						}
						if project == "" {
							plan.before = append(plan.before, filteredBudgetStep{path: meaningFilteredCode, project: filteredNear, attempt: 1,
								left: meaningShareReserve + 3*time.Second, sleep: side.near})
						}
						of := w.budgetSearch(t, kind, project)
						run := w.budgetRun(t, plan)
						got := w.searchHeld(t, of, func(<-chan filteredRan) (drive, finish func()) {
							return func() {
								testwait.Receive(t, "the pass at its barrier", run.arrived)
								if started := w.budgetStarted(meaningFilteredCode); len(started) != 0 {
									t.Errorf("code reads of %v started before their pass", started)
								}
								run.release()
							}, nil
						})
						run.requireFired(t)
						var ended []time.Duration
						for _, event := range got.passes {
							if event.graph == kind {
								ended = append(ended, event.preparation)
							}
						}
						if !slices.Equal(ended, []time.Duration{preparation}) {
							t.Errorf("%s's %s pass ended %d times with P %v, want once with P %s", got.what, kind, len(ended), ended, preparation)
						}
						requireFilteredPass(t, got, kind, meaningFilteredComplete)
						cause := ""
						if len(side.omitted) > 0 {
							cause = searchCauseFilterBudget
						}
						w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, side.omitted...), cause)
					})
				}
			}
		})
	}
}

// A dependent slice's work runs to one deadline, fixed at its first statement and never granted
// again: not to a retry, not to a hand-off to another connection, not to the fallback a timed-out
// pass leaves it; nor is the pass's box granted again to its retry. The pass spends P = 3 s, 2 s in
// a first statement a lock wait hands to the first helper and 1 s in its retry, which its box of
// 4 s ends 2 s in: held 3 s, short of a fresh box, the retry still times out. Each fallback then
// has A_f − P = 5 s. FFAR's fallback starts once, and held 6 s, past that deadline and short of a
// fresh A_f of 8 s, behind a retry held past a fresh box too, it hands up nothing and its slice is
// left out, marked; held 4 s, it hands up its walk, still marked, though at a depth of 3 every
// fallback walk fills its limit. A fallback that finds no share left when the queue reaches it
// starts nothing, marked. A code read that spends 3 s of its 4 s allowance, waits for a lock and is
// retried on the first helper has 1 s there, and held 2 s hands up nothing, marked, and starts no
// fallback.
func TestFilteredFallbackCannotRefreshItsAllowance(t *testing.T) {
	t.Parallel()
	withFallback := func(retry time.Duration, steps ...filteredBudgetStep) filteredBudgetPlan {
		return filteredBudgetPlan{
			before: append([]filteredBudgetStep{
				{path: meaningFilteredPass, attempt: 1, roles: []meaningRole{meaningConn0}, lock: true},
				{path: meaningFilteredPass, attempt: 2, roles: []meaningRole{meaningFirstHelper}, sleep: retry},
			}, steps...),
			started: []filteredBudgetStep{
				{path: meaningFilteredPass, attempt: 1, advance: 2 * time.Second},
				{path: meaningFilteredPass, attempt: 2, advance: time.Second},
			},
		}
	}
	world := func(t *testing.T, allowance time.Duration, fraction float64) *filteredWorld {
		t.Helper()
		w := newFilteredWorld(t)
		filteredBesideFirstHelper(w)
		tuneFilteredBudget(w, allowance, fraction)
		holdFilteredBudgetLock(t, w)
		return w
	}
	t.Run("a fallback held past its slice's deadline", func(t *testing.T) {
		t.Parallel()
		w := world(t, 8*time.Second, 0.5)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			run := w.budgetRun(t, withFallback(5*time.Second, filteredBudgetStep{path: meaningFilteredFallback, project: filteredFar, attempt: 1, sleep: 6 * time.Second}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, meaningFilteredTimedOut)
			if starts := run.fallbackStarts(filteredFar); !slices.Equal(starts, []int{1}) {
				t.Errorf("%s started FFAR's fallback as start %v of it, want once, as its first", got.what, starts)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.walk, filteredFar), searchCauseFilterBudget)
		})
	})
	t.Run("a fallback that completes before its slice's deadline", func(t *testing.T) {
		t.Parallel()
		w := world(t, 8*time.Second, 0.5)
		w.mu.Lock()
		w.depth = 3
		w.mu.Unlock()
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			for _, read := range filteredProjects(project) {
				if walked := w.walk(kind, read, of.filter); len(walked) != w.depth {
					t.Fatalf("fixture: %s's %s walk hands up %d rows, want its limit %d", read, kind, len(walked), w.depth)
				}
			}
			run := w.budgetRun(t, withFallback(3*time.Second, filteredBudgetStep{path: meaningFilteredFallback, project: filteredFar, attempt: 1, sleep: 4 * time.Second}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, meaningFilteredTimedOut)
			if starts := run.fallbackStarts(filteredFar); !slices.Equal(starts, []int{1}) {
				t.Errorf("%s started FFAR's fallback as start %v of it, want once, as its first", got.what, starts)
			}
			w.requireAnswer(t, got, w.walkAnswer(kind, project, of.filter), searchCauseFilterBudget)
		})
	})
	t.Run("no share left when the fallback would start", func(t *testing.T) {
		t.Parallel()
		w := world(t, 8*time.Second, 0.5)
		// The fallback finds no share once only the reserve is left, and the search's final work,
		// the page among it, then runs within the reserve, so half the bound keeps a loaded
		// machine's page from ending the search.
		reserve := w.served.searchBound / 2
		w.served.meaningShareReserve = reserve
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			of, target := w.budgetSearch(t, kind, project), filteredLast(project)
			run := w.budgetRun(t, withFallback(3*time.Second, filteredBudgetStep{path: meaningFilteredFallback, project: target, attempt: 1, left: reserve}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, meaningFilteredTimedOut)
			if starts := run.fallbackStarts(target); len(starts) != 0 {
				t.Errorf("%s started %s's fallback with no share left", got.what, target)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.walk, target), searchCauseFilterBudget)
		})
	})
	t.Run("a code read and its retry", func(t *testing.T) {
		t.Parallel()
		w := world(t, 4*time.Second, 0)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			run := w.budgetRun(t, filteredBudgetPlan{
				before: []filteredBudgetStep{
					{path: meaningFilteredCode, project: filteredFar, attempt: 1, roles: []meaningRole{meaningConn0}, lock: true},
					{path: meaningFilteredCode, project: filteredFar, attempt: 2, roles: []meaningRole{meaningFirstHelper}, sleep: 2 * time.Second},
				},
				started: []filteredBudgetStep{{path: meaningFilteredCode, project: filteredFar, attempt: 1, advance: 3 * time.Second}},
			})
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, meaningFilteredComplete)
			if starts := w.budgetStarted(meaningFilteredFallback); len(starts) != 0 {
				t.Errorf("%s started fallbacks on %v after a code read ran out of its allowance, want none", got.what, starts)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, filteredFar), searchCauseFilterBudget)
		})
	})
}

// Each filtered graph kind declares (store.MeaningGraphKind) the R and T its allowance A_f, its
// pass's fraction f of it and its measured costs give: R = ⌊f·A_f/c_pass⌋ live rows and
// T = ⌊(1−f)·A_f/c_code⌋ windows, and the budget the arms run by takes those declarations. So an
// allowance, a fraction or a cost changed without R or T fails here, and so does R or T changed
// alone. Each fraction is exact in binary, so the floors are the exact ones.
func TestTheFilteredKindsDeclareTheBoundsTheirAllowancesAndCostsGive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		key                 string
		allowance           time.Duration
		passFraction        float64
		rowCost, windowCost time.Duration
	}{
		{"document", meaningFilteredDocumentAllowance, meaningFilteredDocumentPassFraction, meaningFilteredDocumentRowCost, meaningFilteredDocumentWindowCost},
		{"comment", meaningFilteredCommentAllowance, meaningFilteredCommentPassFraction, meaningFilteredCommentRowCost, meaningFilteredCommentWindowCost},
	} {
		kind, found := store.MeaningGraphKindOf(row.key)
		if !found {
			t.Fatalf("no graph kind %q", row.key)
		}
		rows := int64(row.passFraction * float64(row.allowance) / float64(row.rowCost))
		windows := int64((1 - row.passFraction) * float64(row.allowance) / float64(row.windowCost))
		if kind.FilteredPassRows != rows || kind.FilteredExactWindows != windows {
			t.Errorf("the %s kind declares R %d and T %d, want R %d and T %d from A_f %s, f %g, c_pass %s and c_code %s",
				row.key, kind.FilteredPassRows, kind.FilteredExactWindows, rows, windows, row.allowance, row.passFraction, row.rowCost, row.windowCost)
		}
		budget := meaningFilteredBudgets[row.key]
		if budget != (meaningFilteredBudget{allowance: row.allowance, passFraction: row.passFraction, passRows: kind.FilteredPassRows, exactWindows: kind.FilteredExactWindows}) {
			t.Errorf("the %s kind's budget is %+v, want A_f %s, f %g and the kind's R %d and T %d",
				row.key, budget, row.allowance, row.passFraction, kind.FilteredPassRows, kind.FilteredExactWindows)
		}
	}
}
