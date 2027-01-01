//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAV2AcceptanceWriteWaitsForAnOpenChildOfAnotherProject(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	parent, child := apitest.CreateListedIssues(t, handler, "CORE", 1)[0], apitest.CreateListedIssues(t, handler, "SIDE", 1)[0]
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parent, child); err != nil {
		t.Fatalf("put %s under %s: %v", child, parent, err)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+parent,
		map[string]any{"status": "done", "refuse_open_foreign_children": true}, "alice")
	if refused.Code != http.StatusConflict {
		t.Fatalf("the acceptance write over an open child answered %d %s, want 409 FOREIGN_CHILD_OPEN", refused.Code, refused.Body.String())
	}
	refusal := apitest.DecodeBody[apitest.ForeignChildOpenAnswer](t, refused)
	if refusal.Code != "FOREIGN_CHILD_OPEN" || len(refusal.Issues) != 1 || refusal.Issues[0].Key != child || refusal.Issues[0].Project != "SIDE" {
		t.Fatalf("the refusal is %+v, want FOREIGN_CHILD_OPEN naming %s of SIDE", refusal, child)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+parent, nil, "alice")
	if status := apitest.DecodeBody[model.Issue](t, read).Status; status == "done" {
		t.Fatalf("the refused write left %s done", parent)
	}

	beside := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+parent,
		map[string]any{"status": "in_progress", "refuse_open_foreign_children": true}, "alice")
	if code, _ := testserver.RefusalOf(t, beside); beside.Code != http.StatusBadRequest || code != "INVALID_ISSUE" {
		t.Fatalf("the field beside status in_progress answered %d %s, want 400 INVALID_ISSUE", beside.Code, beside.Body.String())
	}
}
