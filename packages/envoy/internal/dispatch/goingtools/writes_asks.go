package goingtools

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	askPath       = "/api/v2/asks/{id}"
	askStatePath  = askPath + "/state"
	issueAsksPath = Issue + "/asks"
	documentAsks  = "/api/v2/artifacts/{id}/asks"
)

// askSpecs describes the operations on an ask that no agent tool offers.
var askSpecs = []toolspec.DispatchTool{
	{
		Name: "dispatch_decline_ask",
		Description: "Decline an approval request that was put to the person, so that it goes back to " +
			"whoever asked for it without an approval and without a request for changes.",
		Arguments: []toolspec.ToolField{
			{Name: "ask", Kind: toolspec.ToolFieldString, Required: true, Description: "The approval request's ask id."},
			{Name: "reason", Kind: toolspec.ToolFieldString,
				Description: "Why the person declines to answer it."},
		},
		Example: json.RawMessage(`{"ask":"01a2be39-e8b2-75ca-ad23-721d75814379","reason":"This is not mine to approve."}`),
	},
}

// askWrites binds each operation on an ask to the route the person's own click takes.
// Declining an approval request records the person's own judgment, so it waits for them.
var askWrites = map[string]fieldWrite{
	"dispatch_ask": {
		class: Record, undo: NotUndone, event: "ask.created",
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: issueAsksPath, Path: map[string]string{"key": "issue"},
				Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
			},
			{
				Method: http.MethodPost, Pattern: documentAsks, Path: map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
			},
		},
	},
	"dispatch_edit_ask": {
		class: Record, undo: WriteBack, event: "ask.edited",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: askPath, Path: map[string]string{"id": "ask"},
			Relations: []string{"mentions"}, UndoRoutes: []string{http.MethodPatch + " " + askPath},
		}},
	},
	"dispatch_resolve_ask": {
		class: Record, undo: NotUndone, event: "ask.resolved",
		routes: []Route{
			{
				Method: http.MethodPut, Pattern: askStatePath, Path: map[string]string{"id": "ask"},
				WhenArgument: "kind", WhenValue: "retracted", Body: map[string]any{"state": "retracted"},
			},
			{
				Method: http.MethodPut, Pattern: askStatePath, Path: map[string]string{"id": "ask"},
				Body: map[string]any{"state": "resolved"},
			},
		},
	},
	"dispatch_decline_ask": {
		class: Record, undo: NotUndone, event: "ask.declined", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPut, Pattern: askStatePath, Path: map[string]string{"id": "ask"},
			Body: map[string]any{"state": "declined"},
		}},
	},
	"dispatch_answer": {
		class: Record, undo: NotUndone, event: "ask.answered", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPut, Pattern: askStatePath, Path: map[string]string{"id": "ask"},
			Body:          map[string]any{"state": "answered"},
			BodyArguments: map[string]string{"options": "selected", "edited_at": "expected_edited_at"},
		}},
	},
}
