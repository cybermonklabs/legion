package outbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/answercases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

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
		payload, err := model.DecodeEventPayload("ask.answered", logged)
		if err != nil {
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
