//go:build engineparity

package docs

// The engine-parity dump of document-edit operations (scripts/engine-parity/README.md). run.sh
// copies this file into a revision's internal/dispatch/docs and runs it on the operation inputs:
// one JSON line per input, in input order, with the operation's refusal or the tree it stores and
// that tree's rendering. An operation is compared by its outcome, not by a reading of Markdown
// alone. It calls only what every revision since main has: parseInput, the test helper
// applyAlone, and pmdoc's exported Render and Node.JSON. It skips unless
// ENGINE_PARITY_OPS_INPUT and ENGINE_PARITY_OPS_OUT name its files.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type parityEditInput struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Op     struct {
		Document string         `json:"document"`
		Edits    []model.EditOp `json:"edits"`
	} `json:"op"`
}

// parityEditRefusal is an operation's refusal: the Go type of the error and of each error it
// wraps, outermost first, and for an invalid operation the field it names.
type parityEditRefusal struct {
	Types   []string `json:"types"`
	Field   string   `json:"field,omitempty"`
	Message string   `json:"message"`
	Panic   bool     `json:"panic,omitempty"`
}

type parityEdit struct {
	Refusal  *parityEditRefusal `json:"refusal,omitempty"`
	Tree     json.RawMessage    `json:"tree,omitempty"`
	Markdown *string            `json:"markdown,omitempty"`
}

type parityEditRecord struct {
	ID     string      `json:"id"`
	Source string      `json:"source"`
	Edit   *parityEdit `json:"edit"`
}

// parityEditTree is tree's JSON with every block id left out, since each revision mints its own.
func parityEditTree(tree *pmdoc.Node) (json.RawMessage, error) {
	raw, err := tree.JSON()
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var node map[string]any
	if err := decoder.Decode(&node); err != nil {
		return nil, err
	}
	var drop func(map[string]any)
	drop = func(node map[string]any) {
		if attrs, ok := node["attrs"].(map[string]any); ok {
			delete(attrs, "blockId")
			if len(attrs) == 0 {
				delete(node, "attrs")
			}
		}
		if content, ok := node["content"].([]any); ok {
			for _, child := range content {
				if child, ok := child.(map[string]any); ok {
					drop(child)
				}
			}
		}
	}
	drop(node)
	return json.Marshal(node)
}

func parityEditOf(input parityEditInput) (edit *parityEdit) {
	defer func() {
		if recovered := recover(); recovered != nil {
			edit = &parityEdit{Refusal: &parityEditRefusal{Message: fmt.Sprint(recovered), Panic: true}}
		}
	}()
	refuse := func(err error) *parityEdit {
		refusal := &parityEditRefusal{Message: err.Error()}
		for wrapped := err; wrapped != nil; wrapped = errors.Unwrap(wrapped) {
			refusal.Types = append(refusal.Types, fmt.Sprintf("%T", wrapped))
		}
		var invalid *ErrInvalidOp
		if errors.As(err, &invalid) {
			refusal.Field = invalid.Field
		}
		return &parityEdit{Refusal: refusal}
	}
	tree, err := parseInput(input.Op.Document)
	if err != nil {
		return refuse(err)
	}
	for _, op := range input.Op.Edits {
		if tree, err = applyAlone(tree, op); err != nil {
			return refuse(err)
		}
	}
	raw, err := parityEditTree(tree)
	if err != nil {
		return refuse(err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		return refuse(err)
	}
	return &parityEdit{Tree: raw, Markdown: &markdown}
}

func TestEngineParityOps(t *testing.T) {
	inputPath, outPath := os.Getenv("ENGINE_PARITY_OPS_INPUT"), os.Getenv("ENGINE_PARITY_OPS_OUT")
	if inputPath == "" || outPath == "" {
		t.Skip("ENGINE_PARITY_OPS_INPUT or ENGINE_PARITY_OPS_OUT unset; scripts/engine-parity/run.sh runs this")
	}
	in, err := os.Open(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	writer := bufio.NewWriter(out)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<26)
	line := 0
	for scanner.Scan() {
		line++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var input parityEditInput
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			t.Fatalf("%s: line %d is no operation input", inputPath, line)
		}
		encoded, err := json.Marshal(parityEditRecord{ID: input.ID, Source: input.Source, Edit: parityEditOf(input)})
		if err != nil {
			t.Fatalf("%s: line %d: the record does not encode", inputPath, line)
		}
		if _, err := writer.Write(append(encoded, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
}
