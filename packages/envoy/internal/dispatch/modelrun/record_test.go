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
	thinking := 15
	record := modelrun.Record{
		Aid: "bar-card", Run: "0b8c6f70-3f0e-4c1a-9a43-5d1e7a2b9c10", Outcome: "answered", Build: "3482759d",
		Started:   time.Date(2026, time.December, 17, 8, 30, 1, 250_000_000, time.UTC),
		FirstText: 1_501 * time.Millisecond, Whole: 2_502 * time.Millisecond, Refined: 9_503 * time.Millisecond,
		InputTokens: 11, OutputTokens: 12, CacheWriteTokens: 13, CacheReadTokens: 14, ThinkingTokens: &thinking,
		Card: &modelrun.CardRun{
			ModelCalls: 16, Searches: 17, FirstCall: &modelrun.CallTokens{Input: 18, CacheRead: 19, CacheWrite: 20},
			SeedBodyChars: []int{600, 0, 21},
		},
	}
	want := map[string]string{
		"aid": "bar-card", "run": record.Run, "outcome": "answered", "build": "3482759d",
		"started": "2026-12-17T08:30:01.25Z", "first_text_ms": "1501", "whole_ms": "2502", "refined_ms": "9503",
		"input_tokens": "11", "output_tokens": "12", "cache_write_tokens": "13", "cache_read_tokens": "14",
		"thinking_tokens": "15", "model_calls": "16", "searches": "17", "first_call_input_tokens": "18",
		"first_call_cache_read_tokens": "19", "first_call_cache_write_tokens": "20", "seed_body_chars": "600,0,21",
	}
	for value, fields := range map[string]reflect.Value{
		"Record": reflect.ValueOf(record), "CardRun": reflect.ValueOf(*record.Card), "CallTokens": reflect.ValueOf(*record.Card.FirstCall),
	} {
		for i := range fields.NumField() {
			if fields.Field(i).IsZero() {
				t.Fatalf("the test leaves %s.%s zero, so the line could leave it out unseen", value, fields.Type().Field(i).Name)
			}
		}
	}
	keys := reflect.TypeOf(record).NumField() - 1 + reflect.TypeOf(*record.Card).NumField() - 1 + reflect.TypeOf(*record.Card.FirstCall).NumField()
	if keys != len(want) {
		t.Fatalf("Record, CardRun and CallTokens have %d fields and the test names %d: name the new field's key", keys, len(want))
	}
	if got := loggedFields(t, record); !reflect.DeepEqual(got, want) {
		t.Fatalf("the line holds %v, want exactly %v", got, want)
	}
}

// The card's own observations are logged for a card's run alone: a Rewrite or a Define, which
// makes no seeding search and counts no seed, logs none of their keys, so no zero of theirs reads
// as a measured one.
func TestARunOfAnotherAidLogsNoCardObservation(t *testing.T) {
	t.Parallel()
	got := loggedFields(t, modelrun.Record{Aid: "rewrite", Run: "r", Outcome: "rewritten", InputTokens: 1})
	for _, key := range []string{"model_calls", "searches", "first_call_input_tokens", "first_call_cache_read_tokens",
		"first_call_cache_write_tokens", "seed_body_chars"} {
		if value, logged := got[key]; logged {
			t.Errorf("a Rewrite's record logs %s=%s, which only a card's run observes", key, value)
		}
	}
}

// A count the provider never reported is left out of the line, never written as 0: a run whose
// provider reported no reasoning logs no thinking_tokens, and a card whose first call reported no
// usage logs none of its first call's counts, so a reading that needs them reads them as missing.
// A reported 0 is written.
func TestACountTheProviderNeverReportedIsLeftOut(t *testing.T) {
	t.Parallel()
	got := loggedFields(t, modelrun.Record{Aid: "bar-card", Run: "r", Outcome: "answered", InputTokens: 1,
		Card: &modelrun.CardRun{ModelCalls: 1, Searches: 1}})
	for _, key := range []string{"thinking_tokens", "first_call_input_tokens", "first_call_cache_read_tokens", "first_call_cache_write_tokens"} {
		if value, logged := got[key]; logged {
			t.Errorf("the line logs %s=%s, which the provider never reported", key, value)
		}
	}
	zero := 0
	got = loggedFields(t, modelrun.Record{Aid: "bar-card", Run: "r", Outcome: "answered", ThinkingTokens: &zero,
		Card: &modelrun.CardRun{FirstCall: &modelrun.CallTokens{}}})
	for _, key := range []string{"thinking_tokens", "first_call_input_tokens", "first_call_cache_read_tokens", "first_call_cache_write_tokens"} {
		if got[key] != "0" {
			t.Errorf("the line logs %s=%q, want the reported 0", key, got[key])
		}
	}
}

// loggedFields is the one line Log writes for record, without the handler's own time, level and
// message.
func loggedFields(t *testing.T, record modelrun.Record) map[string]string {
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
