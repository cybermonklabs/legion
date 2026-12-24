package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// checkpointSpan is a checkpoint a group may have run beside. One from the PostgreSQL log has Start
// and End, End zero where no completion was logged. A sampled one (PossibleOverlap) has no End,
// since a sample shows only that a completion fell between two reads: a checkpoint pg_control
// showed has Start and its completion's bounds; checkpoints it never showed have PossibleSince, and
// no CompletionBy where one may still have been running when the poll ended.
type checkpointSpan struct {
	Start           time.Time `json:"start,omitzero"`
	End             time.Time `json:"end,omitzero"`
	Reason          string    `json:"reason"`
	PossibleOverlap bool      `json:"possible_overlap,omitempty"`
	PossibleSince   time.Time `json:"possible_since,omitzero"`
	CompletionAfter time.Time `json:"completion_after,omitzero"`
	CompletionBy    time.Time `json:"completion_by,omitzero"`
}

func (s checkpointSpan) String() string {
	clock := func(at time.Time) string { return at.UTC().Format("15:04:05.000") }
	switch {
	case s.PossibleOverlap && !s.PossibleSince.IsZero():
		until := "the poll's end"
		if !s.CompletionBy.IsZero() {
			until = clock(s.CompletionBy)
		}
		return fmt.Sprintf("possible overlap: %s, from %s to %s", s.Reason, clock(s.PossibleSince), until)
	case s.PossibleOverlap:
		completion := "completion at or before " + clock(s.CompletionBy)
		if !s.CompletionAfter.IsZero() {
			completion = "completion between " + clock(s.CompletionAfter) + " and " + clock(s.CompletionBy)
		}
		return fmt.Sprintf("possible overlap: started %s, %s (%s)", clock(s.Start), completion, s.Reason)
	}
	end := "no completion logged"
	if !s.End.IsZero() {
		end = clock(s.End)
	}
	return fmt.Sprintf("%s to %s (%s)", clock(s.Start), end, s.Reason)
}

// stack.sh sets log_line_prefix to '%m [%p] %a '.
var checkpointLine = regexp.MustCompile(`^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} [A-Z]+) \[\d+\].*LOG:\s+checkpoint (starting|complete):\s*(.*)$`)

// PostgreSQL runs one checkpoint at a time, so a completion closes the preceding logged start.
func parseCheckpoints(r io.Reader) ([]checkpointSpan, error) {
	var spans []checkpointSpan
	open := false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		m := checkpointLine.FindStringSubmatch(scanner.Text())
		if m == nil {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.000 MST", m[1])
		if err != nil {
			return nil, fmt.Errorf("the checkpoint line at %q: %w", m[1], err)
		}
		switch m[2] {
		case "starting":
			spans = append(spans, checkpointSpan{Start: at, Reason: strings.TrimSpace(m[3])})
			open = true
		case "complete":
			if open {
				spans[len(spans)-1].End = at
				open = false
			}
		}
	}
	return spans, scanner.Err()
}

// The stack's log_filename, postgresql-%Y%m%d-%H%M.log, sorts in time order.
func readCheckpoints(dir string) ([]checkpointSpan, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("the PostgreSQL log directory %s holds no *.log file", dir)
	}
	slices.Sort(files)
	readers := make([]io.Reader, 0, len(files))
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		readers = append(readers, f)
	}
	return parseCheckpoints(io.MultiReader(readers...))
}

// pg_control exposes only the newest completed checkpoint, so sampled spans cannot prove overlap.
func (v *continuationVerdict) markCheckpoints(lines []accessLine, spans []checkpointSpan, from string) {
	v.CheckpointsFrom = from
	type window struct{ from, to time.Time }
	windows := map[string]window{}
	for _, l := range lines {
		form, ok := strings.CutPrefix(l.UserAgent, continuationAgent)
		if !ok {
			continue
		}
		from := l.At.Add(-time.Duration(l.ElapsedMs) * time.Millisecond)
		w, seen := windows[form]
		if !seen || from.Before(w.from) {
			w.from = from
		}
		if !seen || l.At.After(w.to) {
			w.to = l.At
		}
		windows[form] = w
	}
	for i := range v.Groups {
		w, ok := windows[v.Groups[i].Name]
		if !ok {
			continue
		}
		for _, s := range spans {
			start, end := s.Start, s.End
			if s.PossibleOverlap {
				if !s.PossibleSince.IsZero() {
					start = s.PossibleSince
				}
				end = s.CompletionBy
			}
			if !start.After(w.to) && (end.IsZero() || !end.Before(w.from)) {
				v.Groups[i].Checkpoints = append(v.Groups[i].Checkpoints, s.String())
			}
		}
	}
}

// pg_control takes a checkpoint's checkpoint_time, set when it starts, only once it completes.
const continuationCheckpointTimeStatement = `select checkpoint_time from pg_control_checkpoint()`

// to_jsonb answers NULL rather than an error where pg_stat_checkpointer has no num_done (before
// PostgreSQL 18), so readCheckpoint can name the version it needs.
const continuationCheckpointsDoneStatement = `select (to_jsonb(c)->>'num_done')::bigint from pg_catalog.pg_stat_checkpointer c`

// checkpoint_timeout schedules checkpoints; it does not bound how long a running checkpoint takes.
const continuationCheckpointTimeoutStatement = `select setting::bigint from pg_settings where name = 'checkpoint_timeout'`

const (
	checkpointPollEvery   = 2 * time.Second
	checkpointSettleBound = 3
)

// checkpointReadTimeout is generous beside checkpointPollEvery: a read it cancels fails a run of
// hours, so it marks a server that stopped answering, not one slow sample.
const checkpointReadTimeout = 30 * time.Second

// checkpointReading is one sample: the start of the newest completed checkpoint (pg_control) and
// how many checkpoints the checkpointer has completed (num_done).
type checkpointReading struct {
	Start time.Time
	Done  int64
}

type checkpointQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readCheckpoint reads pg_control, the count and pg_control again, and reads the count and
// pg_control again while the last two pg_control reads differ, so no checkpoint completed while the
// count was read and the sample's start and count belong to one moment. The checkpointer counts a
// completion only after it writes pg_control, so the count can still trail pg_control
// (checkpointPoll.run). In one statement the reads have no set order.
func readCheckpoint(ctx context.Context, conn checkpointQueryer) (checkpointReading, error) {
	readStart := func() (time.Time, error) {
		var start time.Time
		if err := conn.QueryRow(ctx, continuationCheckpointTimeStatement).Scan(&start); err != nil {
			return start, fmt.Errorf("read pg_control_checkpoint(): %w", err)
		}
		return start, nil
	}
	start, err := readStart()
	if err != nil {
		return checkpointReading{}, err
	}
	for {
		var done *int64
		if err := conn.QueryRow(ctx, continuationCheckpointsDoneStatement).Scan(&done); err != nil {
			return checkpointReading{}, fmt.Errorf("read pg_stat_checkpointer: %w", err)
		}
		if done == nil {
			return checkpointReading{}, errors.New("pg_stat_checkpointer has no num_done: -checkpoint-poll needs PostgreSQL 18 or later")
		}
		again, err := readStart()
		if err != nil {
			return checkpointReading{}, err
		}
		if again.Equal(start) {
			return checkpointReading{Start: start, Done: *done}, nil
		}
		start = again
	}
}

// checkpointPoll samples the checkpoints of a database whose PostgreSQL log is not on this machine
// (-checkpoint-poll). startCheckpointPoll calls now beside run, so now must be safe for that.
type checkpointPoll struct {
	read   func(context.Context) (checkpointReading, error)
	sleep  func(context.Context) bool
	now    func() time.Time
	settle time.Duration
}

type checkpointsPolled struct {
	Spans   []checkpointSpan `json:"spans"`
	Settle  string           `json:"settle"`
	Settled bool             `json:"settled"`
}

// checkpointPollStop's at and deadline are set before done closes, which publishes them to run.
type checkpointPollStop struct {
	since    time.Time
	done     chan struct{}
	at       time.Time
	deadline time.Time
}

// run samples at once and then after each sleep. Every sampled span is a possible overlap: a read's
// snapshot falls anywhere inside it, and pg_control holds only the newest completed checkpoint. A
// checkpoint pg_control never showed, replaced there between two samples or started in the same
// second as the one before it, still raises num_done. It started only once the checkpoint before it
// had completed, which can be minutes before the sample that counts it, since a spread checkpoint
// runs for most of checkpoint_timeout.
//
// The checkpointer counts a completion after it writes pg_control, so a count can trail pg_control
// by a sample, and a checkpoint first counted at a sample completed after the sample two before it.
// The newest checkpoint pg_control showed as of that sample therefore bounds when a missed
// checkpoint, or one still running, started; and it settles the poll once it started after stop.at,
// since one checkpoint runs at a time, so each one running when the groups ended completed before
// it. A time with no completion proves nothing. Unsettled at checkpointSettleBound
// checkpoint_timeout periods (stop.deadline, which also cancels a blocked read), or once ctx ends,
// the poll closes with a span for a checkpoint possibly still running. A read that fails ends it
// with its error, unless ctx ended.
func (p checkpointPoll) run(ctx context.Context, stop *checkpointPollStop) (checkpointsPolled, error) {
	ctx, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
			return
		case <-stop.done:
		}
		timer := time.NewTimer(time.Until(stop.deadline))
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			cancel()
		}
	}()
	defer func() { cancel(); <-watched }()

	polled := checkpointsPolled{Settle: p.settle.String()}
	end := func(since time.Time, err error) (checkpointsPolled, error) {
		if !polled.Settled {
			polled.Spans = append(polled.Spans, checkpointSpan{PossibleSince: since, PossibleOverlap: true, Reason: "a checkpoint possibly still running"})
		}
		return polled, err
	}
	read := func() (checkpointReading, time.Time, time.Time, error) {
		began := p.now()
		readCtx, cancelRead := context.WithTimeout(ctx, checkpointReadTimeout)
		defer cancelRead()
		got, err := p.read(readCtx)
		return got, began, p.now(), err
	}
	first, previous, observed, err := read()
	switch {
	case ctx.Err() != nil:
		return end(stop.since, nil)
	case err != nil:
		return end(stop.since, fmt.Errorf("-checkpoint-poll: %w", err))
	}
	polled.Spans = append(polled.Spans, checkpointSpan{Start: first.Start, CompletionBy: observed, PossibleOverlap: true, Reason: "pg_control_checkpoint()"})
	// shown[2] is the newest checkpoint pg_control showed as of the latest sample, shown[0] as of two
	// samples before; lower bounds when it completed.
	type shownCheckpoint struct{ start, lower time.Time }
	shown := [3]shownCheckpoint{}
	for i := range shown {
		shown[i] = shownCheckpoint{start: first.Start, lower: first.Start}
	}
	done, seen, missed := first.Done, int64(0), int64(0)
	finished := func() bool {
		select {
		case <-stop.done:
		default:
			return false
		}
		if shown[0].start.After(stop.at) {
			polled.Settled = true
			return true
		}
		return !p.now().Before(stop.at.Add(checkpointSettleBound * p.settle))
	}
	for {
		if finished() || !p.sleep(ctx) || finished() {
			return end(shown[0].lower, nil)
		}
		got, began, observed, err := read()
		switch {
		case ctx.Err() != nil:
			return end(shown[0].lower, nil)
		case err != nil:
			return end(shown[0].lower, fmt.Errorf("-checkpoint-poll: %w", err))
		case got.Done < done:
			return end(shown[0].lower, fmt.Errorf("-checkpoint-poll: pg_stat_checkpointer's num_done fell from %d to %d, so its statistics were reset during the run", done, got.Done))
		}
		shown[0], shown[1] = shown[1], shown[2]
		if got.Start.After(shown[2].start) {
			polled.Spans = append(polled.Spans, checkpointSpan{
				Start: got.Start, CompletionAfter: previous, CompletionBy: observed,
				PossibleOverlap: true, Reason: "pg_control_checkpoint()",
			})
			lower := got.Start
			if previous.After(lower) {
				lower = previous
			}
			shown[2] = shownCheckpoint{start: got.Start, lower: lower}
			seen++
		}
		if unseen := got.Done - first.Done - seen; unseen > missed {
			reason := "a completed checkpoint pg_control did not show"
			if unseen-missed > 1 {
				reason = fmt.Sprintf("%d completed checkpoints pg_control did not show", unseen-missed)
			}
			polled.Spans = append(polled.Spans, checkpointSpan{PossibleSince: shown[0].lower, CompletionBy: observed, PossibleOverlap: true, Reason: reason})
			missed = unseen
		}
		done, previous = got.Done, began
	}
}

// startCheckpointPoll runs r.checkpoints from now. gracefulStop records the stop and waits until the
// poll settles or reaches its deadline (run); cancelAndWait ends it at once. Each returns only after
// the poll's read has, so the caller may close the poll's connection after either, and each may run
// more than once.
func (r *continuationCost) startCheckpointPoll(ctx context.Context) (gracefulStop func() (checkpointsPolled, error), cancelAndWait func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := &checkpointPollStop{since: r.checkpoints.now(), done: make(chan struct{})}
	var polled checkpointsPolled
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		polled, err = r.checkpoints.run(ctx, stop)
	}()
	gracefulStop = sync.OnceValues(func() (checkpointsPolled, error) {
		stop.at = r.checkpoints.now()
		stop.deadline = time.Now().Add(checkpointSettleBound * r.checkpoints.settle)
		close(stop.done)
		<-done
		return polled, err
	})
	cancelAndWait = func() {
		cancel()
		<-done
	}
	return gracefulStop, cancelAndWait
}
