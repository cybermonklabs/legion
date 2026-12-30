//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	code        string
}

var staleContentCallers = []staleContentCaller{
	{name: "a page with the capability", build: apitest.CurrentPageBuild, capable: true, code: "DOCUMENT_DELETED_SINCE_READ"},
	{name: "a caller that names no build", code: "DOCUMENT_DELETED_SINCE_READ"},
	{name: "an earlier page v44.1.0", build: "/assets/index-o2uqzBmx.js", code: "EARLIER_PAGE_REFUSED"},
	{name: "an earlier page F0", build: "/assets/index-BKXOxeNR.js", code: "EARLIER_PAGE_REFUSED"},
}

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
		Settle:    time.Hour,
		TestHooks: true,
		DocsTestOptions: apitest.DocsTestOptions{
			DocumentSocket:    true,
			DocumentTestHooks: true,
			Persistence: func(database *store.Store) docs.VersionedStore {
				broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
				return broken
			},
		},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	return handler, database, deps, broken
}

type contentWriteFixture struct {
	handler  http.Handler
	server   *httptest.Server
	database *store.Store
	docs     docs.API
	broken   *apitest.InvalidLoadOnceStore
}

func newContentWriteFixture(t *testing.T) contentWriteFixture {
	t.Helper()
	handler, database, deps, broken := newBrokenTestHookServer(t)
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	return contentWriteFixture{handler: handler, server: server, database: database, docs: deps.Docs, broken: broken}
}

type contentWriteRoute struct {
	name, method, pattern string
	stored                int
	rebuild               bool
	body                  func(name, words string) map[string]any
}

type contentWriteTarget struct {
	contentWriteRoute
	document, path, filename string
}

func contentWriteRoutes() []contentWriteRoute {
	insert := func(_, words string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": words + "."}}}
	}
	upload := func(name, words string) map[string]any {
		return map[string]any{"name": name, "content": "Notes. " + words + ".\n"}
	}
	rebuild := func(_, words string) map[string]any {
		return map[string]any{"markdown": "Notes. " + words + ".\n"}
	}
	reword := func(_, words string) map[string]any {
		return map[string]any{"question": "Which one, " + words + "?"}
	}
	return []contentWriteRoute{
		{name: "edit-by-id-v1", method: http.MethodPost, pattern: "/api/v1/artifacts/{id}/edits", stored: http.StatusOK, body: insert},
		{name: "edit-by-id-v2", method: http.MethodPost, pattern: "/api/v2/artifacts/{id}/edits", stored: http.StatusOK, body: insert},
		{name: "edit-by-issue-slug", method: http.MethodPost, pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits", stored: http.StatusOK, body: insert},
		{name: "edit-by-project-slug", method: http.MethodPost, pattern: "/api/v1/projects/{key}/artifacts/{slug}/edits", stored: http.StatusOK, body: insert},
		{name: "upload-issue-v1", method: http.MethodPost, pattern: "/api/v1/issues/{key}/artifacts", stored: http.StatusCreated, body: upload},
		{name: "upload-issue-v2", method: http.MethodPost, pattern: "/api/v2/issues/{key}/artifacts", stored: http.StatusCreated, body: upload},
		{name: "upload-project-v1", method: http.MethodPost, pattern: "/api/v1/projects/{key}/artifacts", stored: http.StatusCreated, body: upload},
		{name: "upload-project-v2", method: http.MethodPost, pattern: "/api/v2/projects/{key}/artifacts", stored: http.StatusCreated, body: upload},
		{name: "rebuild-v1", method: http.MethodPost, pattern: "/api/v1/artifacts/{id}/rebuild", stored: http.StatusOK, rebuild: true, body: rebuild},
		{name: "rebuild-v2", method: http.MethodPost, pattern: "/api/v2/artifacts/{id}/rebuilds", stored: http.StatusOK, rebuild: true, body: rebuild},
		{name: "reword-ask-v1", method: http.MethodPatch, pattern: "/api/v1/asks/{id}", stored: http.StatusOK, body: reword},
		{name: "reword-ask-v2", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", stored: http.StatusOK, body: reword},
	}
}

func (f contentWriteFixture) eachWriter(t *testing.T, run func(*testing.T, contentWriteTarget, staleContentCaller)) {
	t.Helper()
	for index, route := range contentWriteRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			project := fmt.Sprintf("WRITE%d", index)
			issue := apitest.CreateInteractionIssue(t, f.handler, project, "Writes at a count of deletes", "Context.\n").Key
			for index, caller := range staleContentCallers {
				t.Run(caller.name, func(t *testing.T) {
					doc := f.target(t, route, project, issue, fmt.Sprintf("notes-%d.md", index))
					run(t, doc, caller)
				})
			}
		})
	}
}

func (f contentWriteFixture) target(t *testing.T, route contentWriteRoute, project, issue, filename string) contentWriteTarget {
	t.Helper()
	key, owner := issue, "/api/v1/issues/"+issue
	if strings.Contains(route.pattern, "/projects/") {
		key, owner = project, "/api/v1/projects/"+project
	}
	markdown := "Notes.\n"
	blockID := strings.ToLower(project) + "-" + strings.TrimSuffix(filename, ".md")
	if route.method == http.MethodPatch {
		markdown += "\n:::ask{#" + blockID + " urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	}
	document := apitest.UploadDocument(t, f.handler, owner, filename, markdown).Artifact
	id := document.ID
	if route.method == http.MethodPatch {
		testserver.DocumentServiceIn(t, f.docs).SettleNow(document.ID)
		apitest.AwaitIndexedAskBlock(t, f.handler, document.ID, blockID, "Which one?")
		id = apitest.RequireBlockAsk(t, f.handler, issue, document.ID, blockID)
	}
	path := strings.NewReplacer("{key}", key, "{id}", id, "{slug}", document.Slug).Replace(route.pattern)
	return contentWriteTarget{contentWriteRoute: route, document: document.ID, path: path, filename: filename}
}

func (target contentWriteTarget) Request(t *testing.T, caller staleContentCaller, words string, count *int64) *http.Request {
	t.Helper()
	body := target.body(target.filename, words)
	if count != nil {
		body["delete_count"] = *count
	}
	return newPageRequest(t, target.method, target.path, body, caller.build, caller.capable)
}

func (f contentWriteFixture) prepareRebuild(t *testing.T, target contentWriteTarget) {
	t.Helper()
	f.evict(t, target.document)
	f.broken.FailNextLoad(target.document)
}

func (f contentWriteFixture) Send(t *testing.T, target contentWriteTarget, caller staleContentCaller, words string, count *int64) *httptest.ResponseRecorder {
	t.Helper()
	if target.rebuild {
		f.prepareRebuild(t, target)
		defer f.broken.TakeInvalid(target.document)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, target.Request(t, caller, words, count))
	return response
}

func (f contentWriteFixture) park(t *testing.T, target contentWriteTarget, caller staleContentCaller, words string, count *int64) func() *httptest.ResponseRecorder {
	t.Helper()
	pause := "/api/v1/artifacts/" + target.document + "/_test/write-pauses/after-read"
	if armed := apitest.DispatchRequest(t, f.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
		t.Fatalf("arm the write pause: %d %s", armed.Code, armed.Body.String())
	}
	request := target.Request(t, caller, words, count)
	ctx, cancel := context.WithCancel(request.Context())
	t.Cleanup(cancel)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request.WithContext(ctx))
		answered <- response
	}()
	if parked := apitest.DispatchRequest(t, f.handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !apitest.DecodeBody[api.WritePauseStateForTest](t, parked).Parked {
		t.Fatalf("the write did not park at after-read: %d %s", parked.Code, parked.Body.String())
	}
	return func() *httptest.ResponseRecorder {
		t.Helper()
		if target.rebuild {
			f.prepareRebuild(t, target)
			defer f.broken.TakeInvalid(target.document)
		}
		if released := apitest.DispatchRequest(t, f.handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK || !apitest.DecodeBody[api.WritePauseStateForTest](t, released).Parked {
			t.Fatalf("release the parked write: %d %s", released.Code, released.Body.String())
		}
		return testwait.Receive(t, "the paused "+target.name, answered)
	}
}

func (f contentWriteFixture) evict(t *testing.T, document string) {
	t.Helper()
	if err := f.docs.Evict(t.Context(), document); err != nil {
		t.Fatalf("evict %s's room: %v", document, err)
	}
}

func (f contentWriteFixture) text(t *testing.T, document string) string {
	t.Helper()
	f.evict(t, document)
	read := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read %s's text: %d %s", document, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[core.ArtifactTextForTest](t, read).Markdown
}

func (f contentWriteFixture) deleteWritten(t *testing.T, document string, want int64) {
	t.Helper()
	if mark := apitest.ReadDeleteMark(t, f.database, document); mark.Held != (want > 1) || mark.Count != want-1 || mark.DeletedAt != "" || mark.DeletedBy != "" {
		t.Fatalf("before DELETE, %s has a delete mark %+v, want a live document at %d deletes", document, mark, want-1)
	}
	if state := readPageWriteState(t, f.database, document); state.updates == 0 {
		t.Fatalf("before DELETE, %s has no stored document updates", document)
	}
	apitest.RemovedDocument(t, f.handler, document)
	if mark := apitest.ReadDeleteMark(t, f.database, document); mark.Count != want || mark.DeletedAt == "" || mark.DeletedBy != "alice" {
		t.Fatalf("after DELETE, %s has a delete mark %+v, want count %d and marked deleted by alice", document, mark, want)
	}
}

func (f contentWriteFixture) restoreWritten(t *testing.T, document string, want int64) {
	t.Helper()
	apitest.RestoredDocument(t, f.handler, document)
	if mark := apitest.ReadDeleteMark(t, f.database, document); mark.Count != want || mark.DeletedAt != "" || mark.DeletedBy != "" {
		t.Fatalf("after POST restores, %s has a delete mark %+v, want count %d and live", document, mark, want)
	}
	if state := readPageWriteState(t, f.database, document); state.updates == 0 {
		t.Fatalf("after POST restores, %s has no stored document updates", document)
	}
}

func newestVersionMarkdown(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, document).Scan(&markdown); err != nil {
		t.Fatalf("read %s's newest version: %v", document, err)
	}
	return markdown
}

func (f contentWriteFixture) requireStored(t *testing.T, what, document string, before pageWriteState, response *httptest.ResponseRecorder, status int, words string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s answered %d %s, want %d", what, response.Code, response.Body.String(), status)
	}
	if after := readPageWriteState(t, f.database, document); after.head <= before.head {
		t.Fatalf("%s left the document's history at %+v, want the write stored after %+v", what, after, before)
	}
	if text := f.text(t, document); !strings.Contains(text, words) {
		t.Fatalf("%s: the document reads %q, want %q in it", what, text, words)
	}
}

type contentUpdateSnapshot struct {
	pageWriteState
	bytes string
}

func (f contentWriteFixture) updateSnapshot(t *testing.T, document string) contentUpdateSnapshot {
	t.Helper()
	var snapshot contentUpdateSnapshot
	if err := f.database.Pool.QueryRow(t.Context(), `
		select coalesce(max(version), 0), count(*), coalesce(string_agg(encode(update, 'hex'), ',' order by version), '')
		from doc_updates where artifact_id = $1
	`, document).Scan(&snapshot.head, &snapshot.updates, &snapshot.bytes); err != nil {
		t.Fatalf("read the document's stored updates: %v", err)
	}
	return snapshot
}

func (f contentWriteFixture) checkUnchangedUpdates(t *testing.T, what, document string, before contentUpdateSnapshot, response *httptest.ResponseRecorder) {
	t.Helper()
	if after := f.updateSnapshot(t, document); after != before {
		t.Errorf("%s answered %d and changed doc_updates from %+v to %+v (update bytes changed=%t): nothing of the write is in doc_updates",
			what, response.Code, before.pageWriteState, after.pageWriteState, after.bytes != before.bytes)
	}
}

func (f contentWriteFixture) checkAbsentText(t *testing.T, what, document, words string, count int64) {
	t.Helper()
	if version := newestVersionMarkdown(t, f.database, document); strings.Contains(version, words) {
		t.Errorf("%s: the newest version holds the write: %q", what, version)
	}
	f.evict(t, document)
	wsURL := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/ws/doc/" + document + "?" + apitest.DeleteCheckPage(true, strconv.FormatInt(count, 10)).Encode()
	peer := docstest.Dial(t, wsURL, http.Header{"X-Dispatch-User": {"alice"}}, document, crdt.New())
	defer peer.Close()
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the fresh room for its document: %v", err)
	}
	state := testwait.Receive(t, "the fresh room's sync response", peer.Answers)
	room, err := docspeer.AnswerDoc(state)
	if err != nil {
		t.Fatalf("decode the room loaded from Postgres: %v", err)
	}
	text := apitest.RenderDocument(t, room)
	if !strings.Contains(text, "Notes.") {
		t.Fatalf("the fresh room must return the fixture's original paragraph; got %q", text)
	}
	if strings.Contains(text, words) {
		t.Errorf("%s: a room loaded from Postgres holds the write: %q", what, text)
	}
}

func (f contentWriteFixture) checkStale(t *testing.T, what, document string, caller staleContentCaller, before contentUpdateSnapshot, response *httptest.ResponseRecorder, words string, count int64) {
	t.Helper()
	f.checkUnchangedUpdates(t, what, document, before, response)
	f.checkAbsentText(t, what, document, words, count)
	if response.Code != http.StatusConflict {
		t.Errorf("%s answered %d %s, want 409 %s", what, response.Code, response.Body.String(), caller.code)
		return
	}
	code, text := testserver.RefusalOf(t, response)
	if code != caller.code {
		t.Errorf("%s answered 409 %s: %q, want 409 %s", what, code, text, caller.code)
	}
	message := strings.ToLower(text)
	wantAdvice := []string{"read the document again"}
	if caller.code == "EARLIER_PAGE_REFUSED" {
		wantAdvice = []string{"reload", "typed stays"}
	}
	for _, phrase := range append([]string{"has been deleted", "nothing was written"}, wantAdvice...) {
		if !strings.Contains(message, phrase) {
			t.Errorf("%s answered 409 %s with %q, want refusal text to include %q", what, code, text, phrase)
		}
	}
}

func (f contentWriteFixture) checkRestoreRace(t *testing.T, target contentWriteTarget, caller staleContentCaller, words string, count int64) {
	t.Helper()
	resume := f.park(t, target, caller, words, &count)
	f.deleteWritten(t, target.document, count+1)
	f.restoreWritten(t, target.document, count+1)
	before := f.updateSnapshot(t, target.document)
	f.checkStale(t, fmt.Sprintf("race made at %d, resumed after restore", count), target.document, caller, before, resume(), words, count+1)
}

func TestEveryContentWriteNamesItsDeleteCount(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	var committed apitest.OpenAPIDocumentForTest
	if err := json.Unmarshal(testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	for _, route := range contentWriteRoutes() {
		if strings.HasPrefix(route.pattern, "/api/v2/") {
			for _, code := range []string{"DOCUMENT_DELETED_SINCE_READ", "EARLIER_PAGE_REFUSED"} {
				if listed := committed.Paths[route.pattern][strings.ToLower(route.method)].RefusalCodes[code]; listed != float64(http.StatusConflict) {
					t.Errorf("%s %s lists %s at %v in its x-refusal-codes, want 409", route.method, route.pattern, code, listed)
				}
			}
		}
	}

	f.eachWriter(t, func(t *testing.T, target contentWriteTarget, caller staleContentCaller) {
		zero, one := int64(0), int64(1)
		document := target.document
		for _, row := range []struct {
			name, words string
			count       *int64
		}{
			{"naming no count at count 0", "Written without a count", nil},
			{"made at 0 naming the count", "Written at zero", &zero},
		} {
			before := readPageWriteState(t, f.database, document)
			f.requireStored(t, row.name, document, before, f.Send(t, target, caller, row.words, row.count), target.stored, row.words)
		}

		f.checkRestoreRace(t, target, caller, "Written before the delete", zero)

		const current = "Written at one"
		before := readPageWriteState(t, f.database, document)
		f.requireStored(t, "current, made at 1", document, before, f.Send(t, target, caller, current, &one), target.stored, current)

		for _, row := range []struct {
			name, words string
			count       *int64
		}{
			{"stale, made at 0", "Written at stale zero", &zero},
			{"naming no count at count 1", "Written without the current count", nil},
		} {
			before := f.updateSnapshot(t, document)
			f.checkStale(t, row.name, document, caller, before, f.Send(t, target, caller, row.words, row.count), row.words, one)
		}

		f.checkRestoreRace(t, target, caller, "Written before the second delete", one)
	})

	t.Run("accepted suggestions", func(t *testing.T) {
		t.Parallel()
		issue := apitest.CreateInteractionIssue(t, f.handler, "SUGGEST", "Suggestions survive a delete and a restore", "Context.\n").Key
		owner := "/api/v1/issues/" + issue
		clauses := []string{"Alpha clause", "Beta clause", "Gamma clause", "Delta clause"}
		document := apitest.UploadDocument(t, f.handler, owner, "notes.md", strings.Join(clauses, ".\n\n")+".\n").Artifact
		suggestions := make([]string, len(clauses))
		for index, clause := range clauses {
			created := apitest.SessionRequest(t, f.handler, http.MethodPost, owner+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": document.Slug, "quote": clause},
				"suggestion": map[string]string{"replace_with": clause + " accepted"}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("suggest a replacement of %q: status=%d body=%s", clause, created.Code, created.Body.String())
			}
			suggestions[index] = apitest.DecodeBody[model.Comment](t, created).ID
		}
		f.deleteWritten(t, document.ID, 1)
		f.restoreWritten(t, document.ID, 1)
		for index, caller := range staleContentCallers {
			method, path, body := http.MethodPost, "/api/v1/comments/"+suggestions[index]+"/accept", any(map[string]any{})
			if caller.build == "" {
				method, path, body = http.MethodPut, "/api/v2/comments/"+suggestions[index]+"/state", map[string]string{"state": "accepted"}
			}
			before := readPageWriteState(t, f.database, document.ID)
			accepted := pageRequest(t, f.handler, method, path, body, caller.build, caller.capable)
			f.requireStored(t, "accept a suggestion made at 0 from "+caller.name, document.ID, before, accepted, http.StatusOK, clauses[index]+" accepted")
		}
	})
}

func TestAWriteWhoseDocumentIsDeletedWhileItWaitsIsToldItIsDeleted(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	f.eachWriter(t, func(t *testing.T, target contentWriteTarget, caller staleContentCaller) {
		const words = "Written while deleted"
		zero := int64(0)
		document := target.document
		resume := f.park(t, target, caller, words, &zero)
		f.deleteWritten(t, document, 1)
		before := f.updateSnapshot(t, document)
		response := resume()
		f.checkUnchangedUpdates(t, "race while still deleted", document, before, response)
		f.restoreWritten(t, document, 1)
		f.checkAbsentText(t, "race while still deleted", document, words, 1)
		if response.Code == http.StatusGone {
			if code, _ := testserver.RefusalOf(t, response); code == "ARTIFACT_DELETED" {
				return
			}
		}
		t.Errorf("race while still deleted answered %d %s, want 410 ARTIFACT_DELETED", response.Code, response.Body.String())
	})
}

// A write paused after its request is read holds nothing another write waits on, as the pause's
// purpose says (docs.WritePauseAfterRead): while a guarded edit is parked there, a second guarded
// edit of the same document takes the document's conditional-edit turn and is stored. The parked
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
	if parked := apitest.DispatchRequest(t, handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !apitest.DecodeBody[api.WritePauseStateForTest](t, parked).Parked {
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

	before := readPageWriteState(t, database, document.ID)
	for _, body := range []map[string]any{
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, with the count."}}, "precondition": map[string]any{}, "delete_count": 1},
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, no count."}}, "precondition": map[string]any{}},
	} {
		edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", body, "alice")
		if code, _ := testserver.RefusalOf(t, edited); edited.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
			t.Fatalf("an edit whose precondition names neither token, %v, answered %d %s, want 400 INVALID_PRECONDITION", body, edited.Code, edited.Body.String())
		}
	}
	if after := readPageWriteState(t, database, document.ID); after != before {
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
	seeded := readPageWriteState(t, database, document.ID)
	if broken := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/outside-schema", nil, "alice"); broken.Code != http.StatusNoContent {
		t.Fatalf("put the document outside the schema: %d %s", broken.Code, broken.Body.String())
	}
	apitest.PollUntil(t, 20*time.Second, "the write that put the document outside the schema stored", func() bool {
		return readPageWriteState(t, database, document.ID).updates > seeded.updates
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
	before := readPageWriteState(t, database, document.ID)
	if status, code := upload(map[string]any{"name": "notes.md", "content": "Notes, repaired with no count.\n"}); status != http.StatusConflict || code != "DOCUMENT_DELETED_SINCE_READ" {
		t.Fatalf("the repair naming no count answered %d %s, want 409 DOCUMENT_DELETED_SINCE_READ", status, code)
	}
	if after := readPageWriteState(t, database, document.ID); after != before {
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
	const route = "POST /api/v1/asks/{id}/rewrites"
	before := contentWritesUnder(route, document)
	rig.Rewrite(id)
	if reason := rig.WaitRewrite(id, model.RewriteRewritten); reason != "" {
		t.Fatalf("the rewrite of the restored document's ask ended with %q", reason)
	}
	apitest.PollUntil(t, 20*time.Second, "a version of the restored document holding the rewrite", func() bool {
		return strings.Contains(newestVersionMarkdown(t, rig.Database, document), "ship it today or wait for a fix")
	})
	if after := contentWritesUnder(route, document); after != before {
		t.Errorf("%s's own request reached %d content writes of the document service, want none", route, after-before)
	}
}
