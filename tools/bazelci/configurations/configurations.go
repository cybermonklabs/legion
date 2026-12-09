// Package configurations reads the required build and test configurations of ci.yaml.
// bazel-shards plans their targets. bazel-tags checks the Go files those targets compile.
package configurations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// File is .github/ci/configurations.json. The bazel-shards package doc describes its fields.
type File struct {
	About          string            `json:"about,omitempty"`
	HeldBackSuites map[string]string `json:"held_back_suites,omitempty"`
	Configurations []Configuration   `json:"configurations"`
}

// Configuration describes one required build or test invocation before its targets are split.
type Configuration struct {
	Name         string `json:"name"`
	Architecture string `json:"architecture"`
	Job          string `json:"job"`
	BrowserJob   string `json:"browser_job,omitempty"`
	// Entry names the shard entry that runs this configuration whole, apart from the numbered
	// <architecture>-<n> entries. Configurations may share an entry on the same architecture.
	Entry        string   `json:"entry,omitempty"`
	Command      string   `json:"command"`
	StartupFlags []string `json:"startup_flags,omitempty"`
	Flags        []string `json:"flags"`
	Tag          string   `json:"tag,omitempty"`
	RunUnder     string   `json:"run_under,omitempty"`
	// GitReads is what the configuration's tests read of git that a depth-1 checkout lacks, each
	// one of gitReads once. Each group of the configuration in the shard plan carries it, and
	// ci.yaml's history step reads it there.
	GitReads []string `json:"git_reads,omitempty"`
	// Restores is what the configuration's tests read of the Actions caches that ci.yaml's shard
	// job restores only where its entry asks, each one of restores once, on a shard configuration.
	// Each shard entry of the plan that holds a group of the configuration carries it, and the
	// shard job reads it there.
	Restores []string `json:"restores,omitempty"`
	// DatabaseSkips names the database skip report of bazel-shards report-skips that counts the
	// skips of the configuration's Go tests: one of DatabaseSkipReports, on one shard
	// configuration.
	DatabaseSkips string       `json:"database_skips,omitempty"`
	PatternSets   []PatternSet `json:"pattern_sets"`
}

// PatternSet is one set of target patterns, read left to right. A leading - subtracts.
type PatternSet struct {
	From     string   `json:"from"`
	Patterns []string `json:"patterns"`
	// TargetTag restricts this build set to Bazel targets with this exact tag.
	// Querying the declared graph includes new generated targets without a second label list.
	TargetTag string `json:"target_tag,omitempty"`
	// FullRunsOnly leaves the set out of the plan of every pull request, a trusted approval's
	// included: only a full run requests it. A lane enables a held-back suite's sets on a pull
	// request, so such a set is never full-runs-only.
	FullRunsOnly bool `json:"full_runs_only,omitempty"`
	// DispatchAdmission makes the set's tests part of the Dispatch compatibility suite, which the
	// plan records whole as its dispatch_admission evidence, whatever the run requests.
	DispatchAdmission bool `json:"dispatch_admission,omitempty"`
	// Quality marks the set as a quality candidate: of the targets CI requests, a consumer that
	// runs quality checks treats this set's as such candidates. It selects no work: CI requests
	// the set, and Expression and NamedLabels read it, whether or not it is marked. An unmarked
	// set, false or omitted, is only not claimed as quality; it is never a set a consumer may
	// leave out of the fast checks CI requires.
	Quality bool `json:"quality,omitempty"`
}

// tags are the build tags whose tests a configuration may run alone.
// Each has a configuration of the same name in .bazelrc.
var tags = []string{"memory", "multiprocess", "serverchange", "natslive", "twobuild"}

// gitReads are what a configuration's git_reads may name, each of which ci.yaml's history step
// (.github/scripts/ci-entry-history.sh) gets before Bazel runs: order, the checked-out commit's
// whole history and main's, which the daemon API's contract entries' merge order reads; and
// stamp, that order as scripts/daemon-contract-order.sh --stamp prints it from the history order
// fetches, which the step writes as its output stamp.
var gitReads = []string{"order", "stamp"}

// restores are what a configuration's restores may name, each an Actions cache restore that
// ci.yaml's shard job runs only where its entry carries it: airlock-fuzz, the airlock model's Go
// fuzz corpus, which //tests/models:airlock_ci_test copies in through @airlock_fuzz_corpus and the
// job restores before Bazel runs.
// The job reads the restore off its matrix entry, not the plan's groups: its setup step runs
// before it downloads the plan.
var restores = []string{"airlock-fuzz"}

// The database skip reports of bazel-shards report-skips, each the value of database_skips on
// the shard configuration whose Go test logs it reads.
const (
	// BrokerSkips counts the broker, broker command and hold-record packages.
	BrokerSkips = "broker"
	// DispatchAPISkips counts the Dispatch API's package.
	DispatchAPISkips = "dispatch-api"
)

// DatabaseSkipReports are what a configuration's database_skips may name.
var DatabaseSkipReports = []string{BrokerSkips, DispatchAPISkips}

var configurationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var laneName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// numberedEntry is the name of a shard entry the plan numbers: <architecture>-<n>.
var numberedEntry = regexp.MustCompile(`^(x86-64|arm64)-[0-9]+$`)

// RefusalKind identifies why Read refused its input, independently of the diagnostic text.
type RefusalKind string

const (
	UnreadableConfigurations  RefusalKind = "unreadable-configurations"
	MalformedConfigurations   RefusalKind = "malformed-configurations"
	UnreadableWorkflow        RefusalKind = "unreadable-workflow"
	MalformedWorkflow         RefusalKind = "malformed-workflow"
	InvalidShardJob           RefusalKind = "invalid-shard-job"
	InvalidShardTimeout       RefusalKind = "invalid-shard-timeout"
	ShardTimeoutOverflow      RefusalKind = "shard-timeout-overflow"
	NoConfigurations          RefusalKind = "no-configurations"
	InvalidHeldBackSuite      RefusalKind = "invalid-held-back-suite"
	InvalidLane               RefusalKind = "invalid-lane"
	DuplicateConfiguration    RefusalKind = "duplicate-configuration"
	DuplicateDatabaseSkips    RefusalKind = "duplicate-database-skips"
	HeldBackFullRunsOnly      RefusalKind = "held-back-full-runs-only"
	ConflictingArchitecture   RefusalKind = "conflicting-architecture"
	InvalidName               RefusalKind = "invalid-name"
	InvalidArchitecture       RefusalKind = "invalid-architecture"
	InvalidBrowserJob         RefusalKind = "invalid-browser-job"
	UnexpectedBrowserJob      RefusalKind = "unexpected-browser-job"
	InvalidJob                RefusalKind = "invalid-job"
	UnexpectedEntry           RefusalKind = "unexpected-entry"
	InvalidEntry              RefusalKind = "invalid-entry"
	NumberedEntry             RefusalKind = "numbered-entry"
	InvalidCommand            RefusalKind = "invalid-command"
	InvalidTag                RefusalKind = "invalid-tag"
	TagWithoutTest            RefusalKind = "tag-without-test"
	TagWithTestFilter         RefusalKind = "tag-with-test-filter"
	InvalidGitRead            RefusalKind = "invalid-git-read"
	DuplicateGitRead          RefusalKind = "duplicate-git-read"
	StampWithoutOrder         RefusalKind = "stamp-without-order"
	InvalidRestore            RefusalKind = "invalid-restore"
	DuplicateRestore          RefusalKind = "duplicate-restore"
	RestoreOutsideShard       RefusalKind = "restore-outside-shard"
	InvalidDatabaseSkips      RefusalKind = "invalid-database-skips"
	DatabaseSkipsOutsideShard RefusalKind = "database-skips-outside-shard"
	WorkflowExpression        RefusalKind = "workflow-expression"
	InvalidTestTimeout        RefusalKind = "invalid-test-timeout"
	TestTimeoutAtDeadline     RefusalKind = "test-timeout-at-deadline"
	MissingTestTimeout        RefusalKind = "missing-test-timeout"
	NoTargets                 RefusalKind = "no-targets"
	MissingPatternSource      RefusalKind = "missing-pattern-source"
	NoPatterns                RefusalKind = "no-patterns"
	TargetTagWithoutBuild     RefusalKind = "target-tag-without-build"
	InvalidTargetTag          RefusalKind = "invalid-target-tag"
	EmptyPattern              RefusalKind = "empty-pattern"
	LeadingSubtraction        RefusalKind = "leading-subtraction"
)

// Refusal is a Read failure, available through errors.As even when wrapped.
// Path names the input file; Configuration names the refused configuration, if any.
// Field uses the input's field name (dot-separated within a pattern set), and Value
// holds the offending value, or is empty when the field is absent or has no scalar value.
// PatternSet is the set's from value, when relevant.
// DeadlineSeconds is the computed shard deadline for test-timeout refusals, or zero.
// Error keeps the existing diagnostic text; callers should inspect these fields, not parse it.
type Refusal struct {
	Kind            RefusalKind
	Path            string
	Configuration   string
	Field           string
	Value           string
	PatternSet      string
	DeadlineSeconds int
	err             error
}

func (r *Refusal) Error() string { return r.err.Error() }

// Unwrap preserves the underlying file or decoding error, when present.
func (r *Refusal) Unwrap() error { return r.err }

// Read reads the configuration file and the workflow's shard timeout, and refuses a configuration
// the plan cannot run as written. Each error contains a *Refusal, accessible with errors.As.
func Read(path, workflowPath string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &Refusal{Kind: UnreadableConfigurations, Path: path, err: err}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file File
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, &Refusal{Kind: MalformedConfigurations, Path: path, err: err})
	}
	shardJobSeconds, refusal := readShardJobSeconds(workflowPath)
	if refusal != nil {
		refusal.Path = workflowPath
		return nil, fmt.Errorf("%s: %w", workflowPath, refusal)
	}
	if err := file.validate(shardJobSeconds); err != nil {
		err.Path = path
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &file, nil
}

// readShardJobSeconds reads the shard job's deadline from a literal whole number of minutes.
func readShardJobSeconds(path string) (int, *Refusal) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, &Refusal{Kind: UnreadableWorkflow, err: err}
	}
	var workflow struct {
		Jobs struct {
			Shard yaml.Node `yaml:"shard"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		return 0, &Refusal{Kind: MalformedWorkflow, err: err}
	}
	shard := &workflow.Jobs.Shard
	if shard.Kind != yaml.MappingNode {
		return 0, &Refusal{Kind: InvalidShardJob, Field: "jobs.shard", Value: shard.Value, err: fmt.Errorf("jobs.shard must be a mapping")}
	}
	var job struct {
		TimeoutMinutes yaml.Node `yaml:"timeout-minutes"`
	}
	if err := shard.Decode(&job); err != nil {
		return 0, &Refusal{Kind: MalformedWorkflow, Field: "jobs.shard", err: err}
	}
	timeout := &job.TimeoutMinutes
	minutes, err := strconv.ParseUint(timeout.Value, 10, 64)
	if timeout.Kind != yaml.ScalarNode || timeout.Tag != "!!int" ||
		timeout.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 ||
		err != nil || minutes == 0 || strings.HasPrefix(timeout.Value, "0") {
		return 0, &Refusal{Kind: InvalidShardTimeout, Field: "jobs.shard.timeout-minutes", Value: timeout.Value, err: fmt.Errorf("jobs.shard.timeout-minutes must be a positive base-10 whole number")}
	}
	if minutes > math.MaxInt/60 {
		return 0, &Refusal{Kind: ShardTimeoutOverflow, Field: "jobs.shard.timeout-minutes", Value: timeout.Value, err: fmt.Errorf("jobs.shard.timeout-minutes is too large to express in seconds")}
	}
	return int(minutes) * 60, nil
}

func (f *File) validate(shardJobSeconds int) *Refusal {
	if len(f.Configurations) == 0 {
		return &Refusal{Kind: NoConfigurations, Field: "configurations", err: fmt.Errorf("it holds no configuration")}
	}
	for suite, lane := range f.HeldBackSuites {
		if !configurationName.MatchString(suite) {
			return &Refusal{Kind: InvalidHeldBackSuite, Field: "held_back_suites", Value: suite, err: fmt.Errorf("held-back suite %q is no source-job name of lower-case letters, digits and dashes", suite)}
		}
		if !laneName.MatchString(lane) {
			return &Refusal{Kind: InvalidLane, Field: "held_back_suites", Value: lane, err: fmt.Errorf("held-back suite %q names the lane %q, which must start with a lower-case letter and hold lower-case letters, digits and underscores", suite, lane)}
		}
	}
	names := map[string]bool{}
	// The configuration each database skip report reads.
	skipReports := map[string]string{}
	// One runner runs each browser or lint job, and each shard entry a configuration names.
	jobArchitecture := map[string]string{}
	for _, c := range f.Configurations {
		if err := c.validate(shardJobSeconds); err != nil {
			err.Configuration = c.Name
			err.err = fmt.Errorf("configuration %q %w", c.Name, err.err)
			return err
		}
		if names[c.Name] {
			return &Refusal{Kind: DuplicateConfiguration, Configuration: c.Name, Field: "name", Value: c.Name, err: fmt.Errorf("two configurations are named %q", c.Name)}
		}
		names[c.Name] = true
		if c.DatabaseSkips != "" {
			if other, ok := skipReports[c.DatabaseSkips]; ok {
				return &Refusal{Kind: DuplicateDatabaseSkips, Configuration: c.Name, Field: "database_skips", Value: c.DatabaseSkips, err: fmt.Errorf("configurations %q and %q both name the database skip report %q, which reads the Go test logs of one configuration", other, c.Name, c.DatabaseSkips)}
			}
			skipReports[c.DatabaseSkips] = c.Name
		}
		for _, set := range c.PatternSets {
			job, _, _ := strings.Cut(set.From, "/")
			if lane := f.HeldBackSuites[job]; set.FullRunsOnly && lane != "" {
				return &Refusal{Kind: HeldBackFullRunsOnly, Configuration: c.Name, Field: "pattern_sets.full_runs_only", Value: "true", PatternSet: set.From, err: fmt.Errorf("configuration %q has the pattern set of %s, which is full_runs_only and of the held-back suite %s: lane:%s would enable on a pull request a set that no pull request requests", c.Name, set.From, job, lane)}
			}
		}
		job := c.Job
		switch {
		case c.Job == "browser":
			job = c.BrowserJob
		case c.Entry != "":
			job = "shard (" + c.Entry + ")"
		case c.Job == "shard":
			continue
		}
		if arch, ok := jobArchitecture[job]; ok && arch != c.Architecture {
			return &Refusal{Kind: ConflictingArchitecture, Configuration: c.Name, Field: "architecture", Value: c.Architecture, err: fmt.Errorf("configuration %q runs on %s in the job %s, whose other configurations run on %s: one runner runs that job", c.Name, c.Architecture, job, arch)}
		}
		jobArchitecture[job] = c.Architecture
	}
	return nil
}

func (c Configuration) validate(shardJobSeconds int) *Refusal {
	if !configurationName.MatchString(c.Name) {
		return &Refusal{Kind: InvalidName, Field: "name", Value: c.Name, err: fmt.Errorf("is no name of lower-case letters, digits and dashes")}
	}
	if c.Architecture != "x86-64" && c.Architecture != "arm64" {
		return &Refusal{Kind: InvalidArchitecture, Field: "architecture", Value: c.Architecture, err: fmt.Errorf("names the architecture %q, and a configuration runs on x86-64 or arm64", c.Architecture)}
	}
	switch c.Job {
	case "browser":
		switch c.BrowserJob {
		case "alone", "multiprocess", "embedder", "visual":
		default:
			return &Refusal{Kind: InvalidBrowserJob, Field: "browser_job", Value: c.BrowserJob, err: fmt.Errorf("names the browser job %q, which is none of alone, multiprocess, embedder, visual", c.BrowserJob)}
		}
	case "shard", "lint":
		if c.BrowserJob != "" {
			return &Refusal{Kind: UnexpectedBrowserJob, Field: "browser_job", Value: c.BrowserJob, err: fmt.Errorf("names the browser job %q and runs in the job %s", c.BrowserJob, c.Job)}
		}
	default:
		return &Refusal{Kind: InvalidJob, Field: "job", Value: c.Job, err: fmt.Errorf("names the job %q, which is none of shard, browser and lint", c.Job)}
	}
	if c.Entry != "" {
		if c.Job != "shard" {
			return &Refusal{Kind: UnexpectedEntry, Field: "entry", Value: c.Entry, err: fmt.Errorf("names the entry %q and runs in the job %s: only a shard configuration names its entry", c.Entry, c.Job)}
		}
		if !configurationName.MatchString(c.Entry) {
			return &Refusal{Kind: InvalidEntry, Field: "entry", Value: c.Entry, err: fmt.Errorf("names the entry %q, which is no name of lower-case letters, digits and dashes", c.Entry)}
		}
		if numberedEntry.MatchString(c.Entry) {
			return &Refusal{Kind: NumberedEntry, Field: "entry", Value: c.Entry, err: fmt.Errorf("names the entry %q, the name of a numbered shard entry (<architecture>-<n>), over which the plan splits the other shard configurations' labels", c.Entry)}
		}
	}
	if c.Command != "test" && c.Command != "build" {
		return &Refusal{Kind: InvalidCommand, Field: "command", Value: c.Command, err: fmt.Errorf("runs bazel %q, and a configuration runs test or build", c.Command)}
	}
	if c.Tag != "" {
		if !slices.Contains(tags, c.Tag) {
			return &Refusal{Kind: InvalidTag, Field: "tag", Value: c.Tag, err: fmt.Errorf("names the tag %q, which is none of %s", c.Tag, strings.Join(tags, ", "))}
		}
		if c.Command != "test" {
			return &Refusal{Kind: TagWithoutTest, Field: "tag", Value: c.Tag, err: fmt.Errorf("names the tag %q and runs bazel build, which runs no test to filter", c.Tag)}
		}
		for _, flag := range c.Flags {
			if strings.HasPrefix(flag, "--test_filter") {
				return &Refusal{Kind: TagWithTestFilter, Field: "flags", Value: flag, err: fmt.Errorf("names the tag %q and the flag %s: the tag's filter is computed, never written", c.Tag, flag)}
			}
		}
	}
	for i, read := range c.GitReads {
		if !slices.Contains(gitReads, read) {
			return &Refusal{Kind: InvalidGitRead, Field: "git_reads", Value: read, err: fmt.Errorf("names the git read %q, which is none of %s", read, strings.Join(gitReads, ", "))}
		}
		if slices.Contains(c.GitReads[:i], read) {
			return &Refusal{Kind: DuplicateGitRead, Field: "git_reads", Value: read, err: fmt.Errorf("names the git read %q twice", read)}
		}
	}
	if slices.Contains(c.GitReads, "stamp") && !slices.Contains(c.GitReads, "order") {
		return &Refusal{Kind: StampWithoutOrder, Field: "git_reads", Value: "stamp", err: fmt.Errorf("names the git read stamp and not order: the stamp reads the merge-order history that order fetches, which a depth-1 checkout lacks")}
	}
	for i, restore := range c.Restores {
		if !slices.Contains(restores, restore) {
			return &Refusal{Kind: InvalidRestore, Field: "restores", Value: restore, err: fmt.Errorf("names the restore %q, which is none of %s", restore, strings.Join(restores, ", "))}
		}
		if slices.Contains(c.Restores[:i], restore) {
			return &Refusal{Kind: DuplicateRestore, Field: "restores", Value: restore, err: fmt.Errorf("names the restore %q twice", restore)}
		}
		if c.Job != "shard" {
			return &Refusal{Kind: RestoreOutsideShard, Field: "restores", Value: restore, err: fmt.Errorf("names the restore %q and runs in the job %s: only the shard job reads an entry's restores", restore, c.Job)}
		}
	}
	if c.DatabaseSkips != "" {
		if !slices.Contains(DatabaseSkipReports, c.DatabaseSkips) {
			return &Refusal{Kind: InvalidDatabaseSkips, Field: "database_skips", Value: c.DatabaseSkips, err: fmt.Errorf("names the database skip report %q, which is none of %s", c.DatabaseSkips, strings.Join(DatabaseSkipReports, ", "))}
		}
		if c.Job != "shard" {
			return &Refusal{Kind: DatabaseSkipsOutsideShard, Field: "database_skips", Value: c.DatabaseSkips, err: fmt.Errorf("names the database skip report %q and runs in the job %s: report-skips reads the shard jobs' results alone", c.DatabaseSkips, c.Job)}
		}
	}
	for _, word := range c.StartupFlags {
		if strings.Contains(word, "${{") {
			return &Refusal{Kind: WorkflowExpression, Field: "startup_flags", Value: word, err: fmt.Errorf("has %q, which takes its value from the workflow at run time: a configuration's flags are the same in every run", word)}
		}
	}
	for _, word := range c.Flags {
		if strings.Contains(word, "${{") {
			return &Refusal{Kind: WorkflowExpression, Field: "flags", Value: word, err: fmt.Errorf("has %q, which takes its value from the workflow at run time: a configuration's flags are the same in every run", word)}
		}
	}
	if strings.Contains(c.RunUnder, "${{") {
		return &Refusal{Kind: WorkflowExpression, Field: "run_under", Value: c.RunUnder, err: fmt.Errorf("has %q, which takes its value from the workflow at run time: a configuration's flags are the same in every run", c.RunUnder)}
	}
	if c.Job == "shard" {
		stated := false
		for _, flag := range c.Flags {
			value, ok := strings.CutPrefix(flag, "--test_timeout=")
			if !ok {
				continue
			}
			stated = true
			for field := range strings.SplitSeq(value, ",") {
				seconds, err := strconv.Atoi(field)
				if err != nil {
					return &Refusal{Kind: InvalidTestTimeout, Field: "flags", Value: flag, DeadlineSeconds: shardJobSeconds, err: fmt.Errorf("has %s, whose seconds are no whole number", flag)}
				}
				if seconds >= shardJobSeconds {
					return &Refusal{Kind: TestTimeoutAtDeadline, Field: "flags", Value: flag, DeadlineSeconds: shardJobSeconds, err: fmt.Errorf("has %s and runs in the job shard, which ends at %d seconds (its timeout-minutes): a shard configuration's --test_timeout is under that, so Bazel ends a hung test before the job ends", flag, shardJobSeconds)}
				}
			}
		}
		if !stated {
			return &Refusal{Kind: MissingTestTimeout, Field: "flags", DeadlineSeconds: shardJobSeconds, err: fmt.Errorf("runs in the job shard and states no --test_timeout: a shard configuration states one whose every value is under the job's %d seconds (its timeout-minutes)", shardJobSeconds)}
		}
	}
	if len(c.PatternSets) == 0 {
		return &Refusal{Kind: NoTargets, Field: "pattern_sets", err: fmt.Errorf("names no target")}
	}
	for _, set := range c.PatternSets {
		if set.From == "" {
			return &Refusal{Kind: MissingPatternSource, Field: "pattern_sets.from", err: fmt.Errorf("has a pattern set that does not say where it is from")}
		}
		if len(set.Patterns) == 0 {
			return &Refusal{Kind: NoPatterns, Field: "pattern_sets.patterns", PatternSet: set.From, err: fmt.Errorf("has the pattern set of %s, which holds no pattern", set.From)}
		}
		if set.TargetTag != "" {
			if c.Command != "build" {
				return &Refusal{Kind: TargetTagWithoutBuild, Field: "pattern_sets.target_tag", Value: set.TargetTag, PatternSet: set.From, err: fmt.Errorf("has target_tag in the set of %s but does not run build", set.From)}
			}
			if !configurationName.MatchString(set.TargetTag) {
				return &Refusal{Kind: InvalidTargetTag, Field: "pattern_sets.target_tag", Value: set.TargetTag, PatternSet: set.From, err: fmt.Errorf("has invalid target_tag %q in the set of %s", set.TargetTag, set.From)}
			}
		}
		for i, pattern := range set.Patterns {
			if pattern == "" || pattern == "-" {
				return &Refusal{Kind: EmptyPattern, Field: "pattern_sets.patterns", Value: pattern, PatternSet: set.From, err: fmt.Errorf("has an empty pattern in the set of %s", set.From)}
			}
			if i == 0 && strings.HasPrefix(pattern, "-") {
				return &Refusal{Kind: LeadingSubtraction, Field: "pattern_sets.patterns", Value: pattern, PatternSet: set.From, err: fmt.Errorf("starts the set of %s with %s, a subtraction from nothing", set.From, pattern)}
			}
		}
	}
	return nil
}

// Patterns returns every pattern of the configuration, in order.
func (c Configuration) Patterns() []string {
	var out []string
	for _, set := range c.PatternSets {
		out = append(out, set.Patterns...)
	}
	return out
}

// NamedLabels returns the positive, non-wildcard labels in the configuration's patterns.
// A manual target runs only where a pattern names it, not where a wildcard alone matches it.
func (c Configuration) NamedLabels() map[string]bool {
	named := map[string]bool{}
	for _, set := range c.PatternSets {
		for _, pattern := range set.Patterns {
			if strings.HasPrefix(pattern, "-") || strings.Contains(pattern, "...") {
				continue
			}
			pkg, name, found := strings.Cut(pattern, ":")
			if !found {
				name = pkg[strings.LastIndex(pkg, "/")+1:]
			}
			switch name {
			case "all", "*", "all-targets", "":
				continue
			}
			named[pkg+":"+name] = true
		}
	}
	return named
}

// Expression returns the union of the pattern sets, with tests() for a test configuration.
func (c Configuration) Expression() string {
	sets := make([]string, len(c.PatternSets))
	for i, set := range c.PatternSets {
		sets[i] = setExpression(set.Patterns)
		if set.TargetTag != "" {
			pattern := `[\[ ]` + set.TargetTag + `[,\]]`
			sets[i] = `attr(tags, "` + pattern + `", ` + sets[i] + `)`
		}
	}
	union := strings.Join(sets, " + ")
	if c.Command == "test" {
		return "tests(" + union + ")"
	}
	return union
}

// setExpression reads one set's patterns left to right, as the Bazel command line does.
// Parentheses keep each set whole when a configuration joins several sets.
func setExpression(patterns []string) string {
	text := ""
	for _, pattern := range patterns {
		op, word := "+", pattern
		if strings.HasPrefix(pattern, "-") {
			op, word = "-", pattern[1:]
		}
		quoted, _ := json.Marshal(word)
		if text == "" {
			text = string(quoted)
		} else {
			text = fmt.Sprintf("(%s %s %s)", text, op, quoted)
		}
	}
	return text
}
