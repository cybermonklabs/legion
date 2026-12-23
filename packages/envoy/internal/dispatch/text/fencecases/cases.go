// Package fencecases is what the tests of text's CodeBlockLines, pmdoc's Parse, QuestionBlocks and
// SearchSnippet, and refs' QuestionMap share of text/testdata/cases/fences.json, the table those
// readers answer alike: one row's schema (Case) and the table's decoder (Read). No production code
// imports it, and it imports no package of the module, so text's own tests can use it.
package fencecases

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Case is one row of the table: a text, one of its lines, and how a reader of a fence reads that
// line.
type Case struct {
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Line   int      `json:"line"`
	Reads  string   `json:"reads"`
	Fenced bool     `json:"fenced"`
	Lines  []string `json:"-"`
}

var readings = []string{"opens", "closes", "code", "prose"}

// Read decodes the table at path, which the calling test names relative to its own package
// directory. It fails t where the file cannot be read or does not decode, where a row holds a
// column no Case names or leaves out name, text, line or reads, where reads is none of opens,
// closes, code and prose, where line is no line of the text, and where the table holds no row.
func Read(t testing.TB, path string) []Case {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the fence cases: %v", err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("read the fence cases as rows: %v", err)
	}
	for index, row := range rows {
		for _, column := range []string{"name", "text", "line", "reads"} {
			if _, ok := row[column]; !ok {
				t.Errorf("row %d leaves out %s", index, column)
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cases []Case
	if err := decoder.Decode(&cases); err != nil || len(cases) == 0 {
		t.Fatalf("decode %d fence cases from %s: %v", len(cases), path, err)
	}
	for index := range cases {
		c := &cases[index]
		if !slices.Contains(readings, c.Reads) {
			t.Fatalf("%s: reads %q, want one of %q", c.Name, c.Reads, readings)
		}
		c.Lines = strings.Split(c.Text, "\n")
		if c.Line < 0 || c.Line >= len(c.Lines) {
			t.Fatalf("%s: line %d is no line of %q", c.Name, c.Line, c.Text)
		}
	}
	return cases
}
