// Package recordedblocks holds the blocks of each text that a test of Dispatch's own rules starts
// from, so that the test needs no reader of Markdown.
package recordedblocks

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

//go:embed testdata/recorded.json
var file []byte

// Text is a text with the JSON of its blocks. A text that is new in the file has no blocks yet.
type Text struct {
	Markdown string          `json:"markdown"`
	Blocks   json.RawMessage `json:"blocks,omitempty"`
}

type recording struct {
	texts  []Text
	blocks map[string]json.RawMessage
}

var read = sync.OnceValues(func() (recording, error) {
	var texts []Text
	if err := json.Unmarshal(file, &texts); err != nil {
		return recording{}, err
	}
	blocks := make(map[string]json.RawMessage, len(texts))
	for _, text := range texts {
		if _, twice := blocks[text.Markdown]; twice {
			return recording{}, fmt.Errorf("%.80q stands there twice", text.Markdown)
		}
		blocks[text.Markdown] = text.Blocks
	}
	return recording{texts, blocks}, nil
})

func recorded(t testing.TB) recording {
	t.Helper()
	held, err := read()
	if err != nil {
		t.Fatalf("read the recorded blocks: %v", err)
	}
	return held
}

// Texts returns every recorded text in the order of the file.
func Texts(t testing.TB) []Text {
	t.Helper()
	return recorded(t).texts
}

// Holds reports whether the blocks of markdown are recorded.
func Holds(t testing.TB, markdown string) bool {
	t.Helper()
	return len(recorded(t).blocks[markdown]) > 0
}

// JSON returns the recorded blocks of markdown, as ProseMirror writes a document. A block has an id
// there only where the text writes one.
func JSON(t testing.TB, markdown string) []byte {
	t.Helper()
	blocks := recorded(t).blocks[markdown]
	if len(blocks) == 0 {
		t.Fatalf("no blocks are recorded for %.200q: add the text to packages/envoy/internal/dispatch/pmdoc/recordedblocks/testdata/recorded.json as {\"markdown\": …} and run `go test -tags testhooks ./internal/dispatch/pmdoc -run '^TestTheRecordedBlocksAreTheReadersBlocks$' -update-recorded` in packages/envoy", markdown)
	}
	return blocks
}
