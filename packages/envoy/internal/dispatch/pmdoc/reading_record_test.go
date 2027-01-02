package pmdoc

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAReadingRecordIsTheReadingOfItsTextAlone(t *testing.T) {
	t.Parallel()
	known := 0
	for _, corpus := range corpusMarkdown(t) {
		doc, err := Parse(corpus.markdown)
		if err != nil {
			continue
		}
		read, rendered := readWhole(t, corpus.name, doc)
		if !rendered {
			continue
		}
		stored, held := read.Layout.ReadingRecord(read.Markdown)
		if want := read.Layout.reading.Known() && !definesALabelTwice(doc); held != want {
			t.Errorf("%s: the layout has a reading to store: %t, want %t", corpus.name, held, want)
		}
		if !held {
			continue
		}
		known++
		if got := stored.Of(read.Markdown, RendererVersion); got != read.Layout.reading {
			t.Errorf("%s: the stored reading comes back as %+v, want %+v", corpus.name, got, read.Layout.reading)
		}
		other := stored
		other.RendererVersion++
		for what, got := range map[string]TextReading{
			"another text":               stored.Of(read.Markdown+"\n", RendererVersion),
			"another renderer's version": other.Of(read.Markdown, RendererVersion),
			"another reader's counts":    stored.Of(read.Markdown, RendererVersion+1),
			"no row":                     ReadingRecord{}.Of(read.Markdown, RendererVersion),
		} {
			if got != (TextReading{}) {
				t.Errorf("%s: %s gives the reading %+v, want none", corpus.name, what, got)
			}
		}
	}
	if known < 100 {
		t.Errorf("%d texts of the corpus have a reading, too few to compare", known)
	}
}

func definesALabelTwice(doc *Node) bool {
	keys, twice := map[string]bool{}, false
	Walk(doc, func(node *Node) bool {
		if node.Type == "footnote_definition" {
			key := FootnoteLabelKey(attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())
			twice, keys[key] = twice || keys[key], true
		}
		return !twice
	})
	return twice
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestAWholeReadingOfAMisreadTextHoldsNoReasonForEachBlock(t *testing.T) {
	const address, long = "https://a.example/page", 50_000
	allocated := func(paragraphs int) int {
		doc := &Node{Type: "doc"}
		add := func(text string, marks ...Mark) {
			doc.Children = append(doc.Children, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(fmt.Sprintf("b-%d", len(doc.Children)))}, Children: []*Node{{Type: "text", Text: text, Marks: marks}}})
		}
		add(address + strings.Repeat(" word", long/len(" word")))
		for range 8 {
			add(address)
		}
		for range paragraphs {
			add("Word.")
		}
		struck := Mark{Type: "strike_through"}
		add("x", struck, struck)
		add("End.")
		markdown, err := Render(doc)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		reading := ReadWhole(doc, markdown)
		runtime.ReadMemStats(&after)
		if reading.Known() {
			t.Fatal("the text reads back as the document, want it misread")
		}
		return int(after.TotalAlloc - before.TotalAlloc)
	}
	if once, twice := allocated(1000), allocated(2000); twice-once > 1000*long/5 {
		t.Errorf("a reading of a misread text with 1000 short paragraphs allocates %d bytes, and one with 2000 %d, want less than a fifth of the long paragraph more for each", once, twice)
	}
}

func TestAReadingRecordPastTheReadersLimitsSaysNothing(t *testing.T) {
	t.Parallel()
	const markdown = "One.\n"
	stored := ReadingRecord{SchemaDigest: ServedSchema().Digest(), RendererVersion: RendererVersion, Elements: 1, Nodes: 2}
	sum := sha256.Sum256([]byte(markdown))
	stored.TextSHA256 = sum[:]
	if got := stored.Of(markdown, RendererVersion); !got.Known() {
		t.Fatalf("the reading of %q comes back as %+v, want it known", markdown, got)
	}
	nodes, cells := stored, stored
	nodes.Nodes, cells.Cells = nodeGuard*MaxDocumentElements+1, maxTablePaddingCells+1
	for what, past := range map[string]ReadingRecord{"nodes": nodes, "cells": cells} {
		if got := past.Of(markdown, RendererVersion); got != (TextReading{}) {
			t.Errorf("a stored reading with too many %s comes back as %+v, want none", what, got)
		}
	}
}

func TestAReadingRecordHoldsUnderTheSchemaItWasMadeWith(t *testing.T) {
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	if err := installStoreManifest(t, schema); err != nil {
		t.Fatal(err)
	}
	doc, err := Parse("One.\n\n| h |\n| --- |\n| c |\n")
	if err != nil {
		t.Fatal(err)
	}
	read, _ := readWhole(t, "the document", doc)
	stored, held := read.Layout.ReadingRecord(read.Markdown)
	if !held {
		t.Fatalf("the document %q has no reading to store", read.Markdown)
	}
	edited := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Insert(slices.Clone(doc.Children), 1, parsedDoc(t, "Added.\n").Children...)}
	if !readsBlocksOfAnyLengthOf(doc, read).proven.prove(edited) {
		t.Fatal("the added paragraph is not read by its blocks")
	}
	made := ServedSchema()
	other := schema
	other.Types = slices.Clone(schema.Types)
	callout := slices.IndexFunc(other.Types, func(typ BlockTypeSchema) bool { return typ.Name == "callout" })
	other.Types[callout].Content = BlockContentParagraphs
	if err := installStoreManifest(t, other); err != nil {
		t.Fatal(err)
	}
	if got := stored.Of(read.Markdown, RendererVersion); got != (TextReading{}) {
		t.Errorf("the reading made under another schema comes back as %+v, want none", got)
	}
	if readsBlocksOfAnyLengthOf(doc, read).proven.prove(edited) {
		t.Error("the added paragraph is read by its blocks beside a reading made under another schema")
	}
	if late, held := read.Layout.ReadingRecord(read.Markdown); !held || late.SchemaDigest != made.Digest() {
		t.Errorf("a reading stored after an install names the schema %q, want the one it was made with, %q", late.SchemaDigest, made.Digest())
	}
	if err := installStoreManifest(t, schema); err != nil {
		t.Fatal(err)
	}
	if ServedSchema() == made {
		t.Fatal("the second install of the schema kept the first manifest, so this compares no content")
	}
	if got := stored.Of(read.Markdown, RendererVersion); !got.Known() || got.schema != ServedSchema() || got.counts != read.Layout.reading.counts {
		t.Errorf("under a second manifest of its schema the reading comes back as %+v, want the counts %+v", got, read.Layout.reading.counts)
	}
}
