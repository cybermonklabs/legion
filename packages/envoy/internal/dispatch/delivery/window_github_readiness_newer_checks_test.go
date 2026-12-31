package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestEveryRouteOfANewerChecksRecordDropsTheReadinessHeadChecks stores a GitHub readiness
// observation whose head checks show ci-ok run 1 of App 15368 passing at h1. A record of h1 that
// holds a newer ci-ok run of that App drops those head checks and marks the observation
// invalidated, as a checks delivery does (invalidateWindowReadiness), whichever route records it:
// the CI intake (CIWindow.RecordHead) or the reconcile's own read of the event or the legacy
// record (readChecks). A record of the same run leaves both in place.
func TestEveryRouteOfANewerChecksRecordDropsTheReadinessHeadChecks(t *testing.T) {
	t.Parallel()
	newer := cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1,
		Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure, StartedAt: windowRunStart}}}
	event := func(newerRun bool) cievents.Head {
		if newerRun {
			return newer
		}
		return windowGreenRecord
	}
	legacy := func(t *testing.T, newerRun bool) cirecord.State {
		t.Helper()
		run, conclusion := 1, "success"
		if newerRun {
			run, conclusion = 100, "failure"
		}
		return legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": run, "url": "", "status": "completed",
				"conclusion": conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
		})
	}
	readChecks := func(t *testing.T, ctx context.Context, r *WindowReconcile) {
		t.Helper()
		if _, err := r.readChecks(ctx, windowRepo{"acme/widgets", "acme", "widgets"}, 7, "h1", &windowPassCost{}); err != nil {
			t.Fatalf("the reconcile's read of the checks of #7 at h1: %v", err)
		}
	}
	for _, route := range []struct {
		name   string
		record func(t *testing.T, ctx context.Context, pool *store.Pool, newerRun bool)
	}{
		{"the CI intake's record", func(t *testing.T, ctx context.Context, pool *store.Pool, newerRun bool) {
			recordWindowApps(t, ctx, pool, "h1", event(newerRun))
		}},
		{"the reconcile's read of the event record", func(t *testing.T, ctx context.Context, pool *store.Pool, newerRun bool) {
			cieventstest.ServeForTest(t, pool)
			ci := &windowTestCI{}
			ci.set(event(newerRun), true, nil)
			readChecks(t, ctx, &WindowReconcile{pool: pool, ci: ci, clock: clocktest.New(windowTestStart)})
		}},
		{"the reconcile's read of the legacy record", func(t *testing.T, ctx context.Context, pool *store.Pool, newerRun bool) {
			state := legacy(t, newerRun)
			r := (&WindowReconcile{pool: pool, clock: clocktest.New(windowTestStart)}).
				WithLegacyCI(windowLegacyRead(func() (cirecord.State, bool, error) { return state, true, nil }))
			readChecks(t, ctx, r)
		}},
	} {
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
				read := func() (checks bool, invalidated time.Time) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select coalesce(jsonb_typeof(github_readiness->'head_checks'), 'null') <> 'null',
						coalesce(github_readiness_invalidated_at, 'epoch')
						from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&checks, &invalidated); err != nil {
						t.Fatal(err)
					}
					return checks, invalidated
				}
				checks, before := read()
				if !checks {
					t.Fatal("control: the seeded observation holds no head checks")
				}
				route.record(t, ctx, pool, row.newerRun)
				var runs int
				if err := pool.QueryRow(ctx, `select count(*) from (
					select settlement from pull_request_event_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1'
					union all
					select settlement from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'h1') c`).Scan(&runs); err != nil || runs != 1 {
					t.Fatalf("control: %s left %d checks rows of #7 at h1, want 1: %v", route.name, runs, err)
				}
				checks, after := read()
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
