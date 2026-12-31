//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGoingWorkerWritesRefuseLostProjectAccessWithALiveLease(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	created := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{
		Words: "Read the launch plan", Context: &api.GoingContextInputForTest{Project: apitest.PrivateTestProject},
	}, "", ""), "bob"))
	apitest.RequireTaken(t, "create the initially public project run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "going-writer-privacy"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	token := claim.Run.LeaseToken
	step := agentwire.StepRequest{Run: id, LeaseToken: token, Step: 1, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{}`), Note: "visible model step"}
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("visible non-reply step: %v", err)
	}
	frames := agentwire.FramesRequest{Run: id, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":1}`)}}}
	if _, err := client.Frames(t.Context(), frames); err != nil {
		t.Fatalf("visible frames: %v", err)
	}
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "keep the original lease live during refusal checks", `update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id)
	counts := func() (int, int, string, bool) {
		t.Helper()
		var steps, events int
		var state string
		var live bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select
			(select count(*) from going_run_steps where run_id=r.id),
			(select count(*) from going_run_events where run_id=r.id),
			state, lease_token=$2::uuid and lease_ends_at>clock_timestamp()
			from going_runs r where id=$1::uuid`, id, token).Scan(&steps, &events, &state, &live); err != nil {
			t.Fatal(err)
		}
		return steps, events, state, live
	}
	beforeSteps, beforeEvents, _, live := counts()
	if !live {
		t.Fatal("the permission loss must leave the worker's lease valid")
	}
	step.Step++
	step.Note = "must not store after access ends"
	_, err = client.Step(t.Context(), step)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	_, err = client.Frames(t.Context(), frames)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	err = client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone,
		Reason: "must not store after access ends"})
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	afterSteps, afterEvents, state, live := counts()
	if afterSteps != beforeSteps || afterEvents != beforeEvents || state != "working" || !live {
		t.Fatalf("refused writes changed steps/events/state/lease: %d/%d/%s/%t; want %d/%d/working/true",
			afterSteps, afterEvents, state, live, beforeSteps, beforeEvents)
	}
	apitest.SeedExec(t, rig.Database, "restore the source project", `update projects set visibility='public' where key=$1`, apitest.PrivateTestProject)
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("restored permission must admit the same lease's step: %v", err)
	}
	if _, err := client.Frames(t.Context(), frames); err != nil {
		t.Fatalf("restored permission must admit frames: %v", err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatalf("restored permission must admit the terminal write: %v", err)
	}
}
