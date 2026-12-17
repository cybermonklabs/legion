package reviewer

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

// markInstruction is a reader's instructions the tests own, which no text of markerRecord holds.
const markInstruction = "MARK-INSTRUCTION"

// instructionRules are the rule sets of the marker Rewrites: the reader's words are on, so the
// second part holds them.
var instructionRules = []RuleSet{RuleNoslop, RuleReaderWords}

// rewriteMarkers is a Rewrite of markerRecord with answer and instructions on an Anthropic
// stand-in, and answers the parts of the user turn and the system prompt of its one request.
func rewriteMarkers(t *testing.T, answer Answer, instructions string) ([]userPart, string) {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: asJSON(t, map[string]any{"body": "MARK-TEXT, again."})}})
	if _, err := Rewrite(t.Context(), anthropicModel(stand.URL, "rewriter"), instructionRules, markerRecord(), answer, instructions, nil); err != nil {
		t.Fatal(err)
	}
	requests := stand.Requests()
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d requests, want 1", len(requests))
	}
	p, err := prepare(PurposeRewrite, instructionRules, markerRecord(), extra{question: answer.Question, answer: answer.Text, instructions: instructions})
	if err != nil {
		t.Fatal(err)
	}
	return userParts(t, requests[0].Body), p.system
}

// The reader's instructions are in the second part once, after the reader's words, and the first
// part, which the prompt cache holds, is the same bytes as a call's without them.
func TestAMarkerInstructionAppearsOnceInTheSecondPart(t *testing.T) {
	with, _ := rewriteMarkers(t, Answer{}, markInstruction)
	without, _ := rewriteMarkers(t, Answer{}, "")
	if len(with) != 2 || len(without) != 2 {
		t.Fatalf("the user turns have %d and %d parts, want two each", len(with), len(without))
	}
	if with[0].text != without[0].text {
		t.Errorf("the first part with instructions:\n%s\nwant the first part without them:\n%s", with[0].text, without[0].text)
	}
	if got := strings.Count(with[0].text+with[1].text, markInstruction); got != 1 {
		t.Errorf("the input holds %s %d times, want once", markInstruction, got)
	}
	words, instruction := strings.Index(with[1].text, "MARK-READER-WORD"), strings.Index(with[1].text, markInstruction)
	if words < 0 || instruction < words {
		t.Errorf("the second part:\n%s\nwant %s after the reader's words", with[1].text, markInstruction)
	}
}

// A call with no instructions sends no block of them, and its system prompt is the one without
// the instructions' section; a call with them has a system prompt of its own that does not hold
// their words, which stay in the user message.
func TestNoInstructionSendsNoBlock(t *testing.T) {
	without, system := rewriteMarkers(t, Answer{}, "")
	joined := without[0].text
	if len(without) > 1 {
		joined += without[1].text
	}
	if strings.Contains(joined, "<reader_instructions") {
		t.Errorf("a call with no instructions sends:\n%s\nwant no instructions block", joined)
	}
	p, err := prepare(PurposeRewrite, instructionRules, markerRecord(), extra{})
	if err != nil {
		t.Fatal(err)
	}
	if joined != p.input || system != p.system {
		t.Errorf("a call with no instructions sends another message or system prompt than a call that names none")
	}
	_, instructed := rewriteMarkers(t, Answer{}, markInstruction)
	if instructed == system {
		t.Error("a call with instructions has the system prompt of a call without them")
	}
	if strings.Contains(instructed, markInstruction) {
		t.Errorf("the system prompt holds the reader's instructions %s", markInstruction)
	}
}

// The refine of a run with instructions carries them beside the writer's answer, both in the
// second part.
func TestTheRefineOfARunWithInstructionsCarriesThem(t *testing.T) {
	parts, _ := rewriteMarkers(t, Answer{Question: "What do you mean?", Text: "MARK-ANSWER"}, markInstruction)
	if len(parts) != 2 {
		t.Fatalf("the request's user turn has %d parts, want two", len(parts))
	}
	for _, marker := range []string{"MARK-ANSWER", markInstruction} {
		if strings.Count(parts[1].text, marker) != 1 || strings.Contains(parts[0].text, marker) {
			t.Errorf("%s is not in the second part once:\nfirst:\n%s\nsecond:\n%s", marker, parts[0].text, parts[1].text)
		}
	}
}
