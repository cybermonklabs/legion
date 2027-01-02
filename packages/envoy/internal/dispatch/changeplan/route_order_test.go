package changeplan_test

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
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
	options := map[string]string{}
	for _, question := range source.asked[0] {
		var offered map[string]string
		if err := json.Unmarshal(question.Criteria, &offered); err != nil {
			t.Fatal(err)
		}
		for name, said := range offered {
			options[name] = cmp.Or(options[name], said)
		}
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
	catalogue goingapi.Catalogue
	answers   map[string]agentloop.Decision
	asked     []map[string]agentloop.Question
}

func (s *recordedSource) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	s.asked = append(s.asked, questions)
	answers := map[string]agentloop.Decision{}
	for id, question := range questions {
		parent, _, _ := strings.Cut(id, ":kind:")
		answer, recorded := s.answers[parent]
		var offered map[string]string
		switch {
		case recorded && json.Unmarshal(question.Criteria, &offered) == nil && offered != nil:
			answer = s.folded(answer, offered)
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

func (s *recordedSource) folded(recorded agentloop.Decision, offered map[string]string) agentloop.Decision {
	probabilities := map[string]float64{}
	for name, p := range recorded.Probabilities {
		if _, apart := offered[name]; !apart {
			if operation, write := s.catalogue.Named(name); write {
				name = operation.Kind
			}
		}
		if _, held := offered[name]; held {
			probabilities[name] += p
		}
	}
	return recordedChoice(probabilities)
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

func TestTheFirstWriteAndEachLaterChangeAreReadByOneRule(t *testing.T) {
	t.Parallel()
	const (
		issueMessage = "POST /api/v2/issues/{key}/messages"
		issueComment = "POST /api/v2/issues/{key}/comments"
		documentAsk  = "POST /api/v2/artifacts/{id}/asks"
		documentText = "text of a document"
	)
	request := changeplan.Request{Words: "change the spec and pass it on", Page: going.Page{Issue: "DEMO-3", Project: "DEMO"}}
	for name, c := range map[string]struct {
		answer map[string]float64
		write  string
	}{
		"none likeliest, and the writes together more likely than none taken one and a half times": {
			answer: map[string]float64{"none": 0.38, issueMessage: 0.18, documentAsk: 0.12, issueComment: 0.10, "POST /api/v2/artifacts/{id}/reviews": 0.08,
				"POST /api/v2/artifacts/{id}/comments": 0.06, "POST /api/v2/issues/{key}/asks": 0.05, "POST /api/v2/agents/{session_id}/messages": 0.03},
			write: issueMessage,
		},
		"a write likeliest, and none taken one and a half times more likely than the writes together": {
			answer: map[string]float64{issueComment: 0.45, "none": 0.44, issueMessage: 0.11},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alone := &recordedSource{catalogue: realCatalogue(t), answers: map[string]agentloop.Decision{"route": recordedChoice(c.answer), "change:2": recordedChoice(c.answer)}}
			chosen, err := changeplan.ChooseOperations(t.Context(), alone, request, realCatalogue(t))
			if err != nil {
				t.Fatal(err)
			}
			if c.write == "" && len(chosen) != 0 || c.write != "" && (len(chosen) == 0 || chosen[0] != c.write) {
				t.Errorf("as the first write, %v chooses %v; want %q first", c.answer, chosen, c.write)
			}
			later := &recordedSource{catalogue: realCatalogue(t), answers: map[string]agentloop.Decision{
				"route":    recordedChoice(map[string]float64{documentText: 0.82, issueMessage: 0.05, "none": 0.02}),
				"change:2": recordedChoice(c.answer),
			}}
			chosen, err = changeplan.ChooseOperations(t.Context(), later, request, realCatalogue(t))
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(chosen, c.write); c.write != "" && !got {
				t.Errorf("as change 2, %v chooses %v; want %q kept, as it is for the first write", c.answer, chosen, c.write)
			}
			if c.write == "" && len(chosen) != 1 {
				t.Errorf("as change 2, %v chooses %v; want no second write, as there is no first", c.answer, chosen)
			}
			if asked := len(later.asked); asked != 2 {
				t.Errorf("%d calls; want the first write, then one call for every later change", asked)
			}
		})
	}
}
