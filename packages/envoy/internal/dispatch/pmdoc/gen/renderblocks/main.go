// Command renderblocks writes the markdown pmdoc's writer renders for each document of a file.
// gen/compare-writers.ts runs it in a base and a head checkout, from the pmdoc package:
//
//	go run ./gen/renderblocks <documents.json> <renderings.json>
//
// The input is a JSON array of documents in ProseMirror's JSON form. The output is a JSON array
// with one {"markdown": ..., "error": ...} object for each document, in the same order. A document
// that decoding or rendering refuses gets the refusal as its error. The program then goes on to
// the next document.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type renderedBlock struct {
	Markdown string `json:"markdown"`
	Error    string `json:"error,omitempty"`
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: renderblocks <documents.json> <renderings.json>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "renderblocks:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	raw, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var documents []json.RawMessage
	if err := json.Unmarshal(raw, &documents); err != nil {
		return fmt.Errorf("%s: %w", in, err)
	}
	rendered := make([]renderedBlock, len(documents))
	for index, document := range documents {
		doc, err := pmdoc.JSONTreeDecoder{}.FromJSON(document)
		if err == nil {
			rendered[index].Markdown, err = pmdoc.Render(doc)
		}
		if err != nil {
			rendered[index].Error = err.Error()
		}
	}
	encoded, err := json.Marshal(rendered)
	if err != nil {
		return err
	}
	return os.WriteFile(out, encoded, 0o600)
}
