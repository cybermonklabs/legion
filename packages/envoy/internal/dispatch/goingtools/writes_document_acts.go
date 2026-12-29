package goingtools

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// Record is a change to a record a person reads beside an issue rather than to the issue
// itself: a document of an issue or a project, a thread on one, or an ask. The row's item is
// the record's own id.
const Record WriteClass = "record"

const (
	documentPath         = "/api/v2/artifacts/{id}"
	documentReviewPath   = documentPath + "/reviews"
	documentApprovalPath = documentPath + "/approval-requests"
	documentPlanPath     = documentPath + "/plan-reviews"
	documentRebuildPath  = documentPath + "/rebuilds"
	documentVersionPath  = documentPath + "/versions"
)

// documentActSpecs describes the operations on a document that no agent tool offers. They are
// not part of toolspec.DispatchTools, so no agent reads them and no CLI command answers to
// them; they exist because a person reaches these routes from the dashboard.
var documentActSpecs = []toolspec.DispatchTool{
	{
		Name: "dispatch_artifact_rebuild",
		Description: "Rebuild the history of a document that no longer loads. The history is replaced by one " +
			"update from the document's latest saved version, or from the Markdown given in its place.",
		Arguments: []toolspec.ToolField{
			{Name: "artifact", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The document's artifact id, slug or filename."},
			{Name: "issue", Kind: toolspec.ToolFieldString, Description: "The key of the issue the document is attached to."},
			{Name: "markdown", Kind: toolspec.ToolFieldString,
				Description: "The text to rebuild the document from. Absent, the latest saved version is used."},
		},
		Example: json.RawMessage(`{"issue":"DSP-1","artifact":"design.md"}`),
	},
	{
		Name: "dispatch_artifact_version",
		Description: "Name the current version of a document, so that a later reader finds it by that name. " +
			"The text does not change.",
		Arguments: []toolspec.ToolField{
			{Name: "artifact", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The document's artifact id, slug or filename."},
			{Name: "issue", Kind: toolspec.ToolFieldString, Description: "The key of the issue the document is attached to."},
			{Name: "summary", Kind: toolspec.ToolFieldString, Required: true,
				Description: "What this version holds, in one line.", Min: new(float64(1))},
		},
		Example: json.RawMessage(`{"issue":"DSP-1","artifact":"design.md","summary":"The rollout steps."}`),
	},
}

// documentActWrites binds each operation on a document to the route the person's own click
// takes. A row that records a person's judgment of a document - a review of it, or a plan
// review's approval of it - waits for the person in every approval mode.
var documentActWrites = map[string]fieldWrite{
	"dispatch_artifact_rename": {
		class: Record, undo: WriteBack, event: "artifact.renamed",
		routes: []Route{{
			Method: http.MethodPatch, Pattern: documentPath, Path: map[string]string{"id": "artifact"},
			UndoRoutes: []string{http.MethodPatch + " " + documentPath},
		}},
	},
	"dispatch_artifact_delete": {
		class: Record, undo: NotUndone, event: "artifact.removed",
		routes: []Route{{
			Method: http.MethodDelete, Pattern: documentPath, Path: map[string]string{"id": "artifact"},
		}},
	},
	"dispatch_request_approval": {
		class: Record, undo: NotUndone, event: "ask.created",
		routes: []Route{{
			Method: http.MethodPost, Pattern: documentApprovalPath, Path: map[string]string{"id": "artifact"},
		}},
	},
	"dispatch_review": {
		class: Record, undo: NotUndone, event: "artifact.reviewed", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPost, Pattern: documentReviewPath, Path: map[string]string{"id": "artifact"},
			BodyArguments: map[string]string{"verdict": "state"},
		}},
	},
	"dispatch_plan_approve": {
		class: Record, undo: NotUndone, event: "artifact.reviewed", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPost, Pattern: documentPlanPath, Path: map[string]string{"id": "artifact"},
		}},
	},
	"dispatch_artifact_rebuild": {
		class: Record, undo: NotUndone, event: "artifact.version",
		routes: []Route{{
			Method: http.MethodPost, Pattern: documentRebuildPath, Path: map[string]string{"id": "artifact"},
		}},
	},
	"dispatch_artifact_version": {
		class: Record, undo: NotUndone, event: "artifact.version",
		routes: []Route{{
			Method: http.MethodPost, Pattern: documentVersionPath, Path: map[string]string{"id": "artifact"},
		}},
	},
}

// barTool returns an operation of one of the command bar's own maps, whether its specification
// is generated for the agent tools or the bar declares it here.
func barTool(name string, writes map[string]fieldWrite, specs []toolspec.DispatchTool) (Tool, bool) {
	write, bound := writes[name]
	if !bound {
		return Tool{}, false
	}
	if index, generated := specIndex[name]; generated {
		return write.tool(toolspec.DispatchTools[index]), true
	}
	for _, spec := range specs {
		if spec.Name == name {
			return write.tool(spec), true
		}
	}
	return Tool{}, false
}

// appendBarWrites adds the operations the command bar has alone, after the generated ones. An
// operation that an agent tool also names is listed in generated order.
func appendBarWrites(writes []Tool, bound map[string]fieldWrite, specs []toolspec.DispatchTool) []Tool {
	for _, spec := range specs {
		if _, generated := specIndex[spec.Name]; generated {
			continue
		}
		if write, found := bound[spec.Name]; found {
			writes = append(writes, write.tool(spec))
		}
	}
	return writes
}
