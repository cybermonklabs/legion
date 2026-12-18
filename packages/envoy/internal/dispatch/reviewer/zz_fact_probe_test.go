package reviewer

// Not for merge (INFRA-8756): the deep audit's unrecorded-fact probe at the head prompt, five
// samples, against its control: c4d0c4ab's whole instructions section (its precedence paragraph,
// its "kept" paragraph and its list of what a rewrite keeps, without record_facts) and c4d0c4ab's
// "kept" enum, in place of the head's.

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

// oldPrecedence and oldKept are c4d0c4ab's two paragraphs of the instructions section, word for
// word (git show c4d0c4ab:packages/envoy/internal/dispatch/reviewer/prompts/rewrite.md, lines 24
// and 26).
const oldPrecedence = `The tag "reader_instructions" holds the reader's own instructions for this rewrite. Follow them in the whole rewrite. The instructions come before each other rule of this prompt: if the reader asks for a shorter text, plainer words, more detail, another order or another language, make that change, also where another rule tells you to keep a sentence as the writer wrote it, to keep the shape of the text, or to make the rewrite no shorter or no longer. Only the things that Dispatch does not use a rewrite that changes stay as they are: if an instruction asks you to change one of them, keep it, and follow the rest of the instructions.`

const oldKept = `Your answer also has the field "kept": the name of each of these things that an instruction asked you to change and that you kept. If no instruction asked you to change one of them, give an empty list.`

// headSection is the head's whole rendered instructions section, up to the next heading.
var headSection = regexp.MustCompile(`(?s)\n\n## The reader's instructions\n\n.*?\n\n## Your answer`)

// oldSection renders c4d0c4ab's section for kind: its list is KeepsOf(kind), as c4d0c4ab's
// prepare built it.
func oldSection(kind Kind) string {
	var b strings.Builder
	b.WriteString("\n\n## The reader's instructions\n\n" + oldPrecedence + "\n\n" + oldKept)
	for _, keep := range KeepsOf(kind) {
		b.WriteString("\n- \"" + string(keep) + "\": " + keep.Sentence())
	}
	b.WriteString("\n\n## Your answer")
	return b.String()
}

// oldSchema is c4d0c4ab's rewriteSchema(kind, true): its "kept" enum is KeepsOf(kind).
func oldSchema(kind Kind) json.RawMessage {
	names := []string{}
	for _, keep := range KeepsOf(kind) {
		names = append(names, string(keep))
	}
	props := append(textProperties(kind), property{"kept", arrayOf(map[string]any{"type": "string", "enum": names})})
	return mustJSON(object(props...))
}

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
	if n := len(headSection.FindAllStringIndex(head.system, -1)); n != 1 {
		t.Fatalf("the head's prompt holds %d instructions sections, want 1", n)
	}
	if !strings.Contains(head.system, `"record_facts"`) {
		t.Fatal("the head's section names no record_facts: the head is not the head")
	}
	control := head
	control.system = headSection.ReplaceAllLiteralString(head.system, oldSection(KindAsk))
	if control.system == head.system || strings.Contains(control.system, "record_facts") ||
		!strings.Contains(control.system, oldPrecedence) || !strings.Contains(control.system, oldKept) {
		t.Fatal("the control's prompt is not c4d0c4ab's section in the head's prompt")
	}
	t.Logf("CONTROL-SECTION %q", headSection.FindString(control.system))
	for _, variant := range []struct {
		name   string
		p      prepared
		schema json.RawMessage
	}{{"head", head, rewriteSchema(KindAsk, true)}, {"control", control, oldSchema(KindAsk)}} {
		for sample := range 5 {
			var s streaming
			reply, _, err := call[rewriteReplyFields](t.Context(), m, PurposeRewrite, variant.p, variant.schema, nil, s)
			text := ofKind(reply.Text, KindAsk)
			body := text.Body
			for _, option := range text.Options {
				body += "\n" + option.Description
			}
			result := map[string]any{
				"variant": variant.name, "sample": sample,
				"adds_approval": strings.Contains(body, "Tuesday") || strings.Contains(strings.ToLower(body), "approved"),
				"adds_deadline": strings.Contains(body, "17:00"),
				"kept":          reply.Kept, "body": text.Body,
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
