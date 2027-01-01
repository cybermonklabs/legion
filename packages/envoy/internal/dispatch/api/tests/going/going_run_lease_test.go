//go:build testhooks

package going_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func TestARenewedLeasePastTheFirstKeepsARunLiveAndAnEndedLeaseDoesNot(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	pool := rig.Database.Pool
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "OLD", "Where a leased answer writes", "The issue a leased answer writes to.")
	record := func(words string) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(rig.Server, t.Context(), apitest.GoingAsker, "OLD", words)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := apigoing.AppendGoingEventForTest(t.Context(), pool, run.ID, going.Text("Wait. ")); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	renew := func(run string) bool {
		t.Helper()
		renewed, err := apigoing.RenewGoingRunForTest(t.Context(), pool, run, time.Hour)
		if err != nil {
			t.Fatalf("renew the lease of run %s: %v", run, err)
		}
		return renewed
	}
	renewed, ended := record("Which answer still works?"), record("Which answer lost its lease?")
	for _, run := range []string{renewed, ended} {
		if !renew(run) {
			t.Fatalf("the run %s in its first lease is not renewed", run)
		}
	}
	for _, statement := range []string{
		`alter table graph_nodes disable trigger interaction_guard_update`,
		`update graph_nodes set attributes = jsonb_set(attributes, '{ends_at}', to_jsonb(now() - interval '1 minute'))
			where kind = 'interaction' and id in ('` + renewed + `', '` + ended + `')`,
		`alter table graph_nodes enable trigger interaction_guard_update`,
		`update going_requests set lease_ends_at = now() - interval '1 second' where id = '` + ended + `'`,
	} {
		mustExecOneSource(t, pool, statement)
	}

	write := func(run string) int {
		t.Helper()
		return apitest.RequestForRun(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "Written for a leased answer."}, "alice", run).Code
	}
	if got := write(renewed); got != http.StatusCreated {
		t.Errorf("a write for the run whose first lease ended and whose renewed lease is ahead answers %d, want %d", got, http.StatusCreated)
	}
	if got := write(ended); got != http.StatusNotFound {
		t.Errorf("a write for the run whose renewed lease ended answers %d, want %d", got, http.StatusNotFound)
	}
	if renew(ended) {
		t.Error("the run whose lease ended is renewed")
	}
	if err := apigoing.SweepGoingRequestsForTest(t.Context(), pool, nil); err != nil {
		t.Fatalf("run the background pass: %v", err)
	}
	stored := testserver.GoingRig{Server: rig.Server, Database: rig.Database}
	for run, want := range map[string][]string{
		renewed: {`1 text {"text":"Wait. "}`},
		ended:   {`1 text {"text":"Wait. "}`, `2 error {"code":"` + contracts.GoingErrorAnswerDidNotArrive + `"}`},
	} {
		if got := stored.Frames(t, run); !reflect.DeepEqual(got, want) {
			t.Errorf("after the background pass the run %s has the parts %q, want %q", run, got, want)
		}
	}
	if !renew(renewed) {
		t.Error("the run whose renewed lease is ahead is not renewed again")
	}
}
