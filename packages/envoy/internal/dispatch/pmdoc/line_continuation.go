package pmdoc

import (
	"encoding/json"
	"log/slog"
)

// ContinuedDisplayJSON is the display tree of markdown read in g as the rest of a line whose start
// a text before it drew, with each task-form comment whose Start in markdown is in hidden left out
// (DisplayJSONWithout): its first line is read as text of the paragraph that line holds whatever it
// starts with, as a run of a search snippet that continues a paragraph is (lineContinuation,
// lineContinued). Where the read does not keep that line in its first paragraph it is markdown's
// own reading. The tree is read where it stands and kept in no cache, as DisplayJSONWithout's is.
func (g DisplayGrammar) ContinuedDisplayJSON(markdown string, mode DisplayMode, hidden []int) json.RawMessage {
	if markdown == "" {
		return nil
	}
	prefix := lineContinuation(markdown)
	var visit displayVisitor = unvisitedDisplay{}
	if len(hidden) > 0 {
		shifted := make([]int, len(hidden))
		for index, start := range hidden {
			shifted[index] = start + len(prefix)
		}
		visit = &hidingRead{hidden: shifted}
	}
	doc, _ := readForDisplay(prefix+markdown, mode, g, visit)
	tree := displayModeSteps(doc, mode)
	if !lineContinued(tree, prefix) {
		return g.DisplayJSONWithout(markdown, mode, hidden)
	}
	encoded, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil
	}
	return encoded
}

// ParseContinuing is markdown parsed by parse as the rest of a line whose start a text before it
// holds, as ContinuedDisplayJSON reads it, and parsed as itself where that parse does not keep the
// line in its first paragraph.
func ParseContinuing(parse func(string) (*Node, error), markdown string) (*Node, error) {
	prefix := lineContinuation(markdown)
	if doc, err := parse(prefix + markdown); err == nil && lineContinued(doc, prefix) {
		return doc, nil
	}
	return parse(markdown)
}
