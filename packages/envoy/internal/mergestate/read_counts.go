package mergestate

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

const (
	// readCountWindow is the least time between two read-count lines.
	readCountWindow = 10 * time.Minute
	// readCountTop is how many records the read-count line names, the most read first.
	readCountTop = 20
)

// readClass is what GitHub answered for one pull request in one query.
type readClass int

const (
	readMergeable   readClass = iota // MERGEABLE.
	readConflicting                  // CONFLICTING.
	readUnknown                      // GitHub is still computing the merge state.
	readClosed                       // The pull request is closed or merged.
	readUnanswered                   // The query failed, or GitHub answered nothing for this pull request.
	readClasses
)

var readClassNames = [readClasses]string{"mergeable", "conflicting", "unknown", "closed", "unanswered"}

// readTally counts the reads the reader sent GitHub, for each record and by what GitHub answered,
// so that an hour's reads can be split by record and by answer. Counting asks GitHub nothing.
// A line is logged only when a query goes to GitHub: an idle reader logs a window's counts late, at
// its next query, and a reader that stops first does not log them.
type readTally struct {
	since   time.Time
	queries int
	records map[PullRequest]*[readClasses]int
}

// add counts the reads of q when q went to GitHub, after it logs the counts so far when
// readCountWindow has passed since the window began. A query that was not sent neither logs a line
// nor opens a window.
func (c *readTally) add(log *slog.Logger, q *query) {
	if !q.read.Sent {
		return
	}
	c.report(log, q.began)
	c.queries++
	if c.records == nil {
		c.records = map[PullRequest]*[readClasses]int{}
	}
	for _, p := range q.pulls {
		if c.records[p] == nil {
			c.records[p] = new([readClasses]int)
		}
		c.records[p][answerClass(p, q)]++
	}
}

func answerClass(p PullRequest, q *query) readClass {
	answer, ok := q.read.Answers[p]
	switch {
	case q.result != answered || !ok || answer.Err != nil:
		return readUnanswered
	case answer.State != "OPEN":
		return readClosed
	case answer.Mergeable == Mergeable:
		return readMergeable
	case answer.Mergeable == Conflicting:
		return readConflicting
	}
	return readUnknown
}

// report logs the counts since the last line, and starts the next window, once readCountWindow has
// passed.
func (c *readTally) report(log *slog.Logger, now time.Time) {
	if c.since.IsZero() {
		c.since = now
	}
	if now.Sub(c.since) < readCountWindow {
		return
	}
	type counted struct {
		p       PullRequest
		reads   int
		classes *[readClasses]int
	}
	var totals [readClasses]int
	all := make([]counted, 0, len(c.records))
	reads := 0
	for p, classes := range c.records {
		n := 0
		for class, count := range classes {
			totals[class] += count
			n += count
		}
		reads += n
		all = append(all, counted{p, n, classes})
	}
	slices.SortFunc(all, func(a, b counted) int {
		return cmp.Or(cmp.Compare(b.reads, a.reads), cmp.Compare(Key(a.p), Key(b.p)))
	})
	top := make([]string, 0, min(len(all), readCountTop))
	for _, rec := range all[:min(len(all), readCountTop)] {
		var entry strings.Builder
		fmt.Fprintf(&entry, "%s/%s#%s reads=%d", rec.p.Owner, rec.p.Repo, rec.p.Number, rec.reads)
		for class, count := range rec.classes {
			if count > 0 {
				fmt.Fprintf(&entry, " %s=%d", readClassNames[class], count)
			}
		}
		top = append(top, entry.String())
	}
	attrs := []any{slog.Time("since", c.since), slog.Time("until", now), slog.Int("queries", c.queries),
		slog.Int("reads", reads), slog.Int("records", len(c.records))}
	for class, count := range totals {
		attrs = append(attrs, slog.Int(readClassNames[class], count))
	}
	log.Info("merge state read counts", append(attrs, slog.String("top", strings.Join(top, "; ")))...)
	*c = readTally{since: now}
}
