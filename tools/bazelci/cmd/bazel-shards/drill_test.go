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

func TestTheEvidenceAttemptReachesGroupsTrainsStagingAndTheDrillAlone(t *testing.T) {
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
		{"the drill", "workflow_dispatch", `{"ref":"refs/heads/scratch/drill","inputs":{"flake-drill":"break"}}`, true},
		{"a dispatch with no drill", "workflow_dispatch", `{"ref":"refs/heads/scratch/drill","inputs":{"flake-drill":"none"}}`, false},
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
	browser := catalog.Configurations[0]
	browser.Name = "browser"
	browser.PatternSets = []configurations.PatternSet{{From: "browser/unit", Patterns: []string{"//w/..."}}}
	catalog.Configurations = append(catalog.Configurations, build, own, browser)
	evidence := []string{"--nocache_test_results", "--noremote_upload_local_results"}
	p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "merge_group", mode: "head", evidence: evidence, evidenceExcept: []string{"browser"}},
		dependencies{query: func(string) ([]target, error) { return []target{{Label: "//p:a_test"}}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]group{}
	for _, e := range p.Entries {
		groups[e.Groups[0].Configuration] = e.Groups[0]
	}
	// The first invocation keeps the group's own flags, so its results are cached as before.
	if g := groups["example"]; !slices.Equal(g.Evidence, evidence) || slices.ContainsFunc(g.Flags, func(f string) bool {
		return slices.Contains(evidence, f) || strings.HasPrefix(f, "--flaky_test_attempts")
	}) {
		t.Errorf("test group %+v: want the evidence flags for its second invocation alone", g)
	}
	if len(groups["built"].Evidence) != 0 || len(groups["own"].Evidence) != 0 || !slices.Equal(groups["own"].Flags, []string{"--flaky_test_attempts=3"}) {
		t.Errorf("build group %+v, own-attempts group %+v: want no evidence attempt for either, and the group's own attempts kept", groups["built"], groups["own"])
	}
	// A configuration the catalog excepts takes none, as the Playwright suites do.
	if g, held := groups["browser"]; !held || len(g.Evidence) != 0 {
		t.Errorf("excepted group %+v (planned %v): want it planned with no evidence attempt", g, held)
	}
}
