//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const gateOpensAt, gateOpensLater = "North gate opens at eight.", "North gate opens at nine."

// documentRows are the rows of a plan whose write changes a document.
var documentRows = []struct {
	name     string
	change   func(t *testing.T, alice http.Handler, issue, artifact string) agentwire.PlanChange
	made     func(t *testing.T, w testserver.CommandWitness, issue, artifact string) int
	overtake func(t *testing.T, schemas ...pmdoc.BlockSchema) *atomic.Int32
}{
	{"a block edit", func(t *testing.T, alice http.Handler, _, artifact string) agentwire.PlanChange {
		return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+artifact+"/block-edits", map[string]any{
			"version": 1,
			"edits":   []map[string]string{{"block": apitest.ReadDocumentPreconditionBlocks(t, alice, artifact)[0].ID, "markdown": gateOpensLater}},
		})
	}, func(t *testing.T, w testserver.CommandWitness, _, artifact string) int {
		t.Helper()
		return strings.Count(apitest.AgentText(t, w.Alice, artifact), gateOpensLater)
	}, apitest.InstallAtSchemaRun},
	{"a suggestion", func(t *testing.T, _ http.Handler, issue, artifact string) agentwire.PlanChange {
		return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
			"body":       "Give the new opening time.",
			"anchor":     map[string]string{"artifact": artifact, "quote": gateOpensAt},
			"suggestion": map[string]string{"replace_with": gateOpensLater},
		})
	}, func(t *testing.T, w testserver.CommandWitness, issue, _ string) int {
		t.Helper()
		return testserver.CommandCallRun{W: w, Issue: issue}.Comments(t, "Give the new opening time.")
	}, apitest.InstallAtDirectCommit},
}

// An approval of a document change reads the document's record and not its text, so no install of a
// block schema overtakes it. The write of the approved row parses the text, so two installs can
// overtake it as they overtake any write of a document: a block edit at a run of its document step
// under one schema, a suggestion at the commit of the request's transaction. The write is then made
// as it is with no install, once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovedDocumentChangeThatTwoInstallsOvertakeIsMadeOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, row := range documentRows {
		t.Run(row.name, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", gateOpensAt+"\n\nA line of the plan.\n")
			artifact := issue.PrimaryArtifactID
			path, client := w.Propose(t, "Change the opening time of the north gate.", row.change(t, w.Alice, issue.Key, artifact))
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

// The write of an approved row parses its document's text, so a document that holds a block whose
// pointer breaks a rule refuses it: the row fails, and it makes nothing. The block put in after the
// approval is a change of the text, so the row first waits for approval again; approved as the
// document now reads, its write is refused.
func TestAnApprovedDocumentChangeOverABlockWhosePointerBreaksARuleIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range documentRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", gateOpensAt+"\n")
			document := issue.PrimaryArtifactID
			path, client := w.Propose(t, "Change the opening time of the north gate.", row.change(t, w.Alice, issue.Key, document))
			plan := w.ReadPlan(t, path)
			tick := apitest.CommandTick{Row: 0, Tick: true}
			apitest.RequireTaken(t, "the approval", w.Review(t, path, plan, tick), http.StatusOK)
			if err := api.ServerDepsForTest(w.Server).Docs.Evict(t.Context(), document); err != nil {
				t.Fatalf("close the room of %s: %v", document, err)
			}
			if err := docs.AppendTaskWithNoRoleForTest(t.Context(), w.Db, document); err != nil {
				t.Fatal(err)
			}
			call := func() (agentwire.CallRequest, agentwire.CallAnswer, error) {
				run, step := apitest.ClaimCommandRows(t, client, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), []int{0})
				given := run.Rows[0]
				request := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &given.PlanRow, Tool: given.Tool, Arguments: given.Arguments}
				answer, err := client.Call(t.Context(), request)
				return request, answer, err
			}
			_, _, err := call()
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			apitest.RequireTaken(t, "the approval of the document as it now reads", w.Review(t, path, w.ReadPlan(t, path), tick), http.StatusOK)
			request, answer, err := call()
			if err == nil && answer.Status < 400 {
				t.Errorf("the write over a block whose pointer breaks a rule answered %d %s, want a refusal", answer.Status, answer.Body)
			}
			if failed := w.ReadPlan(t, path).Rows[0]; failed.State != "failed" {
				t.Errorf("the refused write left its row %s (%q), want failed", failed.State, failed.Reason)
			}
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, request.Run)
			if err != nil || slices.ContainsFunc(landings, func(landing goingplan.Landing) bool { return landing.Effect != nil }) {
				t.Errorf("the refused write kept landings %+v (%v), want none that made something", landings, err)
			}
		})
	}
}
