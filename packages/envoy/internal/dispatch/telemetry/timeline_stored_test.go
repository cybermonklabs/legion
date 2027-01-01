package telemetry_test

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	timelineRefresh   = "issue_timeline_rows_refresh"
	timelineReconcile = "timeline_changes_reconcile"
	ciRefresh         = "issue_ci_rows_refresh"
	ciDue             = "timeline_changes_ci_due"
	segmentsRefresh   = "visit_segment_rows_refresh"
)

const refreshFailed = 730

func holdTimelineRefreshes(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	holdRefreshes(t, store, timelineRefresh, timelineReconcile, ciRefresh, ciDue, segmentsRefresh)
}

func holdRefreshes(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	for _, view := range views {
		if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+view+"'") == 0 {
			continue
		}
		admin := store.Client(telemetrytest.Admin)
		if err := admin.Exec(t.Context(), "ALTER TABLE events."+view+" MODIFY REFRESH EVERY 50 YEAR APPEND"); err != nil {
			t.Fatalf("hold events.%s's schedule: %v", view, err)
		}
		if err := admin.Exec(t.Context(), "SYSTEM WAIT VIEW events."+view); telemetry.IsCode(err, refreshFailed) {
			runRefreshable(t, store, view)
		} else if err != nil {
			t.Fatalf("wait for events.%s's refresh: %v", view, err)
		}
	}
}

func stopRefreshes(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	for _, view := range views {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM STOP VIEW events."+view); err != nil {
			t.Fatalf("stop events.%s's refresh: %v", view, err)
		}
	}
}

func runRefreshable(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	stateQuery := "SELECT status, exception FROM system.view_refreshes WHERE database = 'events' AND view = '" + view + "'"
	requireEnabled := func() string {
		state := store.Query(t, telemetrytest.Admin, stateQuery)
		status, failure, found := strings.Cut(state, "\t")
		if !found || status == "" || status == "Disabled" || strings.Contains(state, "\n") {
			t.Fatalf("events.%s has no enabled refresh in system.view_refreshes: %q", view, state)
		}
		return failure
	}
	requireEnabled()
	for _, statement := range []string{"SYSTEM REFRESH VIEW events." + view, "SYSTEM WAIT VIEW events." + view} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if failed := requireEnabled(); failed != "" {
		t.Fatalf("events.%s's refresh failed: %s", view, failed)
	}
}

// needViews names held views the case refreshes, in the order their rows flow, on a store whose
// server holds its refreshable views from its start (telemetrytest.Store.HoldsViews); on another
// store it does nothing. Each must be held, and starts with the case's first refresh of it
// (refreshView). A view no case named stays held, and runRefreshable refuses it.
func needViews(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	if !store.HoldsViews() {
		return
	}
	for _, view := range views {
		state := store.Query(t, telemetrytest.Admin, "SELECT status FROM system.view_refreshes WHERE database = 'events' AND view = '"+view+"'")
		if state != "Disabled" {
			t.Fatalf("events.%s is not held on a store that holds its refreshable views: %q in system.view_refreshes", view, state)
		}
	}
	store.StartAtRefresh(views...)
}

// refreshView refreshes view: as its start, where needViews named it and it has not started, and
// otherwise with runRefreshable.
func refreshView(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	if store.TakeStart(view) {
		startRefreshable(t, store, view)
		return
	}
	runRefreshable(t, store, view)
}

// startRefreshable runs a held view's first refresh, and starts the view with it. A held view keeps
// a refresh asked of it until it starts, and runs that refresh as it starts; with its schedule
// held first, the start runs no other. After the refresh it checks the view as runRefreshable does.
func startRefreshable(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"ALTER TABLE events." + view + " MODIFY REFRESH EVERY 50 YEAR APPEND",
		"SYSTEM REFRESH VIEW events." + view,
		"SYSTEM START VIEW events." + view,
		"SYSTEM WAIT VIEW events." + view,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	state := store.Query(t, telemetrytest.Admin, "SELECT status, exception FROM system.view_refreshes WHERE database = 'events' AND view = '"+view+"'")
	status, failure, found := strings.Cut(state, "\t")
	if !found || status == "" || status == "Disabled" || strings.Contains(state, "\n") {
		t.Fatalf("events.%s has no enabled refresh in system.view_refreshes after its start: %q", view, state)
	}
	if failure != "" {
		t.Fatalf("events.%s's refresh failed: %s", view, failure)
	}
}

func refreshTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	refreshView(t, store, timelineRefresh)
}

func reconcileTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	refreshView(t, store, timelineReconcile)
}

func refreshCI(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, ciRefresh)
}

func refreshSegments(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, segmentsRefresh)
}

func settleCI(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	testwait.Until(t, "the newest change past the CI refresh's 10-second margin", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
		return got, got == "1"
	})
	refreshCI(t, store)
}

func restoreAll(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	markAllTimelineIssues(t, store)
	refreshUntilStored(t, store)
}

func markAllTimelineIssues(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (project, issue_key) SELECT DISTINCT project, issue_key FROM events.issue_facts"); err != nil {
		t.Fatal(err)
	}
}

// settleTimeline waits for every change to be past the refresh's 10-second margin and refreshes
// until nothing is stale, so that a step which plants a change behind the refresh's mark starts
// with a mark past every other change.
func settleTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	testwait.Until(t, "the newest change past the refresh's 10-second margin", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
		return got, got == "1"
	})
	refreshUntilStored(t, store)
}

func refreshIssue(t *testing.T, store *telemetrytest.Store, project, issue string) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (project, issue_key) VALUES ('"+project+"', '"+issue+"')"); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
}

func refreshUntilStored(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	for refreshes := 1; refreshes <= 50; refreshes++ {
		refreshTimeline(t, store)
		if staleIssues(t, store) == 0 {
			return refreshes
		}
	}
	t.Fatalf("%d issues still stale after 50 refreshes", staleIssues(t, store))
	return 0
}

func backdateTimelineChanges(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const rows = "SELECT count() FROM events.timeline_changes"
	before := count(t, store, rows)
	first := store.Query(t, telemetrytest.Admin, "SELECT min(changed_at) FROM events.timeline_changes")
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"INSERT INTO events.timeline_changes (changed_at, project, issue_key, reconciled) " +
			"SELECT changed_at - INTERVAL 1 HOUR, project, issue_key, reconciled FROM events.timeline_changes",
		"DELETE FROM events.timeline_changes WHERE changed_at >= '" + first + "'",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if after := count(t, store, rows); after != before {
		t.Fatalf("moving the timeline changes one hour back left %d of %d", after, before)
	}
}

func staleIssues(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	return count(t, store, "SELECT uniqExact(c.project, c.issue_key) FROM events.timeline_changes AS c LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at "+
		"FROM events.issue_timeline_rows GROUP BY project, issue_key) AS s ON s.project = c.project AND s.issue_key = c.issue_key "+
		"WHERE (c.changed_at, toString(c.project), c.issue_key) >= (SELECT max(through) FROM events.issue_timeline_rows) "+
		"AND c.changed_at > s.computed_at - INTERVAL 10 SECOND SETTINGS join_use_nulls = 0")
}

func scheduleTimelineRefresh(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	schedule := regexp.MustCompile(`REFRESH EVERY [0-9]+ [A-Z]+ APPEND`).FindString(timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+timelineRefresh+"\n"))
	if schedule == "" {
		t.Fatalf("events.%s's statement holds no schedule", timelineRefresh)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+timelineRefresh+" MODIFY "+schedule); err != nil {
		t.Fatalf("schedule events.%s: %v", timelineRefresh, err)
	}
}

// storedAndLive reads TL's stored timeline and the live views it stores.
func storedAndLive(t *testing.T, store *telemetrytest.Store) (stored, live string) {
	t.Helper()
	return storedAndLiveAfter(t, store, func() {})
}

// storedAndLiveAfter runs write, then reads TL's stored timeline, and reads the live views while
// write runs. Each of the eight reads is its own statement, run at once with the others. write may
// write the stored rows and the change marks alone: no live view reads either.
func storedAndLiveAfter(t *testing.T, store *telemetrytest.Store, write func()) (stored, live string) {
	t.Helper()
	const visits = "SELECT issue_key, count(), sum(cityHash64(stage, visit, vid, started_at, start_record, ended_at, end_record, session, return_row, " +
		"returned_to_stage, working_source, attempt)) FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const segments = "SELECT issue_key, count(), sum(cityHash64(position, from_at, if(open, NULL, to_at), kind, segment, state, person, detail, ref)) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const spans = "SELECT issue_key, count(), sum(cityHash64(toString(tuple(field, role, step, value, started_at, ended_at)))) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const pulls = "SELECT issue_key, count(), sum(cityHash64(toString(tuple(toString(repo), number, opened_at, reviewed_at, approved_at, queued_at, merged_at, " +
		"closed_at, code_owner_wait_s, queue_wait_s, awaiting_approval_since, in_queue_since, queue_removals, queue_stays)))) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const storedVisits = "(SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at, " +
		"v.start_record AS start_record, v.ended_at AS ended_at, v.end_record AS end_record, v.session AS session, v.return_row AS return_row, " +
		"v.returned_to_stage AS returned_to_stage, v.working_source AS working_source, v.attempt AS attempt FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v)"
	const storedSpans = "(SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value, s.started_at AS started_at, " +
		"s.ended_at AS ended_at FROM events.issue_timeline_rows FINAL ARRAY JOIN spans AS s)"
	const storedPulls = "(SELECT project, issue_key, p.repo AS repo, p.number AS number, p.opened_at AS opened_at, p.reviewed_at AS reviewed_at, " +
		"p.approved_at AS approved_at, p.queued_at AS queued_at, p.merged_at AS merged_at, p.closed_at AS closed_at, p.code_owner_wait_s AS code_owner_wait_s, " +
		"p.queue_wait_s AS queue_wait_s, p.awaiting_approval_since AS awaiting_approval_since, p.in_queue_since AS in_queue_since, " +
		"p.queue_removals AS queue_removals, p.queue_stays AS queue_stays FROM events.issue_timeline_rows FINAL ARRAY JOIN pull_requests AS p)"
	lives := startReads(t, store, fmt.Sprintf(visits, "events.stage_visits"), fmt.Sprintf(segments, "events.issue_intervals"),
		fmt.Sprintf(spans, "events.issue_state_spans"), fmt.Sprintf(pulls, "events.issue_pull_requests"))
	write()
	stored = strings.Join(startReads(t, store, fmt.Sprintf(visits, storedVisits), fmt.Sprintf(segments, "events.issue_timeline"),
		fmt.Sprintf(spans, storedSpans), fmt.Sprintf(pulls, storedPulls))(), "\n--\n")
	return stored, strings.Join(lives(), "\n--\n")
}

// startReads runs each statement as the admin at once, and gives a function that waits for their
// answers, in the statements' order, and fails the test if one failed.
func startReads(t *testing.T, store *telemetrytest.Store, statements ...string) func() []string {
	t.Helper()
	answers, errs := make([]string, len(statements)), make([]error, len(statements))
	var reads sync.WaitGroup
	for i, statement := range statements {
		reads.Go(func() {
			answer, err := store.Client(telemetrytest.Admin).Query(t.Context(), statement+" FORMAT TabSeparated")
			answers[i], errs[i] = strings.TrimSuffix(answer, "\n"), err
		})
	}
	return func() []string {
		t.Helper()
		reads.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("%s as %s: %v", statements[i], telemetrytest.Admin.User, err)
			}
		}
		return answers
	}
}

// TestTheStoredTimelineFollowsEachChange's steps (followsEachChangeSteps) run in parts
// (followsEachChangeParts), in the steps' order, on one store: each part goes on from the store the
// part before it left (runCasePart), so each step and its checks run once, as in one case.
func TestTheStoredTimelineFollowsEachChangeOfACredit(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfLateDeliveries(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfAMoveBack(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfRepairedCredits(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfADeletion(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfRepairedDeletions(t *testing.T) {
	runFollowsEachChange(t)
}

func TestTheStoredTimelineFollowsEachChangeOfADefault(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOfAsksAndAnOpenEnd(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeBehindItsMark(t *testing.T) { runFollowsEachChange(t) }

func TestTheStoredTimelineFollowsEachChangeOnItsSchedule(t *testing.T) { runFollowsEachChange(t) }

// followsEachChange is a part of TestTheStoredTimelineFollowsEachChange: its store, the fixture that
// writes the steps' events, and when the part began.
type followsEachChange struct {
	t       *testing.T
	store   *telemetrytest.Store
	admin   *telemetry.Client
	f       *timelineFixture
	started string
	began   time.Time
}

// followsEachChangeSteps are the case's steps, in order. A step makes its writes, its refreshes
// and its checks.
var followsEachChangeSteps = []func(*followsEachChange){
	(*followsEachChange).aCredit,
	(*followsEachChange).lateDeliveriesUnfed,
	(*followsEachChange).lateDeliveries,
	(*followsEachChange).aMove,
	(*followsEachChange).aMoveBackUnfed,
	func(c *followsEachChange) { c.repairTimeline("pull request credits") },
	(*followsEachChange).aTesterVisit,
	(*followsEachChange).itsDeletion,
	(*followsEachChange).aSecondTesterVisit,
	(*followsEachChange).itsDeletionUnfed,
	func(c *followsEachChange) { c.repairTimeline("comment deletions") },
	(*followsEachChange).aDefault,
	(*followsEachChange).aDefaultUnfed,
	func(c *followsEachChange) { c.repairTimeline("project defaults") },
	(*followsEachChange).twoAsksAtOnce,
	(*followsEachChange).anOpenEnd,
	(*followsEachChange).behindItsMark,
	(*followsEachChange).theReconcile,
	(*followsEachChange).theSchedule,
}

// followsEachChangeParts are the parts' first steps and ends in followsEachChangeSteps, by the
// part's test name. TestFollowsEachChangePartsTileTheSteps checks that they run each step once.
var followsEachChangeParts = map[string]struct{ first, end int }{
	"TestTheStoredTimelineFollowsEachChangeOfACredit":           {0, 1},
	"TestTheStoredTimelineFollowsEachChangeOfLateDeliveries":    {1, 3},
	"TestTheStoredTimelineFollowsEachChangeOfAMoveBack":         {3, 5},
	"TestTheStoredTimelineFollowsEachChangeOfRepairedCredits":   {5, 7},
	"TestTheStoredTimelineFollowsEachChangeOfADeletion":         {7, 10},
	"TestTheStoredTimelineFollowsEachChangeOfRepairedDeletions": {10, 12},
	"TestTheStoredTimelineFollowsEachChangeOfADefault":          {12, 14},
	"TestTheStoredTimelineFollowsEachChangeOfAsksAndAnOpenEnd":  {14, 16},
	"TestTheStoredTimelineFollowsEachChangeBehindItsMark":       {16, 18},
	"TestTheStoredTimelineFollowsEachChangeOnItsSchedule":       {18, 19},
}

// followsEachChangePartTests names the test function of each part in followsEachChangeParts. It
// holds the function itself, not its name, so a part whose declaration is deleted or renamed does
// not compile: the tiling of the steps is checked by the test below, and this is what ties that
// tiling to the tests the target actually runs.
var followsEachChangePartTests = map[string]func(*testing.T){
	"TestTheStoredTimelineFollowsEachChangeOfACredit":           TestTheStoredTimelineFollowsEachChangeOfACredit,
	"TestTheStoredTimelineFollowsEachChangeOfLateDeliveries":    TestTheStoredTimelineFollowsEachChangeOfLateDeliveries,
	"TestTheStoredTimelineFollowsEachChangeOfAMoveBack":         TestTheStoredTimelineFollowsEachChangeOfAMoveBack,
	"TestTheStoredTimelineFollowsEachChangeOfRepairedCredits":   TestTheStoredTimelineFollowsEachChangeOfRepairedCredits,
	"TestTheStoredTimelineFollowsEachChangeOfADeletion":         TestTheStoredTimelineFollowsEachChangeOfADeletion,
	"TestTheStoredTimelineFollowsEachChangeOfRepairedDeletions": TestTheStoredTimelineFollowsEachChangeOfRepairedDeletions,
	"TestTheStoredTimelineFollowsEachChangeOfADefault":          TestTheStoredTimelineFollowsEachChangeOfADefault,
	"TestTheStoredTimelineFollowsEachChangeOfAsksAndAnOpenEnd":  TestTheStoredTimelineFollowsEachChangeOfAsksAndAnOpenEnd,
	"TestTheStoredTimelineFollowsEachChangeBehindItsMark":       TestTheStoredTimelineFollowsEachChangeBehindItsMark,
	"TestTheStoredTimelineFollowsEachChangeOnItsSchedule":       TestTheStoredTimelineFollowsEachChangeOnItsSchedule,
}

// TestFollowsEachChangePartsTileTheSteps checks that followsEachChangeParts run every step of
// followsEachChangeSteps once and in order, and that each part is a test the target runs.
func TestFollowsEachChangePartsTileTheSteps(t *testing.T) {
	if problem := followsEachChangeTiling(followsEachChangeParts, len(followsEachChangeSteps)); problem != "" {
		t.Error(problem)
	}
	gap := maps.Clone(followsEachChangeParts)
	gap["TestTheStoredTimelineFollowsEachChangeOfLateDeliveries"] = struct{ first, end int }{2, 3}
	if followsEachChangeTiling(gap, len(followsEachChangeSteps)) == "" {
		t.Error("control: parts that skip step 1 tile the steps")
	}
	if problem := followsEachChangeDeclared(followsEachChangeParts, followsEachChangePartTests); problem != "" {
		t.Error(problem)
	}
	unrun := maps.Clone(followsEachChangeParts)
	unrun["TestTheStoredTimelineFollowsEachChangeOfAThirdTesterVisit"] = struct{ first, end int }{19, 20}
	if followsEachChangeDeclared(unrun, followsEachChangePartTests) == "" {
		t.Error("control: a part no test of this file declares is a part the target runs")
	}
	if strings.HasSuffix(os.Getenv("TEST_TARGET"), "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_refresh_test") &&
		os.Getenv("TESTBRIDGE_TEST_ONLY") == "" {
		pattern, err := regexp.Compile(flag.Lookup("test.run").Value.String())
		if err != nil {
			t.Fatalf("UNKNOWN: cannot read the Bazel timeline refresh selection: %v", err)
		}
		for _, name := range slices.Sorted(maps.Keys(followsEachChangeParts)) {
			if !pattern.MatchString(name) {
				part := followsEachChangeParts[name]
				t.Errorf("the Bazel timeline refresh selection drops %s and its steps [%d, %d)", name, part.first, part.end)
			}
		}
	}
}

// followsEachChangeDeclared says how parts and the tests that run them differ. A part with no test
// runs none of its steps, and a test with no part fails in runFollowsEachChange.
func followsEachChangeDeclared(parts map[string]struct{ first, end int }, tests map[string]func(*testing.T)) string {
	for name := range parts {
		if _, ok := tests[name]; !ok {
			return fmt.Sprintf("the parts hold %s, which no test of this file declares", name)
		}
	}
	for name := range tests {
		if _, ok := parts[name]; !ok {
			return fmt.Sprintf("%s is declared, and the parts hold no steps for it", name)
		}
	}
	return ""
}

func followsEachChangeTiling(parts map[string]struct{ first, end int }, steps int) string {
	ranges := slices.Collect(maps.Values(parts))
	slices.SortFunc(ranges, func(a, b struct{ first, end int }) int { return a.first - b.first })
	next := 0
	for _, r := range ranges {
		if r.first != next || r.end <= r.first {
			return fmt.Sprintf("a part runs steps %d to %d, want one that starts at step %d", r.first, r.end, next)
		}
		next = r.end
	}
	if next != steps {
		return fmt.Sprintf("the parts end at step %d, want %d", next, steps)
	}
	return ""
}

// casePart is a part of a case that runs in parts, one test each: the test's name, and what the
// part runs on the case's state.
type casePart[S any] struct {
	name string
	run  func(S)
}

// partsLeft is what the last part of a case to run to its end left in this test binary: its state,
// the index of the part after it, and how many stores the binary had started then.
type partsLeft[S any] struct {
	state  S
	held   bool
	next   int
	stores uint64
}

// runCasePart runs the part of parts that t names, in a case that runs its parts in their order on
// one store. The part goes on from the state the part before it left (resume), where that part ran
// to its end in this test binary and no test has started a store since: a new store resets the same
// servers and takes the left state away. A part that fails with t.Error still runs to its end and
// leaves its state, so the parts after it go on as one case did; a part that stops (t.Fatal) leaves
// none. Otherwise, as when a part runs alone or another case took the servers, the part starts a new
// state (start) and first runs every part before it, with their checks.
func runCasePart[S any](t *testing.T, left *partsLeft[S], parts []casePart[S], start func(*testing.T) S, resume func(*testing.T, S)) {
	t.Helper()
	at := slices.IndexFunc(parts, func(part casePart[S]) bool { return part.name == t.Name() })
	if at < 0 {
		t.Fatalf("the case's parts hold no part %s", t.Name())
	}
	was := *left
	*left = partsLeft[S]{}
	var state S
	if was.held && was.next == at && was.stores == telemetrytest.StoresStarted() {
		state = was.state
		resume(t, state)
	} else {
		state = start(t)
		if at > 0 {
			t.Logf("it has no store to go on from (the part before it did not run to its end in this test binary, or a test started a store since), so it runs parts 0 to %d first", at-1)
		}
		for _, part := range parts[:at] {
			part.run(state)
		}
	}
	parts[at].run(state)
	*left = partsLeft[S]{state: state, held: true, next: at + 1, stores: telemetrytest.StoresStarted()}
}

var followsEachChangeLeft partsLeft[*followsEachChange]

// runFollowsEachChange runs the part of followsEachChangeParts the test names (runCasePart).
func runFollowsEachChange(t *testing.T) {
	t.Helper()
	runCasePart(t, &followsEachChangeLeft, followsEachChangeInOrder, startFollowsEachChange, func(t *testing.T, c *followsEachChange) {
		t.Helper()
		began := time.Now()
		c.t, c.f.t, c.began = t, t, began
		c.store.Continue(t)
		t.Logf("went on from the store the part before it left, before step %d, in %s", followsEachChangeParts[t.Name()].first, time.Since(began))
	})
}

// followsEachChangeInOrder is followsEachChangeParts in the order of their steps, each part
// running its steps of followsEachChangeSteps, built once for the binary.
var followsEachChangeInOrder = func() []casePart[*followsEachChange] {
	names := slices.SortedFunc(maps.Keys(followsEachChangeParts), func(a, b string) int {
		return followsEachChangeParts[a].first - followsEachChangeParts[b].first
	})
	parts := make([]casePart[*followsEachChange], 0, len(names))
	for _, name := range names {
		steps := followsEachChangeSteps[followsEachChangeParts[name].first:followsEachChangeParts[name].end]
		parts = append(parts, casePart[*followsEachChange]{name: name, run: func(c *followsEachChange) {
			for _, step := range steps {
				step(c)
			}
		}})
	}
	return parts
}()

// startFollowsEachChange starts the case's store from the fixture store, which the parts after it
// go on from.
func startFollowsEachChange(t *testing.T) *followsEachChange {
	t.Helper()
	began := time.Now()
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	// The parts after this one go on with this reader, which saves each of them its start.
	store.KeepReader(t)
	holdTimelineRefreshes(t, store)
	// On a store that holds its views, the fixture's refresh starts the timeline refresh.
	needViews(t, store, timelineRefresh)
	f := newTimelineFixture(t)
	f.ids = "timeline fixture"
	timelineIssuesOf(f)
	f.event = 96000
	f.ids = "stored timeline follows each change"
	f.idCount = 0
	f.send(store)
	refreshTimeline(t, store)
	t.Logf("starting from the fixture store took %s", time.Since(began))
	return &followsEachChange{t: t, store: store, admin: store.Client(telemetrytest.Admin), f: f, began: began}
}

// day is a fixture time of December 2026.
func day(day, hm string) string { return "2026-12-" + day + "T" + hm + ":00Z" }

// ran logs a step or check of the case as a part runs it, and how far into the part it is.
func (c *followsEachChange) ran(what string) {
	c.t.Helper()
	c.t.Logf("ran: %s (%s into the part)", what, time.Since(c.began).Round(time.Millisecond))
}

func (c *followsEachChange) step(what string, control bool, publish func()) {
	t := c.t
	t.Helper()
	c.ran(what)
	// The previous input has been acknowledged and its refresh has finished.
	// Keep the stored timeline, but clear the old marks so the refresh overlap
	// cannot recompute this step's issue when its own change feed is broken.
	if err := c.admin.Exec(t.Context(), "TRUNCATE TABLE events.timeline_changes SYNC"); err != nil {
		t.Fatalf("clear old timeline changes before %s: %v", what, err)
	}
	if old := count(t, c.store, "SELECT count() FROM events.timeline_changes"); old != 0 {
		t.Errorf("timeline change feed still has %d old marks before %s", old, what)
	}
	c.f.publish = nil
	publish()
	c.f.send(c.store)
	stored, live := storedAndLiveAfter(t, c.store, func() { refreshTimeline(t, c.store) })
	switch {
	case control && stored == live:
		t.Errorf("control: TL's stored visits and segments equal the live views' after %s", what)
	case !control && stored != live:
		t.Errorf("TL's stored visits and segments differ from the live views' after %s:\nstored %s\n  live %s", what, stored, live)
	}
}

func (c *followsEachChange) repairTimeline(feed string) {
	t := c.t
	t.Helper()
	c.ran("repairing " + feed)
	// This fixture fits in one batch. Check the repaired rows rather than
	// recomputing them until the marks age out. The next step clears them.
	markAllTimelineIssues(t, c.store)
	if stored, live := storedAndLiveAfter(t, c.store, func() { refreshTimeline(t, c.store) }); stored != live {
		t.Errorf("TL's stored timeline differs from the live views after repairing %s:\nstored %s\n  live %s", feed, stored, live)
	}
}

// changedFeed changes a change feed for a step (changedFeed).
func (c *followsEachChange) changedFeed(view string, replacements ...string) (restore func()) {
	c.t.Helper()
	return changedFeed(c.t, c.store, view, replacements...)
}

func (c *followsEachChange) queueStays(issue string) string {
	c.t.Helper()
	return c.store.Query(c.t, telemetrytest.Admin, "SELECT countIf(segment = 'merge queue') FROM events.issue_intervals WHERE project = 'TL' AND issue_key = '"+issue+"'")
}

func (c *followsEachChange) credit(issue, when, from, to string) {
	c.f.dispatch(issue, "issue.pull_request_attribution_changed", when, daemon, map[string]any{"repo": "acme/widgets", "number": 9, "from": from, "to": to})
}

func (c *followsEachChange) aCredit() {
	c.step("a credit of pull request 9 to TL-6", false, func() { c.credit("TL-6", day("12", "11:01"), "", "TL-6") })
}

func (c *followsEachChange) lateDeliveriesUnfed() {
	restore := c.changedFeed("timeline_changes_github_mv")
	c.step("GitHub's late deliveries of pull request 9 with the GitHub feed dropped", true, func() {
		c.f.pullRequest(9, "enqueued", day("12", "11:02"), day("12", "11:01"), nil, false)
		c.f.pullRequest(9, "dequeued", day("12", "11:08"), day("12", "11:01"), map[string]any{"reason": "REMOVED"}, false)
	})
	restore()
}

func (c *followsEachChange) lateDeliveries() {
	c.step("GitHub's late deliveries of pull request 9", false, func() {
		c.f.pullRequest(9, "enqueued", day("12", "20:02"), day("12", "11:01"), nil, false)
		c.f.pullRequest(9, "dequeued", day("12", "20:08"), day("12", "11:01"), map[string]any{"reason": "REMOVED"}, false)
	})
	c.checkTheLateDeliveries()
}

func (c *followsEachChange) checkTheLateDeliveries() {
	c.t.Helper()
	if got := c.queueStays("TL-6"); got != "1" {
		c.t.Errorf("TL-6 has %s merge-queue segments after pull request 9's stays, want its 1 (11:02 to 11:08)", got)
	}
}

func (c *followsEachChange) aMove() {
	c.step("the move of pull request 9 from TL-6 to TL-5", false, func() {
		c.credit("TL-6", day("12", "21:00"), "TL-6", "TL-5")
		c.credit("TL-5", day("12", "21:00"), "TL-6", "TL-5")
	})
	c.checkTheMove()
}

func (c *followsEachChange) checkTheMove() {
	c.t.Helper()
	if got := c.queueStays("TL-6") + " " + c.queueStays("TL-5"); got != "0 1" {
		c.t.Errorf("TL-6 and TL-5 have %s merge-queue segments after the move, want 0 and 1 (20:02 to 20:08)", got)
	}
}

func (c *followsEachChange) aMoveBackUnfed() {
	restore := c.changedFeed("timeline_changes_facts_mv", "FROM events.issue_facts", "FROM events.issue_facts WHERE type != 'issue.pull_request_attribution_changed'")
	c.step("a move back of pull request 9 with the Dispatch feed missing credits", true, func() {
		c.credit("TL-5", day("12", "21:05"), "TL-5", "TL-6")
		c.credit("TL-6", day("12", "21:05"), "TL-5", "TL-6")
	})
	restore()
}

func (c *followsEachChange) aTesterVisit() {
	c.step("a tester's visit of TL-5", false, func() {
		c.started = c.f.comment("TL-5", day("12", "20:30"), farm, "Stage started: tester tl-5-tester\nSession: ses_t5\nModel: model-b")
	})
}

func (c *followsEachChange) itsDeletion() {
	c.step("the deletion of the tester's start", false, func() {
		c.f.dispatch("TL-5", "comment.deleted", day("12", "20:35"), person, map[string]any{"id": c.started})
	})
	if got := c.store.Query(c.t, telemetrytest.Admin, "SELECT count() FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-5' AND stage = 'tester'"); got != "0" {
		c.t.Errorf("TL-5 has %s tester visits after its start was deleted, want 0", got)
	}
}

func (c *followsEachChange) aSecondTesterVisit() {
	c.step("a second tester's visit of TL-5", false, func() {
		c.started = c.f.comment("TL-5", day("12", "20:40"), farm, "Stage started: tester tl-5-tester-b\nSession: ses_t5b\nModel: model-b")
	})
}

func (c *followsEachChange) itsDeletionUnfed() {
	restore := c.changedFeed("timeline_changes_facts_mv", "FROM events.issue_facts", "FROM events.issue_facts WHERE type != 'comment.deleted'")
	c.step("the deletion of the second tester's start with the Dispatch feed missing deletions", true, func() {
		c.f.dispatch("TL-5", "comment.deleted", day("12", "20:45"), person, map[string]any{"id": c.started})
	})
	restore()
}

func (c *followsEachChange) aDefault() {
	c.step("a change of the project's default assignee", false, func() {
		c.f.dispatch("", "settings.project_default_assignee.updated", day("11", "09:30"), person, map[string]any{"assignee": "eve@example.com"})
	})
	c.checkTheDefault()
}

func (c *followsEachChange) checkTheDefault() {
	c.t.Helper()
	const askPeople = "SELECT groupArray(person) FROM (SELECT person FROM events.person_waits WHERE project = 'TL' AND issue_key = 'TL-2' ORDER BY from_at)"
	if got := c.store.Query(c.t, telemetrytest.Admin, askPeople); got != "['dee@example.com','eve@example.com']" {
		c.t.Errorf("TL-2's ask waits on %s after the default's change at 09:30, want dee then eve", got)
	}
}

func (c *followsEachChange) aDefaultUnfed() {
	restore := c.changedFeed("timeline_changes_defaults_mv")
	c.step("a change of the project's default assignee with the defaults feed dropped", true, func() {
		c.f.dispatch("", "settings.project_default_assignee.updated", day("11", "09:20"), person, map[string]any{"assignee": "fay@example.com"})
	})
	restore()
}

func (c *followsEachChange) twoAsksAtOnce() {
	t, store := c.t, c.store
	c.step("two asks of TL-4 opened in one instant", false, func() {
		c.f.ask("TL-4", "ask.opened", day("12", "09:30"), session("ses_tl4"), "ask-a", "open", "zed@example.com")
		c.f.ask("TL-4", "ask.opened", day("12", "09:30"), session("ses_tl4"), "ask-b", "open", "amy@example.com")
		c.f.ask("TL-4", "ask.answered", day("12", "09:40"), person, "ask-a", "answered", "zed@example.com")
		c.f.ask("TL-4", "ask.answered", day("12", "09:40"), person, "ask-b", "answered", "amy@example.com")
	})
	const tieWait = "SELECT person, ref FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-4' AND segment = 'on a person'"
	if got := timelineRows(t, store, tieWait); got != "zed@example.com\task/ask-a" {
		t.Errorf("TL-4's wait on two asks opened at once names %q, want the lesser ref, ask-a, and its person, zed", got)
	}
	restore := changedView(t, store, "issue_intervals", "(c.rank, c.from_at, c.ref, c.person, c.segment, c.detail)", "(c.rank, c.from_at, c.person, c.ref, c.segment, c.detail)")
	if got := timelineRows(t, store, tieWait); got != "amy@example.com\task/ask-b" {
		t.Errorf("control: TL-4's wait, the claims ordered by person before ref, names %q, want ask-b and amy", got)
	}
	restore()
}

func (c *followsEachChange) anOpenEnd() {
	c.ran("TL-5's stored open segment ends in the read")
	c.checkTheOpenEnd()
	restore := changedView(c.t, c.store, "issue_timeline", "if(s.open, greatest(s.to_at, as_of), s.to_at) AS to_at", "s.to_at AS to_at")
	if row, endsInRead := c.readOpenEnd(); endsInRead {
		c.t.Errorf("control: TL-5's open segment at its stored end still ends in the read: %q", row)
	}
	restore()
}

func (c *followsEachChange) checkTheOpenEnd() {
	t := c.t
	t.Helper()
	testwait.Until(t, "the server's clock a second past TL-5's refresh", func() (string, bool) {
		got := c.store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(computed_at) + INTERVAL 1 SECOND FROM events.issue_timeline_rows WHERE project = 'TL' AND issue_key = 'TL-5'")
		return got, got == "1"
	})
	if row, endsInRead := c.readOpenEnd(); !endsInRead || !strings.HasPrefix(row, "1\t1\t") {
		t.Errorf("TL-5's stored open segment (ends after its refresh, minutes to its end, its end) reads %q, want 1 for the first two and an end between the clock before the read and after it (%t)", row, endsInRead)
	}
}

const openEnd = "SELECT to_at > computed_at + INTERVAL 1 SECOND, abs(minutes - dateDiff('millisecond', from_at, to_at) / 60000) < 0.0001, " +
	"toUnixTimestamp64Milli(to_at) FROM events.issue_timeline WHERE project = 'TL' AND issue_key = 'TL-5' AND open"

func (c *followsEachChange) readOpenEnd() (row string, endsInRead bool) {
	t := c.t
	t.Helper()
	const clock = "SELECT toUnixTimestamp64Milli(now64(3, 'UTC'))"
	before := count(t, c.store, clock)
	row = timelineRows(t, c.store, openEnd)
	after := count(t, c.store, clock)
	fields := strings.Split(row, "\t")
	if len(fields) != 3 {
		t.Fatalf("TL-5's stored open segments read %q, want one", row)
	}
	end, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("TL-5's stored open segment reads %q, want its end last", row)
	}
	t.Logf("TL-5's open segment ends %d ms after the clock before the read, and the read took %d ms", end-before, after-before)
	return row, before <= end && end <= after
}

func (c *followsEachChange) behindItsMark() {
	t, f, store := c.t, c.f, c.store
	// As at main: with the mark past every other change, the control below can only be met by
	// TL-5's change behind it.
	settleTimeline(t, store)
	restore := c.changedFeed("timeline_changes_facts_mv")
	c.ran("a change of TL-5 behind the refresh's mark")
	f.publish = nil
	f.comment("TL-5", day("12", "21:10"), farm, "Stage started: merger tl-5-merger\nSession: ses_m5\nModel: model-c")
	f.send(store)
	restore()
	refreshTimeline(t, store)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (changed_at, project, issue_key) "+
		"VALUES (now64(3, 'UTC') - INTERVAL 11 MINUTE, 'TL', 'TL-5')"); err != nil {
		t.Fatal(err)
	}
	if stored, live := storedAndLiveAfter(t, store, func() { refreshTimeline(t, store) }); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' after the refresh, though TL-5's change row came behind its mark")
	}
}

func (c *followsEachChange) theReconcile() {
	t, store := c.t, c.store
	c.ran("the reconcile")
	needViews(t, store, timelineReconcile)
	if stored, live := storedAndLiveAfter(t, store, func() {
		reconcileTimeline(t, store)
		refreshTimeline(t, store)
	}); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the reconcile:\nstored %s\n  live %s", stored, live)
	}
}

func (c *followsEachChange) theSchedule() {
	t, f, store := c.t, c.f, c.store
	c.ran("the scheduled refresh")
	f.publish = nil
	f.comment("TL-5", day("12", "21:30"), farm, "Stage started: reviewer tl-5-reviewer\nSession: ses_r5\nModel: model-c")
	written := time.Now()
	f.send(store)
	if stored, live := storedAndLive(t, store); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' before any refresh of the new visit")
	}
	scheduleTimelineRefresh(t, store)
	testwait.Until(t, "the new visit in the stored timeline", func() (string, bool) {
		stored, live := storedAndLive(t, store)
		return stored, stored == live
	})
	took := time.Since(written)
	t.Logf("the new visit was in the stored timeline %s after its write", took.Round(time.Second))
	if took > 60*time.Second {
		t.Errorf("the new visit was in the stored timeline %s after its write, want within 60 s", took.Round(time.Second))
	}
}

// The refresh computes the stale issues 250 a run, in the order of each issue's first stale row, and
// moves its mark to the first stale row of the issue after the batch. Of 601 issues, each changed
// twice and none stored, the first run stores the first 250 and marks the 251st issue's first
// change, the second the next 250 and the 501st's, and the third the last 101, leaving none stale
// and the mark past every change.
func TestTheRefreshCoversMoreStaleIssuesThanItsBatchAcrossRuns(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	const issues = 601
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), fmt.Sprintf(`INSERT INTO events.timeline_changes (changed_at, project, issue_key)
SELECT now64(3, 'UTC') - INTERVAL 2 HOUR + toIntervalSecond(later * %[1]d + n * 7919 %% %[1]d), 'BATCH', concat('BATCH-', toString(n + 1))
FROM (SELECT number AS n FROM numbers(%[1]d)) ARRAY JOIN [0, 1] AS later`, issues)); err != nil {
		t.Fatalf("mark %d issues changed twice: %v", issues, err)
	}
	const ranked = "(SELECT issue_key, first, row_number() OVER (ORDER BY first) AS rank FROM (SELECT issue_key, " +
		"min((changed_at, toString(project), issue_key)) AS first FROM events.timeline_changes WHERE project = 'BATCH' GROUP BY issue_key))"
	for run, stored := range []int{250, 500, issues} {
		refreshTimeline(t, store)
		got := store.Query(t, telemetrytest.Admin, "SELECT count(), max(rank) FROM "+ranked+
			" WHERE issue_key IN (SELECT issue_key FROM events.issue_timeline_rows FINAL WHERE project = 'BATCH')")
		if want := fmt.Sprintf("%d\t%d", stored, stored); got != want {
			t.Fatalf("after run %d the stored issues and the last of them in the order of their first change read %q, want %q", run+1, got, want)
		}
		if stored == issues {
			continue
		}
		mark := store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT toString((SELECT max(through) FROM events.issue_timeline_rows)), "+
			"toString((SELECT first FROM %s WHERE rank = %d))", ranked, stored+1))
		if through, next, _ := strings.Cut(mark, "\t"); through != next {
			t.Errorf("after run %d the mark is %s, want issue %d's first change %s", run+1, through, stored+1, next)
		}
	}
	if stale := staleIssues(t, store); stale != 0 {
		t.Errorf("after three runs %d issues are stale, want none", stale)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT max(through).2 = '' AND max(through).1 > (SELECT max(changed_at) FROM events.timeline_changes) "+
		"FROM events.issue_timeline_rows"); got != "1" {
		t.Errorf("after the last batch the mark is not past every change (%s), want 10 seconds before the refresh", store.Query(t, telemetrytest.Admin, "SELECT toString(max(through)) FROM events.issue_timeline_rows"))
	}
}

func TestTimelineHistoryAndCredits(t *testing.T) {
	store := migratedStore(t)
	// The cases read live views and the insert-triggered change feed, not refreshed rows.
	stopRefreshes(t, store, timelineRefresh, timelineReconcile, ciRefresh, ciDue)
	t.Run("TestALiveDispatchEventOutranksItsHistoryCopy", func(t *testing.T) {
		liveDispatchEventOutranksItsHistoryCopy(t, store)
	})
	t.Run("TestAVisibilityChangeOnlyInHistoryGuardsTheReaders", func(t *testing.T) {
		visibilityChangeOnlyInHistoryGuardsTheReaders(t, store)
	})
	resetEventRows(t, store)
	runStoreCases(t, store,
		storeCase{"TestTheHistoryCheckFindsACrossKeyPairUntilTheRepair", historyCheckFindsACrossKeyPairUntilTheRepair},
		storeCase{"TestAGithubDeliveryInsertReadsOnlyItsPullRequestsCredits", githubDeliveryInsertReadsOnlyItsPullRequestsCredits},
	)
}

func historyControlFeed(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) func() {
	t.Helper()
	restored := restoreHistoryControlOnExit(t, store, func() []string {
		return []string{
			"DROP VIEW IF EXISTS events." + view + " SYNC",
			timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+view+" "),
		}
	})
	restore := changedFeed(t, store, view, replacements...)
	return func() {
		restore()
		restored()
	}
}

func historyControlView(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) func() {
	t.Helper()
	restored := restoreHistoryControlOnExit(t, store, func() []string {
		start := "CREATE OR REPLACE VIEW events." + view + "\n"
		return []string{migrationStatement(t, newestMigrationHolding(t, start), start)}
	})
	restore := changedView(t, store, view, replacements...)
	return func() {
		restore()
		restored()
	}
}

// Register before the change: a control can fail after dropping a feed but before returning its restore function.
func restoreHistoryControlOnExit(t *testing.T, store *telemetrytest.Store, original func() []string) func() {
	t.Helper()
	restored := false
	t.Cleanup(func() {
		if restored {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		schema := store.Client(telemetrytest.Schema)
		for _, statement := range original() {
			if err := schema.Exec(ctx, statement); err != nil {
				t.Errorf("restore history control (%s): %v", statement, err)
				return
			}
		}
	})
	return func() { restored = true }
}

func githubDeliveryInsertReadsOnlyItsPullRequestsCredits(t *testing.T, store *telemetrytest.Store) {
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const creditFields = `toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"repo":"acme/history-', toString(modulo(number, 50)), '","number":', toString(number), ',"to":"TL-', toString(number), '"}')`
	seedCredits := func(first, count int) {
		t.Helper()
		exec(fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 8000000 + number, 'issue.pull_request_attribution_changed', 'TL', concat('TL-', toString(number)), '', 'session', 'legion-daemon',
    `+creditFields+`, '', 'TL', '', [], now64(3)
FROM numbers(%d, %d) WHERE number != 7007`, first, count))
	}
	deliver := func(number int) int {
		t.Helper()
		comment := "delivery-" + uuid.NewString()
		exec(fmt.Sprintf(`INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SETTINGS log_comment = '%s'
SELECT '%s', '%s', '', 'acme/history-%d', 'pr', 'synchronize', %d, now64(3, 'UTC'), '{"state":"open"}', '', '', now64(3)`,
			comment, comment, comment, number%50, number))
		store.FlushLogs(t)
		rows := count(t, store, "SELECT sum(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+comment+"'")
		if rows <= 0 {
			t.Fatalf("the delivery of pull request %d recorded no positive read count for its insert", number)
		}
		return rows
	}
	changed := func(number int) int {
		t.Helper()
		return count(t, store, fmt.Sprintf("SELECT count() FROM events.timeline_changes WHERE project = 'TL' AND issue_key = 'TL-%d'", number))
	}
	scopedDelivery := func(number int) int {
		t.Helper()
		before := changed(number)
		rows := deliver(number)
		if delta := changed(number) - before; delta != 1 {
			t.Fatalf("a delivery of the pull request credited to TL-%d marked it changed %d times, want once", number, delta)
		}
		return rows
	}

	exec(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 8007007, 'issue.pull_request_attribution_changed', 'TL', 'TL-7007', '', 'session', 'legion-daemon',
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + INTERVAL 7007 SECOND,
    '{"repo":"acme/history-7","number":7007,"to":"TL-7007"}', '', 'TL', '', [], now64(3)`)
	const fixture = `SELECT count(),
    countIf(repo = 'acme/history-7' AND number = 7007),
    countIf(repo = 'acme/history-7' AND number = 7007 AND to_issue = 'TL-7007'),
    uniqExactIf(event_id, event_id >= 8000000 AND event_id < 8000000 + %d)
FROM events.pull_request_credit_events FINAL`
	checkFixture := func(total int) {
		t.Helper()
		want := fmt.Sprintf("%d\t1\t1\t%d", total, total)
		if got := store.Query(t, telemetrytest.Admin, fmt.Sprintf(fixture, total)); got != want {
			t.Fatalf("credit fixture holds (all rows, rows for the delivered pull request, rows for its expected issue, distinct expected event IDs) %q, want %q", got, want)
		}
	}
	seedCredits(0, 20_000)
	checkFixture(20_000)
	small := scopedDelivery(7_007)
	seedCredits(20_000, 180_000)
	checkFixture(200_000)
	large := scopedDelivery(7_007)
	t.Logf("one delivery's insert read %d rows over 20,000 credit events and %d over 200,000", small, large)
	if bound := 2*small + 8_192; large > bound {
		t.Errorf("one delivery's insert read %d rows over 200,000 credit events and %d over 20,000: want at most %d", large, small, bound)
	}
	restore := historyControlFeed(t, store, "timeline_changes_github_mv",
		"    WHERE (repo, number) IN (SELECT repository, number FROM events.pull_request_facts)\n", "")
	whole := deliver(7_007)
	t.Logf("control: without its filter, one delivery's insert read %d rows", whole)
	if whole < 200_000 {
		t.Errorf("control: without its filter on the inserted pull requests, one delivery's insert read %d rows, want at least the 200,000 credit events", whole)
	}
	restore()
}

func dispatchRow(t *testing.T, store *telemetrytest.Store, table string, id int, kind, project, issue, at, payload string) {
	t.Helper()
	insertDispatchRows(t, store, table, dispatchValues(id, kind, project, issue, at, payload))
}

func dispatchValues(id int, kind, project, issue, at, payload string) string {
	return fmt.Sprintf("(%d, '%s', '%s', '%s', '', 'user', 'ann@example.com', '%s', '%s', '', '%s', '', [], now64(3))", id, kind, project, issue, at, payload, project)
}

func insertDispatchRows(t *testing.T, store *telemetrytest.Store, table string, rows ...string) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	statement := "INSERT INTO events." + table + " (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) VALUES " +
		strings.Join(rows, ", ")
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

const (
	liveEvents    = "dispatch_events"
	historyEvents = "dispatch_events_history"
)

func wholeIssue(key, title string) string {
	return `{"key":"` + key + `","title":"` + title + `","status":"todo","labels":["type:docs"],"blocked_by":[],"assignee":"","created_at":"2026-12-15T09:00:00Z"}`
}

type historyCopy struct{ project, issue, payload string }

func historyPair(t *testing.T, store *telemetrytest.Store, id int, kind, at string, history, live historyCopy) {
	t.Helper()
	dispatchRow(t, store, historyEvents, id, kind, history.project, history.issue, at, history.payload)
	dispatchRow(t, store, liveEvents, id, kind, live.project, live.issue, at, live.payload)
}

type historyBatch struct {
	earlyHistory, live, lateHistory []string
}

func (b *historyBatch) liveRow(id int, kind, project, issue, at, payload string) {
	b.live = append(b.live, dispatchValues(id, kind, project, issue, at, payload))
}

func (b *historyBatch) pair(historyFirst bool, id int, kind, at string, history, live historyCopy) {
	values := dispatchValues(id, kind, history.project, history.issue, at, history.payload)
	if historyFirst {
		b.earlyHistory = append(b.earlyHistory, values)
	} else {
		b.lateHistory = append(b.lateHistory, values)
	}
	b.liveRow(id, kind, live.project, live.issue, at, live.payload)
}

func (b *historyBatch) flush(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	insertDispatchRows(t, store, historyEvents, b.earlyHistory...)
	insertDispatchRows(t, store, liveEvents, b.live...)
	insertDispatchRows(t, store, historyEvents, b.lateHistory...)
	*b = historyBatch{}
}

func liveDispatchEventOutranksItsHistoryCopy(t *testing.T, store *telemetrytest.Store) {
	const filed, asked, defaulted = "2026-12-15 09:00:00", "2026-12-15 10:00:00", "2026-12-15 08:00:00"
	const credited, defaultChange = "issue.pull_request_attribution_changed", "settings.project_default_assignee.updated"
	var batch historyBatch
	batch.liveRow(9100900, "project.created", "PUB", "", filed, `{"visibility":"public"}`)
	batch.liveRow(9100901, "project.created", "PRIV", "", filed, `{"visibility":"private"}`)
	issue := func(project, key, title string) historyCopy { return historyCopy{project, key, wholeIssue(key, title)} }
	credit := func(project, key string, number int) historyCopy {
		return historyCopy{project, key, fmt.Sprintf(`{"repo":"acme/history","number":%d,"to":"%s"}`, number, key)}
	}
	assignee := func(project, login string) historyCopy {
		return historyCopy{project, "", `{"assignee":"` + login + `"}`}
	}
	waitingIssue := func(rows *historyBatch, project string, id int) {
		key := project + "-1"
		rows.liveRow(id, "issue.created", project, key, filed, wholeIssue(key, key+" title"))
		rows.liveRow(id+1, "ask.opened", project, key, asked, `{"id":"a1","kind":"question","state":"open","asked_of":""}`)
	}
	for i, project := range []string{"HA", "HB", "HC", "HE", "HF", "HG", "HH"} {
		waitingIssue(&batch, project, 9101000+10*i)
	}
	batch.flush(t, store)

	batch.pair(true, 9100001, "issue.created", filed, issue("HX", "HX-1", "HX-1 history"), issue("HX", "HX-1", "HX-1 live"))
	batch.pair(false, 9100002, "issue.created", filed, issue("HX", "HX-2", "HX-2 history"), issue("HX", "HX-2", "HX-2 live"))
	batch.pair(true, 9100011, credited, asked, credit("HX", "HX-3", 1), credit("HX", "HX-1", 1))
	batch.pair(false, 9100012, credited, asked, credit("HX", "HX-3", 2), credit("HX", "HX-2", 2))
	batch.pair(true, 9100021, defaultChange, defaulted, assignee("HA", "history@example.com"), assignee("HA", "live@example.com"))
	batch.pair(false, 9100022, defaultChange, defaulted, assignee("HB", "history@example.com"), assignee("HB", "live@example.com"))
	batch.earlyHistory = append(batch.earlyHistory,
		dispatchValues(9100003, "issue.created", "HX", "HX-3", filed, wholeIssue("HX-3", "HX-3 history")),
		dispatchValues(9100013, credited, "HX", "HX-3", asked, credit("HX", "HX-3", 3).payload),
		dispatchValues(9100023, defaultChange, "HC", "", defaulted, assignee("HC", "history@example.com").payload),
	)
	batch.pair(true, 9100007, "issue.created", filed, issue("PUB", "PUB-7", "PUB-7 history"), issue("PRIV", "PRIV-7", "PRIV-7 live"))
	batch.pair(false, 9100008, "issue.created", filed, issue("PUB", "PUB-8", "PUB-8 history"), issue("PRIV", "PRIV-8", "PRIV-8 live"))
	batch.pair(true, 9100017, credited, asked, credit("PUB", "PUB-7", 7), credit("PRIV", "PRIV-7", 7))
	batch.pair(false, 9100018, credited, asked, credit("PUB", "PUB-8", 8), credit("PRIV", "PRIV-8", 8))
	batch.pair(true, 9100027, defaultChange, defaulted, assignee("HE", "history@example.com"), assignee("HF", "live@example.com"))
	batch.pair(false, 9100028, defaultChange, defaulted, assignee("HH", "history@example.com"), assignee("HG", "live@example.com"))
	noIssue := func(copy historyCopy) historyCopy { return historyCopy{copy.project, "", copy.payload} }
	batch.pair(true, 9100031, "issue.created", filed, issue("PUB", "PUB-31", "PUB-31 history"), noIssue(issue("PRIV", "PRIV-31", "PRIV-31 live")))
	batch.pair(false, 9100032, "issue.created", filed, issue("PUB", "PUB-32", "PUB-32 history"), noIssue(issue("PRIV", "PRIV-32", "PRIV-32 live")))
	batch.pair(true, 9100033, credited, asked, credit("PUB", "PUB-33", 33), noIssue(credit("PRIV", "PRIV-33", 33)))
	batch.pair(false, 9100034, credited, asked, credit("PUB", "PUB-34", 34), noIssue(credit("PRIV", "PRIV-34", 34)))
	batch.flush(t, store)

	check := func(when string) {
		t.Helper()
		const titles = "SELECT issue_key, title FROM events.issue_lives WHERE project IN ('HX', 'PUB', 'PRIV') ORDER BY issue_key"
		if got, want := timelineRows(t, store, titles), "HX-1\tHX-1 live\nHX-2\tHX-2 live\nHX-3\tHX-3 history\nPRIV-7\tPRIV-7 live\nPRIV-8\tPRIV-8 live"; got != want {
			t.Errorf("%s, events.issue_lives, from events.issue_facts: got %q, want %q", when, got, want)
		}
		if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "0" {
			t.Errorf("%s, legion_reader reads %s issues of public PUB, from history copies of private PRIV's events, want 0", when, got)
		}
		const credits = "SELECT number, project, issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' ORDER BY number, project"
		if got, want := timelineRows(t, store, credits), "1\tHX\tHX-1\n2\tHX\tHX-2\n3\tHX\tHX-3\n7\tPRIV\tPRIV-7\n8\tPRIV\tPRIV-8\n33\tPRIV\tPRIV-33\n34\tPRIV\tPRIV-34"; got != want {
			t.Errorf("%s, events.pull_request_credits, from events.pull_request_credit_events: got %q, want %q", when, got, want)
		}
		const people = "SELECT project, person FROM events.person_waits WHERE project IN ('HA', 'HB', 'HC', 'HE', 'HF', 'HG', 'HH') ORDER BY project"
		const wantPeople = "HA\tlive@example.com\nHB\tlive@example.com\nHC\thistory@example.com\nHE\tunknown\nHF\tlive@example.com\nHG\tlive@example.com\nHH\tunknown"
		if got := timelineRows(t, store, people); got != wantPeople {
			t.Errorf("%s, events.person_waits, from events.project_default_assignees: got %q, want %q", when, got, wantPeople)
		}
	}
	check("before a merge")
	for _, table := range []string{"issue_facts", "pull_request_credit_events", "project_default_assignees"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
			t.Fatalf("merge events.%s: %v", table, err)
		}
	}
	check("after OPTIMIZE ... FINAL")

	const liveNoIssue = "\n    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events\n" +
		"        WHERE issue_key = '' AND event_id IN (SELECT event_id FROM events.dispatch_events_history))"
	control := func(what, query, live string) {
		t.Helper()
		if got := timelineRows(t, store, query); got == live {
			t.Errorf("control: %s still gives the live answer %q", what, got)
		}
	}
	restoreAll := func(restores []func()) {
		for _, restore := range restores {
			restore()
		}
	}

	var restores []func()
	for _, twin := range []string{"issue_facts_history_mv", "pull_request_credit_events_history_mv", "project_default_assignees_history_mv"} {
		replacements := []string{
			"0 AS source_rank", "if(event_id IN (9100004, 9100014, 9100024), 2, 0) AS source_rank",
			"source_rank = 1 AND is_deleted = 0", "source_rank = 1 AND is_deleted = 0 AND event_id NOT IN (9100010, 9100020, 9100030)",
		}
		if twin != "project_default_assignees_history_mv" {
			replacements = append(replacements, liveNoIssue, "\n    AND (event_id IN (9100035, 9100036) OR "+strings.TrimPrefix(liveNoIssue, "\n    AND ")+")")
		}
		restores = append(restores, historyControlFeed(t, store, twin, replacements...))
	}
	for _, superseding := range []string{"issue_facts_superseded_mv", "pull_request_credit_events_superseded_mv", "project_default_assignees_superseded_mv"} {
		restores = append(restores, historyControlFeed(t, store, superseding,
			"ON h.event_id = l.event_id", "ON h.event_id = l.event_id AND h.event_id NOT IN (9100009, 9100019, 9100029)"))
	}
	var waitingRows historyBatch
	batch.pair(true, 9100004, "issue.created", filed, issue("HX", "HX-4", "HX-4 history"), issue("HX", "HX-4", "HX-4 live"))
	batch.pair(true, 9100014, credited, asked, credit("HX", "HX-3", 4), credit("HX", "HX-4", 4))
	waitingIssue(&waitingRows, "HD", 9101100)
	batch.pair(true, 9100024, defaultChange, defaulted, assignee("HD", "history@example.com"), assignee("HD", "live@example.com"))
	batch.pair(true, 9100009, "issue.created", filed, issue("PUB", "PUB-9", "PUB-9 history"), issue("PRIV", "PRIV-9", "PRIV-9 live"))
	batch.pair(true, 9100019, credited, asked, credit("PUB", "PUB-9", 9), credit("PRIV", "PRIV-9", 9))
	waitingIssue(&waitingRows, "HI", 9101200)
	batch.pair(true, 9100029, defaultChange, defaulted, assignee("HI", "history@example.com"), assignee("HJ", "live@example.com"))
	batch.pair(false, 9100010, "issue.created", filed, issue("PUB", "PUB-10", "PUB-10 history"), issue("PRIV", "PRIV-10", "PRIV-10 live"))
	batch.pair(false, 9100020, credited, asked, credit("PUB", "PUB-10", 10), credit("PRIV", "PRIV-10", 10))
	waitingIssue(&waitingRows, "HK", 9101300)
	batch.pair(false, 9100030, defaultChange, defaulted, assignee("HK", "history@example.com"), assignee("HL", "live@example.com"))
	batch.pair(false, 9100035, "issue.created", filed, issue("PUB", "PUB-35", "PUB-35 history"), noIssue(issue("PRIV", "PRIV-35", "PRIV-35 live")))
	batch.pair(false, 9100036, credited, asked, credit("PUB", "PUB-36", 36), noIssue(credit("PRIV", "PRIV-36", 36)))
	insertDispatchRows(t, store, historyEvents, batch.earlyHistory...)
	batch.earlyHistory = nil
	waitingRows.flush(t, store)
	batch.flush(t, store)
	restoreAll(restores)

	control("with history ranked above live, events.issue_lives of HX-4", "SELECT title FROM events.issue_lives WHERE project = 'HX' AND issue_key = 'HX-4'", "HX-4 live")
	control("with history ranked above live, events.pull_request_credits of pull request 4", "SELECT issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' AND number = 4", "HX-4")
	control("with history ranked above live, events.person_waits of HD", "SELECT person FROM events.person_waits WHERE project = 'HD'", "live@example.com")
	control("without superseding rows, events.issue_lives of PUB-9", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-9'", "0")
	control("without superseding rows, events.pull_request_credits of pull request 9 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 9", "0")
	control("without superseding rows, events.person_waits of HI", "SELECT person FROM events.person_waits WHERE project = 'HI'", "unknown")
	control("with twins that find no live row, events.issue_lives of PUB-10", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-10'", "0")
	control("with twins that find no live row, events.pull_request_credits of pull request 10 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 10", "0")
	control("with twins that find no live row, events.person_waits of HK", "SELECT person FROM events.person_waits WHERE project = 'HK'", "unknown")
	control("with twins that do not look in events.dispatch_events, events.issue_lives of PUB-35", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-35'", "0")
	control("with twins that do not look in events.dispatch_events, events.pull_request_credits of pull request 36 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 36", "0")
}

func visibilityChangeOnlyInHistoryGuardsTheReaders(t *testing.T, store *telemetrytest.Store) {
	const at = "2026-12-15 09:00:00"
	const changed = "project.access_changed"
	shown := func(project string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = '"+project+"'")
	}
	var batch historyBatch
	withIssue := func(project string, id int) {
		batch.liveRow(id, "issue.created", project, project+"-1", at, wholeIssue(project+"-1", project+"-1 title"))
	}
	visibility := func(project, value string) historyCopy {
		return historyCopy{project, "", `{"visibility":"` + value + `"}`}
	}
	want := func(project, count, why string) {
		t.Helper()
		if got := shown(project); got != count {
			t.Errorf("legion_reader reads %s issues of %s, %s; want %s", got, project, why, count)
		}
	}

	batch.liveRow(9200001, "project.created", "HP", "", at, `{"visibility":"public"}`)
	withIssue("HP", 9200002)
	for i, project := range []string{"VP1", "VP2", "VP3", "VP4", "VX", "VY", "VZ", "VW", "VP5"} {
		batch.liveRow(9200100+i, "project.created", project, "", at, `{"visibility":"public"}`)
		withIssue(project, 9200200+i)
	}
	batch.liveRow(9200305, changed, "VY", "", at, `{"visibility":"private"}`)
	batch.liveRow(9200306, changed, "VW", "", at, `{"visibility":"private"}`)
	for i, project := range []string{"VX6", "VY6"} {
		batch.liveRow(9200120+i, "project.created", project, "", at, `{"visibility":"public"}`)
		withIssue(project, 9200220+i)
	}
	batch.liveRow(9200310, changed, "VY6", "", at, `{"visibility":"private"}`)
	batch.liveRow(9200021, "project.created", "HR", "", at, `{"visibility":"public"}`)
	withIssue("HR", 9200022)
	batch.flush(t, store)
	if got := shown("HP"); got != "1" {
		t.Fatalf("legion_reader reads %s issues of HP, public by its live event, want 1", got)
	}
	insertDispatchRows(t, store, historyEvents,
		dispatchValues(9200003, changed, "HP", "", at, `{"visibility":"private"}`),
		dispatchValues(9200011, "project.created", "HQ", "", at, `{"visibility":"public"}`),
	)
	want("HP", "0", "private by a later event only in the history")
	withIssue("HQ", 9200012)

	batch.pair(false, 9200301, changed, at, visibility("VP1", "public"), visibility("VP1", "private"))
	batch.pair(false, 9200302, changed, at, visibility("VP2", "private"), visibility("VP2", "public"))
	batch.pair(true, 9200303, changed, at, visibility("VP3", "public"), visibility("VP3", "private"))
	batch.pair(true, 9200304, changed, at, visibility("VP4", "private"), visibility("VP4", "public"))
	batch.pair(false, 9200307, changed, at, visibility("VY", "public"), visibility("VX", "private"))
	batch.pair(true, 9200308, changed, at, visibility("VW", "public"), visibility("VZ", "private"))
	batch.flush(t, store)
	want("HQ", "1", "public by an event only in the history")
	check := func(when string) {
		t.Helper()
		const query = "SELECT project, count() FROM events.issue_lives_public " +
			"WHERE project IN ('VP1', 'VP2', 'VP3', 'VP4', 'VX', 'VY', 'VZ', 'VW') GROUP BY project ORDER BY project"
		if got, want := store.Query(t, telemetrytest.Reader, query), "VP2\t1\nVP4\t1"; got != want {
			t.Errorf("%s, legion_reader reads these projects and issue counts after conflicting visibility events: got %q, want %q", when, got, want)
		}
	}
	check("before a merge")
	admin := store.Client(telemetrytest.Admin)
	merge := func() {
		t.Helper()
		for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
			if err := admin.Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
				t.Fatalf("merge events.%s: %v", table, err)
			}
		}
	}
	merge()
	check("after OPTIMIZE ... FINAL")

	restoreTwin := historyControlFeed(t, store, "project_visibility_history_mv",
		"source_rank = 1 AND is_snapshot = 0", "source_rank = 1 AND is_snapshot = 0 AND event_id NOT IN (9200309, 9200311)",
		"AND project_key != ''", "AND project_key != '' AND event_id != 9200023")
	batch.pair(false, 9200309, changed, at, visibility("VP5", "public"), visibility("VP5", "private"))
	batch.pair(false, 9200311, changed, at, visibility("VY6", "public"), visibility("VX6", "private"))
	batch.lateHistory = append(batch.lateHistory, dispatchValues(9200023, changed, "HR", "", at, `{"visibility":"private"}`))
	batch.flush(t, store)
	restoreTwin()
	want("VY6", "0", "private by its own live event, with a raced history copy of VX6's event that says public")
	restore := historyControlView(t, store, "public_projects", "OR event_id NOT IN (SELECT event_id FROM events.project_visibility_ranked FINAL WHERE is_snapshot = 0 AND source_rank = 1)", "OR 1")
	if got := shown("VY6"); got != "1" {
		t.Errorf("control: with events.public_projects keeping history rows beside the live rows of their event, legion_reader reads %s issues of VY6, want 1", got)
	}
	restore()
	merge()
	if got := store.Query(t, telemetrytest.Admin, "SELECT groupArray(visibility) FROM events.project_visibility WHERE project_key = 'VP5' AND event_id = 9200309"); got != "['public']" {
		t.Fatalf("after the merge, events.project_visibility holds %s for VP5's event 9200309, want ['public'], the history row the merge kept", got)
	}
	want("VP5", "0", "its live private copy and its later history public copy raced, and the merge kept the history row in events.project_visibility")
	restore = historyControlView(t, store, "public_projects", "events.project_visibility_ranked", "events.project_visibility")
	if got := shown("VP5"); got != "1" {
		t.Errorf("control: with events.public_projects reading events.project_visibility, legion_reader reads %s issues of VP5 after the merge, want 1", got)
	}
	restore()
	if got := shown("HR"); got != "1" {
		t.Errorf("control: with the history twin of events.project_visibility_mv ignoring HR's private event, legion_reader reads %s issues of HR, want 1 (the leak the twin closes)", got)
	}
}

func referenceSQL(t *testing.T, first string) []string {
	t.Helper()
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(page)
	start := strings.Index(text, "\n"+first+"\n")
	if start < 0 {
		t.Fatalf("REFERENCE.md holds no SQL block that starts %q", first)
	}
	block := text[start+1:]
	block = block[:strings.Index(block, "\n```")]
	statements, err := telemetry.Statements(block)
	if err != nil {
		t.Fatalf("REFERENCE.md's block that starts %q: %v", first, err)
	}
	return statements
}

func historyCheckFindsACrossKeyPairUntilTheRepair(t *testing.T, store *telemetrytest.Store) {
	repair := referenceSQL(t, "-- (a)")
	check := referenceSQL(t, "SELECT 'issue_facts' AS target, count() AS pairs FROM events.issue_facts FINAL")
	if len(check) != 1 {
		t.Fatalf("REFERENCE.md's check is %d statements, want 1", len(check))
	}
	pairs := func() string {
		t.Helper()
		return timelineRows(t, store, "SELECT target, pairs FROM ("+check[0]+") ORDER BY target")
	}
	const filed, defaulted = "2026-12-15 09:00:00", "2026-12-15 08:00:00"
	const credited, defaultChange = "issue.pull_request_attribution_changed", "settings.project_default_assignee.updated"
	var batch historyBatch
	batch.liveRow(9300900, "project.created", "PUB", "", filed, `{"visibility":"public"}`)
	batch.liveRow(9300901, "project.created", "PRIV", "", filed, `{"visibility":"private"}`)
	batch.pair(true, 9300001, "issue.created", filed,
		historyCopy{"HX", "HX-1", wholeIssue("HX-1", "HX-1 history")}, historyCopy{"HX", "HX-1", wholeIssue("HX-1", "HX-1 live")})
	batch.earlyHistory = append(batch.earlyHistory,
		dispatchValues(9300002, "issue.created", "HX", "HX-2", filed, wholeIssue("HX-2", "HX-2 history")))
	batch.flush(t, store)
	const none = "issue_facts\t0\nproject_default_assignees\t0\npull_request_credit_events\t0"
	if got := pairs(); got != none {
		t.Fatalf("before any race, the check reads %q, want %q", got, none)
	}

	var restores []func()
	for _, view := range []string{"issue_facts_history_mv", "pull_request_credit_events_history_mv", "project_default_assignees_history_mv",
		"issue_facts_superseded_mv", "pull_request_credit_events_superseded_mv", "project_default_assignees_superseded_mv"} {
		restores = append(restores, historyControlFeed(t, store, view))
	}
	batch.pair(false, 9300011, "issue.created", filed,
		historyCopy{"PUB", "PUB-11", wholeIssue("PUB-11", "PUB-11 history")}, historyCopy{"PRIV", "PRIV-11", wholeIssue("PRIV-11", "PRIV-11 live")})
	batch.pair(false, 9300012, credited, filed,
		historyCopy{"PUB", "PUB-11", `{"repo":"acme/history","number":12,"to":"PUB-11"}`},
		historyCopy{"PRIV", "PRIV-11", `{"repo":"acme/history","number":12,"to":"PRIV-11"}`})
	batch.pair(false, 9300013, defaultChange, defaulted,
		historyCopy{"PUB", "", `{"assignee":"history@example.com"}`}, historyCopy{"PRIV", "", `{"assignee":"live@example.com"}`})
	batch.pair(false, 9300014, "issue.created", filed,
		historyCopy{"PUB", "PUB-14", wholeIssue("PUB-14", "PUB-14 history")}, historyCopy{"PRIV", "", wholeIssue("PRIV-14", "PRIV-14 live")})
	batch.flush(t, store)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank) " +
			"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id IN (9300011, 9300014)",
		"INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, payload, written_at, source_rank) " +
			"SELECT project, event_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id = 9300012",
		"INSERT INTO events.project_default_assignees (project, event_id, issued_at, payload, written_at, source_rank) " +
			"SELECT project, event_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id = 9300013",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const planted = "issue_facts\t2\nproject_default_assignees\t1\npull_request_credit_events\t1"
	if got := pairs(); got != planted {
		t.Errorf("control: with a cross-key pair planted in each table and a history row whose live copy names no issue, the check reads %q, want %q", got, planted)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "2" {
		t.Errorf("control: legion_reader reads %s issues of PUB before the repair, want 2, the history copies of PRIV's events the repair removes", got)
	}
	for _, restore := range restores {
		restore()
	}

	for _, statement := range repair {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("REFERENCE.md's repair statement %q: %v", statement, err)
		}
	}
	if got := pairs(); got != none {
		t.Errorf("after REFERENCE.md's repair, the check reads %q, want %q", got, none)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "0" {
		t.Errorf("after the repair, legion_reader reads %s issues of PUB, want 0", got)
	}
	const lives = "SELECT issue_key, title FROM events.issue_lives WHERE project IN ('HX', 'PUB', 'PRIV') ORDER BY issue_key"
	if got, want := timelineRows(t, store, lives), "HX-1\tHX-1 live\nHX-2\tHX-2 history\nPRIV-11\tPRIV-11 live"; got != want {
		t.Errorf("after the repair, events.issue_lives gives %q, want %q", got, want)
	}
	const credit = "SELECT project, issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' AND number = 12"
	if got, want := timelineRows(t, store, credit), "PRIV\tPRIV-11"; got != want {
		t.Errorf("after the repair, events.pull_request_credits of pull request 12 gives %q, want %q", got, want)
	}
}

const timelineVersion = 20261222030000

func TestTheMigrationKeepsTheStoredVisibilityUntilTheNextSnapshot(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetrytest.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), timelineVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", timelineVersion, err)
	}
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) VALUES "+
		"('VP', 'private', 10, 1, []), ('PB', 'public', 20, 1, [])"); err != nil {
		t.Fatalf("store the earlier release's snapshot rows: %v", err)
	}
	if _, err := telemetrytest.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), treeFactsVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", treeFactsVersion, err)
	}
	store.GrantReaders(t)
	const copied = "SELECT groupArray((project_key, visibility, event_id, is_snapshot, source_rank)) FROM " +
		"(SELECT * FROM events.project_visibility_ranked FINAL WHERE project_key IN ('VP', 'PB') ORDER BY project_key)"
	if got, want := store.Query(t, telemetrytest.Admin, copied), "[('PB','public',20,1,1),('VP','private',10,1,1)]"; got != want {
		t.Fatalf("after the migration, events.project_visibility_ranked holds %s of VP and PB, want %s, the rows stored before it", got, want)
	}
	const at = "2026-12-15 09:00:00"
	dispatchRow(t, store, historyEvents, 10, "project.created", "VP", "", at, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9400001, "issue.created", "VP", "VP-1", at, wholeIssue("VP-1", "VP-1 title"))
	dispatchRow(t, store, liveEvents, 9400002, "issue.created", "PB", "PB-1", at, wholeIssue("PB-1", "PB-1 title"))
	shown := func(project string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = '"+project+"'")
	}
	if got := shown("VP"); got != "0" {
		t.Errorf("legion_reader reads %s issues of VP, private by its stored snapshot, after a history copy of its event 10 says public; want 0", got)
	}
	if got := shown("PB"); got != "1" {
		t.Errorf("legion_reader reads %s issues of PB, public by its stored snapshot, before Dispatch's next snapshot; want 1", got)
	}

	if err := admin.Exec(t.Context(), "ALTER TABLE events.project_visibility_ranked DELETE WHERE project_key IN ('VP', 'PB') AND is_snapshot = 1 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatalf("control: drop the copied snapshot rows: %v", err)
	}
	if got := shown("VP"); got != "1" {
		t.Errorf("control: with no stored row copied into events.project_visibility_ranked, legion_reader reads %s issues of VP, want 1 (the leak the copy closes)", got)
	}
	if got := shown("PB"); got != "0" {
		t.Errorf("control: with no stored row copied, legion_reader reads %s issues of PB, want 0", got)
	}
	t.Run("TreeFacts", func(t *testing.T) { checkTreeFacts(t, store) })
}
