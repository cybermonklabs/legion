package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// quietWait is one wait of the quiet gate, as summary.json and report.md hold it: the timed phase
// it came before, how many quiet reads in a row it waited for, when it started, how long it took
// and over how many reads, whether the database went quiet, and the last statements it saw active
// (each one's first 80 characters, continuationActiveStatement) with when it read them.
type quietWait struct {
	Phase        string     `json:"phase"`
	Window       int        `json:"quiet_reads_needed"`
	Started      time.Time  `json:"started"`
	Seconds      float64    `json:"seconds"`
	Reads        int        `json:"reads"`
	Quiet        bool       `json:"quiet"`
	LastActive   []string   `json:"last_active,omitempty"`
	LastActiveAt *time.Time `json:"last_active_at,omitempty"`
}

// lastSeen names the last statements the wait saw active and when it read them, "none" where it
// saw none.
func (w quietWait) lastSeen() string {
	if w.LastActiveAt == nil {
		return "none"
	}
	return quotedStatements(w.LastActive) + " at " + w.LastActiveAt.Format(time.RFC3339)
}

// stillActive says what a wait that reached the bound with quiet reads in a row last saw: the
// statements its last read saw active, or, where its last reads were quiet but fewer than it waits
// for, the last it saw before them.
func (w quietWait) stillActive(quiet int) string {
	switch {
	case w.LastActiveAt == nil:
		return fmt.Sprintf("though no read saw a statement active: its %d quiet reads are short of the %d it waits for", quiet, w.Window)
	case quiet == 0:
		return "still active at its last read: " + quotedStatements(w.LastActive)
	}
	return fmt.Sprintf("its last %d reads quiet, short of the %d it waits for; the last active statements it saw: %s", quiet, w.Window, w.lastSeen())
}

// quotedStatements is statements, each in backquotes, "none" for none.
func quotedStatements(statements []string) string {
	if len(statements) == 0 {
		return "none"
	}
	return "`" + strings.Join(statements, "`, `") + "`"
}

// quietGate holds each timed phase of the cost run until the database Dispatch serves is quiet.
// After the reset, Dispatch's own loops can still be catching up on the seed, and a phase timed
// beside them measures them too, not a server at rest with the same data. seed-finish waits for
// the outbox and the block-index backfill alone, and the box-level gate (loadgen box-busy) reads
// the whole node's /proc/stat, which the Job's node shares with other pods, so the gate reads the
// database's own backends. read answers the statements active in them but the run's own
// (continuationDB.active); now and sleep are the clock it waits on; out takes its lines. bound is
// the most the run's waits take together (-quiet-wait), waited what they have taken so far, and
// waits each wait made.
type quietGate struct {
	read   func(ctx context.Context) ([]string, error)
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) bool
	out    io.Writer
	bound  time.Duration
	waited time.Duration
	waits  []quietWait
}

// wait waits before phase until quietFirstReads reads in a row, quietEvery apart, see no backend
// of the database active but the run's own, for the run's first wait, or quietLaterReads for each
// later one; a read that sees one starts the count again. It answers when it found the database
// quiet, and records the wait in waits, quiet or not. Once the run's waits together reach bound
// with the database not yet quiet, it ends with an error that is no verdict (a harness failure)
// and names the phase, the bound and the statements it last saw active, so no phase is timed on a
// busy database. It says that it waits at its first read and at most once each quietSayEvery
// after, and says so once more when the database is quiet.
func (g *quietGate) wait(ctx context.Context, phase string) (time.Time, error) {
	window := quietLaterReads
	if len(g.waits) == 0 {
		window = quietFirstReads
	}
	start := g.now()
	w := quietWait{Phase: phase, Window: window, Started: start.UTC()}
	var said time.Time
	for quiet := 0; ; {
		active, err := g.read(ctx)
		if err != nil {
			return time.Time{}, fmt.Errorf("before %s: %w", phase, err)
		}
		at := g.now()
		took := at.Sub(start)
		w.Reads++
		w.Seconds = took.Round(100 * time.Millisecond).Seconds()
		if len(active) > 0 {
			quiet = 0
			seen := at.UTC()
			w.LastActive, w.LastActiveAt = active, &seen
		} else {
			quiet++
		}
		if quiet == window {
			w.Quiet = true
			g.record(w, took)
			fmt.Fprintf(g.out, "continuation-cost: before %s: the database is quiet: %d reads in a row saw no other backend active, after %s and %d reads; the last active statements it saw: %s\n",
				phase, window, seconds(took), w.Reads, w.lastSeen())
			return at, nil
		}
		if w.Reads == 1 || !at.Before(said.Add(quietSayEvery)) {
			said = at
			fmt.Fprintf(g.out, "continuation-cost: before %s: waiting until %d reads in a row, %s apart, see no other backend of the database active: %s waited of the run's %s, %d quiet reads in a row; active now: %s\n",
				phase, window, quietEvery, seconds(g.waited+took), seconds(g.bound), quiet, quotedStatements(active))
		}
		if g.waited+took >= g.bound {
			g.record(w, took)
			return time.Time{}, fmt.Errorf("before %s the database Dispatch serves did not go quiet: the run's waits together reached -quiet-wait's %s, this one %d reads over %s, %s",
				phase, seconds(g.bound), w.Reads, seconds(took), w.stillActive(quiet))
		}
		if !g.sleep(ctx, quietEvery) {
			return time.Time{}, ctx.Err()
		}
	}
}

// record keeps w and adds the time it took to what the run's waits have taken.
func (g *quietGate) record(w quietWait, took time.Duration) {
	g.waits = append(g.waits, w)
	g.waited += took
}
