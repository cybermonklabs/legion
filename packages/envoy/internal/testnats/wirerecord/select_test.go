//go:build unix

package wirerecord_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestSelectKeepsCausalRepliesWithoutSelectingOtherMuxTraffic(t *testing.T) {
	t.Parallel()
	steps := []wirerecord.StepSelection{{Name: "step 01 send", Tokens: []string{"fixed-event"}}}
	raw := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {
		{Connection: 1, Step: "startup", Direction: "client", Verb: "SUB", Subject: "_INBOX.Mux.*", SID: "1"},
		{Connection: 1, Step: "step 01 send", Direction: "client", Verb: "PUB", Subject: "notifications.agent.session", Reply: "_INBOX.Mux.First", Payload: "fixed-event"},
		{Connection: 1, Step: "step 01 send", Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.INFO.UNRELATED", Reply: "_INBOX.Mux.Timer"},
		{Connection: 1, Step: "step 01 send", Direction: "server", Verb: "MSG", Subject: "_INBOX.Mux.Timer", SID: "1", Payload: "timer"},
		{Connection: 1, Step: "step 01 send", Direction: "server", Verb: "MSG", Subject: "_INBOX.Mux.First", SID: "1", Payload: "ack"},
	}}}
	selected := wirerecord.Select(raw, steps)
	operations := selected.Programs["program"]
	if len(operations) != 2 || operations[0].Payload != "fixed-event" || operations[1].Payload != "ack" {
		t.Fatalf("selected unrelated traffic or lost a causal reply: %+v", operations)
	}
	for _, operation := range operations {
		if operation.Step != "step 01 send" {
			t.Fatalf("causal operation assigned to %q", operation.Step)
		}
	}
	head := raw
	head.Programs = map[string][]wirerecord.Operation{"program": append(append([]wirerecord.Operation{}, raw.Programs["program"]...), wirerecord.Operation{Connection: 1, Step: "step 02 other", Direction: "client", Verb: "PUB", Subject: "notifications.agent.session", Reply: "_INBOX.Mux.First", Payload: "fixed-event"})}
	if differences := wirerecord.CompareSteps(raw, head, steps, wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a delayed duplicate fixed-input publication was not counted")
	}
}

func TestSelectKeepsEveryCallOfAStepsProgram(t *testing.T) {
	t.Parallel()
	raw := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {
		{Connection: 2, Step: "step 02 register", Direction: "client", Verb: "CONNECT", Payload: `{"name":"consumers"}`},
		{Connection: 2, Step: "step 02 register", Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.INFO.WIRE", Reply: "_INBOX.New"},
		{Connection: 2, Step: "step 02 register", Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.INFO.WIRE", Reply: "_INBOX.New"},
	}}}
	selected := wirerecord.Select(raw, []wirerecord.StepSelection{{Name: "step 02 register", Programs: []string{"program"}}})
	if len(selected.Programs["program"]) != 3 {
		t.Fatalf("lost the step program's API calls: %+v", selected)
	}
}

func TestCompareStepsCountsUnclassifiedTraffic(t *testing.T) {
	t.Parallel()
	operation := wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: "unknown.operation", Payload: "fixed"}
	base := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation}}}
	head := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation, operation}}}
	if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a duplicate unclassified operation was silently summarized")
	}
	excluded := wirerecord.Excluded(base, nil)
	if len(excluded["program"]) != 1 || excluded["program"][0].Reason != "unclassified: no fixture token or request/reply link" {
		t.Fatalf("unclassified traffic mislabeled: %+v", excluded)
	}
}

func TestCompareStepsNeverSummarizesUnknownAPIs(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"$JS.API.STREAM.INFO.WIRE", "$JS.API.CONSUMER.MSG.NEXT.WIRE.intake"} {
		operation := wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: subject}
		base := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation}}}
		head := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {operation, operation}}}
		if differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{}); len(differences) == 0 {
			t.Errorf("unknown API %s was silently summarized", subject)
		}
	}
}
