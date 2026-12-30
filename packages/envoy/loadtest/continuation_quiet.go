package main

import (
	"context"
	"fmt"
	"io"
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
}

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
			fmt.Fprintf(g.out, "%s: before %s: the database is quiet: %d reads in a row saw no other backend active, after %s and %d reads; the last active statements it saw: %s\n",
				g.command, phase, window, seconds(took), w.Reads, w.lastSeen())
			return at, nil
		}
		if w.Reads == 1 || !at.Before(said.Add(quietSayEvery)) {
			said = at
			fmt.Fprintf(g.out, "%s: before %s: waiting until %d reads in a row, %s apart, see no other backend of the database active: %s waited of the run's %s, %d quiet reads in a row; active now: %s\n",
				g.command, phase, window, quietEvery, seconds(g.waited+took), seconds(g.bound), quiet, quotedStatements(active))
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

func (g *quietGate) record(w quietWait, took time.Duration) {
	g.waits = append(g.waits, w)
	g.waited += took
}
