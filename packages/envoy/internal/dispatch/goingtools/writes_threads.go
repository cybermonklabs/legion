package goingtools

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	threadPath           = "/api/v2/comments/{id}"
	threadStatePath      = threadPath + "/state"
	threadDeliveriesPath = threadPath + "/deliveries"
	threadStatePut       = http.MethodPut + " " + threadStatePath
)

// threadSpecs describes the operations on a thread that no agent tool offers.
var threadSpecs = []toolspec.DispatchTool{
	{
		Name: "dispatch_comment_deliver",
		Description: "Send one of a post's mentions to its reader again, where the first attempt did not " +
			"reach them. The post's words do not change.",
		Arguments: []toolspec.ToolField{
			{Name: "comment", Kind: toolspec.ToolFieldString, Required: true, Description: "The post's id."},
			{Name: "delivery", Kind: toolspec.ToolFieldEnum, Required: true, Values: []string{"btw", "aside", "steer"},
				Description: "How the reader takes the post: btw waits for their next turn, aside reaches them beside it, steer stops it."},
			{Name: "target", Kind: toolspec.ToolFieldString,
				Description: "Which of the post's mentions to send again. A post that mentions one reader needs none."},
		},
		Example: json.RawMessage(`{"comment":"01a2be39-e8b2-75ca-ad23-721d75814379","delivery":"btw"}`),
	},
}

// threadWrites binds each operation on a thread, or on a suggestion made in one, to the route
// the person's own click takes. Resolving a thread and reopening it each undo the other.
var threadWrites = map[string]fieldWrite{
	"dispatch_resolve_comment": {
		class: Record, undo: Reverse, event: "comment.resolved",
		routes: []Route{{
			Method: http.MethodPut, Pattern: threadStatePath, Path: map[string]string{"id": "comment"},
			Body: map[string]any{"state": "resolved"}, UndoRoutes: []string{threadStatePut},
		}},
	},
	"dispatch_reopen_comment": {
		class: Record, undo: Reverse, event: "comment.reopened",
		routes: []Route{{
			Method: http.MethodPut, Pattern: threadStatePath, Path: map[string]string{"id": "comment"},
			Body: map[string]any{"state": "open"}, UndoRoutes: []string{threadStatePut},
		}},
	},
	"dispatch_accept_suggestion": {
		class: Record, undo: NotUndone, event: "comment.accepted",
		routes: []Route{{
			Method: http.MethodPut, Pattern: threadStatePath, Path: map[string]string{"id": "comment"},
			Body: map[string]any{"state": "accepted"},
		}},
	},
	"dispatch_reject_suggestion": {
		class: Record, undo: NotUndone, event: "comment.rejected",
		routes: []Route{{
			Method: http.MethodPut, Pattern: threadStatePath, Path: map[string]string{"id": "comment"},
			Body: map[string]any{"state": "rejected"},
		}},
	},
	"dispatch_edit_comment": {
		class: Record, undo: WriteBack, event: "comment.edited",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: threadPath, Path: map[string]string{"id": "comment"},
			Relations: []string{"mentions"}, UndoRoutes: []string{http.MethodPatch + " " + threadPath},
		}},
	},
	"dispatch_delete_comment": {
		class: Record, undo: NotUndone, event: "comment.deleted",
		routes: []Route{{
			Method: http.MethodDelete, Pattern: threadPath, Path: map[string]string{"id": "comment"},
		}},
	},
	"dispatch_comment_deliver": {
		class: Record, undo: NotUndone, event: "comment.delivery",
		routes: []Route{{
			Method: http.MethodPost, Pattern: threadDeliveriesPath, Path: map[string]string{"id": "comment"},
		}},
	},
}
