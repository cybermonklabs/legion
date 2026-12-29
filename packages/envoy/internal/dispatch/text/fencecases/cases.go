package fencecases

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

type Case struct {
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Line   int      `json:"line"`
	Reads  string   `json:"reads"`
	Fenced bool     `json:"fenced"`
	Lines  []string `json:"-"`
}

var readings = []string{"opens", "closes", "code", "prose"}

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
