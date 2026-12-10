package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// runners is the runner label of each architecture a configuration may name.
var runners = map[string]string{"x86-64": "ubuntu-24.04", "arm64": "ubuntu-24.04-arm"}

// architectures is their order in the plan.
var architectures = []string{"x86-64", "arm64"}

// browserJobs is the browser jobs, in their order in the plan.
var browserJobs = []string{"alone", "multiprocess", "embedder", "visual"}

// jobEntry is the entry of the plan a configuration that is no shard's runs in: its browser job,
// or lint.
func jobEntry(c configurations.Configuration) string {
	if c.Job == "browser" {
		return c.BrowserJob
	}
	return c.Job
}

// nonNil is the list, or an empty one for none, so the plan writes [] rather than null.
func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

var fullShardTarget = regexp.MustCompile(`^//packages/dispatch:e2e_full_shard_([0-9]+)$`)

// runBrowserLegs prepares the nightly's two matrices without querying or running any target.
func runBrowserLegs(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards browser-legs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configs := flags.String("configurations", "", "the configuration file (.github/ci/configurations.json)")
	workflow := flags.String("workflow", "", "the workflow whose shard timeout bounds the configurations (.github/workflows/ci.yaml)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *configs == "" || *workflow == "" {
		fmt.Fprintf(stderr, "bazel-shards browser-legs: takes --configurations and --workflow, and no argument\n%s", usage)
		return 2
	}
	file, err := configurations.Read(fromWorkingDirectory(*configs), fromWorkingDirectory(*workflow))
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards browser-legs: %v\n", err)
		return 2
	}
	var legs struct {
		Shards   []int    `json:"shards"`
		Browsers []string `json:"browsers"`
	}
	for _, c := range file.Configurations {
		if c.Name != "x86-64-browser-full" {
			continue
		}
		for _, set := range c.PatternSets {
			for _, pattern := range set.Patterns {
				match := fullShardTarget.FindStringSubmatch(pattern)
				if match == nil {
					continue
				}
				n, err := strconv.Atoi(match[1])
				if err != nil {
					fmt.Fprintf(stderr, "bazel-shards browser-legs: shard target %q: %v\n", pattern, err)
					return 2
				}
				legs.Shards = append(legs.Shards, n)
			}
		}
	}
	slices.Sort(legs.Shards)
	if len(legs.Shards) == 0 {
		fmt.Fprintln(stderr, "bazel-shards browser-legs: x86-64-browser-full lists no shard legs, not 1 to N")
		return 2
	}
	for i, n := range legs.Shards {
		if n != i+1 {
			fmt.Fprintf(stderr, "bazel-shards browser-legs: x86-64-browser-full lists the shard legs %v, not 1 to N\n", legs.Shards)
			return 2
		}
	}
	for _, job := range browserJobs {
		for _, c := range file.Configurations {
			if c.Job == "browser" && c.BrowserJob == job {
				legs.Browsers = append(legs.Browsers, c.Name)
			}
		}
	}
	if len(legs.Browsers) == 0 {
		fmt.Fprintln(stderr, "bazel-shards browser-legs: no browser configuration")
		return 2
	}
	if err := json.NewEncoder(stdout).Encode(legs); err != nil {
		fmt.Fprintf(stderr, "bazel-shards browser-legs: %v\n", err)
		return 1
	}
	return 0
}
