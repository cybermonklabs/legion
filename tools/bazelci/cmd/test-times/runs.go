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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const workflowPath = ".github/workflows/ci.yaml"

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// runInfo is the part of a run's API object the table reads.
type runInfo struct {
	ID      int64  `json:"id"`
	Event   string `json:"event"`
	HeadSHA string `json:"head_sha"`
	Path    string `json:"path"`
}

// readRunInfo reads <dir>/run.json and holds it to the run id, to CI's workflow and to the event
// the run's list says it is.
func readRunInfo(artifacts, id, event string) (runInfo, error) {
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
	case !fullSHA.MatchString(info.HeadSHA):
		return info, fmt.Errorf("run %s: head_sha %q is not a full commit", id, info.HeadSHA)
	case info.Event != event:
		return info, fmt.Errorf("run %s: a %s run, where this list takes %s runs", id, info.Event, event)
	}
	return info, nil
}

// sample is the largest sum of executed attempts over the target's shards in one run.
type sample struct {
	pack float64
}

// runRead is what one run's streams hold.
type runRead struct {
	info runInfo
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

// readRun reads every build-event stream under a run and rejects incomplete streams, and a run
// short of a leg its selection names (selectedLegs): its samples would be partial.
func readRun(artifacts, id, event string) (*runRead, error) {
	info, err := readRunInfo(artifacts, id, event)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(artifacts, id)
	legs, err := selectedLegs(dir, id)
	if err != nil {
		return nil, err
	}
	for _, leg := range legs {
		if stat, err := os.Stat(filepath.Join(dir, leg)); err != nil || !stat.IsDir() {
			return nil, fmt.Errorf("run %s: UNKNOWN: its selection names %s, and the run holds no such artifact, so its samples would be partial", id, leg)
		}
	}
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
	r := &runRead{info: info, samples: map[string]*sample{}, reached: map[string]bool{}}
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
		shards := map[string]map[int32]float64{}
		for _, t := range stream.TestResults {
			r.reached[t.ID.Label] = true
			if !executed(t) {
				continue
			}
			if shards[t.ID.Label] == nil {
				shards[t.ID.Label] = map[int32]float64{}
			}
			shards[t.ID.Label][t.ID.Shard] += t.Duration.Seconds()
		}
		for label, byShard := range shards {
			var total float64
			for _, seconds := range byShard {
				total += seconds
			}
			s := r.samples[label]
			if s == nil {
				s = &sample{}
				r.samples[label] = s
			}
			s.pack = max(s.pack, total)
		}
	}
	return r, nil
}

// selectedLegs is the bazel-bep-<job>-<leg> artifact name of every leg <dir>/ci-targets/selection.json
// names: legs.<job>.<leg> of the targets job's manifest, which every leg validates before it runs
// and which `gh run download <run> -n ci-targets` puts there. Every leg a run starts uploads one,
// an empty part included, and a failed upload fails no test-arm64 or test-x86_64 leg, so only the
// manifest says which legs a complete sample holds. A manifest that is missing, names another
// run, or does not say its selection is complete is an error.
func selectedLegs(dir, id string) ([]string, error) {
	var selection struct {
		RunID    json.Number                           `json:"run_id"`
		Complete *bool                                 `json:"complete"`
		Legs     map[string]map[string]json.RawMessage `json:"legs"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "ci-targets", "selection.json"))
	if err != nil {
		return nil, fmt.Errorf("run %s: UNKNOWN: %w, so which legs the run has is unknown; download it beside them: gh run download %s -n ci-targets", id, err, id)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	switch err := decoder.Decode(&selection); {
	case err != nil:
		return nil, fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json: %w", id, err)
	case selection.RunID.String() != id:
		return nil, fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json names run %s", id, selection.RunID)
	case selection.Complete == nil || !*selection.Complete:
		return nil, fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json does not say its selection is complete", id)
	}
	var legs []string
	for job, byLeg := range selection.Legs {
		for leg := range byLeg {
			legs = append(legs, "bazel-bep-"+job+"-"+leg)
		}
	}
	slices.Sort(legs)
	return legs, nil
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

// legTimes reads each run's jobs and returns, per family, the longest successful leg in seconds
// (its start to its end) and the longest time a leg spent outside its ordinary test step. A limit
// is a maximum, not a p90, so the p90's rule of success or failure does not apply: a leg that
// failed may have ended early, so it reads only the legs that concluded success.
func legTimes(artifacts string, ids []string) (longest, setup map[string]float64, err error) {
	longest, setup = map[string]float64{}, map[string]float64{}
	for _, id := range ids {
		if _, err := readRunInfo(artifacts, id, "workflow_dispatch"); err != nil {
			return nil, nil, err
		}
		jobs, err := readJobs(artifacts, id)
		if err != nil {
			return nil, nil, err
		}
		for _, j := range jobs {
			family := familyOf(j.Name)
			if family == "" || j.Conclusion != "success" {
				continue
			}
			if j.StartedAt.IsZero() || j.CompletedAt.Before(j.StartedAt) {
				return nil, nil, fmt.Errorf("run %s: job %q has no start before its end", id, j.Name)
			}
			seconds := j.CompletedAt.Sub(j.StartedAt).Seconds()
			longest[family] = max(longest[family], seconds)
			for _, step := range j.Steps {
				if step.Name != ordinaryStep || step.StartedAt.IsZero() || step.CompletedAt.Before(step.StartedAt) {
					continue
				}
				setup[family] = max(setup[family], seconds-step.CompletedAt.Sub(step.StartedAt).Seconds())
			}
		}
	}
	return longest, setup, nil
}

// limitMinutes is 1.5 times the seconds, in minutes, rounded up to 5 minutes.
func limitMinutes(seconds float64) int {
	return int(math.Ceil(1.5*seconds/60/5)) * 5
}
