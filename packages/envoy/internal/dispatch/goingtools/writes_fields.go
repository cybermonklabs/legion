package goingtools

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// WriteClass identifies what a plan row changes. CreatePlain creates an issue
// without an initial document or message.
type WriteClass string

const (
	Field        WriteClass = "field"
	Link         WriteClass = "link"
	Claim        WriteClass = "claim"
	CreatePlain  WriteClass = "create_plain"
	DocumentEdit WriteClass = "document"
)

const (
	issueClaim      = Issue + "/claim"
	askFollower     = "/api/v2/asks/{id}/followers/{session_id}"
	commentFollower = "/api/v2/comments/{id}/followers/{session_id}"
	suggestionState = "/api/v2/comments/{id}/state"
)

var (
	issuePatch      = Address{Method: http.MethodPatch, Pattern: Issue}
	claimIssue      = Address{Method: http.MethodPut, Pattern: issueClaim}
	releaseIssue    = Address{Method: http.MethodDelete, Pattern: issueClaim}
	stateSuggestion = Address{Method: http.MethodPut, Pattern: suggestionState}
)

type fieldWrite struct {
	class     WriteClass
	routes    []Route
	unplanned []Route
}

func (write fieldWrite) tool(spec toolspec.DispatchTool) Tool {
	return Tool{Spec: spec, Routes: write.routes, Class: write.class}
}

// Writes lists typed write metadata for planning in generated tool order. It
// grants no route access and is not part of the agent's read catalogue.
func Writes() []Tool {
	writes := make([]Tool, 0, len(fieldWrites))
	for _, spec := range toolspec.DispatchTools {
		if write, found := fieldWrites[spec.Name]; found {
			writes = append(writes, write.tool(spec))
		}
	}
	return writes
}

var endedCloseMembers = func() map[string]Member {
	members := map[string]Member{"expected_sequence": {To: "expected_revision"}}
	for _, spec := range toolspec.DispatchTools {
		if spec.Name != "dispatch_issue_update" {
			continue
		}
		for _, field := range spec.Arguments {
			if _, mapped := members[field.Name]; !mapped && !slices.Contains([]string{"issue", "ended", "reason"}, field.Name) {
				members[field.Name] = Member{Unsent: "an ended close sends its reason and expected_sequence alone to the close route"}
			}
		}
	}
	return members
}()

var fieldWrites = map[string]fieldWrite{
	"dispatch_issue": {
		class: CreatePlain,
		routes: []Route{{
			Method: http.MethodPost, Pattern: "/api/v2/issues",
			Relations: []string{"child_of", "blocked_by", "affects", "mentions"}, UndoRoutes: []Address{issuePatch},
		}},
	},
	"dispatch_issue_update": {
		class: Field,
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: Issue + "/close", Path: map[string]string{"key": "issue"},
				WhenArgument: "ended", WhenValue: GuardTrue{}, Members: endedCloseMembers,
			},
			{
				Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
				Relations: []string{"child_of", "affects"}, UndoRoutes: []Address{issuePatch},
				Members: map[string]Member{
					"before": {To: "rank.before"},
					"after":  {To: "rank.after"},
					"reason": {Unsent: "the route's body declares no reason"},
				},
			},
		},
	},
	"dispatch_issue_blocker_add": {
		class: Field,
		routes: []Route{{
			Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
			Relations: []string{"blocked_by"}, UndoRoutes: []Address{issuePatch},
			BodyArguments: map[string]string{"blocked_by": "needs_add"},
		}},
	},
	"dispatch_issue_blocker_remove": {
		class: Field,
		routes: []Route{{
			Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
			Relations: []string{"blocked_by"}, UndoRoutes: []Address{issuePatch},
			BodyArguments: map[string]string{"blocked_by": "needs_remove"},
		}},
	},
	"dispatch_claim": {
		class: Claim,
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: issueClaim,
				Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: GuardTrue{},
				UndoRoutes: []Address{claimIssue},
			},
			{
				Method: http.MethodPut, Pattern: issueClaim, Path: map[string]string{"key": "issue"},
				UndoRoutes: []Address{releaseIssue},
			},
		},
	},
	// Following records a choice by the calling session.
	"dispatch_follow": {
		class: Link,
		routes: []Route{{
			Method: http.MethodPut, Pattern: askFollower,
			Path: map[string]string{"id": "ask", "session_id": CallerSession}, Relations: []string{"followed_by"},
		}},
		unplanned: []Route{{
			Method: http.MethodPut, Pattern: commentFollower,
			Path: map[string]string{"id": "comment", "session_id": CallerSession},
		}},
	},
	"dispatch_unfollow": {
		class: Link,
		routes: []Route{{
			Method: http.MethodDelete, Pattern: askFollower,
			Path: map[string]string{"id": "ask", "session_id": CallerSession}, Relations: []string{"followed_by"},
		}},
		unplanned: []Route{{
			Method: http.MethodDelete, Pattern: commentFollower,
			Path: map[string]string{"id": "comment", "session_id": CallerSession},
		}},
	},
	"dispatch_suggest": {
		class: DocumentEdit,
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: Issue + "/comments", Path: map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				Members:    suggestMembers,
				UndoRoutes: []Address{stateSuggestion},
			},
			{
				Method: http.MethodPost, Pattern: Document + "/comments", Path: map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "mentions"},
				Members:   suggestMembers,
			},
		},
	},
	"dispatch_doc_edit": {
		class: DocumentEdit,
		routes: []Route{{
			Method: http.MethodPost, Pattern: Document + "/edits", Path: map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
			Members:   map[string]Member{"issue": pathNamed, "project": pathNamed, "ref": pathNamed},
		}},
	},
}
