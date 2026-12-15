// Package configurations reads CI's configured target populations and their native executors.
// Patterns are interpreted by Bazel; executor references identify existing workflow jobs.
package configurations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// File is the single target-membership catalog, .github/ci/configurations.json.
type File struct {
	About string `json:"about,omitempty"`
	// EvidenceAttempt is nil in a catalog that gives no run an evidence attempt.
	EvidenceAttempt *EvidenceAttempt `json:"evidence_attempt,omitempty"`
	Configurations  []Configuration  `json:"configurations"`
}

// EvidenceAttempt is the flaky-test record's evidence attempt (docs/testing/the-flaky-test-record.md):
// the flags of the second invocation in which bazel-shards runs the tests a Bazel test group failed,
// in a merge-group run, the merge bot's staging dispatch, a dispatch of a branch under one of
// Branches and the flake drill's dispatch, where a group sets no --flaky_test_attempts of its own
// and its configuration is not one of Except. The flags keep that invocation's results out of
// every cache, and its passes change no verdict.
type EvidenceAttempt struct {
	About string   `json:"about,omitempty"`
	Flags []string `json:"flags"`
	// Branches are branch-name prefixes, each ending in a slash.
	Branches []string `json:"branches"`
	// Except names the configurations that never take the attempt, each a configuration of the
	// catalog.
	Except []string `json:"except,omitempty"`
}

func (e EvidenceAttempt) validate(configurations []Configuration) error {
	if len(e.Flags) == 0 || len(e.Branches) == 0 {
		return fmt.Errorf("evidence_attempt needs flags and branches")
	}
	// The two flags keep every result of the second invocation out of every cache, so no later run
	// is served a pass of a test that failed at its key; they change no spawn's input, so the second
	// invocation's keys are the first's. Any other flag could change a key, and is refused.
	evidenceFlags := []string{"--nocache_test_results", "--noremote_upload_local_results"}
	for _, flag := range e.Flags {
		if !slices.Contains(evidenceFlags, flag) {
			return fmt.Errorf("evidence_attempt: flag %q is none of %v, which alone keep the results out of a cache and every key the first invocation's", flag, evidenceFlags)
		}
	}
	for _, required := range evidenceFlags {
		if !slices.Contains(e.Flags, required) {
			return fmt.Errorf("evidence_attempt: flags must hold %s, so no result of the second invocation reaches a cache", required)
		}
	}
	for _, branch := range e.Branches {
		if !strings.HasSuffix(branch, "/") || strings.ContainsAny(branch, "*?[ \t\r\n") || strings.HasPrefix(branch, "/") {
			return fmt.Errorf("evidence_attempt: branch prefix %q must end in a slash and hold no pattern", branch)
		}
	}
	for _, name := range e.Except {
		if !slices.ContainsFunc(configurations, func(c Configuration) bool { return c.Name == name }) {
			return fmt.Errorf("evidence_attempt: except names %q, which is no configuration of the catalog", name)
		}
	}
	return nil
}

// Configuration describes an invocation before its sorted labels are divided into dedicated legs.
// Native configurations describe graph admission only; their existing workflow runs the command.
type Configuration struct {
	Name         string       `json:"name"`
	Architecture string       `json:"architecture"`
	Command      string       `json:"command"`
	StartupFlags []string     `json:"startup_flags,omitempty"`
	Flags        []string     `json:"flags"`
	Tag          string       `json:"tag,omitempty"`
	RunUnder     string       `json:"run_under,omitempty"`
	Execution    string       `json:"execution"`
	Profile      string       `json:"profile,omitempty"`
	Executor     Executor     `json:"executor"`
	PatternSets  []PatternSet `json:"pattern_sets"`
}

// Executor names a literal source job and its concrete matrix coordinates in leg order.
// The deadline is checked against that job, not a synthetic consolidated shard job.
type Executor struct {
	Workflow        string           `json:"workflow"`
	Job             string           `json:"job"`
	Matrix          []map[string]any `json:"matrix"`
	DeadlineMinutes int              `json:"deadline_minutes"`
	Runner          string           `json:"runner"`
}

// PatternSet is ordered: a leading minus subtracts only within this set.
type PatternSet struct {
	From      string   `json:"from"`
	Patterns  []string `json:"patterns"`
	TargetTag string   `json:"target_tag,omitempty"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var sourcePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+$`)

// groupKey matches an executor job's env entry that names one of its pattern sources. The image
// build workflow names its groups BAZEL_UNIT[_<n>] because its bytes are hashed into the image
// recipes; every other executor names them CONFIGURED_GROUP[_<n>].
var groupKey = regexp.MustCompile(`^(CONFIGURED_GROUP|BAZEL_UNIT)(_[1-9][0-9]*)?$`)

// testAction runs one planned group. callerJob is how a reusable workflow passes on the ci.yaml
// job that called it.
const testAction = "./.github/actions/bazel-test"
const callerJob = "${{ inputs.job }}"

// legName ends the name of a job each of whose runs is one leg of its matrix, and matrixLeg is
// that leg (checkTestSteps).
const (
	legName   = "(leg ${{ matrix.leg }})"
	matrixLeg = "${{ matrix.leg }}"
)

// Read refuses missing, malformed and unexecutable catalogs. workflowPath is the checkout's
// ci.yaml; every configuration's own executor supplies the job and deadline to resolve.
// A pattern source the workflows do not run is refused too: the plan would admit a unit no job
// reads, so its steps would skip and ci-ok would pass with its tests never run.
func Read(path, workflowPath string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file File
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("%s: trailing JSON", path)
	}
	if len(file.Configurations) == 0 {
		return nil, fmt.Errorf("%s: no configurations", path)
	}
	if e := file.EvidenceAttempt; e != nil {
		if err := e.validate(file.Configurations); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	raw, err = os.ReadFile(workflowPath)
	if err != nil {
		return nil, err
	}
	var router struct {
		Jobs map[string]struct {
			Uses string `yaml:"uses"`
			With struct {
				Job string `yaml:"job"`
			} `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &router); err != nil {
		return nil, fmt.Errorf("%s: %w", workflowPath, err)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(workflowPath)))
	workflows := map[string]map[string]yaml.Node{}
	names := map[string]bool{}
	sources := map[string]bool{}
	for i := range file.Configurations {
		c := &file.Configurations[i]
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: configuration %q: %w", path, c.Name, err)
		}
		if names[c.Name] {
			return nil, fmt.Errorf("%s: duplicate configuration %q", path, c.Name)
		}
		names[c.Name] = true
		jobs, ok := workflows[c.Executor.Workflow]
		if !ok {
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(c.Executor.Workflow)))
			if err != nil {
				return nil, err
			}
			var workflow struct {
				Jobs map[string]yaml.Node `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				return nil, err
			}
			jobs = workflow.Jobs
			workflows[c.Executor.Workflow] = jobs
		}
		job, ok := jobs[c.Executor.Job]
		if !ok {
			return nil, fmt.Errorf("%s: executor job %s is missing", c.Name, c.Executor.Job)
		}
		if err := c.Executor.resolve(&job); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		var declared struct {
			Env map[string]yaml.Node `yaml:"env"`
		}
		if err := job.Decode(&declared); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		for _, set := range c.PatternSets {
			caller, _, _ := strings.Cut(set.From, "/")
			if router.Jobs[caller].Uses != "./"+c.Executor.Workflow {
				return nil, fmt.Errorf("%s: configuration %q: pattern source %q: %s has no job %s that calls %s", path, c.Name, set.From, workflowPath, caller, c.Executor.Workflow)
			}
			named := false
			for key, value := range declared.Env {
				named = named || groupKey.MatchString(key) && value.Kind == yaml.ScalarNode && value.Value == set.From
			}
			if !named {
				return nil, fmt.Errorf("%s: configuration %q: pattern source %q: executor job %s of %s names it in no CONFIGURED_GROUP or BAZEL_UNIT entry", path, c.Name, set.From, c.Executor.Job, c.Executor.Workflow)
			}
			sources[set.From] = true
		}
	}
	for _, workflow := range slices.Sorted(maps.Keys(workflows)) {
		var callers []string
		for _, job := range router.Jobs {
			if job.Uses == "./"+workflow {
				callers = append(callers, job.With.Job)
			}
		}
		slices.Sort(callers)
		if err := checkTestSteps(workflow, workflows[workflow], callers, sources); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return &file, nil
}

// checkTestSteps refuses a bazel-test step whose <job>/<unit> is no pattern source: the plan never
// admits it, so the step would skip. A reusable workflow's ${{ inputs.job }} stands for the with.job
// of each ci.yaml job that calls it (callers). The workflow's own conditions choose which caller
// runs which unit, so one caller's source suffices.
//
// It also refuses a job named for a leg whose bazel-test steps upload under another leg: the daily
// reading of the flaky-test record reads, of a failed job named "... (leg N)", only the bazel-bep
// artifacts of leg N (ci-test-results collect), so such a job must be named
// "... (leg ${{ matrix.leg }})" and pass leg: ${{ matrix.leg }} to each bazel-test step.
func checkTestSteps(workflow string, jobs map[string]yaml.Node, callers []string, sources map[string]bool) error {
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		node := jobs[id]
		var job struct {
			Name  string `yaml:"name"`
			Steps []struct {
				Uses string `yaml:"uses"`
				With struct {
					Job  string `yaml:"job"`
					Unit string `yaml:"unit"`
					Leg  string `yaml:"leg"`
				} `yaml:"with"`
			} `yaml:"steps"`
		}
		if err := node.Decode(&job); err != nil {
			return fmt.Errorf("%s: job %s: %w", workflow, id, err)
		}
		legNamed := strings.HasSuffix(job.Name, legName)
		if !legNamed && strings.Contains(job.Name, "(leg ") {
			return fmt.Errorf("%s: job %s: name %q names a leg but does not end %q", workflow, id, job.Name, legName)
		}
		for _, step := range job.Steps {
			if step.Uses != testAction {
				continue
			}
			if legNamed && step.With.Leg != matrixLeg {
				return fmt.Errorf("%s: job %s: named for its leg, but a bazel-test step passes leg %q, not %s", workflow, id, step.With.Leg, matrixLeg)
			}
			if step.Uses != testAction {
				continue
			}
			unit := step.With.Unit
			if strings.Contains(unit, "${{") {
				return fmt.Errorf("%s: job %s: bazel-test unit %q is not literal", workflow, id, unit)
			}
			names := []string{step.With.Job}
			if step.With.Job == callerJob {
				names = callers
			} else if strings.Contains(step.With.Job, "${{") {
				return fmt.Errorf("%s: job %s: bazel-test job %q is neither literal nor %s", workflow, id, step.With.Job, callerJob)
			}
			candidates := make([]string, len(names))
			for i, name := range names {
				candidates[i] = name + "/" + unit
			}
			if !slices.ContainsFunc(candidates, func(source string) bool { return sources[source] }) {
				return fmt.Errorf("%s: job %s: bazel-test source %s (job %q) is no pattern set's from", workflow, id, strings.Join(candidates, " or "), step.With.Job)
			}
		}
	}
	return nil
}

func (c Configuration) validate() error {
	if !namePattern.MatchString(c.Name) {
		return fmt.Errorf("invalid name")
	}
	if c.Architecture != "x86-64" && c.Architecture != "arm64" {
		return fmt.Errorf("invalid architecture %q", c.Architecture)
	}
	if c.Command != "test" && c.Command != "build" {
		return fmt.Errorf("invalid command %q", c.Command)
	}
	if c.Execution != "bazel" && c.Execution != "native" {
		return fmt.Errorf("execution must be bazel or native")
	}
	// drill: a configuration the planner admits only in the dispatch that names its caller
	// (eventScope), never in another run, so a target that fails on purpose fails no other run.
	if !slices.Contains([]string{"", "pull-request", "full", "drill"}, c.Profile) {
		return fmt.Errorf("invalid profile %q", c.Profile)
	}
	if c.Tag != "" && (!slices.Contains([]string{"memory", "multiprocess", "serverchange", "natslive", "twobuild"}, c.Tag) || c.Command != "test") {
		return fmt.Errorf("invalid tagged test mode %q", c.Tag)
	}
	for _, flag := range append(slices.Clone(c.StartupFlags), c.Flags...) {
		if strings.Contains(flag, "${{") || strings.ContainsAny(flag, "\r\n") {
			return fmt.Errorf("nonliteral flag %q", flag)
		}
		if c.Tag != "" && strings.HasPrefix(flag, "--test_filter") {
			return fmt.Errorf("tagged filter must be computed, not declared")
		}
	}
	if strings.Contains(c.RunUnder, "${{") {
		return fmt.Errorf("nonliteral run_under")
	}
	if len(c.PatternSets) == 0 {
		return fmt.Errorf("no pattern sets")
	}
	for _, set := range c.PatternSets {
		if !sourcePattern.MatchString(set.From) {
			return fmt.Errorf("invalid pattern source %q", set.From)
		}
		if len(set.Patterns) == 0 || strings.HasPrefix(set.Patterns[0], "-") {
			return fmt.Errorf("%s: no positive initial pattern", set.From)
		}
		if set.TargetTag != "" && !namePattern.MatchString(set.TargetTag) {
			return fmt.Errorf("invalid exact target tag %q", set.TargetTag)
		}
		for _, p := range set.Patterns {
			if !strings.HasPrefix(strings.TrimPrefix(p, "-"), "//") || strings.ContainsAny(p, " \t\r\n") {
				return fmt.Errorf("invalid pattern %q", p)
			}
		}
	}
	e := c.Executor
	if !strings.HasPrefix(e.Workflow, ".github/workflows/") || filepath.Clean(e.Workflow) != e.Workflow || e.Job == "" || e.DeadlineMinutes < 1 || len(e.Matrix) == 0 {
		return fmt.Errorf("incomplete executor reference")
	}
	return nil
}

func (e Executor) resolve(node *yaml.Node) error {
	var job struct {
		Timeout  yaml.Node `yaml:"timeout-minutes"`
		Runner   string    `yaml:"runs-on"`
		Strategy struct {
			Matrix yaml.Node `yaml:"matrix"`
		} `yaml:"strategy"`
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("executor job must be a mapping")
	}
	if err := node.Decode(&job); err != nil {
		return err
	}
	minutes := 360 // GitHub's default for jobs that omit timeout-minutes.
	if job.Timeout.Kind != 0 {
		n, err := strconv.Atoi(job.Timeout.Value)
		if err != nil || job.Timeout.Tag != "!!int" || n < 1 {
			return fmt.Errorf("executor deadline must be literal positive minutes")
		}
		minutes = n
	}
	if e.DeadlineMinutes != minutes {
		return fmt.Errorf("executor deadline is %d minutes, workflow declares %d", e.DeadlineMinutes, minutes)
	}
	var matrix map[string]any
	if job.Strategy.Matrix.Kind != 0 {
		if err := job.Strategy.Matrix.Decode(&matrix); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, coordinates := range e.Matrix {
		key, _ := json.Marshal(coordinates)
		if seen[string(key)] {
			return fmt.Errorf("duplicate executor coordinates %s", key)
		}
		seen[string(key)] = true
		for axis, value := range coordinates {
			declared := matrix[axis]
			if expression, ok := declared.(string); ok && strings.Contains(expression, "${{") &&
				(strings.Contains(expression, ".outputs.bazel_units") || strings.Contains(expression, ".outputs.pull_request_legs")) {
				// The executor's matrix reads its admission from the plan. Literal source
				// coordinates stay in the catalog; the placement reader validates the projection.
				continue
			}
			values, ok := declared.([]any)
			if !ok {
				return fmt.Errorf("executor axis %s is missing or nonliteral", axis)
			}
			found := false
			for _, candidate := range values {
				found = found || fmt.Sprint(candidate) == fmt.Sprint(value)
			}
			if !found {
				return fmt.Errorf("executor coordinate %s=%v is absent", axis, value)
			}
		}
		runner := job.Runner
		for axis, value := range coordinates {
			runner = strings.ReplaceAll(runner, "${{ matrix."+axis+" }}", fmt.Sprint(value))
		}
		if runner != e.Runner {
			return fmt.Errorf("executor runner %q does not resolve to %q", job.Runner, e.Runner)
		}
	}
	return nil
}

// Patterns flattens sets only for consumers that read directories (such as tagged Go filters).
// Use Expression for target membership so one set's subtraction cannot remove another's targets.
func (c Configuration) Patterns() []string {
	var out []string
	for _, set := range c.PatternSets {
		out = append(out, set.Patterns...)
	}
	return out
}

// NamedLabels identifies explicit positive labels; wildcards do not opt manual targets in.
func (c Configuration) NamedLabels() map[string]bool {
	named := map[string]bool{}
	for _, set := range c.PatternSets {
		for _, p := range set.Patterns {
			if strings.HasPrefix(p, "-") || strings.Contains(p, "...") {
				continue
			}
			pkg, target, ok := strings.Cut(p, ":")
			if !ok {
				target = pkg[strings.LastIndex(pkg, "/")+1:]
			}
			if !slices.Contains([]string{"all", "*", "all-targets", ""}, target) {
				named[pkg+":"+target] = true
			}
		}
	}
	return named
}

// Expression joins independently ordered sets, optionally restricting exact target tags.
func (c Configuration) Expression() string {
	sets := make([]string, len(c.PatternSets))
	for i, set := range c.PatternSets {
		sets[i] = setExpression(set.Patterns)
		if set.TargetTag != "" {
			sets[i] = `attr(tags, "[\[ ]` + set.TargetTag + `[,\]]", ` + sets[i] + `)`
		}
	}
	union := strings.Join(sets, " + ")
	if c.Command == "test" {
		return "tests(" + union + ")"
	}
	return union
}

func setExpression(patterns []string) string {
	text := ""
	for _, p := range patterns {
		op := "+"
		if strings.HasPrefix(p, "-") {
			op, p = "-", p[1:]
		}
		quoted, _ := json.Marshal(p)
		if text == "" {
			text = string(quoted)
		} else {
			text = "(" + text + " " + op + " " + string(quoted) + ")"
		}
	}
	return text
}
