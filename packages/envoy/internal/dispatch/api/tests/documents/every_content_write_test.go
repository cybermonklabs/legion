//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newPageRequest(t *testing.T, method, target string, body any, build string, capable bool) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, method, target, body, "alice")
	if build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
	}
	if capable {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	}
	return request
}

func pageRequest(t *testing.T, handler http.Handler, method, target string, body any, build string, capable bool) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newPageRequest(t, method, target, body, build, capable))
	return response
}

type staleContentCaller struct {
	name, build string
	capable     bool
	code, words string
}

var staleContentCallers = []staleContentCaller{
	{name: "a page with the capability", build: apitest.CurrentPageBuild, capable: true, code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "a caller that names no build", code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "an earlier page", build: apitest.EarlierPageBuild, code: "EARLIER_PAGE_REFUSED", words: docs.EarlierPageRefusedMessage},
}

func namesBothCounts(words string, sent, document int64) bool {
	return regexp.MustCompile(fmt.Sprintf(`\bdelete_count %d\b`, sent)).MatchString(words) &&
		regexp.MustCompile(fmt.Sprintf(`\bcount of deletes is %d\b`, document)).MatchString(words)
}

func (caller staleContentCaller) refusal(sent, document int64) (status int, code string, says func(string) bool) {
	if sent > document && caller.build != apitest.EarlierPageBuild {
		return http.StatusBadRequest, "DELETE_COUNT_NOT_READ", func(words string) bool { return namesBothCounts(words, sent, document) }
	}
	return http.StatusConflict, caller.code, func(words string) bool { return words == caller.words }
}

func markDeletedAndRestored(t *testing.T, handler http.Handler, database *store.Store, artifactID string, want int64) {
	t.Helper()
	for _, action := range []string{"mark", "clear"} {
		writeDeleteMark(t, handler, artifactID, action)
	}
	if mark := apitest.ReadDeleteMark(t, database, artifactID); mark.Count != want || mark.DeletedAt != "" {
		t.Fatalf("after the delete and the restore %s's mark is %+v, want the live document at %d deletes", artifactID, mark, want)
	}
}

func writeDeleteMark(t *testing.T, handler http.Handler, artifactID, action string) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/_test/delete-mark"
	if answer := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice"); answer.Code != http.StatusNoContent {
		t.Fatalf("the delete hook's %s of %s answered %d %s, want 204", action, artifactID, answer.Code, answer.Body.String())
	}
}

func newBrokenTestHookServer(t *testing.T) (http.Handler, *store.Store, core.Deps, *apitest.InvalidLoadOnceStore) {
	t.Helper()
	var broken *apitest.InvalidLoadOnceStore
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle:            time.Hour,
		TestHooks:         true,
		DocumentTestHooks: true,
		Rooms:             roombus.None(),
		Persistence: func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, deps, broken
}

func seedBlockAskNow(t *testing.T, handler http.Handler, deps core.Deps, title, blockID, markdown, question string) (issueKey, spec, askID string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "Context\n")
	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	documents.SettleNow(issue.PrimaryArtifactID)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, question)
	return issue.Key, issue.PrimaryArtifactID, apitest.BlockAskID(t, handler, issue.Key, blockID)
}

type contentWriteFixture struct {
	t                   *testing.T
	handler             http.Handler
	database            *store.Store
	deps                core.Deps
	broken              *apitest.InvalidLoadOnceStore
	issue, askID        string
	spec                string
	notes, projectNotes model.Artifact
	counts              map[string]int64
	written             int
	committed           apitest.OpenAPIDocumentForTest
}

func newContentWriteFixture(t *testing.T) *contentWriteFixture {
	t.Helper()
	handler, database, deps, broken := newBrokenTestHookServer(t)
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, spec, askID := seedBlockAskNow(t, handler, deps, "Writes at a count of deletes", "a1", askBlock, "Which one?")
	f := &contentWriteFixture{
		t: t, handler: handler, database: database, deps: deps, broken: broken, issue: issue, askID: askID,
		spec:         spec,
		notes:        testserver.CreateIssueDocument(t, handler, issue, "notes.md", "Notes.\n"),
		projectNotes: apitest.UploadDocument(t, handler, "/api/v1/projects/TEST", "project-notes.md", "Project notes.\n").Artifact,
	}
	f.counts = map[string]int64{f.spec: 0, f.notes.ID: 0, f.projectNotes.ID: 0}
	if err := json.Unmarshal(testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest), &f.committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	return f
}

func (f *contentWriteFixture) words() string {
	f.written++
	return fmt.Sprintf("Wrote w%03d", f.written)
}

type contentWriteRoute struct {
	name, operation, method string
	document                string
	stored                  int
	rebuild                 bool
	path                    string
	body                    func(words string) map[string]any
}

func (f *contentWriteFixture) routes() []contentWriteRoute {
	insert := func(words string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": words + "."}}}
	}
	upload := func(name, prefix string) func(string) map[string]any {
		return func(words string) map[string]any {
			return map[string]any{"name": name, "content": prefix + " " + words + ".\n"}
		}
	}
	rebuild := func(words string) map[string]any { return map[string]any{"markdown": "Notes. " + words + ".\n"} }
	reword := func(words string) map[string]any { return map[string]any{"question": "Which one, " + words + "?"} }
	notes, project := f.notes, f.projectNotes
	return []contentWriteRoute{
		{name: "an edit batch at /api/v1", method: http.MethodPost, document: f.spec, stored: http.StatusOK,
			path: "/api/v1/artifacts/" + f.spec + "/edits", body: insert},
		{name: "an edit batch at /api/v2", method: http.MethodPost, document: f.spec, stored: http.StatusOK,
			operation: "/api/v2/artifacts/{id}/edits", path: "/api/v2/artifacts/" + f.spec + "/edits", body: insert},
		{name: "an edit batch by an issue document's slug", method: http.MethodPost, document: notes.ID, stored: http.StatusOK,
			path: "/api/v1/issues/" + f.issue + "/artifacts/" + notes.Slug + "/edits", body: insert},
		{name: "an edit batch by a project document's slug", method: http.MethodPost, document: project.ID, stored: http.StatusOK,
			path: "/api/v1/projects/TEST/artifacts/" + project.Slug + "/edits", body: insert},
		{name: "an upload over an issue document at /api/v1", method: http.MethodPost, document: notes.ID, stored: http.StatusCreated,
			path: "/api/v1/issues/" + f.issue + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over an issue document at /api/v2", method: http.MethodPost, document: notes.ID, stored: http.StatusCreated,
			operation: "/api/v2/issues/{key}/artifacts", path: "/api/v2/issues/" + f.issue + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over a project document at /api/v1", method: http.MethodPost, document: project.ID, stored: http.StatusCreated,
			path: "/api/v1/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "an upload over a project document at /api/v2", method: http.MethodPost, document: project.ID, stored: http.StatusCreated,
			operation: "/api/v2/projects/{key}/artifacts", path: "/api/v2/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "a rebuild from markdown at /api/v1", method: http.MethodPost, document: notes.ID, stored: http.StatusOK, rebuild: true,
			path: "/api/v1/artifacts/" + notes.ID + "/rebuild", body: rebuild},
		{name: "a rebuild from markdown at /api/v2", method: http.MethodPost, document: notes.ID, stored: http.StatusOK, rebuild: true,
			operation: "/api/v2/artifacts/{id}/rebuilds", path: "/api/v2/artifacts/" + notes.ID + "/rebuilds", body: rebuild},
		{name: "a decision block's reword at /api/v1", method: http.MethodPatch, document: f.spec, stored: http.StatusOK,
			path: "/api/v1/asks/" + f.askID, body: reword},
		{name: "a decision block's reword at /api/v2", method: http.MethodPatch, document: f.spec, stored: http.StatusOK,
			operation: "/api/v2/asks/{id}", path: "/api/v2/asks/" + f.askID, body: reword},
	}
}

func (f *contentWriteFixture) Request(route contentWriteRoute, caller staleContentCaller, words string, count *int64) *http.Request {
	f.t.Helper()
	body := route.body(words)
	if count != nil {
		body["delete_count"] = *count
	}
	if route.rebuild {
		f.broken.FailNextLoad(route.document)
	}
	return newPageRequest(f.t, route.method, route.path, body, caller.build, caller.capable)
}

func (f *contentWriteFixture) Send(route contentWriteRoute, caller staleContentCaller, words string, count *int64) *httptest.ResponseRecorder {
	f.t.Helper()
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, f.Request(route, caller, words, count))
	return response
}

func (f *contentWriteFixture) Text(document string) string {
	f.t.Helper()
	if err := f.deps.Docs.Evict(context.Background(), document); err != nil {
		f.t.Fatalf("evict %s's room: %v", document, err)
	}
	read := apitest.DispatchRequest(f.t, f.handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		f.t.Fatalf("read %s's text: %d %s", document, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[core.ArtifactTextForTest](f.t, read).Markdown
}

func (f *contentWriteFixture) newestVersion(document string) string {
	f.t.Helper()
	return apitest.NewestVersionMarkdown(f.t, f.database, document)
}

func (f *contentWriteFixture) requireStored(what string, route contentWriteRoute, before apitest.PageWriteState, response *httptest.ResponseRecorder, words string) {
	f.t.Helper()
	if response.Code != route.stored {
		f.t.Fatalf("%s: %s answered %d %s, want %d", what, route.name, response.Code, response.Body.String(), route.stored)
	}
	if after := apitest.ReadPageWriteState(f.t, f.database, route.document); after == before {
		f.t.Fatalf("%s: %s left the document's history at %+v, want the write stored", what, route.name, after)
	}
	if text := f.Text(route.document); !strings.Contains(text, words) {
		f.t.Fatalf("%s: after %s the document reads %q, want %q in it", what, route.name, text, words)
	}
}

type contentWriteState struct {
	page              apitest.PageWriteState
	updates, versions int
	newest, text      string
}

func (f *contentWriteFixture) state(document string) contentWriteState {
	f.t.Helper()
	updates, versions, _ := apitest.DocumentMutationCounts(f.t, f.database, document)
	return contentWriteState{
		page: apitest.ReadPageWriteState(f.t, f.database, document), updates: updates, versions: versions,
		newest: f.newestVersion(document), text: f.Text(document),
	}
}

func (f *contentWriteFixture) requireRefused(what string, route contentWriteRoute, caller staleContentCaller, sent int64, before contentWriteState, response *httptest.ResponseRecorder) {
	f.t.Helper()
	if after := f.state(route.document); after != before {
		f.t.Fatalf("%s: %s from %s answered %d and left the document at %+v, want %+v as it stood: nothing of the write is in doc_updates, in the versions or in a room loaded from Postgres",
			what, route.name, caller.name, response.Code, after, before)
	}
	status, code, says := caller.refusal(sent, f.counts[route.document])
	if got, said := testserver.RefusalOf(f.t, response); response.Code != status || got != code || !says(said) {
		f.t.Fatalf("%s: %s from %s answered %d %s, want %d %s with the words its caller shows (a 400 names both counts)",
			what, route.name, caller.name, response.Code, response.Body.String(), status, code)
	}
}

func (f *contentWriteFixture) restore(documents ...string) {
	f.t.Helper()
	for _, document := range documents {
		f.counts[document]++
		markDeletedAndRestored(f.t, f.handler, f.database, document, f.counts[document])
	}
}

// Every write of a caller's content names the count of deletes it was made at, delete_count, on
// every route that stores one (each declared WritesContent: the edit batches, the uploads over a
// document, the rebuilds from markdown and a decision block's reword), from each caller: a page
// with the capability, a request that names no page build (the command line's form) and a page
// build without the capability. A write that names no count is made at 0: stored at count 0,
// refused at count 1. Stale - made at 0, sent once a delete and a restore (the safe delete's hook)
// raised the count to 1 - is refused 409 DOCUMENT_DELETED_SINCE_READ to the first two and 409
// EARLIER_PAGE_REFUSED to the earlier page. Above - naming a count one above the document's, at
// count 0 and at count 1, which no read printed - is refused 400 DELETE_COUNT_NOT_READ, with words
// that name both counts, to the first two and 409 EARLIER_PAGE_REFUSED to the earlier page. A
// refused write leaves the document's updates, its versions, its newest version and the text of a
// room loaded from Postgres as they stood; each /api/v2 operation lists the three codes. Current -
// made at 1 - is stored. Race: a write paused once its request is read, while a delete and a
// restore commit, is refused when it goes on and stores nothing, since its transaction reads the
// count under the lock the delete takes. An accepted suggestion applies text the server already
// holds, so a suggestion made at 0 is accepted at 1 by each caller and stored.
func TestEveryContentWriteNamesItsDeleteCount(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	count := func(n int64) *int64 { return &n }
	above := func(route contentWriteRoute, caller staleContentCaller) {
		t.Helper()
		sent := f.counts[route.document] + 1
		words, before := f.words(), f.state(route.document)
		f.requireRefused(fmt.Sprintf("above, naming count %d at count %d", sent, sent-1), route, caller, sent, before, f.Send(route, caller, words, count(sent)))
	}
	clauses := []string{"Alpha clause", "Beta clause", "Gamma clause"}
	for _, clause := range clauses {
		if written := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": clause + "."}},
		}, "alice"); written.Code != http.StatusOK {
			t.Fatalf("write %q into the spec: %d %s", clause, written.Code, written.Body.String())
		}
	}
	suggestions := make([]string, len(clauses))
	for index, clause := range clauses {
		created := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": clause},
			"suggestion": map[string]string{"replace_with": clause + " accepted"}, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", clause, created.Code, created.Body.String())
		}
		suggestions[index] = apitest.DecodeBody[model.Comment](t, created).ID
	}

	routes := f.routes()
	for _, route := range routes {
		for _, caller := range staleContentCallers {
			for _, made := range []*int64{nil, count(0)} {
				what := "made at 0 naming the count"
				if made == nil {
					what = "naming no count at count 0"
				}
				words, before := f.words(), apitest.ReadPageWriteState(t, f.database, route.document)
				f.requireStored(what+" from "+caller.name, route, before, f.Send(route, caller, words, made), words)
			}
			above(route, caller)
		}
	}

	f.restore(f.spec, f.notes.ID, f.projectNotes.ID)
	for _, route := range routes {
		for _, caller := range staleContentCallers {
			for _, made := range []*int64{count(0), nil} {
				what := "stale, made at 0"
				if made == nil {
					what = "naming no count at count 1"
				}
				words, before := f.words(), f.state(route.document)
				f.requireRefused(what, route, caller, 0, before, f.Send(route, caller, words, made))
			}
			above(route, caller)
			words, before := f.words(), apitest.ReadPageWriteState(t, f.database, route.document)
			f.requireStored("current, made at 1 from "+caller.name, route, before, f.Send(route, caller, words, count(f.counts[route.document])), words)
		}
		if route.operation != "" {
			for code, status := range map[string]int{
				"DOCUMENT_DELETED_SINCE_READ": http.StatusConflict, "EARLIER_PAGE_REFUSED": http.StatusConflict, "DELETE_COUNT_NOT_READ": http.StatusBadRequest,
			} {
				if listed := f.committed.Paths[route.operation][strings.ToLower(route.method)].RefusalCodes[code]; listed != float64(status) {
					t.Errorf("%s %s lists %s at %v in its x-refusal-codes, want %d", route.method, route.operation, code, listed, status)
				}
			}
		}
	}

	capable := staleContentCallers[0]
	for _, route := range routes {
		made := f.counts[route.document]
		words, before := f.words(), f.state(route.document)
		pause := "/api/v1/artifacts/" + route.document + "/_test/write-pauses/after-read"
		if armed := apitest.DispatchRequest(t, f.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
			t.Fatalf("arm the write pause of %s: %d %s", route.name, armed.Code, armed.Body.String())
		}
		request := f.Request(route, capable, words, count(made))
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			answered <- response
		}()
		if parked := apitest.DispatchRequest(t, f.handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !apitest.DecodeBody[apiMoveDocuments.WritePauseStateForTest](t, parked).Parked {
			t.Fatalf("%s did not park at after-read: %d %s", route.name, parked.Code, parked.Body.String())
		}
		f.restore(route.document)
		if released := apitest.DispatchRequest(t, f.handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
			t.Fatalf("release the write pause of %s: %d %s", route.name, released.Code, released.Body.String())
		}
		f.requireRefused("race, made at the count before a delete and a restore that committed while it waited", route, capable, made, before,
			testwait.Receive(t, "the paused "+route.name, answered))
	}

	for index, caller := range staleContentCallers {
		method, path, body := http.MethodPost, "/api/v1/comments/"+suggestions[index]+"/accept", any(map[string]any{})
		if caller.build == "" {
			method, path, body = http.MethodPut, "/api/v2/comments/"+suggestions[index]+"/state", map[string]string{"state": "accepted"}
		}
		before := apitest.ReadPageWriteState(t, f.database, f.spec)
		if accepted := pageRequest(t, f.handler, method, path, body, caller.build, caller.capable); accepted.Code != http.StatusOK {
			t.Fatalf("the accept from %s of a suggestion made at count 0 answered %d %s, want 200", caller.name, accepted.Code, accepted.Body.String())
		}
		if after := apitest.ReadPageWriteState(t, f.database, f.spec); after == before {
			t.Fatalf("the accept from %s left the spec's history at %+v, want it stored", caller.name, after)
		}
		if text := f.Text(f.spec); !strings.Contains(text, clauses[index]+" accepted") {
			t.Fatalf("after the accept from %s the spec reads %q, want the accepted text", caller.name, text)
		}
	}
}

// A write of a caller's content whose document a delete marks while the write waits after its
// first read (docs.WritePauseAfterRead) meets a document still deleted: every route of caller
// content answers 410 ARTIFACT_DELETED, as it answers a write sent after the delete, from every
// caller, and not the 409 its count's check would answer, since the count the write names is below
// the one the delete raised. Nothing of the write is in doc_updates, in a room loaded from Postgres
// once the document is restored, or in the newest version. The delete takes the document owner's
// lock (writeDeleteMarkHook), so each route reads the mark under the lock it writes under, before
// the count's check.
func TestAWriteWhoseDocumentIsDeletedWhileItWaitsIsToldItIsDeleted(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	for _, route := range f.routes() {
		for _, caller := range staleContentCallers {
			pause := "/api/v1/artifacts/" + route.document + "/_test/write-pauses/after-read"
			if armed := apitest.DispatchRequest(t, f.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
				t.Fatalf("arm the write pause of %s: %d %s", route.name, armed.Code, armed.Body.String())
			}
			current := f.counts[route.document]
			words, before := f.words(), apitest.ReadPageWriteState(t, f.database, route.document)
			request := f.Request(route, caller, words, &current)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				f.handler.ServeHTTP(response, request)
				answered <- response
			}()
			if parked := apitest.DispatchRequest(t, f.handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !apitest.DecodeBody[apiMoveDocuments.WritePauseStateForTest](t, parked).Parked {
				t.Fatalf("%s from %s did not park at after-read: %d %s", route.name, caller.name, parked.Code, parked.Body.String())
			}
			writeDeleteMark(t, f.handler, route.document, "mark")
			if released := apitest.DispatchRequest(t, f.handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
				t.Fatalf("release the write pause of %s: %d %s", route.name, released.Code, released.Body.String())
			}
			response := testwait.Receive(t, "the paused "+route.name, answered)
			after := apitest.ReadPageWriteState(t, f.database, route.document)
			writeDeleteMark(t, f.handler, route.document, "clear")
			f.counts[route.document]++
			if after != before {
				t.Fatalf("%s from %s answered %d and left the document's history at %+v, want %+v as it stood: nothing of the write is in doc_updates",
					route.name, caller.name, response.Code, after, before)
			}
			if text := f.Text(route.document); strings.Contains(text, words) {
				t.Fatalf("a room loaded from Postgres after %s from %s reads %q, holding the write", route.name, caller.name, text)
			}
			if version := f.newestVersion(route.document); strings.Contains(version, words) {
				t.Fatalf("the newest version after %s from %s holds the write: %q", route.name, caller.name, version)
			}
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusGone || code != "ARTIFACT_DELETED" {
				t.Errorf("%s made at %d from %s, whose document a delete marked while it waited, answered %d %s, want 410 ARTIFACT_DELETED",
					route.name, current, caller.name, response.Code, response.Body.String())
			}
		}
	}
}

// A write paused after its request is read holds nothing another write waits on, as the pause's
// purpose says (docs.WritePauseAfterRead): while a guarded edit is parked there, a second guarded
// edit of the same document takes the document's turn and is stored. The parked
// edit, released, then meets a document its token no longer matches.
func TestAPausedGuardedEditHoldsNoTurnOfItsDocument(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newBrokenTestHookServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	token := apitest.DecodeBody[core.ArtifactTextForTest](t, read).Token
	guarded := func(words string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
			"ops":          []map[string]string{{"op": "insert", "after": "end", "markdown": words}},
			"precondition": map[string]string{"document": token},
		}, "alice")
	}
	serve := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	pause := "/api/v1/artifacts/" + document.ID + "/_test/write-pauses/after-read"
	if armed := apitest.DispatchRequest(t, handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
		t.Fatalf("arm the write pause: %d %s", armed.Code, armed.Body.String())
	}
	first := serve(guarded("The parked edit."))
	if parked := apitest.DispatchRequest(t, handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !apitest.DecodeBody[apiMoveDocuments.WritePauseStateForTest](t, parked).Parked {
		t.Fatalf("the first guarded edit did not park: %d %s", parked.Code, parked.Body.String())
	}
	if second := testwait.Receive(t, "the second guarded edit, beside the parked one", serve(guarded("The edit beside it."))); second.Code != http.StatusOK {
		t.Fatalf("the second guarded edit answered %d %s, want 200", second.Code, second.Body.String())
	}
	if released := apitest.DispatchRequest(t, handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
		t.Fatalf("release the write pause: %d %s", released.Code, released.Body.String())
	}
	if code, _ := testserver.RefusalOf(t, testwait.Receive(t, "the released guarded edit", first)); code != "PRECONDITION_FAILED" {
		t.Fatalf("the released guarded edit answered %s, want PRECONDITION_FAILED: its token is the one the second edit changed", code)
	}
}

// The count of deletes rides beside the client's precondition and changes no check of it: an
// upload that names the document's token and its count is checked by the token and stored, as is
// a file's upload that names a count and no token (the file is checked by no token, and its
// version holds no document text the count could judge); and an edit whose precondition names
// neither token is refused 400 INVALID_PRECONDITION with or without a count, never applied as an
// edit no token guards.
func TestTheCountRidesBesideThePreconditionAndChangesNoCheckOfIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	markDeletedAndRestored(t, handler, database, document.ID, 1)

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	token := apitest.DecodeBody[core.ArtifactTextForTest](t, read).Token
	guarded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "Notes, guarded.\n", "precondition": map[string]string{"document": token}, "delete_count": 1,
	}, "alice")
	if guarded.Code != http.StatusCreated {
		t.Fatalf("an upload naming the document's token and its count answered %d %s, want 201", guarded.Code, guarded.Body.String())
	}

	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "data.bin"}, "data.bin", "application/octet-stream", []byte{1, 2, 3}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("the file's first upload answered %d %s, want 201", first.Code, first.Body.String())
	}
	replaced := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "data.bin", "delete_count": "1"}, "data.bin", "application/octet-stream", []byte{4, 5, 6}, "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("a file's upload naming a count and no token answered %d %s, want 201: the count is no token of the file", replaced.Code, replaced.Body.String())
	}

	before := apitest.ReadPageWriteState(t, database, document.ID)
	for _, body := range []map[string]any{
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, with the count."}}, "precondition": map[string]any{}, "delete_count": 1},
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, no count."}}, "precondition": map[string]any{}},
	} {
		edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", body, "alice")
		if code, _ := testserver.RefusalOf(t, edited); edited.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
			t.Fatalf("an edit whose precondition names neither token, %v, answered %d %s, want 400 INVALID_PRECONDITION", body, edited.Code, edited.Body.String())
		}
	}
	if after := apitest.ReadPageWriteState(t, database, document.ID); after != before {
		t.Fatalf("the refused edits left the document at %+v, want %+v as it stood", after, before)
	}
}

// A document whose stored tree is outside the Proof schema has no text to read, and its text read
// answers 409 DOC_SCHEMA; the only way to repair it is an upload of its whole text, which names the
// count of deletes it was made at, as every write of a caller's content does. So the refusal
// carries the document's count, as the text read does for every other document: the repair of a
// document deleted and restored names the count it read there and is stored, and one that names
// none is made at 0 and refused 409 DOCUMENT_DELETED_SINCE_READ, storing nothing.
func TestARepairOfARestoredDocumentOutsideTheSchemaNamesTheCountItsReadAnswers(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	markDeletedAndRestored(t, handler, database, document.ID, 1)
	seeded := apitest.ReadPageWriteState(t, database, document.ID)
	if broken := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/outside-schema", nil, "alice"); broken.Code != http.StatusNoContent {
		t.Fatalf("put the document outside the schema: %d %s", broken.Code, broken.Body.String())
	}
	apitest.PollUntil(t, 20*time.Second, "the write that put the document outside the schema stored", func() bool {
		return apitest.ReadPageWriteState(t, database, document.ID).Updates > seeded.Updates
	})

	read := pageRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, apitest.CurrentPageBuild, true)
	refused := apitest.DecodeBody[core.OutsideSchemaTextForTest](t, read)
	if read.Code != http.StatusConflict || refused.Code != "DOC_SCHEMA" || refused.DeleteCount == nil || *refused.DeleteCount != 1 {
		t.Fatalf("the text read of the document outside the schema answered %d %s, want 409 DOC_SCHEMA naming delete_count 1",
			read.Code, read.Body.String())
	}

	upload := func(body map[string]any) (int, string) {
		t.Helper()
		answered := pageRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", body, apitest.CurrentPageBuild, true)
		code, _ := testserver.RefusalOf(t, answered)
		return answered.Code, code
	}
	before := apitest.ReadPageWriteState(t, database, document.ID)
	if status, code := upload(map[string]any{"name": "notes.md", "content": "Notes, repaired with no count.\n"}); status != http.StatusConflict || code != "DOCUMENT_DELETED_SINCE_READ" {
		t.Fatalf("the repair naming no count answered %d %s, want 409 DOCUMENT_DELETED_SINCE_READ", status, code)
	}
	if after := apitest.ReadPageWriteState(t, database, document.ID); after != before {
		t.Fatalf("the refused repair left the document at %+v, want %+v as it stood", after, before)
	}
	if status, code := upload(map[string]any{"name": "notes.md", "content": "Notes, repaired.\n", "delete_count": *refused.DeleteCount}); status != http.StatusCreated {
		t.Fatalf("the repair naming the count its read answered answered %d %s, want 201", status, code)
	}
	repaired := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	if text := apitest.DecodeBody[core.ArtifactTextForTest](t, repaired); repaired.Code != http.StatusOK || text.Markdown != "Notes, repaired.\n" {
		t.Fatalf("after the repair the text read answered %d %s, want the repaired text", repaired.Code, repaired.Body.String())
	}
}

// A Rewrite is Dispatch's write, made from the decision block as it stands, so its detached run
// names the count of deletes its own transaction reads: the Rewrite of a decision block in a
// document deleted and restored (the safe delete's hook) is stored, and the route's own request,
// which answers 202 and writes nothing, reaches none of the document service's content writes.
func TestARewriteOfARestoredDocumentsAskStores(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{TestHooks: true})
	id := rig.UploadBlock(apitest.RewriteDocument("Wait."))
	document, _ := rig.BlockDocument(id)
	markDeletedAndRestored(t, rig.Handler, rig.Database, document, 1)
	const route = "POST /api/v2/asks/{id}/rewrites"
	before := contentWritesUnder(route, document)
	rig.Rewrite(id)
	if reason := rig.WaitRewrite(id, model.RewriteRewritten); reason != "" {
		t.Fatalf("the rewrite of the restored document's ask ended with %q", reason)
	}
	apitest.PollUntil(t, 20*time.Second, "a version of the restored document holding the rewrite", func() bool {
		return strings.Contains(apitest.NewestVersionMarkdown(t, rig.Database, document), "ship it today or wait for a fix")
	})
	if after := contentWritesUnder(route, document); after != before {
		t.Errorf("%s's own request reached %d content writes of the document service, want none", route, after-before)
	}
}
