package parttest

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// MarkedLog is a log whose readers see what was written since the last Reset.
type MarkedLog struct {
	logtest.Buffer
	from int
}

func (l *MarkedLog) Reset() { l.from = l.Buffer.Len() }

func (l *MarkedLog) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	unread := l.Buffer.String()[l.from:]
	if unread == "" {
		return 0, io.EOF
	}
	n := copy(p, unread)
	l.from += n
	return n, nil
}

func (l *MarkedLog) String() string { return l.Buffer.String()[l.from:] }

func (l *MarkedLog) Len() int { return l.Buffer.Len() - l.from }

// Lines returns the records of logs whose message is name and whose fields equal those of where.
func Lines(logs, name string, where map[string]any) []map[string]any {
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != name {
			continue
		}
		matches := true
		for key, value := range where {
			if record[key] != value {
				matches = false
				break
			}
		}
		if matches {
			found = append(found, record)
		}
	}
	return found
}

// SoleRecord fails the test unless logs holds exactly one line.
func SoleRecord(t *testing.T, logs string) map[string]any {
	t.Helper()
	written := strings.TrimSpace(logs)
	lines := strings.Split(written, "\n")
	if written == "" || len(lines) != 1 {
		t.Fatalf("one request wrote %d record lines, want exactly one:\n%s", len(lines), logs)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("the record line is not JSON: %v\n%s", err, lines[0])
	}
	return record
}

// RequireFields requires of record the fields of want, and allows it others.
func RequireFields(t *testing.T, record map[string]any, want map[string]any) {
	t.Helper()
	for field, expected := range want {
		if record[field] != expected {
			line, _ := json.Marshal(record)
			t.Fatalf("the record's %s = %#v, want %#v: %s", field, record[field], expected, line)
		}
	}
}
