// Package goingtools describes Dispatch tools without granting access to any route.
package goingtools

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// CallerSession binds a route placeholder to the caller's session, not a tool argument.
const CallerSession = "@session"

// Route describes one installed API route a tool can call. API owns translation and admission.
type Route struct {
	Method       string
	Pattern      string
	Path         map[string]string
	WhenArgument string
	WhenValue    any
	Relations    []string
	Body         map[string]any
	// BodyArguments maps a tool argument to a differently named JSON member.
	BodyArguments map[string]string
	UndoRoutes    []string
}

// Tool pairs the generated specification with the routes this registry binds to it.
// Treat the specification and routes as read-only.
type Tool struct {
	Spec   toolspec.DispatchTool
	Routes []Route
	Class  WriteClass
	Undo   UndoKind
	Event  string
}

// Lookup returns a bound tool. A write awaiting a v2 route has a nil route slice.
func Lookup(name string) (Tool, bool) {
	index, found := specIndex[name]
	if !found {
		return Tool{}, false
	}
	spec := toolspec.DispatchTools[index]
	if write, bound := fieldWrites[name]; bound {
		return write.tool(spec), true
	}
	if rows, bound := readRoutes[name]; bound {
		return Tool{Spec: spec, Routes: rows}, true
	}
	if rows, bound := writeRoutesV2[name]; bound {
		return Tool{Spec: spec, Routes: rows}, true
	}
	return Tool{}, false
}

var specIndex = func() map[string]int {
	index := make(map[string]int, len(toolspec.DispatchTools))
	for i, spec := range toolspec.DispatchTools {
		index[spec.Name] = i
	}
	return index
}()

// WritesV2 returns the legacy catalogue's write bindings. Do not modify the table or its rows.
func WritesV2() map[string][]Route { return writeRoutesV2 }

// The legacy caller sends body arguments by their own names. Leave out rows whose
// bindings it cannot honor: sending blocked_by instead of needs_add or needs_remove
// would replace an issue's whole blocker list.
func legacyWritesV2(table map[string][]Route) map[string][]Route {
	for name, write := range fieldWrites {
		if !slices.ContainsFunc(write.routes, func(row Route) bool { return len(row.BodyArguments) != 0 }) {
			table[name] = write.routes
		}
	}
	return table
}

// A nil entry means the operation has no v2 successor yet.
var writeRoutesV2 = legacyWritesV2(map[string][]Route{
	"dispatch_ask": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/asks",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/asks",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Method: http.MethodPatch, Pattern: "/api/v2/asks/{id}",
		Path: map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "resolved",
			Body: map[string]any{"state": "resolved"},
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "retracted",
			Body: map[string]any{"state": "retracted"},
		},
	},
	"dispatch_resolve_comment": {{
		Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state",
		Path: map[string]string{"id": "comment"}, Body: map[string]any{"state": "resolved"},
	}},
	"dispatch_comment": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/comments",
			Path:      map[string]string{"session_id": "session"},
			Relations: []string{"answers", "replies_to"},
		},
	},
	"dispatch_suggest": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	// The corrections of a post, each at the /api/v2 route its /api/v1 row names.
	"dispatch_edit_comment": {{
		Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}",
		Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}",
		Path: map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/messages",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/messages/{id}/replies",
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Method: http.MethodPatch, Pattern: "/api/v2/messages/{id}",
		Path: map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Method: http.MethodDelete, Pattern: "/api/v2/messages/{id}",
		Path: map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/messages",
		Path: map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/edits",
		Path:      map[string]string{"id": "artifact"},
		Relations: []string{"mentions", "needs", "serves"},
	}},
	"dispatch_request_approval": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/approval-requests",
		Path: map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/plan-reviews",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/results/{id}/state",
			Path: map[string]string{"id": "retract"}, Body: map[string]any{"state": "retracted"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/results",
			Path: map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Method: http.MethodPost, Pattern: "/api/v2/deploys"}},
	"dispatch_artifact": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/artifacts",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/artifacts",
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/artifacts",
			Path: map[string]string{"session_id": CallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Method: http.MethodDelete, Pattern: "/api/v2/artifacts/{id}",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/restores",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/architecture-syncs",
		Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	// The phase is a member of the v2 body rather than a segment of the path, so the tool's own
	// phase argument is sent in the body with the handoff's text.
	"dispatch_handoff_write": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/handoffs",
		Path: map[string]string{"key": "issue"},
	}},
	"dispatch_lens": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/lenses",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	// The remaining reasoning writes await their /api/v2 routes.
	"dispatch_finding":    nil,
	"dispatch_risk":       nil,
	"dispatch_constraint": nil,
	"dispatch_pointer":    nil,
})
