package rolenotice_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	serviceBodyBound  = 4096
	listenerBodyBound = (16 << 10) - 1
	senderBound       = 128
	roleCap           = 128
	sourceEventCap    = 128
	keyCap            = 256
	sourceKeyCap      = 128
	modeCap           = 64
	noticeIDCap       = 192
	mebibyte          = 1 << 20
	pastEveryCap      = 1 << 10
	sequence          = math.MaxUint64
)

var (
	keptAt    = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	droppedAt = keptAt.Add(72 * time.Hour)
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
	sender, role, eventID, summary, key, mode, noticeID  string
	naming, postID, issueKey, projectKey, slug, reportTo string
}

var widestReport = "notifications.legion." + strings.Repeat("p", len("notifications.agent.")+senderBound-len("notifications.legion.")-len(".reports")) + ".reports"

func inputsOf(naming string, size int) inputs {
	v := fill("<&\u2028\u0001", size)
	return inputs{
		sender: strings.Repeat("s", senderBound), role: v, eventID: v, summary: v, key: v,
		mode: v, noticeID: v, naming: naming,
		postID: v, issueKey: v, projectKey: v, slug: v, reportTo: widestReport,
	}
}

func largestInputs(naming string) inputs {
	in := inputs{
		sender: strings.Repeat("s", senderBound), role: ones, eventID: ones, summary: ones, key: ones,
		mode: ones, noticeID: ones, naming: naming,
		reportTo: widestReport,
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

func (in inputs) notice(drop rolenotice.Drop) rolenotice.Notice {
	return rolenotice.Notice{Role: in.role, Copy: in.copy(), Key: in.key, KeptAt: keptAt, DroppedAt: droppedAt, Drop: drop}
}

func (in inputs) agentSubject() string { return "notifications.agent." + in.sender }

func (in inputs) ofNoProject() string { return "notifications.agent._." + in.sender }

type built struct {
	name    string
	service bool
	letter  contracts.Envelope
	msgID   string
}

func (b built) bodyBound() int {
	if b.service {
		return serviceBodyBound
	}
	return listenerBodyBound
}

var reasons = []rolenotice.Reason{rolenotice.Expired, rolenotice.DeliveryMode, rolenotice.KeyConflict, rolenotice.TooLarge, rolenotice.ForgedSource, rolenotice.RecipientRefused, "retired"}

func holders(reason rolenotice.Reason) []bool {
	if reason == rolenotice.Expired {
		return []bool{false, true}
	}
	return []bool{false}
}

func letters(in inputs) []built {
	var out []built
	n := in.notice(rolenotice.Drop{})
	for _, reason := range reasons {
		for _, holder := range holders(reason) {
			for _, forwarded := range []bool{false, true} {
				for _, unreadable := range []bool{false, true} {
					for _, mode := range []string{"", in.mode} {
						name := fmt.Sprintf("listener %s holder=%t forwarded=%t unreadable=%t mode=%t", reason, holder, forwarded, unreadable, mode != "")
						n.Drop = rolenotice.Drop{Reason: reason, Forwarded: forwarded, Former: forwarded, Unreadable: unreadable, Holder: holder, Mode: mode}
						letter, msgID := rolenotice.ListenerDeadLetter(n, sequence, in.reportTo)
						out = append(out, built{name, false, letter, msgID})
					}
				}
			}
		}
		n.Drop = rolenotice.Drop{Reason: reason}
		letter := rolenotice.ServiceDeadLetter(n, in.noticeID, in.noticeID)
		out = append(out, built{fmt.Sprintf("service %s", reason), true, letter, ""})
	}
	return out
}

func requireReport(t *testing.T, b built, in inputs, wantKey func(key string) bool) {
	t.Helper()
	topic, key := b.letter.Topic, b.letter.SourceDedupeKey
	if b.service {
		if want := in.ofNoProject(); topic != want || key != "" {
			t.Errorf("%s: the letter goes to %q with source_dedupe_key %q, want %q and no key", b.name, topic, key, want)
		}
		return
	}
	if topic != widestReport || !wantKey(key) {
		t.Errorf("%s: the letter goes to %q with source_dedupe_key %q, want the report subject and the key at its cap of %d bytes", b.name, topic, key, sourceKeyCap)
	}
}

func body(t testing.TB, letter contracts.Envelope) []byte {
	t.Helper()
	encoded, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("marshal the letter: %v", err)
	}
	return encoded
}

func TestMebibyteFieldsKeepEachLettersBodyWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, naming := range []string{"", "issue", "document"} {
		t.Run("naming "+naming, func(t *testing.T) {
			t.Parallel()
			in := inputsOf(naming, mebibyte)
			sum := sha256.Sum256([]byte(in.key))
			mark := "…~sha256:" + hex.EncodeToString(sum[:])[:32]
			for _, b := range letters(in) {
				if n, bound := len(body(t, b.letter)), b.bodyBound(); n > bound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, n, bound)
				}
				requireReport(t, b, in, func(key string) bool { return strings.HasSuffix(key, mark) && escaped(t, key) <= sourceKeyCap })
			}
		})
	}
	for _, naming := range []string{"issue", "document"} {
		t.Run("largest letter "+naming, func(t *testing.T) {
			t.Parallel()
			in := largestInputs(naming)
			ref := "dispatch://" + in.issueKey + "/comment/" + in.postID
			if naming == "document" {
				ref = "dispatch://" + in.projectKey + "/artifact/" + in.slug + "/comment/" + in.postID
			}
			largest := 0
			for _, b := range letters(in) {
				n := len(body(t, b.letter))
				largest = max(largest, n)
				if bound := b.bodyBound(); n > bound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, n, bound)
				}
				if !strings.Contains(b.letter.Payload, ref) {
					t.Errorf("%s: the letter names no reference %s, the largest a line renders whole:\n%s", b.name, ref, b.letter.Payload)
				}
				requireReport(t, b, in, func(key string) bool { return escaped(t, key) == sourceKeyCap })
			}
			t.Logf("the largest body is %d bytes", largest)
		})
	}
}

// A sender's id past 128 bytes lengthens the letter by what it adds and by nothing else, since the
// topic is the sender's whole agent subject.
func TestLongSendersAddOnlyTheirIDToEachLettersBody(t *testing.T) {
	t.Parallel()
	for name, sender := range longSenders() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := inputsOf("", pastEveryCap)
			in.reportTo = ""
			baseline := letters(in)
			in.sender = sender
			for i, b := range letters(in) {
				size := len(body(t, b.letter))
				growth := escaped(t, sender) - senderBound
				if want := len(body(t, baseline[i].letter)) + growth; size != want {
					t.Errorf("%s: the body is %d bytes, want %d after changing only the sender", b.name, size, want)
				}
				bound := b.bodyBound()
				if b.service {
					bound += max(0, growth)
				}
				if size > bound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, size, bound)
				}
				want := in.agentSubject()
				if b.service {
					want = in.ofNoProject()
				}
				if b.letter.Topic != want {
					t.Errorf("%s: the topic is %q, want the sender's whole agent subject %q", b.name, b.letter.Topic, want)
				}
			}
		})
	}
}

func TestTheSameNoticeBuildsTheSameBytes(t *testing.T) {
	t.Parallel()
	for _, naming := range []string{"", "issue", "document"} {
		in := inputsOf(naming, pastEveryCap)
		first, again := letters(in), letters(in)
		for i := range first {
			if !bytes.Equal(body(t, first[i].letter), body(t, again[i].letter)) || first[i].msgID != again[i].msgID {
				t.Fatalf("naming %q, %s: two builds of one notice differ", naming, first[i].name)
			}
			if want := keyed(first[i].letter.EventID); first[i].letter.TraceID != want {
				t.Fatalf("naming %q, %s: the trace id is %q, want %q, keyed on the letter's event id", naming, first[i].name, first[i].letter.TraceID, want)
			}
		}
	}
}

func TestAFieldRendersWholeAtItsCapAndCutPastIt(t *testing.T) {
	t.Parallel()
	plain := inputs{sender: "ses_sender", role: "INFRA/tester", eventID: "01a26a0e", summary: "the first line", key: "a key", noticeID: "role-expired:01a26a0e:a7d4"}
	type field struct {
		name  string
		limit int
		set   func(in *inputs, v string)
		drop  func(in inputs) rolenotice.Drop
		found func(t *testing.T, in inputs, n rolenotice.Notice, rendered string)
	}
	expired := func(inputs) rolenotice.Drop { return rolenotice.Drop{Reason: rolenotice.Expired} }
	holds := func(t *testing.T, letter contracts.Envelope, want string) {
		t.Helper()
		if !strings.Contains(letter.Payload, want) {
			t.Fatalf("the text holds no %q:\n%s", want, letter.Payload)
		}
	}
	listenerText := func(at string) func(*testing.T, inputs, rolenotice.Notice, string) {
		return func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence, in.reportTo)
			holds(t, listener, fmt.Sprintf(at, rendered))
		}
	}
	bothTexts := func(at string) func(*testing.T, inputs, rolenotice.Notice, string) {
		return func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			listenerText(at)(t, in, n, rendered)
			holds(t, rolenotice.ServiceDeadLetter(n, in.noticeID, in.noticeID), fmt.Sprintf(at, rendered))
		}
	}
	fields := []field{
		{"role", roleCap, func(in *inputs, v string) { in.role = v }, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			bothTexts("you published to role %s.\n")(t, in, n, rendered)
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence, in.reportTo)
			if want := "envoy.dead-letter." + rendered + "." + strconv.FormatUint(sequence, 10); listener.DedupeKey != want {
				t.Fatalf("the listener's dedupe key is %q, want %q", listener.DedupeKey, want)
			}
			if !strings.Contains(listener.PayloadSummary, "to role "+rendered+": ") {
				t.Fatalf("the summary %q names no role %q", listener.PayloadSummary, rendered)
			}
		}},
		{"source event id", sourceEventCap, func(in *inputs, v string) { in.eventID = v }, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			bothTexts("The event ID of the message is %s.\n")(t, in, n, rendered)
			if letter := rolenotice.ServiceDeadLetter(n, in.noticeID, in.noticeID); letter.SourceEventID != rendered {
				t.Fatalf("source_event_id is %q, want %q", letter.SourceEventID, rendered)
			}
		}},
		{"service key", keyCap, func(in *inputs, v string) { in.key = v }, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			holds(t, rolenotice.ServiceDeadLetter(n, in.noticeID, in.noticeID), fmt.Sprintf("The key of the message is %s. ", rendered))
		}},
		{"mode", modeCap, func(in *inputs, v string) { in.mode = v }, func(in inputs) rolenotice.Drop {
			return rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: in.mode}
		}, listenerText("does not take the delivery mode %s.")},
		{"source dedupe key", sourceKeyCap, func(in *inputs, v string) {
			in.key, in.sender, in.reportTo = v, "legion-daemon:INFRA", "notifications.legion.INFRA.reports"
		}, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			if listener, _ := rolenotice.ListenerDeadLetter(n, sequence, in.reportTo); listener.SourceDedupeKey != rendered || listener.Topic != in.reportTo {
				t.Fatalf("the listener's letter carries source_dedupe_key %q on %q, want %q on the report subject %q", listener.SourceDedupeKey, listener.Topic, rendered, in.reportTo)
			}
			if service := rolenotice.ServiceDeadLetter(n, in.noticeID, in.noticeID); service.SourceDedupeKey != "" || service.Topic != in.ofNoProject() {
				t.Fatalf("the role service's letter carries source_dedupe_key %q on %q, want none on the sender's agent subject of no project %q", service.SourceDedupeKey, service.Topic, in.ofNoProject())
			}
		}},
		{"service event id", noticeIDCap, func(in *inputs, v string) { in.noticeID = v }, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			if letter := rolenotice.ServiceDeadLetter(n, in.noticeID, "a dedupe key"); letter.EventID != rendered || letter.DedupeKey != "a dedupe key" {
				t.Fatalf("event_id %q and dedupe_key %q, want %q and the dedupe key given", letter.EventID, letter.DedupeKey, rendered)
			}
		}},
		{"service dedupe key", noticeIDCap, func(in *inputs, v string) { in.noticeID = v }, expired, func(t *testing.T, in inputs, n rolenotice.Notice, rendered string) {
			if letter := rolenotice.ServiceDeadLetter(n, "an event id", in.noticeID); letter.EventID != "an event id" || letter.DedupeKey != rendered {
				t.Fatalf("event_id %q and dedupe_key %q, want the event id given and %q", letter.EventID, letter.DedupeKey, rendered)
			}
		}},
	}
	for _, f := range fields {
		values := map[string]string{
			"at the cap":                         strings.Repeat("a", f.limit),
			"one byte past the cap":              strings.Repeat("a", f.limit+1),
			"an escaped character at the cap":    strings.Repeat("a", f.limit-6) + "<",
			"an escaped character past the cap":  strings.Repeat("a", f.limit-5) + "<",
			"a multibyte rune across the cut":    strings.Repeat("a", f.limit-44) + "€" + strings.Repeat("a", 50),
			"a multibyte rune at the prefix end": strings.Repeat("a", f.limit-46) + "€" + strings.Repeat("a", 50),
		}
		for name, v := range values {
			t.Run(f.name+" "+name, func(t *testing.T) {
				t.Parallel()
				in := plain
				f.set(&in, v)
				want := v
				if escaped(t, v) > f.limit {
					want = cut(t, v, f.limit)
				}
				if !utf8.ValidString(want) || escaped(t, want) > f.limit {
					t.Fatalf("the test's own rendering %q is not rune-whole within %d bytes", want, f.limit)
				}
				f.found(t, in, in.notice(f.drop(in)), want)
			})
		}
	}
	for name, wide := range map[string]struct{ sender, reportTo string }{
		"one byte wider than the agent subject":                   {plain.sender, "notifications.agent." + plain.sender + "x"},
		"as long as the agent subject, with an escaped character": {strings.Repeat("s", senderBound), strings.Replace(widestReport, "p", "<", 1)},
	} {
		t.Run("a report subject "+name, func(t *testing.T) {
			t.Parallel()
			in := plain
			in.sender, in.reportTo = wide.sender, wide.reportTo
			letter, _ := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), sequence, in.reportTo)
			if letter.Topic != in.agentSubject() || letter.SourceDedupeKey != "" {
				t.Fatalf("the letter goes to %q with source_dedupe_key %q, want the agent subject and no key", letter.Topic, letter.SourceDedupeKey)
			}
		})
	}
	t.Run("first line", func(t *testing.T) {
		t.Parallel()
		for runes, want := range map[int]string{160: strings.Repeat("é", 160), 161: strings.Repeat("é", 159) + "…"} {
			in := plain
			in.summary = strings.Repeat("é", runes)
			letter := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), in.noticeID, in.noticeID)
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
		letter := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), in.noticeID, in.noticeID)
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
	t.Run("long role", func(t *testing.T) {
		t.Parallel()
		in := plain
		in.role = strings.Repeat("r", roleCap+1)
		letter, msgID := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), sequence, "")
		seq := strconv.FormatUint(sequence, 10)
		if want := "envoy.dead-letter." + in.role + "." + seq; msgID != want || letter.EventID != keyed(want) {
			t.Fatalf("message id %q and event id %q, want %q and its keyed id, from the whole role", msgID, letter.EventID, want)
		}
		if want := "envoy.dead-letter." + cut(t, in.role, roleCap) + "." + seq; letter.DedupeKey != want {
			t.Fatalf("the dedupe key is %q, want %q, the role at its cap", letter.DedupeKey, want)
		}
	})
}

// The listener's letter of every drop it makes tells a forward Envoy did not confirm
// (Drop.Forwarded): its text with the flag set is not its text without it, so a sender learns that
// a session may hold the message. The summary of a message too large for the bus says that it is,
// and tells the forward too.
func TestEveryListenerDropTellsAForwardThatMayHaveReachedAHolder(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA/tester", eventID: "01a26a0e", summary: "the first line", key: "a key"}
	for _, reason := range []rolenotice.Reason{rolenotice.Expired, rolenotice.DeliveryMode, rolenotice.KeyConflict, rolenotice.TooLarge, rolenotice.ForgedSource} {
		for _, holder := range holders(reason) {
			told, _ := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: reason, Holder: holder, Forwarded: true}), sequence, "")
			untold, _ := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: reason, Holder: holder}), sequence, "")
			if told.Payload == untold.Payload {
				t.Errorf("%s with holder %t: a forwarded drop's text is its unforwarded text:\n%s", reason, holder, told.Payload)
			}
			if reason != rolenotice.TooLarge {
				continue
			}
			for forwarded, summary := range map[bool]string{true: told.PayloadSummary, false: untold.PayloadSummary} {
				if !strings.Contains(summary, "too large for the message bus") || strings.Contains(summary, "may have reached a holder") != forwarded {
					t.Errorf("%s with holder %t, forwarded %t: the summary is %q", reason, holder, forwarded, summary)
				}
			}
		}
	}
}

// One message dropped for each of the role service's two reasons, told by the listener and by the
// role service: every letter names the message, the role and the time Envoy dropped it, and the two
// reasons read differently in the summary and in the text. The role service's letter carries the
// event id and the dedupe key it was given whole, says that no read was recorded where the message
// expired, and never speaks of the listener's hour nor of the answer the listener gives a second
// send with the same key.
func TestALetterShowsTheReasonItWasGiven(t *testing.T) {
	t.Parallel()
	const eventID, dedupeKey = "0f3c9e1b7a5d4826913be7c0d2f4a681", "notice.role.5d1e3a7c9b0f2468a7d40c2e91f3b658"
	in := inputs{sender: "ses_sender", role: "legion-infra-infra-12-architect", eventID: "01a26a0e-7c41-7d2f-9b8e-000000004901", summary: "design-approved on INFRA-12", key: "a key"}
	writers := []struct {
		name    string
		service bool
		letter  func(rolenotice.Reason) contracts.Envelope
	}{
		{"the listener", false, func(reason rolenotice.Reason) contracts.Envelope {
			letter, _ := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: reason}), 9, "")
			return letter
		}},
		{"the role service", true, func(reason rolenotice.Reason) contracts.Envelope {
			return rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: reason}), eventID, dedupeKey)
		}},
	}
	for _, w := range writers {
		name := w.name + "'s letter"
		expired, refused := w.letter(rolenotice.Expired), w.letter(rolenotice.RecipientRefused)
		if !strings.Contains(refused.Payload, rolenotice.SendAgain(false, true)) {
			t.Errorf("%s of a refusal omits the advice for a message a session received:\n%s", name, refused.Payload)
		}
		for reason, letter := range map[rolenotice.Reason]contracts.Envelope{rolenotice.Expired: expired, rolenotice.RecipientRefused: refused} {
			if err := letter.Validate(); err != nil {
				t.Errorf("%s of %s is no valid envelope: %v", name, reason, err)
			}
			for _, named := range []string{in.eventID, in.role, "The first line of the message is: " + in.summary, "Envoy dropped the message at 2026-12-23T09:00:00Z."} {
				if !strings.Contains(letter.Payload, named) {
					t.Errorf("%s of %s does not name %q:\n%s", name, reason, named, letter.Payload)
				}
			}
			if !strings.Contains(letter.PayloadSummary, in.role) {
				t.Errorf("the summary of %s of %s names no role: %q", name, reason, letter.PayloadSummary)
			}
			if answered := strings.Contains(letter.Payload, "as it answered the first send"); answered == w.service {
				t.Errorf("%s of %s says that Envoy answers a second send as the first: %t, want %t:\n%s", name, reason, answered, !w.service, letter.Payload)
			}
			if !w.service {
				continue
			}
			if letter.EventID != eventID || letter.DedupeKey != dedupeKey {
				t.Errorf("%s of %s carries event_id %q and dedupe_key %q, want %q and %q whole", name, reason, letter.EventID, letter.DedupeKey, eventID, dedupeKey)
			}
			if said := strings.ToLower(letter.PayloadSummary + "\n" + letter.Payload); strings.Contains(said, "the hour") || strings.Contains(said, "its hour") {
				t.Errorf("%s of %s speaks of the listener's hour:\n%s\n%s", name, reason, letter.PayloadSummary, letter.Payload)
			}
		}
		if refused.PayloadSummary == expired.PayloadSummary || refused.Payload == expired.Payload {
			t.Errorf("%s of a refusal reads as its letter of an expiry:\n%s\n%s", name, refused.PayloadSummary, refused.Payload)
		}
		if w.service {
			for part, said := range map[string]string{"summary": expired.PayloadSummary, "text": expired.Payload} {
				if !strings.Contains(strings.ToLower(said), "no read was recorded") {
					t.Errorf("the %s of %s of an expiry does not say that no read was recorded:\n%s", part, name, said)
				}
			}
		}
	}
}

func TestTheRoleServicesLetterNames72HoursOnlyIfTheMessageWasKeptThatLong(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "ACME.reviewer", eventID: "01a26a0e-7c41-7d2f-9b8e-000000004901", summary: "a text", key: "a key"}
	const summary, text = "Envoy dropped your message to role ACME.reviewer: no read was recorded", "No read was recorded. " + rolenotice.ReadRole
	for _, row := range []struct {
		kept   time.Duration
		reason rolenotice.Reason
		long   bool
	}{
		{rolelease.CopyAge, rolenotice.Expired, true},
		{96 * time.Hour, rolenotice.Expired, true},
		{rolelease.CopyAge - 1, rolenotice.Expired, false},
		{time.Minute, rolenotice.Expired, false},
		{96 * time.Hour, rolenotice.RecipientRefused, false},
	} {
		n := in.notice(rolenotice.Drop{Reason: row.reason})
		n.DroppedAt = n.KeptAt.Add(row.kept)
		letter := rolenotice.ServiceDeadLetter(n, "an event id", "a dedupe key")
		if said := strings.Contains(letter.PayloadSummary+letter.Payload, "72 hours"); said != row.long {
			t.Errorf("the letter of %s after %s speaks of 72 hours: %t, want %t:\n%s\n%s", row.reason, row.kept, said, row.long, letter.PayloadSummary, letter.Payload)
		}
		if row.reason != rolenotice.Expired {
			continue
		}
		wantSummary, wantText := summary+".", "\n"+text+"\n"
		if row.long {
			wantSummary, wantText = summary+" in 72 hours.", "\nEnvoy kept the message for 72 hours. "+text+"\n"
		}
		if letter.PayloadSummary != wantSummary || !strings.Contains(letter.Payload, wantText) {
			t.Errorf("the letter after %s says\n%s\n%s\nwant the summary %q and the line %q", row.kept, letter.PayloadSummary, letter.Payload, wantSummary, wantText)
		}
	}
}

func TestMetadataSizeRefusalsKeepTheirCauseAndArrivalCertainty(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA/tester", eventID: "metadata-event", summary: "the first line", key: "a key"}
	for _, forwarded := range []bool{false, true} {
		metadata, key := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.TooLarge, Metadata: true, Forwarded: forwarded}), 9, "")
		origin, originKey := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.TooLarge, Forwarded: forwarded}), 9, "")
		if !strings.Contains(metadata.Payload, "required kept-copy identity metadata") || strings.Contains(metadata.Payload, "Envoy adds data to a message") {
			t.Fatalf("metadata refusal blames the origin header: %s", metadata.Payload)
		}
		if !strings.Contains(origin.Payload, "Envoy adds data to a message") || strings.Contains(origin.Payload, "identity metadata") {
			t.Fatalf("origin refusal lost its cause: %s", origin.Payload)
		}
		if strings.Contains(metadata.Payload, "An earlier forward attempt may have reached a holder.") != forwarded {
			t.Fatalf("metadata refusal lost arrival certainty: %s", metadata.Payload)
		}
		if key != originKey || metadata.EventID != origin.EventID || metadata.DedupeKey != origin.DedupeKey {
			t.Fatal("explaining metadata changed the dead letter's protocol identity")
		}
	}
}
