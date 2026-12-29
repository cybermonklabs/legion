package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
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

func readStepPodLogs(step string, window reportWindow, driverAgent string) (*requestLines, *compactionSweepReading, []outboxSentBatch, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, nil, nil, err
	}
	rl := &requestLines{byFamily: map[routeFamily][]int64{}, window: window, agent: driverAgent}
	if len(logs) == 0 {
		rl.unread = "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"
		return rl, &compactionSweepReading{Unmeasured: rl.unread}, nil, nil
	}
	var unread string
	for _, path := range logs {
		f, err := openStepLog(path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("the Dispatch pods' logs: %w", err)
		}
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if unread == "" && rl.sweepUnread != "" {
			unread = filepath.Base(path) + "'s " + rl.sweepUnread
		}
	}
	if !rl.held {
		rl.unread = noRequestLine(logs, window)
	}
	if unread != "" {
		return rl, &compactionSweepReading{Unmeasured: unread}, rl.sentBatches, nil
	}
	sweep := &compactionSweepReading{Passes: []compactionSweepPass{}}
	for _, p := range rl.sweeps {
		if !p.At.Before(window.From) && !p.At.After(window.To) {
			sweep.Passes = append(sweep.Passes, p)
		}
	}
	slices.SortStableFunc(sweep.Passes, func(a, b compactionSweepPass) int { return a.At.Compare(b.At) })
	return rl, sweep, rl.sentBatches, nil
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
