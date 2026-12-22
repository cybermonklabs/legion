package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// judgeReread judges one recreate of a bucket read again by the listener (proof P1): the recreated
// list's answers against before and after, and the other list's answers against its records, which
// nothing changed. The script stops the listener while it recreates and fills the bucket, so the
// read the listener begins once it runs again (its watcher's probe finds the recreate) reads the
// whole bucket; one that delivered less began before the fill was done, and the run is INVALID.
// With the relay's log (-holds), it also judges the relay's hold of that read (judgeHold).
func judgeReread(args []string) (verdict, error) {
	flags := flag.NewFlagSet("judge reread", flag.ContinueOnError)
	path := flags.String("log", "", "listener log")
	offset := flags.Int64("offset", 0, "log offset the phase began at")
	registry := flags.String("registry", "", "the cache's log name: session registry or interest registry")
	obsPath := flags.String("obs", "", "the recreated bucket's list polls")
	before := flags.String("before", "", "sets the copy held before the read")
	after := flags.String("after", "", "sets the recreated bucket holds")
	steadyPath := flags.String("steady-obs", "", "the other list's polls")
	steady := flags.String("steady-sets", "", "sets the other list holds throughout")
	settle := flags.Duration("settle", time.Second, "time after the completion line by which the sweep is done")
	holdsPath := flags.String("holds", "", "the relay's log (refillrig readhold)")
	holdsOffset := flags.Int64("holds-offset", 0, "the relay log's size when the phase began")
	phase := flags.String("phase", "", "the phase the relay was armed for: sessions, interests or identical")
	var v verdict
	if err := flags.Parse(args); err != nil {
		return v, err
	}
	given := 0
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "holds" || f.Name == "holds-offset" || f.Name == "phase" {
			given++
		}
	})
	if given != 0 && given != 3 {
		return v, errors.New("-holds, -holds-offset and -phase go together: give all three or none")
	}
	e, err := newExpectation(*before, *after)
	if err != nil {
		return v, err
	}
	lines, err := readLog(*path, *offset)
	if err != nil {
		return v, err
	}
	obs, err := readObservations(*obsPath)
	if err != nil {
		return v, err
	}
	var holds []holdEntry
	if given == 3 {
		all, err := readHolds(*holdsPath, *holdsOffset)
		if err != nil {
			return v, err
		}
		for _, h := range all {
			if h.Phase == *phase {
				holds = append(holds, h)
			}
		}
	}
	begin, ok := firstLine(lines, 0, installLine(*registry))
	if !ok {
		v.invalid = fmt.Sprintf("the log has no %q line after the recreate: the listener never read the new bucket", installText(*registry))
		return v, nil
	}
	end, ok := firstLine(lines, begin.at, warmUpLine(*registry, "completed"))
	if !ok {
		v.invalid = fmt.Sprintf("the log has no completed %q line after the recreate", *registry+" cache warm-up")
		return v, nil
	}
	if want := e.total(e.after); end.entries != want {
		v.invalid = fmt.Sprintf("the read delivered %d records and the recreated bucket holds %d: it began before the rig had filled the bucket", end.entries, want)
		return v, nil
	}
	if incomplete, ok := firstLine(lines, begin.at, warmUpLine(*registry, "timed out")); ok && incomplete.at <= end.at {
		v.invalid = "the read timed out before the read that completed: not the one uninterrupted read this scenario observes"
		return v, nil
	}
	afterSweep := judgeList(&v, *registry, obs, e, begin.at, end.at, end.at, *settle)
	inside, partial := 0, 0
	var firstEnd int64
	for _, o := range obs {
		if startedInsideRead(o, begin.at) && o.End <= end.at {
			if inside == 0 || o.End < firstEnd {
				firstEnd = o.End
			}
			inside++
			if e.partial(o) {
				partial++
			}
		}
	}
	if *steadyPath != "" {
		steadyObs, err := readObservations(*steadyPath)
		if err != nil {
			return v, err
		}
		sets, err := newExpectation(*steady, *steady)
		if err != nil {
			return v, err
		}
		steadyAfter := judgeList(&v, "the other list", steadyObs, sets, begin.at, end.at, end.at, 0)
		if len(v.problems) == 0 && steadyAfter == 0 {
			v.invalid = "no poll of the other list began after the read completed"
		}
		v.notes = append(v.notes, fmt.Sprintf("the other list held its %d records in all %d polls", sets.total(sets.after), len(steadyObs)))
	}
	if len(v.problems) == 0 && inside == 0 {
		v.invalid = fmt.Sprintf("no poll fell inside the %s read (%d polls in all)", ms(end.at-begin.at), len(obs))
	}
	if len(v.problems) == 0 && afterSweep == 0 {
		v.invalid = "no poll began after the completed read's settle window"
	}
	if line, ok := selfHealthInterference(lines); ok {
		v.invalid = fmt.Sprintf("self-health took part in the observation: %q", line.msg)
	}
	if given == 3 {
		if reason := interruptedRead(lines, *registry, begin, end); reason != "" && v.invalid == "" {
			v.invalid = reason
		}
		reason, limited, note := judgeHold(holds, end.at, inside > 0, firstEnd)
		if limited || v.invalid == "" {
			v.invalid = reason
		}
		if note != "" {
			v.notes = append(v.notes, note)
		}
	}
	found := "no line says the watcher found the recreate itself"
	if line, ok := firstLine(lines, 0, foundLine(*registry)); ok && line.at <= begin.at {
		found = fmt.Sprintf("the watcher's probe found the recreate %s before the read began", ms(begin.at-line.at))
	}
	v.notes = append([]string{fmt.Sprintf("%d of %d polls fell inside the %s read of %d records, %d of them with the new records partly delivered; every record of the old copy held until the read completed, exactly the bucket's after it; %s",
		inside, len(obs), ms(end.at-begin.at), end.entries, partial, found)}, v.notes...)
	return v, nil
}

// startedInsideRead reports whether o is a 200 that began at least 1 ms after the read's install
// line. The judge counts such an answer inside the read once it also ended by the completed line,
// and refillrig release ends the relay's hold on the first one, so the answer that ends the hold
// is one the judge counts.
func startedInsideRead(o observation, install int64) bool {
	return o.Status == http.StatusOK && o.Transport == "" && o.Start >= install+int64(time.Millisecond)
}

// interruptedRead names what the listener logged between the read's install line (begin) and its
// completed line (end) that makes the read other than one uninterrupted read of the bucket, a held
// one in particular: a lost NATS connection, a second watch of the bucket or a timed-out scan. It
// returns "" when it logged none of them. The bus's text lines are timed to the second
// (parseLogLine), so a line is inside the read by its place in the log, not by its time.
func interruptedRead(lines []logLine, registry string, begin, end logLine) string {
	for _, line := range lines {
		if line.offset <= begin.offset || line.offset >= end.offset {
			continue
		}
		switch {
		case strings.Contains(line.msg, "envoy nats disconnected"):
			return fmt.Sprintf("the listener lost its NATS connection during the read: %q", line.msg)
		case installLine(registry)(line):
			return "the listener installed a second watch of the bucket during the read"
		case warmUpLine(registry, "timed out")(line):
			return "a scan of the bucket timed out during the read"
		}
	}
	return ""
}

// judgeHold judges one phase's lines of the relay's log (holds) around a read that completed at
// completed: the relay held the read's own watch before the read's last message, saw no consumer of
// it made again, and ended the hold after an answer inside the read, the first of which ended at
// firstEnd (counted says whether one did), and before the read completed. It returns the first
// thing the run missed, "" when it missed nothing; limited when the hold ended at its limit, whose
// reason replaces any other; and, for a hold that an answer inside the read ended, a note that says
// how soon the release followed it.
func judgeHold(holds []holdEntry, completed int64, counted bool, firstEnd int64) (reason string, limited bool, note string) {
	var watches, again, held, released []holdEntry
	for _, h := range holds {
		switch h.Event {
		case holdCreate:
			if h.Time >= completed {
				continue
			}
			if h.Kind == createWatch {
				watches = append(watches, h)
			}
			if h.Again {
				again = append(again, h)
			}
		case holdHold:
			held = append(held, h)
		case holdRelease:
			switch h.Cause {
			case releaseLimit:
				return fmt.Sprintf("the relay's hold reached its limit after %s with %d frames held: no answer inside the read released it", msTenths(h.Held), h.Frames), true, ""
			case releaseArmed:
				return "the relay's hold ended only at the next phase's arming: no answer inside the read released it", false, ""
			}
			released = append(released, h)
		}
	}
	if len(watches) != 1 {
		return fmt.Sprintf("the relay saw %d watches of the recreated bucket made before the read completed, not one", len(watches)), false, ""
	}
	if len(again) > 0 {
		return fmt.Sprintf("the relay saw a consumer of the read's watch made again from stream sequence %d before the read completed", again[0].OptStartSeq), false, ""
	}
	if len(held) != 1 {
		return fmt.Sprintf("the relay logged %d holds of the read's watch, not one", len(held)), false, ""
	}
	watch, hold := watches[0], held[0]
	// nats.go numbers sids per connection, so a sid names the watch only with its connection.
	switch {
	case hold.Conn != watch.Conn || hold.Sid != watch.Sid:
		return fmt.Sprintf("the relay held sid %s on connection %d, not the read's watch, sid %s on connection %d", hold.Sid, hold.Conn, watch.Sid, watch.Conn), false, ""
	case hold.Pending == 0:
		return "the relay held the read's last message, so it never held the read under way", false, ""
	case len(released) != 1:
		return fmt.Sprintf("the relay logged %d releases of its hold, not one", len(released)), false, ""
	}
	if !counted {
		return "", false, ""
	}
	release := released[0]
	switch {
	case release.Time >= completed:
		return fmt.Sprintf("the relay released %s after the read completed: its hold did not keep the read under way", msTenths(release.Time-completed)), false, ""
	case release.Time <= firstEnd:
		return fmt.Sprintf("the relay released before any answer inside the read ended (%s before the first ended)", msTenths(firstEnd-release.Time)), false, ""
	}
	return "", false, fmt.Sprintf("the relay held the read's watch at stream sequence %d with %d records pending, and released it %s after the first answer inside the read ended or the hold began, whichever was later; it held %d frames for %s",
		hold.Seq, hold.Pending, msTenths(release.Time-max(firstEnd, hold.Time)), release.Frames, msTenths(release.Held))
}

func msTenths(d int64) string { return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond)) }
