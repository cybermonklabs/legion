package sessionanswers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// A pause that its context ends returns the context's error with the fill still paused: a read
// that has run longer than SlowRead and never ends holds it, so the pause asks again each
// PauseAskEvery until the context ends on its third wait, and it logs the caller's line that the
// fill paused and not the one that it continues: the way a pause ends on its context, which a fill
// stopping takes.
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

// TestThePauseFollowsTheAnswersReadsThisProcessServes holds the pause to each state a fill is in,
// filling or paused, with the answers reads that move it or leave it, one row each. A row runs a
// fill of two batches that asks the pause before each, on answers reads a Latency records, on a
// fake clock that moves only where the row moves it and as the paused fill waits. The row's reads
// before the fill, while its first batch runs and while it is paused bring the state and the event
// the row names. The row reads each pause: how many batches had begun when it paused, none begun
// while it lasted; how long it lasted; and the lines it logged among the batches'.
func TestThePauseFollowsTheAnswersReadsThisProcessServes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// before brings the reads to the row's state as the fill asks before its first batch;
		// duringFirstBatch runs once the first batch has begun; whilePaused runs each step once the
		// fill has been paused its at.
		before, duringFirstBatch []readStep
		whilePaused              []timedStep
		want                     []observedPause
	}{
		{
			name: "filling, no read over 800 ms in 10 s and none running over 800 ms: the next batch runs",
			before: []readStep{
				readBegins("slow"), timePasses(900 * time.Millisecond), readEnds("slow"),
				timePasses(9200 * time.Millisecond),
				readBegins("800 ms"), readBegins("running"), timePasses(800 * time.Millisecond), readEnds("800 ms"),
			},
		},
		{
			name: "filling, a read ended over 800 ms: no next batch",
			before: []readStep{
				readBegins("slow"), timePasses(801 * time.Millisecond), readEnds("slow"),
				timePasses(4 * time.Second),
			},
			want: []observedPause{{after: 0, lasted: 6 * time.Second}},
		},
		{
			name:        "filling, a read has run over 800 ms and not ended: no next batch",
			before:      []readStep{readBegins("slow"), timePasses(801 * time.Millisecond)},
			whilePaused: []timedStep{{5 * time.Second, readEnds("slow")}},
			want:        []observedPause{{after: 0, lasted: 15 * time.Second}},
		},
		{
			name:             "filling, a read turns slow while a batch runs: that batch goes on; no next batch",
			before:           []readStep{readBegins("slow"), timePasses(500 * time.Millisecond)},
			duringFirstBatch: []readStep{timePasses(400 * time.Millisecond)},
			whilePaused:      []timedStep{{2 * time.Second, readEnds("slow")}},
			want:             []observedPause{{after: 1, lasted: 12 * time.Second}},
		},
		{
			name:   "paused, 10 s pass with no slow read: continues",
			before: []readStep{readBegins("slow"), timePasses(900 * time.Millisecond), readEnds("slow")},
			whilePaused: []timedStep{
				{2 * time.Second, readBegins("800 ms")}, {2800 * time.Millisecond, readEnds("800 ms")},
				{9500 * time.Millisecond, readBegins("running")},
			},
			want: []observedPause{{after: 0, lasted: 10 * time.Second}},
		},
		{
			name:        "paused, a slow read inside the 10 s: the 10 s start again",
			before:      []readStep{readBegins("slow"), timePasses(900 * time.Millisecond), readEnds("slow")},
			whilePaused: []timedStep{{5 * time.Second, readBegins("1 s")}, {6 * time.Second, readEnds("1 s")}},
			want:        []observedPause{{after: 0, lasted: 16 * time.Second}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := &pauseRig{now: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC), reads: map[string]Read{}}
			rig.latency = NewLatency(rig.clock)
			rig.run(row.before)

			pending := row.whilePaused
			wait := func(ctx context.Context, d time.Duration) error {
				if d != PauseAskEvery {
					t.Errorf("the paused fill waited %v to ask again; want PauseAskEvery, %v", d, PauseAskEvery)
				}
				if !rig.paused {
					rig.paused, rig.pausedAt, rig.pausedAfter = true, rig.now, rig.begun
				}
				until := rig.now.Add(d)
				for len(pending) > 0 && !rig.pausedAt.Add(pending[0].at).After(until) {
					rig.now = rig.pausedAt.Add(pending[0].at)
					pending[0].step(rig)
					pending = pending[1:]
				}
				rig.now = until
				if rig.now.Sub(rig.pausedAt) > time.Minute {
					return errors.New("the fill stayed paused for a minute")
				}
				return ctx.Err()
			}
			var records logtest.Recorder
			pause := Pause(rig.latency, rig.clock, wait, slog.New(&records), pauseRowLines)

			// The fill: before each of its two batches it asks the pause, and a batch begins only
			// once the pause returned, so none begins while a pause lasts.
			var lines []string
			for range 2 {
				logged := len(records.Records())
				if err := pause(t.Context()); err != nil {
					t.Fatalf("the pause answered %v", err)
				}
				for _, record := range records.Records()[logged:] {
					lines = append(lines, record.Message)
				}
				if rig.paused {
					rig.pauses = append(rig.pauses, observedPause{after: rig.pausedAfter, lasted: rig.now.Sub(rig.pausedAt)})
					rig.paused = false
				}
				lines = append(lines, pauseRowBatch)
				if rig.begun++; rig.begun == 1 {
					rig.run(row.duringFirstBatch)
				}
			}
			if !slices.Equal(rig.pauses, row.want) {
				t.Errorf("the fill paused %+v; want %+v (after: the batches begun when it paused; lasted: on the fake clock)", rig.pauses, row.want)
			}
			if len(pending) > 0 {
				t.Errorf("the fill continued before the reads of its pause at %v ran", pending[0].at)
			}
			if want := pauseRowLog(row.want, 2); !slices.Equal(lines, want) {
				t.Errorf("the fill logged\n%q\nwant\n%q", lines, want)
			}
		})
	}
}

// pauseRowLines are the pause's lines in TestThePauseFollowsTheAnswersReadsThisProcessServes, and
// pauseRowBatch the line its fill notes as each batch begins.
var pauseRowLines = PauseLines{Paused: "the fill paused", Continues: "the fill continues"}

const pauseRowBatch = "a batch begins"

// pauseRig is one row's answers reads, the fake clock they and the pause read, and what the fill
// did with them: the batches it began, the pause it is in, and the pauses it ended.
type pauseRig struct {
	now     time.Time
	latency *Latency
	// reads holds each read the row began and has not ended, by its name.
	reads map[string]Read
	// begun counts the batches the fill began. While paused, the fill has been paused since
	// pausedAt, with pausedAfter batches begun; pauses are the pauses it ended.
	begun       int
	paused      bool
	pausedAt    time.Time
	pausedAfter int
	pauses      []observedPause
}

// clock is the rig's fake clock.
func (r *pauseRig) clock() time.Time { return r.now }

// run runs steps in order.
func (r *pauseRig) run(steps []readStep) {
	for _, step := range steps {
		step(r)
	}
}

// readStep is one move of a row: a read begins or ends, or the clock moves.
type readStep func(r *pauseRig)

// readBegins begins the read name.
func readBegins(name string) readStep {
	return func(r *pauseRig) { r.reads[name] = r.latency.Begin() }
}

// readEnds ends the read name.
func readEnds(name string) readStep {
	return func(r *pauseRig) {
		r.reads[name].End()
		delete(r.reads, name)
	}
}

// timePasses moves the clock by d.
func timePasses(d time.Duration) readStep {
	return func(r *pauseRig) { r.now = r.now.Add(d) }
}

// timedStep is a step a row runs once the fill has been paused at.
type timedStep struct {
	at   time.Duration
	step readStep
}

// observedPause is one pause of the fill: how many batches had begun when it paused, and how
// long it lasted on the fake clock, until the next batch began.
type observedPause struct {
	after  int
	lasted time.Duration
}

// pauseRowLog is what a fill of batches batches logs when it pauses as pauses say: each pause's
// two lines before the batch it held, after the batches begun before it.
func pauseRowLog(pauses []observedPause, batches int) []string {
	var lines []string
	for begun := 0; begun <= batches; begun++ {
		for _, pause := range pauses {
			if pause.after == begun {
				lines = append(lines, pauseRowLines.Paused, pauseRowLines.Continues)
			}
		}
		if begun < batches {
			lines = append(lines, pauseRowBatch)
		}
	}
	return lines
}
