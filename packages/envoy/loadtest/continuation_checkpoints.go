package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// checkpointSpan is one checkpoint of the stack's PostgreSQL log, or of a poll of pg_control
// (pollCheckpoints): when it started, what started it (the reason its starting line names, or
// pg_control_checkpoint() for a polled one), and when it completed, zero where the log holds no
// completion.
type checkpointSpan struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

// String is the span as a group names it: its start and end times of day and its reason.
func (s checkpointSpan) String() string {
	end := "no completion logged"
	if !s.End.IsZero() {
		end = s.End.UTC().Format("15:04:05.000")
	}
	return fmt.Sprintf("%s to %s (%s)", s.Start.UTC().Format("15:04:05.000"), end, s.Reason)
}

// checkpointLine matches a checkpoint line of stack.sh's log_line_prefix '%m [%p] %a ': the
// millisecond time with its zone, then the message.
var checkpointLine = regexp.MustCompile(`^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} [A-Z]+) \[\d+\].*LOG:\s+checkpoint (starting|complete):\s*(.*)$`)

// parseCheckpoints reads the checkpoints of a PostgreSQL log, which logs them under log_checkpoints
// (on by default since PostgreSQL 15), in order: each starting line opens a
// span, which the next complete line closes. One checkpoint runs at a time, so a complete line
// closes the span open before it, and a complete line with none open (its start in an earlier
// log) is passed over.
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

// readCheckpoints reads the checkpoints of every *.log file of dir, the stack's log_directory,
// whose names (postgresql-%Y%m%d-%H%M.log) sort in time order, as one log.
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

// markCheckpoints names on each group of v every checkpoint of spans, read from where from says,
// that ran while the group's requests did: from the start of its first request (a line's time less
// its elapsed_ms) to the end of its last. A checkpoint with no logged completion runs to the end of
// the log. The checkpoints judge nothing: a group's p95 and p99 count every page, also one during a
// checkpoint.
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
			if !s.Start.After(w.to) && (s.End.IsZero() || !s.End.Before(w.from)) {
				v.Groups[i].Checkpoints = append(v.Groups[i].Checkpoints, s.String())
			}
		}
	}
}

// continuationCheckpointTimeStatement reads the start time of the newest completed checkpoint:
// pg_control takes a checkpoint's checkpoint_time, set when it starts, only once it completes.
const continuationCheckpointTimeStatement = `select checkpoint_time from pg_control_checkpoint()`

// continuationCheckpointTimeoutStatement reads checkpoint_timeout in seconds: the most time between
// the starts of two timed checkpoints, within a share of which (checkpoint_completion_target) a
// spread checkpoint aims to complete.
const continuationCheckpointTimeoutStatement = `select setting::bigint from pg_settings where name = 'checkpoint_timeout'`

// checkpointPollEvery is how often a checkpointPoll reads; checkpointSettleBound is how many of its
// settle periods it waits at most, once stopped, for the checkpoints to settle.
const (
	checkpointPollEvery   = 2 * time.Second
	checkpointSettleBound = 3
)

// checkpointPoll reads the checkpoints of a database whose PostgreSQL log is not on this machine
// (-checkpoint-poll): read answers continuationCheckpointTimeStatement, sleep waits until the next
// reading and answers false once its context ends, now is the clock, and settle is the database's
// checkpoint_timeout.
type checkpointPoll struct {
	read   func(context.Context) (time.Time, error)
	sleep  func(context.Context) bool
	now    func() time.Time
	settle time.Duration
}

// checkpointsPolled is what a checkpointPoll found: a span for each checkpoint, the settle period
// it waited for once stopped, and whether the checkpoints settled in it.
type checkpointsPolled struct {
	Spans   []checkpointSpan `json:"spans"`
	Settle  string           `json:"settle"`
	Settled bool             `json:"settled"`
}

// run reads at once and then after each sleep, and keeps a span for each checkpoint a reading found
// that the one before it had not: it starts at the checkpoint's checkpoint_time and ends at the
// reading that found it, since the checkpoint completed between that reading and the one before.
// Once stop is closed, it goes on reading until a checkpoint that started after the stop has
// completed, or until no checkpoint completed for settle since the stop or since the last one that
// did, so a checkpoint still running when the groups ended completes and is kept: the checkpoints
// settled. Past checkpointSettleBound settle periods since the stop, or once ctx ends, it ends with
// them unsettled. A reading that fails ends it with its error, unless ctx ended.
func (p checkpointPoll) run(ctx context.Context, stop <-chan struct{}) (checkpointsPolled, error) {
	polled := checkpointsPolled{Settle: p.settle.String()}
	last, err := p.read(ctx)
	if err != nil {
		return polled, fmt.Errorf("read pg_control_checkpoint(): %w", err)
	}
	var stopped, changed time.Time
	for {
		if stopped.IsZero() {
			select {
			case <-stop:
				stopped = p.now()
				changed = stopped
			default:
			}
		}
		if !stopped.IsZero() {
			at := p.now()
			if at.Sub(changed) >= p.settle {
				polled.Settled = true
				return polled, nil
			}
			if at.Sub(stopped) >= checkpointSettleBound*p.settle {
				return polled, nil
			}
		}
		if !p.sleep(ctx) {
			return polled, nil
		}
		started, err := p.read(ctx)
		switch {
		case ctx.Err() != nil:
			return polled, nil
		case err != nil:
			return polled, fmt.Errorf("read pg_control_checkpoint(): %w", err)
		case started.After(last):
			at := p.now()
			polled.Spans = append(polled.Spans, checkpointSpan{Start: started, End: at, Reason: "pg_control_checkpoint()"})
			last, changed = started, at
			if !stopped.IsZero() && !started.Before(stopped) {
				polled.Settled = true
				return polled, nil
			}
		}
	}
}

// startCheckpointPoll runs r.checkpoints until ctx ends or the function it answers stops it; that
// function waits for the checkpoints to settle (checkpointPoll.run), answers what the poll found,
// and may run more than once.
func (r *continuationCost) startCheckpointPoll(ctx context.Context) func() (checkpointsPolled, error) {
	stop := make(chan struct{})
	type result struct {
		polled checkpointsPolled
		err    error
	}
	done := make(chan result, 1)
	go func() {
		polled, err := r.checkpoints.run(ctx, stop)
		done <- result{polled, err}
	}()
	return sync.OnceValues(func() (checkpointsPolled, error) {
		close(stop)
		got := <-done
		return got.polled, got.err
	})
}
