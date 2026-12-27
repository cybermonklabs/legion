package rolenotice_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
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
)

const (
	bodyBound      = 4096
	senderBound    = 128
	roleCap        = 128
	holderCap      = 128
	sourceEventCap = 128
	keyCap         = 256
	sourceKeyCap   = 128
	modeCap        = 64
	noticeIDCap    = 192
	readStateCap   = 32
	pastEveryCap   = 4096
	mebibyte       = 1 << 20
	sequence       = math.MaxUint64
)

var (
	keptAt         = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	droppedAt      = keptAt.Add(time.Hour)
	sixes          = fill(sixfold, pastEveryCap)
	ones           = fill("a", pastEveryCap)
	widestOriginal = contracts.EnvelopeOriginalCopy{StreamID: strings.Repeat("s", native.StreamIDMaxBytes), Sequence: native.JSONSequenceMax}
)

const sixfold = "<&\u2028\u0001"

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
	sender, role, eventID, summary, key, holder, mode, readState, noticeID string
	naming                                                                 string
	postID, issueKey, projectKey, slug                                     string
	reportTo                                                               string
}

var widestReport = "notifications.legion." + strings.Repeat("p", len("notifications.agent.")+senderBound-len("notifications.legion.")-len(".reports")) + ".reports"

func cutInputs(naming, v string) inputs {
	return inputs{
		sender: strings.Repeat("s", senderBound), role: v, eventID: v, summary: v, key: v,
		holder: v, mode: v, readState: v, noticeID: v, naming: naming,
		postID: v, issueKey: v, projectKey: v, slug: v, reportTo: widestReport,
	}
}

func largestInputs(naming string) inputs {
	in := inputs{
		sender: strings.Repeat("s", senderBound), role: ones, eventID: ones, summary: ones, key: ones,
		holder: ones, mode: ones, readState: strings.Repeat("r", readStateCap), noticeID: ones, naming: naming,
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
	return rolenotice.Notice{Role: in.role, Copy: in.copy(), Key: in.key, KeptAt: &keptAt, DroppedAt: droppedAt, Drop: drop, ReportTo: in.reportTo}
}

type built struct {
	name   string
	letter contracts.Envelope
	msgID  string
}

var reasons = []rolenotice.Reason{rolenotice.Expired, rolenotice.DeliveryMode, rolenotice.KeyConflict, rolenotice.Lost, rolenotice.RecipientRefused, "retired"}

func letters(in inputs) []built {
	var out []built
	service := func(name string, n rolenotice.Notice) {
		letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
		if err != nil {
			panic(err)
		}
		out = append(out, built{name, letter, ""})
	}
	base := in.notice(rolenotice.Drop{})
	for _, reason := range reasons {
		for _, forwarded := range []bool{false, true} {
			for _, unreadable := range []bool{false, true} {
				for _, holder := range []string{"", in.holder} {
					for _, mode := range []string{"", in.mode} {
						for _, state := range []*string{nil, &in.readState} {
							n := base
							n.Drop = rolenotice.Drop{Reason: reason, Forwarded: forwarded, Unreadable: unreadable, Holder: holder, Mode: mode, ReadState: state}
							name := fmt.Sprintf("%s forwarded=%t unreadable=%t holder=%t mode=%t read_state=%t", reason, forwarded, unreadable, holder != "", mode != "", state != nil)
							listener, msgID, err := rolenotice.ListenerDeadLetter(n, sequence)
							if err != nil {
								panic(err)
							}
							out = append(out, built{"listener " + name, listener, msgID})
							originals := []*contracts.EnvelopeOriginalCopy{nil}
							if holder != "" && mode != "" {
								originals = append(originals, &widestOriginal)
							}
							for _, original := range originals {
								n.KeptAt, n.OriginalCopy = &keptAt, original
								service(fmt.Sprintf("service original_copy=%t %s", original != nil, name), n)
								if reason == rolenotice.Lost {
									n.KeptAt = nil
									service(fmt.Sprintf("service unknown kept original_copy=%t %s", original != nil, name), n)
								}
							}
						}
					}
				}
			}
		}
	}
	return out
}

func buildSets() map[string]inputs {
	sets := map[string]inputs{}
	for _, naming := range []string{"", "issue", "document"} {
		sets["naming "+naming] = cutInputs(naming, sixes)
	}
	for _, naming := range []string{"issue", "document"} {
		sets["largest letter "+naming] = largestInputs(naming)
	}
	for name, sender := range longSenders() {
		in := cutInputs("", sixes)
		in.sender, in.reportTo = sender, ""
		sets["sender "+name] = in
	}
	return sets
}

func body(t testing.TB, letter contracts.Envelope) []byte {
	t.Helper()
	encoded, err := json.Marshal(letter)
	if err != nil {
		t.Fatalf("marshal the letter: %v", err)
	}
	return encoded
}

func TestEveryFieldAtOneMebibyteKeepsTheBodyWithin4096Bytes(t *testing.T) {
	t.Parallel()
	for _, naming := range []string{"", "issue", "document"} {
		t.Run("naming "+naming, func(t *testing.T) {
			t.Parallel()
			sum := sha256.Sum256([]byte(sixes))
			mark := "…~sha256:" + hex.EncodeToString(sum[:])[:32]
			for _, b := range letters(cutInputs(naming, sixes)) {
				if n := len(body(t, b.letter)); n > bodyBound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, n, bodyBound)
				}
				key := b.letter.SourceDedupeKey
				if b.letter.Topic != widestReport || !strings.HasSuffix(key, mark) || escaped(t, key) > sourceKeyCap {
					t.Errorf("%s: the letter goes to %q with source_dedupe_key %q, want the report subject and the key cut within %d bytes", b.name, b.letter.Topic, key, sourceKeyCap)
				}
			}
		})
		t.Run("one mebibyte naming "+naming, func(t *testing.T) {
			t.Parallel()
			build := func(v string) [2]contracts.Envelope {
				in := cutInputs(naming, v)
				n := in.notice(rolenotice.Drop{Reason: rolenotice.DeliveryMode, Forwarded: true, Holder: in.holder, Mode: in.mode, ReadState: &in.readState})
				listener, _, err := rolenotice.ListenerDeadLetter(n, sequence)
				if err != nil {
					t.Fatal(err)
				}
				service, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
				if err != nil {
					t.Fatal(err)
				}
				return [2]contracts.Envelope{listener, service}
			}
			huge := fill(sixfold, mebibyte)
			sum := sha256.Sum256([]byte(huge))
			mark := "…~sha256:" + hex.EncodeToString(sum[:])[:32]
			short := build(sixes)
			for i, letter := range build(huge) {
				size, want := len(body(t, letter)), len(body(t, short[i]))
				if size != want || size > bodyBound || !strings.HasSuffix(letter.SourceDedupeKey, mark) {
					t.Errorf("fields of %d bytes give a body of %d bytes with source_dedupe_key %q, want the %d bytes that fields of %d give, within %d, and the whole key's hash",
						mebibyte, size, letter.SourceDedupeKey, want, pastEveryCap, bodyBound)
				}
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
				if n > bodyBound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, n, bodyBound)
				}
				if !strings.Contains(b.letter.Payload, ref) {
					t.Errorf("%s: the letter names no reference %s, the largest a line renders whole:\n%s", b.name, ref, b.letter.Payload)
				}
				if key := b.letter.SourceDedupeKey; b.letter.Topic != widestReport || escaped(t, key) != sourceKeyCap {
					t.Errorf("%s: the letter goes to %q with source_dedupe_key %q, want the report subject and the key at exactly %d bytes", b.name, b.letter.Topic, key, sourceKeyCap)
				}
			}
			t.Logf("the largest body is %d bytes", largest)
		})
	}
}

func TestALongSendersBodyStaysWithinMaxBody(t *testing.T) {
	t.Parallel()
	for name, sender := range longSenders() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := escaped(t, sender)
			bound := bodyBound + max(0, n-senderBound)
			if got := rolenotice.MaxBody(sender); got != bound {
				t.Fatalf("MaxBody of a sender json.Marshal writes in %d bytes = %d, want %d", n, got, bound)
			}
			in := cutInputs("", sixes)
			in.sender, in.reportTo = sender, ""
			for _, b := range letters(in) {
				if size := len(body(t, b.letter)); size > bound {
					t.Errorf("%s: the body is %d bytes, want at most MaxBody %d", b.name, size, bound)
				}
				if want := "notifications.agent." + sender; b.letter.Topic != want {
					t.Errorf("%s: the topic is %q, want the sender's whole agent subject %q", b.name, b.letter.Topic, want)
				}
			}
		})
	}
}

func TestTheDecoderRefusesABodyPastMaxBody(t *testing.T) {
	t.Parallel()
	for name, sender := range longSenders() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, kept := range []*time.Time{&keptAt, nil} {
				reason := rolenotice.Expired
				if kept == nil {
					reason = rolenotice.Lost
				}
				letter, err := rolenotice.ServiceDeadLetter(rolenotice.Notice{
					Role: "INFRA-7055/tester", Key: "a key",
					Copy:   contracts.Envelope{EventID: "01a26a0e-7c41-7d2f-9b8e-000000000042", Source: "agent", SourceSession: sender, PayloadSummary: "the first line"},
					KeptAt: kept, DroppedAt: droppedAt, Drop: rolenotice.Drop{Reason: reason},
				}, "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000042:a7d40c2e91f3b658")
				if err != nil {
					t.Fatal(err)
				}
				encoded, bound := body(t, letter), rolenotice.MaxBody(sender)
				if len(encoded) > bound {
					t.Fatalf("the letter is %d bytes, past MaxBody %d before any padding", len(encoded), bound)
				}
				atBound := append(encoded, bytes.Repeat([]byte(" "), bound-len(encoded))...)
				subject := contracts.KeptSessionSubjectPrefix + "INFRA." + sender
				got, err := rolenotice.DecodeSenderNotice(subject, atBound)
				if err != nil || got.EventID != letter.EventID || got.Topic != letter.Topic {
					t.Fatalf("the decoder of a notice of exactly MaxBody %d bytes = %+v, %v; want the letter", bound, got, err)
				}
				if _, err := rolenotice.DecodeSenderNotice(subject, append(atBound, ' ')); !errors.Is(err, rolenotice.ErrMalformed) {
					t.Fatalf("the decoder of a notice one byte past MaxBody %d = %v, want it refused as malformed", bound, err)
				}
			}
		})
	}
}

func TestTheSameNoticeBuildsTheSameBytes(t *testing.T) {
	t.Parallel()
	for name, in := range buildSets() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, again := letters(in), letters(in)
			for i := range first {
				if !bytes.Equal(body(t, first[i].letter), body(t, again[i].letter)) || first[i].msgID != again[i].msgID {
					t.Fatalf("%s: two builds of one notice differ", first[i].name)
				}
				if want := keyed(first[i].letter.EventID); first[i].letter.TraceID != want {
					t.Fatalf("%s: the trace id is %q, want %q, keyed on the letter's event id", first[i].name, first[i].letter.TraceID, want)
				}
			}
		})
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
		found func(t *testing.T, n rolenotice.Notice, noticeID, rendered string)
	}
	expired := func(inputs) rolenotice.Drop { return rolenotice.Drop{Reason: rolenotice.Expired} }
	inText := func(at string) func(*testing.T, rolenotice.Notice, string, string) {
		return func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			known := n
			known.KeptAt = &keptAt
			listener, _, err := rolenotice.ListenerDeadLetter(known, sequence)
			if err != nil {
				t.Fatal(err)
			}
			service, err := rolenotice.ServiceDeadLetter(n, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			for _, letter := range []contracts.Envelope{listener, service} {
				if !strings.Contains(letter.Payload, fmt.Sprintf(at, rendered)) {
					t.Fatalf("the text holds no %q:\n%s", fmt.Sprintf(at, rendered), letter.Payload)
				}
			}
		}
	}
	fields := []field{
		{"role", roleCap, func(in *inputs, v string) { in.role = v }, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			inText("you published to role %s.\n")(t, n, noticeID, rendered)
			known := n
			known.KeptAt = &keptAt
			listener, _, err := rolenotice.ListenerDeadLetter(known, sequence)
			if err != nil {
				t.Fatal(err)
			}
			if want := "envoy.dead-letter." + rendered + "." + strconv.FormatUint(sequence, 10); listener.DedupeKey != want {
				t.Fatalf("the listener's dedupe key is %q, want %q", listener.DedupeKey, want)
			}
			if !strings.Contains(listener.PayloadSummary, "to role "+rendered+": ") {
				t.Fatalf("the summary %q names no role %q", listener.PayloadSummary, rendered)
			}
		}},
		{"holder", holderCap, func(in *inputs, v string) { in.holder = v }, func(in inputs) rolenotice.Drop {
			return rolenotice.Drop{Reason: rolenotice.DeliveryMode, Holder: in.holder}
		}, inText("Session %s held the role.")},
		{"source event id", sourceEventCap, func(in *inputs, v string) { in.eventID = v }, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			inText("The event ID of the message is %s.\n")(t, n, noticeID, rendered)
			if letter, err := rolenotice.ServiceDeadLetter(n, noticeID); err != nil || letter.SourceEventID != rendered {
				t.Fatalf("source_event_id is %q, want %q", letter.SourceEventID, rendered)
			}
		}},
		{"key", keyCap, func(in *inputs, v string) { in.key = v }, expired, inText("The key of the message is %s. ")},
		{"key with an original copy", 131, func(in *inputs, v string) {
			in.key, in.sender, in.reportTo = v, "legion-daemon:INFRA", "notifications.legion.INFRA.reports"
		}, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			n.OriginalCopy = &widestOriginal
			inText("The key of the message is %s. ")(t, n, noticeID, rendered)
			with, err := rolenotice.ServiceDeadLetter(n, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			n.OriginalCopy = nil
			without, err := rolenotice.ServiceDeadLetter(n, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			with.OriginalCopy = contracts.EnvelopeOriginalCopy{}
			with.Payload = strings.Replace(with.Payload, "The key of the message is "+rendered+". ", "The key of the message is "+n.Key+". ", 1)
			if !bytes.Equal(body(t, with), body(t, without)) {
				t.Fatalf("the original copy changed more than the quoted key:\n%s\nwant\n%s", body(t, with), body(t, without))
			}
		}},
		{"mode", modeCap, func(in *inputs, v string) { in.mode = v }, func(in inputs) rolenotice.Drop {
			return rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: in.mode}
		}, inText("does not take the delivery mode %s.")},
		{"source dedupe key", sourceKeyCap, func(in *inputs, v string) {
			in.key, in.sender, in.reportTo = v, "legion-daemon:INFRA", "notifications.legion.INFRA.reports"
		}, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			known := n
			known.KeptAt = &keptAt
			listener, _, err := rolenotice.ListenerDeadLetter(known, sequence)
			if err != nil {
				t.Fatal(err)
			}
			service, err := rolenotice.ServiceDeadLetter(n, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			for _, letter := range []contracts.Envelope{listener, service} {
				if letter.SourceDedupeKey != rendered || letter.Topic != n.ReportTo {
					t.Fatalf("source_dedupe_key %q on %q, want %q on the report subject %q", letter.SourceDedupeKey, letter.Topic, rendered, n.ReportTo)
				}
			}
		}},
		{"service notice id", noticeIDCap, func(in *inputs, v string) { in.noticeID = v }, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			if letter, err := rolenotice.ServiceDeadLetter(n, noticeID); err != nil || letter.EventID != rendered || letter.DedupeKey != rendered {
				t.Fatalf("event_id %q and dedupe_key %q, want both %q", letter.EventID, letter.DedupeKey, rendered)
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
				n := in.notice(f.drop(in))
				f.found(t, n, in.noticeID, want)
				if f.name != "holder" && f.name != "mode" {
					n.KeptAt, n.Drop.Reason = nil, rolenotice.Lost
					f.found(t, n, in.noticeID, want)
				}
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
			n := in.notice(rolenotice.Drop{Reason: rolenotice.Expired})
			listener, _, err := rolenotice.ListenerDeadLetter(n, sequence)
			if err != nil {
				t.Fatal(err)
			}
			service, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
			if err != nil {
				t.Fatal(err)
			}
			for _, letter := range []contracts.Envelope{listener, service} {
				if letter.Topic != "notifications.agent."+in.sender || letter.SourceDedupeKey != "" {
					t.Fatalf("the letter goes to %q with source_dedupe_key %q, want the agent subject and no key", letter.Topic, letter.SourceDedupeKey)
				}
			}
		})
	}
	t.Run("read state", func(t *testing.T) {
		t.Parallel()
		for _, state := range []string{"", "unknown", "some-future-state", strings.Repeat("r", readStateCap), strings.Repeat("r", readStateCap-6) + "<",
			strings.Repeat("r", readStateCap+1), strings.Repeat("r", readStateCap-5) + "<"} {
			want := state
			if escaped(t, state) > readStateCap {
				want = "unknown"
			}
			for _, kept := range []*time.Time{&keptAt, nil} {
				n := plain.notice(rolenotice.Drop{Reason: rolenotice.Lost, ReadState: &state})
				n.KeptAt = kept
				letter, err := rolenotice.ServiceDeadLetter(n, plain.noticeID)
				if err != nil {
					t.Fatal(err)
				}
				if letter.ReadState == nil || *letter.ReadState != want {
					t.Errorf("a read state of %d escaped bytes renders as %v, want %q", escaped(t, state), letter.ReadState, want)
				}
			}
		}
	})
	t.Run("first line", func(t *testing.T) {
		t.Parallel()
		for runes, want := range map[int]string{160: strings.Repeat("é", 160), 161: strings.Repeat("é", 159) + "…"} {
			in := plain
			in.summary = strings.Repeat("é", runes)
			for _, kept := range []*time.Time{&keptAt, nil} {
				reason := rolenotice.Expired
				if kept == nil {
					reason = rolenotice.Lost
				}
				n := in.notice(rolenotice.Drop{Reason: reason})
				n.KeptAt = kept
				letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(letter.Payload, "The first line of the message is: "+want+"\n") {
					t.Errorf("a first line of %d runes is not named as %q:\n%s", runes, want, letter.Payload)
				}
			}
		}
	})
	t.Run("dispatch post past the cap", func(t *testing.T) {
		t.Parallel()
		in := plain
		in.naming, in.postID, in.projectKey, in.slug = "document", strings.Repeat("<", 67), strings.Repeat("<", 17), strings.Repeat("<", 17)
		in.summary = "a summary only a quoted first line would hold"
		letter, err := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), in.noticeID)
		if err != nil {
			t.Fatal(err)
		}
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
		letter, msgID, err := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), sequence)
		if err != nil {
			t.Fatal(err)
		}
		seq := strconv.FormatUint(sequence, 10)
		if want := "envoy.dead-letter." + in.role + "." + seq; msgID != want || letter.EventID != keyed(want) {
			t.Fatalf("message id %q and event id %q, want %q and its keyed id, from the whole role", msgID, letter.EventID, want)
		}
		if want := "envoy.dead-letter." + cut(t, in.role, roleCap) + "." + seq; letter.DedupeKey != want {
			t.Fatalf("the dedupe key is %q, want %q, the role at its cap", letter.DedupeKey, want)
		}
	})
}

// A drop of every reason this build knows, with a holder named or not, tells a forward Envoy did
// not confirm (Drop.Forwarded): its text with the flag set is not its text without it, so a sender
// learns that a session may hold the message. A refusal is told too, since the session that
// refused it may be another than the one the unconfirmed forward went to. A reason this build does
// not know reads as an expiry without the qualifier, as the listener reads its claim.
func TestEveryKnownReasonTellsAForwardThatMayHaveReachedAHolder(t *testing.T) {
	t.Parallel()
	for _, reason := range []rolenotice.Reason{rolenotice.Expired, rolenotice.DeliveryMode, rolenotice.KeyConflict, rolenotice.Lost, rolenotice.RecipientRefused} {
		for _, holder := range []string{"", "ses_refuser"} {
			told := rolenotice.Drop{Reason: reason, Holder: holder, Forwarded: true}.Explanation()
			untold := rolenotice.Drop{Reason: reason, Holder: holder}.Explanation()
			if told == untold {
				t.Errorf("%s with holder %q: a forwarded drop's text is its unforwarded text:\n%s", reason, holder, told)
			}
		}
	}
}

const (
	byEventAlone = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."
	byReference  = ". Envoy names a comment or a message from Dispatch by its ID and its reference and quotes none of it, " +
		"because its author can edit or delete it. Read the reference to see the "
)

func TestALetterFromANamingIsTheWholeCopysLetter(t *testing.T) {
	t.Parallel()
	agent := func(summary string) contracts.Envelope {
		return contracts.Envelope{EventID: "evt-1", Source: "agent", SourceSession: "ses_sender", PayloadSummary: summary, Payload: "the whole message"}
	}
	dispatch := func(payload string) contracts.Envelope {
		return contracts.Envelope{EventID: "evt-1", Source: "dispatch", SourceSession: "ses_sender", PayloadSummary: "a summary no line quotes", Payload: payload}
	}
	longest, tooLong := strings.Repeat("c", 76), strings.Repeat("c", 77)
	for name, row := range map[string]struct {
		item contracts.Envelope
		want string
	}{
		"an agent message":            {agent("\n  the first line\nthe second"), "The first line of the message is: the first line"},
		"an agent message with a cut": {agent(strings.Repeat("é", 161)), "The first line of the message is: " + strings.Repeat("é", 159) + "…"},
		"an empty agent message":      {agent(""), "The first line of the message is: "},
		"an issue's comment": {
			dispatch(`{"type":"comment.created","issue_key":"INFRA-42","payload":{"id":"c-7"}}`),
			"The message is Dispatch comment c-7: dispatch://INFRA-42/comment/c-7" + byReference + "comment as it is now.",
		},
		"an issue's suggestion": {
			dispatch(`{"type":"suggestion.created","issue_key":"INFRA-42","payload":{"id":"s-7"}}`),
			"The message is Dispatch comment s-7: dispatch://INFRA-42/comment/s-7" + byReference + "comment as it is now.",
		},
		"an issue's message": {
			dispatch(`{"type":"message.created","issue_key":"INFRA-42","payload":{"id":"m-7"}}`),
			"The message is Dispatch message m-7: dispatch://INFRA-42/message/m-7" + byReference + "message as it is now.",
		},
		"a project document's comment": {
			dispatch(`{"type":"comment.created","payload":{"id":"c-8","project_key":"INFRA","artifact_slug":"design"}}`),
			"The message is Dispatch comment c-8: dispatch://INFRA/artifact/design/comment/c-8" + byReference + "comment as it is now.",
		},
		"the longest reference": {
			dispatch(`{"type":"comment.created","issue_key":"INFRA-42","payload":{"id":"` + longest + `"}}`),
			"The message is Dispatch comment " + longest + ": dispatch://INFRA-42/comment/" + longest + byReference + "comment as it is now.",
		},
		"a reference past the bound":    {dispatch(`{"type":"comment.created","issue_key":"INFRA-42","payload":{"id":"` + tooLong + `"}}`), byEventAlone},
		"a project document's message":  {dispatch(`{"type":"message.created","payload":{"id":"m-8","project_key":"INFRA","artifact_slug":"design"}}`), byEventAlone},
		"a post with no id":             {dispatch(`{"type":"comment.created","issue_key":"INFRA-42","payload":{}}`), byEventAlone},
		"an event that is no post":      {dispatch(`{"type":"ask.created","issue_key":"INFRA-42","payload":{"id":"a-1"}}`), byEventAlone},
		"a payload that does not parse": {dispatch("no json"), byEventAlone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			naming := contracts.NoticeNamingOf(row.item)
			if named, from := rolenotice.Named(row.item), rolenotice.NamedFrom(naming); named != row.want || from != row.want {
				t.Fatalf("the message is named %q, and from its naming %q; want %q", named, from, row.want)
			}
			whole := rolenotice.Notice{
				Role: "INFRA.reviewer", Copy: row.item, Key: "dk-1", KeptAt: &keptAt, DroppedAt: droppedAt,
				Drop: rolenotice.Drop{Reason: rolenotice.Lost, ReadState: new("unknown")},
			}
			stripped := whole
			stripped.Copy, stripped.Naming = contracts.Envelope{EventID: row.item.EventID, SourceSession: row.item.SourceSession}, &naming
			const noticeID = "role-expired:pub-1:0123456789abcdef0123456789abcdef"
			want, err := rolenotice.ServiceDeadLetter(whole, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := rolenotice.ServiceDeadLetter(stripped, noticeID)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body(t, got), body(t, want)) {
				t.Fatalf("the letter from the naming is\n%s\nwant the whole copy's\n%s", body(t, got), body(t, want))
			}
			if got.Topic != "notifications.agent.ses_sender" || got.SourceEventID != "evt-1" || !strings.Contains(got.Payload, "\n"+row.want+"\n") {
				t.Fatalf("the letter goes to %q about event %q and does not hold the line %q:\n%s", got.Topic, got.SourceEventID, row.want, got.Payload)
			}
		})
	}
}

func TestANamingPastItsBoundsKeepsTheBodyWithinMaxBody(t *testing.T) {
	t.Parallel()
	in := cutInputs("", sixes)
	for name, naming := range map[string]contracts.NoticeNaming{
		"summary":  {Form: contracts.NoticeNamingSummary, Summary: sixes},
		"issue":    {Form: contracts.NoticeNamingDispatchPost, PostKind: "comment", PostID: sixes, IssueKey: sixes},
		"document": {Form: contracts.NoticeNamingDispatchPost, PostKind: "comment", PostID: sixes, ProjectKey: sixes, ArtifactSlug: sixes},
		"unknown":  {Form: "later", Summary: sixes},
	} {
		n := in.notice(rolenotice.Drop{Reason: rolenotice.Lost, Forwarded: true, Holder: in.holder, ReadState: &in.readState})
		n.Naming = &naming
		for _, kept := range []*time.Time{&keptAt, nil} {
			n.KeptAt = kept
			letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
			if err != nil {
				t.Fatal(err)
			}
			if size := len(body(t, letter)); size > rolenotice.MaxBody(in.sender) {
				t.Errorf("%s: the body is %d bytes, want at most %d", name, size, rolenotice.MaxBody(in.sender))
			}
		}
	}
}

func TestASenderNoticeAnswersTheReasonItWasBuiltWith(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA.reviewer", eventID: "evt-1", summary: "the first line", key: "dk-1", noticeID: "role-expired:pub-1:0123456789abcdef0123456789abcdef"}
	quoting := in
	quoting.role = "reviewer: Envoy lost it and will not deliver it."
	subject := contracts.KeptSessionSubjectPrefix + "INFRA." + in.sender
	for _, reason := range []rolenotice.Reason{rolenotice.Expired, rolenotice.Lost, rolenotice.RecipientRefused} {
		for _, forwarded := range []bool{false, true} {
			for _, holder := range []string{"", "ses_holder"} {
				for _, state := range []*string{nil, new(""), new("unknown"), new("a-later-state")} {
					for _, from := range []inputs{in, quoting} {
						letter, err := rolenotice.ServiceDeadLetter(from.notice(rolenotice.Drop{Reason: reason, Forwarded: forwarded, Holder: holder, ReadState: state}), in.noticeID)
						if err != nil {
							t.Fatal(err)
						}
						if got, err := rolenotice.SenderNoticeReason(subject, body(t, letter)); err != nil || got != reason {
							t.Errorf("%s forwarded=%t holder=%q read_state=%t to role %q answers %q, %v", reason, forwarded, holder, state != nil, from.role, got, err)
						}
					}
				}
			}
		}
	}
	letter := func(drop rolenotice.Drop, change func(*contracts.Envelope)) []byte {
		built, err := rolenotice.ServiceDeadLetter(in.notice(drop), in.noticeID)
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(&built)
		}
		return body(t, built)
	}
	expired := rolenotice.Drop{Reason: rolenotice.Expired}
	holding := func(member string) []byte {
		return append([]byte(`{"original_copy":`+member+`,`), letter(expired, nil)[1:]...)
	}
	for name, row := range map[string]struct {
		subject string
		stored  []byte
	}{
		"a delivery mode's letter":            {subject, letter(rolenotice.Drop{Reason: rolenotice.DeliveryMode, Holder: "ses_holder"}, nil)},
		"a key conflict's letter":             {subject, letter(rolenotice.Drop{Reason: rolenotice.KeyConflict}, nil)},
		"a letter from another source":        {subject, letter(expired, func(e *contracts.Envelope) { e.Source = "agent" })},
		"a letter with an unrelated summary":  {subject, letter(expired, func(e *contracts.Envelope) { e.PayloadSummary = "Envoy lost it and will not deliver it." })},
		"an expiry with another's read state": {subject, letter(expired, func(e *contracts.Envelope) { e.ReadState = new("unknown") })},
		"a body that is no envelope":          {subject, []byte(`{"reason":"expired"}`)},
		"a body that does not parse":          {subject, []byte("expired")},
		"a subject that names no sender":      {contracts.KeptSessionSubjectPrefix + "INFRA", letter(expired, nil)},
		"a null original copy":                {subject, holding(`null`)},
		"an original copy with no sequence":   {subject, holding(`{"stream_id":"original"}`)},
		"an original copy with no stream":     {subject, holding(`{"sequence":42}`)},
	} {
		if got, err := rolenotice.SenderNoticeReason(row.subject, row.stored); got != "" || !errors.Is(err, rolenotice.ErrMalformed) {
			t.Errorf("%s answers %q, %v; want it refused as malformed", name, got, err)
		}
	}
}

func TestLostNoticeReaderAcceptsOldAndNewSummaries(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "reviewer: Envoy cannot deliver it.", eventID: "evt-original", summary: "the first line", key: "original-key", noticeID: "role-expired:pub-original:0123456789abcdef0123456789abcdef"}
	subject := contracts.KeptSessionSubjectPrefix + "INFRA." + in.sender
	for _, state := range []*string{nil, new(""), new("unknown"), new("a-later-state")} {
		for _, summary := range []string{"Envoy lost it and will not deliver it", "Envoy cannot deliver it"} {
			stateName := "absent"
			if state != nil {
				stateName = strconv.Quote(*state)
			}
			t.Run(summary+" read_state="+stateName, func(t *testing.T) {
				letter, err := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Lost, ReadState: state}), in.noticeID)
				if err != nil {
					t.Fatal(err)
				}
				letter.PayloadSummary = "Envoy dropped your message to role " + in.role + ": " + summary
				if state != nil {
					letter.PayloadSummary += ", and Envoy cannot tell whether a session read it first"
				}
				letter.PayloadSummary += "."
				encoded := body(t, letter)
				if reason, err := rolenotice.SenderNoticeReason(subject, encoded); err != nil || reason != rolenotice.Lost {
					t.Errorf("the retained lost notice answers %q, %v; want lost", reason, err)
				}
				decoded, err := rolenotice.DecodeSenderNotice(subject, encoded)
				if err != nil || decoded.EventID != in.noticeID || decoded.DedupeKey != in.noticeID ||
					decoded.SourceEventID != in.eventID || decoded.Topic != "notifications.agent."+in.sender {
					t.Fatalf("the retained notice lost its identity or route: %+v, %v", decoded, err)
				}
				for name, change := range map[string]func(*contracts.Envelope){
					"another read-state presence": func(e *contracts.Envelope) {
						e.ReadState = nil
						if state == nil {
							e.ReadState = new("")
						}
					},
					"another source":       func(e *contracts.Envelope) { e.Source = "agent" },
					"no notice prefix":     func(e *contracts.Envelope) { e.PayloadSummary = summary + "." },
					"an unfinished reason": func(e *contracts.Envelope) { e.PayloadSummary = strings.TrimSuffix(e.PayloadSummary, ".") },
				} {
					malformed := letter
					change(&malformed)
					if reason, err := rolenotice.SenderNoticeReason(subject, body(t, malformed)); reason != "" || !errors.Is(err, rolenotice.ErrMalformed) {
						t.Errorf("%s answers %q, %v; want malformed", name, reason, err)
					}
				}
			})
		}
	}
}

func TestLostNoticeWithoutKeptEvidencePreservesDecisionAndIdentity(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA.reviewer", eventID: "evt-original", summary: "the first line", key: "original-key", noticeID: "role-expired:pub-original:0123456789abcdef0123456789abcdef"}
	subject := contracts.KeptSessionSubjectPrefix + "INFRA." + in.sender
	for _, state := range []*string{nil, new(""), new("unknown"), new("a-later-state")} {
		for _, forwarded := range []bool{false, true} {
			n := in.notice(rolenotice.Drop{Reason: rolenotice.Lost, Forwarded: forwarded, ReadState: state})
			n.KeptAt = nil
			letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
			if err != nil {
				t.Fatal(err)
			}
			if letter.EventID != in.noticeID || letter.DedupeKey != in.noticeID || letter.SourceEventID != in.eventID ||
				letter.Topic != "notifications.agent."+in.sender || letter.IssuedAt != droppedAt.UnixMilli() || letter.TraceID != keyed(in.noticeID) {
				t.Fatalf("the lost notice changed its identity, route or decision time: %+v", letter)
			}
			lines := strings.Split(letter.Payload, "\n")
			if len(lines) != 6 {
				t.Fatalf("the lost notice has %d lines, want 6:\n%s", len(lines), letter.Payload)
			}
			if lines[3] != "Envoy does not know the message's original storage time. Envoy dropped the message at 2026-12-20T10:00:00Z." {
				t.Errorf("the lost notice claims unproved kept-time evidence:\n%s", letter.Payload)
			}
			if !strings.HasPrefix(lines[4], "Envoy cannot deliver the message. Envoy has no deliverable copy.") ||
				strings.Contains(letter.Payload, "Envoy lost the message") || strings.Contains(letter.Payload, "Envoy no longer holds it") {
				t.Errorf("the lost notice implies a proved copy store:\n%s", letter.Payload)
			}
			for _, fact := range []struct {
				text string
				want bool
			}{
				{"Envoy did not confirm that send.", forwarded},
				{"Envoy cannot tell whether a session read or handled the message", state != nil},
			} {
				count := 0
				if fact.want {
					count = 1
				}
				if got := strings.Count(lines[4], fact.text); got != count {
					t.Errorf("the lost notice tells %q %d times, want %d", fact.text, got, count)
				}
			}
			if strings.Count(lines[4], "You can use envoy_role_get") != 1 {
				t.Errorf("the lost notice does not give role advice once:\n%s", letter.Payload)
			}
			if reason, err := rolenotice.SenderNoticeReason(subject, body(t, letter)); err != nil || reason != rolenotice.Lost {
				t.Errorf("the built lost notice answers %q, %v; want lost", reason, err)
			}
		}
	}
}

func TestDeadLetterRejectsZeroTimestampEvidence(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA.reviewer", eventID: "evt-original", summary: "the first line", key: "original-key", noticeID: "role-expired:pub-original:0123456789abcdef0123456789abcdef"}
	for _, reason := range reasons {
		for name, change := range map[string]func(*rolenotice.Notice){
			"zero kept":    func(n *rolenotice.Notice) { n.KeptAt = new(time.Time{}) },
			"zero dropped": func(n *rolenotice.Notice) { n.DroppedAt = time.Time{} },
			"nil kept":     func(n *rolenotice.Notice) { n.KeptAt = nil },
		} {
			n := in.notice(rolenotice.Drop{Reason: reason})
			change(&n)
			if reason != rolenotice.Lost || name != "nil kept" {
				if letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID); err == nil || letter.EventID != "" || letter.Payload != "" {
					t.Errorf("%s %s: the service returned %+v, %v; want no successful envelope", reason, name, letter, err)
				}
			}
			if letter, msgID, err := rolenotice.ListenerDeadLetter(n, sequence); err == nil || letter.EventID != "" || letter.Payload != "" || msgID != "" {
				t.Errorf("%s %s: the listener returned %+v under %q, %v; want no successful envelope", reason, name, letter, msgID, err)
			}
		}
	}
}

func TestAServiceLetterCarriesTheOriginalCopyItWasGiven(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA.reviewer", eventID: "evt-original", summary: "the first line", key: "original-key", noticeID: "role-expired:pub-original:0123456789abcdef0123456789abcdef"}
	subject := contracts.KeptSessionSubjectPrefix + "INFRA." + in.sender
	for _, kept := range []*time.Time{&keptAt, nil} {
		for _, state := range []*string{nil, new(""), new("unknown"), new("a-later-state")} {
			n := in.notice(rolenotice.Drop{Reason: rolenotice.Lost, ReadState: state})
			n.KeptAt = kept
			without, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
			if err != nil {
				t.Fatal(err)
			}
			absent := body(t, without)
			if bytes.Contains(absent, []byte(`"original_copy"`)) {
				t.Fatalf("a letter given no original copy names one:\n%s", absent)
			}
			for _, original := range []contracts.EnvelopeOriginalCopy{{StreamID: "original", Sequence: 1}, widestOriginal} {
				n.OriginalCopy = &original
				letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID)
				if err != nil {
					t.Fatal(err)
				}
				stored := body(t, letter)
				decoded, err := rolenotice.DecodeSenderNotice(subject, stored)
				if err != nil || decoded.OriginalCopy != original {
					t.Fatalf("the stored letter names the original copy %+v, %v; want %+v", decoded.OriginalCopy, err, original)
				}
				if reason, err := rolenotice.SenderNoticeReason(subject, stored); err != nil || reason != rolenotice.Lost {
					t.Errorf("the letter with an original copy answers %q, %v; want lost", reason, err)
				}
				decoded.OriginalCopy = contracts.EnvelopeOriginalCopy{}
				if got := body(t, decoded); !bytes.Equal(got, absent) {
					t.Errorf("the original copy changed the rest of the letter:\n%s\nwant\n%s", got, absent)
				}
			}
		}
	}
}

func TestADeadLetterRefusesAnOriginalCopyThatNamesNoCopy(t *testing.T) {
	t.Parallel()
	in := inputs{sender: "ses_sender", role: "INFRA.reviewer", eventID: "evt-original", summary: "the first line", key: "original-key", noticeID: "role-expired:pub-original:0123456789abcdef0123456789abcdef"}
	for name, original := range map[string]contracts.EnvelopeOriginalCopy{
		"neither member":                   {},
		"no stream identity":               {Sequence: 42},
		"no sequence":                      {StreamID: "original"},
		"a negative sequence":              {StreamID: "original", Sequence: -1},
		"a sequence past the largest":      {StreamID: "original", Sequence: native.JSONSequenceMax + 1},
		"a stream identity past its bound": {StreamID: widestOriginal.StreamID + "s", Sequence: 42},
		"a stream identity with a slash":   {StreamID: "original/stream", Sequence: 42},
	} {
		for _, kept := range []*time.Time{&keptAt, nil} {
			n := in.notice(rolenotice.Drop{Reason: rolenotice.Lost})
			n.KeptAt, n.OriginalCopy = kept, &original
			if letter, err := rolenotice.ServiceDeadLetter(n, in.noticeID); err == nil || letter.EventID != "" || letter.Payload != "" {
				t.Errorf("%s, known kept time %t: the service returned %+v, %v; want no letter", name, kept != nil, letter, err)
			}
			if letter, msgID, err := rolenotice.ListenerDeadLetter(n, sequence); err == nil || letter.EventID != "" || letter.Payload != "" || msgID != "" {
				t.Errorf("%s, known kept time %t: the listener returned %+v under %q, %v; want no letter", name, kept != nil, letter, msgID, err)
			}
		}
	}
}
