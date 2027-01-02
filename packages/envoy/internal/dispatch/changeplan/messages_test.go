//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	issueMessage    = "POST /api/v2/issues/{key}/messages"
	reviewAsked     = "Please review my suggestion."
	messageAloneSet = `{"members":{"body":"Text."},"page":"the page of issue DEMO-7","request":"ask the agent on DEMO-7 to review the spec",` +
		`"values":{"key":"DEMO-7"},"write":"Send a message to the session that holds the issue's claim."}`
)

var messageRoute = goingapi.Operation{Name: issueMessage, Method: "POST", Pattern: "/api/v2/issues/{key}/messages", Group: "issues", Row: "Message on",
	Words: map[string]string{"body": "message"}, Leaves: goingapi.LeavesSent, Description: "Send a message to the session that holds the issue's claim.",
	Body: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`)}

type messageWrites struct {
	heard
	written *[][2]string
}

func (m messageWrites) Write(ctx context.Context, system, input string) (string, error) {
	if !strings.HasPrefix(system, fillRules) {
		return m.heard.Write(ctx, system, input)
	}
	*m.written = append(*m.written, [2]string{system, input})
	return m.prose, nil
}

func plannedMessage(t *testing.T, source heard, words string) ([]string, [][2]string) {
	t.Helper()
	written := &[][2]string{}
	outcome, err := PlanChosen(t.Context(), messageWrites{heard: source, written: written}, Request{Words: words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}},
		listedCatalogue(t, messageRoute))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		t.Fatalf("no plan; the planner said %q", outcome.Question)
	}
	var changes []string
	for _, change := range outcome.Proposal.Changes {
		changes = append(changes, shownCall(t, change))
	}
	return changes, *written
}

func TestAMessageBesideASuggestionIsWrittenWithTheSuggestionsDocumentAndBlocks(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), `{"body":"`+reviewAsked+`"}`)
	source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:where"] = "block:3", "change", none
	source.choices["change:2"], source.choices["path:key"] = issueMessage, "DEMO-7"
	source.yes = map[string]bool{"touch:body": true}
	source.titles = scanWritten
	got, written := plannedMessage(t, source, "suggest in the spec of DEMO-7 that it is fast to read and to scan, and ask the agent on DEMO-7 to review it")
	if want := []string{scanSuggested, `POST DEMO-7/messages {"body":"` + reviewAsked + `"}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if len(written) != 1 {
		t.Fatalf("the writer was asked %d times; want once, for the message", len(written))
	}
	var input struct {
		Suggestions []struct {
			Head   string   `json:"head"`
			Blocks []string `json:"blocks"`
		} `json:"suggestions"`
	}
	if err := json.Unmarshal([]byte(written[0][1]), &input); err != nil {
		t.Fatal(err)
	}
	if len(input.Suggestions) != 1 || !strings.HasPrefix(input.Suggestions[0].Head, "Suggest a change in ") ||
		!slices.Equal(input.Suggestions[0].Blocks, []string{"Fast to read."}) {
		t.Errorf("the message's writer was given %s; want the suggestion of the same plan, with its document and the words of its block", written[0][1])
	}
	if !strings.Contains(written[0][0], `"suggestions"`) {
		t.Errorf("the message's writer was told %q; want words that say what the suggestions are", written[0][0])
	}
}

func TestAMessageIsWrittenWithWhatTheConversationCarriedOutBefore(t *testing.T) {
	t.Parallel()
	source := hearing(scripted{
		issues:  map[string]Issue{"DEMO-7": {Key: "DEMO-7", Project: "DEMO", Title: "Board columns"}},
		yes:     map[string]bool{"touch:body": true},
		choices: map[string]string{"route": issueMessage, "path:key": "DEMO-7"},
		notes:   &[]string{},
	}, `{"body":"`+reviewAsked+`"}`)
	written := &[][2]string{}
	request := Request{Words: "now ask the agent on DEMO-7 to review the suggestion", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}, Earlier: []Turn{
		{Words: "close DEMO-9", Dropped: true},
		{Words: "suggest in the spec of DEMO-7 that the order is saved"},
		{Words: "who works on DEMO-7?", Question: true, Reply: "Ben."},
		{Words: "make it say for each person", Done: true},
		{Words: "label DEMO-8 wontfix"},
	}}
	outcome, err := PlanChosen(t.Context(), messageWrites{heard: source, written: written}, request, listedCatalogue(t, messageRoute))
	if err != nil || outcome.Proposal == nil || len(*written) != 1 {
		t.Fatalf("the message was planned as %+v (%v) with %d drafts, want one plan of one draft", outcome, err, len(*written))
	}
	var input struct {
		CarriedOut []string `json:"carried_out"`
	}
	if err := json.Unmarshal([]byte((*written)[0][1]), &input); err != nil {
		t.Fatal(err)
	}
	if want := []string{"suggest in the spec of DEMO-7 that the order is saved", "make it say for each person"}; !slices.Equal(input.CarriedOut, want) {
		t.Errorf("the message's writer was given %q as carried out, want the approved request and its correction %q alone", input.CarriedOut, want)
	}
	if !strings.Contains((*written)[0][0], `"carried_out"`) {
		t.Errorf("the message's writer was told %q; want words that say what was carried out", (*written)[0][0])
	}
}

func TestAMessageAloneIsWrittenFromTheSameRequestAsBefore(t *testing.T) {
	t.Parallel()
	source := hearing(scripted{
		issues:  map[string]Issue{"DEMO-7": {Key: "DEMO-7", Project: "DEMO", Title: "Board columns"}},
		yes:     map[string]bool{"touch:body": true},
		choices: map[string]string{"route": issueMessage, "path:key": "DEMO-7"},
		notes:   &[]string{},
	}, `{"body":"Please review the spec."}`)
	got, written := plannedMessage(t, source, "ask the agent on DEMO-7 to review the spec")
	if want := []string{`POST DEMO-7/messages {"body":"Please review the spec."}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if len(written) != 1 {
		t.Fatalf("the writer was asked %d times; want once, for the message", len(written))
	}
	if written[0][0] != fillRules {
		t.Errorf("a message alone told its writer %q; want the words every write is written from", written[0][0])
	}
	if written[0][1] != messageAloneSet {
		t.Errorf("a message alone gave its writer\n%s\nwant, byte for byte,\n%s", written[0][1], messageAloneSet)
	}
}
