package store

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// loggedLines is every record of the log with this message, in the order they were written. A
// test reads the records themselves rather than a rendering of them, so an attribute it asserts on
// is the value the code logged and not a formatting of it.
func loggedLines(records *logtest.Recorder, message string) []slog.Record {
	var matched []slog.Record
	for _, record := range records.Records() {
		if record.Message == message {
			matched = append(matched, record)
		}
	}
	return matched
}

// oneLine is the single record with this message, and fails the test when there is any other
// number of them: a pass that logged its finish twice is as wrong as one that logged it never.
func oneLine(t *testing.T, records *logtest.Recorder, message string) slog.Record {
	t.Helper()
	matched := loggedLines(records, message)
	if len(matched) != 1 {
		t.Fatalf("logged %d lines reading %q, want exactly one", len(matched), message)
	}
	return matched[0]
}

// loggedAttr is the value a record carries under key, and fails the test when it carries none:
// an attribute a reader needs is part of the line, not a detail of it.
func loggedAttr(t *testing.T, record slog.Record, key string) slog.Value {
	t.Helper()
	var found slog.Value
	var ok bool
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			found, ok = attr.Value, true
			return false
		}
		return true
	})
	if !ok {
		t.Fatalf("the line %q carries no %s attribute", record.Message, key)
	}
	return found
}
