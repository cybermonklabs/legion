package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func writePayload(t *testing.T, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// drillCatalog is planFixture's catalog with a drill configuration of caller flake-drill beside it.
func drillCatalog(t *testing.T) *configurations.File {
	t.Helper()
	_, catalog := planFixture(t, "merge_group")
	drill := catalog.Configurations[0]
	drill.Name, drill.Profile = "flake-drill", "drill"
	drill.Flags = []string{"--flaky_test_attempts=2"}
	drill.PatternSets = []configurations.PatternSet{{From: "flake-drill/flake-drill", Patterns: []string{"//drill:flaky_test"}}}
	catalog.Configurations = append(catalog.Configurations, drill)
	return catalog
}

func TestTheFlakeDrillRunsAloneAndInItsOwnDispatchOnly(t *testing.T) {
	for _, tc := range []struct {
		name, payload, only string
		refused             bool
	}{
		{"run", `{"inputs":{"flake-drill":"run"}}`, "flake-drill", false},
		{"break", `{"inputs":{"flake-drill":"break"}}`, "flake-drill", false},
		{"none", `{"inputs":{"flake-drill":"none"}}`, "", false},
		{"beside two builds", `{"inputs":{"flake-drill":"run","two-builds-previous":"v1"}}`, "", true},
		{"beside deep models", `{"inputs":{"flake-drill":"break","formal-models-deep":true}}`, "", true},
		{"no such option", `{"inputs":{"flake-drill":"on"}}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			only, _, err := eventScope("workflow_dispatch", writePayload(t, tc.payload))
			if (err != nil) != tc.refused || err == nil && only != tc.only {
				t.Fatalf("scope %q, error %v; want %q, refused %v", only, err, tc.only, tc.refused)
			}
		})
	}
	query := dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//p:test", Manual: true}, {Label: "//drill:flaky_test", Manual: true}}, nil
	}}
	// Every other run, a merge group's and an ordinary dispatch's alike, leaves the drill out.
	for _, event := range []string{"merge_group", "workflow_dispatch", "schedule"} {
		catalog := drillCatalog(t)
		catalog.Configurations[0].PatternSets[0].Patterns = []string{"//p:test"}
		p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: event, mode: "head"}, query)
		if err != nil {
			t.Fatal(err)
		}
		if _, held := p.Requested["flake-drill"]; held || p.Outputs["flake_drill"] != "false" || p.Outputs["caller"] != "true" {
			t.Errorf("%s: requested %v, outputs %v; want the drill left out and the caller in", event, p.Requested, p.Outputs)
		}
	}
	catalog := drillCatalog(t)
	catalog.Configurations[0].PatternSets[0].Patterns = []string{"//p:test"}
	p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head", only: "flake-drill"}, query)
	if err != nil {
		t.Fatal(err)
	}
	if _, held := p.Requested["caller"]; held || p.Outputs["flake_drill"] != "true" || p.Outputs["caller"] != "false" {
		t.Errorf("the drill's dispatch: requested %v, outputs %v; want the drill alone", p.Requested, p.Outputs)
	}
}

func TestTheEvidenceAttemptReachesGroupsTrainsAndStagingAlone(t *testing.T) {
	branches := []string{"force-march/", "automation/merge-bot/"}
	for _, tc := range []struct {
		name, event, payload string
		want                 bool
	}{
		{"merge group", "merge_group", `{`, true},
		{"train", "workflow_dispatch", `{"ref":"refs/heads/force-march/gM127","inputs":{}}`, true},
		{"staging branch", "workflow_dispatch", `{"ref":"refs/heads/automation/merge-bot/a/1","inputs":{}}`, true},
		{"staging input", "workflow_dispatch", `{"ref":"refs/heads/main","inputs":{"merge-bot-staging":"true"}}`, true},
		{"scratch dispatch", "workflow_dispatch", `{"ref":"refs/heads/scratch/force-march/x","inputs":{}}`, false},
		{"a branch the prefix only starts", "workflow_dispatch", `{"ref":"refs/heads/force-marching/x","inputs":{}}`, false},
		{"a tag", "workflow_dispatch", `{"ref":"refs/tags/force-march/x","inputs":{}}`, false},
		{"pull request", "pull_request", `{`, false},
		{"daily run", "schedule", `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := evidenceRun(tc.event, writePayload(t, tc.payload), branches)
			if err != nil || got != tc.want {
				t.Fatalf("evidence %v, error %v; want %v", got, err, tc.want)
			}
		})
	}
	_, catalog := planFixture(t, "merge_group")
	build := catalog.Configurations[0]
	build.Name, build.Command = "built", "build"
	build.PatternSets = []configurations.PatternSet{{From: "builder/unit", Patterns: []string{"//b/..."}}}
	own := catalog.Configurations[0]
	own.Name, own.Flags = "own", []string{"--flaky_test_attempts=3"}
	own.PatternSets = []configurations.PatternSet{{From: "owner/unit", Patterns: []string{"//o/..."}}}
	catalog.Configurations = append(catalog.Configurations, build, own)
	p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "merge_group", mode: "head", evidence: []string{"--flaky_test_attempts=2"}},
		dependencies{query: func(string) ([]target, error) { return []target{{Label: "//p:a_test"}}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string][]string{}
	for _, e := range p.Entries {
		flags[e.Groups[0].Configuration] = e.Groups[0].Flags
	}
	if !slices.Contains(flags["example"], "--flaky_test_attempts=2") || slices.ContainsFunc(flags["built"], func(f string) bool { return strings.HasPrefix(f, "--flaky_test_attempts") }) ||
		!slices.Equal(flags["own"], []string{"--flaky_test_attempts=3"}) {
		t.Errorf("flags %v: want the evidence attempt on the test group, none on the build group, and the group's own attempts kept", flags)
	}
}
