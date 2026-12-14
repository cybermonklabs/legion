package pmdoc_test

// The deletion captures of LINUX-3830's input file for LINUX-3425's two-build writer witness
// (scratch, never committed). For each JSON line {name, seed, room_after} of WITNESS_DELETIONS, it
// reads each tree as the witness does (a Yjs room fragment, pmdoc.ReadInTransaction), writes it
// with this build's Render, and reads that writing back with this build's Parse. Where
// WITNESS_FOREIGN names another build's capture of the same inputs, it also reads that build's seed
// writing with this build's Parse, since the witness reads a pinned baseline with the checkout's
// own pmdoc. It writes one JSON line per input to WITNESS_CAPTURE, and nothing where any input
// fails, so no later step takes a partial set.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type witnessDeletionInput struct {
	Name      string          `json:"name"`
	Seed      json.RawMessage `json:"seed"`
	RoomAfter json.RawMessage `json:"room_after"`
}

type witnessDeletionCapture struct {
	Name             string          `json:"name"`
	SeedRender       string          `json:"seed_render"`
	SeedRead         json.RawMessage `json:"seed_read"`
	RoomAfterRender  string          `json:"room_after_render"`
	RoomAfterRead    json.RawMessage `json:"room_after_read"`
	ForeignSeedRead  json.RawMessage `json:"foreign_seed_read,omitempty"`
	ForeignSeedBuild string          `json:"foreign_seed_build,omitempty"`
}

type witnessDeletionNode struct {
	Type    string                `json:"type"`
	Attrs   map[string]any        `json:"attrs"`
	Content []witnessDeletionNode `json:"content"`
	Text    string                `json:"text"`
	Marks   []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	} `json:"marks"`
}

// witnessDeletionXML is the witness's writerTransitionXML: the room fragment a browser-shaped
// update makes of a ProseMirror JSON tree.
func witnessDeletionXML(txn *crdt.Transaction, fragment *crdt.YXmlFragment, nodes []witnessDeletionNode) {
	for index := 0; index < len(nodes); {
		if nodes[index].Type == "text" {
			var delta []crdt.Delta
			for ; index < len(nodes) && nodes[index].Type == "text"; index++ {
				var attributes crdt.Attributes
				for _, mark := range nodes[index].Marks {
					if attributes == nil {
						attributes = crdt.Attributes{}
					}
					markAttrs := mark.Attrs
					if markAttrs == nil {
						markAttrs = map[string]any{}
					}
					attributes[mark.Type] = markAttrs
				}
				delta = append(delta, crdt.Delta{Op: crdt.DeltaOpInsert, Insert: nodes[index].Text, Attributes: attributes})
			}
			text := crdt.NewYXmlText()
			text.ApplyDelta(txn, delta)
			fragment.InsertText(txn, fragment.Len(), text)
			continue
		}
		node := nodes[index]
		element := crdt.NewYXmlElement(node.Type)
		for name, value := range node.Attrs {
			if value != nil {
				element.SetAttributeValue(txn, name, value)
			}
		}
		witnessDeletionXML(txn, &element.YXmlFragment, node.Content)
		fragment.InsertElement(txn, fragment.Len(), element)
		index++
	}
}

func witnessDeletionRoom(raw json.RawMessage) (*pmdoc.Node, error) {
	var node witnessDeletionNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	if node.Type != "doc" {
		return nil, fmt.Errorf("the tree is a %q, not a doc", node.Type)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { witnessDeletionXML(txn, fragment, node.Content) }, nil)
	var tree *pmdoc.Node
	var err error
	doc.Transact(func(txn *crdt.Transaction) { tree, err = pmdoc.ReadInTransaction(txn, fragment) }, nil)
	return tree, err
}

// witnessDeletionWrite renders the room tree raw and reads the rendering back.
func witnessDeletionWrite(raw json.RawMessage) (string, json.RawMessage, error) {
	room, err := witnessDeletionRoom(raw)
	if err != nil {
		return "", nil, fmt.Errorf("the room does not read: %w", err)
	}
	markdown, err := pmdoc.Render(room)
	if err != nil {
		return "", nil, fmt.Errorf("Render refuses the room: %w", err)
	}
	read, err := witnessDeletionRead(markdown)
	return markdown, read, err
}

func witnessDeletionRead(markdown string) (json.RawMessage, error) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, fmt.Errorf("Parse refuses %q: %w", markdown, err)
	}
	return tree.JSON()
}

func witnessDeletionLines[T any](t *testing.T, path string) []T {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []T
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for scanner.Scan() {
		var row T
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestZZWitnessDeletions(t *testing.T) {
	inputsPath, capturePath := os.Getenv("WITNESS_DELETIONS"), os.Getenv("WITNESS_CAPTURE")
	if inputsPath == "" || capturePath == "" {
		t.Fatal("WITNESS_DELETIONS must name the inputs file and WITNESS_CAPTURE the capture file to write")
	}
	inputs := witnessDeletionLines[witnessDeletionInput](t, inputsPath)
	if len(inputs) == 0 {
		t.Fatalf("%s holds no input", inputsPath)
	}
	foreign := map[string]string{}
	foreignBuild := os.Getenv("WITNESS_FOREIGN_BUILD")
	if path := os.Getenv("WITNESS_FOREIGN"); path != "" {
		if foreignBuild == "" {
			t.Fatal("WITNESS_FOREIGN_BUILD must name the build whose capture WITNESS_FOREIGN holds")
		}
		for _, row := range witnessDeletionLines[witnessDeletionCapture](t, path) {
			foreign[row.Name] = row.SeedRender
		}
		if len(foreign) != len(inputs) {
			t.Fatalf("%s holds %d captures for %d inputs", path, len(foreign), len(inputs))
		}
	}
	var failures []string
	var out bytes.Buffer
	for _, input := range inputs {
		row := witnessDeletionCapture{Name: input.Name}
		var err error
		if row.SeedRender, row.SeedRead, err = witnessDeletionWrite(input.Seed); err != nil {
			failures = append(failures, fmt.Sprintf("%s: seed: %v", input.Name, err))
			continue
		}
		if row.RoomAfterRender, row.RoomAfterRead, err = witnessDeletionWrite(input.RoomAfter); err != nil {
			failures = append(failures, fmt.Sprintf("%s: room after the deletion: %v", input.Name, err))
			continue
		}
		if len(foreign) > 0 {
			markdown, found := foreign[input.Name]
			if !found {
				failures = append(failures, fmt.Sprintf("%s: no capture in WITNESS_FOREIGN", input.Name))
				continue
			}
			if row.ForeignSeedRead, err = witnessDeletionRead(markdown); err != nil {
				failures = append(failures, fmt.Sprintf("%s: %s's seed writing: %v", input.Name, foreignBuild, err))
				continue
			}
			row.ForeignSeedBuild = foreignBuild
		}
		line, err := json.Marshal(row)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", input.Name, err))
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	if len(failures) > 0 {
		for _, failure := range failures {
			t.Error(failure)
		}
		return
	}
	if err := os.WriteFile(capturePath, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d captures to %s", len(inputs), capturePath)
}
