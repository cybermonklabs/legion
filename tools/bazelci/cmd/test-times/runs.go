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
	"gopkg.in/yaml.v3"
)

const workflowPath = ".github/workflows/ci.yaml"

// legPath is the script every step of a test leg runs: the leg's body, and part of its definition.
const legPath = ".github/scripts/ci-leg.sh"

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

// sample is one run's executed time of one target.
type sample struct {
	run, head string
	// pack is the sum over the target's shards of each shard's executed attempts; wall is the
	// longest shard. Each is the largest over the run's streams.
	pack, wall float64
	profiles   []string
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

// readRun reads every bep.json under the run's directory. The profile of a stream is the artifact
// it came in, the first directory under the run's. strict refuses a stream that does not read to
// its end; otherwise its events before the fault are read and the fault is reported on warn. keep,
// where it is not nil, says which profiles to read; the others are passed over.
func readRun(artifacts, id, event string, strict bool, warn io.Writer, keep func(profile string) (bool, error)) (*runRead, error) {
	info, err := readRunInfo(artifacts, id, event)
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
	r := &runRead{info: info, samples: map[string]*sample{}, reached: map[string]bool{}}
	for _, path := range streams {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil, err
		}
		profile, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if keep != nil {
			read, err := keep(profile)
			if err != nil {
				return nil, err
			}
			if !read {
				continue
			}
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("run %s: %w", id, err)
		}
		stream, err := bep.ReadPrefix(file)
		file.Close()
		if err != nil {
			if strict {
				return nil, fmt.Errorf("run %s: %s: %w", id, rel, err)
			}
			fmt.Fprintf(warn, "test-times: run %s: %s: reading only the events before: %v\n", id, rel, err)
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
			var total, longest float64
			for _, seconds := range byShard {
				total += seconds
				longest = max(longest, seconds)
			}
			s := r.samples[label]
			if s == nil {
				s = &sample{run: id, head: info.HeadSHA}
				r.samples[label] = s
			}
			s.pack = max(s.pack, total)
			s.wall = max(s.wall, longest)
			if !slices.Contains(s.profiles, profile) {
				s.profiles = append(s.profiles, profile)
			}
		}
	}
	return r, nil
}

// sampledConclusions are the conclusions of a job whose time a p90 counts: the job ran to its end,
// passing or failing. A cancelled, skipped, timed-out, neutral or action_required job did not, and
// its artifacts may hold a part of its tests alone.
var sampledConclusions = map[string]bool{"success": true, "failure": true}

// legJob names the job of a test leg's artifact: bazel-bep-<family>-<leg> is the artifact of the
// leg GitHub shows as `<family> (<leg>)`. Any other artifact is no test leg's.
func legJob(profile string) (family, name string, ok bool) {
	rest, ok := strings.CutPrefix(profile, "bazel-bep-")
	if !ok {
		return "", "", false
	}
	for _, family := range families {
		if leg, ok := strings.CutPrefix(rest, family+"-"); ok && leg != "" && strings.Trim(leg, "0123456789") == "" {
			return family, family + " (" + leg + ")", true
		}
	}
	return "", "", false
}

// definitions reads each test leg family's definition at a commit, once a commit: its job block of
// ci.yaml, decoded with its anchors, aliases and merge keys resolved, and the leg script, legPath.
// A commit whose ci.yaml has no job of a family has no definition of it ("").
type definitions struct {
	show func(sha, path string) ([]byte, error)
	at   map[string]map[string]string
}

func (d *definitions) of(sha, family string) (string, error) {
	if byFamily, ok := d.at[sha]; ok {
		return byFamily[family], nil
	}
	text, err := d.show(sha, workflowPath)
	if err != nil {
		return "", fmt.Errorf("%s at %s: %w", workflowPath, sha, err)
	}
	var ci struct {
		Jobs map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &ci); err != nil {
		return "", fmt.Errorf("%s at %s: %w", workflowPath, sha, err)
	}
	byFamily := map[string]string{}
	var leg []byte
	for _, name := range families {
		block, ok := ci.Jobs[name]
		if !ok {
			continue
		}
		if leg == nil {
			if leg, err = d.show(sha, legPath); err != nil {
				return "", fmt.Errorf("%s at %s: %w", legPath, sha, err)
			}
		}
		encoded, err := json.Marshal(block)
		if err != nil {
			return "", fmt.Errorf("%s at %s: job %s: %w", workflowPath, sha, name, err)
		}
		byFamily[name] = string(encoded) + "\n" + string(leg)
	}
	d.at[sha] = byFamily
	return byFamily[family], nil
}

// sampledLegs says which artifacts of a pull-request run a p90 may sample: each a test leg's whose
// job concluded success or failure and ran its current form, the definition its family has at the
// table's head (current). The run's jobs.json must hold the job of each test leg's artifact; it
// reports each artifact it passes over on warn.
func sampledLegs(artifacts, id, head string, defs *definitions, current map[string]string, warn io.Writer) (func(string) (bool, error), error) {
	jobs, err := readJobs(artifacts, id)
	if err != nil {
		return nil, err
	}
	conclusions := map[string]string{}
	for _, j := range jobs {
		conclusions[j.Name] = j.Conclusion
	}
	return func(profile string) (bool, error) {
		family, name, ok := legJob(profile)
		if !ok {
			fmt.Fprintf(warn, "test-times: run %s: %s is no test leg's artifact, so no current form ran it; not sampled\n", id, profile)
			return false, nil
		}
		conclusion, ok := conclusions[name]
		if !ok {
			return false, fmt.Errorf("run %s: jobs.json holds no job %q, whose artifact %s the run has", id, name, profile)
		}
		if !sampledConclusions[conclusion] {
			fmt.Fprintf(warn, "test-times: run %s: job %q concluded %q, neither success nor failure; not sampled\n", id, name, conclusion)
			return false, nil
		}
		definition, err := defs.of(head, family)
		if err != nil {
			return false, fmt.Errorf("run %s: the definition of %s at its head (fetch the head where the checkout lacks it): %w", id, family, err)
		}
		if definition == "" || definition != current[family] {
			fmt.Fprintf(warn, "test-times: run %s: job %q ran another definition of %s than the table's head holds; not sampled\n", id, name, family)
			return false, nil
		}
		return true, nil
	}, nil
}

// job is the part of a job of the jobs API the limits and the p90's samples read.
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
