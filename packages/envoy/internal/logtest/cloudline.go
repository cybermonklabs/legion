package logtest

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// CloudSeverities are the severities logging.NewCloudHandler writes, Cloud Logging's names of
// slog's four levels.
var CloudSeverities = []string{"DEBUG", "INFO", "WARNING", "ERROR"}

// CloudLine reads raw, one line of a log without its newline, as logging.NewCloudHandler writes a
// line, and answers its members, or what it is not: exactly one JSON object that names no member
// twice (a reader that takes the last of two members of one name reads an attribute named message
// as the line's message), whose time is a string in RFC 3339 in UTC, whose severity is one of
// CloudSeverities, whose message is a string, and which has neither msg nor level.
func CloudLine(raw string) (map[string]jsontext.Value, error) {
	decoder := jsontext.NewDecoder(strings.NewReader(raw))
	object, err := decoder.ReadValue()
	if err != nil {
		return nil, fmt.Errorf("not one JSON value that names each member once: %w", err)
	}
	if object.Kind() != '{' {
		return nil, fmt.Errorf("a JSON %v, not an object", object.Kind())
	}
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(object.Clone(), &members); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after its object")
	}
	for _, name := range []string{"time", "severity", "message"} {
		if members[name].Kind() != '"' {
			return nil, fmt.Errorf("no string %s", name)
		}
	}
	stamp := MemberText(members["time"])
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil || !strings.HasSuffix(stamp, "Z") {
		return nil, fmt.Errorf("time %q is not RFC 3339 in UTC", stamp)
	}
	if severity := MemberText(members["severity"]); !slices.Contains(CloudSeverities, severity) {
		return nil, fmt.Errorf("severity %q is none of %q", severity, CloudSeverities)
	}
	for _, name := range []string{"msg", "level"} {
		if _, found := members[name]; found {
			return nil, fmt.Errorf("it has %s beside severity and message", name)
		}
	}
	return members, nil
}

// CloudLines is each line of written, a log every line of which logging.NewCloudHandler wrote,
// read by CloudLine, in order. It fails t naming each line that is not in that form, and a last
// line with no newline, and then stops the test.
func CloudLines(t testing.TB, written string) []map[string]jsontext.Value {
	t.Helper()
	var lines []map[string]jsontext.Value
	number, refused := 0, false
	for line := range strings.Lines(written) {
		number++
		raw, ended := strings.CutSuffix(line, "\n")
		if !ended {
			t.Errorf("line %d of the log does not end: %q", number, line)
			refused = true
			continue
		}
		members, err := CloudLine(raw)
		if err != nil {
			t.Errorf("line %d of the log is not in the form logging.NewCloudHandler writes: %v\n%s", number, err, raw)
			refused = true
			continue
		}
		lines = append(lines, members)
	}
	if refused {
		t.FailNow()
	}
	return lines
}

// MemberText is a member's value as text: a string as it is, any other value as its JSON, and ""
// for a member that is not there.
func MemberText(value jsontext.Value) string {
	var text string
	if value.Kind() == '"' && jsonv2.Unmarshal(value, &text) == nil {
		return text
	}
	return string(value)
}
