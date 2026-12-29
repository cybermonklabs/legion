package sessionanswers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// A pause that its context ends returns the context's error with the fill still paused: a read
// that has run longer than SlowRead and never ends holds it, so the pause asks again each
// PauseAskEvery until the context ends on its third wait, and it logs the caller's line that the
// fill paused and not the one that it continues. The keyword fill's test
// (textversions.TestThePauseFollowsTheAnswersReadsThisProcessServes) holds every way a pause ends
// on its reads; this is the way it ends on its context, which a fill stopping takes.
func TestAPauseItsContextEndsReturnsTheContextsError(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	latency := NewLatency(now)
	latency.Begin()
	at = at.Add(SlowRead + time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var waits []time.Duration
	wait := func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		at = at.Add(d)
		if len(waits) == 3 {
			cancel()
		}
		return ctx.Err()
	}
	var records logtest.Recorder
	lines := PauseLines{Paused: "the fill paused", Continues: "the fill continues"}

	if err := Pause(latency, now, wait, slog.New(&records), lines)(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("the pause its context ended answered %v; want %v", err, context.Canceled)
	}
	if want := []time.Duration{PauseAskEvery, PauseAskEvery, PauseAskEvery}; !slices.Equal(waits, want) {
		t.Errorf("the pause waited %v; want %v, the waits before its context ended", waits, want)
	}
	var logged []string
	for _, record := range records.Records() {
		logged = append(logged, record.Message)
	}
	if want := []string{lines.Paused}; !slices.Equal(logged, want) {
		t.Errorf("the pause logged %q; want %q", logged, want)
	}
}
