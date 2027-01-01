//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// An approval previews its row's document change again, so two installs can overtake it as they
// overtake any read of a document. It is taken as it is with no install.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalWhosePreviewTwoInstallsOvertakeIsTaken(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	const before, after = "North gate opens at eight.", "North gate opens at nine."
	for _, row := range []struct {
		tool      string
		arguments func(alice http.Handler, issue, artifact string) any
	}{
		{testserver.CommandDocumentEditTool, func(alice http.Handler, _, artifact string) any {
			return map[string]any{
				"artifact":     artifact,
				"ops":          []map[string]string{{"op": "replace", "find": before, "with": after}},
				"precondition": map[string]any{"blocks": apitest.ReadDocumentPreconditionBlocks(t, alice, artifact)[:1]},
				"summary":      "Give the new opening time",
			}
		}},
		{testserver.CommandSuggestTool, func(_ http.Handler, issue, artifact string) any {
			return map[string]string{
				"issue": issue, "artifact": artifact, "quote": before,
				"replace_with": after, "body": "Give the new opening time.",
			}
		}},
	} {
		t.Run(row.tool, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", before+"\n\nA line of the plan.\n")
			path, _ := w.Propose(t, "Change the opening time of the north gate.",
				agentwire.PlanChange{Tool: row.tool, Arguments: apitest.CommandJSON(t, row.arguments(w.Alice, issue.Key, issue.PrimaryArtifactID))})
			plan := w.ReadPlan(t, path)
			runs := apitest.InstallAtSchemaRun(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			approved := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			if runs.Load() < 3 {
				t.Fatalf("the approval ran %d previews, want a third after the second install", runs.Load())
			}
			apitest.RequireTaken(t, "the approval two installs overtook", approved, http.StatusOK)
		})
	}
}
