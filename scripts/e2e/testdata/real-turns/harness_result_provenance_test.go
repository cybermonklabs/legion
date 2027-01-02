//go:build testhooks

package checks_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func TestHarnessResultIsStoredWithoutMergerProvenance(t *testing.T) {
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.PersonIssue(t, map[string]any{"spec": "A spec\n"}).Key
	const check = "role-base-merge"
	const session = apitest.BrokerTestSession
	doc, err := os.ReadFile(filepath.Join(os.Getenv("RT_INPUTS"), "verification.md"))
	if err != nil {
		t.Fatal(err)
	}
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", string(doc))
	apitest.RequireTaken(t, "require proven sessions", rig.AsPerson(t, http.MethodPatch,
		"/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}), http.StatusOK)
	rig.PublishRoles(t, issue, issues.IssueRoleHolderForTest{Role: "merger", Session: session})

	head := os.Getenv("ROLE_CONTROL_HEAD")
	body := apitest.ResultBody(check, "pass", head, map[string]any{
		"surface": "cli", "run": "git show HEAD:words/one.txt", "observed": "The harness supplied this result.",
		"negative_control": "The harness uses its own credential while naming the merger.",
		"actor":            map[string]any{"kind": "session", "id": session},
	})
	write := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body)
	apitest.RequireTaken(t, "store the harness result", write, http.StatusCreated)
	written := apitest.DecodeBody[roleAnswer](t, write).Result
	view := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results?check="+check+"&at="+head, nil)
	apitest.RequireTaken(t, "read back the harness result", view, http.StatusOK)
	found := apitest.ResultRead(t, apitest.DecodeBody[apitest.IssueResults](t, view), check, written.ID)
	if found.CommitSHA != head || found.Session != session || found.Verdict != "pass" || found.Role != "" || found.Actor.Proven {
		t.Fatalf("the harness's stored result has an unexpected identity: %+v", found)
	}
	t.Logf("POST 201 and GET 200 returned row %s for %s at %s, claimed session %s, recording role %q, actor proven %t",
		written.ID, issue, head, found.Session, found.Role, found.Actor.Proven)
	for name, value := range map[string][]byte{"harness-write.json": write.Body.Bytes(), "harness-results.json": view.Body.Bytes()} {
		if err := os.WriteFile(filepath.Join(os.Getenv("ROLE_CONTROL_OUTPUT"), name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
