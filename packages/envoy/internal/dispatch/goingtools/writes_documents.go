package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// DeleteDocument undoes a new document by deleting it while nobody has changed it since.
const DeleteDocument UndoKind = "delete_document"

const artifactDelete = http.MethodDelete + " /api/v2/artifacts/{id}"

var documentWrites = map[string]fieldWrite{
	"dispatch_artifact": {
		class: Text, undo: DeleteDocument, event: "artifact.created",
		routes: []Route{
			{
				Method: http.MethodPost, Pattern: Issue + "/artifacts", Path: map[string]string{"key": "issue"},
				Relations: []string{"attached_to", "mentions"}, UndoRoutes: []string{artifactDelete},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/artifacts", Path: map[string]string{"key": "project"},
				Relations: []string{"mentions"}, UndoRoutes: []string{artifactDelete},
			},
		},
	},
}

var blockEditsFields = []toolspec.ToolField{{
	Name: "edits", Kind: toolspec.ToolFieldArray, Min: new(float64(1)),
	Description: "In place of quote and replace_with: the adjacent top-level blocks of the document that the suggestion changes, " +
		"in document order. Each names its block id, its Markdown as it stands, and its Markdown after; an empty after takes the block out.",
	Item: &toolspec.ToolField{Kind: toolspec.ToolFieldObject, Fields: []toolspec.ToolField{
		{Name: "block", Kind: toolspec.ToolFieldString, Required: true, Description: "The id of a top-level block of the document."},
		{Name: "before", Kind: toolspec.ToolFieldString, Required: true, Description: "The block's Markdown as it stands."},
		{Name: "after", Kind: toolspec.ToolFieldString, Required: true, Description: "The block's Markdown after the change."},
	}},
}}
