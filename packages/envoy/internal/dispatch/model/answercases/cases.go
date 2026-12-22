// Package answercases is what the tests of model and of the readers of an answer's line share of
// model/testdata/cases/ask-answer-lines.json, the table model.AskAnswer.Line and each of its
// readers answer alike: one row's schema (Case) and the table's decoder (Read).
// No production code imports it.
package answercases

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Case is one row of the shared answer cases: an answer's labels and text, each as the row
// writes it, null where the answer holds none, each decoded too, and the one line
// model.AskAnswer.Line renders the answer as.
type Case struct {
	Name string
	// Selected and Text are the row's labels and text as it writes them, for a test that stores
	// them as a row or a payload holds them: a null rides as null.
	Selected json.RawMessage
	Text     json.RawMessage
	// Labels and Written are the two decoded: nil where the row writes null.
	Labels  []string
	Written *string
	Line    string
}

// Read decodes the table at path, which the calling test names relative to its own
// package directory. It fails t where the file cannot be read or does not decode, where a row
// holds a field no Case names or leaves out selected or text (each row names both, null
// where the answer holds none), where selected is no list of strings or text no string, and where
// the table holds no row.
func Read(t testing.TB, path string) []Case {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the answer cases: %v", err)
	}
	var rows []struct {
		Name     string          `json:"name"`
		Selected json.RawMessage `json:"selected"`
		Text     json.RawMessage `json:"text"`
		Line     *string         `json:"line"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil || len(rows) == 0 {
		t.Fatalf("read %d answer cases from %s: %v", len(rows), path, err)
	}
	cases := make([]Case, 0, len(rows))
	for _, row := range rows {
		if row.Selected == nil || row.Text == nil || row.Line == nil {
			t.Fatalf("%s: the row leaves out selected, text or line; each row names all three, null where the answer holds no labels or no text", row.Name)
		}
		c := Case{Name: row.Name, Selected: row.Selected, Text: row.Text, Line: *row.Line}
		if err := json.Unmarshal(row.Selected, &c.Labels); err != nil {
			t.Fatalf("%s: the selected %s is no list of labels: %v", row.Name, row.Selected, err)
		}
		if err := json.Unmarshal(row.Text, &c.Written); err != nil {
			t.Fatalf("%s: the text %s is no string: %v", row.Name, row.Text, err)
		}
		cases = append(cases, c)
	}
	return cases
}
