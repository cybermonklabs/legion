package model

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/answercases"
)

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
