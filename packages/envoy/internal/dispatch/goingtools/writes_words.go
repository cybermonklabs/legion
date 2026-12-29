package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	commentDelete = http.MethodDelete + " /api/v2/comments/{id}"
	commentState  = "/api/v2/comments/{id}/state"
	askState      = "/api/v2/asks/{id}/state"
	issueMessages = Issue + "/messages"
	agentMessages = "/api/v2/agents/{session_id}/messages"
)

var wordsWrites = map[string]fieldWrite{
	"dispatch_comment": {
		class: Text, undo: DeletePost, event: "comment.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Issue + "/comments", Path: map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "replies_to", "answers", "mentions"}, UndoRoutes: []string{commentDelete},
		}},
	},
	"dispatch_ask": {
		class: Text, undo: RetractAsk, event: "ask.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Issue + "/asks", Path: map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "mentions"}, UndoRoutes: []string{http.MethodPut + " " + askState},
		}},
		extra: []toolspec.ToolField{{Name: "asked_of", Kind: toolspec.ToolFieldString,
			Description: "The email of the person who is to answer. Without it the issue's assignee or the project's default person answers."}},
	},
	"dispatch_answer": {
		class: Text, undo: NotUndone, event: "ask.answered",
		routes: []Route{{
			Method: http.MethodPut, Pattern: askState, Path: map[string]string{"id": "ask"},
			Body:          map[string]any{"state": "answered"},
			BodyArguments: map[string]string{"options": "selected", "edited_at": "expected_edited_at"},
		}},
	},
	"dispatch_resolve_comment": {
		class: Text, undo: ReopenComment, event: "comment.resolved",
		routes: []Route{{
			Method: http.MethodPut, Pattern: commentState, Path: map[string]string{"id": "comment"},
			Body: map[string]any{"state": "resolved"}, UndoRoutes: []string{http.MethodPut + " " + commentState},
		}},
	},
	"dispatch_resolve_ask": {
		class: Text, undo: NotUndone, event: "ask.resolved",
		routes: []Route{
			{Method: http.MethodPut, Pattern: askState, Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "resolved",
				Body: map[string]any{"state": "resolved"}},
			{Method: http.MethodPut, Pattern: askState, Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "retracted",
				Body: map[string]any{"state": "retracted"}},
		},
	},
	"dispatch_send_to_agent": {
		class: Send, undo: NotUndone, event: "message.created",
		routes: []Route{
			{Method: http.MethodPost, Pattern: issueMessages, Path: map[string]string{"key": "issue"}, Relations: []string{"replies_to", "mentions"}},
			{Method: http.MethodPost, Pattern: agentMessages, Path: map[string]string{"session_id": "session"}, Relations: []string{"replies_to"}},
		},
		extra: []toolspec.ToolField{{Name: "issue", Kind: toolspec.ToolFieldString,
			Description: "The issue the agent works on. The message is posted on it and delivered to the agent."}},
	},
}
