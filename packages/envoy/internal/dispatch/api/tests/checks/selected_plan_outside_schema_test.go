//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// A reviewer's pass where the check's job did not run counts by the roles of the plan that the issue
// selected, so a read of the issue's checks reads that plan's stored text. Where the text is outside
// the schema, /api/v2 answers that the stored document is at fault and names the plan and the block.
// /api/v1 keeps its 400 for a block's pointer and its 500 for any other fault.
func TestTheChecksOverASelectedPlanOutsideTheSchemaAnswerByTheirAddress(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const project = "CISCHEMA"
	f := &apitest.ListenerBridgeFixture{}
	f.Set(settledBridgeFixture(""), true, nil)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
	issue := testserver.IssueInRepository(t, handler, project, repo, "The selected plan is outside the schema")
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
		":::plan_role{#checker type=\"implementation\"}\nCheck this change.\n:::\n\n"+
			":::plan_task{#default steps=\"implementer checker reviewer\"}\nVerify the change.\n:::\n")
	body := apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 1)
	body["source"], body["artifact_id"], body["version"] = "owner", plan.ID, 1
	body["tasks"] = []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "checker", "reviewer"}}}
	apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), body)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	apitest.WantStatus(t, "record the reviewer's result", testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"})), http.StatusCreated)

	old, current := "/api/v1/issues/"+issue.Key+"/results", "/api/v2/issues/"+issue.Key+"/checks"
	for _, path := range []string{old, current} {
		apitest.WantStatus(t, path+" over a sound plan", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	}
	read := fmt.Sprintf("read roles of the selected plan %s at version 1: ", plan.ID)
	const needsNoBlock = `line 1: outside Proof schema: typed block "plan_task" attribute "needs": block pointer refused: "bad" is not a block reference as Dispatch writes one: ` +
		`dispatch://<ISSUE>/spec#b-<id>, or dispatch://<ISSUE or PROJECT>/artifact/<slug>#b-<id>, the id percent-encoded in upper-case hex except ASCII letters, digits and -, optionally pinned @v<N>`
	for _, fault := range []struct {
		name, text                string
		status                    int
		code, words, block, cause string
	}{
		{"a block pointer that breaks a rule", ":::plan_task{#default needs=\"bad\"}\nVerify the change.\n:::\n",
			http.StatusBadRequest, "INVALID_MARKDOWN", read + needsNoBlock, "block default: ", needsNoBlock},
		{"more nested blocks than a document holds", strings.Repeat("> ", 1000) + "deep\n",
			http.StatusInternalServerError, "INTERNAL", "internal server error", "", "outside Proof schema: "},
	} {
		t.Run(fault.name, func(t *testing.T) {
			apitest.SeedExec(t, database, fault.name, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, fault.text)
			t.Run("v1", func(t *testing.T) {
				refused := apitest.DispatchRequest(t, handler, http.MethodGet, old, nil, "alice")
				if code, words := testserver.RefusalOf(t, refused); refused.Code != fault.status || code != fault.code || words != fault.words {
					t.Errorf("answered %d %s %q, want %d %s %q", refused.Code, code, words, fault.status, fault.code, fault.words)
				}
			})
			t.Run("v2", func(t *testing.T) {
				refused := apitest.DispatchRequest(t, handler, http.MethodGet, current, nil, "alice")
				want := "document is outside the Proof schema: " + fault.block + read + fault.cause
				if code, words := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "DOC_SCHEMA" || !strings.HasPrefix(words, want) {
					t.Errorf("answered %d %s %q, want 409 DOC_SCHEMA %q", refused.Code, code, words, want)
				}
			})
		})
	}
}
