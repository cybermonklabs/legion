package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// WriteClass identifies what a plan row changes. CreatePlain creates an issue
// without an initial document or message.
type WriteClass string

const (
	Field          WriteClass = "field"
	Link           WriteClass = "link"
	Claim          WriteClass = "claim"
	CreatePlain    WriteClass = "create_plain"
	DocumentEdit   WriteClass = "document"
	Message        WriteClass = "message"
	AskAnswer      WriteClass = "ask_answer"
	DocumentReview WriteClass = "document_review"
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
	suggestionState = "/api/v2/comments/{id}/state"
	Ask             = "/api/v2/asks/{id}"
	IssueAsks       = Issue + "/asks"
)

type fieldWrite struct {
	class  WriteClass
	undo   UndoKind
	event  string
	routes []Route
}

func (write fieldWrite) tool(spec toolspec.DispatchTool) Tool {
	if write.class == Message {
		for _, field := range toolspec.DispatchTools[specIndex["dispatch_send_to_agent"]].Arguments {
			if field.Name == "delivery" {
				spec.Arguments = append(spec.Arguments[:len(spec.Arguments):len(spec.Arguments)], field)
				break
			}
		}
	}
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
				Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
				UndoRoutes: []string{claimIssue},
			},
			{
				Method: http.MethodPut, Pattern: issueClaim, Path: map[string]string{"key": "issue"},
				UndoRoutes: []string{releaseIssue},
			},
		},
	},
	// Following records a choice by the calling session. Comment-thread rows have no v2 successor.
	"dispatch_follow": {
		class: Link, undo: NotUndone, event: "ask.follower_added",
		routes: []Route{{
			Method: http.MethodPut, Pattern: askFollower,
			Path: map[string]string{"id": "ask", "session_id": CallerSession}, Relations: []string{"followed_by"},
		}},
	},
	"dispatch_unfollow": {
		class: Link, undo: NotUndone, event: "ask.follower_removed",
		routes: []Route{{
			Method: http.MethodDelete, Pattern: askFollower,
			Path: map[string]string{"id": "ask", "session_id": CallerSession}, Relations: []string{"followed_by"},
		}},
	},
	"dispatch_message": {
		class: Message, undo: NotUndone, event: "message.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Issue + "/messages", Path: map[string]string{"key": "issue"},
			Relations: []string{"mentions", "replies_to"}, BodyArguments: map[string]string{"body": "body", "delivery": "delivery"},
		}},
	},
	"dispatch_suggest": {
		class: DocumentEdit, undo: RejectSuggestion, event: "comment.created",
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: Issue + "/comments", Path: map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				UndoRoutes: []string{http.MethodPut + " " + suggestionState},
			},
			{
				Method: http.MethodPost, Pattern: Document + "/comments", Path: map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "mentions"},
			},
		},
	},
	"dispatch_doc_edit": {
		class: DocumentEdit, undo: WriteBack, event: "artifact.version",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Document + "/edits", Path: map[string]string{"id": "artifact"},
			Relations:  []string{"mentions", "needs", "serves"},
			UndoRoutes: []string{http.MethodPost + " " + Document + "/edits"},
		}},
	},
	"dispatch_answer": {
		class: AskAnswer, undo: NotUndone, event: "ask.answered",
		routes: []Route{{
			Method: http.MethodPut, Pattern: Ask + "/state", Path: map[string]string{"id": "ask"},
			Body: map[string]any{"state": "answered"}, BodyArguments: map[string]string{"options": "selected", "edited_at": "expected_edited_at"},
		}},
	},
	"dispatch_review": {
		class: DocumentReview, undo: NotUndone,
		routes: []Route{{
			Method: http.MethodPost, Pattern: Document + "/reviews", Path: map[string]string{"id": "artifact"},
			BodyArguments: map[string]string{"verdict": "state"},
		}},
	},
}
