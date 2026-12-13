//go:build natslive

// The catch-up wire's closed lists, its export list, the committed vectors of every wire type,
// which packages/contracts' src/envoy-catchup.test.ts runs too, and the encoded maxima. None of
// these needs a server; the file carries the natslive tag because the catch-up checks rely on its
// tests, and each such test runs in the natslive step.

package listenerwire_test

import (
	"bytes"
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
	"CatchupBudgetKeyDigest": func(args []string) (string, error) {
		return listenerwire.CatchupBudgetKeyDigest(args[0], args[1])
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
	"CatchupContextHead":               catchupRoundTrip[listenerwire.CatchupContextHead],
	"CatchupContextCreation":           catchupRoundTrip[listenerwire.CatchupContextCreation],
	"CatchupContextSync":               catchupRoundTrip[listenerwire.CatchupContextSync],
	"CatchupRecoveryRecord":            catchupRoundTrip[listenerwire.CatchupRecoveryRecord],
	"CatchupBucketRecoveryRecord":      catchupRoundTrip[listenerwire.CatchupBucketRecoveryRecord],
	"CatchupOwnerRetirementRequest":    catchupRoundTrip[listenerwire.CatchupOwnerRetirementRequest],
	"CatchupPredecessorProgress":       catchupRoundTrip[listenerwire.CatchupPredecessorProgress],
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
	for _, sid := range []string{"ses_a", strings.Repeat("s", native.NativeSessionIDMaxBytes)} {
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

// Every refusal code and reason an answer vector carries is in its closed list, every code and
// reason of the lists is carried by one, and a refusal of a code or a reason outside its list is
// refused.
func TestEveryCatchupRefusalCodeIsInTheClosedList(t *testing.T) {
	t.Parallel()
	carried := map[listenerwire.CatchupRefusalCode]bool{}
	reasons := map[listenerwire.CatchupRefusalReason]bool{}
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
					Code   listenerwire.CatchupRefusalCode   `json:"code"`
					Reason listenerwire.CatchupRefusalReason `json:"reason"`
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
			if reason := answer.Refusal.Reason; reason != "" {
				if !slices.Contains(listenerwire.AllCatchupRefusalReasons, reason) {
					t.Errorf("%s %q carries the reason %q, which is not in the closed list", name, row.Name, reason)
				}
				reasons[reason] = true
			}
		}
	}
	for _, code := range listenerwire.AllCatchupRefusalCodes {
		if !carried[code] {
			t.Errorf("no answer vector carries the refusal %s", code)
		}
	}
	for _, reason := range listenerwire.AllCatchupRefusalReasons {
		if !reasons[reason] {
			t.Errorf("no answer vector carries the refusal reason %s", reason)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(listenerwire.AllCatchupRefusalCodes)))) != len(listenerwire.AllCatchupRefusalCodes) {
		t.Errorf("AllCatchupRefusalCodes names a code twice: %v", listenerwire.AllCatchupRefusalCodes)
	}
	for _, unlisted := range []string{
		`{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"not_a_code"}}`,
		`{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"unavailable","retry_after_ms":1000,"reason":"not_a_reason"}}`,
	} {
		if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer]([]byte(unlisted)); err == nil {
			t.Errorf("the refusal %s decodes as %+v", unlisted, answer)
		}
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
	// maximalChangeID is a change id, 32 lowercase hexadecimal characters as every one is.
	maximalChangeID  = "fedcba9876543210fedcba9876543210"
	maximalStreamID  = strings.Repeat("s", native.StreamIDMaxBytes)
	maximalContextID = strings.Repeat("c", 64)
	// maximalSessionID is the widest session id: native.NativeSessionIDMaxBytes bytes of its
	// alphabet, none of which JSON escapes.
	maximalSessionID = strings.Repeat("s", native.NativeSessionIDMaxBytes)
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
		Change:    maximalChangeID,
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
		"follow":     encodedSize(t, listenerwire.CatchupFollowRequest{RequestID: maximalRequestID, Change: maximalChangeID, Topics: topics}),
		"unfollow":   encodedSize(t, listenerwire.CatchupUnfollowRequest{RequestID: maximalRequestID, Change: maximalChangeID, Topics: topics}),
		"retire":     encodedSize(t, listenerwire.CatchupRetireRequest{RequestID: maximalRequestID, Change: maximalChangeID}),
		"deadletter": encodedSize(t, listenerwire.CatchupDeadLetterRequest{RequestID: maximalRequestID, MailboxSeq: maximalSeq, Reason: "r" + strings.Repeat("e", listenerwire.CatchupReasonMaxBytes-1), Detail: wideText(listenerwire.CatchupDetailMaxBytes)}),
		"reserve":    encodedSize(t, listenerwire.CatchupReserveRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Source: "a" + strings.Repeat("g", listenerwire.CatchupSourceMaxBytes-1)}),
		"settle":     encodedSize(t, listenerwire.CatchupSettleRequest{RequestID: maximalRequestID, PublicationID: maximalRequestID, Instance: maximalRequestID, Outcome: listenerwire.CatchupSettleNotCaptured}),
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

// Spec v51 states the sender budget's sizes: an entry encodes in at most CatchupBudgetEntryMaxBytes
// and a separating comma, and the record's own fields in at most CatchupBudgetRecordFieldsMaxBytes,
// so the largest record, CatchupBudgetEntriesMax entries at the largest burst of 2,000 and the
// rate's largest of 60,000 a minute, in CatchupBudgetRecordMaxBytes, 966,050 bytes. The largest
// legal record, its balance the largest burst, every time the largest number, the burst's entries
// open and the rest charged, encodes within those sizes and is read back; one entry more is
// refused by the encoder, and an encoding one byte past CatchupBudgetRecordMaxBytes by the
// decoder, while one of exactly that many bytes decodes.
func TestTheLargestBudgetRecordEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	if stated := listenerwire.CatchupBudgetEntriesMax*(listenerwire.CatchupBudgetEntryMaxBytes+1) + listenerwire.CatchupBudgetRecordFieldsMaxBytes; listenerwire.CatchupBudgetRecordMaxBytes != stated {
		t.Errorf("CatchupBudgetRecordMaxBytes is %d, but %d entries of %d bytes and a comma with %d bytes of fields are %d",
			listenerwire.CatchupBudgetRecordMaxBytes, listenerwire.CatchupBudgetEntriesMax, listenerwire.CatchupBudgetEntryMaxBytes, listenerwire.CatchupBudgetRecordFieldsMaxBytes, stated)
	}
	if listenerwire.CatchupBudgetRecordMaxBytes != 966050 {
		t.Errorf("CatchupBudgetRecordMaxBytes is %d, want v51's 966,050", listenerwire.CatchupBudgetRecordMaxBytes)
	}
	entry := func(i int) listenerwire.CatchupBudgetEntry {
		e := listenerwire.CatchupBudgetEntry{KeyDigest: fmt.Sprintf("%064x", i), Instance: strings.Repeat("f", 32)}
		if i < listenerwire.CatchupSenderBurstMax {
			e.OpenMadeMicros = &maximalSeq
		} else {
			e.ChargedMadeMicros = &maximalSeq
		}
		return e
	}
	record := listenerwire.CatchupBudgetRecord{Balance: listenerwire.CatchupSenderBurstMax, RefilledMicros: maximalSeq}
	fields := encodedSize(t, record)
	if fields > listenerwire.CatchupBudgetRecordFieldsMaxBytes {
		t.Errorf("the largest budget record's own fields encode to %d bytes, past %d", fields, listenerwire.CatchupBudgetRecordFieldsMaxBytes)
	}
	for _, i := range []int{0, listenerwire.CatchupSenderBurstMax} {
		one := record
		one.Entries = []listenerwire.CatchupBudgetEntry{entry(i)}
		if size := encodedSize(t, one) - fields; size > listenerwire.CatchupBudgetEntryMaxBytes {
			t.Errorf("the largest entry %+v encodes to %d bytes, past %d", one.Entries[0], size, listenerwire.CatchupBudgetEntryMaxBytes)
		}
	}
	record.Entries = make([]listenerwire.CatchupBudgetEntry, listenerwire.CatchupBudgetEntriesMax)
	for i := range record.Entries {
		record.Entries[i] = entry(i)
	}
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest budget record): %v", err)
	}
	t.Logf("the largest budget record holds %d entries and encodes to %d bytes, its own fields to %d", len(record.Entries), len(raw), fields)
	if len(raw) > listenerwire.CatchupBudgetRecordMaxBytes {
		t.Fatalf("the largest budget record encodes to %d bytes, past CatchupBudgetRecordMaxBytes = %d", len(raw), listenerwire.CatchupBudgetRecordMaxBytes)
	}
	decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](raw)
	if err != nil {
		t.Errorf("DecodeCatchup(the largest budget record): %v", err)
	}
	over := record
	over.Entries = append(slices.Clone(record.Entries), entry(listenerwire.CatchupBudgetEntriesMax))
	if raw, err := listenerwire.EncodeCatchup(over); err == nil {
		t.Errorf("a budget record of %d entries encodes to %d bytes, want a refusal", len(over.Entries), len(raw))
	}
	padded := func(spaces int) []byte {
		return []byte(strings.Replace(string(raw), `,"e"`, ","+strings.Repeat(" ", spaces)+`"e"`, 1))
	}
	room := listenerwire.CatchupBudgetRecordMaxBytes - len(raw)
	if got, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](padded(room)); err != nil || !reflect.DeepEqual(got, decoded) {
		t.Errorf("the largest budget record padded to CatchupBudgetRecordMaxBytes decodes to a record equal to its own %t (%v), want it read back", reflect.DeepEqual(got, decoded), err)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](padded(room + 1)); err == nil {
		t.Errorf("a budget record one byte past CatchupBudgetRecordMaxBytes decodes")
	}
}

// readCatchupRows reads the committed vector file of a context value that is bytes rather than
// JSON, a topic text or the authority parts, whose rows name each value in standard base64, which
// encoding/json reads into a []byte.
func readCatchupRows[Row any](t *testing.T, name string) (valid, refused []Row) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "catchup", name+".json"))
	if err != nil {
		t.Fatalf("%s has no committed vector: %v", name, err)
	}
	var file struct {
		Type    string `json:"type"`
		Valid   []Row  `json:"valid"`
		Refused []Row  `json:"refused"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode testdata/catchup/%s.json: %v", name, err)
	}
	if file.Type != name || len(file.Valid) == 0 || len(file.Refused) == 0 {
		t.Fatalf("testdata/catchup/%s.json names type %q with %d valid and %d refused values; want %s with at least one of each",
			name, file.Type, len(file.Valid), len(file.Refused), name)
	}
	return file.Valid, file.Refused
}

// Each committed topic text decodes to its topic and its topic encodes to it, and each refused
// value is refused. src/envoy-catchup.test.ts runs the same file.
func TestEveryCatchupTopicTextVectorDecodesAndEncodes(t *testing.T) {
	t.Parallel()
	type row struct {
		Name  string `json:"name"`
		Bytes []byte `json:"bytes"`
		Topic string `json:"topic"`
	}
	valid, refused := readCatchupRows[row](t, "CatchupTopicText")
	for _, r := range valid {
		if topic, err := listenerwire.DecodeCatchupTopicText(r.Bytes); err != nil || topic != r.Topic {
			t.Errorf("valid %q decodes to %.40q, %v; want %.40q", r.Name, topic, err, r.Topic)
		}
		if encoded, err := listenerwire.EncodeCatchupTopicText(r.Topic); err != nil || !bytes.Equal(encoded, r.Bytes) {
			t.Errorf("valid %q encodes to %.40q, %v; want %.40q", r.Name, encoded, err, r.Bytes)
		}
	}
	for _, r := range refused {
		if topic, err := listenerwire.DecodeCatchupTopicText(r.Bytes); err == nil {
			t.Errorf("refused %q decodes to %.40q", r.Name, topic)
		}
	}
}

// Each committed authority's parts decode to it, it encodes to them and its context id is the
// one native.ContextID gives, and each refused set of parts is refused. src/envoy-catchup.test.ts
// runs the same file.
func TestEveryCatchupAuthorityPartsVectorDecodesAndEncodes(t *testing.T) {
	t.Parallel()
	type row struct {
		Name     string   `json:"name"`
		SID      string   `json:"sid"`
		Ctx      string   `json:"ctx"`
		Parts    [][]byte `json:"parts"`
		Scope    string   `json:"scope"`
		ReadOnly bool     `json:"read_only"`
		Projects []string `json:"projects"`
	}
	valid, refused := readCatchupRows[row](t, "CatchupAuthorityParts")
	for _, r := range valid {
		if ctx, err := native.ContextID(r.SID, r.Scope, r.ReadOnly, r.Projects); err != nil || ctx != r.Ctx {
			t.Errorf("valid %q names context %s, but its authority's id is %s, %v", r.Name, r.Ctx, ctx, err)
		}
		scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(r.SID, r.Ctx, r.Parts)
		if err != nil || scope != r.Scope || readOnly != r.ReadOnly || !slices.Equal(projects, r.Projects) {
			t.Errorf("valid %q decodes to %q, %t, %q, %v; want %q, %t, %q", r.Name, scope, readOnly, projects, err, r.Scope, r.ReadOnly, r.Projects)
		}
		parts, err := listenerwire.EncodeCatchupAuthorityParts(r.SID, r.Scope, r.ReadOnly, r.Projects)
		if err != nil || !reflect.DeepEqual(parts, r.Parts) {
			t.Errorf("valid %q encodes to %q, %v; want %q", r.Name, parts, err, r.Parts)
		}
	}
	for _, r := range refused {
		if scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(r.SID, r.Ctx, r.Parts); err == nil {
			t.Errorf("refused %q decodes to %.40q, %t, %q", r.Name, scope, readOnly, projects)
		}
	}
}

// The largest legal value of each of a context's records encodes within its stated bytes, each
// the encoding with every field at its longest and numbers of 20 digits: a head, the collection
// record of an abandoned creation and an owner's retirement request below theirs, since the
// codecs write numbers of at most native.JSONSequenceMax, 16 digits, and a creation record and a
// sync record, whose every field is fixed, to exactly 21 bytes and CatchupContextSyncMaxBytes. A
// head one list item past its bound is refused, one padded to exactly CatchupContextHeadMaxBytes
// decodes and one byte more does not. A topic text is at most CatchupTopicMaxBytes, and an
// authority past one part spans parts of CatchupAuthorityPartMaxBytes, the last one shorter, and
// one part one byte past that is refused.
func TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes(t *testing.T) {
	t.Parallel()
	digests := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%064x", i)
		}
		return out
	}
	// Each touched topic follows false and followed false, the longer word of a JSON boolean.
	touched := make([]listenerwire.CatchupHeadTouch, 2*listenerwire.CatchupTopicsMax)
	for i, digest := range digests(len(touched)) {
		touched[i] = listenerwire.CatchupHeadTouch{T: digest}
	}
	head := listenerwire.CatchupContextHead{
		Status:       listenerwire.CatchupStatusRegistered,
		StatusBefore: listenerwire.CatchupStatusRegistered,
		Registration: listenerwire.CatchupHeadRegistration{
			Seq:       &maximalSeq,
			Stream:    strings.Repeat("f", 64),
			ID:        maximalRequestID,
			Accepted:  digests(listenerwire.CatchupTopicsMax),
			Watermark: listenerwire.CatchupHeadWatermark{Seq: maximalSeq, At: maximalTime},
			Transfer:  &listenerwire.CatchupHeadTransfer{ID: maximalRequestID, Start: maximalSeq},
		},
		Follows: digests(listenerwire.CatchupTopicsMax),
		// An owner's retirement member comes only with a retirement change.
		Change:     listenerwire.CatchupHeadChange{ID: maximalRequestID, Kind: listenerwire.CatchupChangeRetirement, Topics: touched},
		Parts:      maximalSeq,
		Retirement: &listenerwire.CatchupHeadRetirement{Term: maximalSeq, Revision: maximalSeq},
		Collect:    &listenerwire.CatchupHeadCollect{Keys: maximalSeq},
		Lost:       listenerwire.CatchupLostStale,
	}
	raw, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("EncodeCatchup(the largest head): %v", err)
	}
	t.Logf("the largest head encodes to %d bytes", len(raw))
	if len(raw) > listenerwire.CatchupContextHeadMaxBytes {
		t.Errorf("the largest head encodes to %d bytes, past CatchupContextHeadMaxBytes = %d", len(raw), listenerwire.CatchupContextHeadMaxBytes)
	}
	padded := func(spaces int) []byte {
		return []byte(strings.Replace(string(raw), `,"follows"`, ","+strings.Repeat(" ", spaces)+`"follows"`, 1))
	}
	room := listenerwire.CatchupContextHeadMaxBytes - len(raw)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](padded(room)); err != nil {
		t.Errorf("a head of exactly CatchupContextHeadMaxBytes is refused: %v", err)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](padded(room + 1)); err == nil {
		t.Errorf("a head one byte past CatchupContextHeadMaxBytes decodes")
	}
	pastAccepted, pastFollows, pastTouched := head, head, head
	pastAccepted.Registration.Accepted = digests(listenerwire.CatchupTopicsMax + 1)
	pastFollows.Follows = digests(listenerwire.CatchupTopicsMax + 1)
	pastTouched.Change.Topics = append(slices.Clone(touched), listenerwire.CatchupHeadTouch{T: strings.Repeat("e", 64)})
	for name, over := range map[string]listenerwire.CatchupContextHead{
		"accepted digests": pastAccepted, "followed digests": pastFollows, "touched topics": pastTouched,
	} {
		if raw, err := listenerwire.EncodeCatchup(over); err == nil {
			t.Errorf("a head with its %s one past their bound encodes to %d bytes, want a refusal", name, len(raw))
		}
	}

	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil || string(creation) != `{"v":1,"create":true}` {
		t.Errorf("a creation record encodes to %s, %v; want the 21 bytes {\"v\":1,\"create\":true}", creation, err)
	}
	abandoned := encodedSize(t, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: maximalSeq}})
	sync := encodedSize(t, listenerwire.CatchupContextSync{Nonce: maximalRequestID})
	request := encodedSize(t, listenerwire.CatchupOwnerRetirementRequest{SessionID: maximalSessionID, ContextID: maximalContextID, Term: maximalSeq, Revision: maximalSeq})
	t.Logf("the largest abandoned creation, sync record and owner's retirement request encode to %d, %d and %d bytes", abandoned, sync, request)
	if abandoned > listenerwire.CatchupContextCreationMaxBytes {
		t.Errorf("the largest collection record of an abandoned creation encodes to %d bytes, past CatchupContextCreationMaxBytes = %d", abandoned, listenerwire.CatchupContextCreationMaxBytes)
	}
	if sync != listenerwire.CatchupContextSyncMaxBytes {
		t.Errorf("a sync record encodes to %d bytes, want CatchupContextSyncMaxBytes = %d", sync, listenerwire.CatchupContextSyncMaxBytes)
	}
	if request > listenerwire.CatchupOwnerRetirementRequestMaxBytes {
		t.Errorf("the largest owner's retirement request encodes to %d bytes, past CatchupOwnerRetirementRequestMaxBytes = %d", request, listenerwire.CatchupOwnerRetirementRequestMaxBytes)
	}

	longest := "notifications." + strings.Repeat("t", listenerwire.CatchupTopicMaxBytes-len("notifications."))
	if text, err := listenerwire.EncodeCatchupTopicText(longest); err != nil || len(text) != listenerwire.CatchupTopicMaxBytes {
		t.Errorf("the longest topic text encodes to %d bytes, %v; want CatchupTopicMaxBytes = %d", len(text), err, listenerwire.CatchupTopicMaxBytes)
	}
	if _, err := listenerwire.EncodeCatchupTopicText(longest + "t"); err == nil {
		t.Errorf("a topic text one byte past CatchupTopicMaxBytes encodes")
	}
	if _, err := listenerwire.DecodeCatchupTopicText([]byte(longest + "t")); err == nil {
		t.Errorf("a topic text one byte past CatchupTopicMaxBytes decodes")
	}

	const sid = "ses_a"
	scope, projects := strings.Repeat("s", 2*listenerwire.CatchupAuthorityPartMaxBytes+1000), []string{"INFRA", "LEGION"}
	ctx, err := native.ContextID(sid, scope, false, projects)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, false, projects)
	if err != nil {
		t.Fatalf("EncodeCatchupAuthorityParts(an authority past two parts): %v", err)
	}
	sizes := make([]int, len(parts))
	for i, part := range parts {
		sizes[i] = len(part)
	}
	last := 1000 + len(`["envoy-context-v1","ses_a","",false,["INFRA","LEGION"]]`)
	if want := []int{listenerwire.CatchupAuthorityPartMaxBytes, listenerwire.CatchupAuthorityPartMaxBytes, last}; !slices.Equal(sizes, want) {
		t.Errorf("an authority past two parts spans parts of %v bytes, want %v", sizes, want)
	}
	if gotScope, readOnly, gotProjects, err := listenerwire.DecodeCatchupAuthorityParts(sid, ctx, parts); err != nil || gotScope != scope || readOnly || !slices.Equal(gotProjects, projects) {
		t.Errorf("an authority past two parts decodes to a scope of %d bytes, %t, %q, %v", len(gotScope), readOnly, gotProjects, err)
	}
	reversed := slices.Clone(parts)
	slices.Reverse(reversed)
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, ctx, reversed); err == nil {
		t.Errorf("an authority's parts in reverse order decode")
	}
	// One part one byte past the bound is refused, though its bytes are the authority's.
	wide := strings.Repeat("s", listenerwire.CatchupAuthorityPartMaxBytes+1-len(`["envoy-context-v1","ses_a","",false,[]]`))
	wideCtx, err := native.ContextID(sid, wide, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	wideParts, err := listenerwire.EncodeCatchupAuthorityParts(sid, wide, false, nil)
	if err != nil || len(wideParts) != 2 || len(wideParts[0]) != listenerwire.CatchupAuthorityPartMaxBytes || len(wideParts[1]) != 1 {
		t.Fatalf("an authority one byte past one part encodes to %d parts, %v; want one of CatchupAuthorityPartMaxBytes and one of 1 byte", len(wideParts), err)
	}
	whole := append(slices.Clone(wideParts[0]), wideParts[1]...)
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, wideCtx, [][]byte{whole}); err == nil {
		t.Errorf("one authority part of CatchupAuthorityPartMaxBytes + 1 bytes decodes")
	}

	progress := listenerwire.CatchupPredecessorProgress{
		MailboxStreamID: strings.Repeat("m", native.StreamIDMaxBytes),
		Progress:        native.JSONSequenceMax,
		SentThrough:     native.JSONSequenceMax,
	}
	if raw, err := listenerwire.EncodeCatchup(progress); err != nil || len(raw) != listenerwire.CatchupPredecessorProgressMaxBytes {
		t.Errorf("the largest predecessor progress encodes to %d bytes, %v; want CatchupPredecessorProgressMaxBytes, %d", len(raw), err, listenerwire.CatchupPredecessorProgressMaxBytes)
	}
	progress.SentThrough--
	if _, err := listenerwire.EncodeCatchup(progress); err == nil {
		t.Errorf("a predecessor progress whose progress is past sent_through encodes")
	}
}
