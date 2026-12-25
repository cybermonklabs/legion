package listenerwire

import (
	"bytes"
	"cmp"
	"crypto/sha256"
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
// ignores a field it does not know, a record refuses one and any other protocol, a context value,
// a budget record and a slot record one and any other v, and a confirmation record one and any other
// form, which it reads before any other check. The encoder writes each field in table order as
// ECMAScript's JSON.stringify writes it, and refuses what the decoder refuses. Where a field is one
// of native's shapes (the catch-up gap, the stored-read page, the context commit answer, the
// binding, the challenge answer and the retirement pair), native's type and codec read and write
// it, from the field's own raw text, and a native shape (catchupNative) is a piece of native's
// catch-up codec whole, which that piece's own codec reads and writes. A shape that holds a native
// piece's fields flat among its own embeds the piece's type, and its table names each of the
// piece's fields where it stands on the wire. Four values of a context's records are bytes rather
// than JSON, and have codecs of their own here: a topic text (DecodeCatchupTopicText), its follower
// and pattern index values (DecodeCatchupFollowerIndex, DecodeCatchupPatternIndex) and the
// authority parts (DecodeCatchupAuthorityParts). A message of an authority subject or of the pass
// subject, a record or a validation record, is read with its sequence and header by
// DecodeCatchupChained, and a texts answer against the request it answers by
// DecodeCatchupTextsAnswer.

// catchupKind is the JSON type and rule of one field (CatchupFieldType in the TypeScript).
type catchupKind int

const (
	catchupRandomID catchupKind = iota
	catchupNonce64
	catchupDigest
	catchupSession
	catchupDispatchSession
	catchupContext
	catchupStreamID
	catchupRecoveryID
	catchupCount
	catchupInteger
	catchupBool
	catchupTime
	catchupText
	catchupWord
	catchupSegment
	catchupContextOwner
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
	catchupPair
)

// catchupShapeKind is a shape's compatibility rule: a body ignores a field it does not know; a
// record carries protocol and refuses an unknown field; a context value, a budget record and a slot
// record carry v and refuse one; a confirmation record carries form, read before any other check,
// and refuses one; a record part refuses one, as the value that holds it; a native shape keeps its
// native piece's own.
type catchupShapeKind int

const (
	catchupBody catchupShapeKind = iota
	catchupRecord
	catchupContextValue
	catchupBudgetRecord
	catchupSlotRecord
	catchupConfirmationRecord
	catchupRecordPart
	catchupRecoveryRecord
	catchupNative
)

// catchupField is one field of a shape, or a list's item, which has no name. A maxBytes or
// maxItems of 0 is no bound of the field's own: the token answer's scope and projects, and lists
// the encoding of their record bounds. A nullable field is always present, null for none, which
// its Go value holds as a nil pointer or an empty string, or, for a field of a flat piece, as a nil
// piece.
type catchupField struct {
	json, goName         string
	kind                 catchupKind
	optional, nullable   bool
	allowEmpty           bool
	min, max             uint64
	signedMin, signedMax int64
	maxBytes             int
	list, shape          string
	item                 *catchupField
	minItems, maxItems   uint64
	unique, sorted       bool
	by                   string
	// landed marks a pair that names a landed record: beside native's retirement-pair rule, which
	// takes seq 0 and any stream identity, it takes the rule of the commit answer's registration_seq
	// and registration_stream, seq at least 1 and stream 64 lowercase hexadecimal characters.
	landed bool
	// embedded is the Go name of the native piece the struct embeds that holds the field flat,
	// empty for a field of the struct's own.
	embedded string
}

type catchupShape struct {
	kind catchupShapeKind
	// native is a native shape's piece (catchupNativePieces).
	native string
	base   string
	strict bool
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

// ErrCatchupUnknownForm is wrapped by DecodeCatchup's error, beside the codec's refusal, when a
// confirmation record's form is not CatchupConfirmationRecordForm: the decoder reads the form before
// any other check, its text rule (native.CheckJSONText) and its byte bound included, so a reader
// tells a record of a form it does not know, which may be longer, from one of its own form that
// does not decode.
var ErrCatchupUnknownForm = errors.New("listenerwire: a catch-up confirmation record of a form this build does not know")

// DecodeCatchup is the catch-up value of type T that raw holds. It refuses text the TypeScript
// twin refuses: not one JSON object, a missing or malformed field, a value past its bound, an
// answer with neither or both of result and refusal, a form T does not allow, and for a record or
// a strict body a field it does not know, another protocol or an encoding past its shape's bound,
// or past its shape's refusal bound for an answer that carries a refusal. A confirmation record's
// form is read first, from the object raw holds, its text rule and byte bound after it, and any
// other form is ErrCatchupUnknownForm.
func DecodeCatchup[T CatchupWireType](raw []byte) (T, error) {
	var v T
	name := reflect.TypeOf(v).Name()
	shape := catchupShapes[name]
	if shape.kind == catchupConfirmationRecord {
		fields, err := readCatchupObject(name, raw)
		if err != nil {
			return v, err
		}
		if err := refuseOtherVersion(name, shape, fields); err != nil {
			return v, err
		}
	}
	if shape.maxBytes > 0 && len(raw) > shape.maxBytes {
		return v, catchupFail(name, "an encoding of %d bytes, past %d", len(raw), shape.maxBytes)
	}
	if err := native.CheckJSONText(raw); err != nil {
		return v, catchupFail(name, "%v", err)
	}
	if err := decodeCatchupShape(name, name, raw, reflect.ValueOf(&v).Elem(), false); err != nil {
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

// DecodeCatchupTextsAnswer is the texts answer to request that raw holds, as DecodeCatchup reads
// it, checked against request as native.DecodeRoleCatchupAnswer is checked against its own: it also
// refuses an answer naming another request id, a digest in missing that the request did not name, a
// result that does not answer each requested digest exactly once, and a text or a missing digest
// that is not the requested digest at its place in request order, so each text's digest
// (native.TopicDigest) is the digest it answers. The TypeScript twin is decodeCatchupTextsAnswer,
// and both run the request-paired rows of testdata/catchup/CatchupTextsAnswer.json.
func DecodeCatchupTextsAnswer(raw []byte, request CatchupTextsRequest) (CatchupTextsAnswer, error) {
	const what = "CatchupTextsAnswer"
	answer, err := DecodeCatchup[CatchupTextsAnswer](raw)
	if err != nil {
		return CatchupTextsAnswer{}, err
	}
	if answer.RequestID != request.RequestID {
		return CatchupTextsAnswer{}, catchupFail(what, "request_id is not the request's id %s", request.RequestID)
	}
	if answer.Result != nil {
		if err := answersEachDigest(what, *answer.Result, request.Digests); err != nil {
			return CatchupTextsAnswer{}, err
		}
	}
	return answer, nil
}

// DecodeCatchupDispatchFollowsRequest is the followers read's request that raw holds, as
// DecodeCatchup reads it, whose forms topicOf, contracts.TopicOfForms, takes as the forms of one
// topic: it refuses forms of two topics, as the TypeScript twin and the rows of
// testdata/catchup/CatchupDispatchFollowsRequest.json do. The caller hands in topicOf because the
// package that holds it imports this one.
func DecodeCatchupDispatchFollowsRequest(raw []byte, topicOf func(forms []string) (string, bool)) (CatchupDispatchFollowsRequest, error) {
	request, err := DecodeCatchup[CatchupDispatchFollowsRequest](raw)
	if err != nil {
		return CatchupDispatchFollowsRequest{}, err
	}
	if _, ok := topicOf(request.Forms); !ok {
		return CatchupDispatchFollowsRequest{}, catchupFail("CatchupDispatchFollowsRequest", "forms names forms of more than one topic")
	}
	return request, nil
}

// answersEachDigest refuses result unless it answers each of digests exactly once, each list in
// their order.
func answersEachDigest(what string, result CatchupTextsResult, digests []string) error {
	answers := make(map[string]int, len(digests))
	for _, digest := range digests {
		answers[digest] = 0
	}
	gone := make(map[string]bool, len(result.Missing))
	for i, digest := range result.Missing {
		n, requested := answers[digest]
		if !requested {
			return catchupFail(what, "missing[%d] names a digest the request did not name", i)
		}
		answers[digest] = n + 1
		gone[digest] = true
	}
	named := make([]string, len(result.Texts))
	for i, text := range result.Texts {
		digest, err := native.TopicDigest(text)
		if err != nil {
			return catchupFail(what, "texts[%d]: %v", i, err)
		}
		named[i] = digest
		if n, requested := answers[digest]; requested {
			answers[digest] = n + 1
		}
	}
	for _, n := range answers {
		if n != 1 {
			return catchupFail(what, "the result does not answer each requested digest exactly once")
		}
	}
	t, m := 0, 0
	for _, digest := range digests {
		if gone[digest] {
			if m == len(result.Missing) || result.Missing[m] != digest {
				return catchupFail(what, "missing[%d] is not the requested digest at its place", m)
			}
			m++
			continue
		}
		if t == len(named) || named[t] != digest {
			return catchupFail(what, "texts[%d] is not the text of the requested digest at its place", t)
		}
		t++
	}
	if t < len(named) {
		return catchupFail(what, "texts[%d] is not the text of the requested digest at its place", t)
	}
	return nil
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

// catchupDispatchFollowsPrefix is every Dispatch identity's followers read before its identity.
const catchupDispatchFollowsPrefix = native.CatchupPrefix + CatchupDispatchFollowsVerb + "." + CatchupDispatchKind + "."

// CatchupDispatchFollowsPattern is the subject of every Dispatch identity's read of a topic's
// native followers, envoy.catchup.v1.follows.dispatch.*, which the service's endpoint and
// catch-up's subscribe row take.
const CatchupDispatchFollowsPattern = catchupDispatchFollowsPrefix + "*"

// CatchupDispatchFollowsSubject is Dispatch's read of a topic's native followers for Dispatch's
// identity, its machine id in the listener's spelling: envoy.catchup.v1.follows.dispatch.<identity>.
// It refuses an identity that is not one subject token, so one that holds '*' never widens it: the
// twin of catchupDispatchFollowsSubject in src/envoy-catchup.ts.
func CatchupDispatchFollowsSubject(identity string) (string, error) {
	if !native.ValidSubjectToken(identity) {
		return "", fmt.Errorf("listenerwire: %q is not a Dispatch identity of one subject token", identity)
	}
	subject := catchupDispatchFollowsPrefix + identity
	if len(subject) > native.SubjectMaxBytes {
		return "", fmt.Errorf("listenerwire: a followers read subject of %d bytes, past %d", len(subject), native.SubjectMaxBytes)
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

// CatchupServedDirectGetSubject is the subject-form direct get of the served key's last message,
// $JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.served: Dispatch's one
// read of the bucket, which its grant (natsgrant.Dispatch) holds as its one row that reaches it.
func CatchupServedDirectGetSubject() string {
	stream := "KV_" + native.ContextRecordsBucket
	return "$JS.API.DIRECT.GET." + stream + ".$KV." + native.ContextRecordsBucket + "." + CatchupServedKey
}

// DecodeCatchupServedMarker is the marker that value, the served key's, holds. It refuses what
// DecodeCatchup refuses of it: a field it does not know, a time that is not canonical RFC 3339 UTC
// and an encoding past CatchupServedMarkerMaxBytes.
func DecodeCatchupServedMarker(value []byte) (CatchupServedMarker, error) {
	return DecodeCatchup[CatchupServedMarker](value)
}

// EncodeCatchupServedMarker is marker's value on the served key.
func EncodeCatchupServedMarker(marker CatchupServedMarker) ([]byte, error) {
	return EncodeCatchup(marker)
}

// DecodeCatchupConfirmation is the confirmation record that raw, a message of
// native.CatchupVisibilitySubject in ENVOY_CONTROL, holds: a record naming ENVOY_CONTROL's identity
// and a copy on its pass subject, native.ControlPassSubject. It reads the form before any other
// check, its byte bound included, and answers an error wrapping ErrCatchupUnknownForm for any form
// other than CatchupConfirmationRecordForm, form 2 among them, and one that does not wrap it for
// every other refusal.
func DecodeCatchupConfirmation(raw []byte) (CatchupVisibilityConfirmation, error) {
	return DecodeCatchup[CatchupVisibilityConfirmation](raw)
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
	case !native.IsLowerHex(digest, 64):
		return "", fmt.Errorf("listenerwire: %q is not a publication digest", digest)
	}
	return CatchupDeadLetterDedupePrefix + sid + "." + ctx + "." + digest, nil
}

// CatchupDispatchUnfollowChangeID is the change id a context's commit of Dispatch's removal takes,
// derived from Dispatch's change id change and the context id ctx, so that a retry takes effect once
// in each context: the first 16 bytes of native.TextDigest of CatchupDispatchUnfollowChangeTag over
// change and ctx, as 32 lowercase hexadecimal characters, the form of every change id. It refuses a
// change that is not a change id and a ctx that is not a context id: the twin of
// catchupDispatchUnfollowChangeId in src/envoy-catchup.ts.
func CatchupDispatchUnfollowChangeID(change, ctx string) (string, error) {
	switch {
	case !native.IsLowerHex(change, 32):
		return "", fmt.Errorf("listenerwire: %q is not a change id", change)
	case !native.ValidContextID(ctx):
		return "", fmt.Errorf("listenerwire: %q is not a context id", ctx)
	}
	digest, err := native.TextDigest(CatchupDispatchUnfollowChangeTag, change, ctx)
	if err != nil {
		return "", err
	}
	return digest[:32], nil
}

// ValidCatchupDispatchSessionID refuses a session id that Dispatch's removal of a session's follow
// cannot name: one that is empty, past native.NativeSessionIDMaxBytes bytes, not UTF-8 or holding a
// control character. It takes one that fails the native session-id rule, which the endpoint refuses
// not_native. The removal request's decoder calls it, and so does Dispatch's removal of a
// subscriber before it writes anything: the twin of isCatchupDispatchSessionId in
// src/envoy-catchup.ts.
func ValidCatchupDispatchSessionID(sid string) error {
	switch {
	case sid == "":
		return errors.New("listenerwire: an empty session id")
	case len(sid) > native.NativeSessionIDMaxBytes:
		return fmt.Errorf("listenerwire: a session id of %d bytes, past %d", len(sid), native.NativeSessionIDMaxBytes)
	case !utf8.ValidString(sid):
		return fmt.Errorf("listenerwire: a session id that is not UTF-8: %q", sid)
	case strings.ContainsFunc(sid, unicode.IsControl):
		return fmt.Errorf("listenerwire: a session id that holds a control character: %q", sid)
	}
	return nil
}

// validCatchupTopic reports whether subject is a followed subject (native.ValidFollowedSubject) of
// at most CatchupTopicMaxBytes.
func validCatchupTopic(subject string) bool {
	return len(subject) <= CatchupTopicMaxBytes && native.ValidFollowedSubject(subject)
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

// catchupNumber is raw as a whole number from min to max (native.WholeNumber).
func catchupNumber(raw json.RawMessage, min, max uint64) (uint64, bool) {
	number, ok := native.WholeNumber(raw, max)
	return number, ok && number >= min
}

func catchupString(raw json.RawMessage) (string, bool) {
	var text string
	if native.IsJSONNull(raw) || json.Unmarshal(raw, &text) != nil {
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
// table names one and else CatchupRecordProtocol, a context value's, a budget record's or a slot
// record's v, and a confirmation record's form.
func catchupVersion(shape catchupShape) (string, uint64, bool) {
	switch shape.kind {
	case catchupRecord:
		return "protocol", cmp.Or(shape.protocol, CatchupRecordProtocol), true
	case catchupContextValue:
		return "v", CatchupContextValueVersion, true
	case catchupBudgetRecord:
		return "v", CatchupBudgetRecordVersion, true
	case catchupSlotRecord:
		return "v", CatchupSlotRecordVersion, true
	case catchupConfirmationRecord:
		return "form", CatchupConfirmationRecordForm, true
	}
	return "", 0, false
}

// refuseOtherVersion refuses fields, a stored value of shape, unless its version field holds the
// one value catchupVersion names: a confirmation record with ErrCatchupUnknownForm.
func refuseOtherVersion(what string, shape catchupShape, fields map[string]json.RawMessage) error {
	name, version, versioned := catchupVersion(shape)
	if !versioned {
		return nil
	}
	if got, ok := catchupNumber(fields[name], 0, native.JSONSequenceMax); ok && got == version {
		return nil
	}
	err := catchupFail(what, "unknown %s version %s", name, fields[name])
	if shape.kind == catchupConfirmationRecord {
		return fmt.Errorf("%w: %w", ErrCatchupUnknownForm, err)
	}
	return err
}

// decodeCatchupShape reads raw, an object of shape name, into v, a struct of that type, then
// holds it to its shape's rule. A native shape's piece reads raw whole into v (decodeCatchupNative).
func decodeCatchupShape(what, name string, raw json.RawMessage, v reflect.Value, strict bool) error {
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
	if shape.base == "context_challenge" {
		if shape.maxBytes > 0 && len(raw) > shape.maxBytes {
			return catchupFail(what, "an encoding of %d bytes, past %d", len(raw), shape.maxBytes)
		}
		_, flagged := fields["registration_set"]
		body, err := catchupChallengeBase(raw, flagged)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		challenge, err := native.DecodeContextChallenge(body)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		v.FieldByName("ContextChallenge").Set(reflect.ValueOf(challenge))
	}
	if err := refuseOtherVersion(what, shape, fields); err != nil {
		return err
	}
	versionName, _, versioned := catchupVersion(shape)
	if name == "CatchupRecoveryRecord" {
		for _, key := range []string{"epoch", "sync_completed"} {
			if _, held := fields[key]; held {
				return catchupFail(what, "%s belongs only to the context bucket", key)
			}
		}
	}
	strict = strict || shape.strict
	if strict || shape.kind != catchupBody && shape.kind != catchupRecoveryRecord {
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
		if field.kind == catchupStreamID && field.allowEmpty && (!present || native.IsJSONNull(value)) {
			continue
		}
		if !present {
			if field.optional {
				continue
			}
			return catchupFail(what, "missing field %s", field.json)
		}
		if field.nullable && native.IsJSONNull(value) {
			continue
		}
		if err := decodeCatchupValue(what+" "+field.json, field, value, catchupFieldOut(v, field), strict); err != nil {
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
	return catchupRule(what, v.Addr().Interface(), fields)
}

func catchupChallengeBase(raw json.RawMessage, flagged bool) ([]byte, error) {
	if !flagged {
		return raw, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	body := []byte{'{'}
	first := true
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		switch key {
		case "v", "change", "challenge", "generation_seen":
			if !first {
				body = append(body, ',')
			}
			first = false
			body = native.AppendJSONString(body, key)
			body = append(append(body, ':'), value...)
		}
	}
	return append(body, '}'), nil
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

// catchupFieldOut is v's field of field, into which a decoder reads a value, making the piece
// that holds it where v embeds that piece as a nil pointer.
func catchupFieldOut(v reflect.Value, field catchupField) reflect.Value {
	if field.embedded != "" {
		if piece := v.FieldByName(field.embedded); piece.Kind() == reflect.Pointer && piece.IsNil() {
			piece.Set(reflect.New(piece.Type().Elem()))
		}
	}
	return v.FieldByName(field.goName)
}

// catchupFieldIn is v's field of field, and false where v embeds the piece that holds it as a nil
// pointer, which holds no value.
func catchupFieldIn(v reflect.Value, field catchupField) (reflect.Value, bool) {
	if field.embedded != "" {
		if piece := v.FieldByName(field.embedded); piece.Kind() == reflect.Pointer && piece.IsNil() {
			return reflect.Value{}, false
		}
	}
	return v.FieldByName(field.goName), true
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
func decodeCatchupValue(what string, field catchupField, raw json.RawMessage, out reflect.Value, strict bool) error {
	switch field.kind {
	case catchupCount:
		number, ok := catchupNumber(raw, field.min, field.max)
		if !ok {
			return catchupFail(what, "not a whole number from %d to %d", field.min, field.max)
		}
		setOptional(out, reflect.ValueOf(number))
	case catchupInteger:
		number, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
		if err != nil || number < field.signedMin || number > field.signedMax || !bytes.Equal(bytes.TrimSpace(raw), strconv.AppendInt(nil, number, 10)) {
			return catchupFail(what, "not an integer from %d to %d", field.signedMin, field.signedMax)
		}
		setOptional(out, reflect.ValueOf(number))
	case catchupBool:
		var b bool
		if native.IsJSONNull(raw) || json.Unmarshal(raw, &b) != nil {
			return catchupFail(what, "not true or false")
		}
		setOptional(out, reflect.ValueOf(b))
	case catchupTime:
		text, _ := catchupString(raw)
		t, ok := parseCatchupTime(text)
		if !ok {
			return catchupFail(what, "not a canonical RFC 3339 time in UTC")
		}
		setOptional(out, reflect.ValueOf(t))
	case catchupObject:
		value := reflect.New(out.Type())
		if out.Kind() == reflect.Pointer {
			value = reflect.New(out.Type().Elem())
		}
		if err := decodeCatchupShape(what, field.shape, raw, value.Elem(), strict); err != nil {
			return err
		}
		setOptional(out, value.Elem())
	case catchupList:
		return decodeCatchupList(what, field, raw, out, strict)
	case catchupGap:
		gap, err := native.DecodeCatchupGap(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		out.Set(reflect.ValueOf(gap))
	case catchupPage:
		page, err := native.DecodeStoredReadPage(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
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
	case catchupPair:
		pair, err := native.DecodeContextRetirementPair(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		if field.landed && pair.Seq == 0 {
			return catchupFail(what, "seq is not a whole number from 1 to %d", uint64(native.JSONSequenceMax))
		}
		if field.landed && !native.IsLowerHex(pair.Stream, 64) {
			return catchupFail(what, "stream is not 64 lowercase hexadecimal characters")
		}
		setOptional(out, reflect.ValueOf(pair))
	default:
		text, ok := catchupString(raw)
		if !ok {
			return catchupFail(what, "not a string")
		}
		if rule, valid := validCatchupText(field, text); !valid {
			return catchupFail(what, "not %s", rule)
		}
		if out.Kind() == reflect.Pointer {
			p := reflect.New(out.Type().Elem())
			p.Elem().SetString(text)
			out.Set(p)
		} else {
			out.SetString(text)
		}
	}
	return nil
}

// validCatchupText reports whether text is a value of field's string kind, and names the rule.
func validCatchupText(field catchupField, text string) (string, bool) {
	switch field.kind {
	case catchupRandomID:
		return "128 random bits as 32 lowercase hexadecimal characters, or empty where allowed", field.allowEmpty && text == "" || native.IsLowerHex(text, 32)
	case catchupNonce64:
		return "64 random bits as 16 lowercase hexadecimal characters", native.IsLowerHex(text, 16)
	case catchupDigest:
		return "a digest of 64 lowercase hexadecimal characters", native.IsLowerHex(text, 64)
	case catchupSession:
		return "a session id of the native path", native.ValidNativeSessionID(text)
	case catchupDispatchSession:
		return "a session id that Dispatch's removal may name", ValidCatchupDispatchSessionID(text) == nil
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
	case catchupContextOwner:
		return fmt.Sprintf("a session's owner, 1 to %d bytes of [a-z0-9-]", native.ContextOwnerMaxBytes), native.ValidContextOwner(text)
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

func decodeCatchupList(what string, field catchupField, raw json.RawMessage, out reflect.Value, strict bool) error {
	var items []json.RawMessage
	if native.IsJSONNull(raw) || json.Unmarshal(raw, &items) != nil {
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
		if err := decodeCatchupValue(fmt.Sprintf("%s[%d]", what, i), *field.item, item, element, strict); err != nil {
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

func placesTogether(what string, transfer *CatchupHeadTransfer, place *uint64, accepted []string, sessionTransfer string, sessionPlace *uint64) error {
	if (transfer != nil) != (place != nil) || (transfer != nil) != (accepted != nil) {
		return catchupFail(what, "transfer, place and accepted come together")
	}
	if (sessionTransfer != "") != (sessionPlace != nil) {
		return catchupFail(what, "session_transfer and session_place come together")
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
// the twin of RULES in src/envoy-catchup-codec.ts. fields is the object as read, before v's shape
// read its fields, so a tail arm holds a field of the other arm, which a body drops, to that
// field's own rule first.
func catchupRule(what string, v any, fields map[string]json.RawMessage) error {
	switch v := v.(type) {
	case *CatchupRecoveryRecord:
		return recoveryIdentities(what, v.PreviousStreamID, v.StreamID)
	case *CatchupBucketRecoveryRecord:
		return recoveryIdentities(what, v.PreviousStreamID, v.StreamID)
	case *CatchupPredecessorProgress:
		if v.Progress > v.SentThrough {
			return catchupFail(what, "progress is past sent_through")
		}
		above := v.Progress
		for i, r := range v.Unsent {
			switch {
			case r.First > r.Last:
				return catchupFail(what, "an unsent range's first is past its last")
			case i == 0 && r.First <= above:
				return catchupFail(what, "the first unsent range is not above progress")
			case r.First <= above:
				return catchupFail(what, "an unsent range does not start a sequence or more after the one before it")
			}
			above = r.Last + 1
		}
		if n := len(v.Unsent); n > 0 && v.Unsent[n-1].Last > v.SentThrough {
			return catchupFail(what, "the last unsent range is past sent_through")
		}
	case *CatchupRefusal:
		retry := slices.Contains(catchupRetryRefusals, string(v.Code))
		return errors.Join(
			onlyWhen(what, "retry_after_ms", v.RetryAfterMs != nil, retry, retry),
			onlyWhen(what, "reason", v.Reason != "", v.Code == CatchupRefusalUnavailable, false),
			onlyWhen(what, "retirement_seq", v.RetirementSeq != nil, v.Code == CatchupRefusalRetired, v.Code == CatchupRefusalRetired),
			onlyWhen(what, "subject", v.Subject != "", slices.Contains(catchupTopicRefusals, string(v.Code)), false),
		)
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
	case *CatchupTextsResult:
		if v.Texts == nil && v.Missing == nil {
			return catchupFail(what, "a result with neither texts nor missing")
		}
	case *CatchupRegisterResult:
		if v.Commit.Seq != v.Commit.RegistrationSeq {
			return catchupFail(what, "the commit answer's seq is not its registration_seq")
		}
		if err := placesTogether(what, v.Transfer, v.Place, v.Accepted, "", nil); err != nil {
			return err
		}
		return firstWatermark(what, v.AccountedSeq, v.AccountedAt)
	case *CatchupTailRegistration:
		if v.RegistrationSet != nil && !*v.RegistrationSet {
			return catchupFail(what, "registration_set is not true")
		}
		if err := placesTogether(what, v.Transfer, v.Place, v.Accepted, v.SessionTransfer, v.SessionPlace); err != nil {
			return err
		}
		if (v.Transfer != nil || v.Place != nil || v.Accepted != nil || v.SessionTransfer != "" || v.SessionPlace != nil) && v.RegistrationSet == nil {
			return catchupFail(what, "an activation set requires registration_set:true")
		}
		flagged := v.RegistrationSet != nil && *v.RegistrationSet
		transferred := v.Transfer != nil || v.SessionTransfer != ""
		if err := onlyWhen(what, "newest_change", v.NewestChange != "", flagged, flagged); err != nil {
			return err
		}
		if err := onlyWhen(what, "follows", v.Follows != nil, transferred, transferred); err != nil {
			return err
		}
		_, topics := fields["transfer_topics"]
		if err := onlyWhen(what, "transfer_topics", topics, flagged && v.Transfer == nil && v.SessionTransfer != "", false); err != nil {
			return err
		}
		_, restored := fields["restored"]
		if err := onlyWhen(what, "restored", restored, false, false); err != nil {
			return err
		}
		return firstWatermark(what, v.AccountedSeq, v.AccountedAt)
	case *CatchupTailChallenge:
		if v.RegistrationSet != nil && !*v.RegistrationSet {
			return catchupFail(what, "registration_set is not true")
		}
		if err := placesTogether(what, v.Transfer, v.Place, v.Accepted, v.SessionTransfer, v.SessionPlace); err != nil {
			return err
		}
		if (v.Transfer != nil || v.Place != nil || v.Accepted != nil || v.SessionTransfer != "" || v.SessionPlace != nil || v.TransferTopics != nil || v.Restored != nil) && v.RegistrationSet == nil {
			return catchupFail(what, "challenge transfer metadata requires registration_set:true")
		}
		if v.Restored != nil && !*v.Restored {
			return catchupFail(what, "restored is not true")
		}
		if v.TransferTopics != nil && v.Transfer != nil {
			return catchupFail(what, "transfer_topics and transfer cannot come together")
		}
		if v.TransferTopics != nil && v.SessionTransfer == "" {
			return catchupFail(what, "transfer_topics requires session_transfer")
		}
		_, follows := fields["follows"]
		return onlyWhen(what, "follows", follows, v.RegistrationSet != nil && (v.Transfer != nil || v.SessionTransfer != ""), false)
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
		if p := v.ContextRetirementPair; p != nil && (p.Seq == 0 || p.Stream == "") {
			return catchupFail(what, "seq and stream are null together")
		}
		if (v.Transfer != nil) != (v.Place != nil) {
			return catchupFail(what, "transfer and place come together")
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
	case *CatchupDispatchFollowsPage:
		if v.Cursor != "" && (len(v.Followers) == 0 || v.Followers[len(v.Followers)-1].SessionID != v.Cursor) {
			return catchupFail(what, "cursor does not name the page's last sid")
		}
	case *CatchupDispatchFollower:
		if v.More > 0 && len(v.Topics) < CatchupDispatchFollowsTopicsMax {
			return catchupFail(what, "more counts topics past fewer than %d", CatchupDispatchFollowsTopicsMax)
		}
	}
	return nil
}

// appendCatchupJSONString appends s as native.AppendJSONString writes it, which takes s as UTF-8,
// and refuses text that is not.
func appendCatchupJSONString(dst []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("text that is not UTF-8: %q", s)
	}
	return native.AppendJSONString(dst, s), nil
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
		var err error
		if dst, err = appendCatchupJSONString(dst, name); err != nil {
			return nil, err
		}
		dst = strconv.AppendUint(append(dst, ':'), version, 10)
		first = false
	}
	if shape.base == "context_challenge" {
		encoded, err := native.EncodeContextChallenge(v.FieldByName("ContextChallenge").Interface().(native.ContextChallenge))
		if err != nil {
			return nil, err
		}
		dst = append(dst, encoded[1:len(encoded)-1]...)
		first = false
	}
	for _, field := range shape.fields {
		value, held := catchupFieldIn(v, field)
		absent := !held || field.embedded == "" && catchupAbsent(value)
		if field.optional && absent {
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
		if field.nullable && absent {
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
	case catchupInteger:
		number := v.Int()
		if number < field.signedMin || number > field.signedMax {
			return nil, fmt.Errorf("%d is outside %d to %d", number, field.signedMin, field.signedMax)
		}
		return strconv.AppendInt(dst, number, 10), nil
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
		return native.AppendCatchupGap(dst, gap)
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
	case catchupPair:
		encoded, err := native.EncodeContextRetirementPair(v.Interface().(native.ContextRetirementPair))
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

// CatchupFollowerIndexKey is the follower index key of a topic text, f.<topic>.<ckey> of
// envoy_context_records, topicDigest the topic's digest (native.TopicDigest) and ckey its context's
// (native.ContextCkey): 131 bytes, by whose digest alone a reader lists every context that follows
// the topic, f.<topic>.*. It refuses either that is not 64 lowercase hexadecimal characters: the
// twin of catchupFollowerIndexKey in src/envoy-catchup.ts.
func CatchupFollowerIndexKey(topicDigest, ckey string) (string, error) {
	if !native.IsLowerHex(topicDigest, 64) || !native.IsLowerHex(ckey, 64) {
		return "", fmt.Errorf("listenerwire: %q and %q are not a topic digest and a ckey", topicDigest, ckey)
	}
	return CatchupFollowerIndexKeyToken + "." + topicDigest + "." + ckey, nil
}

// CatchupPatternIndexKey is the pattern index key of a topic text, w.<ckey>.<topic> of
// envoy_context_records: 131 bytes, which a reader lists whole, w.>, and a context's reads by its
// ckey, w.<ckey>.>. It refuses a ckey or a topic digest that is not 64 lowercase hexadecimal
// characters: the twin of catchupPatternIndexKey in src/envoy-catchup.ts.
func CatchupPatternIndexKey(ckey, topicDigest string) (string, error) {
	if !native.IsLowerHex(ckey, 64) || !native.IsLowerHex(topicDigest, 64) {
		return "", fmt.Errorf("listenerwire: %q and %q are not a ckey and a topic digest", ckey, topicDigest)
	}
	return CatchupPatternIndexKeyToken + "." + ckey + "." + topicDigest, nil
}

// ParseCatchupIndexKey is the ckey and the topic digest an index key of a topic text names, with
// pattern true for a pattern index key, and false ok for every other key of the bucket, whose first
// token is h, g, s, r, served or a ckey of 64 characters: the twin of parseCatchupIndexKey in
// src/envoy-catchup.ts.
func ParseCatchupIndexKey(key string) (ckey, topicDigest string, pattern, ok bool) {
	token, rest, _ := strings.Cut(key, ".")
	first, second, cut := strings.Cut(rest, ".")
	if !cut || !native.IsLowerHex(first, 64) || !native.IsLowerHex(second, 64) {
		return "", "", false, false
	}
	switch token {
	case CatchupFollowerIndexKeyToken:
		return second, first, false, true
	case CatchupPatternIndexKeyToken:
		return first, second, true, true
	}
	return "", "", false, false
}

// catchupIndexFields is value's n fields, between which it holds CatchupIndexValueSeparator, and
// refuses a value of any other number of them.
func catchupIndexFields(what string, value []byte, n int) ([]string, error) {
	fields := strings.Split(string(value), CatchupIndexValueSeparator)
	if len(fields) != n {
		return nil, catchupFail(what, "a value of %d fields, not %d", len(fields), n)
	}
	return fields, nil
}

// catchupIndexContext refuses sid and ctx unless they name a context whose ckey is ckey.
// native.ContextCkey refuses a sid that is not a session id of the native path and a ctx that is
// no context id.
func catchupIndexContext(what, ckey, sid, ctx string) error {
	named, err := native.ContextCkey(sid, ctx)
	if err != nil {
		return catchupFail(what, "%v", err)
	}
	if named != ckey {
		return catchupFail(what, "the value names another context than its key")
	}
	return nil
}

// EncodeCatchupFollowerIndex is the value of a follower index key: the sid,
// CatchupIndexValueSeparator and the ctx, at most CatchupFollowerIndexMaxBytes. It refuses a sid
// that is not a session id of the native path and a ctx that is no context id.
func EncodeCatchupFollowerIndex(sid, ctx string) ([]byte, error) {
	if _, err := native.ContextCkey(sid, ctx); err != nil {
		return nil, catchupFail("CatchupFollowerIndex", "%v", err)
	}
	return []byte(sid + CatchupIndexValueSeparator + ctx), nil
}

// DecodeCatchupFollowerIndex is the session and the context that the value of the follower index
// key key names. It refuses a key that is not a follower index key, a value that is not two fields,
// a sid that is not a session id of the native path, a ctx that is no context id, and a context
// whose ckey is not the key's: the twin of decodeCatchupFollowerIndex in
// src/envoy-catchup-codec.ts.
func DecodeCatchupFollowerIndex(key string, value []byte) (sid, ctx string, err error) {
	const what = "CatchupFollowerIndex"
	ckey, _, pattern, ok := ParseCatchupIndexKey(key)
	if !ok || pattern {
		return "", "", catchupFail(what, "%q is not a follower index key", key)
	}
	fields, err := catchupIndexFields(what, value, 2)
	if err != nil {
		return "", "", err
	}
	if err := catchupIndexContext(what, ckey, fields[0], fields[1]); err != nil {
		return "", "", err
	}
	return fields[0], fields[1], nil
}

// EncodeCatchupPatternIndex is the value of a pattern index key: the sid,
// CatchupIndexValueSeparator, the ctx, CatchupIndexValueSeparator and the topic's text, at most
// CatchupPatternIndexMaxBytes. It refuses a sid that is not a session id of the native path, a ctx
// that is no context id and a topic that EncodeCatchupTopicText refuses.
func EncodeCatchupPatternIndex(sid, ctx, topic string) ([]byte, error) {
	const what = "CatchupPatternIndex"
	if _, err := native.ContextCkey(sid, ctx); err != nil {
		return nil, catchupFail(what, "%v", err)
	}
	if _, err := EncodeCatchupTopicText(topic); err != nil {
		return nil, catchupFail(what, "%v", err)
	}
	return []byte(sid + CatchupIndexValueSeparator + ctx + CatchupIndexValueSeparator + topic), nil
}

// DecodeCatchupPatternIndex is the session, the context and the topic that the value of the pattern
// index key key names. It refuses a key that is not a pattern index key, a value that is not three
// fields, a sid that is not a session id of the native path, a ctx that is no context id, a context
// whose ckey is not the key's, a text that DecodeCatchupTopicText refuses and a topic whose digest
// is not the key's: the twin of decodeCatchupPatternIndex in src/envoy-catchup-codec.ts.
func DecodeCatchupPatternIndex(key string, value []byte) (sid, ctx, topic string, err error) {
	const what = "CatchupPatternIndex"
	ckey, digest, pattern, ok := ParseCatchupIndexKey(key)
	if !ok || !pattern {
		return "", "", "", catchupFail(what, "%q is not a pattern index key", key)
	}
	fields, err := catchupIndexFields(what, value, 3)
	if err != nil {
		return "", "", "", err
	}
	if err := catchupIndexContext(what, ckey, fields[0], fields[1]); err != nil {
		return "", "", "", err
	}
	if topic, err = DecodeCatchupTopicText([]byte(fields[2])); err != nil {
		return "", "", "", catchupFail(what, "%v", err)
	}
	if named, err := native.TopicDigest(topic); err != nil || named != digest {
		return "", "", "", catchupFail(what, "the topic's digest is not the key's")
	}
	return fields[0], fields[1], topic, nil
}

// Authority is the authority r names, the one the context id it registers must hash: its scope,
// read_only, projects, owner ("" where it names none) and binding generation.
func (r CatchupRegisterRequest) Authority() native.ContextAuthority {
	return native.NewContextAuthority(r.Scope, r.ReadOnly, r.Projects, r.Owner, r.BindingGeneration)
}

// SetAuthority sets r's scope, read_only, projects, owner and binding generation to a's, which
// leaves owner out where a names none. It refuses what a.Check refuses, and sets nothing then.
func (r *CatchupRegisterRequest) SetAuthority(a native.ContextAuthority) error {
	if err := a.Check(); err != nil {
		return err
	}
	r.Scope, r.ReadOnly, r.Projects, r.Owner, r.BindingGeneration = a.Scope(), a.ReadOnly(), a.Projects(), a.Owner(), a.BindingGeneration()
	return nil
}

// DecodeCatchupAuthorityParts is the authority of context ctx of session sid that its parts hold,
// the values of <ckey>.authority.<n> in order (or of a change's staged parts,
// <ckey>.staged.<change>.<n>, which hold the same bytes): bytes n × CatchupAuthorityPartMaxBytes up
// to (n + 1) × CatchupAuthorityPartMaxBytes of the UTF-8 JSON text native.ContextID hashes,
// ["envoy-context-v1", sid, scope, read_only, projects, owner, binding_generation]. It refuses no
// part, an empty part, a part past CatchupAuthorityPartMaxBytes or one before the last short of it,
// parts whose SHA-256 is not ctx, and any text but that array's one encoding with another session
// or domain, a scope, read_only or projects a registration refuses, an owner that is neither ""
// nor native.ValidContextOwner's, or a binding generation that is not a whole number from 0 to
// native.JSONSequenceMax: the twin of decodeCatchupAuthorityParts in src/envoy-catchup-codec.ts.
func DecodeCatchupAuthorityParts(sid, ctx string, parts [][]byte) (native.ContextAuthority, error) {
	const what = "CatchupAuthorityParts"
	switch {
	case !native.ValidNativeSessionID(sid):
		return native.ContextAuthority{}, catchupFail(what, "not a session id of the native path")
	case !native.ValidContextID(ctx):
		return native.ContextAuthority{}, catchupFail(what, "not a context id")
	case len(parts) == 0:
		return native.ContextAuthority{}, catchupFail(what, "no part")
	}
	total := 0
	for i, part := range parts {
		if len(part) == 0 || len(part) > CatchupAuthorityPartMaxBytes {
			return native.ContextAuthority{}, catchupFail(fmt.Sprintf("%s part %d", what, i), "not 1 to %d bytes", CatchupAuthorityPartMaxBytes)
		}
		if i < len(parts)-1 && len(part) != CatchupAuthorityPartMaxBytes {
			return native.ContextAuthority{}, catchupFail(fmt.Sprintf("%s part %d", what, i), "before the last part, not %d bytes", CatchupAuthorityPartMaxBytes)
		}
		total += len(part)
	}
	text := make([]byte, 0, total)
	for _, part := range parts {
		text = append(text, part...)
	}
	if sum := sha256.Sum256(text); hex.EncodeToString(sum[:]) != ctx {
		return native.ContextAuthority{}, catchupFail(what, "the parts do not hash to the context id")
	}
	if err := native.CheckJSONText(text); err != nil {
		return native.ContextAuthority{}, catchupFail(what, "%v", err)
	}
	var members []json.RawMessage
	if json.Unmarshal(text, &members) != nil || len(members) != 7 {
		return native.ContextAuthority{}, catchupFail(what, "not the array [domain, sid, scope, read_only, projects, owner, binding_generation]")
	}
	if domain, _ := catchupString(members[0]); domain != native.ContextDomain {
		return native.ContextAuthority{}, catchupFail(what, "not under %s", native.ContextDomain)
	}
	if named, _ := catchupString(members[1]); named != sid {
		return native.ContextAuthority{}, catchupFail(what, "the authority of another session")
	}
	// The authority's scope, read_only, projects and binding_generation keep a registration's rules
	// for its fields of those names, read into a registration's own.
	var registration CatchupRegisterRequest
	into := reflect.ValueOf(&registration).Elem()
	fields := catchupShapes["CatchupRegisterRequest"].fields
	for _, member := range []struct {
		index int
		name  string
	}{{2, "scope"}, {3, "read_only"}, {4, "projects"}, {6, "binding_generation"}} {
		field := fields[slices.IndexFunc(fields, func(f catchupField) bool { return f.json == member.name })]
		if err := decodeCatchupValue(what+" "+member.name, field, members[member.index], into.FieldByName(field.goName)); err != nil {
			return native.ContextAuthority{}, err
		}
	}
	// The owner takes its own rule, not a registration's: a registration leaves out an owner it has
	// none of, where the hashed text writes "". ContextText refuses any other owner.
	owner, ok := catchupString(members[5])
	if !ok {
		return native.ContextAuthority{}, catchupFail(what, "owner is not text")
	}
	authority := native.NewContextAuthority(registration.Scope, registration.ReadOnly, registration.Projects, owner, registration.BindingGeneration)
	canonical, err := native.ContextText(sid, authority)
	if err != nil {
		return native.ContextAuthority{}, catchupFail(what, "not the encoding of an authority: %v", err)
	}
	if !bytes.Equal(canonical, text) {
		return native.ContextAuthority{}, catchupFail(what, "not the one encoding of its authority")
	}
	return authority, nil
}

// EncodeCatchupAuthorityParts is the authority parts of session sid's context of authority a, as
// DecodeCatchupAuthorityParts reads them: every part but the last of CatchupAuthorityPartMaxBytes,
// their bytes' SHA-256 the context id. It refuses what that decoder refuses, and an authority
// native.NewContextAuthority did not make. Each part is a slice of its own capacity, so appending
// to one never writes another.
func EncodeCatchupAuthorityParts(sid string, a native.ContextAuthority) ([][]byte, error) {
	text, err := native.ContextText(sid, a)
	if err != nil {
		return nil, catchupFail("CatchupAuthorityParts", "%v", err)
	}
	parts := make([][]byte, 0, (len(text)+CatchupAuthorityPartMaxBytes-1)/CatchupAuthorityPartMaxBytes)
	for at := 0; at < len(text); at += CatchupAuthorityPartMaxBytes {
		end := min(at+CatchupAuthorityPartMaxBytes, len(text))
		parts = append(parts, text[at:end:end])
	}
	sum := sha256.Sum256(text)
	if _, err := DecodeCatchupAuthorityParts(sid, hex.EncodeToString(sum[:]), parts); err != nil {
		return nil, err
	}
	return parts, nil
}
