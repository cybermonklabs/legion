//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const gateOpensAt, gateOpensLater = "North gate opens at eight.", "North gate opens at nine."

// documentRows are the rows of a plan whose approval previews a change of a document.
var documentRows = []struct {
	tool      string
	arguments func(t *testing.T, alice http.Handler, issue, artifact string) any
}{
	{testserver.CommandDocumentEditTool, func(t *testing.T, alice http.Handler, _, artifact string) any {
		return map[string]any{
			"artifact":     artifact,
			"ops":          []map[string]string{{"op": "replace", "find": gateOpensAt, "with": gateOpensLater}},
			"precondition": map[string]any{"blocks": apitest.ReadDocumentPreconditionBlocks(t, alice, artifact)[:1]},
			"summary":      "Give the new opening time",
		}
	}},
	{testserver.CommandSuggestTool, func(_ *testing.T, _ http.Handler, issue, artifact string) any {
		return map[string]string{
			"issue": issue, "artifact": artifact, "quote": gateOpensAt,
			"replace_with": gateOpensLater, "body": "Give the new opening time.",
		}
	}},
}

// An approval previews its row's document change again, so two installs can overtake it as they
// overtake any read of a document. It is taken as it is with no install.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalWhosePreviewTwoInstallsOvertakeIsTaken(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, row := range documentRows {
		t.Run(row.tool, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", gateOpensAt+"\n\nA line of the plan.\n")
			path, _ := w.Propose(t, "Change the opening time of the north gate.",
				agentwire.PlanChange{Tool: row.tool, Arguments: apitest.CommandJSON(t, row.arguments(t, w.Alice, issue.Key, issue.PrimaryArtifactID))})
			plan := w.ReadPlan(t, path)
			runs := apitest.InstallAtSchemaRun(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			approved := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			if runs.Load() < 3 {
				t.Fatalf("the approval ran %d previews, want a third after the second install", runs.Load())
			}
			apitest.RequireTaken(t, "the approval two installs overtook", approved, http.StatusOK)
			if left := apitest.DecodeBody[goingplan.Plan](t, approved); left.State != "approved" {
				t.Errorf("the approval two installs overtook left the plan %q, want it approved: %s", left.State, approved.Body)
			}
		})
	}
}

// An approval previews its row's document change again, so a document that holds a block whose
// pointer breaks a rule by then refuses it with the code the route declares, and the plan waits.
func TestAnApprovalOverADocumentWhoseBlockPointerBreaksARuleIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range documentRows {
		t.Run(row.tool, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", gateOpensAt+"\n")
			document := issue.PrimaryArtifactID
			path, _ := w.Propose(t, "Change the opening time of the north gate.",
				agentwire.PlanChange{Tool: row.tool, Arguments: apitest.CommandJSON(t, row.arguments(t, w.Alice, issue.Key, document))})
			plan := w.ReadPlan(t, path)
			if err := api.ServerDepsForTest(w.Server).Docs.Evict(t.Context(), document); err != nil {
				t.Fatalf("close the room of %s: %v", document, err)
			}
			if err := docs.AppendTaskWithNoRoleForTest(t.Context(), w.Db, document); err != nil {
				t.Fatal(err)
			}
			refused := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.InvalidMarkdown.Name() {
				t.Errorf("the approval answered %d %s, want 400 %s", refused.Code, refused.Body, apicode.InvalidMarkdown.Name())
			}
			if after := w.ReadPlan(t, path); after.State != plan.State {
				t.Errorf("the refused approval left the plan %q, want it %q", after.State, plan.State)
			}
		})
	}
}
