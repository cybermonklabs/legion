package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// checkpointSpan is one checkpoint of the stack's PostgreSQL log: when it started, what started it
// (the reason its starting line names), and when it completed, zero where the log holds no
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

// markCheckpoints names on each group of v every checkpoint that ran while the group's requests
// did: from the start of its first request (a line's time less its elapsed_ms) to the end of its
// last. A checkpoint with no logged completion runs to the end of the log. The checkpoints judge
// nothing: a group's p95 and p99 count every page, also one during a checkpoint.
func (v *continuationVerdict) markCheckpoints(lines []accessLine, spans []checkpointSpan) {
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
