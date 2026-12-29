package route

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestDispatchLaneNamesOnlyItsDirectRecipient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		want          []string
	}{
		{"named-session", "notifications.dispatch.agent.ACME.ses_a", []string{"ses_a"}},
		{"other-session", "notifications.dispatch.agent.ACME.ses_c", nil},
		{"missing-project", "notifications.dispatch.agent.ses_a", nil},
		{"extra-token", "notifications.dispatch.agent.ACME.ses_a.extra", nil},
		{"invalid-project", "notifications.dispatch.agent.bad.ses_a", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a")
			w.list("ses_b", "notifications.dispatch.>", "notifications.>")
			m := w.message(row.subject, envelope("notifications.team.forged"))
			v := w.apply(m)
			if got := copied(v); !slices.Equal(got, row.want) {
				t.Fatalf("Dispatch lane direct copies = %v, want %v", got, row.want)
			}
			if len(v.Copies) == 1 && bodyOf(t, v.Copies[0]).OriginSubject != row.subject {
				t.Fatalf("Dispatch lane lost its stored subject: %+v", v.Copies[0])
			}
		})
	}
}

func TestRecipientCutPrecedesTheSizeDecision(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	cut := envelope(subject, "payload", `{"text":"visible"}`)
	w.vis.answers["ses_a"], w.vis.cut["ses_a"] = Cut, cut
	v := w.apply(w.message(subject, paddedTo(t, subject, maxFinishedBody+1)))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("recipient cut became too_large: %+v", v.Copies)
	}
	body, err := native.DecodeCopyBody(v.Copies[0].Kind, v.Copies[0].Body)
	if err != nil || body.Body != string(cut) || body.OriginProject != "ACME" {
		t.Fatalf("recipient cut was not kept in stored copy: %+v, %v", body, err)
	}
}

func TestStoredCopyKeepsTheFullBodyBoundBesidesItsOtherFields(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	data := paddedTo(t, subject, maxFinishedBody, "mention_dedupe_keys", map[string]string{"ses_b": "mention-b"})
	v := w.apply(w.message(subject, data))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("full-bound body became too_large: %+v", v.Copies)
	}
	copy := v.Copies[0]
	body, err := native.DecodeCopyBody(copy.Kind, copy.Body)
	if err != nil || body.Body != string(data) || body.OriginProject != "ACME" || body.MentionDedupeKeys["ses_b"] != "mention-b" || len(copy.Body) <= int(maxFinishedBody) {
		t.Fatalf("full-bound stored body lost fields: bytes=%d body-bytes=%d origin=%q mentions=%v error=%v", len(copy.Body), len(body.Body), body.OriginProject, body.MentionDedupeKeys, err)
	}
	encoded, err := body.Encode(copy.Kind)
	if err != nil || !bytes.Equal(encoded, copy.Body) {
		t.Fatalf("stored full-bound body changed on round trip: %v", err)
	}
}

func TestHandoverMessageKeepsNumericSince(t *testing.T) {
	t.Parallel()
	assertStoredPayload(t, `{"type":"handover","since":1798000000123}`, `"since":1798000000123`)
}

func TestWaitingMessageKeepsSinceAndTopics(t *testing.T) {
	t.Parallel()
	assertStoredPayload(t, `{"type":"waiting","since":1798000000456,"topics":["notifications.team.alpha","notifications.team.beta"]}`, `"since":1798000000456`, `"topics":["notifications.team.alpha","notifications.team.beta"]`)
}

func assertStoredPayload(t *testing.T, payload string, fields ...string) {
	t.Helper()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	data := envelope(subject, "payload", payload)
	v := w.apply(w.message(subject, data))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("named-field copy: copies %+v, want one message", v.Copies)
	}
	body := bodyOf(t, v.Copies[0])
	if body.OriginProject != "ACME" || body.Body != string(data) {
		t.Fatalf("named-field copy lost origin_project or stored text: origin=%q body=%s", body.OriginProject, body.Body)
	}
	var stored struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal([]byte(body.Body), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Payload != payload {
		t.Fatalf("stored copy changed payload: %s, want %s", stored.Payload, payload)
	}
	for _, field := range fields {
		if !strings.Contains(stored.Payload, field) {
			t.Fatalf("stored copy lost field %s: %s", field, stored.Payload)
		}
	}
}

func TestCopyCodecRefusesMissingOrMalformedOriginProject(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	v := w.apply(w.message(subject, envelope(subject)))
	for _, raw := range []string{
		strings.Replace(string(v.Copies[0].Body), `"origin_project":"ACME"`, `"origin_project":"acme"`, 1),
		strings.Replace(string(v.Copies[0].Body), `,"origin_project":"ACME"`, "", 1),
	} {
		if _, err := native.DecodeCopyBody(KindMessage, []byte(raw)); err == nil {
			t.Fatalf("copy body accepted malformed origin_project: %s", raw)
		}
	}
}

func TestTooLargeWordKeepsOnlyASafeSummary(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	for _, row := range []struct {
		name, topic, summary, source string
	}{
		{"same-project", "notifications.dispatch.project.ACME.renamed", "a summary", "agent"},
		{"other-project", "notifications.dispatch.project.OTHER.renamed", "", "agent"},
		{"unreadable-projects", "notifications.dispatch.project.ACME.renamed", "", "dispatch"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", subject)
			v := w.apply(w.message(subject, paddedTo(t, subject, maxFinishedBody+1, "topic", row.topic, "source", row.source)))
			if len(v.Copies) != 1 || v.Copies[0].Kind != KindTooLarge {
				t.Fatalf("too_large summary: copies %+v, want one word", v.Copies)
			}
			body, err := native.DecodeCopyBody(KindTooLarge, v.Copies[0].Body)
			if err != nil || body.OriginProject != "ACME" {
				t.Fatalf("too_large word lost origin_project: %+v, %v", body, err)
			}
			got, _ := wordPayload(t, readWord(t, body.Body))["payload_summary"].(string)
			if got != row.summary {
				t.Fatalf("too_large summary = %q, want %q", got, row.summary)
			}
		})
	}
}

func TestCopyCodecHoldsTheFullBodyBoundAndNoMore(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("a", 64)
	body := native.CopyBody{FirstAt: 1, PublicationDigest: digest, Publisher: native.CopyPublisherAgent, MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.team.alpha", OriginProject: "", Body: strings.Repeat("x", maxFinishedBody-2)}
	encoded, err := body.Encode(KindMessage)
	if err != nil || len(encoded) <= maxFinishedBody {
		t.Fatalf("copy codec refused the full body bound beside its other fields: bytes=%d err=%v", len(encoded), err)
	}
	body.Body += "x"
	if _, err := body.Encode(KindMessage); err == nil {
		t.Fatal("copy codec accepted a JSON-string body one byte past the bound")
	}
}

func TestGapCodecUsesOnlyItsLostNumberAndRequiresItsHeaders(t *testing.T) {
	t.Parallel()
	gap := native.FanoutGap{Reason: native.FanoutGapLogLost, LastLostLogSeq: 50, Since: 123}
	body, err := gap.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"reason":"log_lost","last_lost_log_seq":"50","since":123}` {
		t.Fatalf("gap number field = %s", body)
	}
	for _, raw := range []string{
		`{"reason":"log_lost","last_lost_log_seq":"50","since":"123"}`,
		`{"reason":"log_lost","last_lost_log_seq":"50"}`,
		`{"reason":"log_lost","last_lost_log_seq":50,"since":123}`,
		`{"reason":"subagent_mail_before_list","last_lost_log_seq":"50","since":123}`,
	} {
		if _, err := native.DecodeFanoutGap([]byte(raw)); err == nil {
			t.Fatalf("gap codec accepted an invalid numeric or source field: %s", raw)
		}
	}
	for _, number := range []uint64{0, 50} {
		header := native.CopyHeader{MailboxID: "mailbox", LogID: "log", Change: 2, MessageID: strings.Repeat("a", 64), Kind: KindGap}
		lines, err := header.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := native.ParseCopyHeader(lines); err != nil || got != header {
			t.Fatalf("gap headers at lost number %d: %+v, %v", number, got, err)
		}
		for _, field := range []string{native.CopyHeaderChange, native.CopyHeaderLogID} {
			values := lines[field]
			delete(lines, field)
			if _, err := native.ParseCopyHeader(lines); err == nil {
				t.Fatalf("gap at lost number %d accepted missing %s", number, field)
			}
			lines[field] = []string{"bad value"}
			if _, err := native.ParseCopyHeader(lines); err == nil {
				t.Fatalf("gap at lost number %d accepted malformed %s", number, field)
			}
			lines[field] = values
		}
		gap.LastLostLogSeq = number
		encoded, err := gap.Encode()
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["last_lost_log_seq"]; present != (number != 0) {
			t.Fatalf("gap lost number presence = %t for %d", present, number)
		}
	}
}
