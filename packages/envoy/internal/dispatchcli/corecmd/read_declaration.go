package corecmd

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func readToolDeclaration() tools.Declaration {
	route := func(path string, keys ...string) tools.Route {
		return tools.Route{Method: http.MethodGet, Path: path, Document: tools.Public, QueryKeys: keys}
	}
	v1 := func(path string, keys ...string) tools.Route {
		value := route(path, keys...)
		value.Document = tools.Unlisted
		return value
	}
	final := func(path string, keys ...string) *tools.Route { value := route(path, keys...); return &value }
	return tools.Declaration{
		Tool: "dispatch_read", Right: tools.RightNone,
		Commands: []tools.Command{{Path: []string{"read"}, Operands: []tools.Operand{{Name: "REF", Binding: "ref", Required: true}}, Examples: []string{"dispatch read DSP-1/spec@v2"}}},
		Steps: []tools.Step{
			{Name: "read-issue", Role: tools.Main, Route: route("/api/v2/issues/{key}", "as_of", "include"), Condition: "When the address names an issue."},
			{Name: "list-issue-reference", Role: tools.Support, Route: route("/api/v2/issues/{key}/references", "relation", "limit", "offset"), Final: final("/api/v2/references", "from", "to", "limit", "offset"), Condition: "When an issue read requests references."},
			{Name: "list-issue-artifact", Role: tools.Support, Route: route("/api/v2/issues/{key}/artifacts", "as_of", "slug", "include_deleted", "limit", "offset"), Final: final("/api/v2/documents", "issue", "as_of", "slug", "include_deleted", "limit", "offset"), Condition: "When resolving a document by its issue and slug."},
			{Name: "list-project-artifact", Role: tools.Support, Route: route("/api/v2/projects/{key}/artifacts", "issue", "reference", "as_of", "slug", "include_deleted", "limit", "offset"), Final: final("/api/v2/documents", "project", "as_of", "slug", "include_deleted", "limit", "offset"), Condition: "When resolving a project document by slug."},
			{Name: "list-agent-artifact", Role: tools.Support, Route: route("/api/v2/agents/{session_id}/artifacts", "slug", "limit", "offset"), Final: final("/api/v2/documents", "agent", "slug", "limit"), Condition: "When resolving an agent's file by slug."},
			{Name: "read-artifact", Role: tools.Main, Route: route("/api/v2/artifacts/{id}", "as_of", "include", "version"), Final: final("/api/v2/documents/{id}", "as_of", "include", "version"), Condition: "When the address names a document or file."},
			{Name: "list-artifact-reference", Role: tools.Support, Route: route("/api/v2/artifacts/{id}/references", "direction", "limit", "offset"), Final: final("/api/v2/references", "from", "to", "limit", "offset"), Condition: "For the outgoing and incoming counts, and every requested page of references."},
			{Name: "list-artifact-comment", Role: tools.Support, Route: route("/api/v2/artifacts/{id}/comments", "limit", "offset"), Final: final("/api/v2/comments", "document", "limit", "offset"), Condition: "When reading open threads of a current document."},
			{Name: "read-project-artifact", Role: tools.Support, Route: v1("/api/v1/projects/{key}/artifacts/{slug}"), Final: final("/api/v2/documents", "project", "issue", "slug"), Condition: "When resolving a current project document by slug."},
			{Name: "resolve-issue", Role: tools.Support, Route: route("/api/v2/issues", "ref", "as_of", "limit"), Condition: "When the reference names an external issue."},
			{Name: "list-event", Role: tools.Support, Route: route("/api/v2/issues/{key}/events", "after", "limit"), Final: final("/api/v2/events", "issue", "after_seq", "limit"), Condition: "For each page of the current issue log."},
			{Name: "list-event-at-cut", Role: tools.Support, Route: v1("/api/v1/issues/{key}/events", "after", "limit", "as_of"), Final: final("/api/v2/events", "issue", "after_seq", "limit", "as_of"), Condition: "For each page of the issue log at the requested time."},
			{Name: "list-tree", Role: tools.Main, Route: route("/api/v2/issues/{key}/tree", "view", "cursor"), Condition: "When an issue read names a tree view."},
			{Name: "list-issue-ask", Role: tools.Support, Route: route("/api/v2/issues/{key}/asks", "state", "limit", "offset"), Final: final("/api/v2/asks", "issue", "state", "limit", "offset"), Condition: "When reading the open threads of a document on an issue."},
			{Name: "list-artifact-ask", Role: tools.Support, Route: route("/api/v2/artifacts/{id}/asks", "state", "limit", "offset"), Final: final("/api/v2/asks", "document", "state", "limit", "offset"), Condition: "When reading the open threads of a project document."},
			{Name: "list-issue-comment", Role: tools.Support, Route: route("/api/v2/issues/{key}/comments", "limit", "offset"), Final: final("/api/v2/comments", "issue", "limit", "offset"), Condition: "When reading an issue's comments or the threads of one of its documents."},
			{Name: "read-ask", Role: tools.Main, Route: route("/api/v2/asks/{id}"), Condition: "When the reference names a current ask."},
			{Name: "read-ask-at-cut", Role: tools.Main, Route: v1("/api/v1/asks/{id}", "as_of"), Final: final("/api/v2/asks/{id}", "as_of"), Condition: "When the reference names a historical ask."},
			{Name: "read-comment", Role: tools.Main, Route: route("/api/v2/comments/{id}"), Condition: "When the reference names a current comment."},
			{Name: "read-comment-at-cut", Role: tools.Main, Route: v1("/api/v1/comments/{id}", "as_of"), Final: final("/api/v2/comments/{id}", "as_of"), Condition: "When the reference names a historical comment."},
			{Name: "read-message", Role: tools.Main, Route: route("/api/v2/messages/{id}"), Final: final("/api/v2/comments/{id}"), Condition: "When the reference names a current message."},
			{Name: "read-message-at-cut", Role: tools.Main, Route: v1("/api/v1/messages/{id}", "as_of"), Final: final("/api/v2/comments/{id}", "as_of"), Condition: "When the reference names a historical message."},
			{Name: "list-comment-correction", Role: tools.Main, Route: route("/api/v2/comments/{id}/corrections"), Final: final("/api/v2/comments/{id}", "include"), Condition: "When the comment read asks for correction history."},
			{Name: "list-message-correction", Role: tools.Main, Route: route("/api/v2/messages/{id}/corrections"), Final: final("/api/v2/comments/{id}", "include"), Condition: "When the message read asks for correction history."},
			{Name: "read-version", Role: tools.Main, Route: route("/api/v2/artifacts/{id}/versions/{number}"), Final: final("/api/v2/documents/{id}", "version", "raw"), Condition: "When a file or picture needs its exact bytes."},
			{Name: "list-issue-handoff", Role: tools.Main, Route: route("/api/v2/issues/{key}/handoffs", "phase", "include", "sort", "limit", "offset"), Final: final("/api/v2/handoffs", "issue", "phase", "include", "sort", "limit", "offset"), Condition: "When reading the selected or latest handoff for a phase."},
		},
	}
}
