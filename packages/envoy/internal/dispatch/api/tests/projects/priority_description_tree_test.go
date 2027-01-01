//go:build testhooks

package projects_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestAPriorityDescriptionNested4000DeepReadsBackAsATreeOfItsOwnText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	nested := func(marker string) string {
		return strings.Repeat(marker+"a ", 4_000) + "b" + strings.Repeat(" c"+marker, 4_000)
	}

	written := nested("*")
	created := priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "nested-deep", "title": "Nested deep", "description": written}, http.StatusCreated)
	requireTextTree(t, "the create's answer", apitest.DecodeBody[displaymodel.Priority](t, created).DescriptionTree, written)
	if _, held := testserver.StoredTreeOf(t, database, written); !held {
		t.Error("the create stored no display tree of the description it wrote")
	}

	requireTextTree(t, "the listing",
		displaymodel.DisplayTree(apitest.TreeAt(t, handler, "/api/v1/priorities", "priorities.0.description_tree")), written)

	rewritten := nested("_")
	patched := priorityTreesRequest(t, handler, http.MethodPatch, "/api/v1/priorities/nested-deep",
		map[string]any{"description": rewritten}, http.StatusOK)
	requireTextTree(t, "the write's answer", apitest.DecodeBody[displaymodel.Priority](t, patched).DescriptionTree, rewritten)
	if _, held := testserver.StoredTreeOf(t, database, rewritten); !held {
		t.Error("the write stored no display tree of the description it wrote")
	}
}

func priorityTreesRequest(t *testing.T, handler http.Handler, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	sent, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s %s: %v", method, target, err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(sent))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s: status=%d, want %d; body=%.500s", method, target, response.Code, want, response.Body.String())
	}
	return response
}

func requireTextTree(t *testing.T, where string, tree displaymodel.DisplayTree, text string) {
	t.Helper()
	if tree == nil {
		t.Fatalf("%s carries no description_tree", where)
	}
	var root apitest.SnippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("%s: decode the description_tree: %v", where, err)
	}
	var words strings.Builder
	marks := 0
	var walk func(apitest.SnippetNode)
	walk = func(node apitest.SnippetNode) {
		words.WriteString(node.Text)
		marks += len(node.Marks)
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	if marks != 0 {
		t.Fatalf("%s: the description_tree carries %d marks, want the emphasis nested past maxInlineNesting read as text",
			where, marks)
	}
	if read := words.String(); read != text {
		t.Fatalf("%s: the description_tree holds %d characters of text, want the description's own %d (%.60q…)",
			where, len(read), len(text), read)
	}
}
