package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// WriteClass identifies what a plan row changes. CreatePlain creates an issue
// without an initial document or message. Call is a call of the dispatch tool, which the
// server's catalogue describes rather than this registry.
type WriteClass string

const (
	Field        WriteClass = "field"
	Link         WriteClass = "link"
	Claim        WriteClass = "claim"
	CreatePlain  WriteClass = "create_plain"
	DocumentEdit WriteClass = "document"
	Call         WriteClass = "call"
)

// UndoKind identifies the recorded way to reverse a write, if any.
type UndoKind string

const (
	NotUndone        UndoKind = "not_undone"
	RejectSuggestion UndoKind = "reject_suggestion"
)

const (
	issuePattern    = "/api/v2/issues/{key}"
	document        = "/api/v2/artifacts/{id}"
	askFollower     = "/api/v2/asks/{id}/followers/{session_id}"
	suggestionState = "/api/v2/comments/{id}/state"
)

type fieldWrite struct {
	class  WriteClass
	undo   UndoKind
	event  string
	routes []Route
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
	"dispatch_suggest": {
		class: DocumentEdit, undo: RejectSuggestion, event: "comment.created",
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: issuePattern + "/comments", Path: map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				UndoRoutes: []string{http.MethodPut + " " + suggestionState},
			},
			{
				Method: http.MethodPost, Pattern: document + "/comments", Path: map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "mentions"},
			},
		},
	},
	"dispatch_doc_edit": {
		class: DocumentEdit, undo: NotUndone, event: "artifact.version",
		routes: []Route{{
			Method: http.MethodPost, Pattern: document + "/edits", Path: map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		}},
	},
}
