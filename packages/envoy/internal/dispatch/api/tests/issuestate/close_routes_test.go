//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type closeRoute int

const (
	patchRoute closeRoute = iota
	stateRoute
)

func (r closeRoute) send(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	if r == stateRoute {
		return apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]string{"state": status}, "alice")
	}
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, "alice")
}

func question(id, words string) string {
	return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- Yes: Now.\n- No: Later.\n:::\n", id, words)
}

func insertAtTheEnd(t *testing.T, handler http.Handler, document, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	return edit(t, handler, document, map[string]string{"op": "insert", "after": "end", "markdown": markdown})
}

func edit(t *testing.T, handler http.Handler, document string, op map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{op},
	})
}

func storedState(t *testing.T, database *store.Store, document, block string) string {
	t.Helper()
	tree, err := docs.StoredTreeForTest(context.Background(), database, document)
	if err != nil {
		t.Fatalf("read document %s: %v", document, err)
	}
	state := "no block " + block
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == block {
			shown, _ := pmdoc.AskOf(node).State()
			state = string(shown)
		}
		return true
	})
	return state
}
