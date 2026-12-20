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
		FirstPiece: new(1_500 * time.Millisecond),
		FirstText:  1_501 * time.Millisecond, Whole: 2_502 * time.Millisecond, Refined: 9_503 * time.Millisecond,
		Queued:      new(1_504 * time.Millisecond),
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

	got := loggedLine(t, record)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the line holds %v, want exactly %v", got, want)
	}
}

// A value nobody measured is absent from the line, not a zero: the command bar's card measures
// neither its first piece nor its queue time, so its line holds neither key, and a reader such as
// model-aid-timing.sh reads both as not recorded. A Rewrite measures both, so its line keeps both
// keys, a measured zero included, as before.
func TestARecordLeavesOutWhatItsRunDidNotMeasure(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, time.December, 19, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		record modelrun.Record
		want   map[string]string
	}{{
		name: "a card's record, which measured neither",
		record: modelrun.Record{Aid: "bar-card", Run: "going-1", Outcome: "answered", Build: "3482759d", Started: started,
			FirstText: 900 * time.Millisecond, Whole: 2_100 * time.Millisecond, InputTokens: 1_200, OutputTokens: 40},
		want: map[string]string{
			"aid": "bar-card", "run": "going-1", "outcome": "answered", "build": "3482759d", "started": "2026-12-19T09:00:00Z",
			"first_text_ms": "900", "whole_ms": "2100", "refined_ms": "0",
			"input_tokens": "1200", "output_tokens": "40", "cache_write_tokens": "0", "cache_read_tokens": "0",
		},
	}, {
		name: "a Rewrite's record, which measured both",
		record: modelrun.Record{Aid: "rewrite", Run: "run-1", Outcome: "rewritten", Build: "3482759d", Started: started,
			FirstPiece: new(1_700 * time.Millisecond), FirstText: 1_800 * time.Millisecond, Whole: 4_000 * time.Millisecond,
			Queued: new(1_750 * time.Millisecond), InputTokens: 3_000, OutputTokens: 90, CacheReadTokens: 2_500},
		want: map[string]string{
			"aid": "rewrite", "run": "run-1", "outcome": "rewritten", "build": "3482759d", "started": "2026-12-19T09:00:00Z",
			"first_piece_ms": "1700", "first_text_ms": "1800", "whole_ms": "4000", "refined_ms": "0", "queued_ms": "1750",
			"input_tokens": "3000", "output_tokens": "90", "cache_write_tokens": "0", "cache_read_tokens": "2500",
		},
	}, {
		name: "a Rewrite's record whose model sent no piece and whose calls never waited",
		record: modelrun.Record{Aid: "rewrite", Run: "run-2", Outcome: "failed", Build: "3482759d", Started: started,
			FirstPiece: new(time.Duration(0)), Queued: new(time.Duration(0))},
		want: map[string]string{
			"aid": "rewrite", "run": "run-2", "outcome": "failed", "build": "3482759d", "started": "2026-12-19T09:00:00Z",
			"first_piece_ms": "0", "first_text_ms": "0", "whole_ms": "0", "refined_ms": "0", "queued_ms": "0",
			"input_tokens": "0", "output_tokens": "0", "cache_write_tokens": "0", "cache_read_tokens": "0",
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := loggedLine(t, row.record); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the line holds %v, want exactly %v", got, row.want)
			}
		})
	}
}

// loggedLine is the key=value pairs of the one line Log writes of record, without the handler's
// own time, level and message, which it checks.
func loggedLine(t *testing.T, record modelrun.Record) map[string]string {
	t.Helper()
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
	return got
}
