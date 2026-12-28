package refs

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/answercases"
)

func TestAnAnswerPartReadsTheSharedAnswerCases(t *testing.T) {
	t.Parallel()
	for _, c := range answercases.Read(t, "../model/testdata/cases/ask-answer-lines.json") {
		column, err := json.Marshal(map[string]json.RawMessage{
			"user": json.RawMessage(`"bob"`), "selected": c.Selected, "text": c.Text, "at": json.RawMessage(`"2026-12-02T10:00:00Z"`),
		})
		if err != nil {
			t.Fatalf("%s: encode the answer: %v", c.Name, err)
		}
		var answer model.AskAnswer
		if err := json.Unmarshal(column, &answer); err != nil {
			t.Fatalf("%s: decode the answer column %s: %v", c.Name, column, err)
		}
		parts := AskParts(model.Ask{ID: "11111111-1111-4111-8111-111111111111", Question: "Which transport?", Answer: &answer})
		if len(parts) != 2 || parts[1].Type != AskAnswerPart {
			t.Fatalf("%s: AskParts of an ask answered %s = %+v, want its question and then its answer", c.Name, column, parts)
		}
		if parts[1].Text != c.Line {
			t.Errorf("%s: the answer part of an ask answered %s reads %q, want %q", c.Name, column, parts[1].Text, c.Line)
		}
		if want := itemblocks.Hash(AskAnswerPart + "\n" + "bob" + "\n" + c.Line); parts[1].Hash != want {
			t.Errorf("%s: the answer part's hash = %s, want %s, the hash of its type, its answerer and the line %q", c.Name, parts[1].Hash, want, c.Line)
		}
	}
}
