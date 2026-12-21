package listenerwire

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The decoder and encoder of every catch-up body and record, by the field tables of
// catchup_generated.go, which packages/contracts' scripts/gen-go.ts writes from the one
// declaration in src/envoy-catchup-shapes.ts: the twin of src/envoy-catchup-codec.ts, and both run
// the vectors under testdata/catchup/. A decoder reads JSON as native's decoders do (UTF-8, no
// escaped lone surrogate, digits alone for a number, each name matched exactly), refuses a missing
// or malformed field and a value past its bound, and keeps its shape's compatibility rule: a body
// ignores a field it does not know, a record refuses one and any other protocol, and a context
// value and a budget record one and any other v. The encoder writes each field in table order as
// ECMAScript's JSON.stringify writes it, and refuses what the decoder refuses. Where a field is one
// of native's shapes (the catch-up gap, the stored-read page, the context commit answer, the binding
// and the challenge answer), native's type and codec read and write it, from the field's own raw
// text, and a native shape (catchupNative) is a piece of native's catch-up codec whole, which that
// piece's own codec reads and writes. Two values of a context's records are bytes rather than JSON,
// and have codecs of their own here: a topic text (DecodeCatchupTopicText) and the authority parts
// (DecodeCatchupAuthorityParts). A message of an authority subject or of the pass subject, a record
// or a validation record, is read with its sequence and header by DecodeCatchupChained.

// catchupKind is the JSON type and rule of one field (CatchupFieldType in the TypeScript).
type catchupKind int

const (
	catchupRandomID catchupKind = iota
	catchupDigest
	catchupSession
	catchupContext
	catchupStreamID
	catchupRecoveryID
	catchupCount
	catchupBool
	catchupTime
	catchupText
	catchupWord
	catchupSegment
	catchupProject
	catchupRepositoryOwner
	catchupRepositoryName
	catchupSubject
	catchupTopic
	catchupEnum
	catchupObject
	catchupList
	catchupGap
	catchupPage
	catchupCommit
	catchupBinding
	catchupChallenge
)

// catchupShapeKind is a shape's compatibility rule: a body ignores a field it does not know; a
// record carries protocol and refuses an unknown field; a context value and a budget record carry
// v and refuse one; a record part refuses one, as the value that holds it; a native shape keeps
// its native piece's own.
type catchupShapeKind int

const (
	catchupBody catchupShapeKind = iota
	catchupRecord
	catchupContextValue
	catchupBudgetRecord
	catchupRecordPart
	catchupRecoveryRecord
	catchupNative
)

// catchupField is one field of a shape, or a list's item, which has no name. A maxBytes or
// maxItems of 0 is no bound of the field's own: the token answer's scope and projects, and lists
// the encoding of their record bounds. A nullable field is always present, null for none, which
// its Go value holds as a nil pointer or an empty string.
type catchupField struct {
	json, goName       string
	kind               catchupKind
	optional, nullable bool
	allowEmpty         bool
	min, max           uint64
	maxBytes           int
	list, shape        string
	item               *catchupField
	minItems, maxItems uint64
	unique, sorted     bool
	by                 string
}

type catchupShape struct {
	kind catchupShapeKind
	// native is a native shape's piece (catchupNativePieces).
	native string
	// protocol is a record's protocol where it is not CatchupRecordProtocol.
	protocol uint64
	// answer is a shape of request_id and exactly one of result and refusal.
	answer   bool
	maxBytes int
	// refusalMaxBytes is, for an answer whose refusals are shorter than its result, the longest
	// encoding of one that carries a refusal.
	refusalMaxBytes int
	fields          []catchupField
}

// catchupNativePiece is a piece of native's catch-up codec that a native shape is: its decoder of
// the piece's JSON text and its encoder of a value of the shape's type, whose underlying type is
// the piece's.
type catchupNativePiece struct {
	decode func(raw []byte) (any, error)
	encode func(v reflect.Value) ([]byte, error)
}

// catchupNativePieces is each piece a native shape may be, by the name its table gives it.
var catchupNativePieces = map[string]catchupNativePiece{
	"progress_report": {
		decode: func(raw []byte) (any, error) { return native.DecodeProgressReport(raw) },
		encode: func(v reflect.Value) ([]byte, error) {
			return native.EncodeProgressReport(nativeValue[native.ProgressReport](v))
		},
	},
	"predecessor_mail": {
		decode: func(raw []byte) (any, error) { return native.DecodePredecessorMail(raw) },
		encode: func(v reflect.Value) ([]byte, error) {
			return native.EncodePredecessorMail(nativeValue[native.PredecessorMail](v)), nil
		},
	},
	"inherited_request": {
		decode: func(raw []byte) (any, error) { return native.DecodeInheritedReadRequest(raw) },
		encode: func(v reflect.Value) ([]byte, error) {
			return native.EncodeInheritedReadRequest(nativeValue[native.InheritedReadRequest](v))
		},
	},
	"inherited_answer": {
		decode: func(raw []byte) (any, error) { return native.DecodeInheritedReadAnswer(raw) },
		encode: func(v reflect.Value) ([]byte, error) {
			return native.EncodeInheritedReadAnswer(nativeValue[native.InheritedReadAnswer](v))
		},
	},
}

// nativeValue is v, a value of a native shape's type, as the native piece's type T it is defined
// on.
func nativeValue[T any](v reflect.Value) T {
	return v.Convert(reflect.TypeFor[T]()).Interface().(T)
}

// catchupWordPattern is one lowercase ASCII word.
var catchupWordPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// errCatchup is every refusal of the catch-up codec.
var errCatchup = errors.New("listenerwire: a catch-up value is refused")

func catchupFail(what, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", errCatchup, what, fmt.Sprintf(format, args...))
}

// ErrCatchupListPastBound is wrapped by DecodeCatchup's error, beside the codec's refusal, when the
// value refused holds a list of more items than its bound, such as a registration's topics past
// CatchupTopicsMax: a caller that answers that cause apart from every other malformed body tells it
// by errors.Is. The codec stops at the first refusal it meets, so the value may break other rules
// too.
var ErrCatchupListPastBound = errors.New("listenerwire: a catch-up list holds more items than its bound")

// DecodeCatchup is the catch-up value of type T that raw holds. It refuses text the TypeScript
// twin refuses: not one JSON object, a missing or malformed field, a value past its bound, an
// answer with neither or both of result and refusal, a form T does not allow, and for a record a
// field it does not know, another protocol or an encoding past its shape's bound, or past its
// shape's refusal bound for an answer that carries a refusal.
func DecodeCatchup[T CatchupWireType](raw []byte) (T, error) {
	var v T
	name := reflect.TypeOf(v).Name()
	shape := catchupShapes[name]
	if shape.maxBytes > 0 && len(raw) > shape.maxBytes {
		return v, catchupFail(name, "an encoding of %d bytes, past %d", len(raw), shape.maxBytes)
	}
	if err := checkCatchupJSON(raw); err != nil {
		return v, catchupFail(name, "%v", err)
	}
	if err := decodeCatchupShape(name, name, raw, reflect.ValueOf(&v).Elem()); err != nil {
		var zero T
		return zero, err
	}
	if shape.refusalMaxBytes > 0 && len(raw) > shape.refusalMaxBytes && !reflect.ValueOf(v).FieldByName(catchupGoName(name, "refusal")).IsNil() {
		var zero T
		return zero, catchupFail(name, "a refusal answer of %d bytes, past %d", len(raw), shape.refusalMaxBytes)
	}
	return v, nil
}

// EncodeCatchup is the JSON text of v: its fields in table order, each as JSON.stringify writes it,
// a record's protocol first. It refuses what DecodeCatchup refuses, so DecodeCatchup takes back
// what it writes.
func EncodeCatchup[T CatchupWireType](v T) ([]byte, error) {
	name := reflect.TypeOf(v).Name()
	raw, err := appendCatchupShape(nil, name, reflect.ValueOf(v))
	if err != nil {
		return nil, catchupFail(name, "%v", err)
	}
	if _, err := DecodeCatchup[T](raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// CatchupChainedRecord is a record fan-out's owner of partition 0 chains on its subject, each
// naming the message stored just before it as its PredecessorSeq: a repository key's authority
// record and the pass record.
type CatchupChainedRecord interface {
	CatchupRepositoryAuthorityRecord | CatchupPassRecord
}

// CatchupChainLink is a message of an authority subject or of the pass subject as
// DecodeCatchupChained reads it.
type CatchupChainLink[T CatchupChainedRecord] struct {
	// Validation is true for a validation record, which holds no Record.
	Validation bool
	Record     T
	// Names is the sequence of the message the link names: a validation record's header value, or
	// a record's PredecessorSeq.
	Names uint64
}

// DecodeCatchupChained is the message stored at seq in ENVOY_NOTIFICATIONS on a subject whose
// records are T's, a repository key's authority subject or the pass subject, with the values of its
// CatchupAuthorityValidationHeader, validation, and its body. A message with a value of that header
// is a validation record: it holds exactly one value, in native.FormatSequence's form, and a body of
// no bytes, and names the sequence that value is. A message with none is a record DecodeCatchup
// reads from body, and names its PredecessorSeq. It refuses anything else, and a message at sequence
// 0 or naming a sequence not below its own. It reads no other message: a reader or a walk that
// reaches a validation record reads the message at the sequence it names in its place, none where it
// names 0, once the record's claim holds as CatchupAuthorityValidationHeader states. The TypeScript
// twin is decodeCatchupChained in src/envoy-catchup-codec.ts, and both run
// testdata/catchup/CatchupAuthorityChain.json.
func DecodeCatchupChained[T CatchupChainedRecord](seq uint64, validation []string, body []byte) (CatchupChainLink[T], error) {
	var link CatchupChainLink[T]
	name := reflect.TypeOf(link.Record).Name()
	if seq == 0 {
		return link, catchupFail(name, "0 is no sequence of a stored message")
	}
	if len(validation) > 0 {
		names, ok := native.ParseSequence(validation[0])
		switch {
		case len(validation) != 1:
			return link, catchupFail(name, "a validation record of %d values", len(validation))
		case len(body) != 0:
			return link, catchupFail(name, "a validation record with a body")
		case !ok:
			return link, catchupFail(name, "a validation value %q not in FormatSequence's form", validation[0])
		case names >= seq:
			return link, catchupFail(name, "a validation record at %d naming %d, not below it", seq, names)
		}
		return CatchupChainLink[T]{Validation: true, Names: names}, nil
	}
	record, err := DecodeCatchup[T](body)
	if err != nil {
		return link, err
	}
	var names uint64
	switch r := any(record).(type) {
	case CatchupRepositoryAuthorityRecord:
		names = r.PredecessorSeq
	case CatchupPassRecord:
		names = r.PredecessorSeq
	}
	if names >= seq {
		return link, catchupFail(name, "a record at %d whose predecessor_seq %d is not below it", seq, names)
	}
	return CatchupChainLink[T]{Record: record, Names: names}, nil
}

// CatchupReplaySubject is the operator's replay under identity, one subject token:
// envoy.catchup.v1.replay.operator.<identity>.
func CatchupReplaySubject(identity string) (string, error) {
	if !native.ValidSubjectToken(identity) {
		return "", fmt.Errorf("listenerwire: %q is not an operator identity of one subject token", identity)
	}
	subject := native.CatchupPrefix + CatchupReplayVerb + "." + CatchupOperatorKind + "." + identity
	if len(subject) > native.SubjectMaxBytes {
		return "", fmt.Errorf("listenerwire: a replay subject of %d bytes, past %d", len(subject), native.SubjectMaxBytes)
	}
	return subject, nil
}

// catchupDispatchUnfollowPrefix is every Dispatch identity's removal endpoint before its identity.
const catchupDispatchUnfollowPrefix = native.CatchupPrefix + string(CatchupVerbUnfollow) + "." + CatchupDispatchKind + "."

// CatchupDispatchUnfollowPattern is the subject of every Dispatch identity's removal endpoint,
// envoy.catchup.v1.unfollow.dispatch.*, which the service's endpoint and catch-up's subscribe row
// take.
const CatchupDispatchUnfollowPattern = catchupDispatchUnfollowPrefix + "*"

// CatchupDispatchUnfollowSubject is Dispatch's removal of a session's follow for Dispatch's
// identity, its machine id in the listener's spelling: envoy.catchup.v1.unfollow.dispatch.<identity>.
// It refuses an identity that is not one subject token, so one that holds '*' never widens it: the
// twin of catchupDispatchUnfollowSubject in src/envoy-catchup.ts.
func CatchupDispatchUnfollowSubject(identity string) (string, error) {
	if !native.ValidSubjectToken(identity) {
		return "", fmt.Errorf("listenerwire: %q is not a Dispatch identity of one subject token", identity)
	}
	subject := catchupDispatchUnfollowPrefix + identity
	if len(subject) > native.SubjectMaxBytes {
		return "", fmt.Errorf("listenerwire: a removal subject of %d bytes, past %d", len(subject), native.SubjectMaxBytes)
	}
	return subject, nil
}

// CatchupDispatchReplyPrefix is the prefix of Dispatch's reply family for Dispatch's identity,
// _INBOX_envoy.dispatch.<identity>, which Dispatch's connection takes as its inbox prefix. It refuses
// an identity that is not one subject token: the twin of catchupDispatchReplyPrefix in
// src/envoy-catchup.ts.
func CatchupDispatchReplyPrefix(identity string) (string, error) {
	if !native.ValidSubjectToken(identity) {
		return "", fmt.Errorf("listenerwire: %q is not a Dispatch identity of one subject token", identity)
	}
	prefix := CatchupDispatchInboxPrefix + identity
	if len(prefix) > native.SubjectMaxBytes {
		return "", fmt.Errorf("listenerwire: a reply prefix of %d bytes, past %d", len(prefix), native.SubjectMaxBytes)
	}
	return prefix, nil
}

// validGenerationKeyIdentity reports whether generation can stand in a generation key: a stream
// identity whose every '.'-separated token is non-empty, since a key token may be neither empty nor
// start or end the key.
func validGenerationKeyIdentity(generation string) bool {
	return native.ValidStreamID(generation) && !strings.HasPrefix(generation, ".") &&
		!strings.HasSuffix(generation, ".") && !strings.Contains(generation, "..")
}

// CatchupGenerationKey is the generation key of the bucket's logical generation generation, its
// stream identity: g.<generation>. It refuses a generation that cannot stand in a key.
func CatchupGenerationKey(generation string) (string, error) {
	if !validGenerationKeyIdentity(generation) {
		return "", fmt.Errorf("listenerwire: %q is not a generation key's identity", generation)
	}
	return CatchupGenerationKeyToken + "." + generation, nil
}

// ParseCatchupGenerationKey is the generation a generation key names, and false for any other key
// of the bucket: a head key, h.sync, and every <ckey> key, whose 64 hexadecimal characters never
// start with g.
func ParseCatchupGenerationKey(key string) (string, bool) {
	generation, ok := strings.CutPrefix(key, CatchupGenerationKeyToken+".")
	if !ok || !validGenerationKeyIdentity(generation) {
		return "", false
	}
	return generation, true
}

// CatchupDeadLetterDedupeKey is the dedupe key of a dead letter's notice to its sender,
// envoy.dead-letter.<sid>.<ctx>.<the publication digest>: one notice for each refused publication
// of each context, however many times its intake runs.
func CatchupDeadLetterDedupeKey(sid, ctx, digest string) (string, error) {
	switch {
	case !native.ValidNativeSessionID(sid):
		return "", fmt.Errorf("listenerwire: %q is not a session id of the native path", sid)
	case !native.ValidContextID(ctx):
		return "", fmt.Errorf("listenerwire: %q is not a context id", ctx)
	case !lowerHex(digest, 64):
		return "", fmt.Errorf("listenerwire: %q is not a publication digest", digest)
	}
	return CatchupDeadLetterDedupePrefix + sid + "." + ctx + "." + digest, nil
}

// catchupLengthPrefixedSum is SHA-256 over parts, each as its byte length (an unsigned 64-bit
// big-endian integer) followed by its bytes, as native's digests are written.
func catchupLengthPrefixedSum(parts ...string) [sha256.Size]byte {
	size := 8 * len(parts)
	for _, part := range parts {
		size += len(part)
	}
	input := make([]byte, 0, size)
	for _, part := range parts {
		input = append(binary.BigEndian.AppendUint64(input, uint64(len(part))), part...)
	}
	return sha256.Sum256(input)
}

// CatchupBudgetKeyDigest is the digest a budget record's entry holds for its reservation key, the
// sending session sid and the logical publication's id, so a long publication id cannot make the
// record larger: SHA-256, in lowercase hexadecimal, over CatchupBudgetKeyDigestTag, sid and
// publicationID, each written as catchupLengthPrefixedSum writes its parts. It refuses a session id
// that is not one of the native path and a publication id that is empty or not UTF-8: the twin of
// catchupBudgetKeyDigest in src/envoy-catchup.ts.
func CatchupBudgetKeyDigest(sid, publicationID string) (string, error) {
	switch {
	case !native.ValidNativeSessionID(sid):
		return "", fmt.Errorf("listenerwire: %q is not a session id of the native path", sid)
	case publicationID == "" || !utf8.ValidString(publicationID):
		return "", fmt.Errorf("listenerwire: %q is not a publication id", publicationID)
	}
	sum := catchupLengthPrefixedSum(CatchupBudgetKeyDigestTag, sid, publicationID)
	return hex.EncodeToString(sum[:]), nil
}

// CatchupDispatchUnfollowChangeID is the change id a context's commit of Dispatch's removal takes,
// derived from Dispatch's change id change and the context id ctx, so that a retry takes effect once
// in each context: the first 16 bytes of SHA-256 over CatchupDispatchUnfollowChangeTag, change and
// ctx, each written as CatchupBudgetKeyDigest writes its parts, as 32 lowercase hexadecimal
// characters, the form of every change id. It refuses a change that is not a change id and a ctx
// that is not a context id: the twin of catchupDispatchUnfollowChangeId in src/envoy-catchup.ts.
func CatchupDispatchUnfollowChangeID(change, ctx string) (string, error) {
	switch {
	case !lowerHex(change, 32):
		return "", fmt.Errorf("listenerwire: %q is not a change id", change)
	case !native.ValidContextID(ctx):
		return "", fmt.Errorf("listenerwire: %q is not a context id", ctx)
	}
	sum := catchupLengthPrefixedSum(CatchupDispatchUnfollowChangeTag, change, ctx)
	return hex.EncodeToString(sum[:16]), nil
}

// checkCatchupJSON refuses JSON text that the TypeScript twin reads as other text than
// encoding/json does: bytes that are not UTF-8, which encoding/json reads as U+FFFD, and a \u
// escape of a surrogate that is not one half of a pair, which readNativeJson refuses. It restates
// native's checkJSONText, which that package does not export.
func checkCatchupJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("not UTF-8")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		unit, ok := escapedUnit(raw, i)
		switch {
		case !ok:
			i++
		case unit >= 0xd800 && unit <= 0xdbff:
			if low, ok := escapedUnit(raw, i+6); !ok || low < 0xdc00 || low > 0xdfff {
				return errors.New("an escaped lone surrogate")
			}
			i += 11
		case unit >= 0xdc00 && unit <= 0xdfff:
			return errors.New("an escaped lone surrogate")
		default:
			i += 5
		}
	}
	return nil
}

// escapedUnit is the UTF-16 code unit of the \uXXXX escape at raw[at:], and false when none stands
// there.
func escapedUnit(raw []byte, at int) (rune, bool) {
	if at+6 > len(raw) || raw[at] != '\\' || raw[at+1] != 'u' {
		return 0, false
	}
	value, err := strconv.ParseUint(string(raw[at+2:at+6]), 16, 16)
	return rune(value), err == nil
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// lowerHex reports whether value is exactly n lowercase hexadecimal characters.
func lowerHex(value string, n int) bool {
	return len(value) == n && strings.Trim(value, "0123456789abcdef") == ""
}

// validCatchupTopic reports whether subject is a followed subject: under notifications., of at
// most CatchupTopicMaxBytes, its tokens non-empty with '*' and '>' only as whole tokens and '>'
// only last, and no white space or control character. The rule of a transfer's followed subjects,
// restated because native does not export it.
func validCatchupTopic(subject string) bool {
	if !strings.HasPrefix(subject, "notifications.") || len(subject) > CatchupTopicMaxBytes {
		return false
	}
	if strings.ContainsFunc(subject, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		if token == "" || (strings.Contains(token, "*") && token != "*") ||
			(strings.Contains(token, ">") && (token != ">" || i != len(tokens)-1)) {
			return false
		}
	}
	return true
}

// validCatchupSubject reports whether subject is a subject with no wildcard: subject tokens joined
// by '.', of at most native.SubjectMaxBytes.
func validCatchupSubject(subject string) bool {
	if len(subject) > native.SubjectMaxBytes {
		return false
	}
	for token := range strings.SplitSeq(subject, ".") {
		if !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

// canonicalCatchupTime is t as a catch-up value holds a time: RFC 3339 in UTC as time.RFC3339Nano
// writes it, the form of native's records.
func canonicalCatchupTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseCatchupTime(text string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || t.IsZero() || canonicalCatchupTime(t) != text {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// catchupNumber is raw as a whole number from min to max, digits alone as strconv.ParseUint reads
// them, so a sign, a fraction or an exponent is refused as the TypeScript twin refuses each.
func catchupNumber(raw json.RawMessage, min, max uint64) (uint64, bool) {
	var number uint64
	if isJSONNull(raw) || json.Unmarshal(raw, &number) != nil || number < min || number > max {
		return 0, false
	}
	return number, true
}

func catchupString(raw json.RawMessage) (string, bool) {
	var text string
	if isJSONNull(raw) || json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

// readCatchupObject reads raw as one JSON object.
func readCatchupObject(what string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, catchupFail(what, "not a JSON object")
	}
	return fields, nil
}

// catchupVersion is the field a stored value of shape carries first and the one value a decoder
// takes of it, and false for a shape that carries none: a record's protocol, its own where its
// table names one and else CatchupRecordProtocol, and a context value's or a budget record's v.
func catchupVersion(shape catchupShape) (string, uint64, bool) {
	switch shape.kind {
	case catchupRecord:
		return "protocol", cmp.Or(shape.protocol, CatchupRecordProtocol), true
	case catchupContextValue:
		return "v", CatchupContextValueVersion, true
	case catchupBudgetRecord:
		return "v", CatchupBudgetRecordVersion, true
	}
	return "", 0, false
}

// decodeCatchupShape reads raw, an object of shape name, into v, a struct of that type, then
// holds it to its shape's rule. A native shape's piece reads raw whole into v (decodeCatchupNative).
func decodeCatchupShape(what, name string, raw json.RawMessage, v reflect.Value) error {
	shape, ok := catchupShapes[name]
	if !ok {
		return fmt.Errorf("listenerwire: no catch-up shape %s", name)
	}
	if shape.kind == catchupNative {
		return decodeCatchupNative(what, shape, raw, v)
	}
	fields, err := readCatchupObject(what, raw)
	if err != nil {
		return err
	}
	versionName, version, versioned := catchupVersion(shape)
	if versioned {
		if got, ok := catchupNumber(fields[versionName], 0, native.JSONSequenceMax); !ok || got != version {
			return catchupFail(what, "unknown %s version %s", versionName, fields[versionName])
		}
	}
	if name == "CatchupRecoveryRecord" {
		for _, key := range []string{"epoch", "sync_completed"} {
			if _, held := fields[key]; held {
				return catchupFail(what, "%s belongs only to the context bucket", key)
			}
		}
	}
	if shape.kind != catchupBody && shape.kind != catchupRecoveryRecord {
		for key := range fields {
			known := versioned && key == versionName ||
				slices.ContainsFunc(shape.fields, func(f catchupField) bool { return f.json == key })
			if !known {
				return catchupFail(what, "unknown field %s", key)
			}
		}
	}
	for _, field := range shape.fields {
		value, present := fields[field.json]
		// The existing recovery reader treats an omitted or null previous identity as empty.
		// Encoders still write it explicitly, even when empty.
		if field.kind == catchupStreamID && field.allowEmpty && (!present || isJSONNull(value)) {
			continue
		}
		if !present {
			if field.optional {
				continue
			}
			return catchupFail(what, "missing field %s", field.json)
		}
		if field.nullable && isJSONNull(value) {
			continue
		}
		if err := decodeCatchupValue(what+" "+field.json, field, value, v.FieldByName(field.goName)); err != nil {
			return err
		}
	}
	if shape.answer {
		held := 0
		for _, field := range shape.fields {
			if _, ok := fields[field.json]; ok && field.json != "request_id" {
				held++
			}
		}
		if held != 1 {
			return catchupFail(what, "an answer carries not exactly one of its fields beside request_id")
		}
	}
	return catchupRule(what, v.Addr().Interface())
}

// decodeCatchupNative reads raw with the own decoder of the native piece that shape is, into v, a
// value of the shape's type, which is defined on the piece's.
func decodeCatchupNative(what string, shape catchupShape, raw json.RawMessage, v reflect.Value) error {
	piece, ok := catchupNativePieces[shape.native]
	if !ok {
		return fmt.Errorf("listenerwire: no native catch-up piece %q", shape.native)
	}
	decoded, err := piece.decode(raw)
	if err != nil {
		return catchupFail(what, "%v", err)
	}
	v.Set(reflect.ValueOf(decoded).Convert(v.Type()))
	return nil
}

// setOptional sets out, a field or a pointer field, to value.
func setOptional(out reflect.Value, value reflect.Value) {
	if out.Kind() == reflect.Pointer {
		p := reflect.New(out.Type().Elem())
		p.Elem().Set(value)
		out.Set(p)
		return
	}
	out.Set(value)
}

// decodeCatchupValue reads raw, the value of one field or list item, into out.
func decodeCatchupValue(what string, field catchupField, raw json.RawMessage, out reflect.Value) error {
	switch field.kind {
	case catchupCount:
		number, ok := catchupNumber(raw, field.min, field.max)
		if !ok {
			return catchupFail(what, "not a whole number from %d to %d", field.min, field.max)
		}
		setOptional(out, reflect.ValueOf(number))
	case catchupBool:
		var b bool
		if isJSONNull(raw) || json.Unmarshal(raw, &b) != nil {
			return catchupFail(what, "not true or false")
		}
		setOptional(out, reflect.ValueOf(b))
	case catchupTime:
		text, _ := catchupString(raw)
		t, ok := parseCatchupTime(text)
		if !ok {
			return catchupFail(what, "not a canonical RFC 3339 time in UTC")
		}
		out.Set(reflect.ValueOf(t))
	case catchupObject:
		value := reflect.New(out.Type())
		if out.Kind() == reflect.Pointer {
			value = reflect.New(out.Type().Elem())
		}
		if err := decodeCatchupShape(what, field.shape, raw, value.Elem()); err != nil {
			return err
		}
		setOptional(out, value.Elem())
	case catchupList:
		return decodeCatchupList(what, field, raw, out)
	case catchupGap:
		gap, err := native.DecodeCatchupGap(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		out.Set(reflect.ValueOf(gap))
	case catchupPage:
		page, err := decodeCatchupPage(what, raw)
		if err != nil {
			return err
		}
		setOptional(out, reflect.ValueOf(page))
	case catchupCommit:
		answer, err := native.DecodeContextCommitAnswer(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		setOptional(out, reflect.ValueOf(answer))
	case catchupBinding:
		binding, err := native.DecodeContextBinding(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		setOptional(out, reflect.ValueOf(binding))
	case catchupChallenge:
		challenge, err := native.DecodeContextChallenge(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		setOptional(out, reflect.ValueOf(challenge))
	default:
		text, ok := catchupString(raw)
		if !ok {
			return catchupFail(what, "not a string")
		}
		if rule, valid := validCatchupText(field, text); !valid {
			return catchupFail(what, "not %s", rule)
		}
		out.SetString(text)
	}
	return nil
}

// validCatchupText reports whether text is a value of field's string kind, and names the rule.
func validCatchupText(field catchupField, text string) (string, bool) {
	switch field.kind {
	case catchupRandomID:
		return "128 random bits as 32 lowercase hexadecimal characters", lowerHex(text, 32)
	case catchupDigest:
		return "a digest of 64 lowercase hexadecimal characters", lowerHex(text, 64)
	case catchupSession:
		return "a session id of the native path", native.ValidNativeSessionID(text)
	case catchupContext:
		return "a context id", native.ValidContextID(text)
	case catchupStreamID:
		return "a stream identity", field.allowEmpty && text == "" || native.ValidStreamID(text)
	case catchupRecoveryID:
		return "one graphic word within its UTF-8 byte bound", validRecoveryID(text, field.maxBytes)
	case catchupText:
		return fmt.Sprintf("non-empty text with no control character, of at most %d bytes where 0 is no bound", field.maxBytes),
			text != "" && (field.maxBytes == 0 || len(text) <= field.maxBytes) && !strings.ContainsFunc(text, unicode.IsControl)
	case catchupWord:
		return fmt.Sprintf("one lowercase word of at most %d bytes", field.maxBytes),
			len(text) <= field.maxBytes && catchupWordPattern.MatchString(text)
	case catchupSegment:
		return "one subject token", native.ValidSubjectToken(text)
	case catchupProject:
		return "a project key", catchupProjectKeyPattern.MatchString(text)
	case catchupRepositoryOwner:
		return "a repository owner in lower case", catchupRepositoryOwnerPattern.MatchString(text)
	case catchupRepositoryName:
		return "a repository name in lower case", catchupRepositoryNamePattern.MatchString(text) && text != "." && text != ".."
	case catchupSubject:
		return "a subject with no wildcard", validCatchupSubject(text)
	case catchupTopic:
		return "a followed subject under notifications.", validCatchupTopic(text)
	case catchupEnum:
		words := catchupClosedLists[field.list]
		return "one of " + strings.Join(words, ", "), slices.Contains(words, text)
	}
	return fmt.Sprintf("a value of kind %d", field.kind), false
}

func decodeCatchupList(what string, field catchupField, raw json.RawMessage, out reflect.Value) error {
	var items []json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &items) != nil {
		return catchupFail(what, "not a list")
	}
	n := uint64(len(items))
	if field.maxItems > 0 && n > field.maxItems {
		return fmt.Errorf("%w: %w", ErrCatchupListPastBound, catchupFail(what, "not a list of %d to %d items, where 0 is no bound", field.minItems, field.maxItems))
	}
	if n < field.minItems {
		return catchupFail(what, "not a list of %d to %d items, where 0 is no bound", field.minItems, field.maxItems)
	}
	list := reflect.MakeSlice(out.Type(), len(items), len(items))
	keys := make([]string, len(items))
	for i, item := range items {
		element := list.Index(i)
		if err := decodeCatchupValue(fmt.Sprintf("%s[%d]", what, i), *field.item, item, element); err != nil {
			return err
		}
		keys[i] = element.String()
		if field.by != "" {
			keys[i] = element.FieldByName(catchupGoName(field.item.shape, field.by)).String()
		}
	}
	for i := 1; i < len(keys); i++ {
		if field.sorted && keys[i-1] >= keys[i] {
			return catchupFail(what, "not each once in ascending order")
		}
	}
	if field.unique && len(slices.Compact(slices.Sorted(slices.Values(keys)))) != len(keys) {
		return catchupFail(what, "names an item twice")
	}
	out.Set(list)
	return nil
}

// catchupGoName is the Go name of shape's field named jsonName.
func catchupGoName(shape, jsonName string) string {
	for _, field := range catchupShapes[shape].fields {
		if field.json == jsonName {
			return field.goName
		}
	}
	return ""
}

// decodeCatchupPage reads a stored-read page as native.EncodeStoredReadPage writes it, ignoring a
// field it does not know as a body does.
func decodeCatchupPage(what string, raw json.RawMessage) (native.StoredReadPage, error) {
	fields, err := readCatchupObject(what, raw)
	if err != nil {
		return native.StoredReadPage{}, err
	}
	var page native.StoredReadPage
	if streamID, ok := catchupString(fields["stream_id"]); !ok || !native.ValidStreamID(streamID) {
		return page, catchupFail(what, "stream_id is no stream id")
	} else {
		page.StreamID = streamID
	}
	var messages []json.RawMessage
	if isJSONNull(fields["messages"]) || json.Unmarshal(fields["messages"], &messages) != nil || len(messages) > native.StoredReadPageMaxItems {
		return page, catchupFail(what, "messages is not a list of at most %d", native.StoredReadPageMaxItems)
	}
	page.Messages = make([]native.StoredReadItem, len(messages))
	for i, message := range messages {
		itemWhat := fmt.Sprintf("%s messages[%d]", what, i)
		if page.Messages[i], err = decodeCatchupPageItem(itemWhat, message); err != nil {
			return page, err
		}
	}
	nextSeq, ok := catchupNumber(fields["next_seq"], 0, native.JSONSequenceMax)
	if !ok {
		return page, catchupFail(what, "next_seq is not a sequence")
	}
	page.NextSeq = nextSeq
	gapRaw, present := fields["gap"]
	if !present {
		return page, catchupFail(what, "missing field gap")
	}
	if page.Gap, err = native.DecodeCatchupGap(gapRaw); err != nil {
		return page, catchupFail(what, "%v", err)
	}
	if isJSONNull(fields["bound_ended"]) || json.Unmarshal(fields["bound_ended"], &page.BoundEnded) != nil {
		return page, catchupFail(what, "bound_ended is not true or false")
	}
	if wait, ok := catchupNumber(fields["max_wait_ms"], 0, native.JSONSequenceMax); !ok || wait != native.StoredReadMaxWaitMs {
		return page, catchupFail(what, "max_wait_ms is not %d", native.StoredReadMaxWaitMs)
	}
	return page, nil
}

func decodeCatchupPageItem(what string, raw json.RawMessage) (native.StoredReadItem, error) {
	fields, err := readCatchupObject(what, raw)
	if err != nil {
		return native.StoredReadItem{}, err
	}
	var item native.StoredReadItem
	var ok bool
	if item.Seq, ok = catchupNumber(fields["seq"], 0, native.JSONSequenceMax); !ok {
		return item, catchupFail(what, "seq is not a sequence")
	}
	if item.Subject, ok = catchupString(fields["subject"]); !ok || item.Subject == "" || len(item.Subject) > native.SubjectMaxBytes {
		return item, catchupFail(what, "subject is not a subject")
	}
	stamp, _ := catchupString(fields["stored_at"])
	if item.StoredAt, ok = native.ParseNatsTimeStamp(stamp); !ok {
		return item, catchupFail(what, "stored_at is not a Nats-Time-Stamp")
	}
	envelope, ok := catchupString(fields["envelope"])
	if !ok {
		return item, catchupFail(what, "envelope is not base64")
	}
	if item.Envelope, err = base64.StdEncoding.DecodeString(envelope); err != nil || base64.StdEncoding.EncodeToString(item.Envelope) != envelope {
		return item, catchupFail(what, "envelope is not canonical standard base64")
	}
	return item, nil
}

// exactlyOne refuses a value that holds not exactly one of forms, or holds one in part: each form
// is whether each field of a group that comes together is held. It is the twin of exactlyOne in
// src/envoy-catchup-codec.ts, whose rule names each form.
func exactlyOne(what, rule string, forms ...[]bool) error {
	whole := 0
	for _, form := range forms {
		held := 0
		for _, h := range form {
			if h {
				held++
			}
		}
		if held > 0 && held < len(form) {
			return catchupFail(what, "not exactly one of %s", rule)
		}
		if held == len(form) {
			whole++
		}
	}
	if whole != 1 {
		return catchupFail(what, "not exactly one of %s", rule)
	}
	return nil
}

// readStart refuses a read that holds not exactly one start: since, or stream_id with after_seq.
func readStart(what string, since time.Time, streamID string, afterSeq *uint64) error {
	return exactlyOne(what, "since, and stream_id and after_seq", []bool{!since.IsZero()}, []bool{streamID != "", afterSeq != nil})
}

// sessionMailbox refuses a mailbox subject that is not a session mailbox: the recipient's own, or a
// predecessor's whose copy an inherited read sent the recipient.
func sessionMailbox(what, subject string) error {
	rest, found := strings.CutPrefix(subject, native.SessionMailboxPrefix)
	sid, ctx, cut := strings.Cut(rest, ".")
	if !found || !cut || !native.ValidNativeSessionID(sid) || !native.ValidContextID(ctx) {
		return catchupFail(what, "mailbox_subject is not a session mailbox")
	}
	return nil
}

// onlyWhen refuses a field held when allowed is false, and one missing when required is true.
func onlyWhen(what, name string, held, allowed, required bool) error {
	if held && !allowed {
		return catchupFail(what, "%s does not come with this value", name)
	}
	if !held && required {
		return catchupFail(what, "missing field %s", name)
	}
	return nil
}

func firstWatermark(what string, accountedSeq uint64, accountedAt time.Time) error {
	if accountedSeq > 0 && accountedAt.IsZero() {
		return catchupFail(what, "accounted_seq is above 0 with no accounted_at")
	}
	return nil
}

// catchupRule holds v, a pointer to a decoded value, to its shape's rule beyond its fields' own:
// the twin of RULES in src/envoy-catchup-codec.ts.
func catchupRule(what string, v any) error {
	switch v := v.(type) {
	case *CatchupRecoveryRecord:
		return recoveryIdentities(what, v.PreviousStreamID, v.StreamID)
	case *CatchupBucketRecoveryRecord:
		return recoveryIdentities(what, v.PreviousStreamID, v.StreamID)
	case *CatchupPredecessorProgress:
		if v.Progress > v.SentThrough {
			return catchupFail(what, "progress is past sent_through")
		}
	case *CatchupRefusal:
		retry := slices.Contains(catchupRetryRefusals, string(v.Code))
		return errors.Join(
			onlyWhen(what, "retry_after_ms", v.RetryAfterMs != nil, retry, retry),
			onlyWhen(what, "reason", v.Reason != "", v.Code == CatchupRefusalUnavailable, false),
			onlyWhen(what, "retirement_seq", v.RetirementSeq != nil, v.Code == CatchupRefusalRetired, v.Code == CatchupRefusalRetired),
			onlyWhen(what, "subject", v.Subject != "", slices.Contains(catchupTopicRefusals, string(v.Code)), false),
		)
	case *CatchupReserveResult:
		return onlyWhen(what, "instance", v.Instance != "", v.Counted, v.Counted)
	case *CatchupBudgetEntry:
		return exactlyOne(what, "o, and c", []bool{v.OpenMadeMicros != nil}, []bool{v.ChargedMadeMicros != nil})
	case *CatchupCatchupRequest:
		return exactlyOne(what, "mailbox_seq, and mailbox_stream_id and read_seq",
			[]bool{v.MailboxSeq != nil}, []bool{v.MailboxStreamID != "", v.ReadSeq != nil})
	case *CatchupQueuedRequest:
		if err := exactlyOne(what, "request, and inherited", []bool{v.Request != nil}, []bool{v.Inherited != nil}); err != nil {
			return err
		}
		if v.Inherited != nil && len(v.Inherited.Progress) > 0 {
			return catchupFail(what, "a queued inherited read carries a progress report, which its endpoint stores")
		}
	case *CatchupTailResult:
		if v.RestoredThrough == nil {
			return nil
		}
		if _, err := native.DecodeRestoredThrough(v.MailboxStreamID, v.TailSeq, strconv.AppendUint(nil, *v.RestoredThrough, 10)); err != nil {
			return catchupFail(what, "%v", err)
		}
	case *CatchupInheritedAnswer:
		if v.Result != nil && v.Result.Request != v.RequestID {
			return catchupFail(what, "result answers another request than request_id")
		}
	case *CatchupStoredReadRequest:
		return readStart(what, v.Since, v.StreamID, v.AfterSeq)
	case *CatchupDaemonReadRequest:
		err := errors.Join(readStart(what, v.Since, v.StreamID, v.AfterSeq),
			exactlyOne(what, "session_id and context_id, and project and role",
				[]bool{v.SessionID != "", v.ContextID != ""}, []bool{v.Project != "", v.Role != ""}))
		if err != nil || v.Project == "" {
			return err
		}
		if _, err := native.RoleMailboxSubject(v.Project, v.Role); err != nil {
			return catchupFail(what, "%v", err)
		}
	case *CatchupRegisterResult:
		if v.Commit.Seq != v.Commit.RegistrationSeq {
			return catchupFail(what, "the commit answer's seq is not its registration_seq")
		}
		return firstWatermark(what, v.AccountedSeq, v.AccountedAt)
	case *CatchupTailRegistration:
		return firstWatermark(what, v.AccountedSeq, v.AccountedAt)
	case *CatchupResolutionResult:
		pair := v.Outcome == CatchupResolutionPair
		return onlyWhen(what, "pair", v.Pair != nil, pair, pair)
	case *CatchupContextRecord:
		owner, registration := v.Kind == CatchupContextOwnerRetirement, v.Kind == CatchupContextRegistration
		return errors.Join(
			onlyWhen(what, "change", v.Change != "", !owner, !owner),
			onlyWhen(what, "registration_seq", v.RegistrationSeq != nil, !registration, !registration),
			onlyWhen(what, "term", v.Term != nil, owner, owner),
			onlyWhen(what, "named_seq", v.NamedSeq != nil, owner, owner),
		)
	case *CatchupPassProject:
		if err := onlyWhen(what, "last_succeeded_seq", v.LastSucceededSeq != nil, v.Outcome == CatchupPassFailed, false); err != nil {
			return err
		}
		if (v.Visibility == "") != (v.VisibilityRevision == nil) {
			return catchupFail(what, "visibility and visibility_revision come together")
		}
		if err := onlyWhen(what, "fanout_applied_revision", v.FanoutAppliedRevision != nil, v.VisibilityRevision != nil, false); err != nil {
			return err
		}
		if v.FanoutAppliedRevision != nil && *v.FanoutAppliedRevision > *v.VisibilityRevision {
			return catchupFail(what, "fanout_applied_revision is above visibility_revision")
		}
	case *CatchupRepositoryAuthorityRecord:
		key, projects := "", 0
		for _, repository := range v.Repositories {
			subject, err := native.RepositoryAuthoritySubject(repository.Owner, repository.Repo)
			if err != nil {
				return catchupFail(what, "%v", err)
			}
			if key != "" && subject != key {
				return catchupFail(what, "repositories of more than one key")
			}
			key = subject
			projects += len(repository.Projects)
		}
		if projects > CatchupAuthorityProjectsMax {
			return catchupFail(what, "more than %d projects in all", CatchupAuthorityProjectsMax)
		}
	case *CatchupAuthorityIndexKey:
		owner, name, cut := strings.Cut(v.Key, ".")
		if !cut || strings.Contains(name, ".") || !catchupRepositoryOwnerPattern.MatchString(owner) || !catchupRepositoryNamePattern.MatchString(name) {
			return catchupFail(what, "key is not an owner and a name in lower case, a dot of the name written _")
		}
	case *CatchupDeadLetterRecord:
		if (v.NoticeSubject == "") != (v.NoticeNonce == "") {
			return catchupFail(what, "notice_subject and notice_nonce come together")
		}
		return sessionMailbox(what, v.MailboxSubject)
	case *CatchupDeadLetterNotice:
		return sessionMailbox(what, v.MailboxSubject)
	case *CatchupContextHead:
		if v.Status == CatchupStatusUnknown {
			return catchupFail(what, "status is unknown, which only status_before is")
		}
		return onlyWhen(what, "retirement", v.Retirement != nil, v.Change.Kind == CatchupChangeRetirement, false)
	case *CatchupHeadRegistration:
		if (v.Seq == nil) != (v.Stream == "") {
			return catchupFail(what, "seq and stream are null together")
		}
	case *CatchupContextCreation:
		if !v.Create {
			return catchupFail(what, "create is not true")
		}
	case *CatchupDispatchAsker:
		if v.Kind == CatchupAskerPerson && len(v.ID) > CatchupDispatchPersonIDMaxBytes {
			return catchupFail(what, "a person's id past %d bytes", CatchupDispatchPersonIDMaxBytes)
		}
	case *CatchupDispatchUnfollowRequest:
		if v.Asker.Kind == CatchupAskerSession && v.Asker.ID != v.SessionID {
			return catchupFail(what, "a session asker's id is not sid")
		}
	case *CatchupDispatchUnfollowResult:
		return onlyWhen(what, "seq", v.Seq != nil, v.Contexts != 0, false)
	}
	return nil
}

// appendCatchupJSONString appends s as ECMAScript's JSON.stringify writes a string: a quote and a
// backslash escaped by a backslash, the five control characters with a short escape by it, every
// other byte below 0x20 as \u00xx in lowercase hexadecimal, and nothing else escaped. It restates
// native's appendJSONString, which that package does not export; encoding/json escapes more.
func appendCatchupJSONString(dst []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("text that is not UTF-8: %q", s)
	}
	const hexDigits = "0123456789abcdef"
	dst = append(dst, '"')
	for i := range len(s) {
		switch c := s[i]; c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			if c < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			} else {
				dst = append(dst, c)
			}
		}
	}
	return append(dst, '"'), nil
}

// catchupAbsent reports whether v, an optional field, holds no value.
func catchupAbsent(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Slice:
		return v.IsNil()
	case reflect.String:
		return v.Len() == 0
	}
	return v.IsZero()
}

func appendCatchupShape(dst []byte, name string, v reflect.Value) ([]byte, error) {
	shape := catchupShapes[name]
	if shape.kind == catchupNative {
		piece, ok := catchupNativePieces[shape.native]
		if !ok {
			return nil, fmt.Errorf("no native catch-up piece %q", shape.native)
		}
		encoded, err := piece.encode(v)
		return append(dst, encoded...), err
	}
	dst = append(dst, '{')
	first := true
	if name, version, versioned := catchupVersion(shape); versioned {
		dst = strconv.AppendUint(append(append(append(dst, '"'), name...), '"', ':'), version, 10)
		first = false
	}
	for _, field := range shape.fields {
		value := v.FieldByName(field.goName)
		if field.optional && catchupAbsent(value) {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		var err error
		if dst, err = appendCatchupJSONString(dst, field.json); err != nil {
			return nil, err
		}
		dst = append(dst, ':')
		if field.nullable && catchupAbsent(value) {
			dst = append(dst, "null"...)
			continue
		}
		if dst, err = appendCatchupValue(dst, field, value); err != nil {
			return nil, fmt.Errorf("%s: %w", field.json, err)
		}
	}
	return append(dst, '}'), nil
}

func appendCatchupValue(dst []byte, field catchupField, v reflect.Value) ([]byte, error) {
	if v.Kind() == reflect.Pointer && field.kind != catchupGap {
		if v.IsNil() {
			return nil, errors.New("missing value")
		}
		v = v.Elem()
	}
	switch field.kind {
	case catchupCount:
		if v.Uint() > native.JSONSequenceMax {
			return nil, fmt.Errorf("%d is above %d", v.Uint(), uint64(native.JSONSequenceMax))
		}
		return strconv.AppendUint(dst, v.Uint(), 10), nil
	case catchupBool:
		return strconv.AppendBool(dst, v.Bool()), nil
	case catchupTime:
		return appendCatchupJSONString(dst, canonicalCatchupTime(v.Interface().(time.Time)))
	case catchupObject:
		return appendCatchupShape(dst, field.shape, v)
	case catchupList:
		dst = append(dst, '[')
		for i := range v.Len() {
			if i > 0 {
				dst = append(dst, ',')
			}
			var err error
			if dst, err = appendCatchupValue(dst, *field.item, v.Index(i)); err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	case catchupGap:
		gap, _ := v.Interface().(*native.CatchupGap)
		if gap == nil {
			return append(dst, "null"...), nil
		}
		dst, err := appendCatchupJSONString(append(dst, `{"kind":`...), gap.Kind)
		if err != nil {
			return nil, err
		}
		return append(strconv.AppendUint(append(dst, `,"first_seq":`...), gap.FirstSeq, 10), '}'), nil
	case catchupPage:
		encoded, err := native.EncodeStoredReadPage(v.Interface().(native.StoredReadPage))
		return append(dst, encoded...), err
	case catchupCommit:
		encoded, err := native.EncodeContextCommitAnswer(v.Interface().(native.ContextCommitAnswer))
		return append(dst, encoded...), err
	case catchupBinding:
		encoded, err := native.EncodeContextBinding(v.Interface().(native.ContextBinding))
		return append(dst, encoded...), err
	case catchupChallenge:
		encoded, err := native.EncodeContextChallenge(v.Interface().(native.ContextChallenge))
		return append(dst, encoded...), err
	}
	return appendCatchupJSONString(dst, v.String())
}

// EncodeCatchupTopicText is the value of a topic text's key, <ckey>.topic.<topic> of
// envoy_context_records: the topic's UTF-8 bytes and nothing else, so the digest its key names
// proves it. It refuses a topic that is not a followed subject of at most CatchupTopicMaxBytes.
func EncodeCatchupTopicText(topic string) ([]byte, error) {
	if !utf8.ValidString(topic) || !validCatchupTopic(topic) {
		return nil, catchupFail("CatchupTopicText", "not a followed subject under notifications.")
	}
	return []byte(topic), nil
}

// DecodeCatchupTopicText is the topic a topic text's value holds. It refuses bytes that are not
// UTF-8, or not a followed subject of at most CatchupTopicMaxBytes.
func DecodeCatchupTopicText(value []byte) (string, error) {
	if !utf8.Valid(value) {
		return "", catchupFail("CatchupTopicText", "bytes that are not UTF-8")
	}
	if topic := string(value); validCatchupTopic(topic) {
		return topic, nil
	}
	return "", catchupFail("CatchupTopicText", "not a followed subject under notifications.")
}

// catchupAuthorityText is the UTF-8 JSON text a context id hashes, as native.ContextID writes it,
// for an authority whose projects are each once and in order.
func catchupAuthorityText(sid, scope string, readOnly bool, projects []string) ([]byte, error) {
	text := []byte{'['}
	var err error
	for _, member := range []string{native.ContextDomain, sid, scope} {
		if text, err = appendCatchupJSONString(text, member); err != nil {
			return nil, err
		}
		text = append(text, ',')
	}
	text = append(strconv.AppendBool(text, readOnly), ',', '[')
	for i, project := range projects {
		if i > 0 {
			text = append(text, ',')
		}
		if text, err = appendCatchupJSONString(text, project); err != nil {
			return nil, err
		}
	}
	return append(text, ']', ']'), nil
}

// DecodeCatchupAuthorityParts is the authority of context ctx of session sid that its parts hold,
// the values of <ckey>.authority.<n> in order (or of a change's staged parts,
// <ckey>.staged.<change>.<n>, which hold the same bytes): bytes n × CatchupAuthorityPartMaxBytes up
// to (n + 1) × CatchupAuthorityPartMaxBytes of the UTF-8 JSON text native.ContextID hashes,
// ["envoy-context-v1", sid, scope, read_only, projects]. It refuses no part, an empty part, a part
// past CatchupAuthorityPartMaxBytes or one before the last short of it, parts whose SHA-256 is not
// ctx, and any text but that array's one encoding with another session or domain, or a scope,
// read_only or projects a registration refuses: the twin of decodeCatchupAuthorityParts in
// src/envoy-catchup-codec.ts.
func DecodeCatchupAuthorityParts(sid, ctx string, parts [][]byte) (scope string, readOnly bool, projects []string, err error) {
	const what = "CatchupAuthorityParts"
	switch {
	case !native.ValidNativeSessionID(sid):
		return "", false, nil, catchupFail(what, "not a session id of the native path")
	case !native.ValidContextID(ctx):
		return "", false, nil, catchupFail(what, "not a context id")
	case len(parts) == 0:
		return "", false, nil, catchupFail(what, "no part")
	}
	total := 0
	for i, part := range parts {
		if len(part) == 0 || len(part) > CatchupAuthorityPartMaxBytes {
			return "", false, nil, catchupFail(fmt.Sprintf("%s part %d", what, i), "not 1 to %d bytes", CatchupAuthorityPartMaxBytes)
		}
		if i < len(parts)-1 && len(part) != CatchupAuthorityPartMaxBytes {
			return "", false, nil, catchupFail(fmt.Sprintf("%s part %d", what, i), "before the last part, not %d bytes", CatchupAuthorityPartMaxBytes)
		}
		total += len(part)
	}
	text := make([]byte, 0, total)
	for _, part := range parts {
		text = append(text, part...)
	}
	if sum := sha256.Sum256(text); hex.EncodeToString(sum[:]) != ctx {
		return "", false, nil, catchupFail(what, "the parts do not hash to the context id")
	}
	if err := checkCatchupJSON(text); err != nil {
		return "", false, nil, catchupFail(what, "%v", err)
	}
	var members []json.RawMessage
	if json.Unmarshal(text, &members) != nil || len(members) != 5 {
		return "", false, nil, catchupFail(what, "not the array [domain, sid, scope, read_only, projects]")
	}
	if domain, _ := catchupString(members[0]); domain != native.ContextDomain {
		return "", false, nil, catchupFail(what, "not under %s", native.ContextDomain)
	}
	if named, _ := catchupString(members[1]); named != sid {
		return "", false, nil, catchupFail(what, "the authority of another session")
	}
	// The authority's scope, read_only and projects keep a registration's rules for its fields of
	// those names, read into a registration's own.
	var registration CatchupRegisterRequest
	into := reflect.ValueOf(&registration).Elem()
	fields := catchupShapes["CatchupRegisterRequest"].fields
	for i, name := range []string{"scope", "read_only", "projects"} {
		field := fields[slices.IndexFunc(fields, func(f catchupField) bool { return f.json == name })]
		if err := decodeCatchupValue(what+" "+name, field, members[2+i], into.FieldByName(field.goName)); err != nil {
			return "", false, nil, err
		}
	}
	canonical, err := catchupAuthorityText(sid, registration.Scope, registration.ReadOnly, registration.Projects)
	if err != nil || !bytes.Equal(canonical, text) {
		return "", false, nil, catchupFail(what, "not the one encoding of its authority")
	}
	return registration.Scope, registration.ReadOnly, registration.Projects, nil
}

// EncodeCatchupAuthorityParts is the authority parts of session sid's context of scope, readOnly
// and projects, as DecodeCatchupAuthorityParts reads them: every part but the last of
// CatchupAuthorityPartMaxBytes, their bytes' SHA-256 the context id. It refuses what that decoder
// refuses. Each part is a slice of its own capacity, so appending to one never writes another.
func EncodeCatchupAuthorityParts(sid, scope string, readOnly bool, projects []string) ([][]byte, error) {
	text, err := catchupAuthorityText(sid, scope, readOnly, projects)
	if err != nil {
		return nil, catchupFail("CatchupAuthorityParts", "%v", err)
	}
	parts := make([][]byte, 0, (len(text)+CatchupAuthorityPartMaxBytes-1)/CatchupAuthorityPartMaxBytes)
	for at := 0; at < len(text); at += CatchupAuthorityPartMaxBytes {
		end := min(at+CatchupAuthorityPartMaxBytes, len(text))
		parts = append(parts, text[at:end:end])
	}
	sum := sha256.Sum256(text)
	if _, _, _, err := DecodeCatchupAuthorityParts(sid, hex.EncodeToString(sum[:]), parts); err != nil {
		return nil, err
	}
	return parts, nil
}
