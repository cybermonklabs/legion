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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	answer, refusal := core.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 1, Call: 1,
		Kind: agentwire.KindRoute, Read: "/api/v2/projects"})
	if refusal == nil || refusal.Code != apicode.AgentCallRefused.FrameName() || len(answer.Body) != 0 {
		t.Fatalf("a read whose sources Dispatch cannot name answers %d %s, %v; want %s and no answer", answer.Status, answer.Body, refusal, apicode.AgentCallRefused.FrameName())
	}
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+issue)
	plannerModelStep(t, listener, run, 1, `{}`)
	var body string
	if err := w.Db.Pool.QueryRow(t.Context(), `select body::text from going_run_steps where run_id = $1::uuid and step = 1`, run.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "unknown") || !strings.Contains(body, apitest.CommandWitnessProject) {
		t.Fatalf("the run's sources are saved as %s; want the issue's project and no source Dispatch cannot name", body)
	}
	waiting, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	renewal, refused := core.AgentListenerRenewForTest(listener, waiting, agentwire.RenewRequest{Instance: "lease-witness",
		Leases: []agentwire.Lease{{Run: run.ID, LeaseToken: run.LeaseToken}}})
	if refused != nil && waiting.Err() == nil || len(renewal.Refused) != 0 || len(renewal.Renewed) != 1 {
		t.Fatalf("after the refused read the renewal answers %+v, %v; want the lease renewed", renewal, refused)
	}
}
