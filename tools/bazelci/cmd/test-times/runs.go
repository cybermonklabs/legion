package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const workflowPath = ".github/workflows/ci.yaml"

// groupEvents are the events of a group run: the train's dispatches, merge groups and the
// scheduled runs of main, whose legs, like a merge group's, run each test the cache cannot answer.
var groupEvents = []string{"workflow_dispatch", "merge_group", "schedule"}

// pairEvents are the events of a run whose legs bound the pair limits: named-job dispatches and
// the scheduled runs of main, which run the daily pair.
var pairEvents = []string{"workflow_dispatch", "schedule"}

// runInfo is the part of a run's API object the table reads.
type runInfo struct {
	ID         int64  `json:"id"`
	Event      string `json:"event"`
	Path       string `json:"path"`
	Conclusion string `json:"conclusion"`
}

// checkRun reads <dir>/run.json and holds it to the run id, to CI's workflow and to the events
// the run's list takes.
func checkRun(artifacts, id string, events ...string) (runInfo, error) {
	var info runInfo
	data, err := os.ReadFile(filepath.Join(artifacts, id, "run.json"))
	if err != nil {
		return info, fmt.Errorf("run %s: %w", id, err)
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return info, fmt.Errorf("run %s: run.json: %w", id, err)
	}
	switch {
	case strconv.FormatInt(info.ID, 10) != id:
		return info, fmt.Errorf("run %s: run.json is run %d's", id, info.ID)
	case info.Path != workflowPath && !strings.HasPrefix(info.Path, workflowPath+"@"):
		return info, fmt.Errorf("run %s: a run of %q, not of %s", id, info.Path, workflowPath)
	case !slices.Contains(events, info.Event):
		return info, fmt.Errorf("run %s: a %s run, where this list takes %s runs", id, info.Event, strings.Join(events, " or "))
	}
	return info, nil
}

// sample is one run's measurement of a target.
type sample struct {
	run string
	// seconds is the largest sum of executed attempts over the target's shards among the run's
	// streams.
	seconds float64
	// lead is, in that stream, the seconds from BuildStarted to the target's earliest executed
	// attempt, floored at 0: when its inputs were built and it was queued. hasLead is false where
	// the stream has no start time, and where the stream configured the target with the tag
	// exclusive or exclusive-if-local (CI's legs run tests locally): Bazel runs such a test only
	// after every other test and all build work have ended, so its start is its place in that
	// serial phase, not a build lead. buildTable drops a fresh run's lead.
	lead    float64
	hasLead bool
}

// runRead is what one run's streams hold.
type runRead struct {
	// samples holds each target the run executed; reached holds every target a stream of the run
	// has a result of, executed or served.
	samples map[string]*sample
	reached map[string]bool
}

// executed says Bazel ran the attempt in this invocation: it has a status, did not abort, and no
// cache served it.
func executed(t bep.TestResult) bool {
	return t.HasPayload && t.Aborted == nil && t.Status != "NO_STATUS" && !t.CachedLocally && !t.ExecutionInfo.CachedRemotely
}

// readRun reads every build-event stream under a run whose event is one of events. In a run that
// did not conclude success (a scheduled run of main is read whatever its conclusion), a stream
// gives a target a sample only where its own summary there passed (PASSED, or FLAKY: it passed on
// a retry): a failed target's time is its failure's, and a cancelled one's is cut short.
func readRun(artifacts, id string, events ...string) (*runRead, error) {
	info, err := checkRun(artifacts, id, events...)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(artifacts, id)
	var streams []string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == "bep.json" {
			streams = append(streams, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("run %s: %w", id, err)
	}
	if len(streams) == 0 {
		return nil, fmt.Errorf("run %s: no bep.json under %s", id, dir)
	}
	slices.Sort(streams)
	r := &runRead{samples: map[string]*sample{}, reached: map[string]bool{}}
	for _, path := range streams {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil, err
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("run %s: %w", id, err)
		}
		stream, err := bep.ReadPrefix(file)
		file.Close()
		if err != nil {
			return nil, fmt.Errorf("run %s: %s: %w", id, rel, err)
		}
		exclusive := map[string]bool{}
		for _, c := range stream.Configured {
			if slices.Contains(c.Tags, "exclusive") || slices.Contains(c.Tags, "exclusive-if-local") {
				exclusive[c.Label] = true
			}
		}
		var passed map[string]bool
		if info.Conclusion != "success" {
			passed = map[string]bool{}
			for _, s := range stream.TestSummaries {
				if s.Aborted == nil && (s.OverallStatus == "PASSED" || s.OverallStatus == "FLAKY") {
					passed[s.Label] = true
				}
			}
		}
		shards := map[string]map[int32]float64{}
		first := map[string]time.Time{}
		for _, t := range stream.TestResults {
			r.reached[t.ID.Label] = true
			if !executed(t) || (passed != nil && !passed[t.ID.Label]) {
				continue
			}
			if shards[t.ID.Label] == nil {
				shards[t.ID.Label] = map[int32]float64{}
			}
			shards[t.ID.Label][t.ID.Shard] += t.Duration.Seconds()
			if earliest, ok := first[t.ID.Label]; !t.Start.IsZero() && (!ok || t.Start.Before(earliest)) {
				first[t.ID.Label] = t.Start
			}
		}
		for label, byShard := range shards {
			var total float64
			for _, seconds := range byShard {
				total += seconds
			}
			if s := r.samples[label]; s != nil && s.seconds >= total {
				continue
			}
			s := &sample{run: id, seconds: total}
			if start, ok := first[label]; ok && !exclusive[label] && stream.Started != nil && !stream.Started.Start.IsZero() {
				s.lead, s.hasLead = max(0, start.Sub(stream.Started.Start).Seconds()), true
			}
			r.samples[label] = s
		}
	}
	return r, nil
}

// readRuns reads each run's samples, by label, from runs whose event is one of events, and marks
// in reached every target a run has a result of.
func readRuns(artifacts string, ids []string, reached map[string]bool, events ...string) (map[string][]sample, error) {
	samples := map[string][]sample{}
	for _, id := range ids {
		r, err := readRun(artifacts, id, events...)
		if err != nil {
			return nil, err
		}
		for label := range r.reached {
			reached[label] = true
		}
		for label, s := range r.samples {
			samples[label] = append(samples[label], *s)
		}
	}
	return samples, nil
}

// job is the part of the jobs API used to calculate leg limits.
type job struct {
	Name        string    `json:"name"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Steps       []struct {
		Name        string    `json:"name"`
		StartedAt   time.Time `json:"started_at"`
		CompletedAt time.Time `json:"completed_at"`
	} `json:"steps"`
}

// readJobs reads <dir>/jobs.json: the pages of the jobs API one after another, each {"jobs":
// [...]}, or the jobs themselves one after another.
func readJobs(artifacts, id string) ([]job, error) {
	data, err := os.ReadFile(filepath.Join(artifacts, id, "jobs.json"))
	if err != nil {
		return nil, fmt.Errorf("run %s: %w", id, err)
	}
	var jobs []job
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var value json.RawMessage
		if err := decoder.Decode(&value); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("run %s: jobs.json: %w", id, err)
		}
		var page struct {
			Jobs *[]job `json:"jobs"`
		}
		if err := json.Unmarshal(value, &page); err != nil {
			return nil, fmt.Errorf("run %s: jobs.json: %w", id, err)
		}
		if page.Jobs != nil {
			jobs = append(jobs, *page.Jobs...)
			continue
		}
		var one job
		if err := json.Unmarshal(value, &one); err != nil {
			return nil, fmt.Errorf("run %s: jobs.json: %w", id, err)
		}
		jobs = append(jobs, one)
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("run %s: jobs.json holds no job", id)
	}
	return jobs, nil
}

// families are the test jobs whose legs the table sizes.
var families = []string{"test-arm64", "test-x86_64", "test-browser"}

// ordinaryStep is the name of the leg step that runs the ordinary `bazel test` of a leg's part.
const ordinaryStep = "Run this leg's ordinary bazel test"

// familyOf names the family of a leg job: GitHub shows a matrix leg as `<job> (<leg>)`.
func familyOf(name string) string {
	for _, family := range families {
		if name == family || strings.HasPrefix(name, family+" (") {
			return family
		}
	}
	return ""
}

// legTimes reads each run's jobs and returns, per family, the longest counted leg in seconds (its
// start to its end), the longest time a successful leg spent outside its ordinary test step, and
// the runs with a counted leg of the family. A limit is a maximum, not a p90, so the p90's rule of
// success or failure does not apply: a leg that failed may have ended early, so a leg counts where
// it concluded success, or where it was cancelled or timed out after at least cutAt[family] minutes
// (less a minute for the clocks of its start and end): the limit it ran under cut it, so its time
// is a lower bound of the work, and counting it raises the limit rather than leaving it to cut
// every later run. warn names each such leg.
func legTimes(artifacts string, ids []string, cutAt map[string]int, warn io.Writer, events ...string) (longest, setup map[string]float64, runs map[string][]string, err error) {
	longest, setup, runs = map[string]float64{}, map[string]float64{}, map[string][]string{}
	for _, id := range ids {
		if _, err := checkRun(artifacts, id, events...); err != nil {
			return nil, nil, nil, err
		}
		jobs, err := readJobs(artifacts, id)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, j := range jobs {
			family := familyOf(j.Name)
			cut := j.Conclusion == "cancelled" || j.Conclusion == "timed_out"
			if family == "" || (j.Conclusion != "success" && !(cut && cutAt[family] > 0)) {
				continue
			}
			if j.StartedAt.IsZero() || j.CompletedAt.Before(j.StartedAt) {
				return nil, nil, nil, fmt.Errorf("run %s: job %q has no start before its end", id, j.Name)
			}
			seconds := j.CompletedAt.Sub(j.StartedAt).Seconds()
			if cut {
				if seconds < float64(cutAt[family]*60-60) {
					continue
				}
				fmt.Fprintf(warn, "test-times: run %s: %s was %s after %.0f s, at its %d-minute limit; its time bounds the limit\n", id, j.Name, j.Conclusion, seconds, cutAt[family])
			}
			longest[family] = max(longest[family], seconds)
			if !slices.Contains(runs[family], id) {
				runs[family] = append(runs[family], id)
			}
			for _, step := range j.Steps {
				if cut || step.Name != ordinaryStep || step.StartedAt.IsZero() || step.CompletedAt.Before(step.StartedAt) {
					continue
				}
				setup[family] = max(setup[family], seconds-step.CompletedAt.Sub(step.StartedAt).Seconds())
			}
		}
	}
	return longest, setup, runs, nil
}

// limitMinutes is 1.5 times the seconds, in minutes, rounded up to 5 minutes.
func limitMinutes(seconds float64) int {
	return int(math.Ceil(1.5*seconds/60/5)) * 5
}
