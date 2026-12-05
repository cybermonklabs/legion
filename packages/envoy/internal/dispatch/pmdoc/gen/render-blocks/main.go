// Command render-blocks writes ProseMirror documents as pmdoc.Render writes them, for
// gen/compare-writers.ts, which runs it with `go run` in each checkout it compares so that each
// rendering is that checkout's own.
//
// It reads one JSON array of ProseMirror documents on stdin, each in the shape prosemirror-model's
// Node.toJSON writes (a fixture's pm_json), and writes one JSON array on stdout, in the same order:
// {"markdown": ...} for a document Render wrote, {"error": ...} for one it refused.
package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type jsonNode struct {
	Type    string      `json:"type"`
	Attrs   pmdoc.Attrs `json:"attrs"`
	Content []jsonNode  `json:"content"`
	Text    string      `json:"text"`
	Marks   []jsonMark  `json:"marks"`
}

type jsonMark struct {
	Type  string      `json:"type"`
	Attrs pmdoc.Attrs `json:"attrs"`
}

type result struct {
	Markdown string `json:"markdown"`
	Error    string `json:"error,omitempty"`
}

// node is j as a pmdoc tree. Its marks are put in pmdoc's order, by type and then id, as pmdoc's
// own readers of a document put them (its tests' FromJSON among them): ProseMirror orders them by
// the schema's rank instead.
func (j jsonNode) node() *pmdoc.Node {
	n := &pmdoc.Node{Type: j.Type, Attrs: j.Attrs, Text: j.Text}
	for _, mark := range j.Marks {
		n.Marks = append(n.Marks, pmdoc.Mark{Type: mark.Type, Attrs: mark.Attrs})
	}
	slices.SortStableFunc(n.Marks, func(left, right pmdoc.Mark) int {
		leftID, _ := left.Attrs["id"].(string)
		rightID, _ := right.Attrs["id"].(string)
		return cmp.Or(cmp.Compare(left.Type, right.Type), cmp.Compare(leftID, rightID))
	})
	for _, child := range j.Content {
		n.Children = append(n.Children, child.node())
	}
	return n
}

func main() {
	var documents []jsonNode
	if err := json.NewDecoder(os.Stdin).Decode(&documents); err != nil {
		fmt.Fprintf(os.Stderr, "render-blocks: read the documents: %v\n", err)
		os.Exit(1)
	}
	results := make([]result, len(documents))
	for index, document := range documents {
		markdown, err := pmdoc.Render(document.node())
		if err != nil {
			results[index].Error = err.Error()
			continue
		}
		results[index].Markdown = markdown
	}
	if err := json.NewEncoder(os.Stdout).Encode(results); err != nil {
		fmt.Fprintf(os.Stderr, "render-blocks: write the renderings: %v\n", err)
		os.Exit(1)
	}
}
