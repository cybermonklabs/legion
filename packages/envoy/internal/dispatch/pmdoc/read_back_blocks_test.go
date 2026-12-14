package pmdoc

// gen/compare-writers.ts --read-back reads each writer's writing of every fixture block it selects
// with Parse and ParseForWrite through this test, at the head checkout alone, and copies this file
// into a head that does not have it. The test skips unless the script names its input and output
// files.

import (
	"encoding/json"
	"os"
	"testing"
)

// readBackTree is one reader's reading of a writing: the document's JSON, or the refusal.
type readBackTree struct {
	Tree  json.RawMessage `json:"tree,omitempty"`
	Error string          `json:"error,omitempty"`
}

func readBackTreeOf(doc *Node, err error) readBackTree {
	if err == nil {
		var tree []byte
		if tree, err = doc.JSON(); err == nil {
			return readBackTree{Tree: tree}
		}
	}
	return readBackTree{Error: err.Error()}
}

// TestReadBackBlocks reads PMDOC_READ_BACK_BLOCKS_IN, one JSON array of Markdown writings, and
// writes PMDOC_READ_BACK_BLOCKS_OUT, one JSON array of their readings by Parse and by
// ParseForWrite with no live document, in the same order.
func TestReadBackBlocks(t *testing.T) {
	t.Parallel()
	in, out := os.Getenv("PMDOC_READ_BACK_BLOCKS_IN"), os.Getenv("PMDOC_READ_BACK_BLOCKS_OUT")
	if in == "" || out == "" {
		t.Skip("PMDOC_READ_BACK_BLOCKS_IN or PMDOC_READ_BACK_BLOCKS_OUT unset; gen/compare-writers.ts --read-back runs this")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var writings []string
	if err := json.Unmarshal(raw, &writings); err != nil {
		t.Fatalf("PMDOC_READ_BACK_BLOCKS_IN %s: %v", in, err)
	}
	type readings struct {
		Parse         readBackTree `json:"parse"`
		ParseForWrite readBackTree `json:"parseForWrite"`
	}
	read := make([]readings, len(writings))
	for index, markdown := range writings {
		read[index] = readings{readBackTreeOf(Parse(markdown)), readBackTreeOf(ParseForWrite(markdown, nil))}
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}
