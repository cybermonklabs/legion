package modelrun_test

import (
	"bytes"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
)

// logfmt is the key=value pairs of one line slog's text handler wrote, each value unquoted.
func logfmt(t *testing.T, line string) map[string]string {
	t.Helper()
	pairs := map[string]string{}
	for rest := line; rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found {
			t.Fatalf("the line %q holds %q, which is no key=value pair", line, rest)
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				t.Fatalf("the line %q quotes a value it does not close: %v", line, err)
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
		} else {
			value, after, _ = strings.Cut(after, " ")
			after = " " + after
		}
		if _, twice := pairs[key]; twice {
			t.Fatalf("the line %q holds %s twice", line, key)
		}
		pairs[key] = value
		rest = strings.TrimPrefix(after, " ")
	}
	return pairs
}

// A finished run logs one line that holds each field of its record, and nothing else beside the
// handler's own time, level and message: no text of the run can reach the log. Every field is set
// to a value no other field holds, so a field written under another's key, or left out, shows.
func TestARecordIsOneLineOfItsFieldsAlone(t *testing.T) {
	t.Parallel()
	record := modelrun.Record{
		Aid: "rewrite", Run: "0b8c6f70-3f0e-4c1a-9a43-5d1e7a2b9c10", Outcome: "rewritten", Build: "3482759d",
		Started:    time.Date(2026, time.December, 17, 8, 30, 1, 250_000_000, time.UTC),
		FirstPiece: 1_500 * time.Millisecond,
		FirstText:  1_501 * time.Millisecond, Whole: 2_502 * time.Millisecond, Refined: 9_503 * time.Millisecond,
		Queued:      1_504 * time.Millisecond,
		InputTokens: 11, OutputTokens: 12, CacheWriteTokens: 13, CacheReadTokens: 14,
	}
	want := map[string]string{
		"aid": "rewrite", "run": record.Run, "outcome": "rewritten", "build": "3482759d",
		"started": "2026-12-17T08:30:01.25Z", "first_piece_ms": "1500", "first_text_ms": "1501",
		"whole_ms": "2502", "refined_ms": "9503", "queued_ms": "1504",
		"input_tokens": "11", "output_tokens": "12", "cache_write_tokens": "13", "cache_read_tokens": "14",
	}
	fields := reflect.ValueOf(record)
	if fields.NumField() != len(want) {
		t.Fatalf("Record has %d fields and the test names %d: name the new field's key", fields.NumField(), len(want))
	}
	for i := range fields.NumField() {
		if fields.Field(i).IsZero() {
			t.Fatalf("the test leaves %s zero, so the line could leave it out unseen", fields.Type().Field(i).Name)
		}
	}

	var written bytes.Buffer
	modelrun.Log(slog.New(slog.NewTextHandler(&written, nil)), record)
	lines := strings.Split(strings.TrimSuffix(written.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("the record wrote %d lines, want one: %q", len(lines), written.String())
	}
	got := logfmt(t, lines[0])
	if got["msg"] != "dispatch: model aid run" || got["level"] != "INFO" {
		t.Fatalf("the line is %q, want an INFO line with the message %q", lines[0], "dispatch: model aid run")
	}
	delete(got, "time")
	delete(got, "level")
	delete(got, "msg")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the line holds %v, want exactly %v", got, want)
	}
}
