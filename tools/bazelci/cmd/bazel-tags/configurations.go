package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/bazelci/configurations"
)

// configurationRun is one complete required configuration, before CI splits it into jobs.
// GOOS and GOARCH describe its runner, not the machine that runs this inventory.
type configurationRun struct {
	configurations.Configuration
	GOOS, GOARCH string
}

func (r configurationRun) queryFlags() []string {
	return append([]string{"--config=ci"}, r.Flags...)
}

// configurationRuns includes every required configuration, including suites held back on PRs.
// Similar configurations stay together so Bazel can reuse their analysis.
func configurationRuns(file *configurations.File) ([]configurationRun, error) {
	runs := make([]configurationRun, 0, len(file.Configurations))
	for _, c := range file.Configurations {
		goarch := ""
		switch c.Architecture {
		case "x86-64":
			goarch = "amd64"
		case "arm64":
			goarch = "arm64"
		default:
			return nil, fmt.Errorf("%s: unknown runner architecture %q", c.Name, c.Architecture)
		}
		runs = append(runs, configurationRun{Configuration: c, GOOS: "linux", GOARCH: goarch})
	}
	slices.SortFunc(runs, func(a, b configurationRun) int {
		if c := slices.Compare(a.Flags, b.Flags); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return runs, nil
}

// closureExpression includes configured dependencies. Only the retained top targets start the walk.
func (r configurationRun) closureExpression() string {
	return `kind("rule", filter("^//", deps(` + r.Expression() + `)))`
}

// keepRequired excludes a manual target unless the configuration names it, as the CI plan does.
// A retained target can still reach a manual dependency through its configured edges.
func (o *cqueryOutput) keepRequired(c configurations.Configuration) error {
	named := c.NamedLabels()
	kept := o.Results[:0]
	for _, r := range o.Results {
		if r.Target.Type != "RULE" || r.Target.Rule.Name == "" {
			return fmt.Errorf("configuration %s: its query returned a non-rule target", c.Name)
		}
		manual := false
		for _, attr := range r.Target.Rule.Attribute {
			if attr.Name == "tags" && slices.Contains(attr.StringListValue, "manual") {
				manual = true
			}
		}
		if !manual || named[r.Target.Rule.Name] {
			kept = append(kept, r)
		}
	}
	o.Results = kept
	if len(kept) == 0 {
		return fmt.Errorf("configuration %s: its query gives no target to %s: %s", c.Name, c.Command, c.Expression())
	}
	return nil
}
