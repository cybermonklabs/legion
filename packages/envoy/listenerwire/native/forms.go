package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

func (r *recordReader) uintText(key string, max uint64) uint64 {
	var text string
	if !r.decode(key, &text, "decimal text") {
		return 0
	}
	n, ok := ParseSequence(text)
	if !ok || n > max {
		r.fail("%s is not decimal text of a whole number up to %d", key, max)
		return 0
	}
	return n
}

func (r *recordReader) timeText(key string) int64 {
	var text string
	if !r.decode(key, &text, "an int64 decimal time") {
		return 0
	}
	n, ok := ParseSequence(text)
	if !ok || n > math.MaxInt64 {
		r.fail("%s is not an int64 decimal time", key)
		return 0
	}
	return int64(n)
}

func (r *recordReader) uintTexts(key string, max int) []uint64 {
	items := r.array(key)
	if len(items) > max {
		r.fail("%s lists more than %d numbers", key, max)
		return nil
	}
	values := make([]uint64, len(items))
	for i, raw := range items {
		item := &recordReader{what: r.what, err: r.err, fields: map[string]json.RawMessage{key: raw}}
		values[i] = item.uintText(key, math.MaxUint64)
	}
	return values
}

func writeUintTexts(values []uint64) []byte {
	return markList(values, func(n uint64) []byte { return appendJSONString(nil, strconv.FormatUint(n, 10)) })
}

func (r *recordReader) holds(key, word string) bool {
	var value string
	return json.Unmarshal(r.fields[key], &value) == nil && value == word
}

func checkListObject(raw json.RawMessage, max int) error {
	switch {
	case len(raw) > max:
		return fmt.Errorf("%d bytes, past %d", len(raw), max)
	case len(raw) == 0 || raw[0] != '{' || raw[len(raw)-1] != '}' || !json.Valid(raw):
		return errors.New("not one JSON object")
	}
	return checkJSONText(raw)
}

func (r *recordReader) listObject(key string, max int) json.RawMessage {
	value := r.fields[key]
	if err := checkListObject(value, max); err != nil {
		r.fail("%s: %v", key, err)
	}
	return value
}

func (r *recordReader) mentions(key string, max int) map[string]string {
	var raw map[string]json.RawMessage
	if !r.decode(key, &raw, "an object") {
		return nil
	}
	mentions := make(map[string]string, len(raw))
	for session, value := range raw {
		item := &recordReader{what: r.what + " " + key, err: r.err, fields: map[string]json.RawMessage{session: value}}
		if !ValidNativeSessionID(session) {
			item.fail("%s is not a session id of the native path", session)
		}
		var text string
		item.decode(session, &text, "a string")
		mentions[session] = text
	}
	if len(writeMentions(mentions)) > max {
		r.fail("%s exceeds its encoded byte limit", key)
	}
	return mentions
}

func writeMentions(mentions map[string]string) []byte {
	object := newMarkObject()
	for _, session := range slices.Sorted(maps.Keys(mentions)) {
		object.text(session, mentions[session])
	}
	return object.bytes()
}

func (r *recordReader) envelope(key string, max int) string {
	var text string
	if r.decode(key, &text, "stored envelope text") && len(appendJSONString(nil, text)) > max {
		r.fail("%s exceeds its encoded byte limit", key)
	}
	return text
}

func fanoutSliceKey(prefix string, slice int) (string, error) {
	if slice < 0 || slice >= FanoutSlices {
		return "", fmt.Errorf("native: fanout slice %d is not from 0 to %d", slice, FanoutSlices-1)
	}
	return prefix + "." + strconv.Itoa(slice), nil
}

func fanoutSessionKey(prefix string, slice int, session string) (string, error) {
	key, err := fanoutSliceKey(prefix, slice)
	switch {
	case err != nil:
		return "", err
	case !ValidNativeSessionID(session):
		return "", fmt.Errorf("native: fanout session is not a native session id")
	}
	return key + "." + session, nil
}

func fanoutStoreKey(prefix, store string) (string, error) {
	if !slices.Contains(fanoutLossStores, store) {
		return "", fmt.Errorf("native: fanout loss store must be log or mailboxes")
	}
	return prefix + "." + store, nil
}

func readHeaderRecord(what string, lines map[string][]string, fields [][2]string) *recordReader {
	r := &recordReader{what: what, err: new(error), fields: make(map[string]json.RawMessage, len(fields))}
	values := make(map[string][]string, len(lines))
	for name, items := range lines {
		if strings.EqualFold(name, HeaderNatsMsgID) || strings.EqualFold(name, HeaderNatsTTL) {
			r.fail("forbids %s", name)
		}
		lower := strings.ToLower(name)
		values[lower] = append(values[lower], items...)
	}
	for _, field := range fields {
		items, ok := values[strings.ToLower(field[0])]
		switch {
		case !ok:
		case len(items) != 1:
			r.fail("names %s %d times", field[0], len(items))
		default:
			r.fields[field[1]] = appendJSONString(nil, items[0])
		}
	}
	return r
}

func isPriorID(value string) bool {
	return value == "" || isRandomID(value)
}

func copyBodyKind(kind string) error {
	switch kind {
	case CopyKindMessage, CopyKindTooLarge:
		return nil
	case CopyKindProjectRemoved:
		return errors.New("native: a project_removed word's body is a RemovalBody")
	case CopyKindGap:
		return errors.New("native: a gap entry's body is a FanoutGap")
	}
	return fmt.Errorf("native: a copy of kind %q has no body", kind)
}

// DecodeCopyBody reads the body of a copy of kind message or too_large, and refuses every other
// kind: a project_removed word's body is a RemovalBody, and a gap entry's a FanoutGap.
func DecodeCopyBody(kind string, raw []byte) (CopyBody, error) {
	if err := copyBodyKind(kind); err != nil {
		return CopyBody{}, err
	}
	r := readRecord("CopyBody", raw, CopyBodyMaxBytes)
	r.refuseRepeatedMember(raw)
	v := readCopyBody(r)
	return *v, r.failed()
}

// Encode writes the body of a copy of the kind given, without parsing or rewriting its envelope
// text, and refuses what DecodeCopyBody refuses.
func (v CopyBody) Encode(kind string) ([]byte, error) {
	if err := copyBodyKind(kind); err != nil {
		return nil, err
	}
	return checked(writeCopyBody(&v), func(raw []byte) (CopyBody, error) { return DecodeCopyBody(kind, raw) })
}
