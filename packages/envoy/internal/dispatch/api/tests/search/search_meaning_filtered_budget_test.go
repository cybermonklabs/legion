//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const filteredBudgetLockKey = 7302001

type filteredBudgetStep struct {
	path          core.MeaningFilteredPathForTest
	project       string
	attempt       int
	roles         []core.MeaningRoleForTest
	left, advance time.Duration
	sleep         time.Duration
	lock          bool
	hold          bool
	opens, awaits string
}

var filteredBudgetPathNames = map[core.MeaningFilteredPathForTest]string{
	searchkit.MeaningFilteredPassForTest:        "pass",
	searchkit.MeaningFilteredCodeForTest:        "code read",
	searchkit.MeaningFilteredWalkForTest:        "walk",
	searchkit.MeaningFilteredFallbackForTest:    "fallback",
	searchkit.MeaningFilteredFirstSearchForTest: "first-search walk",
}

func (step filteredBudgetStep) String() string {
	return fmt.Sprintf("%s of %q, attempt %d", filteredBudgetPathNames[step.path], step.project, step.attempt)
}

func (step filteredBudgetStep) matches(key filteredBudgetKey, attempt int, role core.MeaningRoleForTest, anyRole bool) bool {
	return step.path == key.path && step.project == key.project && (step.attempt == 0 || step.attempt == attempt) &&
		(anyRole || len(step.roles) == 0 || slices.Contains(step.roles, role))
}

type filteredBudgetPlan struct {
	before, started []filteredBudgetStep
}

type filteredBudgetKey struct {
	path    core.MeaningFilteredPathForTest
	project string
}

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

func (w *filteredWorld) budgetRun(t *testing.T, plan filteredBudgetPlan) *filteredBudgetRun {
	t.Helper()
	run := &filteredBudgetRun{
		w: w, plan: plan, start: w.clock.Now(), bound: (*api.ServerSearchBoundForTest(w.served)),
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
	w.served.BeforeMeaningItem = run.beforeItem
	w.served.MeaningFilteredSeen = run.seen
	return run
}

func (r *filteredBudgetRun) beforeItem(_ context.Context, seen core.MeaningItemSeenForTest) []string {
	if core.MeaningItemSeenFilteredForTest(&seen) == 0 {
		return nil
	}
	key := filteredBudgetKey{path: core.MeaningItemSeenFilteredForTest(&seen)}
	if core.MeaningItemSeenFilteredForTest(&seen) != searchkit.MeaningFilteredPassForTest {
		key.project = core.MeaningItemSeenProjectsForTest(&seen)[0]
	}
	var extra []string
	var awaits []chan struct{}
	hold := false
	r.mu.Lock()
	r.taken[key]++
	attempt := r.taken[key]
	for at, step := range r.plan.before {
		if !step.matches(key, attempt, core.MeaningItemSeenRoleForTest(&seen), false) {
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
			extra = append(extra, "select public.filtered_budget_wait()")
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

func (r *filteredBudgetRun) seen(event core.MeaningFilteredEventForTest) {
	r.w.mu.Lock()
	r.w.events = append(r.w.events, event)
	r.w.mu.Unlock()
	if !core.MeaningFilteredEventStartedForTest(&event) {
		return
	}
	key := filteredBudgetKey{core.MeaningFilteredEventPathForTest(&event), core.MeaningFilteredEventProjectForTest(&event)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts[key]++
	attempt := r.starts[key]
	if core.MeaningFilteredEventPathForTest(&event) == searchkit.MeaningFilteredFallbackForTest {
		r.fallbacks[core.MeaningFilteredEventProjectForTest(&event)] = append(r.fallbacks[core.MeaningFilteredEventProjectForTest(&event)], attempt)
	}
	for at, step := range r.plan.started {
		if step.matches(key, attempt, 0, true) {
			r.startedFired[at] = true
			r.w.clock.Advance(step.advance)
		}
	}
}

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

func (r *filteredBudgetRun) fallbackStarts(project string) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fallbacks[project])
}

func (w *filteredWorld) budgetStarted(path core.MeaningFilteredPathForTest) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var projects []string
	for _, event := range w.events {
		if core.MeaningFilteredEventStartedForTest(&event) && core.MeaningFilteredEventPathForTest(&event) == path {
			projects = append(projects, core.MeaningFilteredEventProjectForTest(&event))
		}
	}
	return projects
}

func filteredDependents(project string) []string {
	if project == "" {
		return []string{filteredFar, filteredNear}
	}
	return []string{project}
}

func filteredLast(project string) string {
	dependents := filteredDependents(project)
	return dependents[len(dependents)-1]
}

func filteredWaiting(project, target string) int {
	dependents := filteredDependents(project)
	return len(dependents) - slices.Index(dependents, target)
}

func filteredLeft(share time.Duration, waiting, takers int) time.Duration {
	return searchkit.MeaningShareReserveForTest + time.Duration((waiting+takers-1)/takers)*share
}

func (w *filteredWorld) requireFilteredDependents(t *testing.T, project string) {
	t.Helper()
	if got, want := slices.Compact(w.budgetStarted(searchkit.MeaningFilteredCodeForTest)), filteredDependents(project); !slices.Equal(got, want) {
		t.Fatalf("fixture: the search's code reads started on %v, want the dependent slices in the queue's order %v", got, want)
	}
}

func (w *filteredWorld) budgetAnswer(kind, project string, filter filteredFilter, read func(kind, project string, filter filteredFilter) []filteredRow, omitted ...string) []string {
	var handed [][]filteredRow
	for _, from := range filteredProjects(project) {
		if !slices.Contains(omitted, from) {
			handed = append(handed, read(kind, from, filter))
		}
	}
	return w.answer(project, handed...)
}

func filteredBudgetFilter(t *testing.T) filteredFilter {
	t.Helper()
	at := slices.IndexFunc(filteredFilters, func(filter filteredFilter) bool { return filter.name == "author" })
	if at < 0 {
		t.Fatal("the fixture has no author filter")
	}
	return filteredFilters[at]
}

func (w *filteredWorld) budgetSearch(t *testing.T, kind, project string) filteredSearchOf {
	t.Helper()
	filter := filteredBudgetFilter(t)
	return filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)}
}

func tuneFilteredBudget(w *filteredWorld, allowance time.Duration, fraction float64) {
	w.served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
		w.mu.Lock()
		defer w.mu.Unlock()
		(*core.MeaningFilteredBudgetAllowanceForTest(&budget)), (*core.MeaningFilteredBudgetPassRowsForTest(&budget)), (*core.MeaningFilteredBudgetExactWindowsForTest(&budget)) = allowance, w.passRows, w.exact
		if fraction != 0 {
			(*core.MeaningFilteredBudgetPassFractionForTest(&budget)) = fraction
		}
		return budget
	}
}

func filteredOnConn0(w *filteredWorld) {
	w.served.MeaningArmsInline = true
}

func filteredBesideFirstHelper(w *filteredWorld) {
	w.served.MeaningQueueHelpers, w.served.MeaningFirstHelperOffShared, w.served.MeaningArmsAcquire = 1, true, time.Minute
}

func filteredOnOtherHelper(w *filteredWorld) {
	w.served.MeaningQueueHelpers, w.served.MeaningArmsAcquire = 2, time.Minute
	w.served.MeaningFirstHelperOffShared, w.served.MeaningConn0OffShared = true, true
}

func holdFilteredBudgetLock(t *testing.T, w *filteredWorld) {
	t.Helper()
	apitest.SeedExec(t, w.database, "a read that waits for the lock", fmt.Sprintf(`create function public.filtered_budget_wait() returns void
		language plpgsql as $$ begin perform pg_advisory_xact_lock(%d); end $$`, filteredBudgetLockKey))
	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to hold the advisory lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "select pg_advisory_lock($1)", filteredBudgetLockKey); err != nil {
		t.Fatalf("hold the advisory lock: %v", err)
	}
}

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

func eachFilteredBudgetTogether(t *testing.T, world func(t *testing.T) *filteredWorld, check func(t *testing.T, w *filteredWorld, kind, project string)) {
	t.Helper()
	run, wait := apitest.SideBySide(t)
	for _, kind := range filteredKinds {
		for _, project := range []string{filteredFar, ""} {
			run(fmt.Sprintf("%s, %s", kind, filteredScope(project)), func(t *testing.T) { check(t, world(t), kind, project) })
		}
	}
	wait()
}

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
		run := w.budgetRun(t, plan(share+searchkit.MeaningShareReserveForTest/2))
		got := w.search(t, of)
		run.requireFired(t)
		w.requireAnswer(t, got, w.budgetAnswer(of.kind, of.project, of.filter, w.code, target), searchkit.SearchCauseFilterBudget)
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
		eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
			w := newFilteredWorld(t)
			filteredOnConn0(w)
			tuneFilteredBudget(w, allowance, 0)
			return w
		}, func(t *testing.T, w *filteredWorld, kind, project string) {
			const share = 2 * time.Second
			left := filteredLeft(share, filteredWaiting(project, filteredFar), 1)
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, share, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredPassForTest, attempt: 1, left: left},
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, sleep: sleep},
				}}
			})
		})
	})
	t.Run("two connections taking items", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
			w := newFilteredWorld(t)
			filteredBesideFirstHelper(w)
			tuneFilteredBudget(w, allowance, 0)
			holdFilteredBudgetLock(t, w)
			return w
		}, func(t *testing.T, w *filteredWorld, kind, project string) {
			share := 4 * time.Second
			if project != "" {
				share = 2 * time.Second
			}
			left := filteredLeft(share, filteredWaiting(project, filteredFar), 2)
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, share, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredPassForTest, attempt: 1, roles: []core.MeaningRoleForTest{searchkit.MeaningConn0ForTest}, left: left, lock: true},
					{path: searchkit.MeaningFilteredPassForTest, attempt: 2, roles: []core.MeaningRoleForTest{searchkit.MeaningFirstHelperForTest}, opens: "the first helper takes items"},
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, roles: []core.MeaningRoleForTest{searchkit.MeaningConn0ForTest}, awaits: "the first helper takes items", sleep: sleep},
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
				{path: searchkit.MeaningFilteredCodeForTest, project: target, attempt: 1, left: searchkit.MeaningShareReserveForTest},
			}})
			got := w.search(t, of)
			run.requireFired(t)
			if started := slices.Index(w.budgetStarted(searchkit.MeaningFilteredCodeForTest), target); started >= 0 {
				t.Errorf("%s started %s's code read with no share left", got.what, target)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, target), searchkit.SearchCauseFilterBudget)
		})
	})
	t.Run("a share that tightens between two statements of one slice", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
			w := newFilteredWorld(t)
			filteredBesideFirstHelper(w)
			tuneFilteredBudget(w, allowance, 0)
			holdFilteredBudgetLock(t, w)
			return w
		}, func(t *testing.T, w *filteredWorld, kind, project string) {
			const first, moved = 7 * time.Second, 3 * time.Second
			target := filteredLast(project)
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), target, first-moved-searchkit.MeaningShareReserveForTest, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredPassForTest, attempt: 1, left: first},
					{path: searchkit.MeaningFilteredCodeForTest, project: target, attempt: 1, roles: []core.MeaningRoleForTest{searchkit.MeaningConn0ForTest}, lock: true},
					{path: searchkit.MeaningFilteredCodeForTest, project: target, attempt: 2, roles: []core.MeaningRoleForTest{searchkit.MeaningFirstHelperForTest}, left: first - moved, sleep: sleep},
				}}
			})
		})
	})
	t.Run("an allowance smaller than the share", func(t *testing.T) {
		t.Parallel()
		const allowance = 2 * time.Second
		eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
			w := newFilteredWorld(t)
			filteredOnConn0(w)
			tuneFilteredBudget(w, allowance, 0)
			return w
		}, func(t *testing.T, w *filteredWorld, kind, project string) {
			w.requireFilteredBoundary(t, w.budgetSearch(t, kind, project), filteredFar, allowance, func(sleep time.Duration) filteredBudgetPlan {
				return filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, sleep: sleep},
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
		role  core.MeaningRoleForTest
		serve func(*filteredWorld)
	}{
		{"on conn 0", searchkit.MeaningConn0ForTest, filteredOnConn0},
		{"on another helper", searchkit.MeaningOtherHelperForTest, filteredOnOtherHelper},
	} {
		t.Run("the pass times out "+on.name, func(t *testing.T) {
			t.Parallel()
			eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
				w := newFilteredWorld(t)
				on.serve(w)
				tuneFilteredBudget(w, allowance, 0.5)
				return w
			}, func(t *testing.T, w *filteredWorld, kind, project string) {
				of := w.budgetSearch(t, kind, project)
				run := w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredPassForTest, attempt: 1, roles: []core.MeaningRoleForTest{on.role}, sleep: 3 * time.Second},
				}})
				got := w.search(t, of)
				run.requireFired(t)
				w.requireAnswer(t, got, w.walkAnswer(kind, project, of.filter), searchkit.SearchCauseFilterBudget)
				requireFilteredPass(t, got, kind, core.MeaningFilteredTimedOutForTest)
				if far := w.row(t, kind, filteredFar, filteredFarFrom).label(); slices.Contains(got.named, far) {
					t.Errorf("%s answered %s, which only the timed-out pass's code read hands up", got.what, far)
				}
				if starts, want := w.budgetStarted(searchkit.MeaningFilteredFallbackForTest), filteredDependents(project); !slices.Equal(starts, want) {
					t.Errorf("%s started fallbacks on %v, want one on each dependent slice %v", got.what, starts, want)
				}
				w.requireLaterFilteredSearch(t, of)
			})
		})
		t.Run("the code read times out "+on.name, func(t *testing.T) {
			t.Parallel()
			eachFilteredBudgetTogether(t, func(t *testing.T) *filteredWorld {
				w := newFilteredWorld(t)
				on.serve(w)
				tuneFilteredBudget(w, allowance, 0)
				return w
			}, func(t *testing.T, w *filteredWorld, kind, project string) {
				of := w.budgetSearch(t, kind, project)
				run := w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, roles: []core.MeaningRoleForTest{on.role}, sleep: allowance + time.Second},
				}})
				got := w.search(t, of)
				run.requireFired(t)
				w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, filteredFar), searchkit.SearchCauseFilterBudget)
				requireFilteredPass(t, got, kind, core.MeaningFilteredCompleteForTest)
				if starts := w.budgetStarted(searchkit.MeaningFilteredFallbackForTest); len(starts) != 0 {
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
		tuneFilteredBudget(w, time.Minute, 0.5)
		eachFilteredBudget(t, func(t *testing.T, kind, project string) {
			w.budgetRun(t, filteredBudgetPlan{before: []filteredBudgetStep{
				{path: searchkit.MeaningFilteredPassForTest, attempt: 1, sleep: 20 * time.Second},
			}})
			got, record, before := w.cancelledSearch(t, w.budgetSearch(t, kind, project))
			if got.err == nil || len(got.answer.Results) != 0 || got.answer.Degraded != "" {
				t.Errorf("the abandoned search returned %d results marked %q, %v, want no answer", len(got.answer.Results), got.answer.Degraded, got.err)
			}
			if record.Status != searchkit.SearchOutcomeCanceled || record.Degraded != nil || record.DegradedCause != nil {
				t.Errorf("the abandoned search's record holds status %q, degraded %q and cause %q, want canceled and no mark",
					record.Status, core.Deref(record.Degraded), core.Deref(record.DegradedCause))
			}
			requireSearchDegradedCountChange(t, w.registry, before, "", "", 0)
		})
	})
}

func (w *filteredWorld) requireLaterFilteredSearch(t *testing.T, of filteredSearchOf) {
	t.Helper()
	w.budgetRun(t, filteredBudgetPlan{})
	got := w.search(t, of)
	w.requireAnswer(t, got, w.exactCodeAnswer(of.kind, of.project, of.filter), "")
	requireFilteredPass(t, got, of.kind, core.MeaningFilteredCompleteForTest)
}

func (w *filteredWorld) cancelledSearch(t *testing.T, of filteredSearchOf) (filteredRan, apiMoveSearch.SearchRecordReadForTest, map[string]int64) {
	t.Helper()
	w.mu.Lock()
	w.searches++
	w.exact, w.passRows, w.events = of.exact, cmp.Or(of.rows, filteredAmpleRows), nil
	searches := w.searches
	w.mu.Unlock()
	kinds, known := apiMoveSearch.ParseSearchKindsForTest([]string{of.kind})
	if !known {
		t.Fatalf("no search kind %q", of.kind)
	}
	parameters := searchkit.SearchParameters{Text: fmt.Sprintf("%s fqrun%d", filteredQuery, searches), Project: of.project, Kinds: kinds,
		Limit: apiMoveSearch.SearchMaxLimitForTest, Viewer: filteredReader, Who: model.Actor{Kind: "user", ID: filteredAuthor}, Clock: w.clock}
	of.filter.set(&parameters)
	before := searchDegradedCounts(t, w.registry)
	ctx, cancel := context.WithCancel(core.WithHeldViewer(t.Context(), (*searchkit.SearchParametersViewerForTest(&parameters))))
	defer cancel()
	answered := make(chan filteredRan, 1)
	go func() {
		answer, err := api.ServerRunSearchForTest(w.served, ctx, directSearchOrigin(), parameters)
		answered <- filteredRan{answer, err}
	}()
	awaitFilteredSleep(t, w.database)
	cancel()
	got := testwait.Receive(t, "the abandoned search's return", answered)
	api.ServerDetachedForTest(w.served).Wait()
	record := searchRecordThroughAPI(t, w.handler, oneSearchRecord(t, w.database, "words = $1", (*searchkit.SearchParametersTextForTest(&parameters))).ID)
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
		for _, kind := range filteredKinds {
			t.Run(filteredScope(project)+", "+kind, func(t *testing.T) {
				t.Parallel()
				sides := []budgetSide{
					{name: "within A_f − P", far: 4 * time.Second},
					{name: "past A_f − P", far: 6 * time.Second, omitted: []string{filteredFar}},
				}
				if project == "" {
					sides = []budgetSide{
						{name: "both slices within their allowances", far: 4 * time.Second, near: 2 * time.Second},
						{name: "the first slice past A_f − P", far: 6 * time.Second, near: 2 * time.Second, omitted: []string{filteredFar}},
						{name: "the later slice past its share", far: 4 * time.Second, near: 3*time.Second + searchkit.MeaningShareReserveForTest/2, omitted: []string{filteredNear}},
					}
				}
				start, wait := apitest.SideBySide(t)
				for _, side := range sides {
					start(side.name, func(t *testing.T) {
						w := newFilteredWorld(t)
						filteredOnConn0(w)
						tuneFilteredBudget(w, allowance, 0)
						plan := filteredBudgetPlan{
							before: []filteredBudgetStep{
								{path: searchkit.MeaningFilteredPassForTest, attempt: 1, left: 19 * time.Second, hold: true},
								{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, sleep: side.far},
							},
							started: []filteredBudgetStep{{path: searchkit.MeaningFilteredPassForTest, attempt: 1, advance: preparation}},
						}
						if project == "" {
							plan.before = append(plan.before, filteredBudgetStep{path: searchkit.MeaningFilteredCodeForTest, project: filteredNear, attempt: 1,
								left: searchkit.MeaningShareReserveForTest + 3*time.Second, sleep: side.near})
						}
						of := w.budgetSearch(t, kind, project)
						run := w.budgetRun(t, plan)
						got := w.searchHeld(t, of, func(<-chan filteredRan) (drive, finish func()) {
							return func() {
								testwait.Receive(t, "the pass at its barrier", run.arrived)
								if started := w.budgetStarted(searchkit.MeaningFilteredCodeForTest); len(started) != 0 {
									t.Errorf("code reads of %v started before their pass", started)
								}
								run.release()
							}, nil
						})
						run.requireFired(t)
						var ended []time.Duration
						for _, event := range got.passes {
							if core.MeaningFilteredEventGraphForTest(&event) == kind {
								ended = append(ended, core.MeaningFilteredEventPreparationForTest(&event))
							}
						}
						if !slices.Equal(ended, []time.Duration{preparation}) {
							t.Errorf("%s's %s pass ended %d times with P %v, want once with P %s", got.what, kind, len(ended), ended, preparation)
						}
						requireFilteredPass(t, got, kind, core.MeaningFilteredCompleteForTest)
						cause := ""
						if len(side.omitted) > 0 {
							cause = searchkit.SearchCauseFilterBudget
						}
						w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, side.omitted...), cause)
					})
				}
				wait()
			})
		}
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
				{path: searchkit.MeaningFilteredPassForTest, attempt: 1, roles: []core.MeaningRoleForTest{searchkit.MeaningConn0ForTest}, lock: true},
				{path: searchkit.MeaningFilteredPassForTest, attempt: 2, roles: []core.MeaningRoleForTest{searchkit.MeaningFirstHelperForTest}, sleep: retry},
			}, steps...),
			started: []filteredBudgetStep{
				{path: searchkit.MeaningFilteredPassForTest, attempt: 1, advance: 2 * time.Second},
				{path: searchkit.MeaningFilteredPassForTest, attempt: 2, advance: time.Second},
			},
		}
	}
	world := func(allowance time.Duration, fraction float64, tune func(*filteredWorld)) func(*testing.T) *filteredWorld {
		return func(t *testing.T) *filteredWorld {
			t.Helper()
			w := newFilteredWorld(t)
			filteredBesideFirstHelper(w)
			tuneFilteredBudget(w, allowance, fraction)
			tune(w)
			holdFilteredBudgetLock(t, w)
			return w
		}
	}
	t.Run("a fallback held past its slice's deadline", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, world(8*time.Second, 0.5, func(*filteredWorld) {}), func(t *testing.T, w *filteredWorld, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			run := w.budgetRun(t, withFallback(5*time.Second, filteredBudgetStep{path: searchkit.MeaningFilteredFallbackForTest, project: filteredFar, attempt: 1, sleep: 6 * time.Second}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, core.MeaningFilteredTimedOutForTest)
			if starts := run.fallbackStarts(filteredFar); !slices.Equal(starts, []int{1}) {
				t.Errorf("%s started FFAR's fallback as start %v of it, want once, as its first", got.what, starts)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.walk, filteredFar), searchkit.SearchCauseFilterBudget)
		})
	})
	t.Run("a fallback that completes before its slice's deadline", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, world(8*time.Second, 0.5, func(w *filteredWorld) { w.depth = 3 }), func(t *testing.T, w *filteredWorld, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			for _, read := range filteredProjects(project) {
				if walked := w.walk(kind, read, of.filter); len(walked) != w.depth {
					t.Fatalf("fixture: %s's %s walk hands up %d rows, want its limit %d", read, kind, len(walked), w.depth)
				}
			}
			run := w.budgetRun(t, withFallback(3*time.Second, filteredBudgetStep{path: searchkit.MeaningFilteredFallbackForTest, project: filteredFar, attempt: 1, sleep: 4 * time.Second}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, core.MeaningFilteredTimedOutForTest)
			if starts := run.fallbackStarts(filteredFar); !slices.Equal(starts, []int{1}) {
				t.Errorf("%s started FFAR's fallback as start %v of it, want once, as its first", got.what, starts)
			}
			w.requireAnswer(t, got, w.walkAnswer(kind, project, of.filter), searchkit.SearchCauseFilterBudget)
		})
	})
	t.Run("no share left when the fallback would start", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, world(8*time.Second, 0.5, func(w *filteredWorld) {
			w.served.MeaningShareReserve = (*api.ServerSearchBoundForTest(w.served)) / 2
		}), func(t *testing.T, w *filteredWorld, kind, project string) {
			of, target := w.budgetSearch(t, kind, project), filteredLast(project)
			run := w.budgetRun(t, withFallback(3*time.Second, filteredBudgetStep{path: searchkit.MeaningFilteredFallbackForTest, project: target, attempt: 1, left: w.served.MeaningShareReserve}))
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, core.MeaningFilteredTimedOutForTest)
			if starts := run.fallbackStarts(target); len(starts) != 0 {
				t.Errorf("%s started %s's fallback with no share left", got.what, target)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.walk, target), searchkit.SearchCauseFilterBudget)
		})
	})
	t.Run("a code read and its retry", func(t *testing.T) {
		t.Parallel()
		eachFilteredBudgetTogether(t, world(4*time.Second, 0, func(*filteredWorld) {}), func(t *testing.T, w *filteredWorld, kind, project string) {
			of := w.budgetSearch(t, kind, project)
			run := w.budgetRun(t, filteredBudgetPlan{
				before: []filteredBudgetStep{
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, roles: []core.MeaningRoleForTest{searchkit.MeaningConn0ForTest}, lock: true},
					{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 2, roles: []core.MeaningRoleForTest{searchkit.MeaningFirstHelperForTest}, sleep: 2 * time.Second},
				},
				started: []filteredBudgetStep{{path: searchkit.MeaningFilteredCodeForTest, project: filteredFar, attempt: 1, advance: 3 * time.Second}},
			})
			got := w.search(t, of)
			run.requireFired(t)
			requireFilteredPass(t, got, kind, core.MeaningFilteredCompleteForTest)
			if starts := w.budgetStarted(searchkit.MeaningFilteredFallbackForTest); len(starts) != 0 {
				t.Errorf("%s started fallbacks on %v after a code read ran out of its allowance, want none", got.what, starts)
			}
			w.requireAnswer(t, got, w.budgetAnswer(kind, project, of.filter, w.code, filteredFar), searchkit.SearchCauseFilterBudget)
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
		{"document", searchkit.MeaningFilteredDocumentAllowanceForTest, searchkit.MeaningFilteredDocumentPassFractionForTest, 404 * time.Microsecond, 5 * time.Microsecond},
		{"comment", searchkit.MeaningFilteredCommentAllowanceForTest, searchkit.MeaningFilteredCommentPassFractionForTest, 108 * time.Microsecond, 7 * time.Microsecond},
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
		budget := searchkit.MeaningFilteredBudgetsForTest[row.key]
		if budget != (*core.NewMeaningFilteredBudgetForTest(core.MeaningFilteredBudgetFieldsForTest{Allowance: row.allowance, PassFraction: row.passFraction, PassRows: kind.FilteredPassRows, ExactWindows: kind.FilteredExactWindows})) {
			t.Errorf("the %s kind's budget is %+v, want A_f %s, f %g and the kind's R %d and T %d",
				row.key, budget, row.allowance, row.passFraction, kind.FilteredPassRows, kind.FilteredExactWindows)
		}
	}
}
