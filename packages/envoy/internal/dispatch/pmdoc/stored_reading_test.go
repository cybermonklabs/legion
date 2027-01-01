package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAStoredReadingIsTheReadingOfItsTextAlone(t *testing.T) {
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
		stored, held := read.Layout.StoredReading(read.Markdown)
		if held != read.Layout.reading.Known() {
			t.Errorf("%s: the layout has a reading to store: %t, want %t", corpus.name, held, !held)
		}
		if !held {
			continue
		}
		known++
		if got := stored.Of(read.Markdown); got != read.Layout.reading {
			t.Errorf("%s: the stored reading comes back as %+v, want %+v", corpus.name, got, read.Layout.reading)
		}
		other := stored
		other.ReaderVersion++
		for what, got := range map[string]TextReading{
			"another text":             stored.Of(read.Markdown + "\n"),
			"another reader's version": other.Of(read.Markdown),
			"no row":                   StoredReading{}.Of(read.Markdown),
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

func TestAStoredReadingPastTheReadersLimitsSaysNothing(t *testing.T) {
	t.Parallel()
	const markdown = "One.\n"
	stored := StoredReading{SchemaDigest: ServedSchema().Digest(), ReaderVersion: ReaderVersion, Elements: 1, Nodes: 2}
	sum := sha256.Sum256([]byte(markdown))
	stored.TextSHA256 = sum[:]
	if got := stored.Of(markdown); !got.Known() {
		t.Fatalf("the reading of %q comes back as %+v, want it known", markdown, got)
	}
	nodes, cells := stored, stored
	nodes.Nodes, cells.Cells = nodeGuard*MaxDocumentElements+1, maxTablePaddingCells+1
	for what, past := range map[string]StoredReading{"nodes": nodes, "cells": cells} {
		if got := past.Of(markdown); got != (TextReading{}) {
			t.Errorf("a stored reading with too many %s comes back as %+v, want none", what, got)
		}
	}
}

func TestAStoredReadingHoldsUnderTheSchemaItWasMadeWith(t *testing.T) {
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
	stored, held := read.Layout.StoredReading(read.Markdown)
	if !held {
		t.Fatalf("the document %q has no reading to store", read.Markdown)
	}
	made := ServedSchema()
	other := schema
	other.Types = slices.Clone(schema.Types)
	callout := slices.IndexFunc(other.Types, func(typ BlockTypeSchema) bool { return typ.Name == "callout" })
	other.Types[callout].Content = BlockContentParagraphs
	if err := installStoreManifest(t, other); err != nil {
		t.Fatal(err)
	}
	if got := stored.Of(read.Markdown); got != (TextReading{}) {
		t.Errorf("the reading made under another schema comes back as %+v, want none", got)
	}
	if late, held := read.Layout.StoredReading(read.Markdown); !held || late.SchemaDigest != made.Digest() {
		t.Errorf("a reading stored after an install names the schema %q, want the one it was made with, %q", late.SchemaDigest, made.Digest())
	}
	if err := installStoreManifest(t, schema); err != nil {
		t.Fatal(err)
	}
	if ServedSchema() == made {
		t.Fatal("the second install of the schema kept the first manifest, so this compares no content")
	}
	if got := stored.Of(read.Markdown); !got.Known() || got.schema != ServedSchema() || got.counts != read.Layout.reading.counts {
		t.Errorf("under a second manifest of its schema the reading comes back as %+v, want the counts %+v", got, read.Layout.reading.counts)
	}
}

func TestReaderVersionGoldenHoldsTheCorpus(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "reader-version.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the reader version golden: %v", err)
	}
	var golden struct {
		ReaderVersion  int    `json:"reader_version"`
		ReadingsSHA256 string `json:"readings_sha256"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if golden.ReaderVersion != ReaderVersion {
		t.Fatalf("%s holds reader version %d, want ReaderVersion %d", path, golden.ReaderVersion, ReaderVersion)
	}
	sum := sha256.New()
	for _, document := range corpusMarkdown(t) {
		minted := 0
		budget := countingBudget()
		tree, err := parseStampedAt(document.markdown, fromStart, dropLeadingMark, budget, func() string {
			minted++
			return fmt.Sprintf("00000000-0000-4000-8000-%012d", minted)
		})
		answer := "refused"
		if err == nil {
			token, err := EncodeTokenJSON(tree, nil)
			if err != nil {
				t.Fatalf("token of %s: %v", document.name, err)
			}
			answer = contentDigest(token)
		} else if !errors.Is(err, ErrSchema) {
			t.Fatalf("read %s: %v", document.name, err)
		}
		counts := countsOf(budget)
		fmt.Fprintf(sum, "%s %d %d %d %s\n", document.name, counts.elements, counts.nodes, counts.cells, answer)
	}
	if readings := hex.EncodeToString(sum.Sum(nil)); readings != golden.ReadingsSHA256 {
		t.Errorf("the reader's answers for the corpus hash to %s, and %s holds %s: if the change edits what pmdoc's parser "+
			"answers or counts, in pmdoc or in a package or module pmdoc builds with, raise ReaderVersion above %d, since "+
			"stored readings of that version would otherwise be taken for this reader's, and write the new hash; if it edits "+
			"only testdata/corpus, write the new hash and leave ReaderVersion at %d",
			readings, path, golden.ReadingsSHA256, ReaderVersion, ReaderVersion)
	}
}
