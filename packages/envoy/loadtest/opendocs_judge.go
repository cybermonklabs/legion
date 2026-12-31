package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	openDocsJudgeTextFile     = "judge.txt"
	openDocsJudgeMeasuresFile = "open-docs-judge.json"
)

const (
	openDocsJudgeMemoryNum, openDocsJudgeMemoryDen = 4, 5
	openDocsJudgeTargetNum, openDocsJudgeTargetDen = 19, 20
)

const (
	openDocsJudgeCountDrive = "drive"
	openDocsJudgeCountAll   = "all"
)

const (
	openDocsJudgePass      = "pass"
	openDocsJudgeFail      = "fail"
	openDocsJudgeNotJudged = "not_judged"
)

const (
	openDocsJudgeUnitCount = "count"
	openDocsJudgeUnitRatio = "ratio"
)

type openDocsJudgeMeasure struct {
	ID         string   `json:"id"`
	Value      *float64 `json:"value"`
	Unit       string   `json:"unit"`
	Limit      *float64 `json:"limit"`
	Comparison string   `json:"comparison"`
	State      string   `json:"state"`
}

type openDocsJudgeReport struct {
	Verdict string                 `json:"verdict"`
	Clauses []openDocsJudgeMeasure `json:"clauses"`
}

type openDocsJudgeClause struct {
	name     string
	reading  string
	fail     bool
	measures []openDocsJudgeMeasure
}

type openDocsJudgeDoc struct {
	at time.Time
	n  int
}

type openDocsJudgeReading struct {
	at        time.Time
	ws, limit *int64
	limitText string
}

type openDocsJudgeProcess struct {
	name, ended string
	last        *time.Time
	readings    []openDocsJudgeReading
}

type openDocsJudgeSeries struct {
	kind      string
	cadence   openDocsSeriesCadence
	target    int
	from, to  time.Time
	count     string
	drive     *openDocsSeriesDrive
	warmupEnd time.Time
	docs      []openDocsJudgeDoc
	processes []openDocsJudgeProcess
	markers   bool
}

func openDocsJudgeRun(args []string) error {
	return openDocsJudgeRunWith(args, os.Stdout)
}

func openDocsJudgeRunWith(args []string, stdout io.Writer) error {
	memory := fmt.Sprintf("%d%%", 100*openDocsJudgeMemoryNum/openDocsJudgeMemoryDen)
	reached := fmt.Sprintf("%d%%", 100*openDocsJudgeTargetNum/openDocsJudgeTargetDen)
	fs := newCommandFlagSet("open-docs-judge", "-series <series.json> [-target N] [-measured-from <t> -measured-to <t>] [-count drive|all] [-out <dir>]",
		`Judges one series.json, of a run (open-docs-series) or a day (open-docs-day), by eight clauses
in this order, printing "<clause>: <reading> — ok" or "<clause>: <reading> — FAIL" for each; a FAIL
names the process and the reading's time where it has them, and counts the process's other misses.
  1. cadence: a run's two cadences are `+openDocsRunCadence.String()+` each; a day keeps its own, and passes.
  2. processes: the series has a Dispatch process and none ended in a miss: in a run any end but
     running, in a day any but running and rollout.
  3. limits: each reading with a working set has a limit (a FAIL says "memory.max is <text>"
     where the limit was not a number).
  4. readings: none is missing inside a process's life; a series with no memory reading fails.
  5. memory: each reading with a working set and a limit is below `+memory+` of the limit.
  6. drive lines: with a drive, every socket has its access line (lines_missing is 0); without
     one, "not judged (no drive)", and ok.
  7. reached: with a drive, a reading at or before the drive's started + warmup_s is at or above
     `+reached+` of the target; without one, "not judged (no drive)", and ok.
  8. documents: the measured window holds each reading the documents cadence wants in it, and
     each is at or above `+reached+` of the target. A FAIL names the first absent time, then the
     first reading below, each with a count of the others; a window with no reading fails.
The count judged is the drive's own (-count drive, a run's default) or every document's (-count
all, a day's default and only count). The limits are whole-number fractions (`+memory+` is working
set x `+fmt.Sprint(openDocsJudgeMemoryDen)+` >= limit x `+fmt.Sprint(openDocsJudgeMemoryNum)+`), so a reading exactly at one is judged exactly, and a
printed share is cut to two decimals. A target below 1 fails reached and documents.

Then the peak lines: "peak documents: <n> at <t>"; for each process "<process>: peak <bytes> of
<limit> (<share>%) at <t>"; and for a day each pod's working set at the peak reading. Then
"verdict: pass" or "verdict: FAIL (<n> clauses)". It exits 0 when every clause passes; 1 when a
clause fails, the series cannot be read, or it refuses a flag's value (-target 0, say); 2 when the
flag package refuses a flag. It refuses a series of another schema or kind, an unparseable time, a
cadence of 0 s or less, a negative working set, a limit of 0 bytes or less, and -count drive on a
series with no drive.

-out holds judge.txt (the lines as printed) and open-docs-judge.json: verdict (pass or fail) and
clauses, each {id, value, unit, limit, comparison, state}, passing when value <comparison> limit;
unit is count or ratio (0.8 is 80%), state pass, fail or not_judged. The ids: open_docs.cadence
(== 0 in a run; a day's limit null), open_docs.processes.ended (== 0), open_docs.limits.missing
(== 0), open_docs.readings.missing (== 0), open_docs.memory.<process> (< `+fmt.Sprintf("%.1f", float64(openDocsJudgeMemoryNum)/openDocsJudgeMemoryDen)+`),
open_docs.drive.lines_missing (== 0), open_docs.reached (>= `+fmt.Sprintf("%.2f", float64(openDocsJudgeTargetNum)/openDocsJudgeTargetDen)+`), open_docs.documents.min_share
(>= `+fmt.Sprintf("%.2f", float64(openDocsJudgeTargetNum)/openDocsJudgeTargetDen)+`) and open_docs.documents.absent (== 0); a value is null where its clause has
nothing to read.`)
	seriesPath := fs.String("series", "", "the series.json to judge, of open-docs-series (a run) or open-docs-day (a day) (required)")
	target := fs.Int("target", 0, "the target of documents, 1 or more (default: the series' target)")
	fromText := fs.String("measured-from", "", "the measured window's start, RFC 3339, with -measured-to (default: the series' measured.from)")
	toText := fs.String("measured-to", "", "the measured window's end, RFC 3339, with -measured-from (default: the series' measured.to)")
	count := fs.String("count", "", "the documents count judged: drive (the drive's own) or all (every document); -count drive refuses a day "+
		"(default: drive when the series has a drive, else all)")
	outDir := fs.String("out", "", "directory to write judge.txt and open-docs-judge.json in; without it the judge writes no file")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *seriesPath == "":
		return fmt.Errorf("-series is required")
	case given["target"] && *target < 1:
		return fmt.Errorf("-target must be 1 or more, not %d", *target)
	case (*fromText == "") != (*toText == ""):
		return fmt.Errorf("-measured-from and -measured-to go together")
	case *count != "" && *count != openDocsJudgeCountDrive && *count != openDocsJudgeCountAll:
		return fmt.Errorf("-count must be drive or all, not %q", *count)
	}

	s, err := openDocsReadSeries(*seriesPath)
	if err != nil {
		return err
	}
	if given["target"] {
		s.Target = *target
	}
	if *fromText != "" {
		for _, f := range []struct{ name, text string }{{"-measured-from", *fromText}, {"-measured-to", *toText}} {
			if _, err := time.Parse(time.RFC3339Nano, f.text); err != nil {
				return fmt.Errorf("parse %s %q: %w", f.name, f.text, err)
			}
		}
		s.Measured = openDocsSeriesWindow{From: *fromText, To: *toText}
	}
	in, err := openDocsJudgeParse(s, *count)
	if err != nil {
		return fmt.Errorf("%s: %w", *seriesPath, err)
	}

	clauses := []openDocsJudgeClause{
		in.cadenceClause(), in.processesClause(), in.limitsClause(), in.readingsClause(),
		in.memoryClause(), in.driveLinesClause(), in.reachedClause(), in.documentsClause(),
	}
	var text bytes.Buffer
	var failed []string
	report := openDocsJudgeReport{Verdict: openDocsJudgePass, Clauses: []openDocsJudgeMeasure{}}
	for _, c := range clauses {
		word := "ok"
		if c.fail {
			word = "FAIL"
			failed = append(failed, c.name)
		}
		fmt.Fprintf(&text, "%s: %s — %s\n", c.name, c.reading, word)
		report.Clauses = append(report.Clauses, c.measures...)
	}
	for _, line := range in.peakLines() {
		text.WriteString(line + "\n")
	}
	if len(failed) == 0 {
		text.WriteString("verdict: pass\n")
	} else {
		report.Verdict = openDocsJudgeFail
		fmt.Fprintf(&text, "verdict: FAIL (%s)\n", openDocsJudgeN(len(failed), "clause", "clauses"))
	}
	if _, err := stdout.Write(text.Bytes()); err != nil {
		return err
	}
	if *outDir != "" {
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			return fmt.Errorf("create -out: %w", err)
		}
		if err := os.WriteFile(filepath.Join(*outDir, openDocsJudgeTextFile), text.Bytes(), 0o644); err != nil {
			return err
		}
		if err := openDocsWriteJSON(filepath.Join(*outDir, openDocsJudgeMeasuresFile), report); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d clauses failed: %s", len(failed), len(clauses), strings.Join(failed, ", "))
	}
	return nil
}

func openDocsJudgeParse(s openDocsSeries, count string) (openDocsJudgeSeries, error) {
	switch {
	case s.Schema != openDocsSeriesSchema:
		return openDocsJudgeSeries{}, fmt.Errorf("schema %d, want %d", s.Schema, openDocsSeriesSchema)
	case s.Kind != openDocsKindRun && s.Kind != openDocsKindDay:
		return openDocsJudgeSeries{}, fmt.Errorf("kind %q, want run or day", s.Kind)
	case s.CadenceS.Memory <= 0 || s.CadenceS.Documents <= 0:
		return openDocsJudgeSeries{}, fmt.Errorf("cadence_s %+v: each cadence must be 1 s or more", s.CadenceS)
	}
	if count == "" {
		count = openDocsJudgeCountAll
		if s.Drive != nil {
			count = openDocsJudgeCountDrive
		}
	}
	if count == openDocsJudgeCountDrive && s.Drive == nil {
		return openDocsJudgeSeries{}, fmt.Errorf("-count drive: the series has no drive, so no drive count (a day counts every document)")
	}
	in := openDocsJudgeSeries{kind: s.Kind, cadence: s.CadenceS, target: s.Target, count: count, drive: s.Drive}
	var err error
	if in.from, err = openDocsJudgeTime("measured.from", s.Measured.From); err != nil {
		return openDocsJudgeSeries{}, err
	}
	if in.to, err = openDocsJudgeTime("measured.to", s.Measured.To); err != nil {
		return openDocsJudgeSeries{}, err
	}
	if in.to.Before(in.from) {
		return openDocsJudgeSeries{}, fmt.Errorf("the measured window ends at %s, before its start %s", s.Measured.To, s.Measured.From)
	}
	if s.Drive != nil {
		started, err := openDocsJudgeTime("drive.started", s.Drive.Started)
		if err != nil {
			return openDocsJudgeSeries{}, err
		}
		in.warmupEnd = started.Add(time.Duration(s.Drive.WarmupS * float64(time.Second)))
		in.markers = s.Drive.Markers
	}
	for i, d := range s.Documents {
		at, err := openDocsJudgeTime(fmt.Sprintf("documents[%d].at", i), d.At)
		if err != nil {
			return openDocsJudgeSeries{}, err
		}
		n := d.All
		if count == openDocsJudgeCountDrive {
			if d.Drive == nil {
				return openDocsJudgeSeries{}, fmt.Errorf("documents[%d] at %s has no drive count", i, d.At)
			}
			n = *d.Drive
		}
		in.docs = append(in.docs, openDocsJudgeDoc{at: at, n: n})
	}
	slices.SortStableFunc(in.docs, func(a, b openDocsJudgeDoc) int { return a.at.Compare(b.at) })
	for i, p := range s.Processes {
		proc := openDocsJudgeProcess{name: p.Name, ended: p.Ended}
		if p.Last != "" {
			last, err := openDocsJudgeTime(fmt.Sprintf("processes[%d].last", i), p.Last)
			if err != nil {
				return openDocsJudgeSeries{}, err
			}
			proc.last = &last
		}
		for j, r := range p.Readings {
			at, err := openDocsJudgeTime(fmt.Sprintf("processes[%d].readings[%d].at", i, j), r.At)
			if err != nil {
				return openDocsJudgeSeries{}, err
			}
			switch {
			case r.WorkingSet != nil && *r.WorkingSet < 0:
				return openDocsJudgeSeries{}, fmt.Errorf("%s at %s: working set %d is below 0", p.Name, r.At, *r.WorkingSet)
			case r.Limit != nil && *r.Limit <= 0:
				return openDocsJudgeSeries{}, fmt.Errorf("%s at %s: a limit of %d bytes is no memory.max a process runs under", p.Name, r.At, *r.Limit)
			}
			proc.readings = append(proc.readings, openDocsJudgeReading{at: at, ws: r.WorkingSet, limit: r.Limit, limitText: r.LimitText})
		}
		slices.SortStableFunc(proc.readings, func(a, b openDocsJudgeReading) int { return a.at.Compare(b.at) })
		in.processes = append(in.processes, proc)
	}
	return in, nil
}

func openDocsJudgeTime(what, text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q: %w", what, text, err)
	}
	return t.UTC(), nil
}

func openDocsJudgeStamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func openDocsJudgePercent(n, of int64) string {
	bp := n * 10000 / of
	return fmt.Sprintf("%d.%02d%%", bp/100, bp%100)
}

func openDocsJudgeN(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func openDocsJudgeMore(first string, others int) string {
	if others == 0 {
		return first
	}
	return fmt.Sprintf("%s, and %d more of its readings", first, others)
}

func openDocsJudgeState(fail bool) string {
	if fail {
		return openDocsJudgeFail
	}
	return openDocsJudgePass
}

func openDocsJudgeCountMeasure(id string, n *int) openDocsJudgeMeasure {
	m := openDocsJudgeMeasure{ID: id, Unit: openDocsJudgeUnitCount, Limit: new(0.0), Comparison: "=="}
	if n != nil {
		m.Value = new(float64(*n))
	}
	return m
}

func openDocsJudgeRatioMeasure(id string, limit float64, comparison string) openDocsJudgeMeasure {
	return openDocsJudgeMeasure{ID: id, Unit: openDocsJudgeUnitRatio, Limit: new(limit), Comparison: comparison}
}

func openDocsJudgeClauseOf(name, reading string, fail bool, measures ...openDocsJudgeMeasure) openDocsJudgeClause {
	for i := range measures {
		measures[i].State = openDocsJudgeState(fail)
	}
	return openDocsJudgeClause{name: name, reading: reading, fail: fail, measures: measures}
}

func openDocsJudgeNoDrive(name string, m openDocsJudgeMeasure) openDocsJudgeClause {
	m.Value, m.State = nil, openDocsJudgeNotJudged
	return openDocsJudgeClause{name: name, reading: "not judged (no drive)", measures: []openDocsJudgeMeasure{m}}
}

func (in *openDocsJudgeSeries) reaches(n int) bool {
	return n*openDocsJudgeTargetDen >= in.target*openDocsJudgeTargetNum
}

func (in *openDocsJudgeSeries) need() int {
	return (in.target*openDocsJudgeTargetNum + openDocsJudgeTargetDen - 1) / openDocsJudgeTargetDen
}

func (in *openDocsJudgeSeries) ofTarget(n int) string {
	return fmt.Sprintf("%d of the target %d (%s)", n, in.target, openDocsJudgePercent(int64(n), int64(in.target)))
}

func (in *openDocsJudgeSeries) countName() string {
	return in.count + " documents"
}

func (in *openDocsJudgeSeries) cadenceClause() openDocsJudgeClause {
	c := in.cadence
	reading := fmt.Sprintf("memory %d s, documents %d s", c.Memory, c.Documents)
	runS := int(openDocsRunCadence / time.Second)
	off := 0
	for _, s := range []int{c.Memory, c.Documents} {
		if s != runS {
			off++
		}
	}
	m := openDocsJudgeCountMeasure("open_docs.cadence", &off)
	if in.kind != openDocsKindRun {
		m.Limit, m.Comparison = nil, ""
		return openDocsJudgeClauseOf("cadence", reading+", a day's own", false, m)
	}
	if off > 0 {
		return openDocsJudgeClauseOf("cadence", reading+fmt.Sprintf("; a run's must be %d s for both", runS), true, m)
	}
	return openDocsJudgeClauseOf("cadence", reading+", a run's", false, m)
}

func (in *openDocsJudgeSeries) processesClause() openDocsJudgeClause {
	if len(in.processes) == 0 {
		return openDocsJudgeClauseOf("processes", "no Dispatch process in the series", true, openDocsJudgeCountMeasure("open_docs.processes.ended", nil))
	}
	var missed []string
	ends := map[string]int{}
	for _, p := range in.processes {
		ends[p.ended]++
		if p.ended != openDocsEndedRunning && p.ended != openDocsEndedRollout {
			sample := "with no good sample"
			if p.last != nil {
				sample = "its last sample at " + openDocsJudgeStamp(*p.last)
			}
			missed = append(missed, fmt.Sprintf("%s ended %s, %s", p.name, p.ended, sample))
		}
	}
	n := len(missed)
	m := openDocsJudgeCountMeasure("open_docs.processes.ended", &n)
	if n > 0 {
		return openDocsJudgeClauseOf("processes", fmt.Sprintf("%s (%d of %s)", strings.Join(missed, "; "), n,
			openDocsJudgeN(len(in.processes), "Dispatch process", "Dispatch processes")), true, m)
	}
	var tally []string
	for _, end := range slices.Sorted(maps.Keys(ends)) {
		tally = append(tally, fmt.Sprintf("%d %s", ends[end], end))
	}
	return openDocsJudgeClauseOf("processes", fmt.Sprintf("%s: %s",
		openDocsJudgeN(len(in.processes), "Dispatch process", "Dispatch processes"), strings.Join(tally, ", ")), false, m)
}

func (in *openDocsJudgeSeries) limitsClause() openDocsJudgeClause {
	withWS, missing := 0, 0
	var named []string
	for _, p := range in.processes {
		var first *openDocsJudgeReading
		others := 0
		for i := range p.readings {
			r := &p.readings[i]
			if r.ws == nil {
				continue
			}
			withWS++
			if r.limit != nil {
				continue
			}
			missing++
			if first == nil {
				first = r
			} else {
				others++
			}
		}
		if first != nil {
			what := "limit missing"
			if first.limitText != "" {
				what += fmt.Sprintf(" (memory.max is %s)", first.limitText)
			}
			named = append(named, openDocsJudgeMore(fmt.Sprintf("%s at %s: %s", p.name, openDocsJudgeStamp(first.at), what), others))
		}
	}
	m := openDocsJudgeCountMeasure("open_docs.limits.missing", &missing)
	if missing > 0 {
		return openDocsJudgeClauseOf("limits", strings.Join(named, "; "), true, m)
	}
	return openDocsJudgeClauseOf("limits", fmt.Sprintf("each of the %d readings with a working set has a limit", withWS), false, m)
}

func (in *openDocsJudgeSeries) readingsClause() openDocsJudgeClause {
	cadence := time.Duration(in.cadence.Memory) * time.Second
	total := 0
	for _, p := range in.processes {
		total += len(p.readings)
	}
	if total == 0 {
		return openDocsJudgeClauseOf("readings", "no memory reading at all", true, openDocsJudgeCountMeasure("open_docs.readings.missing", nil))
	}
	missing := 0
	var named []string
	for _, p := range in.processes {
		if len(p.readings) == 0 {
			missing++
			named = append(named, p.name+": no memory reading")
			continue
		}
		n := 0
		var first time.Time
		var what string
		note := func(at time.Time, why string, k int) {
			if n == 0 {
				first, what = at, why
			}
			n += k
		}
		for i, r := range p.readings {
			if i > 0 {
				if gap := r.at.Sub(p.readings[i-1].at); gap > cadence {
					note(p.readings[i-1].at.Add(cadence), "no reading", int((gap-1)/cadence))
				}
			}
			if r.ws == nil {
				note(r.at, "no working set", 1)
			}
		}
		if n > 0 {
			missing += n
			named = append(named, openDocsJudgeMore(fmt.Sprintf("%s at %s: %s", p.name, openDocsJudgeStamp(first), what), n-1))
		}
	}
	m := openDocsJudgeCountMeasure("open_docs.readings.missing", &missing)
	if missing > 0 {
		return openDocsJudgeClauseOf("readings", strings.Join(named, "; "), true, m)
	}
	return openDocsJudgeClauseOf("readings", fmt.Sprintf("none missing in the %d readings of %s, each %d s", total,
		openDocsJudgeN(len(in.processes), "process", "processes"), in.cadence.Memory), false, m)
}

func (in *openDocsJudgeSeries) memoryClause() openDocsJudgeClause {
	share := func(r *openDocsJudgeReading) float64 { return float64(*r.ws) / float64(*r.limit) }
	var named []string
	var measures []openDocsJudgeMeasure
	var top *openDocsJudgeReading
	var topName string
	for _, p := range in.processes {
		m := openDocsJudgeRatioMeasure("open_docs.memory."+p.name, float64(openDocsJudgeMemoryNum)/openDocsJudgeMemoryDen, "<")
		var high, first *openDocsJudgeReading
		others := 0
		for i := range p.readings {
			r := &p.readings[i]
			if r.ws == nil || r.limit == nil {
				continue
			}
			if high == nil || share(r) > share(high) {
				high = r
			}
			if *r.ws*openDocsJudgeMemoryDen >= *r.limit*openDocsJudgeMemoryNum {
				if first == nil {
					first = r
				} else {
					others++
				}
			}
		}
		if high == nil {
			m.State = openDocsJudgeNotJudged
		} else {
			m.Value, m.State = new(share(high)), openDocsJudgeState(first != nil)
			if top == nil || share(high) > share(top) {
				top, topName = high, p.name
			}
		}
		if first != nil {
			named = append(named, openDocsJudgeMore(fmt.Sprintf("%s at %s: %d of %d bytes (%s)", p.name, openDocsJudgeStamp(first.at),
				*first.ws, *first.limit, openDocsJudgePercent(*first.ws, *first.limit)), others))
		}
		measures = append(measures, m)
	}
	clause := openDocsJudgeClause{name: "memory", measures: measures}
	switch {
	case len(named) > 0:
		clause.reading, clause.fail = strings.Join(named, "; "), true
	case top == nil:
		clause.reading = "not judged (no reading with both a working set and a limit)"
	default:
		clause.reading = fmt.Sprintf("each reading below 80%% of its limit; the highest %s at %s: %d of %d bytes (%s)", topName,
			openDocsJudgeStamp(top.at), *top.ws, *top.limit, openDocsJudgePercent(*top.ws, *top.limit))
	}
	return clause
}

func (in *openDocsJudgeSeries) driveLinesClause() openDocsJudgeClause {
	if in.drive == nil {
		return openDocsJudgeNoDrive("drive lines", openDocsJudgeCountMeasure("open_docs.drive.lines_missing", nil))
	}
	d := in.drive
	m := openDocsJudgeCountMeasure("open_docs.drive.lines_missing", &d.LinesMissing)
	if d.LinesMissing != 0 {
		return openDocsJudgeClauseOf("drive lines", fmt.Sprintf("lines missing: %d of the drive's %d sockets", d.LinesMissing, d.Sockets), true, m)
	}
	return openDocsJudgeClauseOf("drive lines", fmt.Sprintf("each of the drive's %d sockets has its access line", d.Sockets), false, m)
}

func (in *openDocsJudgeSeries) reachedClause() openDocsJudgeClause {
	m := openDocsJudgeRatioMeasure("open_docs.reached", float64(openDocsJudgeTargetNum)/openDocsJudgeTargetDen, ">=")
	if in.drive == nil {
		return openDocsJudgeNoDrive("reached", m)
	}
	if in.target < 1 {
		return openDocsJudgeClauseOf("reached", fmt.Sprintf("the target is %d, which no reading can be judged against", in.target), true, m)
	}
	end := openDocsJudgeStamp(in.warmupEnd)
	var high, first *openDocsJudgeDoc
	for i := range in.docs {
		d := &in.docs[i]
		if d.at.After(in.warmupEnd) {
			break
		}
		if high == nil || d.n > high.n {
			high = d
		}
		if first == nil && in.reaches(d.n) {
			first = d
		}
	}
	if high == nil {
		return openDocsJudgeClauseOf("reached", "no documents reading at or before the warm-up's end "+end, true, m)
	}
	m.Value = new(float64(high.n) / float64(in.target))
	if first == nil {
		return openDocsJudgeClauseOf("reached", fmt.Sprintf("%s: the highest %s at %s, below 95%% (%d) by the warm-up's end %s",
			in.countName(), in.ofTarget(high.n), openDocsJudgeStamp(high.at), in.need(), end), true, m)
	}
	return openDocsJudgeClauseOf("reached", fmt.Sprintf("%s: %s at %s, by the warm-up's end %s",
		in.countName(), in.ofTarget(first.n), openDocsJudgeStamp(first.at), end), false, m)
}

func (in *openDocsJudgeSeries) documentsClause() openDocsJudgeClause {
	m := openDocsJudgeRatioMeasure("open_docs.documents.min_share", float64(openDocsJudgeTargetNum)/openDocsJudgeTargetDen, ">=")
	a := openDocsJudgeCountMeasure("open_docs.documents.absent", nil)
	if in.target < 1 {
		return openDocsJudgeClauseOf("documents", fmt.Sprintf("the target is %d, which no reading can be judged against", in.target), true, m, a)
	}
	cadence := time.Duration(in.cadence.Documents) * time.Second
	window := fmt.Sprintf("from %s to %s", openDocsJudgeStamp(in.from), openDocsJudgeStamp(in.to))
	var low, first, last *openDocsJudgeDoc
	readings, below, absent := 0, 0, 0
	var firstAbsent time.Time
	note := func(at time.Time, n int) {
		if absent == 0 {
			firstAbsent = at
		}
		absent += n
	}
	for i := range in.docs {
		d := &in.docs[i]
		if d.at.Before(in.from) || d.at.After(in.to) {
			continue
		}
		if last == nil {
			if n := int(d.at.Sub(in.from) / cadence); n > 0 {
				note(d.at.Add(-time.Duration(n)*cadence), n)
			}
		} else if gap := d.at.Sub(last.at); gap > cadence {
			note(last.at.Add(cadence), int((gap-1)/cadence))
		}
		last = d
		readings++
		if low == nil || d.n < low.n {
			low = d
		}
		if !in.reaches(d.n) {
			below++
			if first == nil {
				first = d
			}
		}
	}
	if readings == 0 {
		return openDocsJudgeClauseOf("documents", "no documents reading in the measured window "+strings.TrimPrefix(window, "from "), true, m, a)
	}
	dayEnd := in.kind == openDocsKindDay && in.to.Equal(in.docs[len(in.docs)-1].at.Add(cadence))
	if n := int(in.to.Sub(last.at) / cadence); n > 0 && !dayEnd {
		note(last.at.Add(cadence), n)
	}
	m.Value = new(float64(low.n) / float64(in.target))
	m.State = openDocsJudgeState(below > 0)
	if in.markers {
		m.State = openDocsJudgeNotJudged
	}
	a.Value = new(float64(absent))
	a.State = openDocsJudgeState(absent > 0)
	of := openDocsJudgeN(readings, "reading", "readings") + " " + window
	var named []string
	if absent > 0 {
		reading := fmt.Sprintf("%s at %s: no reading", in.countName(), openDocsJudgeStamp(firstAbsent))
		if absent > 1 {
			reading += fmt.Sprintf(", and %d more of the %d readings the %d s cadence wants %s", absent-1, readings+absent, in.cadence.Documents, window)
		}
		named = append(named, reading)
	}
	if below > 0 {
		reading := fmt.Sprintf("%s: %s at %s, below 95%% (%d)", in.countName(), in.ofTarget(first.n), openDocsJudgeStamp(first.at), in.need())
		if below > 1 {
			reading += fmt.Sprintf(", and %d more of the %s", below-1, of)
		}
		if in.markers {
			reading += "; share reported only for a marker run"
		}
		named = append(named, reading)
	}
	if len(named) > 0 {
		return openDocsJudgeClause{name: "documents", reading: strings.Join(named, "; "), fail: absent > 0 || (below > 0 && !in.markers), measures: []openDocsJudgeMeasure{m, a}}
	}
	return openDocsJudgeClause{name: "documents", reading: fmt.Sprintf("%s: lowest %s at %s, of the %s",
		in.countName(), in.ofTarget(low.n), openDocsJudgeStamp(low.at), of), measures: []openDocsJudgeMeasure{m, a}}
}

func (in *openDocsJudgeSeries) peakLines() []string {
	var lines []string
	var peak *openDocsJudgeDoc
	for i := range in.docs {
		if d := &in.docs[i]; peak == nil || d.n > peak.n {
			peak = d
		}
	}
	if peak == nil {
		lines = append(lines, "peak documents: none (the series holds no documents reading)")
	} else {
		lines = append(lines, fmt.Sprintf("peak documents: %d at %s", peak.n, openDocsJudgeStamp(peak.at)))
	}
	for _, p := range in.processes {
		var high *openDocsJudgeReading
		for i := range p.readings {
			if r := &p.readings[i]; r.ws != nil && (high == nil || *r.ws > *high.ws) {
				high = r
			}
		}
		switch {
		case high == nil:
			lines = append(lines, p.name+": no working set read")
		case high.limit == nil && high.limitText != "":
			lines = append(lines, fmt.Sprintf("%s: peak %d of no limit (memory.max is %s) at %s", p.name, *high.ws, high.limitText, openDocsJudgeStamp(high.at)))
		case high.limit == nil:
			lines = append(lines, fmt.Sprintf("%s: peak %d of no limit at %s", p.name, *high.ws, openDocsJudgeStamp(high.at)))
		default:
			lines = append(lines, fmt.Sprintf("%s: peak %d of %d (%s) at %s", p.name, *high.ws, *high.limit,
				openDocsJudgePercent(*high.ws, *high.limit), openDocsJudgeStamp(high.at)))
		}
	}
	if in.kind != openDocsKindDay || peak == nil {
		return lines
	}
	cadence := time.Duration(in.cadence.Memory) * time.Second
	for _, p := range in.processes {
		for _, r := range p.readings {
			if r.ws != nil && !r.at.Before(peak.at) && r.at.Sub(peak.at) < cadence {
				lines = append(lines, fmt.Sprintf("%s: %d at the peak reading %s (its memory reading of %s)",
					p.name, *r.ws, openDocsJudgeStamp(peak.at), openDocsJudgeStamp(r.at)))
				break
			}
		}
	}
	return lines
}
