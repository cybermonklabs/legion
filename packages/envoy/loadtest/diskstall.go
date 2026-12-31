package main

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	stallCPUBelow        = 0.20
	stallWALFsyncAboveMs = 50.0
)

const (
	measureDBStallMinutes     = "db.stall_minutes"
	measureDBSlowCommits      = "db.slow_commits"
	measureDBSlowWritesFormat = "db.slow_writes.%s"
	measureDBWALFsyncMeanP95  = "db.wal.fsync_mean_ms.p95"
	measureDBWALFsyncMeanMax  = "db.wal.fsync_mean_ms.max"
)

const walFsyncUnit = "ms"

const pgContainerName = "postgres"

type diskStallReadings struct {
	WALFsync       walFsyncReading       `json:"wal_fsync"`
	SlowStatements pgSlowStatements      `json:"slow_statements"`
	Stages         []stageSlowStatements `json:"stages"`
	Postgres       postgresDisk          `json:"postgres"`
}

type postgresDisk struct {
	Pod          string `json:"pod,omitempty"`
	Node         string `json:"node,omitempty"`
	StorageClass string `json:"storage_class,omitempty"`
	Volume       string `json:"volume,omitempty"`
}

func readStepDiskStalls(step string, meta metaFile, ws, we time.Time) *diskStallReadings {
	r := &diskStallReadings{
		WALFsync:       readStepWALFsync(step),
		SlowStatements: readStepSlowStatements(step, ws, we),
		Postgres:       postgresDiskOf(meta),
	}
	for _, stage := range pgLogStages {
		r.Stages = append(r.Stages, readStepStageSlowStatements(step, stage))
	}
	return r
}

func readStepWALFsync(step string) walFsyncReading {
	f, found, err := readStepFile[struct {
		WALFsync *walFsyncReading `json:"wal_fsync"`
	}](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	switch {
	case err != nil:
		return walFsyncReading{Reason: err.Error()}
	case !found:
		return walFsyncReading{Reason: "the step holds no " + pgStatementsFileName + ", whose wal_fsync holds the WAL's fsyncs of each minute"}
	case f.WALFsync == nil:
		return walFsyncReading{Reason: pgStatementsFileName + " holds no wal_fsync: the loadgen pg-statements that wrote it read no WAL fsyncs"}
	}
	return *f.WALFsync
}

func postgresDiskOf(meta metaFile) postgresDisk {
	var c struct {
		Postgres struct {
			StorageClass string `json:"storage_class"`
			Volume       string `json:"volume"`
		} `json:"postgres"`
		Pods []struct {
			Pod        string `json:"pod"`
			Node       string `json:"node"`
			Containers []struct {
				Name string `json:"name"`
			} `json:"containers"`
		} `json:"pods"`
	}
	if len(meta.Copy) == 0 || json.Unmarshal(meta.Copy, &c) != nil {
		return postgresDisk{}
	}
	d := postgresDisk{StorageClass: c.Postgres.StorageClass, Volume: c.Postgres.Volume}
	for _, p := range c.Pods {
		for _, ct := range p.Containers {
			if ct.Name == pgContainerName {
				d.Pod, d.Node = p.Pod, p.Node
				return d
			}
		}
	}
	return d
}

func diskStallMeasures(r *diskStallReadings, cpu *cloudsqlCPUFile, cpuFile string, window reportWindow) []measure {
	if r == nil {
		missing := pgSlowStatements{Reason: judgeInputFile + " holds no disk_stalls: the loadgen judge-input that wrote it read no WAL fsyncs and no Postgres log"}
		out := []measure{unmeasuredReport(measureDBStallMinutes, unitCount, missing.Reason)}
		out = append(out, slowStatementMeasures(missing, "", "")...)
		for _, stage := range pgLogStages {
			out = append(out, slowStatementMeasures(missing, stage+".", "")...)
		}
		return append(out, unmeasuredReport(measureDBWALFsyncMeanP95, walFsyncUnit, missing.Reason), unmeasuredReport(measureDBWALFsyncMeanMax, walFsyncUnit, missing.Reason))
	}
	ws, n := window.From, int(window.To.Sub(window.From)/time.Minute)
	walByMinute := map[int]walFsyncMinute{}
	for _, m := range r.WALFsync.Minutes {
		if i := nearestMinuteIndex(m.From, ws); i >= 0 && i < n {
			walByMinute[i] = m
		}
	}
	out := []measure{stallMinutesMeasure(r, walByMinute, cpu, cpuFile, ws, n)}
	out = append(out, slowStatementMeasures(r.SlowStatements, "", "in the window, by "+pgLogFileName+"'s duration lines")...)
	for _, s := range r.Stages {
		where := fmt.Sprintf("in the %s stage from %s to %s, by postgres-%s.log's duration lines", s.Stage, s.From.UTC().Format(time.RFC3339), s.To.UTC().Format(time.RFC3339), s.Stage)
		out = append(out, slowStatementMeasures(s.Slow, s.Stage+".", where)...)
	}
	return append(out, walFsyncMeanMeasures(r.WALFsync, walByMinute, n)...)
}

func unmeasuredReport(id, unit, reason string) measure {
	return measure{ID: id, Unit: unit, State: measureUnmeasured, Reason: reason}
}

func nearestMinuteIndex(at, ws time.Time) int {
	return int(math.Round(at.Sub(ws).Minutes()))
}

func stallMinutesMeasure(r *diskStallReadings, walByMinute map[int]walFsyncMinute, cpu *cloudsqlCPUFile, cpuFile string, ws time.Time, n int) measure {
	rule := fmt.Sprintf("A stall minute holds all three: the database's CPU under %.0f%% of the Postgres pod's cores (%s), a mean WAL fsync above %g ms (%s's wal_fsync) and a COMMIT of %s or more (%s).",
		stallCPUBelow*100, podCPUFileName, stallWALFsyncAboveMs, pgStatementsFileName, slowStatementFloor, pgLogFileName)
	var missing []string
	if cpu == nil {
		missing = append(missing, "the step holds no database CPU ("+podCPUFileName+")")
	}
	if r.WALFsync.Reason != "" {
		missing = append(missing, "the WAL's fsyncs: "+r.WALFsync.Reason)
	}
	if r.SlowStatements.Reason != "" {
		missing = append(missing, "the slow COMMITs: "+r.SlowStatements.Reason)
	}
	if len(missing) > 0 {
		return unmeasuredReport(measureDBStallMinutes, unitCount, strings.Join(missing, "; ")+". "+rule)
	}
	cpuByMinute := map[int]float64{}
	for _, p := range cpu.Points {
		if i := nearestMinuteIndex(p.At, ws) - 1; i >= 0 && i < n {
			cpuByMinute[i] = p.Utilization
		}
	}
	commits := map[int]bool{}
	for _, at := range r.SlowStatements.Commits.Minutes {
		commits[nearestMinuteIndex(at, ws)] = true
	}
	var stalls []time.Time
	unread := 0
	for i := range n {
		u, cpuRead := cpuByMinute[i]
		w, walRead := walByMinute[i]
		if !cpuRead || !walRead {
			unread++
			continue
		}
		if u < stallCPUBelow && w.MeanMs != nil && *w.MeanMs > stallWALFsyncAboveMs && commits[i] {
			stalls = append(stalls, ws.Add(time.Duration(i)*time.Minute))
		}
	}
	listed := "none"
	if len(stalls) > 0 {
		listed = minuteRanges(stalls)
	}
	reason := fmt.Sprintf("%d of the window's %d whole minutes are stall minutes: %s. %s The pod's limit is %g cores (%s, source %s).",
		len(stalls), n, listed, rule, cpu.LimitCores, cpuFile, cpu.Source)
	if unread > 0 {
		reason += fmt.Sprintf(" %d minutes lacked the CPU or the WAL reading and are judged no stall.", unread)
	}
	reason += " " + r.Postgres.text()
	if len(stalls) > 0 {
		reason += " In these minutes the disk held the commits while the database's CPU idled, so the window's write lines may carry the disk's stalls, not Dispatch's own time."
	}
	m := diagnostic(measureDBStallMinutes, float64(len(stalls)), unitCount)
	m.Reason = reason
	return m
}

func (d postgresDisk) text() string {
	or := func(v, none string) string {
		if v == "" {
			return none
		}
		return v
	}
	return fmt.Sprintf("The Postgres pod %s ran on the node %s, its data on the storage class %s (a claim of %s).",
		or(d.Pod, "(the step's copy-meta names none)"), or(d.Node, "(not recorded)"), or(d.StorageClass, "(not recorded)"), or(d.Volume, "unrecorded size"))
}

func slowStatementMeasures(s pgSlowStatements, prefix, where string) []measure {
	ids := []string{prefix + measureDBSlowCommits}
	for _, verb := range slowWriteVerbs {
		ids = append(ids, prefix+fmt.Sprintf(measureDBSlowWritesFormat, verb))
	}
	if s.Reason != "" {
		out := make([]measure, 0, len(ids))
		for _, id := range ids {
			out = append(out, unmeasuredReport(id, unitCount, s.Reason))
		}
		return out
	}
	where += " (log_min_duration_statement), each at the time it ended"
	out := []measure{slowCountMeasure(ids[0], s.Commits, "COMMITs of "+slowStatementFloor.String()+" or more", where)}
	for i, verb := range slowWriteVerbs {
		what := fmt.Sprintf("statements of %s or more whose first word is %s", slowStatementFloor, strings.ToUpper(verb))
		if verb == slowVerbOther {
			what = fmt.Sprintf("statements of %s or more whose first word is none of COMMIT, INSERT, UPDATE, DELETE and SELECT", slowStatementFloor)
		}
		c := s.Verbs[verb]
		if c == nil {
			c = &pgSlowCount{}
		}
		out = append(out, slowCountMeasure(ids[i+1], *c, what, where))
	}
	return out
}

func slowCountMeasure(id string, c pgSlowCount, what, where string) measure {
	m := diagnostic(id, float64(c.Count), unitCount)
	if c.Count == 0 {
		m.Reason = fmt.Sprintf("no %s ended %s", what, where)
		return m
	}
	m.Reason = fmt.Sprintf("%d %s ended %s, the highest %.3f s, in the minutes starting %s", c.Count, what, where, c.MaxMs/1000, minuteRanges(c.Minutes))
	return m
}

func minuteRanges(minutes []time.Time) string {
	var parts []string
	for i := 0; i < len(minutes); {
		j := i
		for j+1 < len(minutes) && minutes[j+1].Sub(minutes[j]) == time.Minute {
			j++
		}
		part := minutes[i].UTC().Format(time.RFC3339)
		if j > i {
			part += " to " + minutes[j].UTC().Format(time.RFC3339)
		}
		parts = append(parts, part)
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

func walFsyncMeanMeasures(w walFsyncReading, walByMinute map[int]walFsyncMinute, n int) []measure {
	unmeasured := func(reason string) []measure {
		return []measure{unmeasuredReport(measureDBWALFsyncMeanP95, walFsyncUnit, reason), unmeasuredReport(measureDBWALFsyncMeanMax, walFsyncUnit, reason)}
	}
	if w.Reason != "" {
		return unmeasured(w.Reason)
	}
	var means []float64
	for _, m := range walByMinute {
		if m.MeanMs != nil {
			means = append(means, *m.MeanMs)
		}
	}
	if len(means) == 0 {
		return unmeasured(fmt.Sprintf("%s's wal_fsync holds no minute of the window with a WAL fsync: %d of its %d whole minutes were read, and %d reads failed",
			pgStatementsFileName, len(walByMinute), n, w.Failures))
	}
	slices.Sort(means)
	reason := fmt.Sprintf("the mean time of one WAL fsync in each of the %d of the window's %d whole minutes that held one, from %s's wal_fsync (%s, with track_wal_io_timing on); a stall minute needs a mean above %g ms",
		len(means), n, pgStatementsFileName, walFsyncSource, stallWALFsyncAboveMs)
	out := []measure{diagnostic(measureDBWALFsyncMeanP95, nearestRank(means, 0.95), walFsyncUnit), diagnostic(measureDBWALFsyncMeanMax, means[len(means)-1], walFsyncUnit)}
	for i := range out {
		out[i].Reason = reason
	}
	return out
}
