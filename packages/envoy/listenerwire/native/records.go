package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The reading and writing every record codec of this package shares: the twin of RecordReader in
// packages/contracts' src/envoy-native-record-reader.ts. A record is one JSON object; a field
// outside the ones its record names, a missing field and a value past its bound are refused, and
// each name is matched exactly, where encoding/json would match one in any case.

// recordReader reads one record's fields. The first refusal of the record or of any object nested
// in it is kept in *err, which they share, so that a decoder reads every field in one pass and
// asks once.
type recordReader struct {
	what   string
	fields map[string]json.RawMessage
	err    *error
}

// readRecord reads raw as one JSON object of text checkJSONText takes, of at most maxBytes bytes
// when maxBytes is above 0.
func readRecord(what string, raw []byte, maxBytes int) *recordReader {
	r := &recordReader{what: what, err: new(error)}
	if maxBytes > 0 && len(raw) > maxBytes {
		r.fail("an encoding of %d bytes, past %d", len(raw), maxBytes)
		return r
	}
	if err := checkJSONText(raw); err != nil {
		r.fail("%v", err)
		return r
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&r.fields); err != nil {
		r.fail("not a JSON object: %v", err)
		return r
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		r.fail("more than one JSON value")
	}
	if r.fields == nil {
		r.fail("not a JSON object")
	}
	return r
}

// object reads value as an object nested in r's record, named what in a refusal.
func (r *recordReader) object(what string, value json.RawMessage) *recordReader {
	sub := &recordReader{what: r.what + " " + what, err: r.err}
	if err := json.Unmarshal(value, &sub.fields); err != nil || sub.fields == nil {
		sub.fail("not a JSON object")
	}
	return sub
}

// failed is the record's first refusal, nil while there is none.
func (r *recordReader) failed() error {
	return *r.err
}

func (r *recordReader) fail(format string, args ...any) {
	if *r.err == nil {
		*r.err = fmt.Errorf("native: %s: %s", r.what, fmt.Sprintf(format, args...))
	}
}

// keys refuses a field outside required and optional, naming the least in byte order so that a
// record's refusal is the same on every read, and a missing required one.
func (r *recordReader) keys(required []string, optional ...string) {
	var unknown string
	found := false
	for key := range r.fields {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) && (!found || key < unknown) {
			unknown, found = key, true
		}
	}
	if found {
		r.fail("unknown field %s", unknown)
	}
	for _, key := range required {
		if _, ok := r.fields[key]; !ok {
			r.fail("missing field %s", key)
		}
	}
}

func (r *recordReader) has(key string) bool {
	_, ok := r.fields[key]
	return ok
}

// decode reads key into v, refusing a value of another JSON type and null, which encoding/json
// leaves as v's zero value.
func (r *recordReader) decode(key string, v any, what string) bool {
	if r.failed() != nil {
		return false
	}
	if isJSONNull(r.fields[key]) || json.Unmarshal(r.fields[key], v) != nil {
		r.fail("%s is not %s", key, what)
		return false
	}
	return true
}

// protocol refuses a record of any protocol version but version.
func (r *recordReader) protocol(version int) {
	var got int
	if r.decode("protocol", &got, "a protocol version") && got != version {
		r.fail("unknown protocol version %d", got)
	}
}

// version refuses a record in the context records' JSON rules, a context operation's form or a
// transfer state, whose v is not version.
func (r *recordReader) version(version uint64) {
	if v := r.integer("v", JSONSequenceMax); r.failed() == nil && v != version {
		r.fail("unknown version %d", v)
	}
}

// text reads a text field: one holding no control character, of at most max bytes, and not empty
// when nonEmpty.
func (r *recordReader) text(key string, max int, nonEmpty bool) string {
	var value string
	if !r.decode(key, &value, "a string") {
		return ""
	}
	switch {
	case strings.ContainsFunc(value, unicode.IsControl):
		r.fail("%s holds a control character", key)
	case len(value) > max:
		r.fail("%s is longer than %d bytes", key, max)
	case nonEmpty && value == "":
		r.fail("%s is empty", key)
	}
	return value
}

// matching reads a string field that valid takes.
func (r *recordReader) matching(key string, valid func(string) bool, what string) string {
	var value string
	if r.decode(key, &value, what) && !valid(value) {
		r.fail("%s is not %s", key, what)
	}
	return value
}

// visibleText reads a string field of visible ASCII alone, of at most max bytes.
func (r *recordReader) visibleText(key string, max int, what string) string {
	return r.matching(key, func(value string) bool { return len(value) <= max && visibleASCII.MatchString(value) }, what)
}

func (r *recordReader) streamIdentity(key string) string {
	return r.matching(key, ValidStreamID, "a stream identity")
}

// session reads a session id of the native path, which presence and a transfer name.
func (r *recordReader) session(key string) string {
	return r.matching(key, ValidNativeSessionID, "a session id of the native path")
}

// integer reads a whole number from 0 to max (wholeNumber).
func (r *recordReader) integer(key string, max uint64) uint64 {
	if r.failed() != nil {
		return 0
	}
	value, ok := wholeNumber(r.fields[key], max)
	if !ok {
		r.fail("%s is not a whole number from 0 to %d", key, max)
	}
	return value
}

func (r *recordReader) boolean(key string) bool {
	var value bool
	r.decode(key, &value, "true or false")
	return value
}

// time reads a time in its canonical text (canonicalTime).
func (r *recordReader) time(key string) time.Time {
	var value string
	if !r.decode(key, &value, "a time") {
		return time.Time{}
	}
	t, err := parseCanonicalTime(value)
	if err != nil || t.IsZero() {
		r.fail("%s is not a canonical RFC 3339 time in UTC other than the zero time", key)
	}
	return t
}

func (r *recordReader) array(key string) []json.RawMessage {
	var values []json.RawMessage
	r.decode(key, &values, "a list")
	return values
}

// canonicalTime is t as a record holds a time: RFC 3339 in UTC, with no fraction or with one of
// one to nine digits whose last is not 0, as time.RFC3339Nano writes it.
func canonicalTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// parseCanonicalTime reads text written by canonicalTime, and refuses any other spelling of a
// time, so that every reader of a record reads one text for one time.
func parseCanonicalTime(text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, err
	}
	if canonicalTime(t) != text {
		return time.Time{}, fmt.Errorf("native: %q is not the canonical text of its time", text)
	}
	return t.UTC(), nil
}

// encodeRecord writes v, a record's wire struct, as one JSON object in its fields' order, with no
// HTML escape and no trailing newline, after refusing any text that is not UTF-8, which
// encoding/json would write as another text.
func encodeRecord(v any, texts ...string) ([]byte, error) {
	for _, text := range texts {
		if !utf8.ValidString(text) {
			return nil, fmt.Errorf("native: a record field is not UTF-8: %q", text)
		}
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
