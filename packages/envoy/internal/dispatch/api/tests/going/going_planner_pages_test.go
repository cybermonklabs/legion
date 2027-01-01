//go:build testhooks

package going_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

func TestThePlannerReadsEveryPageOfProjects(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	apitest.SeedExec(t, w.Db, "more projects than one page holds", `insert into projects (key, name, default_assignee, visibility)
		select 'P' || lpad(n::text, 3, '0'), 'Pier ' || n, $1, 'public' from generate_series(1, 230) n`, apitest.CommandWitnessAlice)
	w.Ask(t, going.GoingRunInputForTest{Words: "close P230-1", Line: "do"})
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := core.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	projects, whole, err := goingagent.NewWork(agent, *claim.Run).Projects(ctx)
	var stored int
	if err := w.Db.Pool.QueryRow(ctx, `select count(*) from projects`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err != nil || !whole || len(projects) != stored || !slices.Contains(projects, "P230 Pier 230") {
		t.Fatalf("the planner reads %d of %d projects, whole %t, %v, with P230 among them: %t", len(projects), stored, whole, err, slices.Contains(projects, "P230 Pier 230"))
	}
}
