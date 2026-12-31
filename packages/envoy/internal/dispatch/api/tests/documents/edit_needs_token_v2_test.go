//go:build testhooks

package documents_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const unquotedRemovalSpec = `Lead.

A paragraph.

- Parent
- Other

:::callout{#n1 kind="note" title="Old title"}
Its only paragraph.
:::

| Name | Size |
| --- | --- |
| Ada | 1 |
| Bob | 2 |
`

func TestAnEditThatRemovesTextItDoesNotQuoteNeedsAToken(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits")
	handler, _, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TOKENS", "Tokens of an edit", "Lead.").Key
	documentFor := func(t *testing.T, name string) string {
		t.Helper()
		return apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, strings.ReplaceAll(name, " ", "-")+".md", unquotedRemovalSpec).Artifact.ID
	}
	edit := func(t *testing.T, version, document string, op map[string]any, rest map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"ops": []map[string]any{op}}
		for member, value := range rest {
			body[member] = value
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, version+"/artifacts/"+document+"/edits", body, "alice")
		if version == "/api/v2" {
			contract.HoldStatusOrDefault(t, route, response)
		}
		return response
	}
	token := func(token string) map[string]any {
		return map[string]any{"precondition": map[string]any{"document": token}}
	}
	blockTokens := []string{"precondition.blocks", "dispatch doc-read --blocks", "?include=text,blocks"}
	oldCallout := map[string]any{"kind": "note", "title": "Old title"}
	for _, row := range []struct {
		name   string
		op     func(t *testing.T, document string) map[string]any
		other  map[string]any
		theirs string
		says   []string
		left   string
	}{
		{
			name: "a delete of a block",
			op: func(t *testing.T, document string) map[string]any {
				return map[string]any{"op": "delete", "block": testserver.ParagraphIDOf(t, handler, document, "A paragraph.")}
			},
			other: map[string]any{"op": "replace", "find": "A paragraph.", "with": "A paragraph, and what the other writer added."}, theirs: "what the other writer added",
			says: blockTokens,
		},
		{
			name: "a retype of a typed block",
			op: func(*testing.T, string) map[string]any {
				return map[string]any{"op": "retype", "block": "n1", "type": "callout", "attributes": map[string]any{"kind": "warning"}}
			},
			other: map[string]any{"op": "retype", "block": "n1", "type": "callout", "attributes": map[string]any{"kind": "note", "title": "Their title"}}, theirs: "Their title",
			says: blockTokens,
		},
		{
			name: "a delete that picks a list item by its marker",
			op: func(*testing.T, string) map[string]any {
				return map[string]any{"op": "delete", "find": "- Parent"}
			},
			other: map[string]any{"op": "replace", "find": "Parent", "with": "Parent\n\n- Their nested item"}, theirs: "Their nested item",
			says: []string{`the list item "- Parent"`},
		},
		{
			name: "a replace that rewrites the typed block around its quote",
			op: func(*testing.T, string) map[string]any {
				return map[string]any{"op": "replace", "find": "Its only paragraph.", "with": ":::callout{#n1 kind=\"note\" title=\"Old title\"}\nA new paragraph.\n:::"}
			},
			other: map[string]any{"op": "retype", "block": "n1", "type": "callout", "attributes": map[string]any{"kind": "note", "title": "Their title"}}, theirs: "Their title",
			says: append([]string{`block "n1"`}, blockTokens...), left: "A new paragraph.",
		},
		{
			name: "a delete of a row",
			op: func(t *testing.T, document string) map[string]any {
				return map[string]any{"op": "delete_row", "block": apitest.TableBlockOf(t, listedBlocks(t, handler, document)).ID, "index": 1}
			},
			other: map[string]any{"op": "replace", "find": "Ada", "with": "Ada, as they wrote her"}, theirs: "as they wrote her",
			says: blockTokens,
		},
		{
			name: "a delete of a column",
			op: func(t *testing.T, document string) map[string]any {
				return map[string]any{"op": "delete_column", "block": apitest.TableBlockOf(t, listedBlocks(t, handler, document)).ID, "index": 0}
			},
			other: map[string]any{"op": "replace", "find": "Ada", "with": "Ada, as they wrote her"}, theirs: "as they wrote her",
			says: blockTokens,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := documentFor(t, row.name)
			op := row.op(t, document)
			read := apitest.ReadDocumentPrecondition(t, handler, document)
			if response := edit(t, "/api/v1", document, row.other, nil); response.Code != http.StatusOK {
				t.Fatalf("the other writer's edit: status=%d body=%s", response.Code, response.Body.String())
			}
			changed := apitest.ReadDocumentPrecondition(t, handler, document)
			if !strings.Contains(changed.Markdown, row.theirs) {
				t.Fatalf("the document after the other writer's edit = %q, want %q in it", changed.Markdown, row.theirs)
			}
			stands := func(after string) {
				t.Helper()
				if got := apitest.ReadDocumentPrecondition(t, handler, document).Markdown; got != changed.Markdown {
					t.Fatalf("the document after %s = %q, want the other writer's %q", after, got, changed.Markdown)
				}
			}

			for name, rest := range map[string]map[string]any{"no precondition": nil, "a count of deletes alone": {"delete_count": 0}} {
				response := edit(t, "/api/v2", document, op, rest)
				code, says := testserver.RefusalOf(t, response)
				if response.Code != http.StatusPreconditionRequired || code != apicode.EditPreconditionRequired.Name() {
					t.Fatalf("%s: status=%d body=%s, want 428 %s", name, response.Code, response.Body.String(), apicode.EditPreconditionRequired.Name())
				}
				names := []string{"operation 0: a " + op["op"].(string), "dispatch doc-read", "GET /api/v2/artifacts/{id}?include=text", "precondition.document"}
				if block, named := op["block"].(string); named {
					names = append(names, "block "+strconv.Quote(block))
				}
				for _, want := range append(names, row.says...) {
					if !strings.Contains(says, want) {
						t.Errorf("%s: the refusal says %q, want %q in it", name, says, want)
					}
				}
				tokens := []string{changed.Token}
				for _, block := range apitest.ReadDocumentPreconditionBlocks(t, handler, document) {
					tokens = append(tokens, block.Token)
				}
				for _, shown := range tokens {
					if strings.Contains(response.Body.String(), shown) {
						t.Errorf("%s: the refusal %s shows the present token %s", name, response.Body.String(), shown)
					}
				}
				stands("an edit with " + name)
			}

			stale := edit(t, "/api/v2", document, op, token(read.Token))
			if code, _ := testserver.RefusalOf(t, stale); stale.Code != http.StatusConflict || code != apicode.PreconditionFailed.Name() {
				t.Fatalf("the token of a read before the other writer's edit: status=%d body=%s, want 409 PRECONDITION_FAILED", stale.Code, stale.Body.String())
			}
			stands("an edit with a stale token")

			if fresh := edit(t, "/api/v2", document, op, token(changed.Token)); fresh.Code != http.StatusOK {
				t.Fatalf("the token of a new read: status=%d body=%s, want 200", fresh.Code, fresh.Body.String())
			}
			if got := apitest.ReadDocumentPrecondition(t, handler, document).Markdown; strings.Contains(got, row.theirs) || !strings.Contains(got, row.left) {
				t.Fatalf("the document after the edit with a new token = %q, want no %q and %q", got, row.theirs, row.left)
			}
		})

		t.Run(row.name+" on the old route", func(t *testing.T) {
			document := documentFor(t, "Old "+row.name)
			if response := edit(t, "/api/v1", document, row.op(t, document), nil); response.Code != http.StatusOK {
				t.Fatalf("no precondition on the old route: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
		})
	}

	for _, row := range []struct {
		name string
		op   map[string]any
	}{
		{"a replace by quoted text", map[string]any{"op": "replace", "find": "A paragraph.", "with": "Another paragraph."}},
		{"a replace by quoted text in a typed block", map[string]any{"op": "replace", "find": "Its only paragraph.", "with": "Its other paragraph."}},
		{"a delete by quoted text", map[string]any{"op": "delete", "find": "A paragraph."}},
		{"a delete of a list item's quoted text", map[string]any{"op": "delete", "find": "Parent"}},
		{"an insert", map[string]any{"op": "insert", "after": "end", "markdown": "A last line."}},
		{"a move of a block", map[string]any{"op": "move", "block": "n1", "before": "start"}},
	} {
		t.Run(row.name+" needs none", func(t *testing.T) {
			document := documentFor(t, row.name)
			if response := edit(t, "/api/v2", document, row.op, nil); response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body.String())
			}
		})
	}
	t.Run("a retype of a paragraph needs none", func(t *testing.T) {
		document := documentFor(t, "Retyped paragraph")
		paragraph := testserver.ParagraphIDOf(t, handler, document, "A paragraph.")
		if response := edit(t, "/api/v2", document, map[string]any{"op": "retype", "block": paragraph, "type": "callout", "attributes": oldCallout}, nil); response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body.String())
		}
	})
	t.Run("a batch is refused whole and its refusal names the operation", func(t *testing.T) {
		document := documentFor(t, "Batch")
		before := apitest.ReadDocumentPrecondition(t, handler, document).Markdown
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", map[string]any{"ops": []map[string]any{
			{"op": "replace", "find": "Lead.", "with": "A new lead."},
			{"op": "delete", "find": "- Other"},
			{"op": "delete", "block": "n1"},
		}}, "alice")
		code, says := testserver.RefusalOf(t, response)
		if response.Code != http.StatusPreconditionRequired || code != apicode.EditPreconditionRequired.Name() ||
			!strings.Contains(says, `operation 1: a delete that picks the list item "- Other" by its marker`) {
			t.Fatalf("status=%d body=%s, want 428 %s for operation 1", response.Code, response.Body.String(), apicode.EditPreconditionRequired.Name())
		}
		if got := apitest.ReadDocumentPrecondition(t, handler, document).Markdown; got != before {
			t.Fatalf("the document after the refused batch = %q, want %q", got, before)
		}
	})
	t.Run("an edit refused for another cause keeps that refusal", func(t *testing.T) {
		document := documentFor(t, "Other refusals")
		for _, refused := range []struct {
			name   string
			ops    []map[string]any
			rest   map[string]any
			status int
			code   apicode.Code
		}{
			{"a delete of a block that the document does not hold", []map[string]any{{"op": "delete", "block": "absent"}}, nil, http.StatusNotFound, apicode.TargetNotFound},
			{"a row outside the table", []map[string]any{{"op": "delete_row", "block": apitest.TableBlockOf(t, listedBlocks(t, handler, document)).ID, "index": 9}}, nil, http.StatusBadRequest, apicode.InvalidOp},
			{"a later operation that finds nothing", []map[string]any{{"op": "delete", "block": "n1"}, {"op": "replace", "find": "Absent words.", "with": "Words."}}, nil, http.StatusNotFound, apicode.TargetNotFound},
			{"tokens that leave out the block", []map[string]any{{"op": "delete", "block": "n1"}},
				map[string]any{"precondition": map[string]any{"blocks": []model.EditBlockPrecondition{tokenOf(t, handler, document, "A paragraph.")}}}, http.StatusBadRequest, apicode.InvalidPrecondition},
		} {
			body := map[string]any{"ops": refused.ops}
			for member, value := range refused.rest {
				body[member] = value
			}
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, "alice")
			if code, _ := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code.Name() {
				t.Errorf("%s: status=%d body=%s, want %d %s", refused.name, response.Code, response.Body.String(), refused.status, refused.code.Name())
			}
		}
	})
}

var contentToken = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

func TestAnEditAnswersATokenOnlyToASenderOfTheDocumentsToken(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits")
	handler, _, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ANSWERS", "Tokens of an answer", "Lead.").Key
	insert := []map[string]any{{"op": "insert", "after": "end", "markdown": "A last line."}}
	rewrite := []map[string]any{{"op": "replace", "find": "A paragraph.", "with": "Another paragraph."}}
	same := []map[string]any{{"op": "replace", "find": "A paragraph.", "with": "A paragraph."}}
	none := []map[string]any{}
	const v2, v1, slug = "/api/v2/artifacts/{id}/edits", "/api/v1/artifacts/{id}/edits", "/api/v1/issues/{key}/artifacts/{slug}/edits"
	nothing := func(*testing.T, string) map[string]any { return map[string]any{} }
	count := func(*testing.T, string) map[string]any { return map[string]any{"delete_count": 0} }
	document := func(t *testing.T, id string) map[string]any {
		return map[string]any{"precondition": map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, id).Token}}
	}
	blocks := func(t *testing.T, id string) map[string]any {
		return map[string]any{"precondition": map[string]any{"blocks": []model.EditBlockPrecondition{tokenOf(t, handler, id, "A paragraph.")}}}
	}
	for _, row := range []struct {
		name, path string
		ops        []map[string]any
		sent       func(t *testing.T, document string) map[string]any
		token      bool
	}{
		{"the document's token", v2, insert, document, true},
		{"the document's token on an edit that changes nothing", v2, same, document, true},
		{"the document's token on an empty batch", v2, none, document, true},
		{"no token", v2, insert, nothing, false},
		{"a count of deletes alone", v2, insert, count, false},
		{"no token on an edit that changes nothing", v2, same, nothing, false},
		{"no token on an empty batch", v2, none, nothing, false},
		{"block tokens alone", v2, rewrite, blocks, false},
		{"block tokens alone on an edit that changes nothing", v2, same, blocks, false},
		{"block tokens alone on an empty batch", v2, none, blocks, false},
		{"no token on the old route", v1, insert, nothing, true},
		{"no token on an empty batch on the old route", v1, none, nothing, true},
		{"block tokens alone on the old route", v1, rewrite, blocks, true},
		{"no token on the old route by slug", slug, insert, nothing, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			artifact := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, strings.ReplaceAll(row.name, " ", "-")+".md", unquotedRemovalSpec).Artifact
			body := row.sent(t, artifact.ID)
			body["ops"] = row.ops
			path := strings.NewReplacer("{id}", artifact.ID, "{key}", issue, "{slug}", artifact.Slug).Replace(row.path)
			key := uuid.NewString()
			first := apitest.KeyedRequest(t, handler, http.MethodPost, path, body, "alice", key)
			replay := apitest.KeyedRequest(t, handler, http.MethodPost, path, body, "alice", key)
			present := apitest.ReadDocumentPrecondition(t, handler, artifact.ID).Token
			for name, response := range map[string]*httptest.ResponseRecorder{"the edit": first, "its replay": replay} {
				if response.Code != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
				}
				if row.path == v2 {
					contract.HoldStatusOrDefault(t, route, response)
				}
				token, answered := apitest.DecodeBody[map[string]any](t, response)["token"]
				if answered != row.token || answered && token != present {
					t.Errorf("%s answers the token %v (%t), want the document's %s (%t): %s", name, token, answered, present, row.token, response.Body.String())
				}
				if shown := contentToken.FindAllString(response.Body.String(), -1); !row.token && len(shown) != 0 {
					t.Errorf("%s shows the tokens %v, want none: %s", name, shown, response.Body.String())
				}
			}
			if replay.Header().Get("Idempotency-Replayed") == "" {
				t.Errorf("the second request was no replay of the first: %v", replay.Header())
			}
		})
	}
}

func TestAnAnswerGivesNothingThatRemovesTextItsSenderDidNotRead(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "UNREAD", "Text that the sender did not read", "Lead.").Key
	edit := func(t *testing.T, document string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, "alice")
	}
	const theirs = "what the other writer added"
	for _, row := range []struct {
		name     string
		op       map[string]any
		guard    string
		rewrites string
	}{
		{name: "an insert without a token", op: map[string]any{"op": "insert", "after": "end", "markdown": "A last line."}},
		{name: "an insert under the token of another block", op: map[string]any{"op": "insert", "after": "Its only paragraph.", "markdown": "A second paragraph."}, guard: "Its only paragraph."},
		{name: "a replace that rewrites a block whose token it leaves out", op: map[string]any{
			"op": "replace", "find": "Its only paragraph.", "with": ":::callout{#n1 kind=\"note\" title=\"Old title\"}\nA new paragraph.\n:::",
		}, guard: "Its only paragraph.", rewrites: "n1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, strings.ReplaceAll(row.name, " ", "-")+".md", unquotedRemovalSpec).Artifact.ID
			block := testserver.ParagraphIDOf(t, handler, document, "A paragraph.")
			sent := map[string]any{"ops": []map[string]any{row.op}}
			if row.guard != "" {
				sent["precondition"] = map[string]any{"blocks": []model.EditBlockPrecondition{tokenOf(t, handler, document, row.guard)}}
			}
			apitest.WantStatus(t, "the other writer's edit", edit(t, document, map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "A paragraph.", "with": "A paragraph, and " + theirs + "."}},
			}), http.StatusOK)
			var rewritten []model.EditBlockPrecondition
			for _, listed := range listedBlocks(t, handler, document) {
				if listed.ID == row.rewrites {
					rewritten = append(rewritten, model.EditBlockPrecondition{ID: listed.ID, Token: listed.Token})
				}
			}
			answer := apitest.WantStatus(t, row.name, edit(t, document, sent), http.StatusOK)

			unguarded := apitest.DecodeBody[struct {
				Blocks []model.EditBlockPrecondition `json:"unguarded_blocks"`
			}](t, answer).Blocks
			if !slices.Equal(unguarded, rewritten) {
				t.Errorf("the answer lists the rewritten blocks %v, want %v, with the token from before the edit", unguarded, rewritten)
			}
			for _, target := range []string{block, "n1"} {
				removal := map[string]any{"ops": []map[string]any{{"op": "delete", "block": target}}}
				tried := map[string]map[string]any{"no token": nil}
				for _, token := range contentToken.FindAllString(answer.Body.String(), -1) {
					tried["the document token "+token] = map[string]any{"document": token}
					tried["the block token "+token] = map[string]any{"blocks": []model.EditBlockPrecondition{{ID: target, Token: token}}}
				}
				for name, precondition := range tried {
					if precondition != nil {
						removal["precondition"] = precondition
					} else {
						delete(removal, "precondition")
					}
					if response := edit(t, document, removal); response.Code != http.StatusPreconditionRequired && response.Code != http.StatusConflict {
						t.Errorf("a delete of block %q with %s from the answer: status=%d body=%s, want a refusal", target, name, response.Code, response.Body.String())
					}
				}
			}
			if got := apitest.ReadDocumentPrecondition(t, handler, document).Markdown; !strings.Contains(got, theirs) {
				t.Errorf("the document at the end = %q, want %q in it", got, theirs)
			}
		})
	}
}

const everyNodeSpec = `# A heading

A paragraph with a note[^1].

- A bullet
  - A nested bullet
- [ ] A task

1. A number

> A quote.

` + "```go\ncode()\n```" + `

---

:::callout{#n1 kind="note"}
In a typed block.
:::

| Name | Size |
| --- | --- |
| Ada | 1 |
| Bob | 2 |

[^1]: The note.
`

var readInARefusal = regexp.MustCompile(`GET (/api/v2/artifacts/\{id\}\?include=[a-z,]+)`)

func TestARefusalForWantOfATokenNamesTheTokenThatWorks(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KINDS", "A token for each kind of node", "Lead.").Key
	upload := func(t *testing.T, name string) (string, *pmdoc.Node) {
		t.Helper()
		document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, name+".md", everyNodeSpec).Artifact.ID
		tree, err := docs.StoredTreeForTest(t.Context(), database, document)
		if err != nil {
			t.Fatalf("read the stored tree: %v", err)
		}
		return document, tree
	}
	firstOf := func(tree *pmdoc.Node, kind string) string {
		found := ""
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if found == "" && node.Type == kind {
				found = node.ID()
			}
			return found == ""
		})
		return found
	}
	kinds := map[string]bool{}
	_, tree := upload(t, "all")
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" {
			kinds[node.Type] = true
		}
		return true
	})
	unfit := map[string]bool{"footnote_definition": true, "table_cell": true, "table_header": true}
	without := map[string]bool{}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		t.Run(kind, func(t *testing.T) {
			document, tree := upload(t, kind)
			target := firstOf(tree, kind)
			edit := func(precondition map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"ops": []map[string]any{{"op": "delete", "block": target}}}
				if precondition != nil {
					body["precondition"] = precondition
				}
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, "alice")
			}
			refused := edit(nil)
			t.Logf("a delete of a %s without a token: %d %s", kind, refused.Code, refused.Body.String())
			code, says := testserver.RefusalOf(t, refused)
			if kind == "table_header_row" && refused.Code == http.StatusBadRequest && code == apicode.InvalidOp.Name() {
				return
			}
			if refused.Code != http.StatusPreconditionRequired {
				t.Fatalf("a delete of a %s without a token: %d %s, want 428", kind, refused.Code, refused.Body.String())
			}
			withToken, withTokenCode := http.StatusOK, ""
			if unfit[kind] {
				withToken, withTokenCode = http.StatusBadRequest, apicode.InvalidOp.Name()
			}
			var listed []model.EditBlockPrecondition
			for _, block := range listedBlocks(t, handler, document) {
				listed = append(listed, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
			}
			byBlocks := strings.Contains(says, "precondition.blocks")
			if tokenless := strings.Contains(says, "has no token of its own"); tokenless == byBlocks {
				t.Fatalf("the refusal says %q, want either the way by precondition.blocks or that the block has no token of its own", says)
			}
			follow := func(name string, precondition map[string]any, status int, code string) {
				t.Helper()
				response := edit(precondition)
				if got, _ := testserver.RefusalOf(t, response); response.Code != status || got != code {
					t.Errorf("%s: status=%d body=%s, want %d %s: the refusal says %q", name, response.Code, response.Body.String(), status, code, says)
				}
			}
			if byBlocks {
				reads := readInARefusal.FindAllStringSubmatch(says, -1)
				if len(reads) == 0 {
					t.Fatalf("the refusal %q names no read", says)
				}
				read := apitest.DecodeBody[core.ArtifactV2](t, apitest.WantStatus(t, "the read that the refusal names for block tokens", apitest.DispatchRequest(
					t, handler, http.MethodGet, strings.ReplaceAll(reads[len(reads)-1][1], "{id}", document), nil, "alice"), http.StatusOK))
				if present := apitest.ReadDocumentPrecondition(t, handler, document).Markdown; read.Markdown == nil || *read.Markdown != present || read.Blocks == nil {
					t.Fatalf("the read %q does not show the text that its tokens guard", reads[len(reads)-1][1])
				}
				var own []model.EditBlockPrecondition
				for _, block := range *read.Blocks {
					if block.ID == target {
						own = append(own, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
					}
				}
				follow("the block's own token", map[string]any{"blocks": own}, withToken, withTokenCode)
				return
			}
			without[kind] = true
			follow("each token that a read lists", map[string]any{"blocks": listed}, http.StatusBadRequest, apicode.InvalidPrecondition.Name())
			follow("the document's token", map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, document).Token}, withToken, withTokenCode)
		})
	}
	if want := map[string]bool{"list_item": true, "table_cell": true, "table_header": true, "table_row": true}; !maps.Equal(without, want) {
		t.Errorf("the refusal names no block token for %v, want %v", without, want)
	}
}

func TestARefusalForWantOfATokenOffersOnlyTokensThatLetTheBatchThrough(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OFFERS", "Tokens that a refusal offers", "Lead.").Key
	removal := map[string]any{"op": "delete", "block": "n1"}
	atTheEnd := map[string]any{"op": "insert", "after": "end", "markdown": "A last line."}
	for _, row := range []struct {
		name   string
		ops    []map[string]any
		guards []string
	}{
		{"a replace that rewrites the typed block around its quote", []map[string]any{
			{"op": "replace", "find": "Its only paragraph.", "with": ":::callout{#n1 kind=\"note\" title=\"Old title\"}\nA new paragraph.\n:::"},
		}, []string{"n1", "Its only paragraph."}},
		{"a delete and a replace in another block", []map[string]any{
			removal, {"op": "replace", "find": "A paragraph.", "with": "Another paragraph."},
		}, []string{"n1", "A paragraph."}},
		{"a delete and an insert at the end", []map[string]any{removal, atTheEnd}, nil},
		{"an insert at the end and a delete", []map[string]any{atTheEnd, removal}, nil},
		{"a delete and an insert under a heading that the batch writes", []map[string]any{
			{"op": "insert", "after": "A paragraph.", "markdown": "# A new heading"}, removal, {"op": "insert", "after": "heading:A new heading", "markdown": "Its text."},
		}, nil},
		{"a delete and a replace in a block that the batch writes", []map[string]any{
			{"op": "insert", "after": "A paragraph.", "markdown": "A new line."}, removal, {"op": "replace", "find": "A new line.", "with": "A newer line."},
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, strings.ReplaceAll(row.name, " ", "-")+".md", unquotedRemovalSpec).Artifact.ID
			edit := func(name string, precondition map[string]any, status int, code string) string {
				t.Helper()
				body := map[string]any{"ops": row.ops}
				if precondition != nil {
					body["precondition"] = precondition
				}
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, "alice")
				got, says := testserver.RefusalOf(t, response)
				if response.Code != status || got != code {
					t.Fatalf("the batch with %s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
				}
				return says
			}
			says := edit("no token", nil, http.StatusPreconditionRequired, apicode.EditPreconditionRequired.Name())
			if !strings.Contains(says, "precondition.document") {
				t.Errorf("the refusal says %q, want the way by the document's token", says)
			}
			var listed, guards []model.EditBlockPrecondition
			for _, block := range listedBlocks(t, handler, document) {
				listed = append(listed, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
			}
			for _, guard := range row.guards {
				at := slices.IndexFunc(listed, func(block model.EditBlockPrecondition) bool { return block.ID == guard })
				if at < 0 {
					guards = append(guards, tokenOf(t, handler, document, guard))
				} else {
					guards = append(guards, listed[at])
				}
			}
			if offered := strings.Contains(says, "precondition.blocks"); offered != (row.guards != nil) {
				t.Errorf("the refusal says %q, which offers block tokens: %t, want %t", says, offered, row.guards != nil)
			}
			if row.guards == nil {
				edit("each block token that a read lists", map[string]any{"blocks": listed}, http.StatusBadRequest, apicode.InvalidPrecondition.Name())
				edit("the document's token", map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, document).Token}, http.StatusOK, "")
				return
			}
			if !strings.Contains(says, "quotes text in") {
				t.Errorf("the refusal says %q, which leaves out the token of the block that an operation quotes", says)
			}
			edit("no token of the block that it quotes", map[string]any{"blocks": guards[:1]}, http.StatusBadRequest, apicode.InvalidPrecondition.Name())
			edit("the tokens that the refusal offers", map[string]any{"blocks": guards}, http.StatusOK, "")
		})
	}
}

func TestAnInsertThatDoesNotFitOffersNoPlaceThatTheBatchCannotTakeWithoutAToken(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.PreconditionTestHandler(t)
	document := apitest.CreateInteractionIssue(t, handler, "PLACES", "A place that needs a token", apitest.TypedInsertSpec).PrimaryArtifactID
	inside := testserver.ParagraphIDOf(t, handler, document, "The read succeeds.")
	last := testserver.ParagraphIDOf(t, handler, document, "After.")
	batch := func(after string, precondition map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"ops": []map[string]any{
			{"op": "insert", "after": "block:" + after, "markdown": "## Latency"},
			{"op": "delete", "block": last},
		}}
		if precondition != nil {
			body["precondition"] = precondition
		}
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, "alice")
	}
	const offer = `(after: "block:r1")`
	token := map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, document).Token}
	refusal := func(name string, response *httptest.ResponseRecorder) string {
		t.Helper()
		code, says := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != apicode.InsertDoesNotFit.Name() {
			t.Fatalf("%s: status=%d body=%s, want 400 %s", name, response.Code, response.Body.String(), apicode.InsertDoesNotFit.Name())
		}
		return says
	}
	if says := refusal("the batch without a token", batch(inside, nil)); strings.Contains(says, offer) || !strings.Contains(says, "operation 1: a delete of block "+strconv.Quote(last)) {
		t.Errorf("the refusal without a token says %q, want no %q and the delete that needs a token", says, offer)
	}
	if says := refusal("the batch with the document's token", batch(inside, token)); !strings.Contains(says, offer) {
		t.Errorf("the refusal with the document's token says %q, want %q", says, offer)
	}
	if response := batch("r1", token); response.Code != http.StatusOK {
		t.Errorf("the place that the refusal with a token offers: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func tokenOf(t *testing.T, handler http.Handler, document, text string) model.EditBlockPrecondition {
	t.Helper()
	block := listedBlock(t, handler, document, "paragraph", text)
	return model.EditBlockPrecondition{ID: block.ID, Token: block.Token}
}
