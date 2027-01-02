package doctext_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestDumpGo(t *testing.T) {
	file, err := os.ReadFile("testdata/given.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts []struct{ Name, Markdown string }
	if err := json.Unmarshal(file, &texts); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	packed := gzip.NewWriter(&out)
	lines := json.NewEncoder(packed)
	for _, text := range texts {
		for name, source := range map[string]doctext.Source{"sent": doctext.Sent, "stored": doctext.Stored} {
			read, err := doctext.Go().Read(t.Context(), []doctext.Piece{{Markdown: text.Markdown, Source: source, Place: doctext.Whole, WriteBack: true}})
			if err != nil {
				t.Fatal(text.Name, err)
			}
			r := read[0]
			refused := ""
			if r.Refused != nil {
				refused = r.Refused.Error()
			}
			blocks, err := pmdoc.EncodeBlocks(r.Blocks)
			if err != nil {
				t.Fatal(text.Name, err)
			}
			var written any
			if w := r.Written; w != nil {
				why := ""
				if w.Refused != nil {
					why = w.Refused.Error()
				}
				written = map[string]any{"markdown": w.Markdown, "same": w.Same, "refused": why, "starts": w.Starts, "offsets": w.Offsets}
			}
			if err := lines.Encode(map[string]any{"name": text.Name, "source": name, "refused": refused, "blocks": json.RawMessage(blocks), "starts": r.Starts, "links": r.Links, "cells": r.Counts.Cells, "places": r.Source, "broken": r.Broken, "written": written}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(out.Bytes())
	for len(encoded) > 0 {
		n := min(len(encoded), 4000)
		fmt.Printf("DUMP %s\n", encoded[:n])
		encoded = encoded[n:]
	}
}
