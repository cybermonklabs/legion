package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	finalLogPrefix = "final-metrics-"
	finalLogSuffix = ".log"
)

const compactionSweepMessage = "dispatch: document compaction sweep"

var (
	compactionSweepCounts   = []string{"candidates", "compacted", "rows_deleted", "left_to_queue", "left_to_owner", "forgotten"}
	compactionSweepMsgField = "msg=" + strconv.Quote(compactionSweepMessage)
)

type compactionSweepPass struct {
	At          time.Time `json:"at"`
	Candidates  int64     `json:"candidates"`
	Compacted   int64     `json:"compacted"`
	RowsDeleted int64     `json:"rows_deleted"`
	LeftToQueue int64     `json:"left_to_queue"`
	// LeftToOwner counts the documents that another server process owns. It is 0 for a server built
	// before documents had owners, whose line lacks the count.
	LeftToOwner int64  `json:"left_to_owner"`
	Forgotten   int64  `json:"forgotten"`
	Error       string `json:"error,omitempty"`
}

type compactionSweepReading struct {
	Passes     []compactionSweepPass `json:"passes"`
	Unmeasured string                `json:"unmeasured,omitempty"`
}

// stepPodLogs is what the Dispatch pods' logs of a step say of its window.
type stepPodLogs struct {
	requests  *requestLines
	sweep     *compactionSweepReading
	recounts  *upkeepRecountReading
	batches   []outboxSentBatch
	dbMs      *dbMsReading
	treeFill  *treeFillReading
	noAddress *noAddressReading
	sessions  *sendingSessionsReading
}

type dbMsReading struct {
	Route     int64 `json:"route"`
	All       int64 `json:"all"`
	Lines     int64 `json:"lines"`
	Unstamped int64 `json:"unstamped"`
}

var issueListV1Method, issueListV1Pattern, _ = strings.Cut(issueListV1Route, " ")

func (r *dbMsReading) add(line requestLine, fields []lineField) {
	r.Lines++
	i := slices.IndexFunc(fields, func(f lineField) bool { return f.Key == "db_ms" })
	if i < 0 {
		r.Unstamped++
		return
	}
	ms, err := strconv.ParseInt(fields[i].Value, 10, 64)
	if err != nil {
		r.Unstamped++
		return
	}
	r.All += ms
	if line.Method == issueListV1Method && line.Route == issueListV1Pattern {
		r.Route += ms
	}
}

func readStepPodLogs(step string, window reportWindow, driverAgent string) (stepPodLogs, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return stepPodLogs{}, err
	}
	rl := &requestLines{byFamily: map[routeFamily][]int64{}, calls: callTallies{}, window: window, agent: driverAgent}
	if len(logs) == 0 {
		rl.unread = "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"
		return stepPodLogs{requests: rl, sweep: &compactionSweepReading{Unmeasured: rl.unread}, recounts: &upkeepRecountReading{Unmeasured: rl.unread},
			treeFill: &treeFillReading{WindowStart: window.From, WindowEnd: window.To, Unmeasured: rl.unread}, noAddress: &noAddressReading{Unmeasured: rl.unread},
			sessions: &sendingSessionsReading{Unmeasured: rl.unread}}, nil
	}
	var sweepUnread, recountUnread string
	for _, path := range logs {
		f, err := openStepLog(path)
		if err != nil {
			return stepPodLogs{}, fmt.Errorf("the Dispatch pods' logs: %w", err)
		}
		rl.pod = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), finalLogPrefix), finalLogSuffix)
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return stepPodLogs{}, fmt.Errorf("%s: %w", path, err)
		}
		if sweepUnread == "" && rl.sweepUnread != "" {
			sweepUnread = filepath.Base(path) + "'s " + rl.sweepUnread
		}
		if recountUnread == "" && rl.recountUnread != "" {
			recountUnread = filepath.Base(path) + "'s " + rl.recountUnread
		}
	}
	sessions := rl.sessions.reading(window)
	if !rl.held {
		rl.unread = noRequestLine(logs, window)
		rl.noAddress.Unmeasured, sessions.Unmeasured = rl.unread, rl.unread
	}
	read := stepPodLogs{requests: rl, sweep: &compactionSweepReading{Unmeasured: sweepUnread}, recounts: &upkeepRecountReading{Unmeasured: recountUnread},
		batches: rl.sentBatches, dbMs: &rl.dbMs, treeFill: &treeFillReading{Lines: rl.treeFill, WindowStart: window.From, WindowEnd: window.To}, noAddress: &rl.noAddress, sessions: sessions}
	slices.SortStableFunc(read.treeFill.Lines, func(a, b treeFillLine) int { return a.At.Compare(b.At) })
	if recountUnread == "" {
		read.recounts = rl.upkeepRecountsIn(window)
	}
	if sweepUnread != "" {
		return read, nil
	}
	read.sweep.Passes = []compactionSweepPass{}
	for _, p := range rl.sweeps {
		if !p.At.Before(window.From) && !p.At.After(window.To) {
			read.sweep.Passes = append(read.sweep.Passes, p)
		}
	}
	slices.SortStableFunc(read.sweep.Passes, func(a, b compactionSweepPass) int { return a.At.Compare(b.At) })
	return read, nil
}

func compactionSweepPassOf(fields []lineField) (compactionSweepPass, bool, error) {
	var pass compactionSweepPass
	if !slices.Contains(fields, lineField{Key: "msg", Value: compactionSweepMessage}) {
		return pass, false, nil
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	at, err := time.Parse(time.RFC3339Nano, values["time"])
	if err != nil {
		return pass, true, fmt.Errorf("it has no time: %w", err)
	}
	pass.At = at
	if pass.Error = values["error"]; pass.Error != "" {
		return pass, true, nil
	}
	into := map[string]*int64{"candidates": &pass.Candidates, "compacted": &pass.Compacted, "rows_deleted": &pass.RowsDeleted,
		"left_to_queue": &pass.LeftToQueue, "left_to_owner": &pass.LeftToOwner, "forgotten": &pass.Forgotten}
	if _, logged := values["left_to_owner"]; !logged {
		values["left_to_owner"] = "0"
	}
	for _, key := range compactionSweepCounts {
		if *into[key], err = strconv.ParseInt(values[key], 10, 64); err != nil {
			return pass, true, fmt.Errorf("it has no whole %s: %w", key, err)
		}
	}
	return pass, true, nil
}

const (
	treeFillBeganMessage    = "dispatch: display tree fill began"
	treeFillProgressMessage = "dispatch: display tree fill progress"
	treeFillPassMessage     = "dispatch: display tree fill"
	treeFillWaitFile        = "tree-fill-wait.json"
)

type treeFillLine struct {
	At            time.Time `json:"at"`
	Kind          string    `json:"kind"`
	Version       int64     `json:"version"`
	Rows          int64     `json:"rows,omitempty"`
	RowsLeft      *int64    `json:"rows_left,omitempty"`
	Seconds       float64   `json:"seconds,omitempty"`
	RowsPerSecond float64   `json:"rows_per_second,omitempty"`
	Finished      bool      `json:"finished,omitempty"`
	Error         string    `json:"error,omitempty"`
}

type treeFillWait struct {
	BoundSeconds  int64  `json:"bound_seconds"`
	WaitedSeconds int64  `json:"waited_seconds"`
	Ended         string `json:"ended"`
	RowsLeft      *int64 `json:"rows_left,omitempty"`
}

type treeFillReading struct {
	Lines       []treeFillLine `json:"lines,omitempty"`
	WindowStart time.Time      `json:"window_start"`
	WindowEnd   time.Time      `json:"window_end"`
	Wait        *treeFillWait  `json:"wait,omitempty"`
	Unmeasured  string         `json:"unmeasured,omitempty"`
}

func treeFillLineOf(fields []lineField) (treeFillLine, bool) {
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	var line treeFillLine
	switch values["msg"] {
	case treeFillBeganMessage:
		line.Kind = "began"
	case treeFillProgressMessage:
		line.Kind = "progress"
	case treeFillPassMessage:
		line.Kind = "pass"
	default:
		return line, false
	}
	at, err := time.Parse(time.RFC3339Nano, values["time"])
	if err != nil {
		return line, false
	}
	line.At, line.Error = at, values["error"]
	line.Version, _ = strconv.ParseInt(values["version"], 10, 64)
	line.Rows, _ = strconv.ParseInt(values["rows"], 10, 64)
	if left, err := strconv.ParseInt(values["rows_left"], 10, 64); err == nil {
		line.RowsLeft = &left
	}
	line.Seconds, _ = strconv.ParseFloat(values["seconds"], 64)
	line.RowsPerSecond, _ = strconv.ParseFloat(values["rows_per_second"], 64)
	line.Finished = values["finished"] == "true"
	return line, true
}

const (
	measureTreeFillLeftAtStart = "text_tree_fill.rows_left_at_start"
	measureTextTreesAtStart    = "text_trees.rows_at_window_start"
	measureTextTreesAtEnd      = "text_trees.rows_at_window_end"
)

func treeFillMeasures(r *treeFillReading, bg reportBackground) []measure {
	return []measure{
		treeFillLeftMeasure(r, bg.Start),
		textTreesEdgeMeasure(measureTextTreesAtStart, "start", backgroundStartFile, bg.Start),
		textTreesEdgeMeasure(measureTextTreesAtEnd, "end", backgroundEndFile, bg.End),
	}
}

func treeFillLeftMeasure(r *treeFillReading, start *backgroundFile) measure {
	id := measureTreeFillLeftAtStart
	if r == nil {
		return unmeasuredReport(id, unitCount, judgeInputFile+" holds no tree_fill: the loadgen judge-input that wrote it read no Dispatch pod log")
	}
	wait := treeFillWaitText(r.Wait)
	if r.Unmeasured != "" {
		return unmeasuredReport(id, unitCount, r.Unmeasured+wait)
	}
	var began, last, finished, finishedLater *treeFillLine
	for i := range r.Lines {
		l := &r.Lines[i]
		if l.At.After(r.WindowStart) {
			if finishedLater == nil && l.Kind == "pass" && l.Finished {
				finishedLater = l
			}
			continue
		}
		switch {
		case l.Kind == "began":
			began, finished = l, nil
		case l.Kind == "pass" && l.Finished:
			finished = l
		}
		if l.RowsLeft != nil {
			last = l
		}
	}
	var parts []string
	if began != nil {
		left := "its rows left not counted"
		if began.RowsLeft != nil {
			left = fmt.Sprintf("with %d rows left", *began.RowsLeft)
		}
		parts = append(parts, fmt.Sprintf("the display tree fill of version %d began %s %s", began.Version, treeFillAt(began.At), left))
	}
	var left float64
	switch {
	case finished != nil:
		parts = append(parts, "finished "+treeFillAt(finished.At)+": "+treeFillRate(finished.Rows, finished.Seconds, float64(finished.Rows)/finished.Seconds))
	case last != nil:
		left = float64(*last.RowsLeft)
		if last.Kind == "progress" {
			parts = append(parts, fmt.Sprintf("at %s: %s, %d left", treeFillAt(last.At), treeFillRate(last.Rows, last.Seconds, last.RowsPerSecond), *last.RowsLeft))
		} else {
			parts = append(parts, "no progress line came before the window's start")
		}
		if f := finishedLater; f != nil {
			where := "in the window"
			if f.At.After(r.WindowEnd) {
				where = "after the window"
			}
			parts = append(parts, fmt.Sprintf("finished %s, %s: %s", treeFillAt(f.At), where, treeFillRate(f.Rows, f.Seconds, float64(f.Rows)/f.Seconds)))
		}
	case start != nil && start.TextTrees != nil && start.TextTrees.Unmeasured == "" && start.TextTrees.Done:
		parts = append(parts, fmt.Sprintf("no display tree fill line came before the window's start in the Dispatch pods' logs, and %s read the fill of version %d done",
			backgroundStartFile, start.TextTrees.Version))
	default:
		return unmeasuredReport(id, unitCount, "no display tree fill line came before the window's start in the Dispatch pods' logs, and "+
			backgroundStartFile+" does not read the fill done"+wait)
	}
	m := diagnostic(id, left, unitCount)
	m.Reason = "rows the display tree fill had left at the window's start, " + treeFillAt(r.WindowStart) + ", from its lines in the Dispatch pods' logs: " +
		strings.Join(parts, "; ") + wait
	return m
}

func treeFillAt(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func treeFillRate(rows int64, seconds, rate float64) string {
	if seconds < 1 {
		return fmt.Sprintf("%d rows in under a second", rows)
	}
	return fmt.Sprintf("%d rows in %.0f s, %.4g rows/s", rows, seconds, rate)
}

func treeFillWaitText(w *treeFillWait) string {
	if w == nil {
		return "; the step holds no " + treeFillWaitFile + ", so no wait for the fill ran before the window"
	}
	switch w.Ended {
	case "finished":
		of := ""
		if w.BoundSeconds > 0 {
			of = fmt.Sprintf(" of its %d s bound", w.BoundSeconds)
		}
		return fmt.Sprintf("; the wait before the window ended finished after %d s%s", w.WaitedSeconds, of)
	case "bound":
		left := "its rows left unknown"
		if w.RowsLeft != nil {
			left = fmt.Sprintf("%d rows left", *w.RowsLeft)
		}
		return fmt.Sprintf("; the wait before the window ended at its bound after %d s of its %d s bound with %s", w.WaitedSeconds, w.BoundSeconds, left)
	default:
		return "; the wait before the window found no display tree fill on the copy's build"
	}
}

func textTreesEdgeMeasure(id, edge, file string, f *backgroundFile) measure {
	switch {
	case f == nil:
		return unmeasuredReport(id, unitCount, "the step holds no "+file+", loadgen background's count at the window's "+edge)
	case f.TextTrees == nil:
		return unmeasuredReport(id, unitCount, file+" holds no text_trees reading: the loadgen background that wrote it read none")
	case f.TextTrees.Unmeasured != "":
		return unmeasuredReport(id, unitCount, file+": "+f.TextTrees.Unmeasured)
	case f.TextTrees.Rows == nil:
		return unmeasuredReport(id, unitCount, file+" holds no text_trees row count")
	}
	done := "not done"
	if f.TextTrees.Done {
		done = "done"
	}
	m := diagnostic(id, float64(*f.TextTrees.Rows), unitCount)
	m.Reason = fmt.Sprintf("text_trees rows of version %d, the display tree version of the build that started last, at the window's %s (%s, read %s); its fill %s",
		f.TextTrees.Version, edge, file, treeFillAt(f.At), done)
	return m
}
