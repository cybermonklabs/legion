// Package configurations reads the required build and test configurations of ci.yaml.
// bazel-shards plans their targets. bazel-tags checks the Go files those targets compile.
package configurations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// File is .github/ci/configurations.json. The bazel-shards package doc describes its fields.
type File struct {
	About          string            `json:"about,omitempty"`
	HeldBackSuites map[string]string `json:"-"` // Derived from the pattern sets when Read loads the file.
	Configurations []Configuration   `json:"configurations"`
}

// Configuration describes one required build or test invocation before its targets are split.
type Configuration struct {
	Name         string       `json:"name"`
	Architecture string       `json:"architecture"`
	Job          string       `json:"job"`
	BrowserJob   string       `json:"browser_job,omitempty"`
	Command      string       `json:"command"`
	StartupFlags []string     `json:"startup_flags,omitempty"`
	Flags        []string     `json:"flags"`
	Tag          string       `json:"tag,omitempty"`
	RunUnder     string       `json:"run_under,omitempty"`
	PatternSets  []PatternSet `json:"pattern_sets"`
}

// PatternSet is one set of target patterns, read left to right. A leading - subtracts.
type PatternSet struct {
	From     string   `json:"from"`
	HeldBack string   `json:"held_back,omitempty"`
	Patterns []string `json:"patterns"`
}

// tags are the build tags whose tests a configuration may run alone.
// Each has a configuration of the same name in .bazelrc.
var tags = []string{"memory", "multiprocess", "serverchange", "natslive", "twobuild"}

var configurationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var laneName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// shardJobSeconds is the shard job's timeout-minutes in ci.yaml, 60, in seconds. A shard
// configuration states a --test_timeout, and each of its values is under it, so Bazel's deadline
// ends a hung test, and names it, before the runner cancels the job. With none stated, an eternal
// test would take Bazel's default of 3600 seconds, the job's own end.
const shardJobSeconds = 60 * 60

// Read reads the configuration file and refuses a configuration the plan cannot run as written.
func Read(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file File
	input := struct {
		*File
		OldHeldBackSuites json.RawMessage `json:"held_back_suites"`
	}{File: &file}
	if err := decoder.Decode(&input); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if input.OldHeldBackSuites != nil {
		return nil, fmt.Errorf("%s: held_back_suites moved to each pattern set's held_back field", path)
	}
	if err := file.validate(); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return &file, nil
}

func (f *File) validate() error {
	if len(f.Configurations) == 0 {
		return fmt.Errorf("it holds no configuration")
	}
	f.HeldBackSuites = nil
	for _, c := range f.Configurations {
		for _, set := range c.PatternSets {
			if set.HeldBack == "" {
				continue
			}
			job, _, _ := strings.Cut(set.From, "/")
			if lane, ok := f.HeldBackSuites[job]; ok && lane != set.HeldBack {
				return fmt.Errorf("held-back source job %q names both lanes %q and %q", job, lane, set.HeldBack)
			}
			if f.HeldBackSuites == nil {
				f.HeldBackSuites = map[string]string{}
			}
			f.HeldBackSuites[job] = set.HeldBack
		}
	}
	for suite, lane := range f.HeldBackSuites {
		if !configurationName.MatchString(suite) {
			return fmt.Errorf("held-back suite %q is no source-job name of lower-case letters, digits and dashes", suite)
		}
		if !laneName.MatchString(lane) {
			return fmt.Errorf("held-back suite %q names the lane %q, which must start with a lower-case letter and hold lower-case letters, digits and underscores", suite, lane)
		}
	}
	names := map[string]bool{}
	// One runner runs each browser or lint job.
	jobArchitecture := map[string]string{}
	for _, c := range f.Configurations {
		if err := c.validate(); err != nil {
			return fmt.Errorf("configuration %q %v", c.Name, err)
		}
		for _, set := range c.PatternSets {
			job, _, _ := strings.Cut(set.From, "/")
			if lane := f.HeldBackSuites[job]; lane != "" && set.HeldBack == "" {
				return fmt.Errorf("configuration %q has the pattern set of %s with no held_back field, but source job %q names lane %q", c.Name, set.From, job, lane)
			}
		}
		if names[c.Name] {
			return fmt.Errorf("two configurations are named %q", c.Name)
		}
		names[c.Name] = true
		if c.Job == "shard" {
			continue
		}
		job := c.Job
		if c.Job == "browser" {
			job = c.BrowserJob
		}
		if arch, ok := jobArchitecture[job]; ok && arch != c.Architecture {
			return fmt.Errorf("configuration %q runs on %s in the job %s, whose other configurations run on %s: one runner runs that job", c.Name, c.Architecture, job, arch)
		}
		jobArchitecture[job] = c.Architecture
	}
	return nil
}

func (c Configuration) validate() error {
	if !configurationName.MatchString(c.Name) {
		return fmt.Errorf("is no name of lower-case letters, digits and dashes")
	}
	if c.Architecture != "x86-64" && c.Architecture != "arm64" {
		return fmt.Errorf("names the architecture %q, and a configuration runs on x86-64 or arm64", c.Architecture)
	}
	switch c.Job {
	case "browser":
		switch c.BrowserJob {
		case "alone", "multiprocess", "embedder", "visual":
		default:
			return fmt.Errorf("names the browser job %q, which is none of alone, multiprocess, embedder, visual", c.BrowserJob)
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
					return fmt.Errorf("has %s, whose seconds are no whole number", flag)
				}
				if seconds >= shardJobSeconds {
					return fmt.Errorf("has %s and runs in the job shard, which ends at %d seconds (its timeout-minutes): a shard configuration's --test_timeout is under that, so Bazel ends a hung test before the job ends", flag, shardJobSeconds)
				}
			}
		}
		if !stated {
			return fmt.Errorf("runs in the job shard and states no --test_timeout: Bazel's default for an eternal test is %d seconds, the job's own end, so a shard configuration states one whose every value is under that", shardJobSeconds)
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
