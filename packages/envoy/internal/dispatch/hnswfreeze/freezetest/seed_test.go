package freezetest

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
)

// logForms are the two forms a server's log lines take: the JSON of logging.NewCloudHandler, which
// this tree's server writes, and the slog text of a build before it, such as the seed control's
// build of main.
var logForms = []struct {
	name    string
	handler func(io.Writer) slog.Handler
}{
	{"json", logging.NewCloudHandler},
	{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
}

func TestFactsStartBoundReadsTheFirstCompletePass(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 12, 1, 2, 3, 123456789, time.UTC)
	for _, form := range logForms {
		var log bytes.Buffer
		logger := slog.New(form.handler(&log))
		logger.Info("unrelated message", "started", started.Add(-time.Hour))
		unrelated := log.String()
		log.Reset()
		logger.Info("dispatch: Legion facts pass started", "started", started)
		first := log.String()
		log.Reset()
		logger.Info("dispatch: Legion facts pass started", "started", started.Add(time.Hour))
		second := log.String()
		// The text form floors the time to milliseconds; the JSON form writes it whole.
		wantRaw, wantBound := "2026-12-12T01:02:03.123Z", started.Truncate(time.Millisecond).Add(time.Millisecond)
		if form.name == "json" {
			wantRaw, wantBound = "2026-12-12T01:02:03.123456789Z", started.Add(time.Millisecond)
		}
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
			t.Run(form.name+"/"+row.name, func(t *testing.T) {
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
				if raw != wantRaw || !bound.Equal(wantBound) || !bound.After(started) {
					t.Fatalf("first complete canonical pass produced %q and %s, want the raw started field %q and outward bound %s", raw, bound, wantRaw, wantBound)
				}
			})
		}
	}
}

func TestFactsStartBoundRejectsMalformedFirstPass(t *testing.T) {
	t.Parallel()
	for _, form := range logForms {
		for _, row := range []struct {
			name string
			args []any
		}{
			{"missing_started", nil},
			{"empty_started", []any{"started", ""}},
			{"malformed_started", []any{"started", "not-a-time"}},
			{"zero_started", []any{"started", time.Time{}}},
		} {
			t.Run(form.name+"/"+row.name, func(t *testing.T) {
				var log bytes.Buffer
				logger := slog.New(form.handler(&log))
				logger.Info("dispatch: Legion facts pass started", row.args...)
				// A later valid pass cannot repair malformed evidence in the first complete pass.
				logger.Info("dispatch: Legion facts pass started", "started", time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC))
				if raw, bound, err := factsStartBound(log.String()); err == nil || !bound.IsZero() {
					t.Fatalf("malformed first-pass evidence fell through to a usable bound: raw %q, bound %s (%v)", raw, bound, err)
				}
			})
		}
	}
}
