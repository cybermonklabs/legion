package goingtools

import (
	"net/http"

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

// UndoKind identifies the recorded way to reverse a write, if any.
type UndoKind string

const (
	WriteBack        UndoKind = "write_back"
	Reverse          UndoKind = "reverse"
	CloseCreated     UndoKind = "close_created"
	NotUndone        UndoKind = "not_undone"
	RejectSuggestion UndoKind = "reject_suggestion"
)

const (
	issueClaim      = Issue + "/claim"
	issuePatch      = http.MethodPatch + " " + Issue
	claimIssue      = http.MethodPut + " " + issueClaim
	releaseIssue    = http.MethodDelete + " " + issueClaim
	askFollower     = "/api/v2/asks/{id}/followers/{session_id}"
	commentFollower = "/api/v2/comments/{id}/followers/{session_id}"
	suggestionState = "/api/v2/comments/{id}/state"
)

type fieldWrite struct {
	class     WriteClass
	undo      UndoKind
	event     string
	routes    []Route
	unplanned []Route
}

func (write fieldWrite) tool(spec toolspec.DispatchTool) Tool {
	return Tool{Spec: spec, Routes: write.routes, Class: write.class, Undo: write.undo, Event: write.event}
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

var fieldWrites = map[string]fieldWrite{
	"dispatch_issue": {
		class: CreatePlain, undo: CloseCreated, event: "issue.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: "/api/v2/issues",
			Relations: []string{"child_of", "blocked_by", "affects", "mentions"}, UndoRoutes: []string{issuePatch},
		}},
	},
	"dispatch_issue_update": {
		class: Field, undo: WriteBack, event: "issue.updated",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"}, UndoRoutes: []string{issuePatch},
			Members: map[string]Member{
				"before": {To: "rank.before"},
				"after":  {To: "rank.after"},
				"reason": {Unsent: "the route's body declares no reason"},
			},
		}},
	},
	"dispatch_issue_blocker_add": {
		class: Field, undo: WriteBack, event: "issue.updated",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
			Relations: []string{"blocked_by"}, UndoRoutes: []string{issuePatch},
			BodyArguments: map[string]string{"blocked_by": "needs_add"},
		}},
	},
	"dispatch_issue_blocker_remove": {
		class: Field, undo: WriteBack, event: "issue.updated",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: Issue, Path: map[string]string{"key": "issue"},
			Relations: []string{"blocked_by"}, UndoRoutes: []string{issuePatch},
			BodyArguments: map[string]string{"blocked_by": "needs_remove"},
		}},
	},
	"dispatch_claim": {
		class: Claim, undo: Reverse, event: "issue.claimed",
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: issueClaim,
				Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: GuardTrue{},
				UndoRoutes: []string{claimIssue},
			},
			{
				Method: http.MethodPut, Pattern: issueClaim, Path: map[string]string{"key": "issue"},
				UndoRoutes: []string{releaseIssue},
			},
		},
	},
	// Following records a choice by the calling session.
	"dispatch_follow": {
		class: Link, undo: NotUndone, event: "ask.follower_added",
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
		class: Link, undo: NotUndone, event: "ask.follower_removed",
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
		class: DocumentEdit, undo: RejectSuggestion, event: "comment.created",
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: Issue + "/comments", Path: map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				Members:    suggestMembers,
				UndoRoutes: []string{http.MethodPut + " " + suggestionState},
			},
			{
				Method: http.MethodPost, Pattern: Document + "/comments", Path: map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "mentions"},
				Members:   suggestMembers,
			},
		},
	},
	"dispatch_doc_edit": {
		class: DocumentEdit, undo: NotUndone, event: "artifact.version",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Document + "/edits", Path: map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
			Members:   map[string]Member{"issue": pathNamed, "project": pathNamed, "ref": pathNamed},
		}},
	},
}
