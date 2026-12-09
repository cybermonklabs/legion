package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// shardPlan is the file plan writes: the package doc says what each field is.
type shardPlan struct {
	Head string `json:"head"`
	// CIBaseSHA is the base of a plan that has one; a local plan with no base leaves it out and
	// holds Comparison instead.
	CIBaseSHA string `json:"ci_base_sha,omitempty"`
	// Comparison is {"kind":"none","commit":null} in a local plan with no base, and absent from a
	// plan with one, so a plan with a base keeps the bytes the deployed readers read.
	Comparison *comparison `json:"comparison,omitempty"`
	// NoBaseConfigurations names, sorted, each configuration whose groups carry the no-base fact.
	NoBaseConfigurations []string           `json:"no_base_configurations,omitempty"`
	RegistryMode         string             `json:"registry_mode"`
	TwoBuildsPrevious    *previousBuild     `json:"two_builds_previous,omitempty"`
	DispatchAdmission    *dispatchAdmission `json:"dispatch_admission,omitempty"`
	QuerySeconds         float64            `json:"query_seconds"`
	Shard                []entry            `json:"shard"`
	Browser              []entry            `json:"browser"`
	Lint                 []entry            `json:"lint"`
	// LabelCount is how many labels the plan holds, and Unlisted how many of them the cold-seconds
	// file holds no row of; plan prints both, and the plan file holds neither.
	LabelCount int `json:"-"`
	Unlisted   int `json:"-"`
}

// comparison is what the base-reading checks compare with, in the shape the lint-inputs facts
// give it: kind none with a null commit where there is no base, or kind commit with the whole
// commit. plan writes kind none alone; a plan with a base names it as ci_base_sha.
type comparison struct {
	Kind   string  `json:"kind"`
	Commit *string `json:"commit"`
}

// The kinds of a comparison.
const (
	comparisonNone   = "none"
	comparisonCommit = "commit"
)

// baseFlag is the flag of a configuration whose tests read the base, and noBaseFlag the one a
// local plan with no base gives its groups in its place: a fixed value, so the fact is in the
// tests' environment and their keys whatever the job's environment holds.
const (
	baseFlag   = "--test_env=CI_BASE_SHA"
	noBaseFlag = "--test_env=CI_COMPARISON_KIND=none"
)

// noComparison is the no-base fact: a comparison of kind none, with no commit.
func noComparison() *comparison { return &comparison{Kind: comparisonNone} }

// noBase says whether the plan is a local plan with no base.
func (p *shardPlan) noBase() bool { return p.Comparison != nil && p.Comparison.Kind == comparisonNone }

// readsBase says whether a configuration's tests read the base: it passes --test_env=CI_BASE_SHA.
func readsBase(c configurations.Configuration) bool { return slices.Contains(c.Flags, baseFlag) }

// previousBuild is the effective previous build of the two-build tests, from a dispatch override
// or the two lines of packages/envoy/scripts/dispatch-previous-build-commit.txt.
type previousBuild struct {
	Named  string `json:"named"`
	Commit string `json:"commit"`
	SHA256 string `json:"sha256"`
}

// dispatchAdmission records evidence to read, not a verdict or a rule for selecting CI work.
// Inputs comes from Bazel's dependency and build-file queries. Configurations holds the complete
// compatibility suite, including targets a pull-request plan holds back.
type dispatchAdmission struct {
	SchemaVersion  int                      `json:"schema_version"`
	Inputs         []string                 `json:"inputs"`
	Configurations []admissionConfiguration `json:"configurations"`
}

type admissionConfiguration struct {
	Configuration string   `json:"configuration"`
	Architecture  string   `json:"architecture"`
	StartupFlags  []string `json:"startup_flags"`
	Flags         []string `json:"flags"`
	RunUnder      string   `json:"run_under,omitempty"`
	Labels        []string `json:"labels"`
}

// entry is one job of a matrix: a shard, a browser job or lint.
type entry struct {
	Entry        string `json:"entry"`
	Architecture string `json:"architecture"`
	RunsOn       string `json:"runs_on"`
	// Restores is each restore its groups' configurations declare, once and sorted, in a shard
	// entry, and absent where none declares one: the shard job's setup step runs before the plan
	// is downloaded, so it reads them off the entry's matrix entry.
	Restores []string `json:"restores,omitempty"`
	Groups   []group  `json:"groups"`
	// ColdSeconds is the cold seconds of its labels summed: the Bazel time plan predicts for the
	// entry in a run that reads no cache. The plan file does not hold it.
	ColdSeconds float64 `json:"-"`
}

// group is the labels of one configuration an entry runs, with that configuration's command.
type group struct {
	Configuration string   `json:"configuration"`
	Command       string   `json:"command"`
	StartupFlags  []string `json:"startup_flags"`
	Flags         []string `json:"flags"`
	RunUnder      string   `json:"run_under,omitempty"`
	GitReads      []string `json:"git_reads,omitempty"`
	// Comparison marks a group of a base-reading configuration in a plan with no base: the
	// no-base fact, which its flags pass as --test_env=CI_COMPARISON_KIND=none.
	Comparison *comparison `json:"comparison,omitempty"`
	LabelsFile string      `json:"labels_file"`
	Count      int         `json:"count"`
	// Labels is the content of LabelsFile, which writePlan writes and readPlan reads.
	Labels []string `json:"-"`
}

func runPlan(args []string, stderr io.Writer, d deps) int {
	flags := flag.NewFlagSet("bazel-shards plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configs := flags.String("configurations", "", "the configuration file (.github/ci/configurations.json)")
	workflow := flags.String("workflow", "", "the workflow file whose shard timeout bounds each shard configuration (.github/workflows/ci.yaml)")
	cold := flags.String("cold-seconds", "", "the cold seconds of each configuration's labels (.github/ci/cold-seconds.tsv), by which the shard labels are placed")
	shardsX64 := flags.Int("shards-x64", 0, "the number of numbered x86-64 shard entries")
	shardsArm64 := flags.Int("shards-arm64", 0, "the number of numbered arm64 shard entries")
	out := flags.String("out", "", "the shard plan to write; its label files go in <stem>-labels beside it")
	base := flags.String("base", "", "the base of the base-reading checks: the commit .github/scripts/edited-migrations-base.sh printed in the changes job")
	noBase := flags.Bool("no-base", false, "a local plan with no base, refused with --base and with a nonempty --event-name: each base-reading configuration's groups pass the no-base fact, CI_COMPARISON_KIND=none, in place of CI_BASE_SHA")
	registryMode := flags.String("registry-mode", "", "head, or merged-range for a merge group and a dispatch of main: the normalized mode of tools/moves/registry's TestRegistryMoves")
	previous := flags.String("two-builds-previous", "", "a dispatch's two-builds-previous: the commit or tag the two-build tests take as the previous build")
	eventName := flags.String("event-name", "", "the GitHub event: pull_request holds back sources regardless of labels, a trusted large-PR approval includes them, neither requests full_runs_only sets, and dispatches use the admitted mode")
	eventPath := flags.String("event-path", "", "the GitHub event payload, required for pull_request and pull_request_review, and read for a workflow_dispatch's formal-models-deep")
	dispatchMode := flags.String("dispatch-mode", "", "a workflow_dispatch's normalized mode, which it requires: all, request, release, replacement, deep or refused")
	requestedJob := flags.String("requested-job", "", "the job a dispatch names: the source job of a request, the lost unit of a replacement")
	replacesPlan := flags.String("replaces-plan", "", "a replacement's replaced run's shard plan, with its label files beside it; every unit but changes takes it")
	githubOutput := flags.String("github-output", "", "the GitHub output file the run's scheduling outputs are appended to ($GITHUB_OUTPUT)")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command the queries run")
	summary := flags.String("summary", "", "a file each entry's predicted cold Bazel seconds are appended to as a Markdown table, such as $GITHUB_STEP_SUMMARY")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *configs == "" || *workflow == "" || *cold == "" || *out == "" || *shardsX64 < 1 || *shardsArm64 < 1 {
		fmt.Fprintf(stderr, "bazel-shards plan: takes --configurations, --workflow, --cold-seconds, --out, and --shards-x64 and --shards-arm64 of at least 1, and no argument\n%s", usage)
		return 2
	}
	baseGiven := false
	flags.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })
	switch {
	case *noBase && baseGiven:
		fmt.Fprintf(stderr, "bazel-shards plan: takes --base <commit> or --no-base, not both: a plan has its base or none\n%s", usage)
		return 2
	case *noBase && *eventName != "":
		fmt.Fprintf(stderr, "bazel-shards plan: --no-base is a local plan's, with no --event-name, and a %s run keeps its base: it takes --base <commit>\n%s", *eventName, usage)
		return 2
	case !*noBase && *base == "":
		fmt.Fprintf(stderr, "bazel-shards plan: takes the run's base as --base <commit>; the base helper must succeed before planning\n%s", usage)
		return 2
	}
	if !slices.Contains(registryModes, *registryMode) {
		fmt.Fprintf(stderr, "bazel-shards plan: takes --registry-mode head or --registry-mode merged-range, not %q\n%s", *registryMode, usage)
		return 2
	}
	run, err := readRunMode(*eventName, *dispatchMode, *requestedJob, *replacesPlan, *previous)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n%s", err, usage)
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*configs), fromWorkingDirectory(*workflow))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 2
	}
	costs, err := readColdSeconds(fromWorkingDirectory(*cold), file)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 2
	}
	policy, err := readRunPolicy(*eventName, *eventPath)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 2
	}
	opts := planOptions{
		root:         *root,
		shards:       map[string]int{"x86-64": *shardsX64, "arm64": *shardsArm64},
		cold:         costs,
		base:         *base,
		noBase:       *noBase,
		registryMode: *registryMode,
		previous:     *previous,
		policy:       run.policy(policy),
	}
	if run.mode == "request" {
		if !slices.ContainsFunc(file.Configurations, func(c configurations.Configuration) bool {
			return slices.ContainsFunc(c.PatternSets, func(set configurations.PatternSet) bool { return sourceJob(set) == run.job })
		}) {
			fmt.Fprintf(stderr, "bazel-shards plan: --requested-job %s names no source job of %s: no pattern set's from starts with %s/\n", run.job, *configs, run.job)
			return 2
		}
		opts.request = run.job
	}
	var p *shardPlan
	refusal := ""
	switch {
	case run.mode == "deep" || run.mode == "refused":
		p, err = emptyPlan(*root, *base, *registryMode, *noBase)
	case run.replays():
		p, err = replay(fromWorkingDirectory(*replacesPlan), run.job, opts)
		if err == nil {
			costReplayed(p, file, costs)
		}
	default:
		if d.query == nil {
			scratch, err := os.MkdirTemp("", "bazel-shards-")
			if err != nil {
				fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
				return 1
			}
			defer os.RemoveAll(scratch)
			d.query = func(expr string) ([]target, error) { return bazelQuery(*bazel, *root, scratch, expr) }
		}
		if d.inputs == nil {
			d.inputs = func(labels []string) ([]string, error) { return bazelInputFiles(*bazel, *root, labels) }
		}
		p, err = plan(file, opts, d, stderr)
		var none *noRunnableTarget
		if errors.As(err, &none) {
			p, refusal, err = none.plan, none.Error(), nil
			fmt.Fprintf(stderr, "bazel-shards plan: %s\n", refusal)
		}
	}
	if err == nil {
		err = writePlan(fromWorkingDirectory(*out), p)
	}
	if err == nil && *githubOutput != "" {
		err = publish(fromWorkingDirectory(*githubOutput), p, run, refusal, file)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 1
	}
	for _, e := range p.entries() {
		count := 0
		for _, g := range e.Groups {
			count += g.Count
		}
		fmt.Fprintf(stderr, "bazel-shards: %s (%s): %d labels in %d configuration groups, %.0f predicted cold Bazel seconds\n", e.Entry, e.RunsOn, count, len(e.Groups), e.ColdSeconds)
	}
	if *summary != "" {
		if err := writeSummary(fromWorkingDirectory(*summary), *cold, p); err != nil {
			fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
			return 1
		}
	}
	return 0
}

// registryModes are the values of --registry-mode: TestRegistryMoves's head mode, and its
// committed-range mode for a merge group and a dispatch of main.
var registryModes = []string{"head", "merged-range"}

type planOptions struct {
	root         string
	shards       map[string]int // the shard entries of each architecture
	cold         *coldSeconds   // the cost of each label, by which the shard labels are placed
	base         string         // the commit --base names
	noBase       bool           // --no-base: a local plan with no base, whose base-reading groups get the no-base fact
	registryMode string
	previous     string
	policy       runPolicy
	// request is the source job a request names: its entries are
	// request_<job>_<configuration>_<n>, and a run whose queries give it no target to run is the
	// refusal noRunnableTarget. "" groups the entries as every other run does.
	request string
}

// noRunnableTarget is the planner's refusal of a request whose queries all succeeded and gave no
// target to run: only manual targets no pattern names, or none. It is no failure: the run writes
// its plan, the initialized empty plan of the request's head, base and registry mode, and
// publishes the refusal.
type noRunnableTarget struct {
	plan *shardPlan
	job  string
}

func (r *noRunnableTarget) Error() string {
	return fmt.Sprintf("refused: the request of %s at head %s (base %s, mode request) has no target to run: each query of its pattern sets succeeded and gave none, or only manual targets no pattern names",
		r.job, r.plan.Head, r.plan.CIBaseSHA)
}

// sourceJob is a pattern set's source job: the part of its from before the first /.
func sourceJob(set configurations.PatternSet) string {
	job, _, _ := strings.Cut(set.From, "/")
	return job
}

// emptyPlan is the plan of a run that plans no entry: its head, base or no-base fact, registry
// mode and empty matrices. plan starts from it.
func emptyPlan(root, base, registryMode string, noBase bool) (*shardPlan, error) {
	head, err := gitOutput(root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	p := &shardPlan{Head: head, RegistryMode: registryMode, Shard: []entry{}, Browser: []entry{}, Lint: []entry{}}
	if noBase {
		// No base is resolved or invented: the plan holds the no-base fact in its place.
		p.Comparison = noComparison()
	} else if p.CIBaseSHA, err = baseCommit(root, base); err != nil {
		return nil, err
	}
	return p, nil
}

// plan reads git, queries each configuration and places the labels in the jobs' entries, the
// shard labels by their cold seconds.
func plan(file *configurations.File, opts planOptions, d deps, log io.Writer) (*shardPlan, error) {
	p, err := emptyPlan(opts.root, opts.base, opts.registryMode, opts.noBase)
	if err != nil {
		return nil, err
	}
	if opts.previous != "" {
		if p.TwoBuildsPrevious, err = previousBuildOf(opts.root, p.Head, opts.previous, d, log); err != nil {
			return nil, err
		}
	}
	// The suite's full and selected expressions can coincide. Keep one query result for each.
	queried := map[string][]target{}
	query := func(expr string) ([]target, error) {
		if targets, ok := queried[expr]; ok {
			return targets, nil
		}
		targets, err := d.query(expr)
		if err == nil {
			queried[expr] = targets
		}
		return targets, err
	}

	// Each configuration's labels, and its flags with a tag's filter.
	labelsOf := map[string][]string{}
	flagsOf := map[string][]string{}
	var total time.Duration
	for i, c := range file.Configurations {
		if opts.policy.formalModelsDeep {
			// A formal-models-deep dispatch runs the formal models alone at the depth deep, in
			// ci.yaml's formal-models-deep job, which reads no Bazel cache: no shard, browser or
			// lint job of the run has a target to run, and each skips on such a dispatch.
			fmt.Fprintf(log, "bazel-shards: %s not planned: a formal-models-deep dispatch runs the formal models alone\n", c.Name)
			continue
		}
		selected := c
		selected.PatternSets = nil
		var froms []string
		for _, set := range c.PatternSets {
			job := sourceJob(set)
			switch {
			case opts.policy.sources != nil && !slices.Contains(opts.policy.sources, job):
			case opts.policy.pullRequest && set.FullRunsOnly:
				fmt.Fprintf(log, "bazel-shards: %s (%s) left out: it is full_runs_only, and no pull request's plan requests it, whatever its labels or approval\n", set.From, c.Name)
			case opts.policy.holdBack && file.HeldBackSuites[job] != "":
				fmt.Fprintf(log, "bazel-shards: %s (%s) held back on a pull request; a request of %s at the pull request's head plans it\n", set.From, c.Name, job)
			default:
				selected.PatternSets = append(selected.PatternSets, set)
				froms = append(froms, set.From)
			}
		}
		if len(selected.PatternSets) == 0 {
			continue
		}
		start := time.Now()
		targets, err := query(selected.Expression())
		took := time.Since(start)
		total += took
		if err != nil {
			return nil, fmt.Errorf("configuration %s: %v", c.Name, err)
		}
		var kept []string
		manual := 0
		named := selected.NamedLabels()
		for _, t := range targets {
			if t.Manual && !named[t.Label] {
				manual++
				continue
			}
			kept = append(kept, t.Label)
		}
		slices.Sort(kept)
		kept = slices.Compact(kept)
		if len(kept) == 0 {
			if opts.policy.sources == nil {
				return nil, fmt.Errorf("configuration %s: its query gives no target to %s: %s", c.Name, c.Command, selected.Expression())
			}
			// The sets of the run's sources alone may give nothing to run where the
			// configuration's other sets give targets: a full run's query of the whole
			// configuration is the one that must give a target.
			fmt.Fprintf(log, "bazel-shards: [%d/%d] %s: %s give no target to %s (%d manual left out), query %.1fs\n", i+1, len(file.Configurations), c.Name, strings.Join(froms, ", "), c.Command, manual, took.Seconds())
			continue
		}
		labelsOf[c.Name] = kept
		flagsOf[c.Name] = slices.Clone(nonNil(c.Flags))
		if opts.noBase && readsBase(c) {
			// The configuration is planned as every other one is; its tests get the no-base fact,
			// a fixed flag in its key, where they would read the base.
			flags := flagsOf[c.Name]
			for n := range flags {
				if flags[n] == baseFlag {
					flags[n] = noBaseFlag
				}
			}
			p.NoBaseConfigurations = append(p.NoBaseConfigurations, c.Name)
			fmt.Fprintf(log, "bazel-shards: %s reads the base, and this plan has none: its groups pass %s in place of %s\n", c.Name, noBaseFlag, baseFlag)
		}
		if c.Tag != "" {
			filter, err := configurations.TaggedFilter(opts.root, c.Tag, c.Patterns())
			if err != nil {
				return nil, fmt.Errorf("configuration %s: %v", c.Name, err)
			}
			flagsOf[c.Name] = append(flagsOf[c.Name], "--test_filter="+filter)
		}
		fmt.Fprintf(log, "bazel-shards: [%d/%d] %s: %d labels (%d manual left out) of %s, query %.1fs\n", i+1, len(file.Configurations), c.Name, len(kept), manual, strings.Join(froms, ", "), took.Seconds())
	}
	p.QuerySeconds = total.Seconds()
	slices.Sort(p.NoBaseConfigurations)
	fmt.Fprintf(log, "bazel-shards: the queries took %.1fs\n", total.Seconds())
	if len(labelsOf) == 0 && opts.request != "" {
		return nil, &noRunnableTarget{plan: p, job: opts.request}
	}
	if len(labelsOf) == 0 && opts.policy.sources != nil {
		return nil, fmt.Errorf("the pattern sets of %s give no target to run", strings.Join(opts.policy.sources, " and "))
	}

	byName := configurationsByName(file)
	groupOf := func(name string, labels []string) group {
		c := byName[name]
		g := group{
			Configuration: name,
			Command:       c.Command,
			StartupFlags:  slices.Clone(nonNil(c.StartupFlags)),
			Flags:         slices.Clone(flagsOf[name]),
			RunUnder:      c.RunUnder,
			GitReads:      slices.Clone(c.GitReads),
			Count:         len(labels),
			Labels:        labels,
		}
		// Each group of a base-reading configuration carries the no-base fact, so it survives the
		// configuration's split over shard entries.
		if opts.noBase && readsBase(c) {
			g.Comparison = noComparison()
		}
		return g
	}

	if opts.request != "" {
		// A request's entries: each configuration's own sorted labels, a shard configuration's in
		// contiguous runs over its architecture's shard entries (share, not place: no label's cold
		// seconds move another label), each run an entry named after the requested job, the
		// configuration and the run's number, and a browser or lint configuration whole as run 1.
		// No other configuration, source, head or run moves a name.
		requested := func(c configurations.Configuration, n int, labels []string) entry {
			e := entry{Entry: requestedEntry(opts.request, c.Name, n), Architecture: c.Architecture, RunsOn: runners[c.Architecture], Groups: []group{groupOf(c.Name, labels)}}
			e.Restores = slices.Clone(c.Restores)
			slices.Sort(e.Restores)
			e.Restores = slices.Compact(e.Restores)
			for _, label := range labels {
				e.ColdSeconds += p.cost(opts.cold, c, label)
			}
			return e
		}
		names := slices.Sorted(maps.Keys(labelsOf))
		for _, arch := range architectures {
			for _, name := range names {
				c := byName[name]
				if c.Job != "shard" || c.Architecture != arch {
					continue
				}
				for n := 1; n <= opts.shards[arch]; n++ {
					if mine := share(labelsOf[name], opts.shards[arch], n); len(mine) != 0 {
						p.Shard = append(p.Shard, requested(c, n, mine))
					}
				}
			}
		}
		for _, job := range append(slices.Clone(browserJobs), "lint") {
			for _, name := range names {
				c := byName[name]
				if c.Job == "shard" || jobEntry(c) != job {
					continue
				}
				e := requested(c, 1, labelsOf[name])
				if job == "lint" {
					p.Lint = append(p.Lint, e)
				} else {
					p.Browser = append(p.Browser, e)
				}
			}
		}
	} else {
		// Build each entry from configuration groups in a stable order.
		shardEntry := func(name, arch string, byConfiguration map[string][]string, seconds float64) entry {
			e := entry{Entry: name, Architecture: arch, RunsOn: runners[arch], ColdSeconds: seconds}
			for _, c := range slices.Sorted(maps.Keys(byConfiguration)) {
				labels := byConfiguration[c]
				slices.Sort(labels)
				e.Groups = append(e.Groups, groupOf(c, labels))
				e.Restores = append(e.Restores, byName[c].Restores...)
			}
			slices.Sort(e.Restores)
			e.Restores = slices.Compact(e.Restores)
			return e
		}

		// Place ordinary shard labels over numbered entries, then keep each named entry's
		// configurations whole, in the order of the entries' names.
		for _, arch := range architectures {
			var items []item
			named := map[string]map[string][]string{}
			namedSeconds := map[string]float64{}
			for _, c := range file.Configurations {
				if c.Job != "shard" || c.Architecture != arch || len(labelsOf[c.Name]) == 0 {
					continue
				}
				if c.Entry != "" {
					if named[c.Entry] == nil {
						named[c.Entry] = map[string][]string{}
					}
					named[c.Entry][c.Name] = labelsOf[c.Name]
					for _, label := range labelsOf[c.Name] {
						namedSeconds[c.Entry] += p.cost(opts.cold, c, label)
					}
					continue
				}
				for _, label := range labelsOf[c.Name] {
					items = append(items, item{label: label, configuration: c.Name, seconds: p.cost(opts.cold, c, label)})
				}
			}
			if len(items) != 0 && opts.shards[arch] < 1 {
				return nil, fmt.Errorf("the %s shard configurations hold %d labels, and the plan has no %s shard entry", arch, len(items), arch)
			}
			for n, mine := range place(items, opts.shards[arch]) {
				if len(mine) == 0 {
					continue
				}
				byConfiguration := map[string][]string{}
				seconds := 0.0
				for _, it := range mine {
					byConfiguration[it.configuration] = append(byConfiguration[it.configuration], it.label)
					seconds += it.seconds
				}
				p.Shard = append(p.Shard, shardEntry(fmt.Sprintf("%s-%d", arch, n+1), arch, byConfiguration, seconds))
			}
			for _, name := range slices.Sorted(maps.Keys(named)) {
				p.Shard = append(p.Shard, shardEntry(name, arch, named[name], namedSeconds[name]))
			}
		}

		// The browser jobs and lint: each configuration whole, in its job's one entry.
		for _, job := range append(slices.Clone(browserJobs), "lint") {
			var e *entry
			var names []string
			for _, c := range file.Configurations {
				if c.Job != "shard" && jobEntry(c) == job && len(labelsOf[c.Name]) != 0 {
					if e == nil {
						e = &entry{Entry: job, Architecture: c.Architecture, RunsOn: runners[c.Architecture]}
					}
					names = append(names, c.Name)
				}
			}
			if e == nil {
				continue
			}
			slices.Sort(names)
			for _, name := range names {
				e.Groups = append(e.Groups, groupOf(name, labelsOf[name]))
				for _, label := range labelsOf[name] {
					e.ColdSeconds += p.cost(opts.cold, byName[name], label)
				}
			}
			if job == "lint" {
				p.Lint = append(p.Lint, *e)
			} else {
				p.Browser = append(p.Browser, *e)
			}
		}
	}
	fmt.Fprintf(log, "bazel-shards: %d of the plan's %d labels have no row in %s; each of them costs its configuration's median row, or its architecture's where the configuration has none\n", p.Unlisted, p.LabelCount, opts.cold.path)
	admissionStart := time.Now()
	p.DispatchAdmission, err = admissionOf(file, opts.root, query, d.inputs)
	if err != nil {
		return nil, err
	}
	admissionSeconds := time.Since(admissionStart).Seconds()
	p.QuerySeconds += admissionSeconds
	if p.DispatchAdmission != nil {
		fmt.Fprintf(log, "bazel-shards: Dispatch compatibility evidence queries took %.1fs; all queries %.1fs\n", admissionSeconds, p.QuerySeconds)
	}
	if p.DispatchAdmission != nil && p.TwoBuildsPrevious == nil {
		raw, err := os.ReadFile(filepath.Join(opts.root, previousBuildPin))
		if err != nil {
			return nil, err
		}
		pin := strings.Fields(string(raw))
		if len(pin) != 2 || !fullCommit.MatchString(pin[0]) || len(pin[1]) != 64 || strings.Trim(pin[1], "0123456789abcdef") != "" {
			return nil, fmt.Errorf("%s must hold a commit and an archive SHA-256", previousBuildPin)
		}
		p.TwoBuildsPrevious = &previousBuild{Named: previousBuildPin, Commit: pin[0], SHA256: pin[1]}
	}
	return p, nil
}

// requestedEntry is the name of run n (from 1) of a configuration in a request of a source job:
// request_<job>_<configuration>_<n>, n in decimal with no padding.
func requestedEntry(job, configuration string, n int) string {
	return fmt.Sprintf("request_%s_%s_%d", job, configuration, n)
}

// replay is the plan of a replacement of one lost unit of the run whose plan replaced is (read
// with its label files): that plan as it was, with its previous build and Dispatch compatibility
// evidence, holding the one entry a <job>:<entry> unit names exactly as the replaced run had it
// (name, runner, groups, flags and labels) and no other, and no entry for browser-report or
// priority-conflicts. It queries nothing. The replaced plan must be of this run's head, base and
// registry mode, and hold the entry; else the replacement is refused.
func replay(replaced, unit string, opts planOptions) (*shardPlan, error) {
	here, err := emptyPlan(opts.root, opts.base, opts.registryMode, opts.noBase)
	if err != nil {
		return nil, err
	}
	original, err := readPlan(replaced)
	if err != nil {
		return nil, fmt.Errorf("the replaced run's plan: %v", err)
	}
	if original.Head != here.Head || original.CIBaseSHA != here.CIBaseSHA || original.RegistryMode != here.RegistryMode {
		return nil, fmt.Errorf("refused: the replaced run's plan %s is of head %s, base %s and registry mode %s, and this run's are %s, %s and %s",
			replaced, original.Head, original.CIBaseSHA, original.RegistryMode, here.Head, here.CIBaseSHA, here.RegistryMode)
	}
	p := *original
	p.QuerySeconds = 0
	p.Shard, p.Browser, p.Lint = []entry{}, []entry{}, []entry{}
	job, name, matrix := strings.Cut(unit, ":")
	if !matrix {
		return &p, nil
	}
	e, ok := original.entry(job, name)
	if !ok {
		return nil, fmt.Errorf("refused: the replaced run's plan %s holds no %s entry %s", replaced, job, name)
	}
	switch job {
	case "shard":
		p.Shard = []entry{e}
	case "browser":
		p.Browser = []entry{e}
	default:
		p.Lint = []entry{e}
	}
	return &p, nil
}

// costReplayed gives each entry of a replayed plan the cold seconds of its labels, and the plan
// its label counts, as plan gives the entries it places, so the log and the summary predict a
// replacement's entry as they do any other. It moves no label.
func costReplayed(p *shardPlan, file *configurations.File, costs *coldSeconds) {
	byName := configurationsByName(file)
	for _, m := range p.matrices() {
		for i := range m.entries {
			for _, g := range m.entries[i].Groups {
				for _, label := range g.Labels {
					m.entries[i].ColdSeconds += p.cost(costs, byName[g.Configuration], label)
				}
			}
		}
	}
}

// cost is a label's cold seconds in configuration c, which it counts in the plan's LabelCount,
// and in its Unlisted where the cold-seconds file has no row of the label.
func (p *shardPlan) cost(costs *coldSeconds, c configurations.Configuration, label string) float64 {
	seconds, listed := costs.cost(c, label)
	p.LabelCount++
	if !listed {
		p.Unlisted++
	}
	return seconds
}

// configurationsByName is the file's configurations by name.
func configurationsByName(file *configurations.File) map[string]configurations.Configuration {
	byName := map[string]configurations.Configuration{}
	for _, c := range file.Configurations {
		byName[c.Name] = c
	}
	return byName
}

// share is entry n (from 1) of the given number of contiguous runs of equal count, the first ones
// one longer, as bazel/bazel-select.sh's share splits a unit's labels over its legs. A request's
// shard entries take it, so that no label's cold seconds move another into another entry.
func share(labels []string, entries, n int) []string {
	used := min(entries, len(labels))
	if n > used {
		return nil
	}
	base, extra := len(labels)/used, len(labels)%used
	start := (n-1)*base + min(n-1, extra)
	length := base
	if n <= extra {
		length++
	}
	return labels[start : start+length]
}

// item is one label of one configuration, with its cold seconds.
type item struct {
	label, configuration string
	seconds              float64
}

// place splits the items over the given number of entries, longest processing time first: it
// takes them by seconds, the most first, then by label, then by configuration, and gives each to
// the entry with the fewest seconds so far, the lowest-numbered one where several tie. It returns
// each entry's items, in the order it gave them.
func place(items []item, entries int) [][]item {
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b item) int {
		return cmp.Or(cmp.Compare(b.seconds, a.seconds), strings.Compare(a.label, b.label), strings.Compare(a.configuration, b.configuration))
	})
	placed := make([][]item, entries)
	totals := make([]float64, entries)
	for _, it := range sorted {
		least := 0
		for n := range totals {
			if totals[n] < totals[least] {
				least = n
			}
		}
		placed[least] = append(placed[least], it)
		totals[least] += it.seconds
	}
	return placed
}

// coldSecondsHeader is the first line of the cold-seconds file after its comments.
const coldSecondsHeader = "configuration\tlabel\tseconds\tsource"

// coldSeconds is the cold-seconds file: the cold Bazel seconds of each (configuration, label) it
// has a row of, and the median rows a label with no row costs.
type coldSeconds struct {
	path    string
	seconds map[[2]string]float64 // by configuration and label
	// The median row of each configuration with a row, and of each architecture.
	configurationMedian, architectureMedian map[string]float64
}

// readColdSeconds reads the cold-seconds file of the configurations of file: lines that start
// with # are comments, the first other line is coldSecondsHeader, and each line after it is one
// row, four fields separated by tabs: a configuration of file, a label, its seconds (a number of
// 0 or more) and where they come from. It refuses a row of any other shape, a second row of one
// (configuration, label), and a file with no row of an architecture a configuration runs on.
func readColdSeconds(path string, file *configurations.File) (*coldSeconds, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the cold-seconds file: %v", err)
	}
	architectureOf := map[string]string{}
	for _, c := range file.Configurations {
		architectureOf[c.Name] = c.Architecture
	}
	s := &coldSeconds{path: path, seconds: map[[2]string]float64{}, configurationMedian: map[string]float64{}, architectureMedian: map[string]float64{}}
	byConfiguration, byArchitecture := map[string][]float64{}, map[string][]float64{}
	var lines []string
	if text := strings.TrimSuffix(string(raw), "\n"); text != "" {
		lines = strings.Split(text, "\n")
	}
	header := false
	for n, line := range lines {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if !header {
			if line != coldSecondsHeader {
				return nil, fmt.Errorf("%s: line %d is %q; the first line that is no comment must be the header %q", path, n+1, line, coldSecondsHeader)
			}
			header = true
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("%s: line %d holds %d tab-separated fields, not the 4 of %q", path, n+1, len(fields), coldSecondsHeader)
		}
		configuration, label, text, source := fields[0], fields[1], fields[2], fields[3]
		architecture, ok := architectureOf[configuration]
		if !ok {
			return nil, fmt.Errorf("%s: line %d names the configuration %q, which the configuration file does not hold", path, n+1, configuration)
		}
		if !strings.HasPrefix(label, "//") || strings.ContainsAny(label, " \r") {
			return nil, fmt.Errorf("%s: line %d names %q, which is no label of the repository", path, n+1, label)
		}
		seconds, err := strconv.ParseFloat(text, 64)
		if err != nil || seconds < 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
			return nil, fmt.Errorf("%s: line %d gives %s of %s %q seconds, not a number of 0 or more", path, n+1, label, configuration, text)
		}
		if strings.TrimSpace(source) == "" {
			return nil, fmt.Errorf("%s: line %d names no source of the seconds of %s of %s", path, n+1, label, configuration)
		}
		key := [2]string{configuration, label}
		if _, ok := s.seconds[key]; ok {
			return nil, fmt.Errorf("%s: line %d is a second row of %s of %s", path, n+1, label, configuration)
		}
		s.seconds[key] = seconds
		byConfiguration[configuration] = append(byConfiguration[configuration], seconds)
		byArchitecture[architecture] = append(byArchitecture[architecture], seconds)
	}
	if !header {
		return nil, fmt.Errorf("%s holds no header %q", path, coldSecondsHeader)
	}
	for _, c := range file.Configurations {
		if len(byArchitecture[c.Architecture]) == 0 {
			return nil, fmt.Errorf("%s holds no row of an %s configuration, so a label of %s, which has no row, has no cost", path, c.Architecture, c.Name)
		}
	}
	for name, values := range byConfiguration {
		s.configurationMedian[name] = median(values)
	}
	for architecture, values := range byArchitecture {
		s.architectureMedian[architecture] = median(values)
	}
	return s, nil
}

// cost is the cold seconds of label in the configuration c: its row's, else the median row of c,
// else the median row of c's architecture. listed says whether it has a row.
func (s *coldSeconds) cost(c configurations.Configuration, label string) (seconds float64, listed bool) {
	if seconds, ok := s.seconds[[2]string{c.Name, label}]; ok {
		return seconds, true
	}
	if seconds, ok := s.configurationMedian[c.Name]; ok {
		return seconds, false
	}
	return s.architectureMedian[c.Architecture], false
}

// median is the middle of the values, or the mean of the middle two of an even number.
func median(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// writeSummary appends to the file at path a Markdown table of each entry's predicted cold Bazel
// seconds, as a job summary shows them.
func writeSummary(path, cold string, p *shardPlan) error {
	var b strings.Builder
	b.WriteString("### Each entry's predicted cold Bazel seconds\n\n")
	fmt.Fprintf(&b, "The cold seconds of an entry's labels, from %s, summed: what its Bazel commands take in a run that reads no cache. ", cold)
	fmt.Fprintf(&b, "%d of the plan's %d labels have no row there; each of them costs its configuration's median row, or its architecture's where the configuration has none.\n\n", p.Unlisted, p.LabelCount)
	b.WriteString("| Entry | Runner | Labels | Configuration groups | Predicted cold Bazel seconds |\n| --- | --- | ---: | ---: | ---: |\n")
	for _, e := range p.entries() {
		count := 0
		for _, g := range e.Groups {
			count += len(g.Labels)
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %.0f |\n", e.Entry, e.RunsOn, count, len(e.Groups), e.ColdSeconds)
	}
	b.WriteString("\n")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// entries is every entry of the plan: the shards, the browser jobs, lint.
func (p *shardPlan) entries() []entry {
	return append(append(slices.Clone(p.Shard), p.Browser...), p.Lint...)
}

// planMatrix is one of a plan's three matrices: the job of ci.yaml whose matrix it is, and its
// entries.
type planMatrix struct {
	job     string
	entries []entry
}

// matrices is the plan's three matrices, in the order its outputs and refusals name them: shard,
// browser, lint.
func (p *shardPlan) matrices() []planMatrix {
	return []planMatrix{{"shard", p.Shard}, {"browser", p.Browser}, {"lint", p.Lint}}
}

// labelsDirectory is the directory of a plan's label files, relative to the plan's directory.
func labelsDirectory(out string) string {
	return strings.TrimSuffix(filepath.Base(out), filepath.Ext(out)) + "-labels"
}

// writePlan writes each group's label file, under the plan's labels directory, which must hold no
// file yet so that no label file of another plan is uploaded with it, and then the plan.
func writePlan(out string, p *shardPlan) error {
	dir := filepath.Dir(out)
	labelsDir := filepath.Join(dir, labelsDirectory(out))
	if found, err := os.ReadDir(labelsDir); err == nil && len(found) > 0 {
		return fmt.Errorf("%s already holds files: give a plan file whose labels directory is new or empty", labelsDir)
	}
	for _, list := range [][]entry{p.Shard, p.Browser, p.Lint} {
		for i := range list {
			e := &list[i]
			for j := range e.Groups {
				g := &e.Groups[j]
				g.LabelsFile = filepath.ToSlash(filepath.Join(labelsDirectory(out), e.Entry, g.Configuration+".txt"))
				g.Count = len(g.Labels)
				path := filepath.Join(dir, filepath.FromSlash(g.LabelsFile))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				var b strings.Builder
				for _, label := range g.Labels {
					b.WriteString(label + "\n")
				}
				if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
					return err
				}
			}
		}
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(raw, '\n'), 0o644)
}

// readPlan reads a plan and each group's label file, refusing a file that disagrees with its
// group's count and a plan whose comparison disagrees with itself (checkComparison), before a
// command reads either.
func readPlan(path string) (*shardPlan, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var p shardPlan
	if err := decoder.Decode(&p); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if !slices.Contains(registryModes, p.RegistryMode) {
		return nil, fmt.Errorf("%s: registry_mode is %q, neither head nor merged-range", path, p.RegistryMode)
	}
	if err := p.checkComparison(); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	for _, list := range [][]entry{p.Shard, p.Browser, p.Lint} {
		for i := range list {
			for j := range list[i].Groups {
				g := &list[i].Groups[j]
				text, err := os.ReadFile(filepath.Join(filepath.Dir(path), filepath.FromSlash(g.LabelsFile)))
				if err != nil {
					return nil, err
				}
				g.Labels = strings.Fields(string(text))
				if len(g.Labels) != g.Count {
					return nil, fmt.Errorf("%s holds %d labels, and the plan says %d", g.LabelsFile, len(g.Labels), g.Count)
				}
			}
		}
	}
	return &p, nil
}

// checkComparison refuses a plan whose comparison disagrees with itself. A plan with no
// comparison has a base, as every plan written before the no-base mode has, and names it as a
// whole commit in ci_base_sha; one of kind commit names that same commit. A plan of kind none
// holds no base and no group that passes it (--test_env=CI_BASE_SHA), names in
// no_base_configurations each configuration whose groups carry the no-base fact, and each of
// those groups passes it as --test_env=CI_COMPARISON_KIND=none, which no other group passes.
func (p *shardPlan) checkComparison() error {
	switch {
	case p.Comparison == nil:
		if !fullCommit.MatchString(p.CIBaseSHA) {
			return fmt.Errorf("ci_base_sha is %q, which is no whole commit, and the plan holds no comparison of kind none", p.CIBaseSHA)
		}
	case p.Comparison.Kind == comparisonNone:
		if p.Comparison.Commit != nil || p.CIBaseSHA != "" {
			return fmt.Errorf("its comparison of kind none comes with a commit or a ci_base_sha, and a plan with no base holds neither")
		}
	case p.Comparison.Kind == comparisonCommit:
		if p.Comparison.Commit == nil || !fullCommit.MatchString(*p.Comparison.Commit) || *p.Comparison.Commit != p.CIBaseSHA {
			return fmt.Errorf("its comparison of kind commit names no whole commit that is its ci_base_sha, %q", p.CIBaseSHA)
		}
	default:
		return fmt.Errorf("its comparison is of kind %q, neither none nor commit", p.Comparison.Kind)
	}
	noBase := p.noBase()
	var marked []string
	for _, e := range p.entries() {
		for _, g := range e.Groups {
			if g.Comparison != nil {
				if !noBase || g.Comparison.Kind != comparisonNone || g.Comparison.Commit != nil {
					return fmt.Errorf("group %s of entry %s carries a comparison other than the no-base fact of a plan with no base", g.Configuration, e.Entry)
				}
				if !slices.Contains(g.Flags, noBaseFlag) {
					return fmt.Errorf("group %s of entry %s carries the no-base fact, and its flags do not pass it as %s", g.Configuration, e.Entry, noBaseFlag)
				}
				marked = append(marked, g.Configuration)
			}
			for _, f := range g.Flags {
				if strings.HasPrefix(f, "--test_env=CI_COMPARISON_KIND") && (f != noBaseFlag || g.Comparison == nil) {
					return fmt.Errorf("group %s of entry %s passes %s, and only a group that carries the no-base fact passes %s", g.Configuration, e.Entry, f, noBaseFlag)
				}
				if noBase && f == baseFlag {
					return fmt.Errorf("group %s of entry %s passes %s, and the plan has no base", g.Configuration, e.Entry, f)
				}
			}
		}
	}
	slices.Sort(marked)
	if marked = slices.Compact(marked); !slices.Equal(marked, p.NoBaseConfigurations) {
		return fmt.Errorf("no_base_configurations is %q, and the groups that carry the no-base fact are of %q", p.NoBaseConfigurations, marked)
	}
	return nil
}

// admissionOf records the Dispatch compatibility suite: of each configuration, the tests of its
// pattern sets that declare dispatch_admission, whether or not the run requests them, and the
// repository inputs those tests read. It is nil where no pattern set declares it.
func admissionOf(file *configurations.File, root string, query func(string) ([]target, error), inputs func([]string) ([]string, error)) (*dispatchAdmission, error) {
	var proof *dispatchAdmission
	var roots []string
	for _, c := range file.Configurations {
		suite := c
		suite.PatternSets = nil
		for _, set := range c.PatternSets {
			if set.DispatchAdmission {
				suite.PatternSets = append(suite.PatternSets, set)
			}
		}
		if len(suite.PatternSets) == 0 {
			continue
		}
		if c.Command != "test" {
			return nil, fmt.Errorf("Dispatch compatibility configuration %s must test its targets", c.Name)
		}
		targets, err := query(suite.Expression())
		if err != nil {
			return nil, fmt.Errorf("Dispatch compatibility configuration %s: %v", c.Name, err)
		}
		named := suite.NamedLabels()
		var labels []string
		for _, t := range targets {
			if !t.Manual || named[t.Label] {
				labels = append(labels, t.Label)
			}
		}
		slices.Sort(labels)
		labels = slices.Compact(labels)
		if len(labels) == 0 {
			return nil, fmt.Errorf("Dispatch compatibility configuration %s has no tests", c.Name)
		}
		flags := slices.Clone(nonNil(c.Flags))
		if c.Tag != "" {
			filter, err := configurations.TaggedFilter(root, c.Tag, c.Patterns())
			if err != nil {
				return nil, err
			}
			flags = append(flags, "--test_filter="+filter)
		}
		if proof == nil {
			proof = &dispatchAdmission{SchemaVersion: 1}
		}
		proof.Configurations = append(proof.Configurations, admissionConfiguration{
			Configuration: c.Name, Architecture: c.Architecture,
			StartupFlags: slices.Clone(nonNil(c.StartupFlags)), Flags: flags, RunUnder: c.RunUnder,
			Labels: labels,
		})
		roots = append(roots, labels...)
	}
	if proof == nil {
		return nil, nil
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	var err error
	proof.Inputs, err = inputs(roots)
	if err != nil {
		return nil, fmt.Errorf("Dispatch compatibility input graph: %v", err)
	}
	if len(proof.Inputs) == 0 {
		return nil, fmt.Errorf("Dispatch compatibility input graph has no repository files")
	}
	return proof, nil
}
