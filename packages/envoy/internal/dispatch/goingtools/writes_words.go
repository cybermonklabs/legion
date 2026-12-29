package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	commentDelete = http.MethodDelete + " /api/v2/comments/{id}"
	issueMessages = Issue + "/messages"
	agentMessages = "/api/v2/agents/{session_id}/messages"
)

var wordsWrites = map[string]fieldWrite{
	"dispatch_comment": {
		class: Text, undo: DeletePost, event: "comment.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: Issue + "/comments", Path: map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "replies_to", "mentions"}, UndoRoutes: []string{commentDelete},
		}},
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
