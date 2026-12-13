// Package readingcensus is the Go half of scripts/dispatch/reading-change-census.ts, which counts
// the stored texts whose reading a change to Dispatch's Markdown readers changes. The census runs
// TestReadingCensusDump once in a tree of the base and once in a tree with the change applied, over
// the same input, and compares the two outputs text by text; so this file calls only readers every
// such tree has, and judges nothing itself. A reader's error is part of its reading: it is
// recorded where the reading would be, so the census compares it between the trees too.
package readingcensus

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// dumpInput is one stored text: Markdown, or for a live document the doc_updates rows a room load
// folds (docs.PgVersioned.loadStored: every update at or below the head, in version order).
type dumpInput struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	MD      string   `json:"md"`
	Updates []string `json:"updates"`
}

type outcome struct {
	Tree    json.RawMessage `json:"tree,omitempty"`
	Refused string          `json:"refused,omitempty"`
}

type question struct {
	ID         string `json:"id"`
	CopiedFrom string `json:"copied_from,omitempty"`
}

type questionsOutcome struct {
	Blocks  []question `json:"blocks,omitempty"`
	Refused string     `json:"refused,omitempty"`
}

type splitBlock struct {
	Type string `json:"type"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Hash string `json:"hash"`
}

type splitOutcome struct {
	Blocks  []splitBlock `json:"blocks,omitempty"`
	Refused string       `json:"refused,omitempty"`
}

// shownRef is a reference or mention a reader is shown in one display tree, and whether that tree
// shows it inside code, where no reader links it; or, where the extraction refused the text, its
// refusal in the reference's place.
type shownRef struct {
	Ref     string `json:"ref,omitempty"`
	Code    bool   `json:"code"`
	Refused string `json:"refused,omitempty"`
}

type dumpOutput struct {
	ID      string            `json:"id"`
	Display json.RawMessage   `json:"display,omitempty"`
	Parse   *outcome          `json:"parse,omitempty"`
	Write   *outcome          `json:"write,omitempty"`
	Asks    *questionsOutcome `json:"asks,omitempty"`
	Split   *splitOutcome     `json:"split,omitempty"`
	Check   string            `json:"check,omitempty"`
	Shown   []shownRef        `json:"shown,omitempty"`
	Live    *outcome          `json:"live,omitempty"`
	Panic   string            `json:"panic,omitempty"`
}

var itemKinds = map[string]bool{
	"comment": true, "message": true, "ask-question": true, "ask-option-label": true,
	"ask-option-description": true, "ask-answer": true, "ask-resolution": true,
}

func TestReadingCensusDump(t *testing.T) {
	in, out := os.Getenv("READING_CENSUS_IN"), os.Getenv("READING_CENSUS_OUT")
	if in == "" || out == "" {
		t.Skip("READING_CENSUS_IN and READING_CENSUS_OUT name the census's input and output")
	}
	if !mdengine.Available() {
		t.Fatal("this build runs no Markdown engine, so every reader would refuse every text alike in both trees: run it with CGO_ENABLED=1")
	}
	keys, err := issueKeys(os.Getenv("READING_CENSUS_ISSUES"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	sink, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	written := bufio.NewWriter(sink)
	reader := bufio.NewReader(source)
	origins := text.NewOrigins("https://dispatch.example")
	for {
		line, err := reader.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var input dumpInput
			if jerr := json.Unmarshal(line, &input); jerr != nil {
				t.Fatalf("read %s: %v", in, jerr)
			}
			encoded, jerr := json.Marshal(dump(input, origins, keys))
			if jerr != nil {
				t.Fatal(jerr)
			}
			if _, werr := written.Write(append(encoded, '\n')); werr != nil {
				t.Fatal(werr)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := written.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
}

func dump(input dumpInput, origins text.Origins, keys knownKeys) (record dumpOutput) {
	record.ID = input.ID
	defer func() {
		if recovered := recover(); recovered != nil {
			record = dumpOutput{ID: input.ID, Panic: fmt.Sprint(recovered)}
		}
	}()
	if input.Kind == "live-document" {
		record.Live = liveTree(input.Updates)
		return record
	}
	md := input.MD
	mode := pmdoc.DisplayLatest
	if input.Kind == "document-version" {
		mode = pmdoc.DisplayVersion
	}
	display := pmdoc.ReadForDisplay(md, mode)
	record.Display = treeJSON(display)
	record.Shown = shownRefs(display, origins, keys)
	parsed, err := pmdoc.Parse(md)
	record.Parse = result(parsed, err)
	if input.Kind == "document-version" {
		written, err := pmdoc.ParseForWrite(md, nil)
		record.Write = result(written, err)
		blocks, err := pmdoc.QuestionBlocks(md)
		record.Asks = &questionsOutcome{}
		if err != nil {
			record.Asks.Refused = err.Error()
		}
		for _, block := range blocks {
			record.Asks.Blocks = append(record.Asks.Blocks, question{ID: block.ID, CopiedFrom: block.CopiedFrom})
		}
	}
	if itemKinds[input.Kind] {
		blocks, err := itemblocks.Split(md)
		record.Split = &splitOutcome{}
		if err != nil {
			record.Split.Refused = err.Error()
		}
		for _, block := range blocks {
			record.Split.Blocks = append(record.Split.Blocks, splitBlock{Type: block.Type, From: block.From, To: block.To, Hash: block.Hash})
		}
	}
	if input.Kind == "comment" || input.Kind == "message" {
		record.Check = "ok"
		if err := itemblocks.Check("body", md); err != nil {
			record.Check = reflect.TypeOf(err).String() + ": " + err.Error()
		}
	}
	return record
}

func result(tree *pmdoc.Node, err error) *outcome {
	if err != nil {
		return &outcome{Refused: err.Error()}
	}
	return &outcome{Tree: treeJSON(tree)}
}

// liveTree folds a live document's stored updates into one document, as a room load does
// (docs.fold, docs.decodeStoredState), with no format cleanup as every copy of a room replays
// (docs.documentCopyOptions), and reads its tree from the fragment rooms keep it in.
func liveTree(updates []string) *outcome {
	if len(updates) == 0 {
		return &outcome{Refused: "no stored update"}
	}
	doc := crdt.New(crdt.WithFormatCleanup(false))
	for index, encoded := range updates {
		update, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return &outcome{Refused: fmt.Sprintf("update %d: %v", index, err)}
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return &outcome{Refused: fmt.Sprintf("apply update %d: %v", index, err)}
		}
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return &outcome{Refused: err.Error()}
	}
	return &outcome{Tree: treeJSON(tree)}
}

// treeJSON is a tree as the census compares it: Node.JSON with every block id dropped, since each
// read mints its own; nil where Node.JSON refuses the tree.
func treeJSON(tree *pmdoc.Node) json.RawMessage {
	if tree == nil {
		return nil
	}
	encoded, err := tree.JSON()
	if err != nil {
		return nil
	}
	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		return nil
	}
	dropBlockIDs(generic)
	stripped, err := json.Marshal(generic)
	if err != nil {
		return nil
	}
	return stripped
}

func dropBlockIDs(value any) {
	switch node := value.(type) {
	case map[string]any:
		if attrs, ok := node["attrs"].(map[string]any); ok {
			delete(attrs, "blockId")
		}
		for _, child := range node {
			dropBlockIDs(child)
		}
	case []any:
		for _, child := range node {
			dropBlockIDs(child)
		}
	}
}

// shownRefs is every reference and mention each text of the display tree holds, in document order,
// each with whether the tree shows it in code: a code block's text or a run with the inline code
// mark.
// The text of one node is read alone, as a reader sees it, by the extraction Dispatch indexes
// mentions with, with every issue key the census read counted as existing.
func shownRefs(tree *pmdoc.Node, origins text.Origins, keys knownKeys) []shownRef {
	var shown []shownRef
	var walk func(node *pmdoc.Node, code bool)
	walk = func(node *pmdoc.Node, code bool) {
		if node == nil {
			return
		}
		inCode := code || node.Type == "code_block"
		if node.Type == "text" && node.Text != "" {
			marked := inCode
			for _, mark := range node.Marks {
				if mark.Type == "inlineCode" {
					marked = true
				}
			}
			located, err := mentions.Mentions(node.Text, origins, keys)
			if err != nil {
				shown = append(shown, shownRef{Code: marked, Refused: err.Error()})
			}
			for _, one := range located {
				shown = append(shown, shownRef{Ref: text.TargetID(one.Ref), Code: marked})
			}
		}
		for _, child := range node.Children {
			walk(child, inCode)
		}
	}
	walk(tree, false)
	return shown
}

// knownKeys resolves the bare issue keys a text writes against the issue keys the census read in
// the same snapshot. It resolves no `#id` and no short id: what those name depends on the
// document's question map and on every item's id, which the census does not read.
type knownKeys map[string]bool

func (k knownKeys) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = k[key]
	}
	return found, nil
}

func (knownKeys) Questions() (map[string]text.Ref, error) { return nil, nil }

func (knownKeys) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

func issueKeys(path string) (knownKeys, error) {
	keys := knownKeys{}
	if path == "" {
		return keys, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, key := range strings.Fields(string(data)) {
		keys[key] = true
	}
	return keys, nil
}
