package logtest

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
)

// CloudSeverities are the severities logging.NewCloudHandler writes, Cloud Logging's names of
// slog's four levels.
var CloudSeverities = dispatchlog.CloudSeverities

// CloudLine reads raw, one line of a log without its newline, as logging.NewCloudHandler writes a
// line, and answers its members, or what it is not: exactly one JSON object that names no member
// twice (a reader that takes the last of two members of one name reads an attribute named message
// as the line's message), whose time is a string in RFC 3339 in UTC, whose severity is one of
// CloudSeverities, whose message is a string, and which has neither msg nor level.
func CloudLine(raw string) (map[string]jsontext.Value, error) {
	return dispatchlog.CloudMembers(raw)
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
	return dispatchlog.MemberText(value)
}
