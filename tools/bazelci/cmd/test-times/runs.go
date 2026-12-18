package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	ID         int64  `json:"id"`
	Event      string `json:"event"`
	HeadSHA    string `json:"head_sha"`
	Path       string `json:"path"`
	Conclusion string `json:"conclusion"`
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

// sample is the largest sum of executed attempts over the target's shards in one run, and the
// cores it held: the 90th percentile of its leg's process samples over the shards that ran there
// (legCores), 0 where the leg kept none.
type sample struct {
	pack  float64
	cores float64
}

// stored is a target the run took wholly from the cache: the seconds of the executions that stored
// its results, summed over its shards, and those executions' identity. A cache-served result
// reports the duration of the CI execution that stored it, and its start as the read's own, so
// the identity is each attempt's shard, run, attempt and stored duration: every run that reads
// the same entries gives the same key.
type stored struct {
	seconds float64
	key     string
}

// runRead is what one run's streams hold.
type runRead struct {
	info runInfo
	// samples holds each target the run executed; stored each target it took only from the cache;
	// reached holds every target a stream of the run has a result of, executed or served.
	samples map[string]*sample
	stored  map[string]stored
	reached map[string]bool
}

// executed says Bazel ran the attempt in this invocation: it has a status, did not abort, and no
// cache served it.
func executed(t bep.TestResult) bool {
	return t.HasPayload && t.Aborted == nil && t.Status != "NO_STATUS" && !t.CachedLocally && !t.ExecutionInfo.CachedRemotely
}

// served says a cache served the attempt and its event reports the stored execution's duration.
func served(t bep.TestResult) bool {
	return t.HasPayload && t.Aborted == nil && t.Status != "NO_STATUS" && t.HasDuration &&
		(t.CachedLocally || t.ExecutionInfo.CachedRemotely)
}

// readRun reads the build-event stream of each leg the run started (startedLegs) and rejects
// incomplete streams. A started leg is owed its artifact and, in it, its ordinary invocation at
// ordinary/bep.json, read by that exact path and never through a copy elsewhere in the artifact,
// with a test result for each label of its part; where it ran no test, its empty-part record. Any
// of these missing makes the samples partial, so the run is refused rather than measured, naming
// what is missing. Where the run's manifest predates `started`, the reason it read it as it did
// goes to warn. A target a leg executed in part and took from the cache in part has its executed
// shards alone as its sample, as the table writer has always counted a run, and no stored sample:
// such a sample is short by the served shards (none of the 26,824 attempts of the 25 merge groups
// the committed rows come from was such a case).
func readRun(artifacts, id, event string, warn io.Writer) (*runRead, error) {
	info, err := readRunInfo(artifacts, id, event)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(artifacts, id)
	legs, older, err := startedLegs(dir, id)
	if err != nil {
		return nil, err
	}
	if older != "" {
		fmt.Fprintf(warn, "test-times: %s\n", older)
	}
	type stream struct {
		path string
		leg  *leg
	}
	var streams []stream
	for i := range legs {
		leg := &legs[i]
		if stat, err := os.Stat(filepath.Join(dir, leg.artifact)); err != nil || !stat.IsDir() {
			return nil, fmt.Errorf("run %s: UNKNOWN: its selection says its route started %s, and the run holds no such artifact, so its samples would be partial", id, leg.artifact)
		}
		if len(leg.labels) == 0 {
			if _, err := os.Stat(filepath.Join(dir, leg.artifact, "empty-part")); err != nil {
				return nil, fmt.Errorf("run %s: UNKNOWN: %s ran no test and holds no empty-part record, so its samples would be partial", id, leg.artifact)
			}
			continue
		}
		ordinary := filepath.Join(dir, leg.artifact, "ordinary", "bep.json")
		if _, err := os.Stat(ordinary); err != nil {
			return nil, fmt.Errorf("run %s: UNKNOWN: %s ran %d target(s) and holds no ordinary/bep.json, so what it ran is unknown and its samples would be partial", id, leg.artifact, len(leg.labels))
		}
		streams = append(streams, stream{path: ordinary, leg: leg})
	}
	if len(streams) == 0 {
		return nil, fmt.Errorf("run %s: no bep.json under %s", id, dir)
	}
	r := &runRead{info: info, samples: map[string]*sample{}, stored: map[string]stored{}, reached: map[string]bool{}}
	for _, entry := range streams {
		path := entry.path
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
		results := map[string]bool{}
		shards := map[string]map[int32]float64{}
		cached := map[string][]bep.TestResult{}
		for _, t := range stream.TestResults {
			r.reached[t.ID.Label] = true
			results[strings.TrimPrefix(t.ID.Label, "@@")] = true
			if served(t) {
				cached[t.ID.Label] = append(cached[t.ID.Label], t)
			}
			if !executed(t) {
				continue
			}
			if shards[t.ID.Label] == nil {
				shards[t.ID.Label] = map[int32]float64{}
			}
			shards[t.ID.Label][t.ID.Shard] += t.Duration.Seconds()
		}
		for label, attempts := range cached {
			if shards[label] != nil {
				continue
			}
			var total float64
			keys := make([]string, 0, len(attempts))
			for _, t := range attempts {
				total += t.Duration.Seconds()
				keys = append(keys, fmt.Sprintf("%d/%d/%d/%d", t.ID.Shard, t.ID.Run, t.ID.Attempt, t.Duration))
			}
			slices.Sort(keys)
			if s, ok := r.stored[label]; !ok || total > s.seconds {
				r.stored[label] = stored{seconds: total, key: strings.Join(keys, ",")}
			}
		}
		if missing := entry.leg.unreported(results); len(missing) > 0 {
			return nil, fmt.Errorf("run %s: UNKNOWN: %s's ordinary/bep.json holds no test result for %d label(s) of its part: %s, so its samples would be partial",
				id, entry.leg.artifact, len(missing), strings.Join(missing[:min(len(missing), 5)], ", "))
		}
		cores, err := legCores(filepath.Join(filepath.Dir(path), "proc-samples.jsonl"))
		if err != nil {
			return nil, fmt.Errorf("run %s: %s: %w", id, rel, err)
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
			// Every shard of a target carries the same TEST_TARGET, so the sampler counts them in
			// one group: the cores of one shard, which is what a leg's packing reserves, are that
			// group's over the shards the leg ran.
			s.cores = max(s.cores, cores[strings.TrimPrefix(label, "@@")]/float64(len(byShard)))
		}
	}
	// A target one leg executed and another took from the cache has its executed sample alone.
	for label := range r.samples {
		delete(r.stored, label)
	}
	return r, nil
}

// procSample is one line of a leg's process samples (.github/scripts/proc_sampler.py): each
// running test's cores over the interval, first in its group.
type procSample struct {
	Groups map[string][]float64 `json:"groups"`
}

// legCores is each test's nearest-rank 90th percentile of the cores its processes held over the
// samples that saw it, from a leg's proc-samples.jsonl; none where the leg kept no such file, as
// a leg of a run from before the sampler did not.
func legCores(path string) (map[string]float64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string][]float64{}
	for number, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var s procSample
		if err := json.Unmarshal(line, &s); err != nil {
			return nil, fmt.Errorf("proc-samples.jsonl line %d: %w", number+1, err)
		}
		for group, values := range s.Groups {
			if strings.HasPrefix(group, "//") && len(values) > 0 {
				seen[group] = append(seen[group], values[0])
			}
		}
	}
	cores := map[string]float64{}
	for label, values := range seen {
		slices.Sort(values)
		cores[label] = values[int(math.Ceil(0.9*float64(len(values))))-1]
	}
	return cores, nil
}

// leg is one leg the run started: the artifact it owes and the labels of its part.
type leg struct {
	artifact string
	labels   []string
}

// unreported is the labels of the leg's part that results, the labels its ordinary build-event
// file holds a test result of, does not hold, each read without the main repository's `@@`.
func (l leg) unreported(results map[string]bool) []string {
	var missing []string
	for _, label := range l.labels {
		if !results[strings.TrimPrefix(label, "@@")] {
			missing = append(missing, label)
		}
	}
	slices.Sort(missing)
	return missing
}

// startedLegs is every leg the run started, and the one line to print where it had to read an
// older manifest. The legs are legs.<job>.<leg> of the jobs <dir>/ci-targets/selection.json names
// in `started`: the targets job's manifest, which every leg validates before it runs and which
// `gh run download <run> -p ci-targets -D <artifacts>/<run>` puts there. A route starts one test
// job on a named dispatch and test-x86_64 alone on the release route, while every job keeps its
// partition entry, so `started` is what says which legs owe evidence
// (.github/scripts/ci-targets/targets.py, and .github/scripts/leg_selection.py, which holds this
// contract for the two Python readers). A manifest from before `started` existed cannot say, so
// the jobs that kept an artifact are read as the jobs that started and the reason is returned to
// be printed. A manifest that is missing, is not that run's, does not say its selection is
// complete, holds no legs.<job>.<leg> (or a job with none), or holds a started leg with no
// labels is an error, as is an artifact under dir that no started leg owes: ci.yaml's one leg
// upload names each artifact after a started leg, so such an artifact means the manifest and the
// evidence disagree. These are leg_selection.py's rules.
func startedLegs(dir, id string) ([]leg, string, error) {
	type legEntry struct {
		Labels *[]string `json:"labels"`
	}
	var selection struct {
		RunID    json.Number                    `json:"run_id"`
		Complete *bool                          `json:"complete"`
		Started  []string                       `json:"started"`
		Legs     map[string]map[string]legEntry `json:"legs"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "ci-targets", "selection.json"))
	if err != nil {
		return nil, "", fmt.Errorf("run %s: UNKNOWN: %w, so which legs the run has is unknown; download it beside them: gh run download %s -p ci-targets -D %s", id, err, id, dir)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	switch err := decoder.Decode(&selection); {
	case err != nil:
		return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json: %w", id, err)
	case selection.RunID.String() != id:
		return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json names run %s", id, selection.RunID)
	case selection.Complete == nil || !*selection.Complete:
		return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json does not say its selection is complete", id)
	case len(selection.Legs) == 0:
		return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json holds no legs.<job>.<leg>", id)
	}
	for _, byLeg := range selection.Legs {
		if len(byLeg) == 0 {
			return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json holds no legs.<job>.<leg>", id)
		}
	}
	started, older := selection.Started, ""
	if started == nil {
		for job, byLeg := range selection.Legs {
			for number := range byLeg {
				if stat, err := os.Stat(filepath.Join(dir, "bazel-bep-"+job+"-"+number)); err == nil && stat.IsDir() {
					started = append(started, job)
					break
				}
			}
		}
		slices.Sort(started)
		older = fmt.Sprintf("run %s's selection predates the `started` key, so the jobs that kept no artifact are read as jobs its route did not start: %s started",
			id, strings.Join(started, ", "))
	}
	var legs []leg
	for _, job := range started {
		byLeg, named := selection.Legs[job]
		if !named || len(byLeg) == 0 {
			return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json says its route started %s, for which it holds no leg", id, job)
		}
		for number, entry := range byLeg {
			if entry.Labels == nil {
				return nil, "", fmt.Errorf("run %s: UNKNOWN: ci-targets/selection.json: leg %s of %s holds no labels, so whether it ran a test is unknown", id, number, job)
			}
			legs = append(legs, leg{artifact: "bazel-bep-" + job + "-" + number, labels: *entry.Labels})
		}
	}
	slices.SortFunc(legs, func(a, b leg) int { return strings.Compare(a.artifact, b.artifact) })
	owed := map[string]bool{}
	for _, l := range legs {
		owed[l.artifact] = true
	}
	held, err := filepath.Glob(filepath.Join(dir, "bazel-bep-*"))
	if err != nil {
		return nil, "", err
	}
	slices.Sort(held)
	for _, path := range held {
		if stat, err := os.Stat(path); err == nil && stat.IsDir() && !owed[filepath.Base(path)] {
			return nil, "", fmt.Errorf("run %s: UNKNOWN: %s is no leg the run's selection says its route started: the manifest and the evidence disagree", id, filepath.Base(path))
		}
	}
	return legs, older, nil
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
