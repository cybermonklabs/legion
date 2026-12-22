package outbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/answercases"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestAnAnsweredAsksSummaryReadsTheSharedAnswerCases reads the shared answer cases
// (packages/envoy/internal/dispatch/model/testdata/cases/ask-answer-lines.json) through
// payloadSummary: an ask.answered event whose answer holds each row's labels and text, as the
// answer route writes the payload (model.AskAnsweredEventPayload) and the outbox decodes it from
// the log, is summed up as its issue, its type and the row's line, the line cut to 120 runes and
// the whole flattened to one line and cut to 160, and as its issue and type alone where the line
// is empty. A row's null selected rides the payload as null, as an answer written before answers
// stored an empty list does.
func TestAnAnsweredAsksSummaryReadsTheSharedAnswerCases(t *testing.T) {
	t.Parallel()
	for _, c := range answercases.Read(t, "../model/testdata/cases/ask-answer-lines.json") {
		answer := model.AskAnswer{User: "bob", Selected: c.Labels, Text: c.Written}
		ask := model.Ask{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"),
			Question: "Which transport?", State: "answered", Answer: &answer,
		}
		logged, err := json.Marshal(model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")})
		if err != nil {
			t.Fatalf("%s: encode the payload: %v", c.Name, err)
		}
		var payload any
		if err := json.Unmarshal(logged, &payload); err != nil {
			t.Fatalf("%s: decode the payload %s: %v", c.Name, logged, err)
		}
		event := model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "bob"}, Payload: payload}

		want := "T-1 ask answered"
		if c.Line != "" {
			want += ": " + text.HeadRunes(c.Line, 120)
		}
		want = text.HeadRunes(strings.Join(strings.Fields(want), " "), 160)
		if got := payloadSummary(event, ""); got != want {
			t.Errorf("%s: the summary of an ask.answered event whose answer selects %s with the text %s = %q, want %q", c.Name, c.Selected, c.Text, got, want)
		}
	}
}
