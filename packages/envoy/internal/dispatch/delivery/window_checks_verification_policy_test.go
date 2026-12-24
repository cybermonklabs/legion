package delivery

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheWindowReconcileReadsAMarkAsAbsentWithNoApp(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		r, ci := seedWindowChecksOrder(t, "")
		if configured {
			r.WithVerificationApps([]string{"5341305"})
		}
		state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 1,
			Checks: map[string]cistore.Check{
				"ci-ok":                 {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
				"Dispatch verification": {Name: "Dispatch verification", AppID: "5341305", CheckRunID: 2, Status: "completed", Conclusion: "failure", Verification: true},
			}}
		ci.set(state, true, nil)
		runWindowChecksRead(t, r)
		got := windowStoredChecks(t, r)
		if !got.found || got.unread || (got.view.Failed.Count == 0) != configured {
			t.Fatalf("configured=%t: recorded checks = %+v, want failure only with no configured App", configured, got)
		}
		if !configured && (len(got.view.Failed.Checks) != 1 || got.view.Failed.Checks[0] != "Dispatch verification") {
			t.Fatalf("recorded failing checks = %v, want the verification run", got.view.Failed.Checks)
		}
	}
}

func TestWindowIntakeFiltersVerificationRunsUsingProcessApps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := &WindowReconcile{pool: pool}
	const name = "Dispatch verification"
	intake := func(options ...IntakeOption) *Intake {
		return &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
			heldDurable: heldDurable{tuning: tunedBy(options)}}
	}
	deliver := func(in *Intake, payload string) {
		t.Helper()
		if _, err := in.route(ctx, nil, &contracts.Envelope{Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	// Neither envelope declares verification_apps. App 41's failure predates enabling
	// the process setting. Its greater run ID must not fence off App 5341305's result.
	const foreign = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7","generation":1,"snapshot":"foreign",
		"check_runs":[{"name":"Dispatch verification","id":300,"app_id":41,"conclusion":"failure"}],
		"failed":{"count":1,"checks":["Dispatch verification"]}}`
	const allowed = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7","generation":2,"snapshot":"allowed",
		"check_runs":[{"name":"Dispatch verification","id":200,"app_id":5341305,"conclusion":"success"}],
		"failed":{"count":0,"checks":[]}}`
	deliver(intake(), foreign)
	baseline := windowStoredChecks(t, r)
	if !baseline.found || !slices.Equal(baseline.view.Failed.Checks, []string{name}) ||
		!slices.Equal(baseline.view.CheckRuns, []cistore.CheckRunRef{{Name: name, ID: 300, AppID: 41, Conclusion: "failure"}}) {
		t.Fatalf("before enabling the process App list, want App 41's failure; got %+v", baseline.view)
	}

	configured := intake(WithRecordVerificationApps([]string{"5341305"}))
	assertAllowed := func(step string) {
		t.Helper()
		row := windowStoredChecks(t, r)
		want := []cistore.CheckRunRef{{Name: name, ID: 200, AppID: 5341305, Conclusion: "success"}}
		if !row.found || row.unread || row.view.Generation != 2 || row.view.Snapshot != "allowed" ||
			!slices.Equal(row.view.CheckRuns, want) || !slices.Equal(windowAppRuns(row.view), want) ||
			len(row.view.Failed.Checks) != 0 {
			t.Errorf("%s: want only App 5341305's success at generation 2; got %+v", step, row.view)
		}
	}
	deliver(configured, allowed)
	assertAllowed("after the lower run ID from the allowed App")
	deliver(configured, foreign)
	assertAllowed("after replaying the foreign settlement without an App list")
}

func TestWindowReconcileDropsVerificationFromAnUnlistedAppAfterEnabling(t *testing.T) {
	t.Parallel()
	r, ci := seedWindowChecksOrder(t, "")
	const name = "Dispatch verification"
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 1,
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
			name:    {Name: name, AppID: "41", CheckRunID: 300, Status: "completed", Conclusion: "failure"},
		}}
	ci.set(state, true, nil)
	runWindowChecksRead(t, r)
	if got := windowStoredChecks(t, r); !slices.Contains(got.view.Failed.Checks, name) {
		t.Fatalf("unconfigured window did not record the foreign failure: %+v", got.view)
	}
	r.WithVerificationApps([]string{"5341305"})
	ci.set(state, true, nil)
	runWindowChecksRead(t, r)
	got := windowStoredChecks(t, r).view
	if slices.Contains(got.Failed.Checks, name) || slices.ContainsFunc(windowAppRuns(got), func(run cistore.CheckRunRef) bool {
		return run.Name == name && run.AppID == 41
	}) {
		t.Errorf("configured window kept the previously recorded foreign verification run: %+v", got)
	}
}

func TestTheWindowReconcileRegroupsTheSameMarkedRunAfterAnAppSettingChange(t *testing.T) {
	t.Parallel()
	const verification = "Dispatch verification"
	for _, tc := range []struct {
		conclusion        string
		failed, cancelled []string
	}{
		{conclusion: "failure", failed: []string{verification, "lint"}},
		{conclusion: "cancelled", failed: []string{"lint"}, cancelled: []string{verification}},
	} {
		t.Run(tc.conclusion, func(t *testing.T) {
			assertWindowRegroupsMarkedRun(t, tc.conclusion, tc.failed, tc.cancelled)
		})
	}
}

func assertWindowRegroupsMarkedRun(t *testing.T, conclusion string, failed, cancelled []string) {
	t.Helper()
	r, ci := seedWindowChecksOrder(t, "")
	const verification = "Dispatch verification"
	state := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "head-7", Generation: 2,
		Checks: map[string]cistore.Check{
			"ci-ok":      {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"},
			"lint":       {Name: "lint", CheckRunID: 3, Status: "completed", Conclusion: "failure"},
			verification: {Name: verification, AppID: "5341305", CheckRunID: 2, Status: "completed", Conclusion: conclusion, Verification: true},
		}}
	ci.set(state, true, nil)
	apps := []string{"5341305"}
	for _, row := range []struct {
		apps              []string
		failed, cancelled []string
	}{
		{apps: apps, failed: []string{"lint"}},
		{failed: failed, cancelled: cancelled},
		{apps: apps, failed: []string{"lint"}},
	} {
		r.WithVerificationApps(row.apps)
		runWindowChecksRead(t, r)
		got := windowStoredChecks(t, r)
		if !got.found || got.unread || got.view.Generation != state.Generation || got.view.Snapshot != state.Hash() {
			t.Fatalf("App list %v: expected the original settlement identity, got %+v", row.apps, got)
		}
		if !slices.Equal(got.view.Failed.Checks, row.failed) {
			t.Fatalf("App list %v: failed group = %v, want %v at the same generation", row.apps, got.view.Failed.Checks, row.failed)
		}
		if !slices.Equal(got.view.Cancelled.Checks, row.cancelled) {
			t.Fatalf("App list %v: cancelled group = %v, want %v at the same generation", row.apps, got.view.Cancelled.Checks, row.cancelled)
		}
		if row.apps == nil {
			// A replay of the listener's earlier grouping must not undo Dispatch's direct read.
			changed, err := recordWindowObservation(t.Context(), r.pool, state.Owner+"/"+state.Repo, 7,
				state.SHA, cistore.SummaryOf(state, true), nil, false, nil)
			if err != nil || changed {
				t.Fatalf("replaying the original settlement changed the window view: changed=%t, error=%v", changed, err)
			}
		}
	}
}
