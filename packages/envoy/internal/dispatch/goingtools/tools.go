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
	WhenValue    Guard
	Relations    []string
	Body         map[string]any
	Members      map[string]Member
	// BodyArguments maps a tool argument to a differently named JSON member.
	BodyArguments map[string]string
	UndoRoutes    []string
}

// Guard is the value that an argument must have to pick a route: GuardTrue, GuardResolved or
// GuardRetracted. A nil Guard takes each value.
type Guard interface{ takes(value any) bool }

// The values of a Guard.
const (
	GuardTrue      = guardFlag(true)
	GuardResolved  = guardText("resolved")
	GuardRetracted = guardText("retracted")
)

type guardFlag bool

func (guard guardFlag) takes(value any) bool { return value == bool(guard) }

type guardText string

func (guard guardText) takes(value any) bool { return value == string(guard) }

// Picked reports whether arguments, decoded from a call's JSON, give argument a value that guard
// takes. An absent or null argument picks no route.
func Picked(arguments map[string]any, argument string, guard Guard) bool {
	value := arguments[argument]
	return value != nil && (guard == nil || guard.takes(value))
}

type Member struct {
	To     string
	Joins  bool
	List   bool
	Unsent string
}

func (member Member) Sent(value any) any {
	if member.List {
		return []any{value}
	}
	return value
}

var pathNamed = Member{Unsent: "the row's path names the object it names"}
var noPictures = Member{Unsent: "a call carries no file bytes: a client uploads its pictures and links each in the text itself"}

var commentMembers = map[string]Member{
	"quote":        {To: "anchor.quote"},
	"occurrence":   {To: "anchor.occurrence", Joins: true},
	"artifact":     {To: "anchor.artifact", Joins: true},
	"reply_to_ask": {To: "ask_id"},
	"project":      pathNamed,
	"ref":          pathNamed,
	"images":       noPictures,
	"session":      {Unsent: "only the session's own row posts in its conversation"},
}

var directPostMembers = map[string]Member{
	"reply_to_ask": {Unsent: "a direct post is a reply to no ask"},
	"turn":         {Unsent: "a turn is an ask's, and a direct post is a reply to none"},
	"project":      {Unsent: "a direct post belongs to no project"},
	"ref":          {Unsent: "a direct post belongs to no issue and no document"},
	"images":       noPictures,
}

var suggestMembers = map[string]Member{
	"quote":        {To: "anchor.quote"},
	"occurrence":   {To: "anchor.occurrence", Joins: true},
	"artifact":     {To: "anchor.artifact", Joins: true},
	"replace_with": {To: "suggestion.replace_with"},
	"project":      pathNamed,
	"ref":          pathNamed,
}

var retractMembers = func() map[string]Member {
	members := map[string]Member{"issue": pathNamed, "project": pathNamed}
	for _, argument := range []string{"carried_from", "check", "commit", "excluded", "failed", "negative_control", "observed", "role", "run",
		"screenshots", "skipped", "surface", "verdict"} {
		members[argument] = Member{Unsent: "a retract records no check: only the record row takes it"}
	}
	return members
}()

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
			Members: map[string]Member{
				"artifact": {To: "anchor.artifact", Joins: true},
				"project":  pathNamed, "ref": pathNamed, "images": noPictures,
			},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/asks",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
			Members:   map[string]Member{"project": pathNamed, "ref": pathNamed, "images": noPictures},
		},
	},
	"dispatch_edit_ask": {{
		Method: http.MethodPatch, Pattern: "/api/v2/asks/{id}",
		Path: map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: GuardResolved,
			Body: map[string]any{"state": "resolved"},
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: GuardRetracted,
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
			Members:   commentMembers,
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
			Members:   commentMembers,
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/comments",
			Path:      map[string]string{"session_id": "session"},
			Relations: []string{"answers", "replies_to"},
			Members:   directPostMembers,
		},
	},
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
			Members:   map[string]Member{"images": noPictures},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/messages/{id}/replies",
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
			Members:   map[string]Member{"images": noPictures},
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
	"dispatch_request_approval": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/approval-requests",
		Path: map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
		Members: map[string]Member{"issue": pathNamed, "project": pathNamed},
	}},
	"dispatch_plan_approve": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/plan-reviews",
		Path:    map[string]string{"id": "artifact"},
		Members: map[string]Member{"issue": pathNamed},
	}},
	"dispatch_result": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/results/{id}/state",
			Path: map[string]string{"id": "retract"}, Body: map[string]any{"state": "retracted"},
			Members: retractMembers,
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/result-carries",
			Path: map[string]string{"key": "issue"}, WhenArgument: "carried_from",
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/results",
			Path: map[string]string{"key": "issue"},
			Members: map[string]Member{
				"project":      pathNamed,
				"reason":       {Unsent: "a record carries no reason: the tool's reason is its retract's"},
				"carried_from": {Unsent: "only the dedicated carry route takes a source commit"},
			},
		},
	},
	"dispatch_deploy": {{Method: http.MethodPost, Pattern: "/api/v2/deploys",
		Members: map[string]Member{"json": {Unsent: "a command-line output flag, which no route takes"}}}},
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
		Path:    map[string]string{"id": "artifact"},
		Members: map[string]Member{"issue": pathNamed, "project": pathNamed},
	}},
	"dispatch_artifact_restore": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/restores",
		Path:    map[string]string{"id": "artifact"},
		Members: map[string]Member{"issue": pathNamed, "project": pathNamed},
	}},
	"dispatch_project": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/architecture-syncs",
		Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
		Members: map[string]Member{"repo": {To: "repos", List: true}},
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
	"dispatch_finding":    nil,
	"dispatch_risk":       nil,
	"dispatch_constraint": nil,
	"dispatch_pointer":    nil,
})
