package listenerwire

import (
	"bytes"
	"encoding/base64"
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
// ignores a field it does not know, a record refuses one and any other protocol. The encoder writes
// each field in table order as ECMAScript's JSON.stringify writes it, and refuses what the decoder
// refuses. Where a field is one of native's shapes (the catch-up gap, the transfer registration,
// the stored-read page), native's type and codec read and write it.

// catchupKind is the JSON type and rule of one field (CatchupFieldType in the TypeScript).
type catchupKind int

const (
	catchupRandomID catchupKind = iota
	catchupDigest
	catchupSession
	catchupContext
	catchupStreamID
	catchupCount
	catchupBool
	catchupTime
	catchupText
	catchupWord
	catchupSegment
	catchupProject
	catchupSubject
	catchupTopic
	catchupEnum
	catchupObject
	catchupList
	catchupGap
	catchupTransfer
	catchupPage
)

// catchupShapeKind is a shape's compatibility rule: a body ignores a field it does not know; a
// record carries protocol and refuses an unknown field; a record part refuses one, as its record.
type catchupShapeKind int

const (
	catchupBody catchupShapeKind = iota
	catchupRecord
	catchupRecordPart
)

// catchupField is one field of a shape, or a list's item, which has no name. A maxBytes or
// maxItems of 0 is no bound of the field's own: the token answer's scope and projects, and lists
// the encoding of their record bounds.
type catchupField struct {
	json, goName       string
	kind               catchupKind
	optional           bool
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
	// answer is a shape of request_id and exactly one of result and refusal.
	answer   bool
	maxBytes int
	fields   []catchupField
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
// field it does not know, another protocol or an encoding past its shape's bound.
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

// CatchupDeadLetterDedupeKey is the dedupe key of a dead letter's notice to its sender,
// envoy.dead-letter.<sid>.<ctx>.<the publication digest>: one notice for each refused publication
// of each context, however many times its intake runs.
func CatchupDeadLetterDedupeKey(sid, ctx, digest string) (string, error) {
	switch {
	case !native.ValidSessionID(sid):
		return "", fmt.Errorf("listenerwire: %q is not a session id of the native path", sid)
	case !native.ValidContextID(ctx):
		return "", fmt.Errorf("listenerwire: %q is not a context id", ctx)
	case !lowerHex(digest, 64):
		return "", fmt.Errorf("listenerwire: %q is not a publication digest", digest)
	}
	return CatchupDeadLetterDedupePrefix + sid + "." + ctx + "." + digest, nil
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

// decodeCatchupShape reads raw, an object of shape name, into v, a struct of that type, then
// holds it to its shape's rule.
func decodeCatchupShape(what, name string, raw json.RawMessage, v reflect.Value) error {
	shape, ok := catchupShapes[name]
	if !ok {
		return fmt.Errorf("listenerwire: no catch-up shape %s", name)
	}
	fields, err := readCatchupObject(what, raw)
	if err != nil {
		return err
	}
	if shape.kind == catchupRecord {
		if protocol, ok := catchupNumber(fields["protocol"], 0, native.JSONSequenceMax); !ok || protocol != CatchupRecordProtocol {
			return catchupFail(what, "unknown protocol version %s", fields["protocol"])
		}
	}
	if shape.kind != catchupBody {
		for key := range fields {
			known := shape.kind == catchupRecord && key == "protocol" ||
				slices.ContainsFunc(shape.fields, func(f catchupField) bool { return f.json == key })
			if !known {
				return catchupFail(what, "unknown field %s", key)
			}
		}
	}
	for _, field := range shape.fields {
		value, present := fields[field.json]
		if !present {
			if field.optional {
				continue
			}
			return catchupFail(what, "missing field %s", field.json)
		}
		if err := decodeCatchupValue(what+" "+field.json, field, value, v.FieldByName(field.goName)); err != nil {
			return err
		}
	}
	if shape.answer {
		_, result := fields["result"]
		_, refusal := fields["refusal"]
		if result == refusal {
			return catchupFail(what, "an answer carries exactly one of result and refusal")
		}
	}
	return catchupRule(what, v.Addr().Interface())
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
	case catchupTransfer:
		transfer, err := native.DecodeTransferRegistration(raw)
		if err != nil {
			return catchupFail(what, "%v", err)
		}
		out.Set(reflect.ValueOf(&transfer))
	case catchupPage:
		page, err := decodeCatchupPage(what, raw)
		if err != nil {
			return err
		}
		setOptional(out, reflect.ValueOf(page))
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
		return "a session id", native.ValidSessionID(text)
	case catchupContext:
		return "a context id", native.ValidContextID(text)
	case catchupStreamID:
		return "a stream identity", native.ValidStreamID(text)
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

// sessionMailboxOf refuses a mailbox subject that is not a session mailbox of sid.
func sessionMailboxOf(what, subject, sid string) error {
	ctx, found := strings.CutPrefix(subject, native.SessionMailboxPrefix+sid+".")
	if !found || !native.ValidContextID(ctx) {
		return catchupFail(what, "mailbox_subject is not a session mailbox of the recipient's session")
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

// catchupRule holds v, a pointer to a decoded value, to its shape's rule beyond its fields' own:
// the twin of RULES in src/envoy-catchup-codec.ts.
func catchupRule(what string, v any) error {
	switch v := v.(type) {
	case *CatchupRefusal:
		retry := slices.Contains(catchupRetryRefusals, string(v.Code))
		return errors.Join(
			onlyWhen(what, "retry_after_ms", v.RetryAfterMs != nil, retry, retry),
			onlyWhen(what, "retirement_seq", v.RetirementSeq != nil, v.Code == CatchupRefusalRetired, v.Code == CatchupRefusalRetired),
			onlyWhen(what, "subject", v.Subject != "", slices.Contains(catchupTopicRefusals, string(v.Code)), false),
		)
	case *CatchupCatchupRequest:
		return exactlyOne(what, "mailbox_seq, and mailbox_stream_id and read_seq",
			[]bool{v.MailboxSeq != nil}, []bool{v.MailboxStreamID != "", v.ReadSeq != nil})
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
		if v.AccountedSeq > 0 && v.AccountedAt.IsZero() {
			return catchupFail(what, "accounted_seq is above 0 with no accounted_at")
		}
	case *CatchupContextRecord:
		owner, registration := v.Kind == CatchupContextOwnerRetirement, v.Kind == CatchupContextRegistration
		return errors.Join(
			onlyWhen(what, "request_id", v.RequestID != "", !owner, !owner),
			onlyWhen(what, "registration_seq", v.RegistrationSeq != nil, !registration, !registration),
			onlyWhen(what, "term", v.Term != nil, owner, owner),
			onlyWhen(what, "named_seq", v.NamedSeq != nil, owner, owner),
		)
	case *CatchupPassProject:
		return onlyWhen(what, "last_succeeded_seq", v.LastSucceededSeq != nil, v.Outcome == CatchupPassFailed, false)
	case *CatchupDeadLetterRecord:
		if (v.NoticeSubject == "") != (v.NoticeNonce == "") {
			return catchupFail(what, "notice_subject and notice_nonce come together")
		}
		return sessionMailboxOf(what, v.MailboxSubject, v.RecipientSessionID)
	case *CatchupDeadLetterNotice:
		return sessionMailboxOf(what, v.MailboxSubject, v.RecipientSessionID)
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
	dst = append(dst, '{')
	first := true
	if shape.kind == catchupRecord {
		dst = strconv.AppendInt(append(dst, `"protocol":`...), CatchupRecordProtocol, 10)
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
		if dst, err = appendCatchupValue(append(dst, ':'), field, value); err != nil {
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
	case catchupTransfer:
		encoded, err := native.EncodeTransferRegistration(v.Interface().(native.TransferRegistration))
		return append(dst, encoded...), err
	case catchupPage:
		encoded, err := native.EncodeStoredReadPage(v.Interface().(native.StoredReadPage))
		return append(dst, encoded...), err
	}
	return appendCatchupJSONString(dst, v.String())
}
