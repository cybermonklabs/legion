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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type countedRead struct {
	token   string
	deletes int64
}

// readWithCount reads the document's text as dispatch doc-read does: its token and its count of
// deletes, which the command line prints as `Delete count:`.
func readWithCount(t *testing.T, handler http.Handler, document string) countedRead {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read %s's text: %d %s", document, read.Code, read.Body.String())
	}
	text := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, read)
	if text.Token == "" || text.DeleteCount == nil {
		t.Fatalf("the read of %s gave token %q and count %v, want both", document, text.Token, text.DeleteCount)
	}
	return countedRead{token: text.Token, deletes: *text.DeleteCount}
}

func blockTokenOf(t *testing.T, handler http.Handler, document, block string) string {
	t.Helper()
	for _, listed := range apitest.ReadDocumentPreconditionBlocks(t, handler, document) {
		if listed.ID == block {
			return listed.Token
		}
	}
	t.Fatalf("the block read of %s lists no block %s", document, block)
	return ""
}

// sessionEdit sends one edit batch as the command line does: a session's write naming its guard
// and the count of deletes it was made at.
func sessionEdit(t *testing.T, handler http.Handler, document string, op map[string]string, precondition map[string]any, deletes int64) *httptest.ResponseRecorder {
	t.Helper()
	return sessionEditAt(t, handler, "/api/v1/artifacts/"+document+"/edits", op, precondition, deletes)
}

func sessionEditAt(t *testing.T, handler http.Handler, path string, op map[string]string, precondition map[string]any, deletes int64) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
		"actor":        apitest.SessionActor(),
		"ops":          []map[string]string{op},
		"precondition": precondition,
		"delete_count": deletes,
	})
}

func documentGuard(read countedRead) map[string]any { return map[string]any{"document": read.token} }

func blockGuard(id, token string) map[string]any {
	return map[string]any{"blocks": []map[string]string{{"id": id, "token": token}}}
}

func requireEditStored(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s, want 200", what, response.Code, response.Body.String())
	}
}

// requireRefusedUnwritten fails the test unless the edit wrote nothing and was refused with status
// and code, and returns the words the refusal reads.
func requireRefusedUnwritten(t *testing.T, what string, database *store.Store, document string, status int, code string, send func() *httptest.ResponseRecorder) string {
	t.Helper()
	updates, versions, _ := apitest.DocumentMutationCounts(t, database, document)
	response := send()
	if after, afterVersions, _ := apitest.DocumentMutationCounts(t, database, document); after != updates || afterVersions != versions {
		t.Fatalf("%s: the refused edit moved the document from %d updates and %d versions to %d and %d, want nothing written",
			what, updates, versions, after, afterVersions)
	}
	got, words := testserver.RefusalOf(t, response)
	if response.Code != status || got != code {
		t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	return words
}

func askBlock(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\" state=\"open\"}\n" + question + "\n:::\n"
}

// writeAskBlocks writes markdown, which holds decision blocks, at the end of a new issue's spec as
// a session does, settles the spec, and waits until the ask of each block in questions is indexed.
func writeAskBlocks(t *testing.T, handler http.Handler, deps core.Deps, title, markdown string, questions map[string]string) (issueKey, spec string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "Context\n")
	requireEditStored(t, "write the decision blocks", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	}))
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	documents.SettleNow(issue.PrimaryArtifactID)
	for block, question := range questions {
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, block, question)
	}
	return issue.Key, issue.PrimaryArtifactID
}

// seedResolvedAsks writes two decision blocks into a new issue's spec, a1 and a2, and closes their
// asks as a session does with dispatch resolve-ask: a1 retracted and a2 resolved.
func seedResolvedAsks(t *testing.T, handler http.Handler, deps core.Deps) (spec string) {
	t.Helper()
	questions := map[string]string{"a1": "Which one?", "a2": "Which other?"}
	issueKey, spec := writeAskBlocks(t, handler, deps, "An edit after a resolved ask",
		askBlock("a1", questions["a1"])+"\n"+askBlock("a2", questions["a2"])+"\nA paragraph that stays.\n", questions)
	for _, closing := range []struct{ block, kind string }{{"a1", "retracted"}, {"a2", "resolved"}} {
		block, kind := closing.block, closing.kind
		askID := apitest.BlockAskID(t, handler, issueKey, block)
		if closed := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
			"kind": kind, "reason": "Settled in the thread.", "actor": apitest.SessionActor(),
		}); closed.Code != http.StatusOK {
			t.Fatalf("close the ask of %s as %s: %d %s", block, kind, closed.Code, closed.Body.String())
		}
		if read := testserver.ReadBlockAsk(t, handler, askID); read.State != "resolved" {
			t.Fatalf("the ask of %s reads %q after its close, want resolved", block, read.State)
		}
	}
	return spec
}

// historyText reads document's text with its blocks, which a read builds from the document's
// stored history (a room loaded from Postgres when none is open), not from a saved version, and
// fails the test unless the read answers 200.
func historyText(t *testing.T, handler http.Handler, document string) string {
	t.Helper()
	response := apitest.TextRead(t, handler, "/api/v1/artifacts/"+document+"/text?blocks=true", true)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's text with its blocks: %d %s, want 200", document, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, response).Markdown
}

// requireNamesBothCounts fails the test unless words, the refusal of a write naming a count of
// deletes above the document's, name the count sent and the document's, say that no read gives
// such a count, and do not say the document was deleted since the read.
func requireNamesBothCounts(t *testing.T, what string, words string, sent, document int64) {
	t.Helper()
	if words == docs.DocumentDeletedSinceReadMessage {
		t.Errorf("%s: the refusal says the document was deleted since the read, which the counts do not show: %q", what, words)
		return
	}
	for _, part := range []string{
		"names delete_count " + strconv.FormatInt(sent, 10) + ",",
		"count of deletes is " + strconv.FormatInt(document, 10) + ",",
		"no read of a document gives a count above its own",
		"nothing was written",
		"not the number of deletes in this change",
		"Read the document again, make the change on that read, and send the count it prints.",
	} {
		if !strings.Contains(words, part) {
			t.Errorf("%s: the refusal reads %q, want it to hold %q", what, words, part)
		}
	}
}

// INFRA-10243: after a decision block's ask is resolved, a fresh read of the document gives its
// token and its count of deletes (0: it was never deleted), and a delete of the resolved block
// guarded by that read is stored, under the document token and under the block's own token alike.
// The calls refused in the report named --delete-count 1, the number of deletes in their change,
// not the count the read printed: such a write stores nothing, as it must, since no read of the
// document gave that count, and it is refused 400 DELETE_COUNT_NOT_READ with words that name the
// two counts and say what the count is, not 409 DOCUMENT_DELETED_SINCE_READ, which says the
// document was deleted since the read. So is a write naming count 2, at /api/v1 and /api/v2, once
// a delete and a restore made the document's count 1.
func TestAnEditAfterAResolvedAskIsStoredAtTheCountItsReadPrinted(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true})
	spec := seedResolvedAsks(t, handler, deps)

	read := readWithCount(t, handler, spec)
	if read.deletes != 0 {
		t.Fatalf("a document never deleted reads count %d, want 0", read.deletes)
	}
	deleteA1 := map[string]string{"op": "delete", "block": "a1"}
	for _, guard := range []struct {
		name         string
		precondition map[string]any
	}{
		{"the document token", documentGuard(read)},
		{"the block's own token", blockGuard("a1", blockTokenOf(t, handler, spec, "a1"))},
	} {
		what := "a delete of the retracted ask's block under " + guard.name + " naming --delete-count 1, the deletes in the change"
		words := requireRefusedUnwritten(t, what, database, spec, http.StatusBadRequest, "DELETE_COUNT_NOT_READ", func() *httptest.ResponseRecorder {
			return sessionEdit(t, handler, spec, deleteA1, guard.precondition, 1)
		})
		requireNamesBothCounts(t, what, words, 1, 0)
	}

	requireEditStored(t, "a delete of the retracted ask's block under the document token, at the count the read printed",
		sessionEdit(t, handler, spec, deleteA1, documentGuard(readWithCount(t, handler, spec)), read.deletes))
	fresh := readWithCount(t, handler, spec)
	requireEditStored(t, "a delete of the resolved ask's block under its own token, at the count the read printed",
		sessionEdit(t, handler, spec, map[string]string{"op": "delete", "block": "a2"}, blockGuard("a2", blockTokenOf(t, handler, spec, "a2")), fresh.deletes))
	if text := apitest.AgentText(t, handler, spec); strings.Contains(text, "#a1") || strings.Contains(text, "#a2") || !strings.Contains(text, "A paragraph that stays.") {
		t.Fatalf("after both deletes the document reads:\n%s\nwant a1 and a2 gone and the paragraph kept", text)
	}

	markDeletedAndRestored(t, handler, database, spec, 1)
	restored := readWithCount(t, handler, spec)
	insert := map[string]string{"op": "insert", "after": "end", "markdown": "Never written."}
	for _, path := range []string{"/api/v1/artifacts/" + spec + "/edits", "/api/v2/artifacts/" + spec + "/edits"} {
		above := "an insert at " + path + " naming count 2 of a document deleted once"
		requireNamesBothCounts(t, above, requireRefusedUnwritten(t, above, database, spec, http.StatusBadRequest, "DELETE_COUNT_NOT_READ", func() *httptest.ResponseRecorder {
			return sessionEditAt(t, handler, path, insert, documentGuard(restored), 2)
		}), 2, 1)
	}
}

// The control: a write made at the count before a real delete and restore (the safe delete's hook)
// is still refused 409 DOCUMENT_DELETED_SINCE_READ with the words that say the document was deleted
// since the read, and stores nothing; a write at the count the fresh read prints is stored.
func TestAnEditMadeBeforeADeleteAndARestoreIsStillRefusedAsDeletedSinceRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true})
	spec := seedResolvedAsks(t, handler, deps)
	before := readWithCount(t, handler, spec)
	markDeletedAndRestored(t, handler, database, spec, 1)
	after := readWithCount(t, handler, spec)
	if after.deletes != 1 {
		t.Fatalf("after a delete and a restore the read gives count %d, want 1", after.deletes)
	}

	deleteA1 := map[string]string{"op": "delete", "block": "a1"}
	stale := "a delete made at the count before the delete and the restore"
	if words := requireRefusedUnwritten(t, stale, database, spec, http.StatusConflict, "DOCUMENT_DELETED_SINCE_READ", func() *httptest.ResponseRecorder {
		return sessionEdit(t, handler, spec, deleteA1, documentGuard(after), before.deletes)
	}); words != docs.DocumentDeletedSinceReadMessage {
		t.Errorf("%s: the refusal reads %q, want %q", stale, words, docs.DocumentDeletedSinceReadMessage)
	}

	requireEditStored(t, "a delete at the count the fresh read printed", sessionEdit(t, handler, spec, deleteA1, documentGuard(after), after.deletes))
}

type countCaller struct {
	name, build string
	capable     bool
}

// countCallers are the callers of a content write: a page that names the document-delete
// capability, the command line (a request that names no page build), and a page of an earlier build.
var countCallers = []countCaller{
	{name: "a page with the capability", build: apitest.CurrentPageBuild, capable: true},
	{name: "a caller that names no build"},
	{name: "an earlier page", build: apitest.EarlierPageBuild},
}

type countRoute struct {
	name, method, path, document string
	operation                    string // the /api/v2 operation, "" at /api/v1
	rebuild                      bool
	body                         func(words string) map[string]any
}

// Every route that stores a caller's content (each declared WritesContent: the edit batches, the
// uploads over a document, the rebuilds from markdown and a decision block's reword, at /api/v1 and
// /api/v2) refuses a write naming a count of deletes above the document's 400
// DELETE_COUNT_NOT_READ, with words that name both counts, from a page with the capability and
// from the command line, at count 0 (the count 1 the report sent) and at count 1 (count 2), and
// stores nothing. A page of an earlier build is refused 409 EARLIER_PAGE_REFUSED at any count other
// than the document's: its check comes first. A write naming a count below the document's is still refused 409
// DOCUMENT_DELETED_SINCE_READ with the words that say the document was deleted since the read.
// Each /api/v2 operation lists the three codes at those statuses in the committed document.
func TestEveryContentWriteRefusesACountNoReadPrinted(t *testing.T) {
	t.Parallel()
	handler, database, deps, broken := newBrokenTestHookServer(t)
	issueKey, spec := writeAskBlocks(t, handler, deps, "Writes naming a count no read printed", askBlock("a1", "Which one?"), map[string]string{"a1": "Which one?"})
	askID := apitest.BlockAskID(t, handler, issueKey, "a1")
	notes := testserver.CreateIssueDocument(t, handler, issueKey, "notes.md", "Notes.\n")
	project := apitest.UploadDocument(t, handler, "/api/v1/projects/TEST", "project-notes.md", "Project notes.\n").Artifact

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
	routes := []countRoute{
		{name: "an edit batch at /api/v1", method: http.MethodPost, document: spec, path: "/api/v1/artifacts/" + spec + "/edits", body: insert},
		{name: "an edit batch at /api/v2", method: http.MethodPost, document: spec, operation: "/api/v2/artifacts/{id}/edits", path: "/api/v2/artifacts/" + spec + "/edits", body: insert},
		{name: "an edit batch by an issue document's slug", method: http.MethodPost, document: notes.ID, path: "/api/v1/issues/" + issueKey + "/artifacts/" + notes.Slug + "/edits", body: insert},
		{name: "an edit batch by a project document's slug", method: http.MethodPost, document: project.ID, path: "/api/v1/projects/TEST/artifacts/" + project.Slug + "/edits", body: insert},
		{name: "an upload over an issue document at /api/v1", method: http.MethodPost, document: notes.ID, path: "/api/v1/issues/" + issueKey + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over an issue document at /api/v2", method: http.MethodPost, document: notes.ID, operation: "/api/v2/issues/{key}/artifacts", path: "/api/v2/issues/" + issueKey + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over a project document at /api/v1", method: http.MethodPost, document: project.ID, path: "/api/v1/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "an upload over a project document at /api/v2", method: http.MethodPost, document: project.ID, operation: "/api/v2/projects/{key}/artifacts", path: "/api/v2/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "a rebuild from markdown at /api/v1", method: http.MethodPost, document: notes.ID, rebuild: true, path: "/api/v1/artifacts/" + notes.ID + "/rebuild", body: rebuild},
		{name: "a rebuild from markdown at /api/v2", method: http.MethodPost, document: notes.ID, rebuild: true, operation: "/api/v2/artifacts/{id}/rebuilds", path: "/api/v2/artifacts/" + notes.ID + "/rebuilds", body: rebuild},
		{name: "a decision block's reword at /api/v1", method: http.MethodPatch, document: spec, path: "/api/v1/asks/" + askID, body: reword},
		{name: "a decision block's reword at /api/v2", method: http.MethodPatch, document: spec, operation: "/api/v2/asks/{id}", path: "/api/v2/asks/" + askID, body: reword},
	}

	written := 0
	refused := func(route countRoute, caller countCaller, count int64, status int, code string) string {
		t.Helper()
		written++
		words := fmt.Sprintf("Never w%03d", written)
		what := fmt.Sprintf("%s from %s naming count %d", route.name, caller.name, count)
		body := route.body(words)
		body["delete_count"] = count
		text := historyText(t, handler, route.document)
		updates, versions, _ := apitest.DocumentMutationCounts(t, database, route.document)
		newest := apitest.NewestVersionMarkdown(t, database, route.document)
		if route.rebuild {
			broken.FailNextLoad(route.document)
		}
		before := apitest.ReadPageWriteState(t, database, route.document)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, newPageRequest(t, route.method, route.path, body, caller.build, caller.capable))
		if after := apitest.ReadPageWriteState(t, database, route.document); after != before {
			t.Fatalf("%s answered %d and left the document's history at %+v, want %+v as it stood", what, response.Code, after, before)
		}
		if afterUpdates, afterVersions, _ := apitest.DocumentMutationCounts(t, database, route.document); afterUpdates != updates || afterVersions != versions {
			t.Fatalf("%s answered %d and moved the document from %d updates and %d versions to %d and %d, want nothing written",
				what, response.Code, updates, versions, afterUpdates, afterVersions)
		}
		if version := apitest.NewestVersionMarkdown(t, database, route.document); version != newest {
			t.Fatalf("%s: the newest version reads %q, want %q as it stood", what, version, newest)
		}
		if err := deps.Docs.Evict(context.Background(), route.document); err != nil {
			t.Fatalf("evict %s's room: %v", route.document, err)
		}
		if after := historyText(t, handler, route.document); after != text {
			t.Fatalf("%s: the room loaded again from Postgres reads %q, want %q as it stood", what, after, text)
		}
		got, text := testserver.RefusalOf(t, response)
		if response.Code != status || got != code {
			t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
		return text
	}
	each := func(document, sent int64) {
		t.Helper()
		for _, route := range routes {
			for _, caller := range countCallers {
				if caller.build == apitest.EarlierPageBuild {
					refused(route, caller, sent, http.StatusConflict, "EARLIER_PAGE_REFUSED")
					continue
				}
				what := fmt.Sprintf("%s from %s naming count %d of a document at %d", route.name, caller.name, sent, document)
				if sent > document {
					requireNamesBothCounts(t, what, refused(route, caller, sent, http.StatusBadRequest, "DELETE_COUNT_NOT_READ"), sent, document)
				} else if words := refused(route, caller, sent, http.StatusConflict, "DOCUMENT_DELETED_SINCE_READ"); words != docs.DocumentDeletedSinceReadMessage {
					t.Errorf("%s: the refusal reads %q, want %q", what, words, docs.DocumentDeletedSinceReadMessage)
				}
			}
		}
	}

	each(0, 1)
	for _, document := range []string{spec, notes.ID, project.ID} {
		markDeletedAndRestored(t, handler, database, document, 1)
	}
	each(1, 2)
	each(1, 0)

	var committed apitest.OpenAPIDocumentForTest
	if err := json.Unmarshal(testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	for _, route := range routes {
		if route.operation == "" {
			continue
		}
		for code, status := range map[string]int{"DELETE_COUNT_NOT_READ": http.StatusBadRequest, "DOCUMENT_DELETED_SINCE_READ": http.StatusConflict, "EARLIER_PAGE_REFUSED": http.StatusConflict} {
			if listed := committed.Paths[route.operation][strings.ToLower(route.method)].RefusalCodes[code]; listed != float64(status) {
				t.Errorf("%s %s lists %s at %v in its x-refusal-codes, want %d", route.method, route.operation, code, listed, status)
			}
		}
	}
}
