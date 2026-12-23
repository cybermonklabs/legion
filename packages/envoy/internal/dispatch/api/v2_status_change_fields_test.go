package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestEveryPatchMemberButTheStatusOnesIsRefusedBesideAV2StatusChange sends each non-status member
// of PATCH /api/v2/issues/{key} beside status and a status-change option (dry_run, then
// include_children). Each must answer 400 STATUS_CHANGE_INPUT and change nothing.
func TestEveryPatchMemberButTheStatusOnesIsRefusedBesideAV2StatusChange(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "ACME")

	otherResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ACME", "title": "Neighbour", "force": true,
	}, "alice")
	if otherResp.Code != http.StatusCreated {
		t.Fatalf("create neighbour: status=%d body=%s", otherResp.Code, otherResp.Body.String())
	}
	other := decodeBody[model.Issue](t, otherResp)

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ACME", "title": "Target", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create target: status=%d body=%s", created.Code, created.Body.String())
	}
	target := decodeBody[model.Issue](t, created)

	// Sample JSON values of the PATCH's non-status members.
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
		}{
			{name: "dry_run", option: "dry_run"},
			{name: "include_children", option: "include_children"},
		} {
			body := map[string]any{
				"status":    "todo",
				mode.option: true,
				name:        value,
			}
			resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+target.Key, body, "alice")
			code, _ := refusalOf(t, resp)
			if resp.Code != http.StatusBadRequest || code != "STATUS_CHANGE_INPUT" {
				t.Errorf("PATCH /api/v2/issues/%s with %s (%s): status=%d code=%q body=%s, want 400 STATUS_CHANGE_INPUT",
					target.Key, name, mode.name, resp.Code, code, resp.Body.String())
			}

			readResp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+target.Key, nil, "alice")
			if readResp.Code != http.StatusOK {
				t.Fatalf("read after %s (%s): status=%d body=%s", name, mode.name, readResp.Code, readResp.Body.String())
			}
			after := decodeBody[model.Issue](t, readResp)
			if after.LastSeq != target.LastSeq || after.Status != target.Status {
				t.Errorf("after refused %s (%s): status=%q last_seq=%d, want status=%q last_seq=%d",
					name, mode.name, after.Status, after.LastSeq, target.Status, target.LastSeq)
			}
		}
	}
}
