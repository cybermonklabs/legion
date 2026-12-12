package refs

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnAnswerPartReadsTheSharedAnswerCases reads the shared answer cases
// (packages/envoy/internal/dispatch/model/testdata/cases/ask-answer-lines.json) through AskParts:
// an ask whose row holds each row's answer, decoded as scanAskForParts decodes the row's answer
// column, has an answer part after its question whose text is the row's line, and whose identity
// hash is salted with the part's type and the answerer, so the text and the hash its index
// stores are the line's.
func TestAnAnswerPartReadsTheSharedAnswerCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../model/testdata/cases/ask-answer-lines.json")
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
