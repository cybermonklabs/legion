package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

const planSchema = 1
const baseFlag = "--test_env=CI_BASE_SHA"
const noBaseFlag = "--test_env=CI_COMPARISON_KIND=none"

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func parseAttempt(text string) (int, bool) {
	if text == "" || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(text)
	return n, err == nil && n >= 1
}

func normalizeWorkflow(path string) string {
	if path == "" || strings.Contains(path, "\\") || filepath.IsAbs(path) {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}

type comparison struct {
	Kind   string  `json:"kind"`
	Commit *string `json:"commit"`
}

type shardPlan struct {
	Schema            int                         `json:"schema"`
	SelectionComplete bool                        `json:"selection_complete"`
	PlacementError    string                      `json:"placement_error,omitempty"`
	Head              string                      `json:"head"`
	Event             string                      `json:"event"`
	Profile           string                      `json:"profile"`
	Scope             string                      `json:"scope,omitempty"`
	RunID             string                      `json:"run_id"`
	Attempt           string                      `json:"run_attempt"`
	CIBaseSHA         string                      `json:"ci_base_sha,omitempty"`
	Comparison        *comparison                 `json:"comparison,omitempty"`
	RegistryMode      string                      `json:"registry_mode"`
	Entries           []entry                     `json:"entries"`
	Outputs           map[string]string           `json:"outputs"`
	Requested         map[string]map[string][]int `json:"requested"`
}

type entry struct {
	Entry           string         `json:"entry"`
	Caller          string         `json:"caller"`
	Unit            string         `json:"unit"`
	Leg             int            `json:"leg"`
	Architecture    string         `json:"architecture"`
	Workflow        string         `json:"workflow"`
	Job             string         `json:"job"`
	Matrix          map[string]any `json:"matrix"`
	DeadlineMinutes int            `json:"deadline_minutes"`
	Selected        bool           `json:"selected"`
	Groups          []group        `json:"groups"`
}

type group struct {
	Configuration string   `json:"configuration"`
	Execution     string   `json:"execution"`
	Command       string   `json:"command"`
	StartupFlags  []string `json:"startup_flags"`
	Flags         []string `json:"flags"`
	RunUnder      string   `json:"run_under,omitempty"`
	LabelsFile    string   `json:"labels_file"`
	LabelsSHA256  string   `json:"labels_sha256"`
	Count         int      `json:"count"`
	Labels        []string `json:"-"`
}

type dependencies struct {
	query     func(string) ([]target, error)
	reach     func(string, string) (map[string]bool, error)
	placement func(map[string]string) (map[string]string, error)
}

type planOptions struct {
	root, base, head, event, mode string
	noBase, quality               bool
	only                          string
	deep                          bool
	reached                       map[string]bool
	changedWorkflows              map[string]bool
	bazelrcOptionsChanged         bool
}

func gitOutput(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func runPlan(args []string, stdout, stderr io.Writer, d dependencies) int {
	flags := flag.NewFlagSet("bazel-shards plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	catalog := flags.String("configurations", "", "configured population catalog")
	workflow := flags.String("workflow", "", "root workflow of the checkout")
	out := flags.String("out", "", "new immutable plan path, with label files beside it")
	root := flags.String("root", defaultRoot(), "checkout root")
	base := flags.String("base", "", "actual history comparison base")
	noBase := flags.Bool("no-base", false, "local comparison explicitly has no base")
	quality := flags.Bool("quality", false, "catalog's explicit local-quality projection")
	mode := flags.String("registry-mode", "", "head or merged-range, preserving the real history comparison")
	event := flags.String("event-name", "", "actual GitHub event; trains remain workflow_dispatch")
	eventPath := flags.String("event-path", "", "GitHub event payload")
	bazel := flags.String("bazel", "bazel", "Bazel executable")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	only, deep, scopeErr := eventScope(*event, *eventPath)
	if scopeErr != nil {
		fmt.Fprintln(stderr, scopeErr)
		return 2
	}
	baseGiven := false
	flags.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })
	if flags.NArg() != 0 || *catalog == "" || *workflow == "" || *out == "" || (*mode != "head" && *mode != "merged-range") || (*noBase && (baseGiven || *event != "")) || (*quality && *event != "") || (!*noBase && *base == "" && !deep) {
		fmt.Fprintln(stderr, "bazel-shards plan: requires --configurations, --workflow, --out, --registry-mode head|merged-range, and --base (or local --no-base)")
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*catalog), fromWorkingDirectory(*workflow))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	head, err := gitOutput(*root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	resolvedBase := ""
	if !*noBase && *base != "" {
		resolvedBase, err = gitOutput(*root, "rev-parse", "--verify", *base+"^{commit}")
		if err != nil || !fullCommit.MatchString(resolvedBase) {
			fmt.Fprintln(stderr, "bazel-shards plan: comparison base does not resolve")
			return 1
		}
	}
	scratch, err := os.MkdirTemp("", "bazel-shards-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(scratch)
	if d.query == nil {
		d.query = func(expression string) ([]target, error) { return bazelQuery(*bazel, *root, scratch, expression) }
	}
	opts := planOptions{root: *root, base: resolvedBase, head: head, event: *event, mode: *mode, noBase: *noBase, quality: *quality, only: only, deep: deep}
	// Only pull requests use graph reach. Groups and workflow_dispatch trains request the full
	// required eligible population; their actual comparison base still reaches history readers.
	if (*event == "pull_request" || *quality) && !*noBase {
		if d.reach != nil || baseDiffCompatible(*root, resolvedBase, head) {
			if d.reach == nil {
				d.reach = func(base, head string) (map[string]bool, error) {
					return impactedTargets(*root, *bazel, scratch, base, head, stderr)
				}
			}
			opts.reached, err = d.reach(resolvedBase, head)
			if err == nil {
				opts.changedWorkflows, err = changedWorkflows(*root, resolvedBase, head)
			}
			if err == nil {
				opts.bazelrcOptionsChanged, err = bazelrcOptionsChanged(*root, resolvedBase, head)
			}
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
	}
	p, err := plan(file, opts, d)
	var placementErr error
	if err == nil && (*event != "" || *quality) {
		projectionEvent := *event
		if *quality {
			projectionEvent = "local"
		}
		if d.placement == nil {
			d.placement = func(outputs map[string]string) (map[string]string, error) {
				return projectPlacement(*root, projectionEvent, *eventPath, outputs, stderr)
			}
		}
		var projected map[string]string
		projected, placementErr = d.placement(p.Outputs)
		if projected == nil && placementErr == nil {
			placementErr = fmt.Errorf("placement reader returned no admission metadata")
		}
		if projected != nil {
			p.Outputs = projected
		}
		if placementErr != nil {
			// Enumeration succeeded. Keep its immutable full/raw requested population,
			// but never issue a passing planning verdict or fabricate a held projection.
			p.PlacementError = placementErr.Error()
			p.Outputs["planner_failed"] = "true"
			p.Outputs["held_back"] = ""
			p.Outputs["pull_request_legs"] = ""
		} else {
			err = p.applyPlacement()
		}
	}
	if err == nil {
		err = writePlan(fromWorkingDirectory(*out), p)
	}
	if err != nil {
		fmt.Fprintln(stderr, "bazel-shards plan:", err)
		return 1
	}
	for key, value := range p.Outputs {
		fmt.Fprintf(stdout, "%s=%s\n", key, value)
	}
	if placementErr != nil {
		fmt.Fprintln(stderr, "bazel-shards plan: placement:", placementErr)
		return 1
	}
	return 0
}

// share is the existing contiguous equal-count split, applied before PR placement. A held
// source leg's labels cannot move into its fast sibling when reach or placement changes.
func share(labels []string, legs, leg int) []string {
	used := min(legs, len(labels))
	if used == 0 || leg > used {
		return []string{}
	}
	base, extra := len(labels)/used, len(labels)%used
	start := (leg-1)*base + min(leg-1, extra)
	count := base
	if leg <= extra {
		count++
	}
	return labels[start : start+count]
}

// configured is a catalog configuration with its labels and the inputs of its selection. plan
// reads every configuration before it builds any leg, because reach of one whole_once_selected
// configuration selects every whole_once_selected configuration of its executor job.
type configured struct {
	configurations.Configuration
	caller, unit    string
	eligible, whole bool
	labels          []string
	qualityLabels   map[string]bool
}

func plan(file *configurations.File, opts planOptions, d dependencies) (*shardPlan, error) {
	p := &shardPlan{Schema: planSchema, Head: opts.head, Event: opts.event, RunID: os.Getenv("GITHUB_RUN_ID"), Attempt: os.Getenv("GITHUB_RUN_ATTEMPT"), CIBaseSHA: opts.base, RegistryMode: opts.mode, Entries: []entry{}, Outputs: map[string]string{}}
	p.Profile = "full"
	if opts.event == "pull_request" || opts.quality {
		p.Profile = "pull-request"
	}
	if opts.noBase {
		p.Comparison = &comparison{Kind: "none"}
	}
	if opts.deep {
		p.Scope = "formal-models-deep"
		p.Comparison = &comparison{Kind: "not-required"}
	} else if opts.only != "" {
		p.Scope = opts.only
	}
	queried := map[string][]target{}
	units := map[string]map[string][]int{}
	qualityMarked := false
	configs := make([]configured, 0, len(file.Configurations))
	// wholeJobs holds each executor job, by workflow and job, of which reach selects a
	// whole_once_selected configuration.
	wholeJobs := map[[2]string]bool{}
	for _, c := range file.Configurations {
		if opts.deep {
			continue
		}
		caller, unit, _ := strings.Cut(c.PatternSets[0].From, "/")
		eligible := !(c.Profile == "pull-request" && p.Profile != "pull-request" && opts.event != "schedule" || c.Profile == "full" && p.Profile == "pull-request") && (opts.only == "" || caller == opts.only)
		expression := c.Expression()
		targets, ok := queried[expression]
		if !ok {
			var err error
			targets, err = d.query(expression)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", c.Name, err)
			}
			queried[expression] = targets
		}
		named := c.NamedLabels()
		qualityLabels := map[string]bool{}
		for _, t := range targets {
			qualityLabels[t.Label] = t.Quality
			qualityMarked = qualityMarked || t.Quality
		}
		// Only actual target quality tags establish quality graph readiness; build configurations alone do not.
		var labels []string
		for _, t := range targets {
			if !t.Manual || named[t.Label] {
				labels = append(labels, t.Label)
			}
		}
		slices.Sort(labels)
		labels = slices.Compact(labels)
		if len(labels) == 0 {
			return nil, fmt.Errorf("%s: catalog query produced no targets", c.Name)
		}
		whole := opts.reached == nil || opts.bazelrcOptionsChanged || opts.changedWorkflows[".github/workflows/ci.yaml"] || opts.changedWorkflows[c.Executor.Workflow]
		if opts.reached["//.github/ci/jobs:"+caller+"_steps"] || opts.reached["//.github/ci/jobs:"+unit+"_steps"] {
			whole = true
		}
		if c.WholeOnceSelected && eligible && slices.ContainsFunc(labels, func(label string) bool {
			return (whole || opts.reached[label]) && (!opts.quality || c.Command != "test" || qualityLabels[label])
		}) {
			// Reach selects it as it selects any configuration: a label that the leg filters below
			// keep is reached, or its population runs whole (no base, a changed workflow, a reached
			// steps target). That selects every whole_once_selected configuration of its executor job.
			wholeJobs[[2]string{c.Executor.Workflow, c.Executor.Job}] = true
		}
		configs = append(configs, configured{c, caller, unit, eligible, whole, labels, qualityLabels})
	}
	for _, c := range configs {
		caller, unit, eligible, labels, qualityLabels := c.caller, c.unit, c.eligible, c.labels, c.qualityLabels
		flags := slices.Clone(nonNil(c.Flags))
		if opts.quality && c.Command == "test" {
			flags = append(flags, "--config=quality")
		}
		if opts.noBase {
			for i, flag := range flags {
				if flag == baseFlag {
					flags[i] = noBaseFlag
				}
			}
		}
		if c.Tag != "" {
			// Step-file admission targets are not Go packages and contribute no tagged tests.
			var inputs []string
			for _, label := range labels {
				if !strings.HasPrefix(label, "//.github/") {
					inputs = append(inputs, label)
				}
			}
			filter, err := configurations.TaggedFilter(opts.root, c.Tag, inputs)
			if err != nil {
				return nil, err
			}
			flags = append(flags, "--test_filter="+filter)
		}
		// Once reach selects a whole_once_selected configuration of this executor job, every leg of
		// each such configuration takes its whole share, not its reached subset.
		whole := c.whole || c.WholeOnceSelected && wholeJobs[[2]string{c.Executor.Workflow, c.Executor.Job}]
		for i, matrix := range c.Executor.Matrix {
			mine := slices.Clone(share(labels, len(c.Executor.Matrix), i+1))
			if !whole {
				mine = slices.DeleteFunc(mine, func(label string) bool { return !opts.reached[label] })
			}
			if !eligible {
				mine = []string{}
			} else if opts.quality && c.Command == "test" {
				mine = slices.DeleteFunc(mine, func(label string) bool { return !qualityLabels[label] })
			}
			selected := len(mine) > 0
			e := entry{Entry: c.Name + "-" + strconv.Itoa(i+1), Caller: caller, Unit: unit, Leg: i + 1, Architecture: c.Architecture, Workflow: c.Executor.Workflow, Job: c.Executor.Job, Matrix: matrix, DeadlineMinutes: c.Executor.DeadlineMinutes, Selected: selected,
				Groups: []group{{Configuration: c.Name, Execution: c.Execution, Command: c.Command, StartupFlags: nonNil(c.StartupFlags), Flags: flags, RunUnder: c.RunUnder, Labels: nonNil(mine), Count: len(mine)}}}
			p.Entries = append(p.Entries, e)
			if selected {
				if units[caller] == nil {
					units[caller] = map[string][]int{}
				}
				units[caller][unit] = append(units[caller][unit], i+1)
			}
		}
		output := callerOutput(caller)
		if p.Outputs[output] == "" {
			p.Outputs[output] = "false"
		}
		if len(units[caller][unit]) > 0 {
			p.Outputs[output] = "true"
		}
		if unit == "go-notices" || unit == "dispatch-two-builds-go" {
			p.Outputs[strings.ReplaceAll(unit, "-", "_")] = strconv.FormatBool(len(units[caller][unit]) > 0)
		}
	}
	if opts.quality && !qualityMarked {
		return nil, fmt.Errorf("the configured graph has no actual quality marks; its owning quality source is required")
	}
	raw, _ := json.Marshal(units)
	p.Outputs["bazel_units"] = string(raw)
	p.Outputs["planner_failed"] = "false"
	p.Outputs["held_back"] = "{}"
	p.Outputs["pull_request_legs"] = "{}"
	if err := p.applyPlacement(); err != nil {
		return nil, err
	}
	p.SelectionComplete = true
	return p, nil
}

func callerOutput(caller string) string {
	switch caller {
	case "daemon-go":
		return "daemon_go_tests"
	case "tool-fallback-arm":
		return "tool_fallback"
	default:
		return strings.ReplaceAll(caller, "-", "_")
	}
}

func baseDiffCompatible(root, base, head string) bool {
	if _, err := gitOutput(root, "cat-file", "-e", base+":MODULE.bazel"); err != nil {
		return false
	}
	baseVersion, errBase := gitOutput(root, "show", base+":.bazelversion")
	headVersion, errHead := gitOutput(root, "show", head+":.bazelversion")
	return errBase == nil && errHead == nil && baseVersion == headVersion
}

func (p *shardPlan) applyPlacement() error {
	var held map[string]json.RawMessage
	if err := json.Unmarshal([]byte(p.Outputs["held_back"]), &held); err != nil {
		return fmt.Errorf("missing measured placement projection: %w", err)
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		if p.Profile != "pull-request" {
			continue
		}
		callerHold, ok := held[e.Caller]
		if !ok {
			continue
		}
		if string(callerHold) == "null" {
			e.Selected = false
			continue
		}
		var jobs map[string]json.RawMessage
		if err := json.Unmarshal(callerHold, &jobs); err != nil {
			return err
		}
		jobHold, ok := jobs[e.Job]
		if !ok {
			continue
		}
		if string(jobHold) == "null" {
			e.Selected = false
			continue
		}
		var values []any
		if err := json.Unmarshal(jobHold, &values); err != nil {
			return err
		}
		for _, value := range e.Matrix {
			for _, withheld := range values {
				if fmt.Sprint(value) == fmt.Sprint(withheld) {
					e.Selected = false
				}
			}
		}
	}
	p.Requested = map[string]map[string][]int{}
	for _, e := range p.Entries {
		if e.Selected {
			if p.Requested[e.Caller] == nil {
				p.Requested[e.Caller] = map[string][]int{}
			}
			p.Requested[e.Caller][e.Unit] = append(p.Requested[e.Caller][e.Unit], e.Leg)
		}
	}
	if p.Outputs["raw_bazel_units"] == "" {
		p.Outputs["raw_bazel_units"] = p.Outputs["bazel_units"]
	}
	admitted, err := json.Marshal(p.Requested)
	if err != nil {
		return err
	}
	p.Outputs["bazel_units"] = string(admitted)
	return nil
}

func writePlan(path string, p *shardPlan) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	labelsDir := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) + "-labels"
	if err := os.MkdirAll(filepath.Join(filepath.Dir(path), labelsDir), 0o755); err != nil {
		return err
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		for j := range e.Groups {
			g := &e.Groups[j]
			g.LabelsFile = filepath.ToSlash(filepath.Join(labelsDir, e.Entry+"-"+g.Configuration+".txt"))
			body := []byte(strings.Join(g.Labels, "\n"))
			if len(body) > 0 {
				body = append(body, '\n')
			}
			digest := sha256.Sum256(body)
			g.LabelsSHA256 = hex.EncodeToString(digest[:])
			g.Count = len(g.Labels)
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), g.LabelsFile), body, 0o444); err != nil {
				return err
			}
		}
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o444)
}

func readPlan(path string) (*shardPlan, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var p shardPlan
	if err := decoder.Decode(&p); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("trailing or malformed plan JSON")
	}
	if p.Schema != planSchema || !p.SelectionComplete || !fullCommit.MatchString(p.Head) || p.Entries == nil || p.Outputs == nil {
		return nil, fmt.Errorf("incomplete configured plan")
	}
	plannerFailed := p.Outputs["planner_failed"]
	if plannerFailed != "false" && plannerFailed != "true" || (plannerFailed == "true") != (p.PlacementError != "") {
		return nil, fmt.Errorf("inconsistent planning verdict")
	}
	if !slices.Contains([]string{"full", "pull-request"}, p.Profile) || (p.Event == "pull_request" && p.Profile != "pull-request") || (p.Event != "" && p.Event != "pull_request" && p.Profile != "full") {
		return nil, fmt.Errorf("event and eligible population profile disagree")
	}
	if p.Event == "" && (p.RunID != "" || p.Attempt != "") {
		return nil, fmt.Errorf("local configured plan must not carry CI run identity")
	}
	if p.Attempt != "" {
		if _, ok := parseAttempt(p.Attempt); !ok {
			return nil, fmt.Errorf("invalid plan producer run_attempt %q", p.Attempt)
		}
	}
	if p.RegistryMode != "head" && p.RegistryMode != "merged-range" {
		return nil, fmt.Errorf("invalid history mode")
	}
	if p.Comparison != nil {
		switch p.Comparison.Kind {
		case "none":
			if p.Comparison.Commit != nil || p.CIBaseSHA != "" || p.Event != "" {
				return nil, fmt.Errorf("invalid local no-base comparison")
			}
		case "not-required":
			if p.Comparison.Commit != nil || p.CIBaseSHA != "" || p.Event != "workflow_dispatch" || p.Scope != "formal-models-deep" || len(p.Entries) != 0 {
				return nil, fmt.Errorf("invalid no-history specialized dispatch")
			}
		default:
			return nil, fmt.Errorf("invalid comparison kind")
		}
	} else if !fullCommit.MatchString(p.CIBaseSHA) {
		return nil, fmt.Errorf("missing comparison base")
	}
	seen := map[string]bool{}
	for i := range p.Entries {
		e := &p.Entries[i]
		if e.Entry == "" || seen[e.Entry] || e.Leg < 1 || normalizeWorkflow(e.Workflow) == "" || e.Job == "" || e.DeadlineMinutes < 1 || len(e.Groups) == 0 {
			return nil, fmt.Errorf("invalid or duplicate configured entry %q", e.Entry)
		}
		seen[e.Entry] = true
		groups := map[string]bool{}
		for j := range e.Groups {
			g := &e.Groups[j]
			if g.Configuration == "" || groups[g.Configuration] || (g.Command != "test" && g.Command != "build") || (g.Execution != "bazel" && g.Execution != "native") {
				return nil, fmt.Errorf("invalid configured group in %s", e.Entry)
			}
			groups[g.Configuration] = true
			if filepath.IsAbs(g.LabelsFile) || filepath.Clean(g.LabelsFile) != g.LabelsFile || strings.HasPrefix(g.LabelsFile, "..") || g.LabelsFile == "." {
				return nil, fmt.Errorf("unsafe labels file")
			}
			body, err := os.ReadFile(filepath.Join(filepath.Dir(path), g.LabelsFile))
			if err != nil {
				return nil, err
			}
			digest := sha256.Sum256(body)
			if g.LabelsSHA256 != hex.EncodeToString(digest[:]) {
				return nil, fmt.Errorf("%s: labels digest mismatch", g.LabelsFile)
			}
			g.Labels = strings.Fields(string(body))
			if len(g.Labels) != g.Count || !slices.IsSorted(g.Labels) || len(slices.Compact(slices.Clone(g.Labels))) != g.Count || e.Selected && g.Count == 0 {
				return nil, fmt.Errorf("%s: invalid requested labels", e.Entry)
			}
			for _, label := range g.Labels {
				if !strings.HasPrefix(label, "//") || !strings.Contains(label, ":") {
					return nil, fmt.Errorf("invalid requested label %q", label)
				}
			}
		}
	}
	if p.Requested == nil {
		return nil, fmt.Errorf("missing requested-group inventory")
	}
	for _, e := range p.Entries {
		if e.Selected != slices.Contains(p.Requested[e.Caller][e.Unit], e.Leg) {
			return nil, fmt.Errorf("requested inventory disagrees with group %s", e.Entry)
		}
	}
	for caller, units := range p.Requested {
		for unit, legs := range units {
			for _, leg := range legs {
				found := false
				for _, e := range p.Entries {
					found = found || e.Selected && e.Caller == caller && e.Unit == unit && e.Leg == leg
				}
				if !found {
					return nil, fmt.Errorf("requested group %s/%s leg %d is missing", caller, unit, leg)
				}
			}
		}
	}
	return &p, nil
}

func (p *shardPlan) entry(name string) (entry, bool) {
	for _, e := range p.Entries {
		if e.Entry == name {
			return e, true
		}
	}
	return entry{}, false
}
