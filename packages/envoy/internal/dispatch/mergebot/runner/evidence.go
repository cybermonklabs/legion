package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Outcome is one side's result for one required check.
type Outcome string

const (
	// Passed: the check ran and passed.
	Passed Outcome = "passed"
	// Failed: the check ran and failed.
	Failed Outcome = "failed"
	// Missing: the run owed the check and no result shows it ran. A missing result is never green.
	Missing Outcome = "missing"
	// NotOwed: the run owed none, as its own condition decided (a leg with no docker test runs no
	// canary).
	NotOwed Outcome = "not_owed"
	// NotNeeded: the runner owes nothing for the check (its entry's NotNeeded).
	NotNeeded Outcome = "not_needed"
)

func rank(o Outcome) int {
	switch o {
	case Failed:
		return 4
	case Missing:
		return 3
	case Passed:
		return 2
	case NotOwed:
		return 1
	default:
		return 0
	}
}

// worse is the outcome of two results of one check together: a failure over a missing result
// over a pass over nothing owed.
func worse(a, b Outcome) Outcome {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// Selection is the part of targets' selection.json the comparison reads: each test job's legs and
// each leg's labels and docker fact.
type Selection struct {
	Complete bool                              `json:"complete"`
	Route    string                            `json:"route"`
	HeadSHA  string                            `json:"head_sha"`
	Legs     map[string]map[string]SelectedLeg `json:"legs"`
}

// SelectedLeg is one leg of the selection.
type SelectedLeg struct {
	Labels []string `json:"labels"`
	Docker bool     `json:"docker"`
}

// Requested is each architecture's requested labels: the union of its classes' parts.
func (s Selection) Requested() map[string][]string {
	byArch := map[string]map[string]bool{}
	for job, legs := range s.Legs {
		arch := ArchOf(job)
		for _, leg := range legs {
			for _, label := range leg.Labels {
				if byArch[arch] == nil {
					byArch[arch] = map[string]bool{}
				}
				byArch[arch][label] = true
			}
		}
	}
	out := map[string][]string{}
	for arch, labels := range byArch {
		for label := range labels {
			out[arch] = append(out[arch], label)
		}
		slices.Sort(out[arch])
	}
	return out
}

// dockerArches are the architectures on which the selection owes the test Docker's canary.
func (s Selection) dockerArches() []string {
	var arches []string
	for job, legs := range s.Legs {
		for _, leg := range legs {
			if leg.Docker && !slices.Contains(arches, ArchOf(job)) {
				arches = append(arches, ArchOf(job))
			}
		}
	}
	slices.Sort(arches)
	return arches
}

// hostWork says a leg of a host class (test-arm64, test-x86_64) runs a test or the canary, so it
// sets up and runs the Postgres service's checks.
func (s Selection) hostWork() bool {
	for job, legs := range s.Legs {
		if job == "test-browser" {
			continue
		}
		for _, leg := range legs {
			if len(leg.Labels) > 0 || leg.Docker {
				return true
			}
		}
	}
	return false
}

// ArchOf is the architecture of a test job's class: test-arm64 on arm64, test-x86_64 and
// test-browser on x86_64 (targets.py's classes).
func ArchOf(job string) string {
	if job == "test-arm64" {
		return "arm64"
	}
	return "x86_64"
}

// TargetResult is one test target's result on one architecture.
type TargetResult struct {
	Label  string
	Arch   string
	Status string
	// Native artifacts do not carry the runner's test action input key.
	Key    string
	Cached bool
}

// RunnerEvidence is what a runner run records for its staging.
type RunnerEvidence struct {
	// Verdict is the runner's verdict: green, red or unavailable.
	Verdict string
	// Selection is the runner's own targets.py select output.
	Selection Selection
	// Checks is the runner's record of each check it runs as a script or a step of its run, by
	// RequiredChecks ID.
	Checks map[string]Outcome
	// Targets is each test result on each architecture, the ci-step tests and PostgresContract
	// included.
	Targets []TargetResult
	// ExcludedTags is MERGE_BOT_RUNNER_EXCLUDE_TAGS as the run read it: a test left out by it is a
	// prepare step the runner did not take over.
	ExcludedTags []string
}

// NativeEvidence is a GitHub run of ci.yaml, read from its artifacts.
type NativeEvidence struct {
	RunID      int64
	Attempt    int
	Event      string
	HeadBranch string
	Conclusion string
	// Jobs is each job of the run, a matrix job once for each leg, with its steps labelled by the
	// run's own ci.yaml.
	Jobs      []NativeJob
	Selection Selection
	Legs      []*NativeLeg
	// Untouched is the verdict of ci-ok's untouched step (pass, fail or unknown), empty where the
	// step did not run.
	Untouched string
	// CiOkNeeds is ci-ok's needs: list in the run's own ci.yaml, the jobs its judge reads.
	CiOkNeeds []string

	singleCI bool
	bazel    mergebot.BazelRun
	bazelErr error
}

// NativeJob is one job, or one leg of a matrix job, of a GitHub run.
type NativeJob struct {
	Job        string
	Leg        string
	Conclusion string
	Steps      []NativeStep
}

// NativeStep is one step's label and conclusion.
type NativeStep struct {
	Label      string
	Conclusion string
}

// NativeLeg is one leg's bazel-bep artifact, as the target rows read it.
type NativeLeg struct {
	Job, Leg string
	// Summaries is each target's overall status in the ordinary run's build events.
	Summaries map[string]string
	// Executed is each label of test-results.jsonl and whether any of its results executed (not
	// served by a cache).
	Executed map[string]bool
}

// LoadNative reads the run layout in testdata/native/README.md. A ci job can
// fail before Bazel writes an artifact; that leaves the job result readable but
// does not supply test evidence.
func LoadNative(dir string) (NativeEvidence, error) {
	var n NativeEvidence
	var run struct {
		ID         int64  `json:"id"`
		Attempt    int    `json:"run_attempt"`
		Event      string `json:"event"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
		Conclusion string `json:"conclusion"`
	}
	if err := readJSON(filepath.Join(dir, "run.json"), &run); err != nil {
		return n, err
	}
	n.RunID, n.Attempt, n.Event, n.HeadBranch, n.Conclusion = run.ID, run.Attempt, run.Event, run.HeadBranch, run.Conclusion
	workflowText, err := os.ReadFile(filepath.Join(dir, "ci.yaml"))
	if err != nil {
		return n, err
	}
	workflow, err := ParseWorkflow(workflowText)
	if err != nil {
		return n, fmt.Errorf("%s: %w", dir, err)
	}
	ciOk := workflow.Job(mergebot.CIOKCheck)
	ci := workflow.Job(mergebot.CICheck)
	switch mergebot.VerdictJobName(ciOk != nil, ci != nil) {
	case mergebot.CIOKCheck:
		if len(ciOk.Needs) == 0 {
			return n, fmt.Errorf("%s: the run's ci.yaml has no ci-ok job with needs", dir)
		}
		n.CiOkNeeds = ciOk.Needs
	case mergebot.CICheck:
		if len(workflow.Jobs) != 1 || len(ci.Needs) != 0 {
			return n, fmt.Errorf("%s: the run's ci.yaml must have only ci when it has no ci-ok", dir)
		}
		n.singleCI = true
	default:
		return n, fmt.Errorf("%s: the run's ci.yaml has neither ci-ok nor ci", dir)
	}
	var jobs []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		Steps      []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"steps"`
	}
	if err := readJSON(filepath.Join(dir, "jobs.json"), &jobs); err != nil {
		return n, err
	}
	if n.singleCI && (len(jobs) != 1 || jobs[0].Name != mergebot.CICheck) {
		return n, fmt.Errorf("%s: jobs.json must record the single ci job", dir)
	}
	for _, j := range jobs {
		key, leg := jobKey(workflow, j.Name)
		if key == "" {
			return n, fmt.Errorf("%s: job %q is no job of the run's ci.yaml", dir, j.Name)
		}
		job := NativeJob{Job: key, Leg: leg, Conclusion: j.Conclusion}
		if n.singleCI && j.Status != "" && j.Status != "completed" {
			job.Conclusion = ""
		}
		var listed []NativeStep
		for _, s := range j.Steps {
			if !runnerStep(s.Name) {
				conclusion := s.Conclusion
				if n.singleCI && s.Status != "" && s.Status != "completed" {
					conclusion = ""
				}
				listed = append(listed, NativeStep{Label: s.Name, Conclusion: conclusion})
			}
		}
		if len(listed) > 0 {
			steps := workflow.Job(key).Steps
			if len(listed) != len(steps) {
				return n, fmt.Errorf("%s: job %q lists %d steps and ci.yaml's %s has %d", dir, j.Name, len(listed), key, len(steps))
			}
			for i, s := range steps {
				if !strings.HasPrefix(s.Label, "uses ") && !strings.HasPrefix(s.Label, "run ") && s.Label != listed[i].Label {
					return n, fmt.Errorf("%s: job %q step %d is %q, and ci.yaml's is %q", dir, j.Name, i+1, listed[i].Label, s.Label)
				}
				job.Steps = append(job.Steps, NativeStep{Label: s.Label, Conclusion: listed[i].Conclusion})
			}
		}
		n.Jobs = append(n.Jobs, job)
	}
	if n.singleCI {
		n.bazel, n.bazelErr = readNativeBEP(filepath.Join(dir, mergebot.BazelBEPArtifact, mergebot.BazelBEPFile))
		return n, nil
	}
	if err := readJSON(filepath.Join(dir, "ci-targets", "selection.json"), &n.Selection); err != nil {
		return n, err
	}
	if s := n.Selection; !s.Complete || s.Route != "group" || s.HeadSHA != run.HeadSHA {
		return n, fmt.Errorf("%s: selection.json is complete=%v, route %q, head %q; want a complete group selection of the run's head %q", dir, s.Complete, s.Route, s.HeadSHA, run.HeadSHA)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "untouched-verdict.txt")); err == nil {
		n.Untouched = strings.TrimSpace(string(b))
	} else if !os.IsNotExist(err) {
		return n, err
	}
	artifacts, err := filepath.Glob(filepath.Join(dir, "bazel-bep-*"))
	if err != nil {
		return n, err
	}
	slices.Sort(artifacts)
	for _, artifact := range artifacts {
		leg, err := loadLeg(artifact)
		if err != nil {
			return n, err
		}
		n.Legs = append(n.Legs, leg)
	}
	return n, nil
}

func readNativeBEP(path string) (mergebot.BazelRun, error) {
	f, err := os.Open(path)
	if err != nil {
		return mergebot.BazelRun{}, err
	}
	defer f.Close()
	run, err := mergebot.ReadBazelBEP(f)
	if err != nil {
		return mergebot.BazelRun{}, fmt.Errorf("%s: %w", path, err)
	}
	return run, nil
}

var legArtifact = regexp.MustCompile(`^bazel-bep-(test-[a-z0-9_]+)-([0-9]+)$`)

func loadLeg(dir string) (*NativeLeg, error) {
	m := legArtifact.FindStringSubmatch(filepath.Base(dir))
	if m == nil {
		return nil, fmt.Errorf("%s is no leg artifact name", dir)
	}
	leg := &NativeLeg{Job: m[1], Leg: m[2], Executed: map[string]bool{}}
	var err error
	if leg.Summaries, err = readSummaries(filepath.Join(dir, "ordinary", "bep.json")); err != nil {
		return nil, err
	}
	results := filepath.Join(dir, "ordinary", "test-results.jsonl")
	b, err := os.ReadFile(results)
	if os.IsNotExist(err) {
		return leg, nil
	}
	if err != nil {
		return nil, err
	}
	for i, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r struct {
			ID struct {
				Label string `json:"label"`
			} `json:"id"`
			Execution string `json:"execution"`
		}
		if err := json.Unmarshal(line, &r); err != nil || r.ID.Label == "" {
			return nil, fmt.Errorf("%s:%d names no label", results, i+1)
		}
		label := canonicalLabel(r.ID.Label)
		leg.Executed[label] = leg.Executed[label] || r.Execution == "executed"
	}
	return leg, nil
}

// readSummaries is each target's overall status in a leg's build events (bep.json's testSummary
// events). A line that is not JSON, a stream cut while Bazel wrote it, ends the reading there.
func readSummaries(path string) (map[string]string, error) {
	summaries := map[string]string{}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return summaries, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var e struct {
			ID struct {
				TestSummary *struct {
					Label string `json:"label"`
				} `json:"testSummary"`
			} `json:"id"`
			TestSummary *struct {
				OverallStatus string `json:"overallStatus"`
			} `json:"testSummary"`
		}
		if err := json.Unmarshal(line, &e); err != nil {
			break
		}
		if e.ID.TestSummary == nil || e.TestSummary == nil {
			continue
		}
		label := canonicalLabel(e.ID.TestSummary.Label)
		status := e.TestSummary.OverallStatus
		if prior, ok := summaries[label]; ok && prior != "PASSED" {
			status = prior
		}
		summaries[label] = status
	}
	return summaries, nil
}

// jobKey maps a GitHub job name to its ci.yaml job and leg: `<job> (<leg>)` for a matrix leg, the
// job's key or its evaluated name otherwise, or the text of its name expression where GitHub
// skipped the job before it evaluated the name.
func jobKey(w Workflow, name string) (string, string) {
	if open := strings.LastIndex(name, " ("); open > 0 && strings.HasSuffix(name, ")") {
		if job := w.Job(name[:open]); job != nil {
			return job.Key, name[open+2 : len(name)-1]
		}
	}
	for _, job := range w.Jobs {
		if job.Key == name || strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(job.Name, "${{"), "}}")) == name {
			return job.Key, ""
		}
	}
	return "", ""
}

// runnerStep says GitHub added the step to the job: its setup, its containers, an action's pre and
// post steps, and its end.
func runnerStep(name string) bool {
	switch name {
	case "Set up job", "Initialize containers", "Stop containers", "Complete job":
		return true
	}
	return strings.HasPrefix(name, "Post ") || strings.HasPrefix(name, "Pre ")
}

func canonicalLabel(label string) string {
	return strings.TrimPrefix(strings.TrimPrefix(label, "@@"), "@")
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
