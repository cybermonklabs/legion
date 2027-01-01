package changeplan_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

type orderSource struct {
	changeplan.Source
	asked []map[string]agentloop.Question
}

func (s *orderSource) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	s.asked = append(s.asked, questions)
	answers := map[string]agentloop.Decision{}
	for id, question := range questions {
		answers[id] = agentloop.Decision{Type: question.Type, Choice: "none", Confidence: 1, Probabilities: map[string]float64{"none": 1}}
	}
	return answers, nil
}

func optionOrder(t *testing.T, criteria json.RawMessage) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(criteria)))
	if _, err := decoder.Token(); err != nil {
		t.Fatalf("read the options: %v", err)
	}
	var names []string
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			t.Fatalf("read an option: %v", err)
		}
		var said string
		if err := decoder.Decode(&said); err != nil {
			t.Fatalf("read the words of %v: %v", name, err)
		}
		names = append(names, name.(string))
	}
	return names
}

func TestTheChoiceOfAWriteHoldsNoneAndTheTextOfADocumentAtTheirMeasuredPlace(t *testing.T) {
	t.Parallel()
	const (
		nonePlace    = 45
		mostMeasured = 100
		measured     = "On 2026-12-31, with the sum of the writes weighed against none, the decision model chose the write of " +
			"465 of 483 eval runs when Go's sorted keys put none at place 85 of 86, and 478 when the options stood by group " +
			"with none at place 45, both with 86 options and with 100"
	)
	source := &orderSource{}
	if _, err := changeplan.ChooseOperations(t.Context(), source, changeplan.Request{Words: "close DEMO-1", Page: going.Page{Project: "DEMO"}}, realCatalogue(t)); err != nil {
		t.Fatal(err)
	}
	if len(source.asked) == 0 || source.asked[0]["route"].Criteria == nil {
		t.Fatalf("the chooser asked %v; want the choice of a write first", source.asked)
	}
	names := optionOrder(t, source.asked[0]["route"].Criteria)
	if len(names) < nonePlace+1 || names[nonePlace-1] != "none" || names[nonePlace] != "text of a document" {
		t.Errorf("none stands at place %d and the text of a document at %d of %d; want %d and %d. %s.",
			slices.Index(names, "none")+1, slices.Index(names, "text of a document")+1, len(names), nonePlace, nonePlace+1, measured)
	}
	if len(names) > mostMeasured {
		t.Errorf("the choice holds %d options; the most measured is %d. Measure the order with more options before you offer them. %s.",
			len(names), mostMeasured, measured)
	}
}

func TestAReviewIsOfferedAsThePersonsOwnVerdictAndAMessageAsWhatAsksAnotherToReview(t *testing.T) {
	t.Parallel()
	source := &orderSource{}
	if _, err := changeplan.ChooseOperations(t.Context(), source, changeplan.Request{Words: "ask the architect to review it", Page: going.Page{Issue: "DEMO-3", Project: "DEMO"}}, realCatalogue(t)); err != nil {
		t.Fatal(err)
	}
	if len(source.asked) == 0 || source.asked[0]["route"].Criteria == nil {
		t.Fatalf("the chooser asked %v; want the choice of a write first", source.asked)
	}
	var options map[string]string
	if err := json.Unmarshal(source.asked[0]["route"].Criteria, &options); err != nil {
		t.Fatal(err)
	}
	for name, first := range map[string]string{
		"POST /api/v2/artifacts/{id}/reviews": "Give your own verdict on a document (approve it, or ask for changes). ",
		"POST /api/v2/issues/{key}/messages":  "Ask or tell the agent of one issue something, for words that name the agent with its issue, such as the agent on OPS-5, the maintainer of DEMO-3 or whoever works on this, or that place the message on the issue",
	} {
		if !strings.HasPrefix(options[name], first) {
			t.Errorf("the option %s reads %q; want it to begin %q", name, options[name], first)
		}
	}
}

type recordedSource struct {
	changeplan.Source
	answers map[string]agentloop.Decision
	asked   []map[string]agentloop.Question
}

func (s *recordedSource) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	s.asked = append(s.asked, questions)
	answers := map[string]agentloop.Decision{}
	for id, question := range questions {
		answer, recorded := s.answers[id]
		switch {
		case recorded:
		case question.Type == "noul":
			answer = agentloop.Decision{Type: "noul", Noul: 0.1}
		default:
			answer = agentloop.Decision{Type: question.Type, Choice: "none", Confidence: 1, Probabilities: map[string]float64{"none": 1}}
		}
		answers[id] = answer
	}
	return answers, nil
}

func recordedChoice(probabilities map[string]float64) agentloop.Decision {
	best := ""
	for name, p := range probabilities {
		if best == "" || p > probabilities[best] {
			best = name
		}
	}
	return agentloop.Decision{Type: "choice", Choice: best, Confidence: probabilities[best], Probabilities: probabilities}
}

func TestAnUnsureJudgmentOfSeveralWritesStillAsksForTheNextWrite(t *testing.T) {
	t.Parallel()
	const issueMessage = "POST /api/v2/issues/{key}/messages"
	request := changeplan.Request{Words: "suggest moving the back-link to the top of this spec and ask the architect to review the suggestion",
		Page: going.Page{Issue: "DEMO-3", Project: "DEMO"}}
	route := recordedChoice(map[string]float64{"text of a document": 0.82, issueMessage: 0.05, "POST /api/v2/artifacts/{id}/comments": 0.03, "none": 0.02})
	later := map[string]agentloop.Decision{
		"change:2": recordedChoice(map[string]float64{issueMessage: 0.39, "POST /api/v2/issues/{key}/comments": 0.13, "none": 0.11}),
		"change:3": recordedChoice(map[string]float64{"none": 0.56, issueMessage: 0.18, "POST /api/v2/issues/{key}/comments": 0.07}),
		"change:4": recordedChoice(map[string]float64{"none": 0.73, issueMessage: 0.09, "POST /api/v2/issues/{key}/comments": 0.04}),
	}
	for name, c := range map[string]struct {
		several float64
		calls   int
		message bool
	}{
		"unsure, as handoff-03 was judged in its second try at d2cf28a88e8b": {several: 0.47, calls: 2, message: true},
		"clearly one write": {several: 0.2, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]agentloop.Decision{"route": route, "several": {Type: "noul", Noul: c.several}}
			for id, answer := range later {
				answers[id] = answer
			}
			source := &recordedSource{answers: answers}
			chosen, err := changeplan.ChooseOperations(t.Context(), source, request, realCatalogue(t))
			if err != nil {
				t.Fatal(err)
			}
			laterCalls := 0
			for _, questions := range source.asked {
				if _, held := questions["change:2"]; held {
					laterCalls++
				}
			}
			if got := 1 + laterCalls; got != c.calls {
				t.Errorf("several at %.2f makes %d calls for the writes; want %d", c.several, got, c.calls)
			}
			if slices.Contains(chosen, issueMessage) != c.message {
				t.Errorf("several at %.2f chooses %v; want the message on the issue chosen: %v", c.several, chosen, c.message)
			}
		})
	}
}
