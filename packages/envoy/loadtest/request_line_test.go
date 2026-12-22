package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readTestdata is the fixture name under testdata/, whole.
func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// readServerLine reads each captured line of request-lines-forms.txt, an earlier build's text lines
// and the head's JSON lines: the request lines with the request line's message, a string as its
// text and a number as its digits, and the previous-token warning, whose message begins with the
// request line's words, with a message of its own.
func TestReadServerLineReadsTheCapturedLinesOfEitherForm(t *testing.T) {
	t.Parallel()
	const previousToken = "dispatch: request authenticated with a previous shared agent token"
	lines := strings.Split(strings.TrimSuffix(readTestdata(t, "request-lines-forms.txt"), "\n"), "\n")[3:]
	request := func(at, host string) map[string]string {
		return map[string]string{"time": at, "method": "GET", "route": "/api/v1/whoami", "path": "/api/v1/whoami",
			"caller": "", "host": host, "user_agent": "curl/8.14.1", "status": "200", "elapsed_ms": "0", "db_ms": "0"}
	}
	want := []struct {
		message string
		fields  map[string]string
	}{
		{requestLineMessage, request("2026-12-18T17:50:21.603Z", "127.0.0.1:17431")},
		{previousToken, map[string]string{"entry": "2", "path": "/api/v1/whoami"}},
		{requestLineMessage, request("2026-12-18T17:50:21.814Z", "127.0.0.1:17431")},
		{requestLineMessage, request("2026-12-18T23:34:38.894189908Z", "127.0.0.1:17491")},
		{previousToken, map[string]string{"entry": "2", "path": "/api/v1/whoami"}},
		{requestLineMessage, request("2026-12-18T23:34:38.91605107Z", "127.0.0.1:17491")},
	}
	if len(lines) != len(want) {
		t.Fatalf("the fixture holds %d captured lines, want %d", len(lines), len(want))
	}
	for i, line := range lines {
		read, err := readServerLine(line)
		if err != nil || read.Message != want[i].message {
			t.Errorf("line %d reads the message %q (%v), want %q: %s", i+4, read.Message, err, want[i].message, line)
			continue
		}
		for key, value := range want[i].fields {
			if got, found := read.Field(key); !found || got != value {
				t.Errorf("line %d reads %s=%q (found %t), want %q: %s", i+4, key, got, found, value, line)
			}
		}
		for _, key := range []string{"msg", "message"} {
			if got, found := read.Field(key); found {
				t.Errorf("line %d holds its message as the field %s=%q too: %s", i+4, key, got, line)
			}
		}
		wantLevel := "INFO"
		if i == 1 {
			wantLevel = "WARN"
		} else if i == 4 {
			wantLevel = "WARNING"
		}
		if read.Level != wantLevel {
			t.Errorf("line %d has level %q, want %q", i+4, read.Level, wantLevel)
		}
	}
}

// A line readServerLine cannot read whole is an error, answered with what it read before the field
// it could not read: each row is a captured line with one change.
func TestReadServerLineRefusesALineItCannotReadWhole(t *testing.T) {
	t.Parallel()
	lines := strings.Split(strings.TrimSuffix(readTestdata(t, "request-lines-forms.txt"), "\n"), "\n")
	text, cloud := lines[3], lines[6]
	for _, row := range []struct {
		what, line, old, new, fault string
		message                     string
		read, unread                string
	}{
		{"a JSON line that names its message twice", cloud, `"method":`, `"message":"dispatch: request","method":`,
			"not one JSON object that names each member once", "", "", "method"},
		{"a quoted text value with no end", text, `caller=""`, `caller="`,
			"field caller has an unterminated quoted value", requestLineMessage, "method", "status"},
		{"a quoted text value that runs into the next field", text, `msg="dispatch: request"`, `msg="dispatch: request"x`,
			"field msg runs into the next one", "", "time", "method"},
		{"a text word with no value", text, `roster_wait_ms=0`, `roster_wait_ms=0 stray`,
			`"stray" is no key=value field`, requestLineMessage, "roster_wait_ms", ""},
	} {
		changed := strings.Replace(row.line, row.old, row.new, 1)
		if changed == row.line {
			t.Fatalf("%s: the captured line holds no %s: %s", row.what, row.old, row.line)
		}
		read, err := readServerLine(changed)
		if err == nil || !strings.Contains(err.Error(), row.fault) {
			t.Errorf("%s: read with the error %v, want one holding %q: %s", row.what, err, row.fault, changed)
		}
		if read.Message != row.message {
			t.Errorf("%s: read the message %q before the fault, want %q", row.what, read.Message, row.message)
		}
		if _, found := read.Field(row.read); row.read != "" && !found {
			t.Errorf("%s: read no %s, which comes before the fault: %v", row.what, row.read, read.Attrs)
		}
		if got, found := read.Field(row.unread); row.unread != "" && found {
			t.Errorf("%s: read %s=%q, which comes after the fault or in a line refused whole", row.what, row.unread, got)
		}
	}
}
