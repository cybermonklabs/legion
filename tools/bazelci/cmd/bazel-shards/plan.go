package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// shardPlan is the file plan writes: the package doc says what each field is.
type shardPlan struct {
	Head              string             `json:"head"`
	CIBaseSHA         string             `json:"ci_base_sha"`
	RegistryMode      string             `json:"registry_mode"`
	TwoBuildsPrevious *previousBuild     `json:"two_builds_previous,omitempty"`
	DispatchAdmission *dispatchAdmission `json:"dispatch_admission,omitempty"`
	QuerySeconds      float64            `json:"query_seconds"`
	Shard             []entry            `json:"shard"`
	Browser           []entry            `json:"browser"`
	Lint              []entry            `json:"lint"`
}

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
	Entry        string  `json:"entry"`
	Architecture string  `json:"architecture"`
	RunsOn       string  `json:"runs_on"`
	Groups       []group `json:"groups"`
}

// group is the labels of one configuration an entry runs, with that configuration's command.
type group struct {
	Configuration string   `json:"configuration"`
	Command       string   `json:"command"`
	StartupFlags  []string `json:"startup_flags"`
	Flags         []string `json:"flags"`
	RunUnder      string   `json:"run_under,omitempty"`
	LabelsFile    string   `json:"labels_file"`
	Count         int      `json:"count"`
	// Labels is the content of LabelsFile, which writePlan writes and readPlan reads.
	Labels []string `json:"-"`
}

func runPlan(args []string, stderr io.Writer, d deps) int {
	flags := flag.NewFlagSet("bazel-shards plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configs := flags.String("configurations", "", "the configuration file (.github/ci/configurations.json)")
	shardsX64 := flags.Int("shards-x64", 0, "the number of x86-64 shard entries")
	shardsArm64 := flags.Int("shards-arm64", 0, "the number of arm64 shard entries")
	out := flags.String("out", "", "the shard plan to write; its label files go in <stem>-labels beside it")
	base := flags.String("base", "", "the base of the base-reading checks: the commit .github/scripts/edited-migrations-base.sh printed in the changes job")
	registryMode := flags.String("registry-mode", "", "head, or merged-range for a merge group and a dispatch of main: the normalized mode of tools/moves/registry's TestRegistryMoves")
	previous := flags.String("two-builds-previous", "", "a dispatch's two-builds-previous: the commit or tag the two-build tests take as the previous build")
	eventName := flags.String("event-name", "", "the GitHub event: pull_request holds back slow suites, trusted large-PR approvals and full runs include them, and a formal-models-deep workflow_dispatch requests none")
	eventPath := flags.String("event-path", "", "the GitHub event payload, required for pull_request and pull_request_review, and read for a workflow_dispatch's formal-models-deep")
	root := flags.String("root", defaultRoot(), "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command the queries run")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *configs == "" || *out == "" || *shardsX64 < 1 || *shardsArm64 < 1 {
		fmt.Fprintf(stderr, "bazel-shards plan: takes --configurations, --out, and --shards-x64 and --shards-arm64 of at least 1, and no argument\n%s", usage)
		return 2
	}
	if *base == "" {
		fmt.Fprintf(stderr, "bazel-shards plan: takes the run's base as --base <commit>; the base helper must succeed before planning\n%s", usage)
		return 2
	}
	if !slices.Contains(registryModes, *registryMode) {
		fmt.Fprintf(stderr, "bazel-shards plan: takes --registry-mode head or --registry-mode merged-range, not %q\n%s", *registryMode, usage)
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*configs))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 2
	}
	policy, err := readRunPolicy(*eventName, *eventPath)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards plan: %v\n", err)
		return 2
	}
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
	p, err := plan(file, planOptions{
		root:         *root,
		shards:       map[string]int{"x86-64": *shardsX64, "arm64": *shardsArm64},
		base:         *base,
		registryMode: *registryMode,
		previous:     *previous,
		policy:       policy,
	}, d, stderr)
	if err == nil {
		err = writePlan(fromWorkingDirectory(*out), p)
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
		fmt.Fprintf(stderr, "bazel-shards: %s (%s): %d labels in %d configuration groups\n", e.Entry, e.RunsOn, count, len(e.Groups))
	}
	return 0
}

// registryModes are the values of --registry-mode: TestRegistryMoves's head mode, and its
// committed-range mode for a merge group and a dispatch of main.
var registryModes = []string{"head", "merged-range"}

type planOptions struct {
	root         string
	shards       map[string]int // the shard entries of each architecture
	base         string         // the commit --base names
	registryMode string
	previous     string
	policy       runPolicy
}

// plan reads git, queries each configuration and splits the labels into the jobs' entries.
func plan(file *configurations.File, opts planOptions, d deps, log io.Writer) (*shardPlan, error) {
	head, err := gitOutput(opts.root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	p := &shardPlan{Head: head, RegistryMode: opts.registryMode, Shard: []entry{}, Browser: []entry{}, Lint: []entry{}}
	if p.CIBaseSHA, err = baseCommit(opts.root, opts.base); err != nil {
		return nil, err
	}
	if opts.previous != "" {
		if p.TwoBuildsPrevious, err = previousBuildOf(opts.root, head, opts.previous, d, log); err != nil {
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
		filtered := false
		for n, set := range c.PatternSets {
			job, _, _ := strings.Cut(set.From, "/")
			lane := file.HeldBackSuites[job]
			if opts.policy.pullRequest && lane != "" && !opts.policy.lanes[lane] {
				if !filtered {
					selected.PatternSets = slices.Clone(c.PatternSets[:n])
					filtered = true
				}
				fmt.Fprintf(log, "bazel-shards: %s (%s) held back; lane:%s enables it on a pull request\n", set.From, c.Name, lane)
			} else if filtered {
				selected.PatternSets = append(selected.PatternSets, set)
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
			return nil, fmt.Errorf("configuration %s: its query gives no target to %s: %s", c.Name, c.Command, selected.Expression())
		}
		labelsOf[c.Name] = kept
		flagsOf[c.Name] = slices.Clone(nonNil(c.Flags))
		if c.Tag != "" {
			filter, err := taggedFilter(opts.root, c.Tag, c.Patterns())
			if err != nil {
				return nil, fmt.Errorf("configuration %s: %v", c.Name, err)
			}
			flagsOf[c.Name] = append(flagsOf[c.Name], "--test_filter="+filter)
		}
		fmt.Fprintf(log, "bazel-shards: [%d/%d] %s: %d labels (%d manual left out), query %.1fs\n", i+1, len(file.Configurations), c.Name, len(kept), manual, took.Seconds())
	}
	p.QuerySeconds = total.Seconds()
	fmt.Fprintf(log, "bazel-shards: the queries took %.1fs\n", total.Seconds())

	byName := map[string]configurations.Configuration{}
	for _, c := range file.Configurations {
		byName[c.Name] = c
	}
	groupOf := func(name string, labels []string) group {
		c := byName[name]
		return group{
			Configuration: name,
			Command:       c.Command,
			StartupFlags:  slices.Clone(nonNil(c.StartupFlags)),
			Flags:         slices.Clone(flagsOf[name]),
			RunUnder:      c.RunUnder,
			Count:         len(labels),
			Labels:        labels,
		}
	}

	// The shards: each architecture's (label, configuration) pairs, sorted, in contiguous runs.
	for _, arch := range architectures {
		var pairs [][2]string
		for _, c := range file.Configurations {
			if c.Job == "shard" && c.Architecture == arch {
				for _, label := range labelsOf[c.Name] {
					pairs = append(pairs, [2]string{label, c.Name})
				}
			}
		}
		slices.SortFunc(pairs, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
		for n := 1; n <= opts.shards[arch]; n++ {
			mine := share(pairs, opts.shards[arch], n)
			if len(mine) == 0 {
				continue
			}
			byConfiguration := map[string][]string{}
			for _, pair := range mine {
				byConfiguration[pair[1]] = append(byConfiguration[pair[1]], pair[0])
			}
			e := entry{Entry: fmt.Sprintf("%s-%d", arch, n), Architecture: arch, RunsOn: runners[arch]}
			for _, name := range sortedKeys(byConfiguration) {
				e.Groups = append(e.Groups, groupOf(name, byConfiguration[name]))
			}
			p.Shard = append(p.Shard, e)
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
		}
		if job == "lint" {
			p.Lint = append(p.Lint, *e)
		} else {
			p.Browser = append(p.Browser, *e)
		}
	}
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

// share is entry n (from 1) of the given number of contiguous runs of equal count, the first ones
// one longer, as bazel/bazel-select.sh's share splits a unit's labels over its legs.
func share[T any](items []T, entries, n int) []T {
	used := min(entries, len(items))
	if n > used {
		return nil
	}
	base, extra := len(items)/used, len(items)%used
	start := (n-1)*base + min(n-1, extra)
	length := base
	if n <= extra {
		length++
	}
	return items[start : start+length]
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// entries is every entry of the plan: the shards, the browser jobs, lint.
func (p *shardPlan) entries() []entry {
	return append(append(slices.Clone(p.Shard), p.Browser...), p.Lint...)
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
// group's count.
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

func admissionOf(file *configurations.File, root string, query func(string) ([]target, error), inputs func([]string) ([]string, error)) (*dispatchAdmission, error) {
	var proof *dispatchAdmission
	var roots []string
	for _, c := range file.Configurations {
		suite := c
		suite.PatternSets = nil
		for _, set := range c.PatternSets {
			job, _, _ := strings.Cut(set.From, "/")
			if job == "dispatch-two-builds" {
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
			filter, err := taggedFilter(root, c.Tag, c.Patterns())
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
