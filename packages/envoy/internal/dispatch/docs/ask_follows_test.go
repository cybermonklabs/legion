package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// If this test fails because it is brittle, delete it.
func TestAWithheldAnswerTakesBackItsRepairsEventAlone(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	text := strings.Repeat("word ", 4000)
	prose := strings.Repeat("word ", (pmdoc.MaxDocumentBytes-len(text)/2)/len("word "))
	tree, err := pmdoc.Parse(prose + "\n\n:::ask{#ask-0 urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	nodes, _ := askNodes(tree)
	block := nodes["ask-0"]
	if block == nil {
		t.Fatal("the document holds no ask block ask-0")
	}
	answered := model.Ask{ID: "ask-row-0", State: "answered",
		Answer: &model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: at}}
	if !askReadableWriteWithheld(answered, "")(block) {
		t.Fatal("writing the withheld answer changed nothing in the block")
	}
	before, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}

	var reconciled settlementReconciliation
	repaired := model.Event{Type: "block.repaired", Payload: model.BlockRepairedEventPayload{BlockID: "ask-0"}}
	if !reconciled.repairAskInStep(block, "ask-0", true, answered, "", &repaired) {
		t.Fatal("the repair writing the answer back changed nothing")
	}
	opening := settlementEvent{ask: &asks.Event{Event: model.Event{Type: "ask.opened"}}}
	reconciled.events = append(reconciled.events, opening)
	reconciled.withholdAnswersWithoutRoom(nil, "document", tree, before)
	if len(reconciled.events) != 1 || reconciled.events[0].ask != opening.ask {
		t.Fatalf("the reconciliation's events are %+v, want the ask.opened alone once the block.repaired of the withheld answer is dropped",
			reconciled.events)
	}
}
