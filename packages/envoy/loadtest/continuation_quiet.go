package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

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

func (w quietWait) lastSeen() string {
	if w.LastActiveAt == nil {
		return "none"
	}
	return quotedStatements(w.LastActive) + " at " + w.LastActiveAt.Format(time.RFC3339)
}

func (w quietWait) stillActive(quiet int) string {
	switch {
	case w.LastActiveAt == nil:
		return fmt.Sprintf("though no read saw a statement active: its %d quiet reads are short of the %d it waits for", quiet, w.Window)
	case quiet == 0:
		return "still active at its last read: " + quotedStatements(w.LastActive)
	}
	return fmt.Sprintf("its last %d reads quiet, short of the %d it waits for; the last active statements it saw: %s", quiet, w.Window, w.lastSeen())
}

func quotedStatements(statements []string) string {
	if len(statements) == 0 {
		return "none"
	}
	return "`" + strings.Join(statements, "`, `") + "`"
}

type quietGate struct {
	command string
	read    func(ctx context.Context) ([]string, error)
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) bool
	out     io.Writer
	bound   time.Duration
	waited  time.Duration
	waits   []quietWait

	busyReads int
}

func (g *quietGate) rule(window int) string {
	if g.busyReads == 0 {
		return fmt.Sprintf("%d reads in a row, %s apart, see no other backend of the database active", window, quietEvery)
	}
	return fmt.Sprintf("at most %d of the last %d reads, %s apart, see another backend of the database active, and none of the last %d",
		g.busyReads, window, quietEvery, quietLaterReads)
}

func (g *quietGate) held(window, busy int) string {
	if g.busyReads == 0 {
		return fmt.Sprintf("%d reads in a row saw no other backend active", window)
	}
	return fmt.Sprintf("%d of the last %d reads saw another backend active, and none of the last %d", busy, window, quietLaterReads)
}

func (g *quietGate) wait(ctx context.Context, phase string) (time.Time, error) {
	window := quietLaterReads
	if len(g.waits) == 0 {
		window = quietFirstReads
	}
	start := g.now()
	w := quietWait{Phase: phase, Window: window, Started: start.UTC()}
	var said time.Time
	var busy []int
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
			busy = append(busy, w.Reads)
			seen := at.UTC()
			w.LastActive, w.LastActiveAt = active, &seen
		} else {
			quiet++
		}
		busy = slices.DeleteFunc(busy, func(read int) bool { return read <= w.Reads-window })
		if w.Reads >= window && len(busy) <= g.busyReads && quiet >= min(window, quietLaterReads) {
			w.Quiet = true
			g.record(w, took)
			fmt.Fprintf(g.out, "%s: before %s: the database is quiet: %s, after %s and %d reads; the last active statements it saw: %s\n",
				g.command, phase, g.held(window, len(busy)), seconds(took), w.Reads, w.lastSeen())
			return at, nil
		}
		if w.Reads == 1 || !at.Before(said.Add(quietSayEvery)) {
			said = at
			fmt.Fprintf(g.out, "%s: before %s: waiting until %s: %s waited of the run's %s, %d quiet reads in a row, %d of the last %d busy; active now: %s\n",
				g.command, phase, g.rule(window), seconds(g.waited+took), seconds(g.bound), quiet, len(busy), window, quotedStatements(active))
		}
		if g.waited+took >= g.bound {
			g.record(w, took)
			return time.Time{}, fmt.Errorf("before %s the database Dispatch serves did not go quiet: the run's waits together reached -quiet-wait's %s, this one %d reads over %s, %s",
				phase, seconds(g.bound), w.Reads, seconds(took), g.fellShort(w, quiet, len(busy)))
		}
		if !g.sleep(ctx, quietEvery) {
			return time.Time{}, ctx.Err()
		}
	}
}

func (g *quietGate) fellShort(w quietWait, quiet, busy int) string {
	if g.busyReads == 0 {
		return w.stillActive(quiet)
	}
	return fmt.Sprintf("%d of its last %d reads saw a statement active, and the last %d none, where it waits until %s; the last active statements it saw: %s",
		busy, w.Window, quiet, g.rule(w.Window), w.lastSeen())
}

func (g *quietGate) record(w quietWait, took time.Duration) {
	g.waits = append(g.waits, w)
	g.waited += took
}
