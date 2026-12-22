package model

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model/answercases"
)

// TestAnAnswerReadsAsOneLineByTheSharedCases reads the shared answer cases
// (testdata/cases/ask-answer-lines.json) through AskAnswer.Line: the labels and the text of each
// row read as the row's line. Each row is read twice: as the answer a Go caller builds, whose
// null selected is nil and whose null text is nil, and as the answer decoded from the row
// (UnmarshalJSON), as an ask's row and an event's payload are decoded, whose null selected is an
// empty list.
func TestAnAnswerReadsAsOneLineByTheSharedCases(t *testing.T) {
	for _, c := range answercases.Read(t, "testdata/cases/ask-answer-lines.json") {
		built := AskAnswer{Selected: c.Labels, Text: c.Written}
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
