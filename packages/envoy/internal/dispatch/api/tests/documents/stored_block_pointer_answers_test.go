//go:build testhooks

package documents_test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	storedTaskID   = "stored-block"
	taskWithNoRole = ":::plan_task{#sent needs=\"dispatch://TEST-1\"}\nA sent block.\n:::\n"
)

func storedBlockTokens(t *testing.T, database *store.Store, artifactID, blockID string) []map[string]string {
	t.Helper()
	stored := apitest.LoadStoredDocument(t, database, artifactID)
	fragment, probe := stored.GetXmlFragment("prosemirror"), stored.GetMap("token-probe")
	var tree *pmdoc.Node
	var err error
	stored.SetCommitNote(func(_ *crdt.Transaction, view *crdt.ApplyView) any {
		tree, err = pmdoc.ReadOwnedInView(view, fragment)
		return nil
	})
	stored.Transact(func(transaction *crdt.Transaction) { probe.Set(transaction, "read", true) })
	if err != nil || tree == nil {
		t.Fatalf("read the stored tree of %s without its rules: %v", artifactID, err)
	}
	var tokens []map[string]string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != blockID {
			return tokens == nil
		}
		for _, block := range append([]*pmdoc.Node{node}, node.Children...) {
			if block.ID() == "" {
				continue
			}
			var spans []pmdoc.TokenSpan
			encoded, encodeErr := pmdoc.ValidDocument{}.BlockTokenJSON(block, &spans)
			if encodeErr != nil {
				t.Fatalf("encode block %s of %s: %v", block.ID(), artifactID, encodeErr)
			}
			tokens = append(tokens, map[string]string{"id": block.ID(), "token": fmt.Sprintf("sha256:%x", sha256.Sum256(encoded))})
		}
		return false
	})
	if tokens == nil {
		t.Fatalf("the stored tree of %s holds no block %s", artifactID, blockID)
	}
	return tokens
}

type answerRow struct {
	name   string
	send   func() *httptest.ResponseRecorder
	status int
	code   string
}

func requireAnswers(t *testing.T, rows []answerRow) {
	t.Helper()
	for _, row := range rows {
		response := row.send()
		code, message := "", ""
		if response.Code >= http.StatusBadRequest {
			code, message = testserver.RefusalOf(t, response)
		}
		t.Logf("%s: %d %s %q", row.name, response.Code, code, message)
		if response.Code != row.status || code != row.code {
			t.Errorf("%s answered %d %s, want %d %s", row.name, response.Code, code, row.status, row.code)
		}
	}
}

// A document that an older build left with a block whose pointer breaks a rule is at fault itself,
// and not the request that meets it: each read and write of it under /api/v2 answers 409 DOC_SCHEMA,
// and /api/v1 keeps its answers. The same block in a text that the caller sends is the caller's
// fault, and a sound document answers each of the requests.
func TestAStoredBlockPointerThatBreaksARuleIsNoFaultOfTheRequest(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	ask := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, path, body, "alice")
		}
	}
	suggestion := func(document model.Artifact) string {
		return apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Say after.", "anchor": map[string]any{"artifact": document.ID, "quote": "Before."},
			"suggestion": map[string]string{"replace_with": "After."},
		}, "alice").ID
	}
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Another block.", "with": "Another block, edited."}}}
	requests := func(document model.Artifact, status int, code string) []answerRow {
		artifact := "/api/v2/artifacts/" + document.ID
		suggested, block := suggestion(document), storedBlockID(t, database, document.ID)
		guarded := map[string]any{
			"ops":          []map[string]any{{"op": "insert", "after": "block:" + block, "markdown": "An inserted block."}},
			"precondition": map[string]any{"blocks": storedBlockTokens(t, database, document.ID, block)},
		}
		rows := []answerRow{
			{name: "the text", send: ask(http.MethodGet, artifact+"?include=text", nil)},
			{name: "the blocks", send: ask(http.MethodGet, artifact+"?include=blocks", nil)},
			{name: "the issue's list with text", send: ask(http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts?include=text&slug="+document.Slug, nil)},
			{name: "one sound block", send: ask(http.MethodGet, artifact+"/blocks/"+block, nil)},
			{name: "an edit of a sound block under its token", send: ask(http.MethodPost, artifact+"/edits", guarded)},
			{name: "an edit of a sound block", send: ask(http.MethodPost, artifact+"/edits", edit)},
			{name: "the accept of a suggestion", send: ask(http.MethodPut, "/api/v2/comments/"+suggested+"/state", map[string]string{"state": "accepted"})},
		}
		for index := range rows {
			rows[index].status, rows[index].code = status, code
		}
		return rows
	}
	const text = "Before.\n\nAnother block.\n"
	broken := testserver.CreateIssueDocument(t, handler, issue.Key, "broken.md", text)
	sound := testserver.CreateIssueDocument(t, handler, issue.Key, "sound.md", text)
	ofTheBroken, ofTheSound := requests(broken, http.StatusConflict, "DOC_SCHEMA"), requests(sound, http.StatusOK, "")
	testserver.CorruptDocument(t, database, deps, broken.ID, docs.AppendTaskWithNoRoleForTest)

	t.Run("a stored document at fault", func(t *testing.T) { requireAnswers(t, ofTheBroken) })
	t.Run("the stored document at /api/v1", func(t *testing.T) {
		artifact := "/api/v1/artifacts/" + broken.ID
		requireAnswers(t, []answerRow{
			{"the text", ask(http.MethodGet, artifact+"/text", nil), http.StatusConflict, "DOC_SCHEMA"},
			{"the blocks", ask(http.MethodGet, artifact+"/blocks", nil), http.StatusBadRequest, "INVALID_MARKDOWN"},
			{"an edit of a sound block", ask(http.MethodPost, artifact+"/edits", edit), http.StatusBadRequest, "INVALID_OP"},
		})
	})
	t.Run("a sound document", func(t *testing.T) { requireAnswers(t, ofTheSound) })
	t.Run("the same block sent", func(t *testing.T) {
		requireAnswers(t, []answerRow{
			{"an upload", ask(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{"name": "sent.md", "content": taskWithNoRole}), http.StatusBadRequest, "INVALID_MARKDOWN"},
			{"an edit", ask(http.MethodPost, "/api/v2/artifacts/"+sound.ID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": taskWithNoRole}},
			}), http.StatusBadRequest, "INVALID_OP"},
		})
	})
}

// A reader repairs a stored block whose pointer breaks a rule by one edit of that block under its
// token, and the document reads again. The upload of a whole sound text repairs it too. Each edit is
// one that a sound document with a block of the same id takes, so a refusal of it here is for the
// stored document alone.
func TestAnEditRepairsAStoredBlockWhosePointerBreaksARule(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	brokenDocument := func(t *testing.T, name string) model.Artifact {
		t.Helper()
		document := testserver.CreateIssueDocument(t, handler, issue.Key, name, "Before.\n")
		testserver.CorruptDocument(t, database, deps, document.ID, docs.AppendTaskWithNoRoleForTest)
		return document
	}
	requireRead := func(t *testing.T, document model.Artifact) {
		t.Helper()
		requireAnswers(t, []answerRow{{"the text after the repair", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document.ID+"?include=text", nil, "alice")
		}, http.StatusOK, ""}})
	}
	for index, repair := range []struct {
		name string
		op   map[string]any
	}{
		{name: "a retype that leaves the need out", op: map[string]any{"op": "retype", "block": storedTaskID, "type": "plan_task"}},
		{name: "a replace by a sound block", op: map[string]any{
			"op": "replace", "find": "A stored block.", "with": ":::plan_task{#" + storedTaskID + "}\nA sound block.\n:::"}},
		{name: "a delete", op: map[string]any{"op": "delete", "block": storedTaskID}},
	} {
		t.Run(repair.name, func(t *testing.T) {
			edit := func(document model.Artifact) func() *httptest.ResponseRecorder {
				guard := map[string]any{"blocks": storedBlockTokens(t, database, document.ID, storedTaskID)}
				return func() *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits",
						map[string]any{"ops": []map[string]any{repair.op}, "precondition": guard}, "alice")
				}
			}
			sound := testserver.CreateIssueDocument(t, handler, issue.Key, fmt.Sprintf("sound-%d.md", index),
				"Before.\n\n:::plan_task{#"+storedTaskID+"}\nA stored block.\n:::\n")
			if read, stored := blockTokenOf(t, handler, sound.ID, storedTaskID), storedBlockTokens(t, database, sound.ID, storedTaskID)[0]["token"]; read != stored {
				t.Fatalf("the stored tree gives the sound block the token %s, and its read %s", stored, read)
			}
			requireAnswers(t, []answerRow{{"the edit of a sound document", edit(sound), http.StatusOK, ""}})
			broken := brokenDocument(t, fmt.Sprintf("broken-%d.md", index))
			requireAnswers(t, []answerRow{{"the repair", edit(broken), http.StatusOK, ""}})
			requireRead(t, broken)
		})
	}
	t.Run("an upload of the newest stored version", func(t *testing.T) {
		broken := brokenDocument(t, "uploaded.md")
		content := testserver.VersionMarkdown(t, handler, broken.ID, 1)
		requireAnswers(t, []answerRow{{"the upload", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts",
				map[string]any{"name": "uploaded.md", "content": content}, "alice")
		}, http.StatusCreated, ""}})
		requireRead(t, broken)
	})
}
