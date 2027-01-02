package pmdoc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

type diffDump struct {
	ID             string          `json:"id"`
	Parse          string          `json:"parse,omitempty"`
	Parsed         json.RawMessage `json:"parsed,omitempty"`
	Write          string          `json:"write,omitempty"`
	RefusesOwnText bool            `json:"refuses_own_text,omitempty"`
	EngineRefused  bool            `json:"engine_refused,omitempty"`
	Stored         json.RawMessage `json:"stored,omitempty"`
	Render         *string         `json:"render"`
	RenderErr      string          `json:"render_err,omitempty"`
	RenderWrite    string          `json:"render_write,omitempty"`
	RenderStored   json.RawMessage `json:"render_stored,omitempty"`
	Display        json.RawMessage `json:"display,omitempty"`
	DisplayVersion json.RawMessage `json:"display_version,omitempty"`
	Panics         []string        `json:"panics,omitempty"`
	Unprinted      []string        `json:"unprinted,omitempty"`
}

func (dump *diffDump) print(name string, doc *Node) json.RawMessage {
	raw, err := diffJSON(doc)
	if err != nil {
		dump.Unprinted = append(dump.Unprinted, name+": "+err.Error())
		return nil
	}
	return raw
}

var diffDisplayRead func(markdown string) (latest, version *Node)

type diffReading struct {
	PM  json.RawMessage `json:"pm"`
	Err string          `json:"err"`
}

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

func diffTree(reading *diffReading) *Node {
	doc, _ := diffRead(reading)
	return doc
}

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
		t.Fatal("PMDOC_DIFF_OUT unset; gen/differential.sh runs this")
	}
	sources := openDiffLines(t, "PMDOC_DIFF_CORPUS")
	engine := openDiffLines(t, "PMDOC_DIFF_ENGINE")
	out, err := os.Create(os.Getenv("PMDOC_DIFF_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	defer out.Close()
	writer := bufio.NewWriterSize(out, 1<<20)
	defer writer.Flush()
	for {
		var source struct {
			ID, MD string
			Doc    json.RawMessage
		}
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
		stored, err := diffSource(&dump, source.MD, source.Doc)
		if err != nil {
			dump.Write = err.Error()
			dump.RefusesOwnText = errors.Is(err, ErrMisreadRendering) || errors.Is(err, ErrRenderingRefused)
		}
		written, refused := diffRead(read.MD)
		dump.EngineRefused = refused
		if stored != nil {
			dump.Stored = dump.print("stored", stored)
			if written == nil {
				written = stored
			}
			diffRender(&dump, written)
		}
		if diffDisplayRead != nil && source.Doc == nil {
			var latest, version *Node
			SetBlockIDGenerator(counterBlockIDs())
			if err := diffStep(&dump, "display", func() error { latest, version = diffDisplayRead(source.MD); return nil }); err == nil {
				dump.Display = dump.print("display", latest)
				dump.DisplayVersion = dump.print("display_version", version)
			}
		}
		line, err := json.Marshal(dump)
		if err != nil {
			t.Fatal(err)
		}
		writer.Write(append(line, '\n'))
	}
}

func diffSource(dump *diffDump, markdown string, doc json.RawMessage) (*Node, error) {
	if doc != nil {
		return FromJSON(doc)
	}
	parsed, err := diffParse(dump, "parse", Parse, markdown)
	if err != nil {
		dump.Parse = err.Error()
	} else {
		dump.Parsed = dump.print("parsed", parsed)
	}
	return diffStore(dump, "write", markdown)
}

func diffStore(dump *diffDump, name, markdown string) (*Node, error) {
	return diffParse(dump, name, func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }, markdown)
}

func diffParse(dump *diffDump, name string, parse func(string) (*Node, error), markdown string) (doc *Node, err error) {
	SetBlockIDGenerator(counterBlockIDs())
	err = diffStep(dump, name, func() (err error) {
		if doc, err = parse(markdown); err != nil {
			return err
		}
		return AskWrittenContentError(doc)
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

func diffRender(dump *diffDump, tree *Node) {
	var markdown string
	if err := diffStep(dump, "render", func() (err error) { markdown, err = Render(tree); return err }); err != nil {
		dump.RenderErr = err.Error()
		return
	}
	dump.Render = &markdown
	stored, err := diffStore(dump, "render read back", markdown)
	if err != nil {
		dump.RenderWrite = err.Error()
		return
	}
	dump.RenderStored = dump.print("render_stored", stored)
}
