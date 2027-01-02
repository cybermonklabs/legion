//go:build testhooks

package going_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func TestAPlannerReadWhoseSourcesDispatchCannotNameIsRefusedAloneAndTheRunGoesOn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	sources := maps.Clone(api.GoingReadSourcesForTest())
	if _, listed := sources["/api/v2/projects"]; !listed {
		t.Fatal("the read sources hold no row for /api/v2/projects, so this test removes nothing")
	}
	delete(sources, "/api/v2/projects")
	w.Server.GoingReadSources = sources
	listener, run := w.PlannerLease(t, w.Alice, "what is "+issue+" about")
	_, unleased := testserver.AgentOf(w.Server, t.Context())
	for at, served := range []struct {
		where    string
		listener *going.AgentListener
	}{{"where the run holds its lease", listener}, {"on a listener that holds no lease of the run", unleased}} {
		answer, refusal := going.AgentListenerCallForTest(served.listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: at + 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/projects")})
		if refusal == nil || refusal.Code != apicode.AgentCallRefused.FrameName() || len(answer.Body) != 0 {
			t.Fatalf("%s, a read whose sources Dispatch cannot name answers %d %s, %v; want %s and no answer", served.where, answer.Status, answer.Body, refusal, apicode.AgentCallRefused.FrameName())
		}
	}
	plannerRead(t, listener, run, 3, "/api/v2/issues/"+issue)
	plannerModelStep(t, listener, run, 3, `{}`)
	rows, err := w.Db.Pool.Query(t.Context(), `select body::text from going_run_steps where run_id = $1::uuid`, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	saved := strings.Join(bodies, "\n")
	if len(bodies) == 0 || strings.Contains(saved, "unknown") || !strings.Contains(saved, apitest.CommandWitnessProject) {
		t.Fatalf("the run's steps are saved as %s; want the issue's project and no source Dispatch cannot name", saved)
	}
	waiting, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	renewal, refused := going.AgentListenerRenewForTest(listener, waiting, agentwire.RenewRequest{Instance: "lease-witness",
		Leases: []agentwire.Lease{{Run: run.ID, LeaseToken: run.LeaseToken}}})
	if refused != nil && waiting.Err() == nil || len(renewal.Refused) != 0 || len(renewal.Renewed) != 1 {
		t.Fatalf("after the refused reads the renewal answers %+v, %v; want the lease renewed", renewal, refused)
	}
}
