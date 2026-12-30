//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestADocumentThatAHiddenResultPointsAtStays: a removal counts what its person does not see, by
// store.OwnerChecksDocumentRemoval. The person learns that something links to the document, and only a reader of the
// result learns that it is a result. While nothing is private both of them read that it is a result.
func TestADocumentThatAHiddenResultPointsAtStays(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of the document", nil)
	elsewhere := rig.Issue(t, apitest.PrivateTestProject, "The issue of the result", nil)
	document := apitest.EmptyDocument(t, rig.Handler, issue, "empty.md")
	control := apitest.EmptyDocument(t, rig.Handler, issue, "control.md")
	apitest.SeedExec(t, rig.Database, "a result of the other project on the document", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $2, $3, 'c1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')
	`, elsewhere, issue, document.ID)
	remove := func(version, id, login string) (status int, code, text string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/"+version+"/artifacts/"+id, nil, login)
		if response.Code == http.StatusNoContent {
			return response.Code, "", ""
		}
		code, text = testserver.RefusalOf(t, response)
		return response.Code, code, text
	}
	requireRefused := func(reader, login, reason string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			status, code, text := remove(version, document.ID, login)
			if want := notUntouchedSentence(document, reason); status != http.StatusConflict || code != "ARTIFACT_NOT_UNTOUCHED" || text != want {
				t.Errorf("%s removes the document at %s: %d %s %q, want 409 ARTIFACT_NOT_UNTOUCHED %q", reader, version, status, code, text, want)
			}
		}
		requireNoDeletionRow(t, rig.Database, document.ID)
		if held := apitest.CountRows(t, rig.Database, `select count(*) from check_results where check_artifact_id = $1`, document.ID); held != 1 {
			t.Fatalf("after the removal by %s the document has %d results, want its one", reader, held)
		}
	}
	const result, linked = "a check result points at it", "something in Dispatch links to it"
	requireRefused("a person outside the project while nothing is private", "bob", result)
	requireRefused("a member while nothing is private", apitest.BrokerTestPerson, result)
	rig.MakePrivate(t)
	requireRefused("a person who does not see the result", "bob", linked)
	requireRefused("a person who sees the result", apitest.BrokerTestPerson, result)
	if status, code, text := remove("v2", control.ID, "bob"); status != http.StatusNoContent {
		t.Errorf("remove the empty document that nothing points at: %d %s %q, want 204", status, code, text)
	}
}
