package main

import "github.com/cybermonklabs/legion/tools/bazelci/configurations"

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
