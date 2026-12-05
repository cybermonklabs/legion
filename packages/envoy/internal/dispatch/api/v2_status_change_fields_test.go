package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestEveryPatchMemberButTheStatusOnesIsRefusedBesideAV2StatusChange reflects over the JSON
// members of updateIssueInput and sends each beside status and a status-change option (dry_run,
// then include_children) on PATCH /api/v2/issues/{key}. Every member except status,
// expected_sequence and actor must answer 400 STATUS_CHANGE_INPUT and change nothing. Any member
// updateIssueInput gains enters this walk the moment it is declared.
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
	// The create answers the sequence its write phase committed, issue.created's; its fill then
	// appends the artifact.digest of version 1 of the spec and of the decisions query (R14's hash
	// gate), so the issue each refusal must leave unchanged is the one a read after the create
	// answers.
	settled := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+decodeBody[model.Issue](t, created).Key, nil, "alice")
	if settled.Code != http.StatusOK {
		t.Fatalf("read target after create: status=%d body=%s", settled.Code, settled.Body.String())
	}
	target := decodeBody[model.Issue](t, settled)

	allowed := map[string]bool{
		"status":            true,
		"expected_sequence": true,
		"actor":             true,
	}

	// Sample JSON values that decode cleanly into each field's Go type before statusChangeInput
	// inspects them.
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
		"advances":                     []string{"prio-1"},
		"advances_revision":            int64(1),
		"components":                   map[string]any{"mode": "none"},
		"repo":                         "acme/widgets",
		"due_date":                     "2026-12-03",
		"refuse_open_foreign_children": true,
	}

	// sampleForType synthesizes a non-zero JSON value for a field not listed in samples, so a
	// newly added struct field is still exercised on the moment it is declared.
	sampleForType := func(ft reflect.Type) any {
		if ft == reflect.TypeOf(json.RawMessage{}) {
			return "2026-12-03"
		}
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch ft.Kind() {
		case reflect.String:
			return "x"
		case reflect.Bool:
			return true
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return 1
		case reflect.Slice:
			return []any{}
		case reflect.Struct, reflect.Map:
			return map[string]any{}
		default:
			return "x"
		}
	}

	inputType := reflect.TypeOf(updateIssueInput{})
	checked := 0
	for i := range inputType.NumField() {
		field := inputType.Field(i)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" || allowed[name] {
			continue
		}
		checked++
		value, ok := samples[name]
		if !ok {
			value = sampleForType(field.Type)
		}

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
	if checked == 0 {
		t.Fatal("reflection found no non-status members on updateIssueInput")
	}
}
