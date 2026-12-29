package goingplan

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/going/agentwire"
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
	Title   string      `json:"title"`
	Summary string      `json:"summary"`
	Edits   []BlockEdit `json:"edits"`
	Project string      `json:"project,omitempty"`
}

func blockEditsProblem(args map[string]any) error {
	for _, name := range []string{"quote", "replace_with", "occurrence"} {
		if _, named := args[name]; named {
			return refusal("a suggestion of block edits takes no %s", name)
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
