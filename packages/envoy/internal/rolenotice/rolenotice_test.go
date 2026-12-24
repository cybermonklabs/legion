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
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The bound and the caps the specification sets, written here apart from the package's own, so
// the tests hold the builder to the specification and not to itself.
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
	mebibyte       = 1 << 20
	sequence       = math.MaxUint64
)

var (
	keptAt    = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	droppedAt = keptAt.Add(time.Hour)
	// sixes is 1 MiB of characters json.Marshal writes as six bytes each, ones 1 MiB of one that it
	// writes as one byte.
	sixes = fill("<&\u2028\u0001", mebibyte)
	ones  = fill("a", mebibyte)
)

// fill is unit repeated to n bytes, cut back to a whole rune.
func fill(unit string, n int) string {
	s := strings.Repeat(unit, n/len(unit)+1)
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// escaped is the number of bytes json.Marshal writes for s, less its two quotes.
func escaped(t testing.TB, s string) int {
	t.Helper()
	encoded, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal %q: %v", s, err)
	}
	return len(encoded) - 2
}

// cut is v past limit as the specification renders it: its longest rune-whole prefix that leaves
// room for …~sha256: and the first 32 hex digits of the SHA-256 of the whole of v.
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

// keyed is the first 32 hex digits of the SHA-256 of key.
func keyed(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:32]
}

// inputs are the fields a letter copies, as a test gives them. naming is the form of the line that
// names the message: its first line (""), a Dispatch post of an issue ("issue"), or a comment on a
// project document ("document").
type inputs struct {
	sender, role, eventID, summary, key, holder, mode, readState, noticeID string
	naming                                                                 string
	postID, issueKey, projectKey, slug                                     string
	// reportTo is the daemon's report subject the letter goes to (Notice.ReportTo), "" for none.
	reportTo string
}

// widestReport is a report subject exactly as long as the agent subject of a sender of senderBound
// bytes, the widest the builder takes for it, so a letter to it carries source_dedupe_key.
var widestReport = "notifications.legion." + strings.Repeat("p", len("notifications.agent.")+senderBound-len("notifications.legion.")-len(".reports")) + ".reports"

// mebibyteInputs are the 1 MiB row's: every field 1 MiB of characters json.Marshal writes as six
// bytes, the key among them, which the letter copies twice, and a sender of senderBound bytes of one
// it writes as one, whose letter goes to the widest report subject the builder takes.
func mebibyteInputs(naming string) inputs {
	return inputs{
		sender: strings.Repeat("s", senderBound), role: sixes, eventID: sixes, summary: sixes, key: sixes,
		holder: sixes, mode: sixes, readState: sixes, noticeID: sixes, naming: naming,
		postID: sixes, issueKey: sixes, projectKey: sixes, slug: sixes, reportTo: widestReport,
	}
}

// largestInputs are the largest-letter row's: a Dispatch line whose copied parts come to exactly
// 960 escaped bytes and 160 runes with the post id counted at each place, a 32-byte read state, a
// sender of senderBound bytes, and every other field 1 MiB of a character json.Marshal writes as
// one byte, so each cut field renders at exactly its cap, source_dedupe_key among them, on the
// widest report subject the builder takes.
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

// longSenders are the long-sender test's senders: 128, 253 and 1,905 bytes of a character
// json.Marshal writes as one byte, and 253 bytes of characters it escapes.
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
	// json/v2 writes <, & and U+2028 unescaped, so the payload the builder decodes is less than half
	// the bytes json.Marshal writes for the same values, which are all the builder reads of it.
	payload, err := jsonv2.Marshal(event)
	if err != nil {
		panic(err)
	}
	item.Source, item.Payload = "dispatch", string(payload)
	return item
}

func (in inputs) notice(drop rolenotice.Drop) rolenotice.Notice {
	return rolenotice.Notice{Role: in.role, Copy: in.copy(), Key: in.key, KeptAt: keptAt, DroppedAt: droppedAt, Drop: drop, ReportTo: in.reportTo}
}

// built is one letter a test built: what it is, the letter and, for the listener's, the message id
// it goes under.
type built struct {
	name   string
	letter contracts.Envelope
	msgID  string
}

// reasons are the reasons this build knows and one it does not.
var reasons = []rolenotice.Reason{rolenotice.Expired, rolenotice.DeliveryMode, rolenotice.KeyConflict, rolenotice.Lost, rolenotice.RecipientRefused, "retired"}

// letters are the listener's letter and the service's letter of in for every reason and every
// combination of the forwarded and unreadable flags and of a holder, a mode and a read state.
func letters(in inputs) []built {
	var out []built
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
							listener, msgID := rolenotice.ListenerDeadLetter(n, sequence)
							out = append(out, built{"listener " + name, listener, msgID}, built{"service " + name, rolenotice.ServiceDeadLetter(n, in.noticeID), ""})
						}
					}
				}
			}
		}
	}
	return out
}

// firstBuilds holds each input set's first letters, by the set's name (buildSets): the bound tests
// read them, and TestTheSameNoticeBuildsTheSameBytes builds each set once more and compares, so no
// set's 1 MiB inputs are built a third time.
var firstBuilds sync.Map

func firstBuild(name string, in inputs) []built {
	build, _ := firstBuilds.LoadOrStore(name, sync.OnceValue(func() []built { return letters(in) }))
	return build.(func() []built)()
}

// buildSets are the input sets of the bound tests, by the name each test builds its set under.
func buildSets() map[string]inputs {
	sets := map[string]inputs{}
	for _, naming := range []string{"", "issue", "document"} {
		sets["naming "+naming] = mebibyteInputs(naming)
	}
	for _, naming := range []string{"issue", "document"} {
		sets["largest letter "+naming] = largestInputs(naming)
	}
	for name, sender := range longSenders() {
		in := mebibyteInputs("")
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
			// The key's cut ends in its whole value's SHA-256; cut, which renders the whole expected
			// value, reads each prefix of its input, and 1 MiB takes it far too long.
			sum := sha256.Sum256([]byte(sixes))
			mark := "…~sha256:" + hex.EncodeToString(sum[:])[:32]
			for _, b := range firstBuild("naming "+naming, mebibyteInputs(naming)) {
				if n := len(body(t, b.letter)); n > bodyBound {
					t.Errorf("%s: the body is %d bytes, want at most %d", b.name, n, bodyBound)
				}
				key := b.letter.SourceDedupeKey
				if b.letter.Topic != widestReport || !strings.HasSuffix(key, mark) || escaped(t, key) > sourceKeyCap {
					t.Errorf("%s: the letter goes to %q with source_dedupe_key %q, want the report subject and the key cut within %d bytes", b.name, b.letter.Topic, key, sourceKeyCap)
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
			for _, b := range firstBuild("largest letter "+naming, in) {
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
			in := mebibyteInputs("")
			in.sender, in.reportTo = sender, ""
			for _, b := range firstBuild("sender "+name, in) {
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
			letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
				Role: "INFRA-7055/tester", Key: "a key",
				Copy:   contracts.Envelope{EventID: "01a26a0e-7c41-7d2f-9b8e-000000000042", Source: "agent", SourceSession: sender, PayloadSummary: "the first line"},
				KeptAt: keptAt, DroppedAt: droppedAt, Drop: rolenotice.Drop{Reason: rolenotice.Expired},
			}, "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000042:a7d40c2e91f3b658")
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
		})
	}
}

func TestTheSameNoticeBuildsTheSameBytes(t *testing.T) {
	t.Parallel()
	for name, in := range buildSets() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, again := firstBuild(name, in), letters(in)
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
		// set gives in the value, and drop is the drop that copies it.
		set  func(in *inputs, v string)
		drop func(in inputs) rolenotice.Drop
		// found is where each letter of n must hold the rendered value.
		found func(t *testing.T, n rolenotice.Notice, noticeID, rendered string)
	}
	expired := func(inputs) rolenotice.Drop { return rolenotice.Drop{Reason: rolenotice.Expired} }
	inText := func(at string) func(*testing.T, rolenotice.Notice, string, string) {
		return func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence)
			for _, letter := range []contracts.Envelope{listener, rolenotice.ServiceDeadLetter(n, noticeID)} {
				if !strings.Contains(letter.Payload, fmt.Sprintf(at, rendered)) {
					t.Fatalf("the text holds no %q:\n%s", fmt.Sprintf(at, rendered), letter.Payload)
				}
			}
		}
	}
	fields := []field{
		{"role", roleCap, func(in *inputs, v string) { in.role = v }, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			inText("you published to role %s.\n")(t, n, noticeID, rendered)
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence)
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
			if letter := rolenotice.ServiceDeadLetter(n, noticeID); letter.SourceEventID != rendered {
				t.Fatalf("source_event_id is %q, want %q", letter.SourceEventID, rendered)
			}
		}},
		{"key", keyCap, func(in *inputs, v string) { in.key = v }, expired, inText("The key of the message is %s. ")},
		{"mode", modeCap, func(in *inputs, v string) { in.mode = v }, func(in inputs) rolenotice.Drop {
			return rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: in.mode}
		}, inText("does not take the delivery mode %s.")},
		{"source dedupe key", sourceKeyCap, func(in *inputs, v string) {
			in.key, in.sender, in.reportTo = v, "legion-daemon:INFRA", "notifications.legion.INFRA.reports"
		}, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence)
			for _, letter := range []contracts.Envelope{listener, rolenotice.ServiceDeadLetter(n, noticeID)} {
				if letter.SourceDedupeKey != rendered || letter.Topic != n.ReportTo {
					t.Fatalf("source_dedupe_key %q on %q, want %q on the report subject %q", letter.SourceDedupeKey, letter.Topic, rendered, n.ReportTo)
				}
			}
		}},
		{"service notice id", noticeIDCap, func(in *inputs, v string) { in.noticeID = v }, expired, func(t *testing.T, n rolenotice.Notice, noticeID, rendered string) {
			if letter := rolenotice.ServiceDeadLetter(n, noticeID); letter.EventID != rendered || letter.DedupeKey != rendered {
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
				f.found(t, in.notice(f.drop(in)), in.noticeID, want)
			})
		}
	}
	// A report subject wider than the sender's agent subject, by a byte or by an escaped character
	// within the same raw length, is not taken: the letter stays on the agent subject and carries no
	// key, so MaxBody holds whatever the caller names. Width is measured as json.Marshal writes it.
	for name, wide := range map[string]struct{ sender, reportTo string }{
		"one byte wider than the agent subject":                   {plain.sender, "notifications.agent." + plain.sender + "x"},
		"as long as the agent subject, with an escaped character": {strings.Repeat("s", senderBound), strings.Replace(widestReport, "p", "<", 1)},
	} {
		t.Run("a report subject "+name, func(t *testing.T) {
			t.Parallel()
			in := plain
			in.sender, in.reportTo = wide.sender, wide.reportTo
			n := in.notice(rolenotice.Drop{Reason: rolenotice.Expired})
			listener, _ := rolenotice.ListenerDeadLetter(n, sequence)
			for _, letter := range []contracts.Envelope{listener, rolenotice.ServiceDeadLetter(n, in.noticeID)} {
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
			letter := rolenotice.ServiceDeadLetter(plain.notice(rolenotice.Drop{Reason: rolenotice.Lost, ReadState: &state}), plain.noticeID)
			if letter.ReadState == nil || *letter.ReadState != want {
				t.Errorf("a read state of %d escaped bytes renders as %v, want %q", escaped(t, state), letter.ReadState, want)
			}
		}
	})
	t.Run("first line", func(t *testing.T) {
		t.Parallel()
		for runes, want := range map[int]string{160: strings.Repeat("é", 160), 161: strings.Repeat("é", 159) + "…"} {
			in := plain
			in.summary = strings.Repeat("é", runes)
			letter := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), in.noticeID)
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
		letter := rolenotice.ServiceDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), in.noticeID)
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
		letter, msgID := rolenotice.ListenerDeadLetter(in.notice(rolenotice.Drop{Reason: rolenotice.Expired}), sequence)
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
