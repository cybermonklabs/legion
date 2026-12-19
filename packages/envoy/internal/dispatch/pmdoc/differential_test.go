package pmdoc

// The pmdoc differential (gen/differential.sh) reads one corpus at two revisions. Each revision
// reads every document, renders what it read and what the browser editor's engine read, and reads
// each rendering back; the engine reads the same renderings; then the head judges the base against
// itself. This file is the reading, which both revisions run: the driver copies it into the base
// revision, so it uses only what every revision since the write-path read-back check has. The
// judgment, which runs in the head's binary alone and asks this revision's own errors, is
// differential_gate_test.go, which the driver does not copy. Both tests skip unless the driver
// sets their inputs.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// diffDump is one revision's record of one document.
type diffDump struct {
	ID string `json:"id"`
	// Tree is the tree the document is judged by, block ids dropped, and TreeFrom the parse that
	// gave it; Parse is Parse's refusal.
	Tree  json.RawMessage `json:"tree,omitempty"`
	Parse string          `json:"parse,omitempty"`
	// TreeFrom is "parse" where Tree is what Parse reads the document as, and "write" where Parse
	// refuses the document and Tree is what ParseForWrite reads it as. An upload stores what the
	// write reads, and the document write parse alone takes some documents, one holding a link
	// reference definition among them (it spells each use inline),
	// so such a document is judged by what it is stored as, not as a document no revision stores.
	// It is empty where neither parse reads the document.
	TreeFrom string `json:"tree_from,omitempty"`
	// Write is ParseForWrite's refusal: what an upload of the document is answered. Whether that
	// refusal is of the rendering the document would be stored as is read from the error itself,
	// by the head's own binary at the comparison (refusesItsRendering), since the dump is written
	// by each revision's binary and a refusal's sentence is no contract.
	Write string `json:"write,omitempty"`
	// Render is Tree's rendering, the markdown the document is stored as, and ReadsBack whether the
	// parse TreeFrom names reads it back as Tree: Parse, or for the write's tree ParseForWrite, which
	// decodes a language the rendering spells with a reference where Parse refuses it.
	Render    *string `json:"render"`
	RenderErr string  `json:"render_err,omitempty"`
	ReadsBack bool    `json:"reads_back"`
	// FixedPoint is whether Render is the document's markdown byte for byte: reading the
	// document and writing it back gives back what was read.
	FixedPoint bool `json:"fixed_point"`
	// EngineRender is the rendering of the engine's reading of the document, the tree a browser
	// holds, and EngineReadsBack whether Parse reads it back as that tree.
	EngineRender    *string `json:"engine_render"`
	EngineRenderErr string  `json:"engine_render_err,omitempty"`
	EngineReadsBack bool    `json:"engine_reads_back"`
	// Display and DisplayVersion are what the display read reads the document as in its two
	// modes, block ids dropped, at a revision that has one (diffDisplayRead); a revision without
	// one leaves both out, and the cross-reader gates it answers are skipped there.
	Display        json.RawMessage `json:"display,omitempty"`
	DisplayVersion json.RawMessage `json:"display_version,omitempty"`
	// Panics names each step that panicked, recovered or not.
	Panics []string `json:"panics,omitempty"`
}

// diffDisplayRead is the display read of one document in both modes, or nil at a revision with
// no display read. differential.sh copies this file alone into the base revision, so nothing
// here may name ReadForDisplay; the head's differential_display_test.go, which the base does not
// have, sets this.
var diffDisplayRead func(markdown string) (latest, version *Node)

// diffReading is the engine's reading of one markdown field: {pm} or {err}; nil where the field
// was null.
type diffReading struct {
	PM  json.RawMessage `json:"pm"`
	Err string          `json:"err"`
}

// diffLines reads a JSONL file one object at a time, in order.
type diffLines struct {
	name    string
	scanner *bufio.Scanner
	file    *os.File
}

func openDiffLines(t *testing.T, variable string) *diffLines {
	t.Helper()
	path := os.Getenv(variable)
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("%s: %v", variable, err)
	}
	t.Cleanup(func() { file.Close() })
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	return &diffLines{name: path, scanner: scanner, file: file}
}

func (lines *diffLines) next(t *testing.T, into any) bool {
	t.Helper()
	for lines.scanner.Scan() {
		if strings.TrimSpace(lines.scanner.Text()) == "" {
			continue
		}
		if err := json.Unmarshal(lines.scanner.Bytes(), into); err != nil {
			t.Fatalf("%s: %v", lines.name, err)
		}
		return true
	}
	if err := lines.scanner.Err(); err != nil {
		t.Fatalf("%s: %v", lines.name, err)
	}
	return false
}

// diffStep runs one step, recording a panic, recovered into ErrPanic or not, under name.
func diffStep(dump *diffDump, name string, step func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: %v", ErrPanic, recovered)
		}
		if err != nil && errors.Is(err, ErrPanic) {
			dump.Panics = append(dump.Panics, name)
		}
	}()
	return step()
}

// diffRead decodes the engine's ProseMirror JSON as Go holds the document, and reports whether
// Go's schema refused what the engine read, which is not the engine failing to read. The engine's
// reading is compared as it stands: both readers hold a mark on text alone, never on an inline
// leaf, as the browser editor's store (y-prosemirror) does, so FromJSON refuses a reading carrying
// one on a leaf, and TestDifferentialCompare counts that document under `engine reading Go's
// schema refuses`, which gates, rather than under `engine cannot read`, which counts an engine
// throw and is reported alone. Each short table body row is padded to its header's width as Parse
// pads it, the documented canonicalisation. No revision is judged by these.
func diffRead(reading *diffReading) (*Node, bool) {
	if reading == nil || reading.Err != "" || reading.PM == nil {
		return nil, false
	}
	doc, err := FromJSON(reading.PM)
	if err != nil {
		return nil, true
	}
	raw, err := doc.JSON()
	if err != nil {
		return nil, true
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, true
	}
	if padShortRows(tree) {
		raw, err = json.Marshal(tree)
		if err != nil {
			return nil, true
		}
		doc, err = FromJSON(raw)
		if err != nil {
			return nil, true
		}
	}
	return doc, false
}

// diffTree is the tree diffRead reads, for a caller that treats either refusal the same way.
func diffTree(reading *diffReading) *Node {
	doc, _ := diffRead(reading)
	return doc
}

// padShortRows gives every short body row of every table under node the cells Parse pads it with,
// each taking its header cell's alignment. A row holding no cell, which both parsers read a table
// with no body row as holding, stays empty.
func padShortRows(node map[string]any) (changed bool) {
	children, _ := node["content"].([]any)
	if node["type"] != "table" || len(children) == 0 {
		for _, child := range children {
			changed = padShortRows(child.(map[string]any)) || changed
		}
		return changed
	}
	header, _ := children[0].(map[string]any)["content"].([]any)
	for _, raw := range children[1:] {
		row := raw.(map[string]any)
		cells, _ := row["content"].([]any)
		if len(cells) == 0 || len(cells) >= len(header) {
			continue
		}
		for _, like := range header[len(cells):] {
			attributes, _ := like.(map[string]any)["attrs"].(map[string]any)
			cells = append(cells, map[string]any{
				"type":    "table_cell",
				"attrs":   map[string]any{"alignment": attributes["alignment"], "colspan": 1, "colwidth": nil, "rowspan": 1},
				"content": []any{map[string]any{"type": "paragraph"}},
			})
		}
		row["content"] = cells
		changed = true
	}
	return changed
}

func diffJSON(doc *Node) ([]byte, error) {
	raw, err := doc.JSON()
	if err != nil {
		return nil, err
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	removeBlockIDs(tree)
	return json.Marshal(tree)
}

// withoutBlockIDs is the tree of a dump, used by the parse identity test at both revisions.
func withoutBlockIDs(doc *Node) *Node {
	raw, err := diffJSON(doc)
	if err != nil {
		panic(err)
	}
	out, err := FromJSON(raw)
	if err != nil {
		panic(err)
	}
	return out
}

func removeBlockIDs(node map[string]any) {
	if attrs, ok := node["attrs"].(map[string]any); ok {
		delete(attrs, "blockId")
		if len(attrs) == 0 {
			delete(node, "attrs")
		}
	}
	children, _ := node["content"].([]any)
	for _, child := range children {
		removeBlockIDs(child.(map[string]any))
	}
}

func TestDifferentialDump(t *testing.T) {
	if os.Getenv("PMDOC_DIFF_OUT") == "" {
		t.Skip("PMDOC_DIFF_OUT unset; gen/differential.sh runs this")
	}
	sources := openDiffLines(t, "PMDOC_DIFF_CORPUS")
	engine := openDiffLines(t, "PMDOC_DIFF_ENGINE")
	out, err := os.Create(os.Getenv("PMDOC_DIFF_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	// A typed block's id is written in its markdown, so each step mints ids from a counter
	// restarted for it, and two runs of one revision write the same bytes.
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	defer out.Close()
	writer := bufio.NewWriterSize(out, 1<<20)
	defer writer.Flush()
	for {
		var source struct{ ID, MD string }
		if !sources.next(t, &source) {
			break
		}
		var read struct {
			ID string       `json:"id"`
			MD *diffReading `json:"md"`
		}
		if !engine.next(t, &read) || read.ID != source.ID {
			t.Fatalf("the engine's readings do not follow the corpus at %q", source.ID)
		}
		dump := diffDump{ID: source.ID}
		var tree, written *Node
		SetBlockIDGenerator(counterBlockIDs())
		if err := diffStep(&dump, "parse", func() (err error) { tree, err = Parse(source.MD); return err }); err != nil {
			dump.Parse = err.Error()
		}
		SetBlockIDGenerator(counterBlockIDs())
		if err := diffStep(&dump, "write", func() (err error) { written, err = ParseForWrite(source.MD, nil); return err }); err != nil {
			dump.Write = err.Error()
		}
		switch {
		case tree != nil:
			dump.TreeFrom = "parse"
		case dump.Write == "" && written != nil:
			tree, dump.TreeFrom = written, "write"
		}
		if tree != nil {
			dump.Tree, _ = diffJSON(tree)
			readBack := Parse
			if dump.TreeFrom == "write" {
				readBack = func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }
			}
			dump.Render, dump.RenderErr, dump.ReadsBack = diffRender(&dump, "render", tree, readBack)
			dump.FixedPoint = dump.Render != nil && *dump.Render == source.MD
		}
		if diffDisplayRead != nil {
			var latest, version *Node
			SetBlockIDGenerator(counterBlockIDs())
			if err := diffStep(&dump, "display", func() error { latest, version = diffDisplayRead(source.MD); return nil }); err == nil {
				dump.Display, _ = diffJSON(latest)
				dump.DisplayVersion, _ = diffJSON(version)
			}
		}
		if engineTree := diffTree(read.MD); engineTree != nil {
			dump.EngineRender, dump.EngineRenderErr, dump.EngineReadsBack = diffRender(&dump, "engine render", engineTree, Parse)
		}
		line, err := json.Marshal(dump)
		if err != nil {
			t.Fatal(err)
		}
		writer.Write(append(line, '\n'))
	}
}

// diffRender renders tree and reports whether readBack reads the rendering back as tree.
func diffRender(dump *diffDump, name string, tree *Node, readBack func(string) (*Node, error)) (*string, string, bool) {
	var markdown string
	if err := diffStep(dump, name, func() (err error) { markdown, err = Render(tree); return err }); err != nil {
		return nil, err.Error(), false
	}
	var back *Node
	if err := diffStep(dump, name+" read back", func() (err error) { back, err = readBack(markdown); return err }); err != nil {
		return &markdown, "", false
	}
	return &markdown, "", StripAnchorMarks(tree).Equal(back)
}
