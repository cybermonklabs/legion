//go:build testhooks

package going_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// overtakenWriteTries bounds the databases one row of the test makes: each try has its own, and the
// test server's PostgreSQL stops when their files outgrow the memory they are kept in.
const overtakenWriteTries = 8

// An approval of a document change reads the document's record and not its text, so no install of a
// block schema overtakes it. The write of the approved row parses the text, so two installs can
// overtake it as they overtake any write of a document. The row then still waits to be made, and the
// same call lands once when no install does.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovedDocumentChangeThatTwoInstallsOvertakeIsMadeOnceWhenItIsSentAgain(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	const before, after = "North gate opens at eight.", "North gate opens at nine."
	for _, row := range []struct {
		name   string
		change func(alice http.Handler, issue, artifact string) agentwire.PlanChange
		made   func(t *testing.T, w testserver.CommandWitness, issue, artifact string) int
	}{
		{"a block edit", func(alice http.Handler, _, artifact string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+artifact+"/block-edits", map[string]any{
				"version": 1,
				"edits":   []map[string]string{{"block": apitest.ReadDocumentPreconditionBlocks(t, alice, artifact)[0].ID, "markdown": after}},
			})
		}, func(t *testing.T, w testserver.CommandWitness, _, artifact string) int {
			t.Helper()
			return strings.Count(apitest.AgentText(t, w.Alice, artifact), after)
		}},
		{"a suggestion", func(_ http.Handler, issue, artifact string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
				"body":       "Give the new opening time.",
				"anchor":     map[string]string{"artifact": artifact, "quote": before},
				"suggestion": map[string]string{"replace_with": after},
			})
		}, func(t *testing.T, w testserver.CommandWitness, issue, _ string) int {
			t.Helper()
			return testserver.CommandCallRun{W: w, Issue: issue}.Comments(t, "Give the new opening time.")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var c testserver.CommandCallRun
			var artifact string
			carryOut := func() (agentwire.CallAnswer, error) {
				given := c.Run.Rows[0]
				return c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
					Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &given.PlanRow, Tool: given.Tool, Arguments: given.Arguments})
			}
			tries := 0
			overtaken := testwait.Until(t, "a write that two installs overtook", func() (*agentwire.Error, bool) {
				if tries++; tries > overtakenWriteTries {
					t.Fatalf("no install overtook the write in %d tries", overtakenWriteTries)
				}
				w := newHeaderCommandWitness(t)
				issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan",
					before+"\n"+strings.Repeat("\nA line of the plan.\n", 2000))
				artifact = issue.PrimaryArtifactID
				path, client := w.Propose(t, "Change the opening time of the north gate.", row.change(w.Alice, issue.Key, artifact))
				plan := w.ReadPlan(t, path)
				approval := apitest.WhileSchemasInstall(t, func() *httptest.ResponseRecorder {
					return w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
				})
				apitest.RequireTaken(t, "the approval while installs land", approval, http.StatusOK)
				id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
				run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
				c = testserver.CommandCallRun{W: w, Issue: issue.Key, Id: id, Path: path, Client: client, Run: run, Step: step}
				var refused *agentwire.Error
				apitest.WhileSchemasInstall(t, func() *httptest.ResponseRecorder {
					if _, err := carryOut(); err != nil && !errors.As(err, &refused) {
						t.Fatalf("the write while installs land: %v", err)
					}
					return nil
				})
				return refused, refused != nil
			})
			if overtaken.Code != apicode.AgentCallFailed.FrameName() || overtaken.Reason != apicode.DocServiceUnavailable.Name() {
				t.Fatalf("the write that two installs overtook is refused %+v, want %s for %s", overtaken,
					apicode.AgentCallFailed.FrameName(), apicode.DocServiceUnavailable.Name())
			}
			if made := row.made(t, c.W, c.Issue, artifact); made != 0 {
				t.Fatalf("the write that two installs overtook was made %d times", made)
			}
			if waits := c.W.ReadPlan(t, c.Path).Rows[0]; waits.State != "approved" {
				t.Fatalf("the row that two installs overtook reads %s (%q), want it still approved", waits.State, waits.Reason)
			}
			if answer, err := carryOut(); err != nil || answer.Status < 200 || answer.Status > 299 {
				t.Fatalf("the same write with no install answered %d %s, %v", answer.Status, answer.Body, err)
			}
			if made := row.made(t, c.W, c.Issue, artifact); made != 1 {
				t.Fatalf("the write sent again was made %d times, want once", made)
			}
			if done := c.W.ReadPlan(t, c.Path).Rows[0]; done.State != "done" {
				t.Fatalf("the row sent again reads %s (%q), want done", done.State, done.Reason)
			}
		})
	}
}
