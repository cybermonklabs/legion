//go:build testhooks

package going_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAFrameNamedAfterAListedProjectKeepsItsSourcesBeforeItIsAppended(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	run := w.Claimed(t, w.Bob, "show the selected work")
	run.Reads(t, "/api/v2/projects?limit=200", "VAULT")
	block, err := json.Marshal(going.BlockData{Kind: "table", Title: "Issues in VAULT"})
	if err != nil {
		t.Fatal(err)
	}
	frames := agentwire.FramesRequest{Run: run.RunField.ID, LeaseToken: run.RunField.LeaseToken, Frames: []agentwire.Frame{{Name: question.FrameBlock, Data: block}}}
	shown, refusal := apiMoveGoing.AgentListenerFramesForTest(run.Listener, ctx, frames)
	if refusal != nil || shown.Sequence == 0 {
		t.Fatalf("a frame named after a listed project: %+v %v, want appended", shown, refusal)
	}
	if _, err := w.Db.Pool.Exec(ctx, `update going_runs set lease_ends_at = statement_timestamp() - interval '1 hour',
		budget_used = budget_used || '{"working_ms": 999999999}'::jsonb where id = $1::uuid`, run.RunField.ID); err != nil {
		t.Fatal(err)
	}
	if err := goingrun.Recover(ctx, api.ServerDepsForTest(w.Server).Store.Pool); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if ends := barRunEnds(t, w.Bob, run.RunField.ID); !strings.HasPrefix(ends, "stopped") {
		t.Fatalf("the run ends %q, want stopped", ends)
	}
	if says := barRunSays(t, w.Bob, run.RunField.ID); !strings.Contains(says, "Issues in VAULT") {
		t.Fatalf("before the loss the run does not show the frame:\n%s", says)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	if says := barRunSays(t, w.Bob, run.RunField.ID); strings.Contains(says, "Issues in VAULT") {
		t.Errorf("after bob lost VAULT the run still shows the frame named after it:\n%s", says)
	}
}
