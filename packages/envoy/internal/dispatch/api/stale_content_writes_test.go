package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// earlierPageBuild is the build an earlier page names, one of a release before the
// document-delete capability (contracts.DispatchWebBuildHeader).
const earlierPageBuild = "/assets/index-earlier.js"

// currentPageBuild is the build a page of this release names, beside the capability.
const currentPageBuild = "/assets/index-current.js"

// pageRequest is dispatchRequest from a page: build is the build it names, "" for a caller that
// names none, as an agent and the command line do, and capable is whether it names the
// document-delete capability.
func pageRequest(t *testing.T, handler http.Handler, method, target string, body any, build string, capable bool) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice")
	if build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
	}
	if capable {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// staleContentCaller is one kind of caller of a content write, and the 409 its write gets when it
// was made at a count of deletes other than the document's.
type staleContentCaller struct {
	name, build string
	capable     bool
	code, words string
}

// staleContentCallers are a page that names the capability, a caller that names no build (an
// agent, the command line) and an earlier page.
var staleContentCallers = []staleContentCaller{
	{name: "a page with the capability", build: currentPageBuild, capable: true, code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "a caller that names no build", code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "an earlier page", build: earlierPageBuild, code: "EARLIER_PAGE_REFUSED", words: docs.EarlierPageRefusedMessage},
}

// listsStaleContentRefusals fails t unless the committed /api/v2 document lists both 409s of a
// write at another count in operation's x-refusal-codes.
func listsStaleContentRefusals(t *testing.T, committed openAPIDocumentForTest, method, operation string) {
	t.Helper()
	for _, code := range []string{"DOCUMENT_DELETED_SINCE_READ", "EARLIER_PAGE_REFUSED"} {
		if listed := committed.Paths[operation][strings.ToLower(method)].RefusalCodes[code]; listed != float64(http.StatusConflict) {
			t.Errorf("%s %s lists %s at %v in its x-refusal-codes, want 409", method, operation, code, listed)
		}
	}
}

// newBrokenTestHookServer is newBrokenTestServer with the safe delete's test hooks mounted, so a
// row marks and clears a document's delete (POST /api/v1/artifacts/{id}/_test/delete-mark) and
// then rebuilds a history that does not load.
func newBrokenTestHookServer(t *testing.T) (http.Handler, *store.Store, *invalidLoadOnceStore) {
	t.Helper()
	var broken *invalidLoadOnceStore
	handler, database, _ := newTestServer(t, testServerOptions{
		settle:    time.Hour,
		testHooks: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, broken
}

// A rebuild from markdown the caller supplied writes that markdown as the whole document. One
// that names no count of deletes is made at 0: stored on a document never deleted, and refused
// 409 on one deleted and restored, with nothing written, at /api/v1 and at /api/v2, whose
// operation in the committed document lists both codes: DOCUMENT_DELETED_SINCE_READ for a page
// that names the capability and for a caller that names no build, EARLIER_PAGE_REFUSED for an
// earlier page.
func TestARebuildAtAnotherCountIsRefused409(t *testing.T) {
	t.Parallel()
	handler, database, broken := newBrokenTestHookServer(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	paths := []string{"/api/v1/artifacts/" + document.ID + "/rebuild", "/api/v2/artifacts/" + document.ID + "/rebuilds"}
	storedText := func(t *testing.T) string {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read the document: %d %s, want 200", read.Code, read.Body.String())
		}
		return decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, read).Markdown
	}
	versions := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from artifact_versions where artifact_id = $1`, document.ID).Scan(&count); err != nil {
			t.Fatalf("count the document's versions: %v", err)
		}
		return count
	}

	for _, path := range paths {
		markdown := "Notes, rebuilt at count 0 through " + path + ".\n"
		broken.failNextLoad(document.ID)
		if rebuilt := pageRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": markdown}, currentPageBuild, true); rebuilt.Code != http.StatusOK {
			t.Fatalf("the rebuild at %s of a document never deleted answered %d %s, want 200", path, rebuilt.Code, rebuilt.Body.String())
		}
		if after := storedText(t); !strings.Contains(after, strings.TrimSpace(markdown)) {
			t.Fatalf("after the rebuild at %s the document reads %q, want the markdown it sent", path, after)
		}
	}

	markDeletedAndRestored(t, handler, database, document.ID)
	before, beforeVersions := storedText(t), versions(t)
	for _, path := range paths {
		for _, caller := range staleContentCallers {
			broken.failNextLoad(document.ID)
			refused := pageRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "Notes, rewritten by " + caller.name + ".\n"}, caller.build, caller.capable)
			if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != caller.code || text != caller.words {
				t.Fatalf("the rebuild at %s from %s answered %d %s, want 409 %s with the words its caller shows", path, caller.name, refused.Code, refused.Body.String(), caller.code)
			}
			if after, afterVersions := storedText(t), versions(t); after != before || afterVersions != beforeVersions {
				t.Fatalf("the refused rebuild at %s from %s left %q in %d versions, want %q in %d as they stood", path, caller.name, after, afterVersions, before, beforeVersions)
			}
		}
	}
	var committed openAPIDocumentForTest
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	listsStaleContentRefusals(t, committed, http.MethodPost, "/api/v2/artifacts/{id}/rebuilds")
}

// pageWriteState is what a document's stored history holds: the version its updates stand at and
// how many updates it holds. Every write of document text appends an update, so two reads of it
// tell whether a write landed. A version is left out: the settlement a write leaves owed writes
// one of its own, at any time after that write, and would read as the next write's.
type pageWriteState struct {
	head    int64
	updates int
}

func readPageWriteState(t *testing.T, database *store.Store, artifactID string) pageWriteState {
	t.Helper()
	var state pageWriteState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), count(*) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&state.head, &state.updates); err != nil {
		t.Fatalf("read the stored document %s: %v", artifactID, err)
	}
	return state
}

// markDeletedAndRestored deletes and restores the document through the safe delete's hook, which
// leaves it live at one delete.
func markDeletedAndRestored(t *testing.T, handler http.Handler, database *store.Store, artifactID string) {
	t.Helper()
	for _, action := range []string{"mark", "clear"} {
		path := "/api/v1/artifacts/" + artifactID + "/_test/delete-mark"
		if answer := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice"); answer.Code != http.StatusNoContent {
			t.Fatalf("the delete hook's %s of %s answered %d %s, want 204", action, artifactID, answer.Code, answer.Body.String())
		}
	}
	if mark := readDeleteMark(t, database, artifactID); mark.count != 1 || mark.deletedAt != "" {
		t.Fatalf("after the delete and the restore %s's mark is %+v, want the live document at one delete", artifactID, mark)
	}
}

// Every route but the rebuild whose write stores content its caller sent - an edit batch by id
// and by an issue's or a project's slug, an upload over a document and an ask's reword - takes a
// write that names no count of deletes as made at 0: stored on a document never deleted, and
// refused 409 on one deleted and restored, with
// nothing stored, at /api/v1 and at /api/v2, each of whose operations lists both codes in the
// committed document: DOCUMENT_DELETED_SINCE_READ for a page that names the capability and for a
// caller that names no build, EARLIER_PAGE_REFUSED for an earlier page. An accepted suggestion
// applies text the server already holds, so it is stored on the deleted and restored document
// from an earlier page and from a caller that names no build alike.
func TestEveryRouteOfCallerContentRefusesAWriteAtAnotherCount(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, askID := seedBlockAsk(t, handler, "Writes at a count of deletes", "a1", askBlock, "Which one?")
	spec := issue.PrimaryArtifactID
	notes := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n").ID
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]string{
		"name": "project-notes.md", "content": "Project notes.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	projectNotes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	var committed openAPIDocumentForTest
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}

	// Each route's body takes the words of its write, so no two of its writes send the same
	// content.
	routes := []struct {
		name, method, path, operation, document string
		body                                    func(words string) any
		stored                                  int
	}{
		{
			name: "an edit batch at /api/v1", method: http.MethodPost, path: "/api/v1/artifacts/" + spec + "/edits", document: spec,
			body: func(words string) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added at v1, " + words + "."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an edit batch at /api/v2", method: http.MethodPost, path: "/api/v2/artifacts/" + spec + "/edits", document: spec,
			operation: "/api/v2/artifacts/{id}/edits",
			body: func(words string) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added at v2, " + words + "."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an edit batch to an issue's document by its slug at /api/v1", method: http.MethodPost,
			path: "/api/v1/issues/" + issue.Key + "/artifacts/spec/edits", document: spec,
			body: func(words string) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added by slug, " + words + "."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an edit batch to a project's document by its slug at /api/v1", method: http.MethodPost,
			path: "/api/v1/projects/TEST/artifacts/project-notes-md/edits", document: projectNotes,
			body: func(words string) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added to the project by slug, " + words + "."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an upload over a document at /api/v1", method: http.MethodPost, path: "/api/v1/issues/" + issue.Key + "/artifacts", document: notes,
			body: func(words string) any {
				return map[string]string{"name": "notes.md", "content": "Notes, uploaded at v1, " + words + ".\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a document at /api/v2", method: http.MethodPost, path: "/api/v2/issues/" + issue.Key + "/artifacts", document: notes,
			operation: "/api/v2/issues/{key}/artifacts",
			body: func(words string) any {
				return map[string]string{"name": "notes.md", "content": "Notes, uploaded at v2, " + words + ".\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a project document at /api/v1", method: http.MethodPost, path: "/api/v1/projects/TEST/artifacts", document: projectNotes,
			body: func(words string) any {
				return map[string]string{"name": "project-notes.md", "content": "Project notes, uploaded at v1, " + words + ".\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a project document at /api/v2", method: http.MethodPost, path: "/api/v2/projects/TEST/artifacts", document: projectNotes,
			operation: "/api/v2/projects/{key}/artifacts",
			body: func(words string) any {
				return map[string]string{"name": "project-notes.md", "content": "Project notes, uploaded at v2, " + words + ".\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an ask's reword at /api/v1", method: http.MethodPatch, path: "/api/v1/asks/" + askID, document: spec,
			body:   func(words string) any { return map[string]string{"question": "Which one, at v1, " + words + "?"} },
			stored: http.StatusOK,
		},
		{
			name: "an ask's reword at /api/v2", method: http.MethodPatch, path: "/api/v2/asks/" + askID, document: spec,
			operation: "/api/v2/asks/{id}",
			body:      func(words string) any { return map[string]string{"question": "Which one, at v2, " + words + "?"} },
			stored:    http.StatusOK,
		},
	}

	for _, route := range routes {
		t.Run(route.name+"/to a document never deleted", func(t *testing.T) {
			before := readPageWriteState(t, database, route.document)
			written := pageRequest(t, handler, route.method, route.path, route.body("at count 0"), currentPageBuild, true)
			if written.Code != route.stored {
				t.Fatalf("the write answered %d %s, want %d", written.Code, written.Body.String(), route.stored)
			}
			if after := readPageWriteState(t, database, route.document); after == before {
				t.Fatalf("the write left the document at %+v, want it stored", after)
			}
		})
	}

	markDeletedAndRestored(t, handler, database, spec)
	markDeletedAndRestored(t, handler, database, notes)
	markDeletedAndRestored(t, handler, database, projectNotes)
	for _, route := range routes {
		for _, caller := range staleContentCallers {
			t.Run(route.name+"/"+caller.name+" to a document deleted and restored", func(t *testing.T) {
				before := readPageWriteState(t, database, route.document)
				refused := pageRequest(t, handler, route.method, route.path, route.body("from "+caller.name), caller.build, caller.capable)
				if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != caller.code || text != caller.words {
					t.Fatalf("the write answered %d %s, want 409 %s with the words its caller shows", refused.Code, refused.Body.String(), caller.code)
				}
				if after := readPageWriteState(t, database, route.document); after != before {
					t.Fatalf("the refused write left the document at %+v, want %+v as it stood", after, before)
				}
			})
		}
		if route.operation != "" {
			listsStaleContentRefusals(t, committed, route.method, route.operation)
		}
	}

	// suggest anchors a suggestion on quote in the spec, from a caller that names no build, and
	// answers the comment's id.
	suggest := func(t *testing.T, quote, replaceWith string) string {
		t.Helper()
		created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": replaceWith}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", quote, created.Code, created.Body.String())
		}
		return decodeBody[model.Comment](t, created).ID
	}
	// Each version's accept of its own suggestion; the v2 suggestion quotes the text the v1 accept
	// wrote.
	for _, accept := range []struct {
		name, quote, replaceWith, method, build string
		path                                    func(comment string) string
		body                                    any
	}{
		{
			name: "a suggestion's accept at /api/v1 from an earlier page", quote: "Context", replaceWith: "Background",
			method: http.MethodPost, build: earlierPageBuild,
			path: func(comment string) string { return "/api/v1/comments/" + comment + "/accept" }, body: map[string]any{},
		},
		{
			name: "a suggestion's accept at /api/v2 from a caller that names no build", quote: "Background", replaceWith: "Setting",
			method: http.MethodPut,
			path:   func(comment string) string { return "/api/v2/comments/" + comment + "/state" }, body: map[string]string{"state": "accepted"},
		},
	} {
		t.Run(accept.name, func(t *testing.T) {
			comment := suggest(t, accept.quote, accept.replaceWith)
			before := readPageWriteState(t, database, spec)
			accepted := pageRequest(t, handler, accept.method, accept.path(comment), accept.body, accept.build, false)
			if accepted.Code != http.StatusOK {
				t.Fatalf("the accept answered %d %s, want 200", accepted.Code, accepted.Body.String())
			}
			if after := readPageWriteState(t, database, spec); after == before {
				t.Fatalf("the accept left the document at %+v, want it stored", after)
			}
		})
	}
}
