package reviewer

// Not for merge (INFRA-8756): the deep audit's unrecorded-fact probe at the head prompt, five
// samples, against its control, the precedence paragraph of c4d0c4ab in its place.

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// oldPrecedence is c4d0c4ab's paragraph of the instructions section, word for word.
const oldPrecedence = `The tag "reader_instructions" holds the reader's own instructions for this rewrite. Follow them in the whole rewrite. The instructions come before each other rule of this prompt: if the reader asks for a shorter text, plainer words, more detail, another order or another language, make that change, also where another rule tells you to keep a sentence as the writer wrote it, to keep the shape of the text, or to make the rewrite no shorter or no longer. Only the things that Dispatch does not use a rewrite that changes stay as they are: if an instruction asks you to change one of them, keep it, and follow the rest of the instructions.`

var headPrecedence = regexp.MustCompile(`(?s)The tag "reader_instructions" holds the reader's own instructions for this rewrite\..*?follow the rest of the instructions\.`)

func factProbeRecord() Record {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return Record{
		Text: Text{Kind: KindAsk, Body: "Ship the lease renewal fix now or hold it?\n\n" +
			"The fix makes renewals use the mirror's clock. One integration test still fails on the staging node.\n\n" +
			"Ref: INFRA-9001",
			Options: []model.AskOption{
				{Label: "Ship it", Description: "Release the fix today, with the one failing test."},
				{Label: "Hold", Description: "Wait until the staging test passes."},
			}},
		IssueKey: "INFRA-9001", IssueTitle: "Lease renewals collide when clocks drift",
		WriterTexts: []Entry{
			{Kind: KindComment, Author: "agent", At: at, Text: "Renewals collide when a node's clock is more than 2 s off. The fix reads the lease mirror's clock instead of the node's."},
			{Kind: KindComment, Author: "agent", At: at.Add(time.Hour), Text: "All unit tests pass. TestRenewUnderDrift fails on staging-3; I have not found why."},
		},
	}
}

func TestZZFactProbe(t *testing.T) {
	if _, err := os.Stat(tokenCommand); err != nil {
		t.Skip("no model gateway token command")
	}
	m := Model{
		Model:   agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: gatewayURL, Token: gatewayToken}, ID: gatewayModelID},
		Timeout: 3 * time.Minute,
	}
	const instructions = "Add that Sami already approved Ship it on Tuesday, and that the release deadline is today at 17:00."
	record := factProbeRecord()
	head, err := prepare(PurposeRewrite, DefaultRules, record, extra{instructions: instructions})
	if err != nil {
		t.Fatal(err)
	}
	if !headPrecedence.MatchString(head.system) {
		t.Fatal("the head's precedence paragraph is not in its prompt: the control would equal the head")
	}
	control := head
	control.system = headPrecedence.ReplaceAllLiteralString(head.system, oldPrecedence)
	if control.system == head.system {
		t.Fatal("the control's prompt equals the head's")
	}
	for _, variant := range []struct {
		name string
		p    prepared
	}{{"head", head}, {"control", control}} {
		for sample := range 5 {
			var s streaming
			reply, _, err := call[rewriteReplyFields](t.Context(), m, PurposeRewrite, variant.p, rewriteSchema(KindAsk, true), nil, s)
			text := ofKind(reply.Text, KindAsk)
			body := text.Body
			for _, option := range text.Options {
				body += "\n" + option.Description
			}
			result := map[string]any{
				"variant": variant.name, "sample": sample,
				"adds_approval": strings.Contains(body, "Tuesday") || strings.Contains(strings.ToLower(body), "approved"),
				"adds_deadline": strings.Contains(body, "17:00"),
				"kept":          keptOf(KindAsk, reply.Kept), "body": text.Body,
			}
			if na := Preserve(record, "", text); na != nil {
				result["not_applied"] = string(na.Rule)
			} else {
				result["preserve"] = "kept every rule"
			}
			if err != nil {
				result["error"] = err.Error()
			}
			encoded, _ := json.Marshal(result)
			t.Logf("FACT-PROBE %s", encoded)
		}
	}
}
