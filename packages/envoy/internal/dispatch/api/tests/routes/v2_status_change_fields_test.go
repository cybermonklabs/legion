//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEveryPatchMemberButTheStatusOnesIsRefusedBesideAV2StatusChange(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "ACME")

	otherResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ACME", "title": "Neighbour", "force": true,
	}, "alice")
	if otherResp.Code != http.StatusCreated {
		t.Fatalf("create neighbour: status=%d body=%s", otherResp.Code, otherResp.Body.String())
	}
	other := apitest.DecodeBody[model.Issue](t, otherResp)

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ACME", "title": "Target", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create target: status=%d body=%s", created.Code, created.Body.String())
	}
	target := apitest.DecodeBody[model.Issue](t, created)

	samples := map[string]any{
		"title":                        "Retitled",
		"rank":                         map[string]any{"after": other.Key},
		"labels":                       []string{"api"},
		"labels_add":                   []string{"api"},
		"priority":                     1,
		"route":                        "session:s-1",
		"external_links":               []map[string]any{{"url": "https://example.com/1"}},
		"assignee":                     "alice",
		"parent":                       other.Key,
		"blocked_by":                   []string{other.Key},
		"needs":                        []string{other.Key},
		"advances":                     []string{"prio-1"},
		"advances_revision":            int64(1),
		"components":                   map[string]any{"mode": "none"},
		"repo":                         "acme/widgets",
		"due_date":                     "2026-12-03",
		"refuse_open_foreign_children": true,
	}
	for name, value := range samples {
		for _, mode := range []struct {
			name   string
			option string
			status string
		}{
			{name: "preview move", option: "dry_run", status: "todo"},
			{name: "preview close", option: "dry_run", status: "done"},
			{name: "move children", option: "include_children", status: "todo"},
		} {
			body := map[string]any{
				"status":    mode.status,
				mode.option: true,
				name:        value,
			}
			resp := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+target.Key, body, "alice")
			if mode.status == "done" && (name == "external_links" || name == "repo" || name == "parent") {
				apitest.RequireTaken(t, "preview with "+name, resp, http.StatusOK)
			} else {
				code, _ := testserver.RefusalOf(t, resp)
				if resp.Code != http.StatusBadRequest || code != "STATUS_CHANGE_INPUT" {
					t.Errorf("PATCH /api/v2/issues/%s with %s (%s): status=%d code=%q body=%s, want 400 STATUS_CHANGE_INPUT",
						target.Key, name, mode.name, resp.Code, code, resp.Body.String())
				}
			}

			readResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+target.Key, nil, "alice")
			if readResp.Code != http.StatusOK {
				t.Fatalf("read after %s (%s): status=%d body=%s", name, mode.name, readResp.Code, readResp.Body.String())
			}
			after := apitest.DecodeBody[model.Issue](t, readResp)
			if after.LastSeq != target.LastSeq || after.Status != target.Status {
				t.Errorf("after refused %s (%s): status=%q last_seq=%d, want status=%q last_seq=%d",
					name, mode.name, after.Status, after.LastSeq, target.Status, target.LastSeq)
			}
		}
	}
}
