package delivery

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowChecksRoute is one route that records the window's checks of #7 at h1: prepare sets up
// what the route reads, on the test's goroutine, and answers the write, which may run on another.
type windowChecksRoute struct {
	name    string
	prepare func(t *testing.T, pool *store.Pool, event cievents.Head, legacy cirecord.State) func(context.Context, *store.Pool) error
}

func windowChecksRoutes() []windowChecksRoute {
	readChecks := func(ctx context.Context, r *WindowReconcile) error {
		_, err := r.readChecks(ctx, windowRepo{"acme/widgets", "acme", "widgets"}, 7, "h1", &windowPassCost{})
		return err
	}
	return []windowChecksRoute{
		{"the CI intake's record", func(t *testing.T, pool *store.Pool, event cievents.Head, _ cirecord.State) func(context.Context, *store.Pool) error {
			cieventstest.ServeForTest(t, pool)
			ci := &windowTestCI{}
			ci.set(event, true, nil)
			return func(ctx context.Context, pool *store.Pool) error {
				return (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(ctx, pool, ci, "acme/widgets", "h1")
			}
		}},
		{"the reconcile's read of the event record", func(t *testing.T, pool *store.Pool, event cievents.Head, _ cirecord.State) func(context.Context, *store.Pool) error {
			cieventstest.ServeForTest(t, pool)
			ci := &windowTestCI{}
			ci.set(event, true, nil)
			return func(ctx context.Context, pool *store.Pool) error {
				return readChecks(ctx, &WindowReconcile{pool: pool, ci: ci, clock: clocktest.New(windowTestStart)})
			}
		}},
		{"the reconcile's read of the legacy record", func(_ *testing.T, _ *store.Pool, _ cievents.Head, legacy cirecord.State) func(context.Context, *store.Pool) error {
			return func(ctx context.Context, pool *store.Pool) error {
				return readChecks(ctx, (&WindowReconcile{pool: pool, clock: clocktest.New(windowTestStart)}).
					WithLegacyCI(windowLegacyRead(func() (cirecord.State, bool, error) { return legacy, true, nil })))
			}
		}},
	}
}

// windowNewerChecksRecords answers the event and the legacy record of h1: each holds ci-ok run 1
// of App 15368 passing, the run seedWindowObservation's head checks show, or, for newerRun, a
// failing ci-ok run 100 of that App.
func windowNewerChecksRecords(t *testing.T, newerRun bool) (cievents.Head, cirecord.State) {
	t.Helper()
	event, run, conclusion := windowGreenRecord, 1, "success"
	if newerRun {
		event = cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1,
			Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure, StartedAt: windowRunStart}}}
		run, conclusion = 100, "failure"
	}
	return event, legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": run, "url": "", "status": "completed",
			"conclusion": conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
	})
}

// readinessOfSeven answers whether #7's stored readiness observation holds head checks, and when
// it was last invalidated (the epoch where never).
func readinessOfSeven(t *testing.T, ctx context.Context, pool *store.Pool) (checks bool, invalidated time.Time) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select coalesce(jsonb_typeof(github_readiness->'head_checks'), 'null') <> 'null',
		coalesce(github_readiness_invalidated_at, 'epoch')
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&checks, &invalidated); err != nil {
		t.Fatal(err)
	}
	return checks, invalidated
}

// checksRowsOfSeven counts the window's checks rows of #7 at h1, in both tables.
func checksRowsOfSeven(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from (
		select settlement from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'
		union all
		select settlement from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1') c`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestEveryRouteOfANewerChecksRecordDropsTheReadinessHeadChecks stores a GitHub readiness
// observation whose head checks show ci-ok run 1 of App 15368 passing at h1. A record of h1 that
// holds a newer ci-ok run of that App drops those head checks and marks the observation
// invalidated, as a checks delivery does (invalidateWindowReadiness), whichever route records it:
// the CI intake (CIWindow.RecordHead) or the reconcile's own read of the event or the legacy
// record (readChecks). A record of the same run leaves both in place.
func TestEveryRouteOfANewerChecksRecordDropsTheReadinessHeadChecks(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		for _, row := range []struct {
			name     string
			newerRun bool
		}{
			{"the run the observation shows", false},
			{"a newer run", true},
		} {
			t.Run(route.name+" of "+row.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedApprovedSeven(t, ctx, pool, "h1")
				checks, before := readinessOfSeven(t, ctx, pool)
				if !checks {
					t.Fatal("control: the seeded observation holds no head checks")
				}
				event, legacy := windowNewerChecksRecords(t, row.newerRun)
				if err := route.prepare(t, pool, event, legacy)(ctx, pool); err != nil {
					t.Fatalf("%s: %v", route.name, err)
				}
				if runs := checksRowsOfSeven(t, ctx, pool); runs != 1 {
					t.Fatalf("control: %s left %d checks rows of #7 at h1, want 1", route.name, runs)
				}
				checks, after := readinessOfSeven(t, ctx, pool)
				if dropped := !checks; dropped != row.newerRun {
					t.Errorf("%s of %s left the observation's head checks readable=%t, want %t", route.name, row.name, checks, !row.newerRun)
				}
				if marked := after.After(before); marked != row.newerRun {
					t.Errorf("%s of %s moved the observation's invalidation from %s to %s; want it moved=%t",
						route.name, row.name, before, after, row.newerRun)
				}
			})
		}
	}
}

// TestAChecksWriterWaitsForTheCensusStoringTheFirstReadinessObservation: a readiness census is
// storing #7's first observation, whose head checks show ci-ok run 1 at h1, and has not committed
// (storeReadinessSubject). Where #7 had no facts row, the census has inserted it; where the row
// names an older head h0, which the window read before, the census has locked and updated it. A
// route that records a newer run of h1 then waits for that census instead of finding no
// observation to drop, and drops the observation's head checks once the census commits. Fails when
// the route commits before the census, which then keeps the head checks the newer run makes stale.
func TestAChecksWriterWaitsForTheCensusStoringTheFirstReadinessObservation(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		for _, row := range []struct {
			name  string
			older bool
		}{
			{"with no facts row", false},
			{"with a facts row of an older head", true},
		} {
			t.Run(route.name+" "+row.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
					t.Fatal(err)
				}
				if row.older {
					if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 7, 'h0')`); err != nil {
						t.Fatal(err)
					}
				}
				want := 0
				if row.older {
					want = 1
				}
				var facts int
				if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
					where repo = 'acme/widgets' and number = 7 and github_readiness is null`).Scan(&facts); err != nil || facts != want {
					t.Fatalf("control: #7 has %d facts rows with no observation before the census, want %d: %v", facts, want, err)
				}
				event, legacy := windowNewerChecksRecords(t, true)
				write := route.prepare(t, pool, event, legacy)
				census, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer rollbackOnItsOwnContext(ctx, census)
				stored := `insert into pull_request_window_facts (repo, number, head_sha, github_readiness) values ('acme/widgets', 7, 'h1', $1)`
				if row.older {
					stored = `update pull_request_window_facts set github_readiness = $1 where repo = 'acme/widgets' and number = 7`
				}
				if _, err := census.Exec(ctx, stored, windowObservationOf(t, "h1")); err != nil {
					t.Fatal(err)
				}
				one, pid := windowChecksConnection(t, pool, nil)
				done := make(chan struct{})
				var writeErr error
				go func() {
					defer close(done)
					writeErr = write(ctx, one)
				}()
				state := waitForWindowChecksBackend(t, pool, pid, census.Conn().PgConn().PID(), done, nil)
				if err := census.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the route's write", done)
				if writeErr != nil {
					t.Fatalf("%s: %v", route.name, writeErr)
				}
				if runs := checksRowsOfSeven(t, ctx, pool); runs != 1 {
					t.Fatalf("control: %s left %d checks rows of #7 at h1, want 1", route.name, runs)
				}
				if checks, invalidated := readinessOfSeven(t, ctx, pool); checks || invalidated.Equal(time.Unix(0, 0)) {
					t.Errorf("%s of a newer run, which ended before the census committed (%t), left the census's head checks readable=%t, invalidated at %s; want them dropped",
						route.name, state.Finished, checks, invalidated)
				}
			})
		}
	}
}

// TestAChecksRoutesNewFactsRowClaimsNoFact: #7 is open at h1 and has no facts row. A route that
// records the window's checks of h1 then inserts the row to hold it, and that row claims nothing
// a read of #7 did not answer: it holds the state fact unread, as a pull request with no row reads,
// and its updated_at is older than any read, so a read of #7 that began before the route still
// writes its facts (writePull's updated_at < started). Fails when the row reads as answered (no
// unread state) or as newer than a read that began before it.
func TestAChecksRoutesNewFactsRowClaimsNoFact(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
				t.Fatal(err)
			}
			event, legacy := windowNewerChecksRecords(t, false)
			write := route.prepare(t, pool, event, legacy)
			var started time.Time
			if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
				t.Fatal(err)
			}
			if err := write(ctx, pool); err != nil {
				t.Fatalf("%s: %v", route.name, err)
			}
			if runs := checksRowsOfSeven(t, ctx, pool); runs != 1 {
				t.Fatalf("control: %s left %d checks rows of #7 at h1, want 1", route.name, runs)
			}
			var unread []string
			var older bool
			if err := pool.QueryRow(ctx, `select unread, updated_at < $1 from pull_request_window_facts
				where repo = 'acme/widgets' and number = 7`, started).Scan(&unread, &older); err != nil {
				t.Fatalf("control: %s left no facts row of #7: %v", route.name, err)
			}
			if !slices.Contains(unread, mergewindow.UnreadState) || !older {
				t.Errorf("%s left #7's new facts row with unread %v, updated before a read that began before the route: %t; want %q unread and older",
					route.name, unread, older, mergewindow.UnreadState)
			}
		})
	}
}

// TestAChecksWriteWhoseReadinessCheckFailsCommitsNothing: the drop of #7's stale readiness head
// checks fails (a trigger refuses it). The route that records a newer run of h1 then answers the
// error and commits no checks row, so no record newer than the observation's head checks is
// stored while those head checks stay. Fails when the route commits its checks row without the
// drop.
func TestAChecksWriteWhoseReadinessCheckFailsCommitsNothing(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			if _, err := pool.Exec(ctx, `
				create function refuse_readiness_invalidation() returns trigger language plpgsql as $$
				begin
					raise exception 'the test refuses the readiness invalidation';
				end;
				$$;
				create trigger refuse_readiness_invalidation before update on pull_request_window_facts
					for each row when (new.github_readiness_invalidated_at is distinct from old.github_readiness_invalidated_at)
					execute function refuse_readiness_invalidation();`); err != nil {
				t.Fatal(err)
			}
			event, legacy := windowNewerChecksRecords(t, true)
			err := route.prepare(t, pool, event, legacy)(ctx, pool)
			if err == nil || !strings.Contains(err.Error(), "the test refuses the readiness invalidation") {
				t.Fatalf("control: %s of a newer run answered %v, want the refusal of its readiness invalidation", route.name, err)
			}
			if runs := checksRowsOfSeven(t, ctx, pool); runs != 0 {
				t.Errorf("%s committed %d checks rows of #7 at h1 though the drop of the stale readiness head checks failed; want none", route.name, runs)
			}
			if checks, _ := readinessOfSeven(t, ctx, pool); !checks {
				t.Errorf("control: the refused invalidation dropped the observation's head checks")
			}
		})
	}
}

// TestANewerRequiredStatusInAChecksRecordDropsTheReadinessHeadChecks: deploy, a required context
// that no rule pins to an App, is a commit status. #7's readiness observation shows deploy passing
// as GitHub created it at 09:04. A record of h1 whose deploy status GitHub created later drops the
// observation's head checks, whichever route records it; a record of the status the observation
// shows leaves them in place.
func TestANewerRequiredStatusInAChecksRecordDropsTheReadinessHeadChecks(t *testing.T) {
	t.Parallel()
	shown := time.Date(2026, 12, 20, 9, 4, 0, 0, time.UTC)
	for _, route := range windowChecksRoutes() {
		for _, row := range []struct {
			name  string
			at    time.Time
			state cievidence.StatusState
			drops bool
		}{
			{"the status the observation shows", shown, cievidence.StateSuccess, false},
			{"a later status", shown.Add(2 * time.Minute), cievidence.StateFailure, true},
		} {
			t.Run(route.name+" of "+row.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedApprovedSeven(t, ctx, pool, "h1")
				observation := windowObservationValue("h1")
				observation.Rules.Required = append(observation.Rules.Required, "deploy")
				observation.HeadChecks.Contexts = append(observation.HeadChecks.Contexts,
					mergewindow.GitHubCheckEvidence{Name: "deploy", State: "SUCCESS", At: shown})
				if _, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = $1
					where repo = 'acme/widgets' and number = 7`, observation); err != nil {
					t.Fatal(err)
				}
				event, legacy := windowNewerChecksRecords(t, false)
				event.Statuses = []cievidence.Status{{ID: 1, Context: "deploy", State: row.state, CreatedAt: row.at}}
				legacy = legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
					delete(wire, "checks_by_app")
					wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 1, "url": "", "status": "completed",
						"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
					wire["statuses"] = map[string]any{"deploy": map[string]any{"context": "deploy", "state": string(row.state),
						"created_at": row.at.Format(time.RFC3339), "url": "", "description": ""}}
				})
				_, before := readinessOfSeven(t, ctx, pool)
				if err := route.prepare(t, pool, event, legacy)(ctx, pool); err != nil {
					t.Fatalf("%s: %v", route.name, err)
				}
				checks, after := readinessOfSeven(t, ctx, pool)
				if checks == row.drops || after.After(before) != row.drops {
					t.Errorf("%s of %s left the observation's head checks readable=%t (invalidated %s, before %s); want them dropped=%t",
						route.name, row.name, checks, after, before, row.drops)
				}
			})
		}
	}
}

// TestReadinessChecksCompareStatusesOfBothRecordsAndTiesOfOne: deploy is a required commit
// status that no rule pins to an App, and #7's readiness head checks show it passing as GitHub
// created it at 09:04. Each record keeps the time GitHub created a status, so a deploy status that
// either record holds and that GitHub created after 09:04 makes the head checks behind until a
// read of GitHub shows it. A deploy status of 09:04 in another state makes them behind only in
// the record that decides a second: the event view where the check reads a current one (Dispatch's
// CI lane serves, and ci_window_evidence_current holds), else the legacy record. The event store
// orders statuses of one second by GitHub's id; the legacy record can keep an older state of the
// same second. A status with no time counts only in the record that decides.
func TestReadinessChecksCompareStatusesOfBothRecordsAndTiesOfOne(t *testing.T) {
	t.Parallel()
	shown := time.Date(2026, 12, 20, 9, 4, 0, 0, time.UTC)
	rules := &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"deploy"}, Checks: mergewindow.BranchRules{Read: true}}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "h1", Contexts: []mergewindow.GitHubCheckEvidence{{Name: "deploy", State: "SUCCESS", At: shown}}}
	type status struct {
		state string
		at    time.Time
	}
	const current, stale = true, false
	for _, row := range []struct {
		name          string
		legacy, event status
		viewCurrent   bool
		notBehind     bool
	}{
		{"a legacy success and an event success both at 09:04", status{"success", shown}, status{"success", shown}, current, true},
		{"a legacy failure and an event success both at 09:04", status{"failure", shown}, status{"success", shown}, current, true},
		{"a legacy success and an event failure both at 09:04", status{"success", shown}, status{"failure", shown}, current, false},
		{"a newer legacy failure and an event success at 09:04", status{"failure", shown.Add(time.Minute)}, status{"success", shown}, current, false},
		{"a legacy success at 09:04 and a newer event failure", status{"success", shown}, status{"failure", shown.Add(time.Minute)}, current, false},
		{"a legacy success at 09:04 and an older event failure", status{"success", shown}, status{"failure", shown.Add(-time.Minute)}, current, true},
		{"a legacy failure at 09:04 and no event view", status{"failure", shown}, status{}, stale, false},
		{"a newer legacy failure and no event view", status{"failure", shown.Add(time.Minute)}, status{}, stale, false},
		{"a legacy success at 09:04 and no event view", status{"success", shown}, status{}, stale, true},
		{"a legacy failure and a stale event success both at 09:04", status{"failure", shown}, status{"success", shown}, stale, false},
		{"a legacy success and a stale event failure both at 09:04", status{"success", shown}, status{"failure", shown}, stale, true},
		{"a legacy success at 09:04 and a newer stale event failure", status{"success", shown}, status{"failure", shown.Add(time.Minute)}, stale, false},
		{"a legacy failure with no time and an event success at 09:04", status{"failure", time.Time{}}, status{"success", shown}, current, true},
		{"a legacy failure with no time and no event view", status{"failure", time.Time{}}, status{}, stale, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			created := row.legacy.at.Format(time.RFC3339)
			if row.legacy.at.IsZero() {
				created = ""
			}
			settlement, err := json.Marshal(windowSettlement{Summary: cistore.Summary{Statuses: []cistore.StatusRef{
				{Context: "deploy", State: row.legacy.state, CreatedAt: created}}}})
			if err != nil {
				t.Fatal(err)
			}
			var view []byte
			if row.event.state != "" {
				if view, err = json.Marshal(cievents.WindowChecks{Statuses: []cievents.WindowStatus{
					{Context: "deploy", State: row.event.state, CreatedAt: row.event.at}}}); err != nil {
					t.Fatal(err)
				}
			}
			records := windowCheckRecords{settlement: settlement, view: view, viewCurrent: row.viewCurrent}
			if got := readinessChecksNotBehind(checks, rules, records); got != row.notBehind {
				t.Errorf("head checks showing deploy SUCCESS at 09:04 beside %s: not behind = %t, want %t", row.name, got, row.notBehind)
			}
		})
	}
}

// TestReadinessChecksOrderStatusesOfOneSecondByGitHubsID: #7's readiness head checks show deploy
// passing as GitHub created it at 09:04. Where every deploy status of 09:04 that the two records
// hold carries an id, a legacy status that a status of that second outranks by id counts for
// nothing, whether or not the event view is current. An event status counts whatever its id: the
// event store gives a status that a repair read without an id the id of the status it held before
// (cievents' TestAStatusMarkerIsAnIncompleteReadOfItsContext keeps that id), so the view's id can
// be lower than GitHub's id of a newer status. Where one of them has no id, the second is decided as before
// (see TestReadinessChecksCompareStatusesOfBothRecordsAndTiesOfOne).
func TestReadinessChecksOrderStatusesOfOneSecondByGitHubsID(t *testing.T) {
	t.Parallel()
	shown := time.Date(2026, 12, 20, 9, 4, 0, 0, time.UTC)
	rules := &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"deploy"}, Checks: mergewindow.BranchRules{Read: true}}
	checks := &mergewindow.GitHubReadinessChecks{Commit: "h1", Contexts: []mergewindow.GitHubCheckEvidence{{Name: "deploy", State: "SUCCESS", At: shown}}}
	type status struct {
		context, state string
		id             int64
	}
	const current, stale = true, false
	for _, row := range []struct {
		name          string
		legacy, event status
		viewCurrent   bool
		notBehind     bool
	}{
		{"an event failure newer by id than a legacy success, in a stale view", status{"deploy", "success", 1}, status{"deploy", "failure", 2}, stale, false},
		{"a legacy failure beside a current view with no deploy status", status{"deploy", "failure", 1}, status{"lint", "success", 2}, current, false},
		{"a legacy failure older by id than an event success, in a stale view", status{"deploy", "failure", 1}, status{"deploy", "success", 2}, stale, true},
		{"a legacy failure newer by id than an event success, in a current view", status{"deploy", "failure", 2}, status{"deploy", "success", 1}, current, false},
		{"a legacy success newer by id than an event failure, in a current view", status{"deploy", "success", 2}, status{"deploy", "failure", 1}, current, false},
		{"a legacy success newer by id than an event failure, in a stale view", status{"deploy", "success", 2}, status{"deploy", "failure", 1}, stale, false},
		{"a legacy success older by id than an event success, in a stale view", status{"deploy", "success", 1}, status{"deploy", "success", 2}, stale, true},
		{"a legacy failure with an id beside an event success with none, in a current view", status{"deploy", "failure", 2}, status{"deploy", "success", 0}, current, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			legacyID := ""
			if row.legacy.id != 0 {
				legacyID = strconv.FormatInt(row.legacy.id, 10)
			}
			settlement, err := json.Marshal(windowSettlement{Summary: cistore.Summary{Statuses: []cistore.StatusRef{
				{ID: legacyID, Context: row.legacy.context, State: row.legacy.state, CreatedAt: shown.Format(time.RFC3339)}}}})
			if err != nil {
				t.Fatal(err)
			}
			view, err := json.Marshal(cievents.WindowChecks{Statuses: []cievents.WindowStatus{
				{ID: row.event.id, Context: row.event.context, State: row.event.state, CreatedAt: shown}}})
			if err != nil {
				t.Fatal(err)
			}
			records := windowCheckRecords{settlement: settlement, view: view, viewCurrent: row.viewCurrent}
			if got := readinessChecksNotBehind(checks, rules, records); got != row.notBehind {
				t.Errorf("head checks showing deploy SUCCESS at 09:04 beside %s: not behind = %t, want %t", row.name, got, row.notBehind)
			}
		})
	}
}

// TestTheLegacyRecordKeepsTheNewestStatusOfASecondByGitHubsID: the window's legacy record merges
// each delivered deploy status into the one it holds (reduceWindowChecks). Of two statuses of 09:04
// that both keep GitHub's id, it keeps the one with the higher id as a number (10 above 9), in
// either order of arrival, from a delivery of the same generation (statuses alone) or of a newer
// one (a whole settlement), and a status of the same second with a higher id is news. Without an
// id, a delivery of the same generation keeps the held status of that second, and a newer
// generation replaces it.
func TestTheLegacyRecordKeepsTheNewestStatusOfASecondByGitHubsID(t *testing.T) {
	t.Parallel()
	const at = "2026-12-20T09:04:00Z"
	nine := cistore.StatusRef{ID: "9", Context: "deploy", State: "failure", CreatedAt: at}
	ten := cistore.StatusRef{ID: "10", Context: "deploy", State: "success", CreatedAt: at}
	failure := cistore.StatusRef{Context: "deploy", State: "failure", CreatedAt: at}
	success := cistore.StatusRef{Context: "deploy", State: "success", CreatedAt: at}
	for _, row := range []struct {
		name           string
		held, incoming cistore.StatusRef
		newer          bool
		kept           string
		news           bool
	}{
		{"a newer status by id at the same generation", nine, ten, false, "success", true},
		{"an older status by id at the same generation", ten, nine, false, "success", false},
		{"a newer status by id at a newer generation", nine, ten, true, "success", true},
		{"an older status by id at a newer generation", ten, nine, true, "success", false},
		{"a status with no id at the same generation", failure, success, false, "failure", false},
		{"a status with no id at a newer generation", failure, success, true, "success", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := windowSettlement{Summary: cistore.Summary{Kind: "checks", Generation: 5, Statuses: []cistore.StatusRef{row.held}}}
			in := cistore.Summary{Kind: "checks", Generation: 5, Statuses: []cistore.StatusRef{row.incoming}}
			if row.newer {
				in.Generation = 6
			}
			merged := reduceWindowChecks(&held, in)
			if len(merged.Statuses) != 1 || merged.Statuses[0].State != row.kept {
				t.Errorf("%s: the record keeps %+v, want deploy %s", row.name, merged.Statuses, row.kept)
			}
			if news := windowStatusNews(held.Statuses, in.Statuses); news != row.news {
				t.Errorf("%s: news = %t, want %t", row.name, news, row.news)
			}
		})
	}
}

// TestAListenerChecksWriteJudgesASecondByTheLegacyRecordBesideAStaleEventView: Dispatch's CI lane
// serves, #7's readiness head checks show deploy passing as GitHub created it at 09:04, and the CI
// intake stores an event view of h1 that shows the same. The listener's checks delivery then
// records a legacy record of h1 that holds deploy at 09:04 too. Where the event view is current,
// it decides that second and the head checks stay. Where the view is no longer current (a newer
// evidence generation of h1), the window reads no checks from it, so the legacy record decides
// the second: its failure drops the head checks, and its success leaves them.
func TestAListenerChecksWriteJudgesASecondByTheLegacyRecordBesideAStaleEventView(t *testing.T) {
	t.Parallel()
	shown := time.Date(2026, 12, 20, 9, 4, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		stale  bool
		legacy string
		drops  bool
	}{
		{"a legacy failure beside a current event view", false, "failure", false},
		{"a legacy failure beside a stale event view", true, "failure", true},
		{"a legacy success beside a stale event view", true, "success", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			observation := windowObservationValue("h1")
			observation.Rules.Required = append(observation.Rules.Required, "deploy")
			observation.HeadChecks.Contexts = append(observation.HeadChecks.Contexts,
				mergewindow.GitHubCheckEvidence{Name: "deploy", State: "SUCCESS", At: shown})
			if _, err := pool.Exec(ctx, `update pull_request_window_facts set github_readiness = $1
				where repo = 'acme/widgets' and number = 7`, observation); err != nil {
				t.Fatal(err)
			}
			cieventstest.ServeForTest(t, pool)
			event, _ := windowNewerChecksRecords(t, false)
			event.Statuses = []cievidence.Status{{ID: 1, Context: "deploy", State: cievidence.StateSuccess, CreatedAt: shown}}
			ci := &windowTestCI{}
			ci.set(event, true, nil)
			if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(ctx, pool, ci, "acme/widgets", "h1"); err != nil {
				t.Fatalf("the CI intake's record: %v", err)
			}
			if checks, _ := readinessOfSeven(t, ctx, pool); !checks {
				t.Fatal("control: the event view of the status the observation shows dropped its head checks")
			}
			if row.stale {
				if _, err := pool.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation) values ('acme/widgets', 'h1', 1000)
					on conflict (repo, head_sha) do update set generation = excluded.generation`); err != nil {
					t.Fatal(err)
				}
			}
			var viewCurrent bool
			if err := pool.QueryRow(ctx, `select ci_window_evidence_current(repo, head_sha, settlement) from pull_request_event_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = 'h1' and not unread`).Scan(&viewCurrent); err != nil {
				t.Fatalf("control: read the event view of h1: %v", err)
			}
			if viewCurrent == row.stale {
				t.Fatalf("control: the event view of h1 is current = %t, want %t", viewCurrent, !row.stale)
			}
			statuses, err := json.Marshal([]cistore.StatusRef{{Context: "deploy", State: row.legacy, CreatedAt: shown.Format(time.RFC3339)}})
			if err != nil {
				t.Fatal(err)
			}
			source := windowSource{repo: "acme/widgets", p: map[string]string{"kind": "checks", "repo": "acme/widgets", "number": "7", "sha": "h1"},
				fields: map[string]json.RawMessage{"generation": json.RawMessage(`1`), "statuses": statuses}}
			_, before := readinessOfSeven(t, ctx, pool)
			if err := applyWindowSource(ctx, pool, nil, slog.Default(), source, nil); err != nil {
				t.Fatalf("the listener's checks delivery: %v", err)
			}
			var legacyRows int
			if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = 'h1' and not unread`).Scan(&legacyRows); err != nil || legacyRows != 1 {
				t.Fatalf("control: the listener's delivery left %d legacy checks rows of h1 (%v), want 1", legacyRows, err)
			}
			checks, after := readinessOfSeven(t, ctx, pool)
			if checks == row.drops || after.After(before) != row.drops {
				t.Errorf("%s left the observation's head checks readable=%t (invalidated %s, before %s); want them dropped=%t",
					row.name, checks, after, before, row.drops)
			}
		})
	}
}

// TestACensusWaitsForAChecksWriterOfANewHead: #7's facts row names h0, an older head that the
// window read, and holds no readiness observation. A route records a newer ci-ok run of h1 and is
// held at its commit (a deferred trigger waits for a lock the test holds). Then a readiness census
// of h1 stores an observation whose head checks show ci-ok run 1, as storeReadinessSubject does: it
// reads the versions of h1's checks rows, locks the facts row, and writes only where those versions
// are unchanged. The census then waits for the route, finds the newer checks, and stores nothing.
// Fails when the route leaves the facts row unlocked: the census then stores its observation before
// the route commits, and the route's readiness check, which ran before that, cannot drop it.
func TestACensusWaitsForAChecksWriterOfANewHead(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 7, 'h0')`); err != nil {
				t.Fatal(err)
			}
			event, legacy := windowNewerChecksRecords(t, true)
			write := route.prepare(t, pool, event, legacy)
			observation := windowObservationOf(t, "h1")
			gate, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gate.Release)
			gatePID := gate.Conn().PgConn().PID()
			if _, err := gate.Exec(ctx, `select pg_advisory_lock(7107)`); err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(func() {
				if _, err := gate.Exec(context.Background(), `select pg_advisory_unlock(7107)`); err != nil {
					t.Error(err)
				}
			})
			t.Cleanup(release)
			if _, err := pool.Exec(ctx, `
				create function hold_checks_commit() returns trigger language plpgsql as $$
				begin
					perform pg_advisory_xact_lock(7107);
					return null;
				end;
				$$;
				create constraint trigger hold_checks_commit after insert or update on pull_request_window_checks
					deferrable initially deferred for each row when (not new.unread) execute function hold_checks_commit();
				create constraint trigger hold_checks_commit after insert or update on pull_request_event_window_checks
					deferrable initially deferred for each row when (not new.unread) execute function hold_checks_commit();`); err != nil {
				t.Fatal(err)
			}
			one, routePID := windowChecksConnection(t, pool, nil)
			routeDone := make(chan struct{})
			var writeErr error
			go func() {
				defer close(routeDone)
				writeErr = write(ctx, one)
			}()
			if state := waitForWindowChecksBackend(t, pool, routePID, gatePID, routeDone, nil); state.Finished {
				t.Fatalf("control: %s ended without waiting at its commit: %v", route.name, writeErr)
			}
			census, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOnItsOwnContext(ctx, census)
			censusPID := census.Conn().PgConn().PID()
			var legacyVersion, viewVersion *int64
			if err := census.QueryRow(ctx, `select
				(select version from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'),
				(select version from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1')`).
				Scan(&legacyVersion, &viewVersion); err != nil {
				t.Fatal(err)
			}
			censusDone := make(chan struct{})
			var stored int64
			var censusErr error
			go func() {
				defer close(censusDone)
				if _, censusErr = census.Exec(ctx, `select from pull_request_window_facts where repo = 'acme/widgets' and number = 7 for update`); censusErr != nil {
					return
				}
				tag, err := census.Exec(ctx, `update pull_request_window_facts set github_readiness = $1
					where repo = 'acme/widgets' and number = 7
					and (select version from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1') is not distinct from $2
					and (select version from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1') is not distinct from $3`,
					observation, legacyVersion, viewVersion)
				if censusErr = err; err == nil {
					stored, censusErr = tag.RowsAffected(), census.Commit(ctx)
				}
			}()
			censusState := waitForWindowChecksBackend(t, pool, censusPID, routePID, censusDone, nil)
			release()
			testwait.Receive(t, "the route's write", routeDone)
			testwait.Receive(t, "the census", censusDone)
			if writeErr != nil {
				t.Fatalf("%s: %v", route.name, writeErr)
			}
			if censusErr != nil {
				t.Fatalf("census: %v", censusErr)
			}
			if runs := checksRowsOfSeven(t, ctx, pool); runs != 1 {
				t.Fatalf("control: %s left %d checks rows of #7 at h1, want 1", route.name, runs)
			}
			if checks, _ := readinessOfSeven(t, ctx, pool); checks {
				t.Errorf("%s, held at its commit while a census of h1 stored an observation (the census waited for it: %t, stored %d rows), left the census's stale head checks readable; want none",
					route.name, !censusState.Finished, stored)
			}
		})
	}
}

// TestTheReadinessCensusNewFactsRowClaimsNoFact: #7 is open and has no facts row when the
// readiness census reads it. The census inserts the row to store its observation, and that row
// claims no fact that a read of #7 did not answer: it holds the state fact unread, as a pull
// request with no row reads, and its updated_at is older than any read, so a read of #7 that began
// before the census still writes its facts (writePull). Fails when the row reads as answered or as
// newer than such a read.
func TestTheReadinessCensusNewFactsRowClaimsNoFact(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.mu.Lock()
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	var started time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	_ = r.sweepGitHubReadiness(t.Context())
	var unread []string
	var older, observed bool
	if err := r.pool.QueryRow(t.Context(), `select unread, updated_at < $1, github_readiness is not null from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`, started).Scan(&unread, &older, &observed); err != nil || !observed {
		t.Fatalf("control: the census stored no observation of #7 (observed %t): %v", observed, err)
	}
	if !slices.Contains(unread, mergewindow.UnreadState) || !older {
		t.Errorf("the census left #7's new facts row with unread %v, updated before a read that began before the census: %t; want %q unread and older",
			unread, older, mergewindow.UnreadState)
	}
}

// windowObservationValue is seedWindowObservation's observation of #7 at head.
func windowObservationValue(head string) mergewindow.GitHubReadiness {
	return mergewindow.GitHubReadiness{
		Head: head, BaseRef: "main", Base: "base", Review: "APPROVED", Conflict: "MERGEABLE",
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}}}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: head, Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "ci-ok", App: 15368, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"},
		}},
		MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "merge-" + head},
	}
}

func windowObservationOf(t *testing.T, head string) []byte {
	t.Helper()
	raw, err := json.Marshal(windowObservationValue(head))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
