//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARenameDoesTheSameAtBothAddressesOfADocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAddressRig(t)
	walked := func(address string) []string {
		issue := apitest.TitleIssue(t, rig.Handler, "A document renamed at two addresses")
		owner := "/api/v1/issues/" + issue.Key
		document := apitest.UploadDocument(t, rig.Handler, owner, "Lauch notes", "# Notes\n").Artifact
		taken := apitest.UploadDocument(t, rig.Handler, owner, "Other notes", "# Other\n").Artifact
		names := strings.NewReplacer("/api/v2/"+address, "its-address", document.ID, "its-id", taken.ID, "the-other-id", issue.Key, "its-issue", "-at-"+address, "")
		route, path, key := "PATCH /api/v2/"+address+"/{id}", "/api/v2/"+address+"/"+document.ID, "rename-at-"+address
		rename := func(body map[string]any, key string) func(string) *httptest.ResponseRecorder {
			return func(path string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, path, body, "alice", key)
			}
		}
		byMember := func(login, name string) func(string) *httptest.ResponseRecorder {
			return func(path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path, map[string]any{"name": name}, login)
			}
		}
		bySession := func(body map[string]any) func(string) *httptest.ResponseRecorder {
			return func(path string) *httptest.ResponseRecorder {
				return apitest.SessionRequest(t, rig.Handler, http.MethodPatch, path, body)
			}
		}
		named := func(want string) {
			t.Helper()
			if stored := readArtifact(t, rig.Handler, document.ID); stored.Name != want || stored.Slug != document.Slug {
				t.Fatalf("the document at %s = %q under the slug %s, want %q under %s", address, stored.Name, stored.Slug, want, document.Slug)
			}
		}
		seen := rig.Walk(t, route, path, names, []testserver.AddressStep{
			{What: "a person renames it", Status: http.StatusOK, Send: rename(map[string]any{"name": "Launch notes"}, key)},
			{What: "the same request under the same key", Status: http.StatusOK, Send: rename(map[string]any{"name": "Launch notes"}, key)},
			{What: "another name under the same key", Status: http.StatusUnprocessableEntity, Code: "KEY_REUSED", Send: rename(map[string]any{"name": "Launch day"}, key)},
			{What: "a name that another document holds", Status: http.StatusConflict, Code: "ARTIFACT_NAME_TAKEN", Send: rename(map[string]any{"name": "Other notes"}, "")},
			{What: "a query that the route does not take", Status: http.StatusBadRequest, Code: "INVALID_QUERY", Send: func(path string) *httptest.ResponseRecorder {
				return rename(map[string]any{"name": "Asked notes"}, "")(path + "?version=1")
			}},
			{What: "a session that names nobody", Status: http.StatusBadRequest, Code: "ACTOR_KIND", Send: bySession(map[string]any{"name": "Nobody's notes"})},
			{What: "a session that names a person as the writer", Status: http.StatusBadRequest, Code: "ACTOR_KIND", Send: bySession(map[string]any{"name": "Alice's notes", "actor": map[string]any{"kind": "user", "id": "alice"}})},
			{What: "a restricted member whom the project does not name", Status: http.StatusNotFound, Code: "ARTIFACT_NOT_FOUND", Send: byMember(apitest.UnlistedPerson, "Unseen notes")},
		})
		named("Launch notes")
		seen = append(seen, rig.Walk(t, route, path, names, []testserver.AddressStep{
			{What: "a restricted member whom the project names", Status: http.StatusOK, Send: byMember(apitest.AccessRestricted, "A limited member's notes")},
		})...)
		named("A limited member's notes")
		seen = append(seen, rig.Walk(t, route, path, names, []testserver.AddressStep{
			{What: "a session renames it and sends a member that no route declares", Status: http.StatusOK,
				Send: bySession(map[string]any{"name": "A session's notes", "actor": apitest.SessionActor(), "colour": "red"})},
		})...)
		named("A session's notes")
		apitest.MarkDeleted(t, rig.Database, document.ID, 1)
		return append(seen, rig.Walk(t, route, path, names, []testserver.AddressStep{
			{What: "the first request again, after the document was deleted", Status: http.StatusOK, Send: rename(map[string]any{"name": "Launch notes"}, key)},
			{What: "a new name after the document was deleted", Status: http.StatusGone, Code: "ARTIFACT_DELETED", Send: rename(map[string]any{"name": "Late notes"}, "")},
		})...)
	}
	testserver.RequireAlike(t, walked("artifacts"), walked("documents"))
}

func TestARemovalDoesTheSameAtBothAddressesOfADocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAddressRig(t)
	walked := func(address string) []string {
		issue := apitest.TitleIssue(t, rig.Handler, "A document removed at two addresses")
		owner := "/api/v1/issues/" + issue.Key
		untouched := apitest.EmptyDocument(t, rig.Handler, issue.Key, "Untouched notes")
		limited := apitest.EmptyDocument(t, rig.Handler, issue.Key, "A limited member's notes")
		written := apitest.UploadDocument(t, rig.Handler, owner, "Written notes", "# Written\n").Artifact
		names := strings.NewReplacer("/api/v2/"+address, "its-address", untouched.ID, "its-id", written.ID, "the-written-id", limited.ID, "the-limited-id", issue.Key, "its-issue", "-at-"+address, "")
		route, key := "DELETE /api/v2/"+address+"/{id}", "remove-at-"+address
		removeBy := func(login, key string) func(string) *httptest.ResponseRecorder {
			return func(path string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodDelete, path, nil, login, key)
			}
		}
		remove := func(key string) func(string) *httptest.ResponseRecorder { return removeBy("alice", key) }
		seen := rig.Walk(t, route, "/api/v2/"+address+"/"+written.ID, names, []testserver.AddressStep{
			{What: "a document that holds text", Status: http.StatusConflict, Code: "ARTIFACT_NOT_UNTOUCHED", Send: remove("")},
		})
		seen = append(seen, rig.Walk(t, route, "/api/v2/"+address+"/"+limited.ID, names, []testserver.AddressStep{
			{What: "a restricted member whom the project does not name", Status: http.StatusNotFound, Code: "ARTIFACT_NOT_FOUND", Send: removeBy(apitest.UnlistedPerson, "")},
			{What: "a restricted member whom the project names", Status: http.StatusNoContent, Send: removeBy(apitest.AccessRestricted, "")},
		})...)
		seen = append(seen, rig.Walk(t, route, "/api/v2/"+address+"/"+untouched.ID, names, []testserver.AddressStep{
			{What: "a session", Status: http.StatusForbidden, Code: "OAUTH_SCOPE_REQUIRED", Send: func(path string) *httptest.ResponseRecorder {
				return apitest.SessionRequest(t, rig.Handler, http.MethodDelete, path, map[string]any{"actor": apitest.SessionActor()})
			}},
			{What: "a person removes it", Status: http.StatusNoContent, Send: remove(key)},
			{What: "the same request under the same key", Status: http.StatusNoContent, Send: remove(key)},
			{What: "the same request with no key", Status: http.StatusNotFound, Code: "ARTIFACT_NOT_FOUND", Send: remove("")},
		})...)
		assertNoRowNamesTheDocument(t, rig.Database, untouched.ID)
		return seen
	}
	testserver.RequireAlike(t, walked("artifacts"), walked("documents"))
}

func TestAKeyOfOneAddressOfADocumentIsNoKeyOfTheOther(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAddressRig(t)
	for _, order := range [][2]string{{"artifacts", "documents"}, {"documents", "artifacts"}} {
		issue := apitest.TitleIssue(t, rig.Handler, "A key sent to "+order[0]+" and then to "+order[1])
		document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "Lauch notes", "# Notes\n").Artifact
		send := func(address string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, "/api/v2/"+address+"/"+document.ID, map[string]any{"name": "Launch notes"}, "alice", "one-key-from-"+order[0])
		}
		apitest.RequireTaken(t, "the first request", send(order[0]), http.StatusOK)
		if second := send(order[1]); second.Code != http.StatusUnprocessableEntity || apitest.GateRefusalOf(second).Code != "KEY_REUSED" {
			t.Errorf("the key of a rename at /%s, sent to /%s: status=%d body=%s, want 422 KEY_REUSED", order[0], order[1], second.Code, second.Body.String())
		}
		var types []string
		for _, event := range readIssueEvents(t, rig.Handler, issue.Key) {
			types = append(types, event.Type)
		}
		if renames := len(slices.DeleteFunc(types, func(name string) bool { return name != "artifact.renamed" })); renames != 1 {
			t.Errorf("the two requests wrote %d artifact.renamed events, want one", renames)
		}
	}
}
