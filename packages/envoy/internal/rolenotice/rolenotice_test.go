package rolenotice_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	bodyBound      = 4096
	senderBound    = 128
	roleCap        = 128
	sourceEventCap = 128
	keyCap         = 256
	noticeIDCap    = 192
	mebibyte       = 1 << 20
	pastEveryCap   = 1 << 10
)

var (
	keptAt    = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	droppedAt = keptAt.Add(time.Hour)
	ones      = fill("a", mebibyte)
)

func fill(unit string, n int) string {
	s := strings.Repeat(unit, n/len(unit)+1)
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

func escaped(t testing.TB, s string) int {
	t.Helper()
	encoded, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal %q: %v", s, err)
	}
	return len(encoded) - 2
}

func cut(t testing.TB, v string, limit int) string {
	t.Helper()
	sum := sha256.Sum256([]byte(v))
	suffix := "…~sha256:" + hex.EncodeToString(sum[:])[:32]
	prefix := ""
	for end := range v {
		if escaped(t, v[:end])+escaped(t, suffix) <= limit {
			prefix = v[:end]
		}
	}
	if escaped(t, v)+escaped(t, suffix) <= limit {
		prefix = v
	}
	return prefix + suffix
}

func keyed(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:32]
}

type inputs struct {
	sender, role, eventID, summary, key, noticeID string
	naming, postID, issueKey, projectKey, slug    string
}

func inputsOf(naming string, size int) inputs {
	v := fill("<&\u2028\u0001", size)
	return inputs{
		sender: strings.Repeat("s", senderBound), role: v, eventID: v, summary: v, key: v, noticeID: v,
		naming: naming, postID: v, issueKey: v, projectKey: v, slug: v,
	}
}

func largestInputs(naming string) inputs {
	in := inputs{
		sender: strings.Repeat("s", senderBound), role: ones, eventID: ones, summary: ones, key: ones, noticeID: ones, naming: naming,
	}
	if naming == "issue" {
		in.postID, in.issueKey = strings.Repeat("<", 53), strings.Repeat("<", 54)
	} else {
		in.postID, in.projectKey, in.slug = strings.Repeat("<", 67), strings.Repeat("<", 13), strings.Repeat("<", 13)
	}
	return in
}

func longSenders() map[string]string {
	return map[string]string{
		"128":     strings.Repeat("a", 128),
		"253":     strings.Repeat("a", 253),
		"1905":    strings.Repeat("a", native.NativeSessionIDMaxBytes),
		"escaped": fill("<&\"\b", 253),
	}
}

func (in inputs) copy() contracts.Envelope {
	item := contracts.Envelope{EventID: in.eventID, Source: "agent", SourceSession: in.sender, PayloadSummary: in.summary}
	var event map[string]any
	switch in.naming {
	case "issue":
		event = map[string]any{"type": "comment.created", "issue_key": in.issueKey, "payload": map[string]string{"id": in.postID}}
	case "document":
		event = map[string]any{"type": "comment.created", "payload": map[string]string{"id": in.postID, "project_key": in.projectKey, "artifact_slug": in.slug}}
	default:
		return item
	}
	payload, err := jsonv2.Marshal(event)
	if err != nil {
		panic(err)
	}
	item.Source, item.Payload = "dispatch", string(payload)
	return item
}

func (in inputs) letter(refused bool) contracts.Envelope {
	return rolenotice.DeadLetter(rolenotice.Notice{
		Role: in.role, Copy: in.copy(), Key: in.key, KeptAt: keptAt, DroppedAt: droppedAt, Refused: refused,
	}, in.noticeID, in.noticeID)
}

func (in inputs) agentSubject() string { return "notifications.agent." + in.sender }

var outcomes = map[string]bool{"expired": false, "refused": true}

func body(t testing.TB, letter contracts.Envelope) []byte {
	t.Helper()
	encoded, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("marshal the letter: %v", err)
	}
	return encoded
}

func TestMebibyteFieldsKeepTheLettersBodyWithinItsBound(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		in  inputs
		ref string
	}{}
	for _, naming := range []string{"", "issue", "document"} {
		cases["every field past its cap, naming "+naming] = struct {
			in  inputs
			ref string
		}{in: inputsOf(naming, mebibyte)}
	}
	issue, document := largestInputs("issue"), largestInputs("document")
	cases["largest letter, issue"] = struct {
		in  inputs
		ref string
	}{issue, "dispatch://" + issue.issueKey + "/comment/" + issue.postID}
	cases["largest letter, document"] = struct {
		in  inputs
		ref string
	}{document, "dispatch://" + document.projectKey + "/artifact/" + document.slug + "/comment/" + document.postID}
	for name, c := range cases {
		for outcome, refused := range outcomes {
			t.Run(name+", "+outcome, func(t *testing.T) {
				t.Parallel()
				letter := c.in.letter(refused)
				if n := len(body(t, letter)); n > bodyBound {
					t.Errorf("the body is %d bytes, want at most %d", n, bodyBound)
				}
				if letter.Topic != c.in.agentSubject() || letter.SourceDedupeKey != "" {
					t.Errorf("the letter goes to %q with source_dedupe_key %q, want the sender's agent subject and no key", letter.Topic, letter.SourceDedupeKey)
				}
				if !strings.Contains(letter.Payload, c.ref) {
					t.Errorf("the letter names no reference %s, the largest a line renders whole:\n%s", c.ref, letter.Payload)
				}
			})
		}
	}
}

func TestALongSenderAddsOnlyItsIDToTheLettersBody(t *testing.T) {
	t.Parallel()
	in := inputsOf("", pastEveryCap)
	for name, sender := range longSenders() {
		for outcome, refused := range outcomes {
			long := in
			long.sender = sender
			letter := long.letter(refused)
			if got, want := len(body(t, letter)), len(body(t, in.letter(refused)))+escaped(t, sender)-senderBound; got != want {
				t.Errorf("sender %s, %s: the body is %d bytes, want %d after changing only the sender", name, outcome, got, want)
			}
			if letter.Topic != long.agentSubject() {
				t.Errorf("sender %s, %s: the topic is %q, want the sender's whole agent subject %q", name, outcome, letter.Topic, long.agentSubject())
			}
		}
	}
}

func TestTheSameNoticeBuildsTheSameBytes(t *testing.T) {
	t.Parallel()
	for _, naming := range []string{"", "issue", "document"} {
		for outcome, refused := range outcomes {
			in := inputsOf(naming, pastEveryCap)
			first := in.letter(refused)
			if !bytes.Equal(body(t, first), body(t, in.letter(refused))) {
				t.Errorf("naming %q, %s: two builds of one notice differ", naming, outcome)
			}
			if want := keyed(first.EventID); first.TraceID != want {
				t.Errorf("naming %q, %s: the trace id is %q, want %q, keyed on the letter's event id", naming, outcome, first.TraceID, want)
			}
		}
	}
}

func TestAFieldRendersWholeAtItsCapAndCutPastIt(t *testing.T) {
	t.Parallel()
	plain := inputs{sender: "ses_sender", role: "INFRA/tester", eventID: "01a26a0e", summary: "the first line", key: "a key", noticeID: "role-expired:01a26a0e:a7d4"}
	fields := map[string]struct {
		limit  int
		set    func(in *inputs, v string)
		shown  func(letter contracts.Envelope) string
		format string
	}{
		"role in the text": {
			roleCap, func(in *inputs, v string) { in.role = v },
			func(letter contracts.Envelope) string { return letter.Payload }, "you published to role %s.\n",
		},
		"role in the summary": {
			roleCap, func(in *inputs, v string) { in.role = v },
			func(letter contracts.Envelope) string { return letter.PayloadSummary }, "to role %s: ",
		},
		"source event id in the text": {
			sourceEventCap, func(in *inputs, v string) { in.eventID = v },
			func(letter contracts.Envelope) string { return letter.Payload }, "The event ID of the message is %s.\n",
		},
		"source event id": {
			sourceEventCap, func(in *inputs, v string) { in.eventID = v },
			func(letter contracts.Envelope) string { return letter.SourceEventID }, "%s",
		},
		"key": {
			keyCap, func(in *inputs, v string) { in.key = v },
			func(letter contracts.Envelope) string { return letter.Payload }, "The key of the message is %s. ",
		},
		"event id": {
			noticeIDCap, func(in *inputs, v string) { in.noticeID = v },
			func(letter contracts.Envelope) string { return letter.EventID }, "%s",
		},
		"dedupe key": {
			noticeIDCap, func(in *inputs, v string) { in.noticeID = v },
			func(letter contracts.Envelope) string { return letter.DedupeKey }, "%s",
		},
	}
	for field, f := range fields {
		for name, v := range map[string]string{
			"at the cap":                         strings.Repeat("a", f.limit),
			"one byte past the cap":              strings.Repeat("a", f.limit+1),
			"an escaped character at the cap":    strings.Repeat("a", f.limit-6) + "<",
			"an escaped character past the cap":  strings.Repeat("a", f.limit-5) + "<",
			"a multibyte rune across the cut":    strings.Repeat("a", f.limit-44) + "€" + strings.Repeat("a", 50),
			"a multibyte rune at the prefix end": strings.Repeat("a", f.limit-46) + "€" + strings.Repeat("a", 50),
		} {
			t.Run(field+" "+name, func(t *testing.T) {
				t.Parallel()
				in, want := plain, v
				f.set(&in, v)
				if escaped(t, v) > f.limit {
					want = cut(t, v, f.limit)
				}
				if !utf8.ValidString(want) || escaped(t, want) > f.limit {
					t.Fatalf("the test's own rendering %q is not rune-whole within %d bytes", want, f.limit)
				}
				if text, part := f.shown(in.letter(false)), fmt.Sprintf(f.format, want); !strings.Contains(text, part) {
					t.Errorf("no %q in:\n%s", part, text)
				}
			})
		}
	}
	t.Run("first line", func(t *testing.T) {
		t.Parallel()
		for runes, want := range map[int]string{160: strings.Repeat("é", 160), 161: strings.Repeat("é", 159) + "…"} {
			in := plain
			in.summary = strings.Repeat("é", runes)
			letter := in.letter(false)
			if !strings.Contains(letter.Payload, "The first line of the message is: "+want+"\n") {
				t.Errorf("a first line of %d runes is not named as %q:\n%s", runes, want, letter.Payload)
			}
		}
	})
	t.Run("dispatch post past the cap", func(t *testing.T) {
		t.Parallel()
		in := plain
		in.naming, in.postID, in.projectKey, in.slug = "document", strings.Repeat("<", 67), strings.Repeat("<", 17), strings.Repeat("<", 17)
		in.summary = "a summary only a quoted first line would hold"
		letter := in.letter(false)
		if strings.Contains(letter.Payload, "dispatch://") || strings.Contains(letter.Payload, in.postID) {
			t.Fatalf("a post whose copied parts pass the cap is named by its reference:\n%s", letter.Payload)
		}
		const unquoted = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."
		if !strings.Contains(letter.Payload, "\n"+unquoted+"\n") {
			t.Fatalf("a post whose copied parts pass the cap is not named by the line that names it by its event id alone, %q:\n%s", unquoted, letter.Payload)
		}
		if strings.Contains(letter.Payload, in.summary) || strings.Contains(letter.Payload, "The first line of the message is") {
			t.Fatalf("a post whose copied parts pass the cap is quoted:\n%s", letter.Payload)
		}
		if !strings.Contains(letter.Payload, "The event ID of the message is "+in.eventID+".\n") {
			t.Fatalf("the letter does not name the message by its event id:\n%s", letter.Payload)
		}
	})
}

func TestALetterShowsTheReasonItWasGiven(t *testing.T) {
	t.Parallel()
	in := inputs{
		sender: "ses_sender", role: "legion-infra-infra-12-architect", eventID: "01a26a0e-7c41-7d2f-9b8e-000000004901",
		summary: "design-approved on INFRA-12", key: "a key", noticeID: "0f3c9e1b7a5d4826913be7c0d2f4a681",
	}
	for outcome, refused := range outcomes {
		letter, other := in.letter(refused), in.letter(!refused)
		if err := letter.Validate(); err != nil {
			t.Errorf("the letter of a message %s is no valid envelope: %v", outcome, err)
		}
		for _, named := range []string{in.eventID, in.role, in.summary, in.key, keptAt.Format(time.RFC3339), droppedAt.Format(time.RFC3339)} {
			if !strings.Contains(letter.Payload, named) {
				t.Errorf("the letter of a message %s does not name %q:\n%s", outcome, named, letter.Payload)
			}
		}
		if letter.EventID != in.noticeID || letter.DedupeKey != in.noticeID {
			t.Errorf("the letter of a message %s carries event_id %q and dedupe_key %q, want %q whole", outcome, letter.EventID, letter.DedupeKey, in.noticeID)
		}
		if letter.PayloadSummary == other.PayloadSummary || letter.Payload == other.Payload {
			t.Errorf("the letter of a message %s reads as the other outcome's:\n%s\n%s", outcome, letter.PayloadSummary, letter.Payload)
		}
	}
}
