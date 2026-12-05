package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// loadgen search-lag: how long each write of a searchable item waited, from its commit, for the
// search table's worker to take it, read from the search stamps a Dispatch booted with
// DISPATCH_SEARCH_STAMPS=on logs (store.SearchStampCommittedLine, store.SearchStampTakenLine;
// README.md, The search lag). A write is one item one committed event names: the stamp the process
// that committed it logged, joined to the worker's stamp of the same item and event.

// searchStampMarker is what every search stamp line carries, before the line is split.
const searchStampMarker = `msg="dispatch: search stamp `

// searchStampKey is one write as both of its stamps name it: the item's kind and id, and the
// event (store.SearchStampEvent) or `keyword` mark (store.SearchStampMark) that named it, by id.
type searchStampKey struct {
	kind, id, source, sourceID string
}

// searchStamps is what a run's logs hold: for each write, the moment its commit returned and the
// moment the worker's batch that took it committed, the earliest where a write was stamped twice.
type searchStamps struct {
	committed, taken map[searchStampKey]time.Time
	// last is the latest moment any stamp names: the drain's end where no flag names one.
	last time.Time
}

// readSearchStamps reads every search stamp line of the log files at paths.
func readSearchStamps(paths []string) (searchStamps, error) {
	stamps := searchStamps{committed: map[searchStampKey]time.Time{}, taken: map[searchStampKey]time.Time{}}
	err := readServerLog(paths, searchStampMarker, func(fields map[string]string) error {
		var into map[searchStampKey]time.Time
		switch fields["msg"] {
		case store.SearchStampCommittedLine:
			into = stamps.committed
		case store.SearchStampTakenLine:
			into = stamps.taken
		default:
			return nil
		}
		key := searchStampKey{kind: fields["kind"], id: fields["id"]}
		for _, source := range []string{store.SearchStampEvent, store.SearchStampMark} {
			if id, ok := fields[source]; ok {
				key.source, key.sourceID = source, id
			}
		}
		if key.kind == "" || key.id == "" || key.source == "" {
			return fmt.Errorf("a search stamp names no kind, id, event or mark: %v", fields)
		}
		at, err := time.Parse(time.RFC3339Nano, fields["at"])
		if err != nil {
			return fmt.Errorf("a search stamp's at: %w", err)
		}
		if earlier, seen := into[key]; !seen || at.Before(earlier) {
			into[key] = at
		}
		if at.After(stamps.last) {
			stamps.last = at
		}
		return nil
	})
	return stamps, err
}

// searchLag is what search-lag prints of one run.
type searchLag struct {
	runEnd, drainEnd time.Time
	// writes is the writes a committed stamp names; missedByRunEnd and missedByDrainEnd those of
	// them with no taken stamp at or before the run's end and the drain's end.
	writes, missedByRunEnd, missedByDrainEnd int
	// lagMS is, sorted, the taken stamp less the committed one of each write taken by the drain's
	// end, in milliseconds.
	lagMS []float64
	// marksTaken is the `keyword` marks the worker took, which no committed stamp names (a mark's
	// write logs none), and takenAlone the event stamps of the worker that no committed stamp of
	// the logs read names: a process whose log was not read, or a write that published no event.
	marksTaken, takenAlone int
}

// measureSearchLag joins stamps' committed and taken stamps, counting a write whose taken stamp is
// missing, or later than the run's end or the drain's end, as a miss at that end.
func measureSearchLag(stamps searchStamps, runEnd, drainEnd time.Time) searchLag {
	lag := searchLag{runEnd: runEnd, drainEnd: drainEnd, writes: len(stamps.committed)}
	for key, committed := range stamps.committed {
		taken, ok := stamps.taken[key]
		if !ok || taken.After(runEnd) {
			lag.missedByRunEnd++
		}
		if !ok || taken.After(drainEnd) {
			lag.missedByDrainEnd++
			continue
		}
		lag.lagMS = append(lag.lagMS, float64(taken.Sub(committed))/float64(time.Millisecond))
	}
	slices.Sort(lag.lagMS)
	for key := range stamps.taken {
		if key.source == store.SearchStampMark {
			lag.marksTaken++
		} else if _, committed := stamps.committed[key]; !committed {
			lag.takenAlone++
		}
	}
	return lag
}

// print writes the lag as search-lag prints it.
func (lag searchLag) print(w io.Writer) {
	fmt.Fprintf(w, "writes: %d\n", lag.writes)
	fmt.Fprintf(w, "missed by the run's end (%s): %d\n", lag.runEnd.UTC().Format(time.RFC3339Nano), lag.missedByRunEnd)
	fmt.Fprintf(w, "missed by the drain's end (%s): %d\n", lag.drainEnd.UTC().Format(time.RFC3339Nano), lag.missedByDrainEnd)
	fmt.Fprintf(w, "lag from commit to taken, ms, over the %d writes taken: p50 %s, p95 %s, p99 %s\n",
		len(lag.lagMS), percentileMS(lag.lagMS, 50), percentileMS(lag.lagMS, 95), percentileMS(lag.lagMS, 99))
	fmt.Fprintf(w, "taken with no committed stamp: %d keyword marks (a mark's write logs none), %d events\n", lag.marksTaken, lag.takenAlone)
}

func runSearchLag(args []string) error {
	fs := flag.NewFlagSet("search-lag", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen search-lag -run-end T [-drain-end T] <log file>...")
		fs.PrintDefaults()
	}
	runEndFlag := fs.String("run-end", "", "the end of the run's window, RFC 3339, as its summary.json's window_end gives it (required)")
	drainEndFlag := fs.String("drain-end", "", "the end of the run's drain, RFC 3339 (default: the latest stamp of either kind)")
	_ = fs.Parse(args)
	if fs.NArg() == 0 || *runEndFlag == "" {
		fs.Usage()
		return fmt.Errorf("name the run's end (-run-end) and the log files of the run's Dispatch processes")
	}
	runEnd, err := endFlag("-run-end", *runEndFlag, time.Time{})
	if err != nil {
		return err
	}
	stamps, err := readSearchStamps(fs.Args())
	if err != nil {
		return err
	}
	if len(stamps.committed) == 0 {
		return fmt.Errorf("the logs hold no %q line: was each process booted with DISPATCH_SEARCH_STAMPS=on?", store.SearchStampCommittedLine)
	}
	// The drain ends with the logs where no flag names its end, and never before the run does.
	drainEnd, err := endFlag("-drain-end", *drainEndFlag, stamps.last)
	if err != nil {
		return err
	}
	switch {
	case *drainEndFlag != "" && drainEnd.Before(runEnd):
		return fmt.Errorf("-drain-end %s is before -run-end %s", *drainEndFlag, *runEndFlag)
	case drainEnd.Before(runEnd):
		drainEnd = runEnd
	}
	measureSearchLag(stamps, runEnd, drainEnd).print(os.Stdout)
	return nil
}

// endFlag is the moment value, an RFC 3339 time, gives the flag named name, or def for no value.
func endFlag(name, value string, def time.Time) (time.Time, error) {
	if value == "" {
		return def, nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", name, err)
	}
	return at, nil
}
