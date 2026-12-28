package main

import (
	"fmt"
	"os"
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
	compactionSweepCounts   = []string{"candidates", "compacted", "rows_deleted", "left_to_queue", "forgotten"}
	compactionSweepMsgField = "msg=" + strconv.Quote(compactionSweepMessage)
)

type compactionSweepPass struct {
	At          time.Time `json:"at"`
	Candidates  int64     `json:"candidates"`
	Compacted   int64     `json:"compacted"`
	RowsDeleted int64     `json:"rows_deleted"`
	LeftToQueue int64     `json:"left_to_queue"`
	Forgotten   int64     `json:"forgotten"`
	Error       string    `json:"error,omitempty"`
}

type compactionSweepReading struct {
	Passes     []compactionSweepPass `json:"passes"`
	Unmeasured string                `json:"unmeasured,omitempty"`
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

func readStepPodLogs(step string, ws, we time.Time) (map[routeFamily]float64, *int64, *compactionSweepReading, []outboxSentBatch, *dbMsReading, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if len(logs) == 0 {
		return nil, nil, &compactionSweepReading{Unmeasured: "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"}, nil, nil, nil
	}
	rl := requestLines{byFamily: map[routeFamily][]int64{}, windowStart: ws, windowEnd: we}
	var unread string
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("the Dispatch pods' logs: %w", err)
		}
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if unread == "" && rl.sweepUnread != "" {
			unread = filepath.Base(path) + "'s " + rl.sweepUnread
		}
	}
	p95, largest := requestLineP95OfFamilies(rl.byFamily), rl.artifactsLargest
	if unread != "" {
		return p95, largest, &compactionSweepReading{Unmeasured: unread}, rl.sentBatches, &rl.dbMs, nil
	}
	sweep := &compactionSweepReading{Passes: []compactionSweepPass{}}
	for _, p := range rl.sweeps {
		if !p.At.Before(ws) && !p.At.After(we) {
			sweep.Passes = append(sweep.Passes, p)
		}
	}
	slices.SortStableFunc(sweep.Passes, func(a, b compactionSweepPass) int { return a.At.Compare(b.At) })
	return p95, largest, sweep, rl.sentBatches, &rl.dbMs, nil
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
		"left_to_queue": &pass.LeftToQueue, "forgotten": &pass.Forgotten}
	for _, key := range compactionSweepCounts {
		if *into[key], err = strconv.ParseInt(values[key], 10, 64); err != nil {
			return pass, true, fmt.Errorf("it has no whole %s: %w", key, err)
		}
	}
	return pass, true, nil
}
