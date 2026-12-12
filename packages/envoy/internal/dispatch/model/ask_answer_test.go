package model

import (
	"encoding/json"
	"os"
	"testing"
)

// TestAnAnswerReadsAsOneLineByTheSharedCases reads the shared answer cases
// (testdata/cases/ask-answer-lines.json) through AskAnswer.Line: the labels and the text of each
// row read as the row's line. Each row is read twice: as the answer a Go caller builds, whose
// null selected is nil and whose null text is nil, and as the answer decoded from the row
// (UnmarshalJSON), as an ask's row and an event's payload are decoded, whose null selected is an
// empty list.
func TestAnAnswerReadsAsOneLineByTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/cases/ask-answer-lines.json")
	if err != nil {
		t.Fatalf("read the answer cases: %v", err)
	}
	var cases []struct {
		Name     string          `json:"name"`
		Selected json.RawMessage `json:"selected"`
		Text     json.RawMessage `json:"text"`
		Line     string          `json:"line"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d answer cases: %v", len(cases), err)
	}
	for _, c := range cases {
		if c.Selected == nil || c.Text == nil {
			t.Fatalf("%s: the row names no selected or no text; each row names both, null where the answer holds none", c.Name)
		}
		var built AskAnswer
		if err := json.Unmarshal(c.Selected, &built.Selected); err != nil {
			t.Fatalf("%s: the selected %s is no list of labels: %v", c.Name, c.Selected, err)
		}
		if err := json.Unmarshal(c.Text, &built.Text); err != nil {
			t.Fatalf("%s: the text %s is no string: %v", c.Name, c.Text, err)
		}
		stored, err := json.Marshal(map[string]json.RawMessage{"user": json.RawMessage(`"bob"`), "selected": c.Selected, "text": c.Text})
		if err != nil {
			t.Fatalf("%s: encode the answer: %v", c.Name, err)
		}
		var decoded AskAnswer
		if err := json.Unmarshal(stored, &decoded); err != nil {
			t.Fatalf("%s: decode the answer %s: %v", c.Name, stored, err)
		}
		for _, read := range []struct {
			how    string
			answer AskAnswer
		}{{"built", built}, {"decoded from " + string(stored), decoded}} {
			if got := read.answer.Line(); got != c.Line {
				t.Errorf("%s: the answer %s reads %q, want %q", c.Name, read.how, got, c.Line)
			}
		}
	}
}
