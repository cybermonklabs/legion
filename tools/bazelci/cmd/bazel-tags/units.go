package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// unitsFile is what `bazel/bazel-select.sh units` prints: each job's units, with their patterns
// and each sub-job that runs one, its runner and the flags of each .github/actions/bazel-test step
// that runs the unit (.github/ci-notes/ci.md, "How the changes job selects jobs and targets with
// Bazel").
type unitsFile map[string]map[string]struct {
	Patterns []string `json:"patterns"`
	Runs     []struct {
		RunsOn string `json:"runs_on"`
		Steps  []struct {
			Command string   `json:"command"`
			Flags   []string `json:"flags"`
		} `json:"steps"`
	} `json:"runs"`
}

// readUnits runs the one reader of the units, from the root of the checkout.
func readUnits(root string) (unitsFile, error) {
	cmd := exec.Command(filepath.Join(root, "bazel", "bazel-select.sh"), "units")
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("bazel/bazel-select.sh units: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var units unitsFile
	if err := json.Unmarshal(out, &units); err != nil {
		return nil, fmt.Errorf("bazel/bazel-select.sh units: %v", err)
	}
	return units, nil
}

// readUnitsFile reads a saved output of `bazel/bazel-select.sh units`.
func readUnitsFile(file string) (unitsFile, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var units unitsFile
	if err := json.Unmarshal(raw, &units); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	return units, nil
}

// unitRun is one bazel-test step of a unit: what it builds, in which configuration, on which
// runner.
type unitRun struct {
	Unit     string   // <job>/<unit>
	Patterns []string // the unit's target patterns, a leading - subtracting
	Command  string   // test or build
	Flags    []string // the flags that choose what Go compiles, --config=ci first
	GOOS     string   // the runner's
	GOARCH   string
}

func (r unitRun) flagText() string { return strings.Join(r.Flags, " ") }

// unitRuns is every bazel-test step of every unit, once each, in an order that keeps runs of
// one configuration together (Bazel keeps its analysis between them).
func unitRuns(units unitsFile) ([]unitRun, error) {
	seen := map[string]bool{}
	var runs []unitRun
	for job, jobUnits := range units {
		for unit, entry := range jobUnits {
			for _, run := range entry.Runs {
				goos, goarch, err := runnerPlatform(run.RunsOn)
				if err != nil {
					return nil, fmt.Errorf("%s/%s: %v", job, unit, err)
				}
				for _, step := range run.Steps {
					flags, err := configFlags(step.Flags)
					if err != nil {
						return nil, fmt.Errorf("%s/%s: %v", job, unit, err)
					}
					if step.Command != "test" && step.Command != "build" {
						return nil, fmt.Errorf("%s/%s: its step runs bazel %q, and a unit runs test or build", job, unit, step.Command)
					}
					r := unitRun{Unit: job + "/" + unit, Patterns: entry.Patterns, Command: step.Command, Flags: flags, GOOS: goos, GOARCH: goarch}
					key := strings.Join([]string{r.Unit, r.Command, r.flagText(), goos, goarch}, "\x00")
					if !seen[key] {
						seen[key] = true
						runs = append(runs, r)
					}
				}
			}
		}
	}
	slices.SortFunc(runs, func(a, b unitRun) int {
		if c := strings.Compare(a.flagText(), b.flagText()); c != 0 {
			return c
		}
		return strings.Compare(a.Unit, b.Unit)
	})
	return runs, nil
}

// configFlags is --config=ci, which .github/actions/bazel-test adds, and the step's flags that
// choose what Go compiles: a --config, a build setting (--@repo//..., --//...), --platforms,
// --define and the compilation mode. The others say how a test runs (--test_*, --run_under,
// --local_test_jobs) or what a binary is stamped with (--stamp, --workspace_status_command), and
// change no file a compile reads.
func configFlags(step []string) ([]string, error) {
	flags := []string{"--config=ci"}
	for _, flag := range step {
		keep := false
		for _, prefix := range []string{"--config=", "--@", "--//", "--platforms=", "--define=", "--compilation_mode="} {
			if strings.HasPrefix(flag, prefix) {
				keep = true
			}
		}
		if !keep {
			continue
		}
		if strings.Contains(flag, "${{") {
			return nil, fmt.Errorf("its flag %s takes its value from the workflow at run time", flag)
		}
		if !slices.Contains(flags, flag) {
			flags = append(flags, flag)
		}
	}
	return flags, nil
}

// runnerPlatform is the GOOS and GOARCH of a GitHub-hosted runner label: the platform a Bazel
// configuration on the host platform builds for there.
func runnerPlatform(label string) (string, string, error) {
	switch {
	case strings.HasPrefix(label, "ubuntu-") && strings.HasSuffix(label, "-arm"):
		return "linux", "arm64", nil
	case strings.HasPrefix(label, "ubuntu-"):
		return "linux", "amd64", nil
	}
	return "", "", fmt.Errorf("it runs on %q, a runner whose platform this program does not know", label)
}

// expression is the patterns as one query, read left to right as a command line reads them
// (bazel/bazel_patterns.py's expression).
func expression(patterns []string) string {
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

// topExpression is the targets the step builds: the tests among the patterns for bazel test (the
// labels the first job and a whole leg give it), the patterns themselves for bazel build.
func (r unitRun) topExpression() string {
	if r.Command == "build" {
		return expression(r.Patterns)
	}
	return "tests(" + expression(r.Patterns) + ")"
}

// closureExpression is every rule of the repository that building the top targets analyses.
func (r unitRun) closureExpression() string {
	return `kind("rule", filter("^//", deps(` + r.topExpression() + `)))`
}
