package main

import (
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/loadtest/githubfake"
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

// resultsGitHubCall is one call to GitHub that a results read made and that ended in the window.
type resultsGitHubCall struct {
	pod    string
	began  time.Time
	status string
}

// readGitHubReceipt reports whether the line is a receipt of a call to GitHub, and keeps the calls of the
// results reads. An answer 304 costs nothing and the server's counter leaves it out.
func (rl *requestLines) readGitHubReceipt(fields []lineField) bool {
	if !slices.Contains(fields, lineField{Key: "msg", Value: githubrate.ReceiptMsg}) {
		return false
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	at, err := time.Parse(time.RFC3339Nano, values["at"])
	if err != nil {
		return true
	}
	attempt := values["instance"] + " " + values["attempt"]
	if values["kind"] == "attempt" {
		if values["caller"] == githubResultsCaller {
			if rl.githubAttempts == nil {
				rl.githubAttempts = map[string]time.Time{}
			}
			rl.githubAttempts[attempt] = at
		}
		return true
	}
	began, held := rl.githubAttempts[attempt]
	if !held || values["kind"] != "answer" && values["kind"] != "unanswered" {
		return true
	}
	delete(rl.githubAttempts, attempt)
	if inWindow(at, rl.window.From, rl.window.To) && values["status"] != githubrate.Status304 {
		rl.githubCalls = append(rl.githubCalls, resultsGitHubCall{pod: rl.pod, began: began, status: values["status"]})
	}
	return true
}

// githubPairWithin bounds the time between a server's start of a call and the fake's answer to it.
const githubPairWithin = 50 * time.Millisecond

// resultsGitHubSplit counts the results reads' calls to GitHub by cause, without those answered 4xx.
type resultsGitHubSplit struct {
	CommitPulls int    `json:"commit_pulls"`
	Compares    int    `json:"compares"`
	Rest        int    `json:"rest"`
	Unmeasured  string `json:"unmeasured,omitempty"`
}

// splitResultsGitHubCalls finds what each call asked: the server's log holds the caller and no route, and
// the fake holds the route and no caller, so the fake's nearest answer to the call's pod names the call.
func splitResultsGitHubCalls(logs stepPodLogs, procs []dispatchProcess, fake *githubfake.Counts) resultsGitHubSplit {
	switch {
	case logs.requests.unread != "":
		return resultsGitHubSplit{Unmeasured: logs.requests.unread}
	case fake == nil || fake.CommitAnswers == nil:
		return resultsGitHubSplit{Unmeasured: "the GitHub fake's counts list no answers about commits"}
	}
	podAt := map[string]string{}
	for _, p := range procs {
		if host, _, err := net.SplitHostPort(p.Address); err == nil && p.Pod != "" {
			podAt[p.Pod] = host
		}
	}
	var split resultsGitHubSplit
	used := make([]bool, len(fake.CommitAnswers))
	for _, c := range logs.requests.githubCalls {
		host, known := podAt[c.pod]
		if !known || strings.HasPrefix(c.status, "4") {
			continue
		}
		nearest, within := -1, githubPairWithin
		for i, a := range fake.CommitAnswers {
			if away := a.At.Sub(c.began).Abs(); c.status == "200" && !used[i] && a.From == host && away <= within {
				nearest, within = i, away
			}
		}
		if nearest < 0 {
			split.Rest++
			continue
		}
		used[nearest] = true
		if fake.CommitAnswers[nearest].Kind == githubfake.CommitPulls {
			split.CommitPulls++
		} else {
			split.Compares++
		}
	}
	return split
}

// stepPodLogs is what the Dispatch pods' logs of a step say of its window.
type stepPodLogs struct {
	requests *requestLines
	sweep    *compactionSweepReading
	recounts *upkeepRecountReading
	sessions *sendingSessionsReading
	batches  []outboxSentBatch
}

func readStepPodLogs(step string, window reportWindow, driverAgent string) (stepPodLogs, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return stepPodLogs{}, err
	}
	rl := &requestLines{byFamily: map[routeFamily][]int64{}, calls: callTallies{}, window: window, agent: driverAgent}
	if len(logs) == 0 {
		rl.unread = "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"
		return stepPodLogs{requests: rl, sweep: &compactionSweepReading{Unmeasured: rl.unread}, recounts: &upkeepRecountReading{Unmeasured: rl.unread}, sessions: &sendingSessionsReading{Unmeasured: rl.unread}}, nil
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
	if !rl.held {
		rl.unread = noRequestLine(logs, window)
	}
	read := stepPodLogs{requests: rl, sweep: &compactionSweepReading{Unmeasured: sweepUnread}, recounts: &upkeepRecountReading{Unmeasured: recountUnread}, sessions: rl.sessions.reading(window), batches: rl.sentBatches}
	read.sessions.Unmeasured = rl.unread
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
