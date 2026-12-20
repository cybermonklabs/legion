package freezetest

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestFactsStartBoundReadsTheFirstCompletePass(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 12, 1, 2, 3, 123456789, time.UTC)
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	logger.Info("unrelated message", "started", started.Add(-time.Hour))
	unrelated := log.String()
	log.Reset()
	logger.Info("dispatch: Legion facts pass started", "started", started)
	first := log.String()
	log.Reset()
	logger.Info("dispatch: Legion facts pass started", "started", started.Add(time.Hour))
	second := log.String()
	for _, row := range []struct {
		name string
		log  string
		seen bool
	}{
		{"no_pass", unrelated, false},
		{"partial_first_pass", unrelated + strings.TrimSuffix(first, "\n"), false},
		{"complete_first_pass", unrelated + first, true},
		{"later_pass_cannot_replace_first", unrelated + first + second, true},
		{"partial_next_pass", first + strings.TrimSuffix(second, "\n"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw, bound, err := factsStartBound(row.log)
			if err != nil {
				t.Fatal(err)
			}
			if !row.seen {
				if raw != "" || !bound.IsZero() {
					t.Fatalf("a missing complete pass produced evidence %q and bound %s", raw, bound)
				}
				return
			}
			want := started.Truncate(time.Millisecond).Add(time.Millisecond)
			if raw != "2026-12-12T01:02:03.123Z" || !bound.Equal(want) || !bound.After(started) {
				t.Fatalf("first complete canonical pass produced %q and %s, want the raw started field and outward bound %s", raw, bound, want)
			}
		})
	}
}

func TestFactsStartBoundRejectsMalformedFirstPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []any
	}{
		{"missing_started", nil},
		{"empty_started", []any{"started", ""}},
		{"malformed_started", []any{"started", "not-a-time"}},
		{"zero_started", []any{"started", time.Time{}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var log bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&log, nil))
			logger.Info("dispatch: Legion facts pass started", row.args...)
			// A later valid pass cannot repair malformed evidence in the first complete pass.
			logger.Info("dispatch: Legion facts pass started", "started", time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC))
			if raw, bound, err := factsStartBound(log.String()); err == nil || !bound.IsZero() {
				t.Fatalf("malformed first-pass evidence fell through to a usable bound: raw %q, bound %s (%v)", raw, bound, err)
			}
		})
	}
}
