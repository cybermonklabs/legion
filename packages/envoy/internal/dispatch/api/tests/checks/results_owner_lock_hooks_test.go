//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestResultForChildCheckSkipsUnindexedApprovedAncestor(t *testing.T) {
	t.Parallel()
	const (
		bound   = 20
		project = "RESPA"
	)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: bound})
	parent := apitest.CreateInteractionIssue(t, handler, project, "Parent with unindexed approval", "A spec\n")
	apitest.PublishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + parent.Key
	padding := "\n" + strings.Repeat("- item\n", bound)
	document := apitest.UploadDocument(t, handler, owner, "verification.md",
		apitest.CheckStatesBlock("parent", apitest.CiCheckOrdinary, "The parent check runs.")+padding).Artifact.ID
	apitest.ApproveVersion(t, handler, document, "alice", 1)
	apitest.UploadDocument(t, handler, owner, "verification.md",
		apitest.CheckStatesBlock("parent", apitest.CiCheckOrdinary, "The parent check prints a receipt.")+padding)
	testserver.ReconcileBlockIndexPass(t, deps)
	apitest.RequireIndexedAt(t, database, document, 2)
	var indexed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, document).Scan(&indexed); err != nil || indexed {
		t.Fatalf("the parent's approved version was indexed = %t (%v), want only the draft indexed", indexed, err)
	}

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Child", "parent": parent.Key, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create child of %s: status=%d body=%s", parent.Key, response.Code, response.Body.String())
	}
	child := apitest.DecodeBody[model.Issue](t, response)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		apitest.CheckStatesBlock("child", apitest.CiCheckOrdinary, "The child check runs."))
	recorded := testserver.RecordStored(t, handler, child.Key, "child", apitest.HeadCommit)
	if recorded.CheckIssueKey != child.Key {
		t.Errorf("result attaches to %s, want the child's own check on %s", recorded.CheckIssueKey, child.Key)
	}

	for _, tc := range []struct {
		name     string
		markdown *string
		missing  bool
		code     int
		refusal  string
	}{
		{"newer content", new(apitest.TourNewerContentVersion), false, http.StatusConflict, apicode.DocNewerContent.V1Name()},
		{"missing Markdown", nil, false, http.StatusInternalServerError, ""},
		{"missing version", nil, true, http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.markdown == nil {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_version_forms f using artifact_versions v
					where f.version_id = v.id and v.artifact_id = $1 and v.number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_versions where artifact_id = $1 and number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), `
				update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
			`, document, tc.markdown); err != nil {
				t.Fatal(err)
			}
			body := apitest.ResultBody("parent", "pass", apitest.HeadCommit, nil)
			for _, got := range []*httptest.ResponseRecorder{
				apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/results", nil, "alice"),
				testserver.RecordResult(t, handler, parent.Key, body),
			} {
				if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.refusal) ||
					strings.Contains(got.Body.String(), apicode.BlockIndexOwed.V1Name()) {
					t.Errorf("unusable approval: status=%d body=%s, want %d %s, not block index owed",
						got.Code, got.Body.String(), tc.code, tc.refusal)
				}
			}
			written := testserver.RecordStored(t, handler, child.Key, "child", apitest.HeadCommit)
			if written.CheckIssueKey != child.Key {
				t.Errorf("result attaches to %s, want child's own check on %s", written.CheckIssueKey, child.Key)
			}
		})
	}
}
