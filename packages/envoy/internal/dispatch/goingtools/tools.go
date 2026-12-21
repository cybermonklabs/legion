// Package goingtools describes Dispatch tools without granting access to any route.
package goingtools

import (
	"net/http"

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
}

// Tool pairs the generated specification with the routes this registry binds to it.
// Treat the specification and routes as read-only.
type Tool struct {
	Spec   toolspec.DispatchTool
	Routes []Route
}

// Lookup returns a bound tool. A write awaiting a v2 route has a nil route slice.
func Lookup(name string) (Tool, bool) {
	rows, bound := readRoutes[name]
	if !bound {
		rows, bound = writeRoutesV2[name]
	}
	if index, found := specIndex[name]; bound && found {
		return Tool{Spec: toolspec.DispatchTools[index], Routes: rows}, true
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

// WritesV2 returns the v2 write bindings. Do not modify the table or its rows.
func WritesV2() map[string][]Route { return writeRoutesV2 }

// writeRoutesV2 keeps the successor of each v1 write in route selection order. A nil
// entry means the operation has no successor yet. State routes bind a fixed body member;
// document edit routes take an ID rather than an owner and slug.
var writeRoutesV2 = map[string][]Route{
	"dispatch_issue": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues", Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {{
		Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"child_of", "affects"},
	}},
	"dispatch_claim": {
		{
			Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim",
			Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/claim",
			Path: map[string]string{"key": "issue"},
		},
	},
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
	// A follow and an unfollow of an ask, the successors of their /api/v1 ask rows. Their /api/v1
	// comment thread rows await their /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), so a
	// call at /api/v2 that names a comment fills no row here.
	"dispatch_follow": {{
		Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/followers/{session_id}",
		Path:      map[string]string{"id": "ask", "session_id": CallerSession},
		Relations: []string{"followed_by"},
	}},
	"dispatch_unfollow": {{
		Method: http.MethodDelete, Pattern: "/api/v2/asks/{id}/followers/{session_id}",
		Path:      map[string]string{"id": "ask", "session_id": CallerSession},
		Relations: []string{"followed_by"},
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
}
