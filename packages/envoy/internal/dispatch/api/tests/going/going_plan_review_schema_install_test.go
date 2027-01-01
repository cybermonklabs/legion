//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// An approval of a document change reads the document's record and not its text, so no install of a
// block schema overtakes it. The write of the approved row parses the text, so two installs can
// overtake it as they overtake any write of a document: a block edit at a run of its document step
// under one schema, a suggestion at the commit of the request's transaction. The write is then made
// as it is with no install, once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovedDocumentChangeThatTwoInstallsOvertakeIsMadeOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	const before, after = "North gate opens at eight.", "North gate opens at nine."
	for _, row := range []struct {
		name     string
		change   func(alice http.Handler, issue, artifact string) agentwire.PlanChange
		made     func(t *testing.T, w testserver.CommandWitness, issue, artifact string) int
		overtake func(t *testing.T, schemas ...pmdoc.BlockSchema) *atomic.Int32
	}{
		{"a block edit", func(alice http.Handler, _, artifact string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+artifact+"/block-edits", map[string]any{
				"version": 1,
				"edits":   []map[string]string{{"block": apitest.ReadDocumentPreconditionBlocks(t, alice, artifact)[0].ID, "markdown": after}},
			})
		}, func(t *testing.T, w testserver.CommandWitness, _, artifact string) int {
			t.Helper()
			return strings.Count(apitest.AgentText(t, w.Alice, artifact), after)
		}, apitest.InstallAtSchemaRun},
		{"a suggestion", func(_ http.Handler, issue, artifact string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
				"body":       "Give the new opening time.",
				"anchor":     map[string]string{"artifact": artifact, "quote": before},
				"suggestion": map[string]string{"replace_with": after},
			})
		}, func(t *testing.T, w testserver.CommandWitness, issue, _ string) int {
			t.Helper()
			return testserver.CommandCallRun{W: w, Issue: issue}.Comments(t, "Give the new opening time.")
		}, apitest.InstallAtDirectCommit},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", before+"\n\nA line of the plan.\n")
			artifact := issue.PrimaryArtifactID
			path, client := w.Propose(t, "Change the opening time of the north gate.", row.change(w.Alice, issue.Key, artifact))
			plan := w.ReadPlan(t, path)
			apitest.RequireTaken(t, "the approval", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), []int{0})
			given := run.Rows[0]
			runs := row.overtake(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &given.PlanRow, Tool: given.Tool, Arguments: given.Arguments})
			if runs.Load() < 3 {
				t.Fatalf("the write ran %d times, want a third run after the second install", runs.Load())
			}
			if err != nil || answer.Status < 200 || answer.Status > 299 {
				t.Fatalf("the write that two installs overtook answered %d %s, %v", answer.Status, answer.Body, err)
			}
			if made := row.made(t, w, issue.Key, artifact); made != 1 {
				t.Fatalf("the write that two installs overtook was made %d times, want once", made)
			}
			if done := w.ReadPlan(t, path).Rows[0]; done.State != "done" {
				t.Fatalf("the row that two installs overtook reads %s (%q), want done", done.State, done.Reason)
			}
		})
	}
}
