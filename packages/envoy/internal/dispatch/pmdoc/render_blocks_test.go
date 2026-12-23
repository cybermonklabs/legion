package pmdoc

import (
	"encoding/json"
	"os"
	"testing"
)

type renderedBlock struct {
	Markdown string `json:"markdown"`
	Error    string `json:"error,omitempty"`
}

// TestRenderBlocks reads PMDOC_RENDER_BLOCKS_IN, one JSON array of ProseMirror documents in the
// shape prosemirror-model's Node.toJSON writes (a fixture's pm_json), and writes
// PMDOC_RENDER_BLOCKS_OUT, one JSON array of their renderings in the same order.
func TestRenderBlocks(t *testing.T) {
	t.Parallel()
	in, out := os.Getenv("PMDOC_RENDER_BLOCKS_IN"), os.Getenv("PMDOC_RENDER_BLOCKS_OUT")
	if in == "" || out == "" {
		t.Skip("PMDOC_RENDER_BLOCKS_IN or PMDOC_RENDER_BLOCKS_OUT unset; gen/compare-writers.ts runs this")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var documents []json.RawMessage
	if err := json.Unmarshal(raw, &documents); err != nil {
		t.Fatalf("PMDOC_RENDER_BLOCKS_IN %s: %v", in, err)
	}
	rendered := make([]renderedBlock, len(documents))
	for index, document := range documents {
		doc, err := FromJSON(document)
		if err == nil {
			rendered[index].Markdown, err = Render(doc)
		}
		if err != nil {
			rendered[index].Error = err.Error()
		}
	}
	encoded, err := json.Marshal(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}
