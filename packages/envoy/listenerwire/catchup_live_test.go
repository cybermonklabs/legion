//go:build natslive

// The catch-up wire's closed lists, its export list, the committed vectors of every wire type,
// which packages/contracts' src/envoy-catchup.test.ts runs too, and the encoded maxima. None of
// these needs a server; the file carries the natslive tag because the catch-up checks rely on its
// tests, and each such test runs in the natslive step.

package listenerwire_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// catchupVectorRow is one row of a committed vector file: a refused value, or a valid one with the
// exact text both encoders write for it, which is Encoded when the value is not that text itself
// (a body holding a field it does not know, or white space), and Value otherwise.
type catchupVectorRow struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Encoded string `json:"encoded,omitempty"`
}

// canonical is the text both encoders write for a valid row's value.
func (row catchupVectorRow) canonical() string {
	if row.Encoded != "" {
		return row.Encoded
	}
	return row.Value
}

type catchupVectors struct {
	Type    string             `json:"type"`
	Valid   []catchupVectorRow `json:"valid"`
	Refused []catchupVectorRow `json:"refused"`
	// Builders are the subjects and keys a type's file holds beside its values: each builder by
	// its Go name, its arguments and what it builds, null for arguments it refuses.
	Builders []struct {
		Fn   string   `json:"fn"`
		Args []string `json:"args"`
		Want *string  `json:"want"`
	} `json:"builders"`
}

// catchupBuilders is each builder a vector file names.
var catchupBuilders = map[string]func(args []string) (string, error){
	"CatchupReplaySubject": func(args []string) (string, error) { return listenerwire.CatchupReplaySubject(args[0]) },
	"CatchupDeadLetterDedupeKey": func(args []string) (string, error) {
		return listenerwire.CatchupDeadLetterDedupeKey(args[0], args[1], args[2])
	},
}

func readCatchupVectors(t *testing.T, name string) (catchupVectors, error) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", name+".json"))
	if err != nil {
		return catchupVectors{}, err
	}
	var vectors catchupVectors
	if err := json.Unmarshal(raw, &vectors); err != nil {
		return catchupVectors{}, fmt.Errorf("decode testdata/catchup/%s.json: %w", name, err)
	}
	return vectors, nil
}

// catchupRoundTrip decodes raw as a T, encodes it and decodes that again, and answers the
// encoding, refusing when the two decodes differ.
func catchupRoundTrip[T listenerwire.CatchupWireType](raw []byte) ([]byte, error) {
	first, err := listenerwire.DecodeCatchup[T](raw)
	if err != nil {
		return nil, err
	}
	encoded, err := listenerwire.EncodeCatchup(first)
	if err != nil {
		return nil, fmt.Errorf("encode the decoded value: %w", err)
	}
	second, err := listenerwire.DecodeCatchup[T](encoded)
	if err != nil {
		return nil, fmt.Errorf("decode the encoding %s: %w", encoded, err)
	}
	if !reflect.DeepEqual(first, second) {
		return nil, fmt.Errorf("decoded %+v, then %+v from its encoding %s", first, second, encoded)
	}
	return encoded, nil
}

// catchupCodecs is the round trip of each wire type by its name. A type of AllCatchupWireTypes
// missing here fails TestEveryCatchupWireTypeRoundTripsItsCommittedVector.
var catchupCodecs = map[string]func([]byte) ([]byte, error){
	"CatchupTailRequest":               catchupRoundTrip[listenerwire.CatchupTailRequest],
	"CatchupTailAnswer":                catchupRoundTrip[listenerwire.CatchupTailAnswer],
	"CatchupCatchupRequest":            catchupRoundTrip[listenerwire.CatchupCatchupRequest],
	"CatchupCatchupAnswer":             catchupRoundTrip[listenerwire.CatchupCatchupAnswer],
	"CatchupRegisterRequest":           catchupRoundTrip[listenerwire.CatchupRegisterRequest],
	"CatchupRegisterAnswer":            catchupRoundTrip[listenerwire.CatchupRegisterAnswer],
	"CatchupFollowRequest":             catchupRoundTrip[listenerwire.CatchupFollowRequest],
	"CatchupFollowAnswer":              catchupRoundTrip[listenerwire.CatchupFollowAnswer],
	"CatchupUnfollowRequest":           catchupRoundTrip[listenerwire.CatchupUnfollowRequest],
	"CatchupUnfollowAnswer":            catchupRoundTrip[listenerwire.CatchupUnfollowAnswer],
	"CatchupRetireRequest":             catchupRoundTrip[listenerwire.CatchupRetireRequest],
	"CatchupRetireAnswer":              catchupRoundTrip[listenerwire.CatchupRetireAnswer],
	"CatchupDeadLetterRequest":         catchupRoundTrip[listenerwire.CatchupDeadLetterRequest],
	"CatchupDeadLetterAnswer":          catchupRoundTrip[listenerwire.CatchupDeadLetterAnswer],
	"CatchupReserveRequest":            catchupRoundTrip[listenerwire.CatchupReserveRequest],
	"CatchupReserveAnswer":             catchupRoundTrip[listenerwire.CatchupReserveAnswer],
	"CatchupSettleRequest":             catchupRoundTrip[listenerwire.CatchupSettleRequest],
	"CatchupSettleAnswer":              catchupRoundTrip[listenerwire.CatchupSettleAnswer],
	"CatchupStoredReadRequest":         catchupRoundTrip[listenerwire.CatchupStoredReadRequest],
	"CatchupStoredReadAnswer":          catchupRoundTrip[listenerwire.CatchupStoredReadAnswer],
	"CatchupDaemonReadRequest":         catchupRoundTrip[listenerwire.CatchupDaemonReadRequest],
	"CatchupDaemonReadAnswer":          catchupRoundTrip[listenerwire.CatchupDaemonReadAnswer],
	"CatchupReplayRequest":             catchupRoundTrip[listenerwire.CatchupReplayRequest],
	"CatchupReplayAnswer":              catchupRoundTrip[listenerwire.CatchupReplayAnswer],
	"CatchupQueuedRequest":             catchupRoundTrip[listenerwire.CatchupQueuedRequest],
	"CatchupContextRecord":             catchupRoundTrip[listenerwire.CatchupContextRecord],
	"CatchupRepositoryAuthorityRecord": catchupRoundTrip[listenerwire.CatchupRepositoryAuthorityRecord],
	"CatchupPassRecord":                catchupRoundTrip[listenerwire.CatchupPassRecord],
	"CatchupDeadLetterRecord":          catchupRoundTrip[listenerwire.CatchupDeadLetterRecord],
	"CatchupDeadLetterNotice":          catchupRoundTrip[listenerwire.CatchupDeadLetterNotice],
	"CatchupBudgetRecord":              catchupRoundTrip[listenerwire.CatchupBudgetRecord],
}

// Each wire type has its committed vector file, every valid value of it decodes, encodes to its
// own text and decodes again to the same value, and every refused value is refused. The file of
// each type is what the TypeScript decoders and the libraries' conformance suite read.
func TestEveryCatchupWireTypeRoundTripsItsCommittedVector(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllCatchupWireTypes) == 0 {
		t.Fatal("UNKNOWN: AllCatchupWireTypes names no type")
	}
	for name := range catchupCodecs {
		if !slices.Contains(listenerwire.AllCatchupWireTypes, name) {
			t.Errorf("the round trip of %s names no type of AllCatchupWireTypes", name)
		}
	}
	for _, name := range listenerwire.AllCatchupWireTypes {
		t.Run(name, func(t *testing.T) {
			roundTrip, ok := catchupCodecs[name]
			if !ok {
				t.Fatalf("%s has no round trip in catchupCodecs", name)
			}
			vectors, err := readCatchupVectors(t, name)
			if err != nil {
				t.Fatalf("%s has no committed vector: %v", name, err)
			}
			if vectors.Type != name || len(vectors.Valid) == 0 || len(vectors.Refused) == 0 {
				t.Fatalf("testdata/catchup/%s.json names type %q with %d valid and %d refused values; want %s with at least one of each",
					name, vectors.Type, len(vectors.Valid), len(vectors.Refused), name)
			}
			for _, row := range vectors.Valid {
				encoded, err := roundTrip([]byte(row.Value))
				if err != nil {
					t.Errorf("valid %q: %v", row.Name, err)
				} else if string(encoded) != row.canonical() {
					t.Errorf("valid %q encodes to\n%s\nwant\n%s", row.Name, encoded, row.canonical())
				}
			}
			for _, row := range vectors.Refused {
				if encoded, err := roundTrip([]byte(row.Value)); err == nil {
					t.Errorf("refused %q decodes, and encodes to %s", row.Name, encoded)
				}
			}
			for _, row := range vectors.Builders {
				build, ok := catchupBuilders[row.Fn]
				if !ok {
					t.Errorf("no builder %s", row.Fn)
					continue
				}
				got, err := build(row.Args)
				switch {
				case row.Want == nil && err == nil:
					t.Errorf("%s(%.40q) = %q, want a refusal", row.Fn, row.Args, got)
				case row.Want != nil && (err != nil || got != *row.Want):
					t.Errorf("%s(%.40q) = %q, %v; want %q", row.Fn, row.Args, got, err, *row.Want)
				}
			}
		})
	}
}

// The verbs are one closed list, each once, and each verb's request and answer are wire types no
// other verb names. Each verb's subject is the session service subject of that verb, which
// envoy.catchup.v1.<verb>.session.<sid>.<ctx> reads back, and no verb is the operator's replay.
func TestTheCatchupVerbsAreOneClosedList(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllCatchupVerbs) == 0 {
		t.Fatal("UNKNOWN: AllCatchupVerbs names no verb")
	}
	if len(slices.Compact(slices.Sorted(slices.Values(listenerwire.AllCatchupVerbs)))) != len(listenerwire.AllCatchupVerbs) {
		t.Errorf("AllCatchupVerbs names a verb twice: %v", listenerwire.AllCatchupVerbs)
	}
	if len(listenerwire.CatchupVerbTypes) != len(listenerwire.AllCatchupVerbs) {
		t.Errorf("CatchupVerbTypes names %d verbs, AllCatchupVerbs %d", len(listenerwire.CatchupVerbTypes), len(listenerwire.AllCatchupVerbs))
	}
	named := map[string]listenerwire.CatchupVerb{}
	sid, ctx := "ses_a", strings.Repeat("c", 64)
	for _, verb := range listenerwire.AllCatchupVerbs {
		types, ok := listenerwire.CatchupVerbTypes[verb]
		if !ok {
			t.Errorf("verb %s has no request and answer type", verb)
			continue
		}
		for _, name := range types {
			if !slices.Contains(listenerwire.AllCatchupWireTypes, name) {
				t.Errorf("verb %s names %s, which is no wire type", verb, name)
			}
			if other, taken := named[name]; taken {
				t.Errorf("verbs %s and %s both name %s", other, verb, name)
			}
			named[name] = verb
		}
		if !strings.HasSuffix(types[0], "Request") || !strings.HasSuffix(types[1], "Answer") {
			t.Errorf("verb %s names %v, want a request and then an answer", verb, types)
		}
		subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
		if err != nil {
			t.Errorf("verb %s has no session subject: %v", verb, err)
			continue
		}
		if tokens := strings.Split(subject, "."); len(tokens) != 7 || tokens[3] != string(verb) || tokens[4] != string(listenerwire.CatchupStoredReadSession) {
			t.Errorf("verb %s's subject %s does not read back as envoy.catchup.v1.%s.session.<sid>.<ctx>", verb, subject, verb)
		}
		if string(verb) == listenerwire.CatchupReplayVerb {
			t.Errorf("verb %s is the operator's replay, which no session sends", verb)
		}
	}
}

// catchupSubjectMatches reports whether subject is one pattern covers under NATS wildcard rules:
// '*' one token, '>' as the last token one or more.
func catchupSubjectMatches(pattern, subject string) bool {
	patternTokens, tokens := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range patternTokens {
		switch {
		case token == ">":
			return i == len(patternTokens)-1 && len(tokens) > i
		case i >= len(tokens):
			return false
		case token != "*" && token != tokens[i]:
			return false
		}
	}
	return len(tokens) == len(patternTokens)
}

// The session account imports one service export, whose response threshold is the setting R: it
// covers the subject of every session verb of every context, and neither the daemon's trusted read
// nor the operator's replay nor a verb of another caller kind.
func TestTheExportListIsTheSessionVerbsAlone(t *testing.T) {
	t.Parallel()
	if len(listenerwire.CatchupSessionExports) != 1 {
		t.Fatalf("CatchupSessionExports holds %d exports, want the one session export", len(listenerwire.CatchupSessionExports))
	}
	export := listenerwire.CatchupSessionExports[0]
	if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
		t.Errorf("the export's response threshold is %q, want the setting %s", export.ResponseThresholdSetting, listenerwire.CatchupResponseThresholdSetting)
	}
	for _, sid := range []string{"ses_a", strings.Repeat("s", native.SessionIDMaxBytes)} {
		for _, ctx := range []string{strings.Repeat("0", 64), strings.Repeat("f", 64)} {
			for _, verb := range listenerwire.AllCatchupVerbs {
				subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
				if err != nil {
					t.Fatalf("SessionServiceSubject(%s): %v", verb, err)
				}
				if !catchupSubjectMatches(export.Subject, subject) {
					t.Errorf("the export %s does not cover %s", export.Subject, subject)
				}
			}
		}
	}
	daemon, err := native.DaemonReadSubject("infra")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := listenerwire.CatchupReplaySubject("operator-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{
		daemon,
		replay,
		"envoy.catchup.v1.read.daemon.infra.extra",
		"envoy.catchup.v1.replay.operator.operator-1.ses_a",
		"envoy.catchup.v1.tail.daemon.infra.x",
		"envoy.catchup.v1.read.operator.ses_a.x",
		"envoy.catchup.v1.tail.session",
		"envoy.catchup.v2.tail.session.ses_a.x",
		"envoy.live.session.ses_a.x",
	} {
		if catchupSubjectMatches(export.Subject, subject) {
			t.Errorf("the export %s covers %s, which no session may reach", export.Subject, subject)
		}
	}
}

// Every refusal code an answer vector carries is in the closed list, every code of the list is
// carried by one, and a refusal of a code outside the list is refused.
func TestEveryCatchupRefusalCodeIsInTheClosedList(t *testing.T) {
	t.Parallel()
	carried := map[listenerwire.CatchupRefusalCode]bool{}
	for _, name := range listenerwire.AllCatchupWireTypes {
		if !strings.HasSuffix(name, "Answer") {
			continue
		}
		vectors, err := readCatchupVectors(t, name)
		if err != nil {
			t.Fatalf("%s has no committed vector: %v", name, err)
		}
		for _, row := range vectors.Valid {
			var answer struct {
				Refusal *struct {
					Code listenerwire.CatchupRefusalCode `json:"code"`
				} `json:"refusal"`
			}
			if err := json.Unmarshal([]byte(row.Value), &answer); err != nil {
				t.Fatalf("%s %q: %v", name, row.Name, err)
			}
			if answer.Refusal == nil {
				continue
			}
			if !slices.Contains(listenerwire.AllCatchupRefusalCodes, answer.Refusal.Code) {
				t.Errorf("%s %q carries %q, which is not in the closed list", name, row.Name, answer.Refusal.Code)
			}
			carried[answer.Refusal.Code] = true
		}
	}
	for _, code := range listenerwire.AllCatchupRefusalCodes {
		if !carried[code] {
			t.Errorf("no answer vector carries the refusal %s", code)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(listenerwire.AllCatchupRefusalCodes)))) != len(listenerwire.AllCatchupRefusalCodes) {
		t.Errorf("AllCatchupRefusalCodes names a code twice: %v", listenerwire.AllCatchupRefusalCodes)
	}
	unlisted := `{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"not_a_code"}}`
	if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer]([]byte(unlisted)); err == nil {
		t.Errorf("a refusal of an unlisted code decodes as %+v", answer)
	}
}

// wideText is n bytes of a character JSON writes as two, the most a bounded text holds.
func wideText(n int) string {
	return strings.Repeat(`"`, n)
}

// wideToken is a subject token of n bytes, each one JSON writes as two, that tells apart each i
// below 2^bits by its first bits characters: '"' for a 0 bit and '\' for a 1 bit.
func wideToken(i, bits, n int) string {
	var token strings.Builder
	for b := bits - 1; b >= 0; b-- {
		token.WriteByte(`"\`[(i>>b)&1])
	}
	token.WriteString(wideText(n - bits))
	return token.String()
}

// maximalTopics is n followed subjects of the given bytes each, each byte past notifications. one
// JSON writes as two.
func maximalTopics(n, bytes int) []string {
	topics := make([]string, n)
	for i := range topics {
		topics[i] = "notifications." + wideToken(i, 9, bytes-len("notifications."))
	}
	return topics
}

// vectorRegistration is the first valid registration of the committed vector, whose token answer
// fields (scope, read_only, projects) the measured registration takes, since they state no bound.
func vectorRegistration(t *testing.T) listenerwire.CatchupRegisterRequest {
	t.Helper()
	vectors, err := readCatchupVectors(t, "CatchupRegisterRequest")
	if err != nil || len(vectors.Valid) == 0 {
		t.Fatalf("UNKNOWN: no committed registration vector: %v", err)
	}
	registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest]([]byte(vectors.Valid[0].Value))
	if err != nil {
		t.Fatalf("decode the committed registration vector: %v", err)
	}
	return registration
}

var (
	maximalRequestID = "0123456789abcdef0123456789abcdef"
	maximalStreamID  = strings.Repeat("s", native.StreamIDMaxBytes)
	maximalContextID = strings.Repeat("c", 64)
	// maximalSessionID is the widest session id: native.SessionIDMaxBytes bytes of its alphabet,
	// none of which JSON escapes.
	maximalSessionID = strings.Repeat("s", native.SessionIDMaxBytes)
	maximalSeq       = uint64(native.JSONSequenceMax)
	maximalTime      = time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)
)

func encodedSize[T listenerwire.CatchupWireType](t *testing.T, v T) int {
	t.Helper()
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("EncodeCatchup(maximal %T): %v", v, err)
	}
	return len(raw)
}

// This measures what is still bounded and is not a final maximum: a byte bound on a context's
// topics waits on a person's decision, so CatchupTopicsMax, CatchupTopicMaxBytes and
// CatchupRequestMaxBytes are pending, and the token answer's scope and projects state no bound.
// A registration whose topics are at their pending bounds, CatchupTopicsMax topics of
// CatchupTopicMaxBytes each, every byte one JSON writes as two, with the token answer's fields of
// the committed vector, encodes to exactly CatchupRequestMaxBytes, so an encoder that grows fails.
// The largest request of each other verb, of the daemon's read and of the replay is smaller, and a
// registration one topic or one topic byte past those bounds is refused. The largest queued
// request encodes to CatchupQueuedRequestMaxBytes.
func TestTheLargestCatchupRequestEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	vector := vectorRegistration(t)
	register := listenerwire.CatchupRegisterRequest{
		RequestID: maximalRequestID,
		Scope:     vector.Scope,
		ReadOnly:  vector.ReadOnly,
		Projects:  vector.Projects,
		Topics:    maximalTopics(listenerwire.CatchupTopicsMax, listenerwire.CatchupTopicMaxBytes),
		Start:     &maximalSeq,
	}
	largest := encodedSize(t, register)
	t.Logf("a registration at the pending topic bounds encodes to %d bytes", largest)
	if largest != listenerwire.CatchupRequestMaxBytes {
		t.Errorf("a registration at the pending topic bounds encodes to %d bytes, want CatchupRequestMaxBytes = %d", largest, listenerwire.CatchupRequestMaxBytes)
	}
	roleToken := wideText(native.SubjectMaxBytes - len(native.RoleMailboxPrefix+"P000000000."))
	topics := maximalTopics(listenerwire.CatchupTopicsMax, listenerwire.CatchupTopicMaxBytes)
	others := map[string]int{
		"tail":       encodedSize(t, listenerwire.CatchupTailRequest{RequestID: maximalRequestID}),
		"catchup":    encodedSize(t, listenerwire.CatchupCatchupRequest{RequestID: maximalRequestID, MailboxStreamID: maximalStreamID, ReadSeq: &maximalSeq}),
		"follow":     encodedSize(t, listenerwire.CatchupFollowRequest{RequestID: maximalRequestID, Topics: topics}),
		"unfollow":   encodedSize(t, listenerwire.CatchupUnfollowRequest{RequestID: maximalRequestID, Topics: topics}),
		"retire":     encodedSize(t, listenerwire.CatchupRetireRequest{RequestID: maximalRequestID}),
		"deadletter": encodedSize(t, listenerwire.CatchupDeadLetterRequest{RequestID: maximalRequestID, MailboxSeq: maximalSeq, Reason: "r" + strings.Repeat("e", listenerwire.CatchupReasonMaxBytes-1), Detail: wideText(listenerwire.CatchupDetailMaxBytes)}),
		"reserve":    encodedSize(t, listenerwire.CatchupReserveRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Source: "a" + strings.Repeat("g", listenerwire.CatchupSourceMaxBytes-1)}),
		"settle":     encodedSize(t, listenerwire.CatchupSettleRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Outcome: listenerwire.CatchupSettleNotCaptured}),
		"read":       encodedSize(t, listenerwire.CatchupStoredReadRequest{RequestID: maximalRequestID, Subject: wideText(native.SubjectMaxBytes), StreamID: maximalStreamID, AfterSeq: &maximalSeq, WaitMs: native.StoredReadMaxWaitMs, Max: native.StoredReadPageMaxItems}),
		"daemon":     encodedSize(t, listenerwire.CatchupDaemonReadRequest{RequestID: maximalRequestID, Project: "P000000000", Role: roleToken, StreamID: maximalStreamID, AfterSeq: &maximalSeq, WaitMs: native.StoredReadMaxWaitMs, Max: native.StoredReadPageMaxItems}),
		"replay":     encodedSize(t, listenerwire.CatchupReplayRequest{RequestID: maximalRequestID, SessionID: maximalSessionID, ContextID: maximalContextID, AfterSeq: maximalSeq}),
	}
	for verb, size := range others {
		if size >= largest {
			t.Errorf("the largest %s request encodes to %d bytes, not below the registration's %d", verb, size, largest)
		}
	}

	overCount := register
	overCount.Topics = maximalTopics(listenerwire.CatchupTopicsMax+1, listenerwire.CatchupTopicMaxBytes)
	overBytes := register
	overBytes.Topics = maximalTopics(1, listenerwire.CatchupTopicMaxBytes+1)
	for name, over := range map[string]listenerwire.CatchupRegisterRequest{"topic count": overCount, "topic bytes": overBytes} {
		if raw, err := listenerwire.EncodeCatchup(over); err == nil {
			t.Errorf("a registration with its %s one past its pending bound encodes to %d bytes, want a refusal", name, len(raw))
		}
	}

	queued := listenerwire.CatchupQueuedRequest{
		SessionID:    maximalSessionID,
		ContextID:    maximalContextID,
		Request:      listenerwire.CatchupCatchupRequest{RequestID: maximalRequestID, MailboxStreamID: maximalStreamID, ReadSeq: &maximalSeq},
		ReplySubject: wideText(native.SubjectMaxBytes),
		ReceivedAt:   maximalTime,
	}
	size := encodedSize(t, queued)
	t.Logf("the largest queued request encodes to %d bytes", size)
	if size != listenerwire.CatchupQueuedRequestMaxBytes {
		t.Errorf("the largest queued request encodes to %d bytes, want CatchupQueuedRequestMaxBytes = %d", size, listenerwire.CatchupQueuedRequestMaxBytes)
	}
}

// The budget record is bounded by its encoding rather than by a count of reservations: a record
// whose reservations bring it to exactly CatchupBudgetRecordMaxBytes is written and read back, and
// one byte more is refused by the encoder and by the decoder.
func TestTheLargestBudgetRecordEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	// The session id starts at one byte and takes the room left after the last whole reservation,
	// since each of its bytes JSON writes as one.
	record := listenerwire.CatchupBudgetRecord{
		SessionID:  "a",
		Balance:    maximalSeq,
		RefilledAt: maximalTime,
	}
	entry := func(i int) listenerwire.CatchupBudgetReservation {
		return listenerwire.CatchupBudgetReservation{PublicationID: fmt.Sprintf("%032x", i), Charge: maximalSeq, ReservedAt: maximalTime}
	}
	base := encodedSize(t, record)
	record.Reservations = []listenerwire.CatchupBudgetReservation{entry(0)}
	one := encodedSize(t, record) - base
	// Each reservation after the first adds its encoding and a comma; the room left after the
	// last whole one is filled by that many more bytes of the session id.
	count := 1 + (listenerwire.CatchupBudgetRecordMaxBytes-base-one)/(one+1)
	room := listenerwire.CatchupBudgetRecordMaxBytes - base - one - (count-1)*(one+1)
	if 1+room > native.SessionIDMaxBytes {
		t.Fatalf("UNKNOWN: %d bytes of room are more than a session id can fill", room)
	}
	record.Reservations = make([]listenerwire.CatchupBudgetReservation, count)
	for i := range count {
		record.Reservations[i] = entry(i)
	}
	record.SessionID = strings.Repeat("a", 1+room)
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest budget record): %v", err)
	}
	t.Logf("the largest budget record holds %d reservations and encodes to %d bytes", count, len(raw))
	if len(raw) != listenerwire.CatchupBudgetRecordMaxBytes {
		t.Fatalf("the largest budget record encodes to %d bytes, want CatchupBudgetRecordMaxBytes = %d", len(raw), listenerwire.CatchupBudgetRecordMaxBytes)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](raw); err != nil {
		t.Errorf("DecodeCatchup(the largest budget record): %v", err)
	}
	over := record
	over.Reservations = append(slices.Clone(record.Reservations), entry(count))
	if raw, err := listenerwire.EncodeCatchup(over); err == nil {
		t.Errorf("a budget record past its bound encodes to %d bytes, want a refusal", len(raw))
	}
	longer := strings.Replace(string(raw), `,"refilled_at"`, ` ,"refilled_at"`, 1)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord]([]byte(longer)); err == nil {
		t.Errorf("a budget record one byte past CatchupBudgetRecordMaxBytes decodes")
	}
}
