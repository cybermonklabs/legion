package goingplan

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// BlockEdit is one block of a suggestion row's edits: the block's id, its Markdown as the plan
// read it, and its Markdown after.
type BlockEdit struct {
	Block  string `json:"block"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Suggestion is the quote, the occurrence and the replacement that make a row's block edits on
// the document as it stands.
type Suggestion struct {
	Quote       string
	Occurrence  *int
	ReplaceWith string
}

// BlockEditsAfter is what a suggestion row of block edits shows after: a title that names the
// document, its summary, and each edited block with its Markdown as it stands and after. Project
// is the key of the project that holds the document, set only when no issue holds it.
type BlockEditsAfter struct {
	Title         string          `json:"title"`
	Summary       string          `json:"summary"`
	Edits         []BlockEdit     `json:"edits"`
	Project       string          `json:"project,omitempty"`
	VoidsApproval *VoidedApproval `json:"voids_approval,omitempty"`
}

// VoidedApproval is the approval of a document that a direct edit of it ends: who gave it, and
// the version it names.
type VoidedApproval struct {
	By      string `json:"by"`
	Version int    `json:"version"`
}

func blockEditsProblem(tool string, args map[string]any) error {
	what, others := "a suggestion", []string{"quote", "replace_with", "occurrence"}
	if tool == "dispatch_doc_edit" {
		what, others = "a direct edit", []string{"ops", "precondition"}
	}
	for _, name := range others {
		if _, named := args[name]; named {
			return refusal("%s of block edits takes no %s", what, name)
		}
	}
	edits, _ := args["edits"].([]any)
	seen := make(map[string]bool, len(edits))
	changed := false
	for _, item := range edits {
		edit, _ := item.(map[string]any)
		block, _ := edit["block"].(string)
		if !hasText(block) || seen[block] {
			return refusal("each edited block must be named once")
		}
		seen[block] = true
		changed = changed || edit["before"] != edit["after"]
	}
	if !changed {
		return refusal("the edits change no block")
	}
	return nil
}

func blockEditsOf(arguments json.RawMessage) ([]BlockEdit, bool) {
	var args struct {
		Edits []BlockEdit `json:"edits"`
	}
	if json.Unmarshal(arguments, &args) != nil || len(args.Edits) == 0 {
		return nil, false
	}
	return args.Edits, true
}

func blockEditsHeld(change agentwire.PlanChange, shown Observation) error {
	planned, edited := blockEditsOf(change.Arguments)
	if !edited {
		return nil
	}
	var after BlockEditsAfter
	if err := json.Unmarshal(shown.After, &after); err != nil || len(after.Edits) != len(planned) {
		return refusal("the edited blocks could not be read")
	}
	for at, edit := range planned {
		if after.Edits[at].Block != edit.Block || after.Edits[at].Before != edit.Before {
			return refusal("block %s is not as the plan read it", edit.Block)
		}
	}
	return nil
}

// Rewrite is the write of a direct edit: the document's name and the issue or project that holds
// it, the whole text after the edit, the token of the text it was read on, the number of
// top-level blocks no edit names, and each run of adjacent edited blocks in document order. By
// these the write finds the ids of the blocks it wrote, and Undo finds those blocks again.
type Rewrite struct {
	Name     string
	Issue    string
	Project  string
	Markdown string
	Token    string
	Kept     int
	Runs     []RewriteRun
}

// RewriteRun is one run of adjacent edited blocks of a Rewrite: its Markdown before and after the
// edit, and the Markdown of the blocks beside it, empty at either end of the document. Written is
// the index of its first top-level block after the edit, and Blocks the number of top-level
// blocks it makes.
type RewriteRun struct {
	Before   string
	After    string
	Previous string
	Next     string
	Written  int
	Blocks   int
}

func rewriteCall(ctx context.Context, lookups Lookups, tool goingtools.Tool, artifact string, args map[string]any) (Call, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return Call{}, err
	}
	edits, edited := blockEditsOf(raw)
	if !edited || lookups.Rewrite == nil {
		return Call{}, refusal("a plan lookup cannot read the document's blocks")
	}
	rewrite, err := lookups.Rewrite(ctx, artifact, edits)
	if err != nil {
		return Call{}, err
	}
	owner, value := "issue", rewrite.Issue
	if value == "" {
		owner, value = "project", rewrite.Project
	}
	body := pickFields(args, "summary")
	body["name"], body["content"] = rewrite.Name, rewrite.Markdown
	body["precondition"] = map[string]string{"document": rewrite.Token}
	payload, err := json.Marshal(body)
	if err != nil {
		return Call{}, err
	}
	for _, route := range tool.Routes {
		if route.Path["key"] == owner && value != "" {
			path := strings.ReplaceAll(route.Pattern, "{key}", url.PathEscape(value))
			return Call{Method: route.Method, Path: path, Body: payload, Rewrite: &rewrite}, nil
		}
	}
	return Call{}, refusal("%q has no installed route for this document", tool.Spec.Name)
}

func suggestionAnchor(ctx context.Context, lookups Lookups, artifact string, args map[string]any) (anchor, suggestion map[string]any, err error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, nil, err
	}
	edits, edited := blockEditsOf(raw)
	if !edited {
		return pickFields(args, "quote", "occurrence"), pickFields(args, "replace_with"), nil
	}
	if lookups.Suggestion == nil {
		return nil, nil, refusal("a plan lookup cannot read the document's blocks")
	}
	found, err := lookups.Suggestion(ctx, artifact, edits)
	if err != nil {
		return nil, nil, err
	}
	anchor = map[string]any{"quote": found.Quote}
	if found.Occurrence != nil {
		anchor["occurrence"] = *found.Occurrence
	}
	return anchor, map[string]any{"replace_with": found.ReplaceWith}, nil
}

func newDocumentProblem(args map[string]any) error {
	for _, name := range []string{"path", "force", "precondition", "delete_count"} {
		if _, named := args[name]; named {
			return refusal("a new document takes no %s", name)
		}
	}
	if hasText(args["issue"]) == hasText(args["project"]) {
		return refusal("a new document goes on one issue or on one project")
	}
	if !hasText(args["name"]) || !hasText(args["content"]) {
		return refusal("a new document has a name and some text")
	}
	return nil
}
