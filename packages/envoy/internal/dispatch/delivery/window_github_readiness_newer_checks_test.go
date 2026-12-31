package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock/clocktest"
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

// TestAChecksWriterWaitsForTheCensusStoringTheFirstReadinessObservation: #7 has no facts row yet.
// A readiness census has inserted the row with its first observation, whose head checks show ci-ok
// run 1, and has not committed (storeReadinessSubject). A route that records a newer run of h1 then
// waits for that census instead of finding no observation to drop, and drops the observation's
// head checks once the census commits. Fails when the route commits before the census, which then
// keeps the head checks the newer run makes stale.
func TestAChecksWriterWaitsForTheCensusStoringTheFirstReadinessObservation(t *testing.T) {
	t.Parallel()
	for _, route := range windowChecksRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "h1", HeadRef: "feature", BaseRef: "main", State: "open"}); err != nil {
				t.Fatal(err)
			}
			var facts int
			if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&facts); err != nil || facts != 0 {
				t.Fatalf("control: #7 has %d facts rows before the census, want none: %v", facts, err)
			}
			event, legacy := windowNewerChecksRecords(t, true)
			write := route.prepare(t, pool, event, legacy)
			census, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOnItsOwnContext(ctx, census)
			if _, err := census.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ('acme/widgets', 7, 'h1', $1)`, windowObservationOf(t, "h1")); err != nil {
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
			if err := route.prepare(t, pool, event, legacy)(ctx, pool); err == nil {
				t.Fatalf("control: %s of a newer run answered no error, though its readiness invalidation is refused", route.name)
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
