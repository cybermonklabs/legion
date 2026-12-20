package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowAppsRecord is the listener's CI record of acme/widgets#7 at sha as this release writes it,
// in the bucket's JSON: ci-ok's newest run, 200, is App 5341240's and failed, and GitHub Actions'
// run of ci-ok, 100, which passed, is kept beside it as the newest run of ci-ok by App 15368
// (checks_by_app). edit, where given, changes the record's JSON first.
func windowAppsRecord(t *testing.T, sha string, edit func(map[string]any)) cistore.State {
	t.Helper()
	wire := map[string]any{
		"owner": "acme", "repo": "widgets", "number": "7", "sha": sha, "generation": 2,
		"checks": map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "completed",
			"conclusion": "failure", "observed_at": "2026-12-20T09:05:00Z", "app_id": "5341240"}},
		"checks_by_app": map[string]any{"ci-ok": map[string]any{"15368": map[string]any{"check_run_id": 100, "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z"}}},
	}
	if edit != nil {
		edit(wire)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var st cistore.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return st
}

// windowAppsCheckRuns is #7's check runs at head as ReadWindow answers its facts.
func windowAppsCheckRuns(t *testing.T, ctx context.Context, pool *store.Pool, head string) []mergewindow.CheckRun {
	t.Helper()
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number == 7 && p.Facts != nil && p.Facts.ChecksHead == head {
			return p.Facts.CheckRuns
		}
	}
	t.Fatalf("ReadWindow answered no checks of #7 at %s: %+v", head, read.PullRequests)
	return nil
}

// The window takes a required check that the rules pin to an App from that App's run beside a
// newer run of the same name by another App (spec, "Producers"): the listener's CI record keeps
// the newest run of each check name per App, and the window reads them from the settlement's
// check_runs_by_app, on a settlement and on the reconcile's read of the record, so the window's
// facts hold GitHub Actions' run of ci-ok, which passed, beside App 5341240's newer run, which
// failed. Each run is failed by its own conclusion, not by the group of its name, which the newer
// run puts in failed: the Actions run is not. With ci-ok pinned to Actions, the Actions run passes
// it (mergewindow.FirstUnsuccessfulCheck). The view of a head carries each App's runs across
// observations, the highest id of each name and App kept, so two settlements of a listener of the
// release before, each naming one App's run in check_runs alone, give the window both, in either
// order.
func TestTheWindowReadsTheNamedAppsRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	want := []mergewindow.CheckRun{
		{Name: "ci-ok", Conclusion: "success", App: 15368},
		{Name: "ci-ok", Conclusion: "failure", App: 5341240, Failed: true},
	}
	judge := func(t *testing.T, ctx context.Context, pool *store.Pool, head string) {
		t.Helper()
		runs := windowAppsCheckRuns(t, ctx, pool, head)
		if !reflect.DeepEqual(runs, want) {
			t.Fatalf("the window's facts of #7 hold the check runs %+v, want %+v", runs, want)
		}
		if name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{"ci-ok"}, map[string][]int64{"ci-ok": {15368}}); failed {
			t.Fatalf("with ci-ok pinned to App 15368, the window reads %s unsuccessful beside the check runs %+v", name, runs)
		}
	}
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", nil)))
		judge(t, ctx, pool, "h1")
	})
	t.Run("the reconcile's read of the record", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{}
		ci.set(windowAppsRecord(t, "head-7", nil), true, nil)
		r, _ := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the reconcile's pass: %v", err)
		}
		judge(t, t.Context(), r.pool, "head-7")
	})
	// Each settlement is of a listener of the release before, whose record keeps one run per name:
	// the first holds Actions' run alone, the second the other App's run alone.
	actions := windowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["generation"] = 1
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 100, "url": "", "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
	})
	other := windowAppsRecord(t, "h1", func(wire map[string]any) { delete(wire, "checks_by_app") })
	for _, order := range []struct {
		name          string
		first, second cistore.State
	}{
		{"two settlements, the named App's run first", actions, other},
		{"two settlements, the other App's newer run first", other, actions},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(order.first))
			recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(order.second))
			judge(t, ctx, pool, "h1")
		})
	}
}
