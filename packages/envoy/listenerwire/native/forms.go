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

// The readers and writers that the generated codecs of the copy and fan-out forms
// (copy_generated.go, fanout_generated.go) call for the kinds of field of
// src/envoy-native-forms.ts.

func (r *recordReader) uintText(key string) uint64 {
	var text string
	if !r.decode(key, &text, "uint64 decimal text") {
		return 0
	}
	n, ok := ParseSequence(text)
	if !ok {
		r.fail("%s is not uint64 decimal text", key)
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
		values[i] = item.uintText(key)
	}
	return values
}

func writeUintTexts(values []uint64) []byte {
	return markList(values, func(n uint64) []byte { return appendJSONString(nil, strconv.FormatUint(n, 10)) })
}

// checkListObject refuses raw unless it is one JSON object of at most max bytes, from its opening
// brace to its closing one, so that a writer that puts it in raw adds no member beside it.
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
	case len(key)+1+len(session) > FanoutKeyMaxBytes:
		return "", fmt.Errorf("native: fanout key is too long")
	}
	return key + "." + session, nil
}

func fanoutStoreKey(prefix, store string) (string, error) {
	if !slices.Contains(fanoutLossStores, store) {
		return "", fmt.Errorf("native: fanout loss store must be log or mailboxes")
	}
	return prefix + "." + store, nil
}

func copyHeaderValues(lines map[string][]string) (map[string][]string, error) {
	values := make(map[string][]string, len(lines))
	for name, items := range lines {
		if strings.EqualFold(name, HeaderNatsMsgID) || strings.EqualFold(name, HeaderNatsTTL) {
			return nil, fmt.Errorf("native: copy header forbids %s", name)
		}
		lower := strings.ToLower(name)
		values[lower] = append(values[lower], items...)
	}
	return values, nil
}

func copyHeaderValue(values map[string][]string, name string) (string, error) {
	items := values[strings.ToLower(name)]
	if len(items) != 1 {
		return "", fmt.Errorf("native: copy header needs one %s", name)
	}
	return items[0], nil
}

func isPriorID(value string) bool {
	return value == "" || isRandomID(value)
}

func copyBodyRemoval(kind string) (bool, error) {
	switch kind {
	case CopyKindMessage, CopyKindTooLarge:
		return false, nil
	case CopyKindProjectRemoved:
		return true, nil
	}
	return false, fmt.Errorf("native: a copy of kind %q has no copy body", kind)
}

// DecodeCopyBody reads a copy's body in the form that its Envoy-Kind gives: every field for a
// message or too_large word, and only FirstAt and a project for project_removed.
func DecodeCopyBody(kind string, raw []byte) (CopyBody, error) {
	removal, err := copyBodyRemoval(kind)
	if err != nil {
		return CopyBody{}, err
	}
	r := readRecord("CopyBody", raw, CopyBodyMaxBytes)
	v := readCopyBody(r, removal)
	return *v, r.failed()
}

// Encode writes the body of a copy of the kind given, without parsing or rewriting its envelope
// text, and refuses a field that the kind does not hold.
func (v CopyBody) Encode(kind string) ([]byte, error) {
	removal, err := copyBodyRemoval(kind)
	if err != nil {
		return nil, err
	}
	if err := checkCopyBody(&v, removal); err != nil {
		return nil, err
	}
	return checked(writeCopyBody(&v, removal), func(raw []byte) (CopyBody, error) { return DecodeCopyBody(kind, raw) })
}
