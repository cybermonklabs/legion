//go:build testhooks

package artifacts_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	storedTaskID   = "stored-block"
	taskWithNoRole = ":::plan_task{#sent needs=\"dispatch://TEST-1\"}\nA sent block.\n:::\n"

	needWithNoRole = `outside Proof schema: block pointer refused: plan_task needs "dispatch://TEST-1" require a task that declares a role without steps or an owner`
	servesNoBlock  = `line 3: outside Proof schema: typed block "plan_task" attribute "serves": block pointer refused: "bad" is not a block reference as Dispatch writes one: ` +
		`dispatch://<ISSUE>/spec#b-<id>, or dispatch://<ISSUE or PROJECT>/artifact/<slug>#b-<id>, the id percent-encoded in upper-case hex except ASCII letters, digits and -, optionally pinned @v<N>, ` +
		`nor a requirement of an issue's conversation tree: dispatch://requirement/<uuid>, the uuid in lower case`
	htmlBlock = "outside Proof schema: block HTML is not accepted by Proof"
)

func outsideSchema(cause string) string {
	return "document is outside the Proof schema: " + cause + ". A replacement from markdown discards every part of the document's " +
		"current content that the markdown leaves out. A person decides whether to replace the document"
}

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
	words  string
}

func requireAnswers(t *testing.T, rows []answerRow) {
	t.Helper()
	for _, row := range rows {
		response := row.send()
		code, words := "", ""
		if response.Code >= http.StatusBadRequest {
			code, words = testserver.RefusalOf(t, response)
		}
		if response.Code != row.status || code != row.code || words != row.words {
			t.Errorf("%s answered %d %s %q, want %d %s %q", row.name, response.Code, code, words, row.status, row.code, row.words)
		}
	}
}

// A document that an older build left with a block whose pointer breaks a rule is at fault itself,
// and not the request that meets it: each read and write of it under /api/v2 answers 409 DOC_SCHEMA
// and names the block, and /api/v1 keeps its answers. The same block in a text that the caller sends
// is the caller's fault, and a sound document answers each of the requests. An upload of the whole text
// repairs the document; no edit does.
func TestAStoredBlockPointerThatBreaksARuleIsNoFaultOfTheRequest(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	ask := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, path, body, "alice")
		}
	}
	type asked struct {
		document         model.Artifact
		suggested, block string
		tokens           []map[string]string
	}
	prepare := func(name string) asked {
		document := testserver.CreateIssueDocument(t, handler, issue.Key, name, "Before.\n\nAnother block.\n")
		suggested := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Say after.", "anchor": map[string]any{"artifact": document.ID, "quote": "Before."},
			"suggestion": map[string]string{"replace_with": "After."},
		}, "alice").ID
		block := storedBlockID(t, database, document.ID)
		return asked{document, suggested, block, storedBlockTokens(t, database, document.ID, block)}
	}
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Another block.", "with": "Another block, edited."}}}
	requests := func(of asked, status int, code, words string) []answerRow {
		artifact := "/api/v2/artifacts/" + of.document.ID
		guarded := map[string]any{
			"ops":          []map[string]any{{"op": "insert", "after": "block:" + of.block, "markdown": "An inserted block."}},
			"precondition": map[string]any{"blocks": of.tokens},
		}
		return []answerRow{
			{"the text", ask(http.MethodGet, artifact+"?include=text", nil), status, code, words},
			{"the blocks", ask(http.MethodGet, artifact+"?include=blocks", nil), status, code, words},
			{"the issue's list with text", ask(http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts?include=text&slug="+of.document.Slug, nil), status, code, words},
			{"one sound block", ask(http.MethodGet, artifact+"/blocks/"+of.block, nil), status, code, words},
			{"an edit of a sound block under its token", ask(http.MethodPost, artifact+"/edits", guarded), status, code, words},
			{"an edit of a sound block", ask(http.MethodPost, artifact+"/edits", edit), status, code, words},
			{"the accept of a suggestion", ask(http.MethodPut, "/api/v2/comments/"+of.suggested+"/state", map[string]string{"state": "accepted"}), status, code, words},
		}
	}
	broken, sound := prepare("broken.md"), prepare("sound.md")
	testserver.CorruptDocument(t, database, deps, broken.document.ID, docs.AppendTaskWithNoRoleForTest)

	t.Run("a stored document at fault", func(t *testing.T) {
		words := outsideSchema("block " + storedTaskID + ": " + needWithNoRole)
		requireAnswers(t, requests(broken, http.StatusConflict, "DOC_SCHEMA", words))
		requireAnswers(t, []answerRow{{"an edit of the block at fault", ask(http.MethodPost, "/api/v2/artifacts/"+broken.document.ID+"/edits", map[string]any{
			"ops":          []map[string]any{{"op": "delete", "block": storedTaskID}},
			"precondition": map[string]any{"blocks": storedBlockTokens(t, database, broken.document.ID, storedTaskID)},
		}), http.StatusConflict, "DOC_SCHEMA", words}})
	})
	t.Run("the stored document at v1", func(t *testing.T) {
		artifact, words := "/api/v1/artifacts/"+broken.document.ID, outsideSchema(needWithNoRole)
		requireAnswers(t, []answerRow{
			{"the text", ask(http.MethodGet, artifact+"/text", nil), http.StatusConflict, "DOC_SCHEMA", words},
			{"the blocks", ask(http.MethodGet, artifact+"/blocks", nil), http.StatusBadRequest, "INVALID_MARKDOWN", words},
			{"one sound block", ask(http.MethodGet, artifact+"/blocks/"+broken.block, nil), http.StatusBadRequest, "INVALID_MARKDOWN", words},
			{"an edit of a sound block", ask(http.MethodPost, artifact+"/edits", edit), http.StatusBadRequest, "INVALID_OP",
				`invalid document operation field "attributes": ` + words},
			{"the accept of a suggestion", ask(http.MethodPost, "/api/v1/comments/"+broken.suggested+"/accept", nil), http.StatusBadRequest, "INVALID_MARKDOWN", words},
		})
	})
	t.Run("a sound document", func(t *testing.T) { requireAnswers(t, requests(sound, http.StatusOK, "", "")) })
	t.Run("the same block sent", func(t *testing.T) {
		words := "markdown is not a Proof document: " + needWithNoRole
		requireAnswers(t, []answerRow{
			{"an upload", ask(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{"name": "sent.md", "content": taskWithNoRole}),
				http.StatusBadRequest, "INVALID_MARKDOWN", words},
			{"an edit", ask(http.MethodPost, "/api/v2/artifacts/"+sound.document.ID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": taskWithNoRole}},
			}), http.StatusBadRequest, "INVALID_OP", `operation 0: invalid document operation field "markdown": ` + words},
		})
	})
	t.Run("an upload repairs the document", func(t *testing.T) {
		requireAnswers(t, []answerRow{
			{name: "the upload", send: ask(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{"name": "broken.md", "content": "Repaired.\n"}), status: http.StatusCreated},
			{name: "the text", send: ask(http.MethodGet, "/api/v2/artifacts/"+broken.document.ID+"?include=text", nil), status: http.StatusOK},
		})
	})
}

// A page can store the mark of a suggestion with a kind that Dispatch does not know. The accept and the
// reject of that suggestion read the kind, so under /api/v2 the stored document is at fault, and
// /api/v1 keeps its 500.
func TestASuggestionWhoseStoredMarkHasNoKnownKindIsNoFaultOfTheRequest(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, stored := range []struct {
		name string
		kind any
		says string
	}{
		{"true", true, "kind is bool"}, {"null", nil, "kind is <nil>"}, {"an unknown word", "rewrite", `has kind "rewrite"`},
	} {
		t.Run(stored.name, func(t *testing.T) {
			document := testserver.CreateIssueDocument(t, handler, issue.Key, strings.ReplaceAll(stored.name, " ", "-")+".md", "Before.\n")
			suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say after.", "anchor": map[string]any{"artifact": document.ID, "quote": "Before."},
				"suggestion": map[string]string{"replace_with": "After."},
			}, "alice")
			mark := suggestion.Anchor.MarkID
			testserver.CorruptDocument(t, database, deps, document.ID, func(ctx context.Context, database *store.Store, artifactID string) error {
				return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					if err := pmdoc.Unmark(transaction, fragment, "proofSuggestion", mark); err != nil {
						return err
					}
					crafted.FirstText(fragment).Format(transaction, 0, len("Before."), crdt.Attributes{
						"proofSuggestion": map[string]any{"id": mark, "by": "user:alice", "kind": stored.kind},
					})
					return nil
				})
			})
			words := fmt.Sprintf("suggestion mark %q %s", mark, stored.says)
			var rows []answerRow
			for _, decision := range []struct{ verb, state string }{{"accept", "accepted"}, {"reject", "rejected"}} {
				rows = append(rows,
					answerRow{"the " + decision.verb + " at v1", func() *httptest.ResponseRecorder {
						return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/"+decision.verb, nil, "alice")
					}, http.StatusInternalServerError, "DOC_SCHEMA", "document is outside the Proof schema: " + words},
					answerRow{"the " + decision.verb + " at v2", func() *httptest.ResponseRecorder {
						return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+suggestion.ID+"/state", map[string]string{"state": decision.state}, "alice")
					}, http.StatusConflict, "DOC_SCHEMA", outsideSchema("outside Proof schema: " + words)})
			}
			requireAnswers(t, rows)
		})
	}
}

// The comparison of two versions reads each from its stored text. Under /api/v2 a text outside the
// schema is the stored document's fault and names its block, where the fault is a block's own and the
// text holds the block's id. /api/v1 keeps its 400 for a pointer and its 500 for any other fault.
func TestAComparisonOverAStoredVersionOutsideTheSchemaAnswersByItsAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	document := uploadDocumentVersions(t, handler, "notes.md", "Before.\n", "After.\n")
	for _, fault := range []struct {
		name, text        string
		status            int
		code, old, stored string
	}{
		{"a pointer of a block with an id", ":::plan_task{#broken serves=\"bad\"}\nA task.\n:::\n",
			http.StatusBadRequest, "INVALID_MARKDOWN", servesNoBlock, "block broken: " + servesNoBlock},
		{"a pointer of a block with no id", ":::plan_task{serves=\"bad\"}\nA task.\n:::\n",
			http.StatusBadRequest, "INVALID_MARKDOWN", servesNoBlock, servesNoBlock},
		{"a fault of no block", "<div>\nOutside.\n</div>\n",
			http.StatusInternalServerError, "INTERNAL", "internal server error", htmlBlock},
	} {
		t.Run(fault.name, func(t *testing.T) {
			apitest.SeedExec(t, database, fault.name, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 2`,
				document, "After.\n\n"+fault.text)
			read := func(path string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				}
			}
			t.Run("v1", func(t *testing.T) {
				requireAnswers(t, []answerRow{{"the comparison", read("/api/v1/artifacts/" + document + "/changes?from=1&to=2"), fault.status, fault.code, fault.old}})
			})
			t.Run("v2", func(t *testing.T) {
				requireAnswers(t, []answerRow{{"the comparison", read("/api/v2/artifacts/" + document + "/changes?version_from=1&version_to=2"),
					http.StatusConflict, "DOC_SCHEMA", outsideSchema(fault.stored)}})
			})
		})
	}
}
