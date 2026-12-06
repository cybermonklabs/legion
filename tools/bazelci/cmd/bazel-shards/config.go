package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// configurationsFile is .github/ci/configurations.json: the package doc says what each field is.
type configurationsFile struct {
	About          string            `json:"about,omitempty"`
	HeldBackSuites map[string]string `json:"held_back_suites,omitempty"`
	Configurations []configuration   `json:"configurations"`
}

type configuration struct {
	Name         string       `json:"name"`
	Architecture string       `json:"architecture"`
	Job          string       `json:"job"`
	BrowserJob   string       `json:"browser_job,omitempty"`
	Command      string       `json:"command"`
	StartupFlags []string     `json:"startup_flags,omitempty"`
	Flags        []string     `json:"flags"`
	Tag          string       `json:"tag,omitempty"`
	RunUnder     string       `json:"run_under,omitempty"`
	PatternSets  []patternSet `json:"pattern_sets"`
}

// patternSet is the target patterns of one unit, read left to right, a leading - subtracting.
type patternSet struct {
	From     string   `json:"from"`
	Patterns []string `json:"patterns"`
}

// runners is the runner label of each architecture a configuration may name.
var runners = map[string]string{"x86-64": "ubuntu-24.04", "arm64": "ubuntu-24.04-arm"}

// architectures is their order in the plan.
var architectures = []string{"x86-64", "arm64"}

// browserJobs is the browser jobs, in their order in the plan.
var browserJobs = []string{"alone", "multiprocess", "embedder", "visual"}

// tags is the build tags whose tests a configuration may run alone, each a configuration of
// .bazelrc of the same name.
var tags = []string{"memory", "multiprocess", "serverchange", "natslive", "twobuild"}

var configurationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var laneName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func readConfigurations(path string) (*configurationsFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file configurationsFile
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if err := file.validate(); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return &file, nil
}

// validate refuses a configuration the plan cannot run as written, with the reason.
func (f *configurationsFile) validate() error {
	if len(f.Configurations) == 0 {
		return fmt.Errorf("it holds no configuration")
	}
	names := map[string]bool{}
	// The architecture of each job that is no matrix of shards: one runner runs it.
	jobArchitecture := map[string]string{}
	for job, lane := range f.HeldBackSuites {
		if !configurationName.MatchString(job) || !laneName.MatchString(lane) {
			return fmt.Errorf("held-back suite %q has invalid lane %q", job, lane)
		}
	}
	for _, c := range f.Configurations {
		if err := c.validate(); err != nil {
			return fmt.Errorf("configuration %q %v", c.Name, err)
		}
		if names[c.Name] {
			return fmt.Errorf("two configurations are named %q", c.Name)
		}
		names[c.Name] = true
		if c.Job == "shard" {
			continue
		}
		job := c.jobEntry()
		if arch, ok := jobArchitecture[job]; ok && arch != c.Architecture {
			return fmt.Errorf("configuration %q runs on %s in the job %s, whose other configurations run on %s: one runner runs that job", c.Name, c.Architecture, job, arch)
		}
		jobArchitecture[job] = c.Architecture
	}
	return nil
}

func (c configuration) validate() error {
	if !configurationName.MatchString(c.Name) {
		return fmt.Errorf("is no name of lower-case letters, digits and dashes")
	}
	if _, ok := runners[c.Architecture]; !ok {
		return fmt.Errorf("names the architecture %q, and a configuration runs on x86-64 or arm64", c.Architecture)
	}
	switch c.Job {
	case "browser":
		if !slices.Contains(browserJobs, c.BrowserJob) {
			return fmt.Errorf("names the browser job %q, which is none of %s", c.BrowserJob, strings.Join(browserJobs, ", "))
		}
	case "shard", "lint":
		if c.BrowserJob != "" {
			return fmt.Errorf("names the browser job %q and runs in the job %s", c.BrowserJob, c.Job)
		}
	default:
		return fmt.Errorf("names the job %q, which is none of shard, browser and lint", c.Job)
	}
	if c.Command != "test" && c.Command != "build" {
		return fmt.Errorf("runs bazel %q, and a configuration runs test or build", c.Command)
	}
	if c.Tag != "" {
		if !slices.Contains(tags, c.Tag) {
			return fmt.Errorf("names the tag %q, which is none of %s", c.Tag, strings.Join(tags, ", "))
		}
		if c.Command != "test" {
			return fmt.Errorf("names the tag %q and runs bazel build, which runs no test to filter", c.Tag)
		}
		for _, flag := range c.Flags {
			if strings.HasPrefix(flag, "--test_filter") {
				return fmt.Errorf("names the tag %q and the flag %s: the tag's filter is computed, never written", c.Tag, flag)
			}
		}
	}
	for _, word := range append(append(slices.Clone(c.StartupFlags), c.Flags...), c.RunUnder) {
		if strings.Contains(word, "${{") {
			return fmt.Errorf("has %q, which takes its value from the workflow at run time: a configuration's flags are the same in every run", word)
		}
	}
	if len(c.PatternSets) == 0 {
		return fmt.Errorf("names no target")
	}
	for _, set := range c.PatternSets {
		if set.From == "" {
			return fmt.Errorf("has a pattern set that does not say where it is from")
		}
		if len(set.Patterns) == 0 {
			return fmt.Errorf("has the pattern set of %s, which holds no pattern", set.From)
		}
		for i, pattern := range set.Patterns {
			if pattern == "" || pattern == "-" {
				return fmt.Errorf("has an empty pattern in the set of %s", set.From)
			}
			if i == 0 && strings.HasPrefix(pattern, "-") {
				return fmt.Errorf("starts the set of %s with %s, a subtraction from nothing", set.From, pattern)
			}
		}
	}
	return nil
}

// jobEntry is the entry of the plan a configuration that is no shard's runs in: its browser job,
// or lint.
func (c configuration) jobEntry() string {
	if c.Job == "browser" {
		return c.BrowserJob
	}
	return c.Job
}

// patterns is every pattern of the configuration, in order.
func (c configuration) patterns() []string {
	var out []string
	for _, set := range c.PatternSets {
		out = append(out, set.Patterns...)
	}
	return out
}

// namedLabels is the labels the configuration's patterns name one by one: each pattern that adds
// one target, not a wildcard (`...`, `:all`, `:*`, `:all-targets`) and not a subtraction, as the
// label a query prints (`//a/b` is `//a/b:b`). A manual target runs where a pattern names it and
// nowhere a wildcard alone matches it, as on bazel test's and bazel build's command line.
func (c configuration) namedLabels() map[string]bool {
	named := map[string]bool{}
	for _, pattern := range c.patterns() {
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
	return named
}

// expression is the configuration's query: tests() of the union of its pattern sets for a test
// configuration, the union itself for a build one.
func (c configuration) expression() string {
	sets := make([]string, len(c.PatternSets))
	for i, set := range c.PatternSets {
		sets[i] = setExpression(set.Patterns)
	}
	union := strings.Join(sets, " + ")
	if c.Command == "test" {
		return "tests(" + union + ")"
	}
	return union
}

// setExpression is one set's patterns as a query, read left to right as a command line reads
// them, each word quoted (bazel/bazel_patterns.py's expression); a set of more than one pattern
// comes in parentheses, so a union of sets reads each set whole.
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

// nonNil is the list, or an empty one for none, so the plan writes [] rather than null.
func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
