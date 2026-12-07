package main

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// The exact sixteen lanes of d90e503d's ci.yaml, including daemon-go's non-mechanical name.
var slowSuites = map[string]string{
	"daemon-go":             "daemon_go_tests",
	"dispatch-browser":      "dispatch_browser",
	"dispatch-memory":       "dispatch_memory",
	"dispatch-multiprocess": "dispatch_multiprocess",
	"dispatch-two-builds":   "dispatch_two_builds",
	"envoy-go":              "envoy_go",
	"envoy-go-checks":       "envoy_go_checks",
	"envoy-go-claim-model":  "envoy_go_claim_model",
	"envoy-go-race":         "envoy_go_race",
	"envoy-go-race-api":     "envoy_go_race_api",
	"envoy-go-race-docs":    "envoy_go_race_docs",
	"envoy-infra-go":        "envoy_infra_go",
	"envoy-smoke":           "envoy_smoke",
	"pi-legion":             "pi_legion",
	"step-models-chain":     "step_models_chain",
	"test":                  "test",
}

// TestPlanRunPolicy compares the labels written by the real plan command, not just a policy
// boolean. On a pull_request every held-back source of .github/ci/configurations.json is held,
// read from that file: whatever lane: label the pull request carries, its own suite's or every
// one together, in any case, and beside full-ci and large-pr, no label enables a held source, and
// a held source plans no entry. A mixed configuration retains its fast labels; browser/build
// groups disappear when held back; overlaps occur once; and the flags of every retained group
// stay unchanged. A trusted large approval, a dispatch of all, the schedule and a merge group plan
// every held source.
func TestPlanRunPolicy(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	writePreviousPin(t, root, strings.Repeat("a", 40))
	configured, _ := readRepositoryConfigurations(t)
	holds := configured.HeldBackSuites
	if holds["envoy-go"] == "" {
		t.Fatalf("the mixed configuration below holds a set of envoy-go, which %s no longer holds back", repositoryConfigurations)
	}
	file := configurations.File{HeldBackSuites: holds}
	answers := map[string][]target{}
	d := func() deps {
		return deps{query: (&fakeQuery{answers: answers}).query, inputs: func([]string) ([]string, error) {
			return []string{"file.txt"}, nil
		}}
	}
	wantFull, wantPR := map[[2]string]bool{}, map[[2]string]bool{}
	var everyLane []string
	for job, lane := range holds {
		c := configurations.Configuration{Name: "suite-" + job, Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=600"},
			PatternSets: []configurations.PatternSet{{From: job + "/unit", Patterns: []string{"//" + job + ":slow"}}}}
		if job == "dispatch-browser" {
			c.Job, c.BrowserJob, c.Architecture = "browser", "alone", "x86-64"
		}
		if job == "envoy-smoke" {
			c.Command = "build"
		}
		answers[c.Expression()] = []target{{Label: "//" + job + ":slow"}}
		wantFull[[2]string{c.Name, "//" + job + ":slow"}] = true
		file.Configurations = append(file.Configurations, c)
		everyLane = append(everyLane, "lane:"+lane)
	}
	slices.Sort(everyLane)
	slices.SortFunc(file.Configurations, func(a, b configurations.Configuration) int { return strings.Compare(a.Name, b.Name) })
	mixed := configurations.Configuration{Name: "mixed", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"},
		PatternSets: []configurations.PatternSet{
			{From: "fast/unit", Patterns: []string{"//fast:unit"}},
			{From: "envoy-go/unit", Patterns: []string{"//envoy-go:other", "//fast:unit"}},
		}}
	file.Configurations = append(file.Configurations, mixed)
	answers[mixed.Expression()] = []target{{Label: "//fast:unit"}, {Label: "//envoy-go:other"}, {Label: "//fast:unit"}}
	fast := mixed
	fast.PatternSets = fast.PatternSets[:1]
	answers[fast.Expression()] = []target{{Label: "//fast:unit"}}
	wantFull[[2]string{"mixed", "//fast:unit"}] = true
	wantFull[[2]string{"mixed", "//envoy-go:other"}] = true
	wantPR[[2]string{"mixed", "//fast:unit"}] = true
	configs := filepath.Join(root, "configurations.json")
	writeJSON(t, configs, file)

	// check plans the file for an event whose payload carries the labels and the review, with any
	// flags a dispatch takes, and holds the written plan to want, each label once, with its
	// configuration's flags.
	check := func(t *testing.T, event, state, association, userType string, labelNames, flags []string, want map[[2]string]bool) {
		t.Helper()
		labels := []map[string]string{}
		for _, name := range labelNames {
			labels = append(labels, map[string]string{"name": name})
		}
		payload := filepath.Join(t.TempDir(), "event.json")
		writeJSON(t, payload, map[string]any{
			"pull_request": map[string]any{"labels": labels},
			"review":       map[string]any{"state": state, "author_association": association, "user": map[string]string{"type": userType}},
		})
		out := filepath.Join(t.TempDir(), "plan.json")
		var stdout, stderr bytes.Buffer
		status := runWith(append([]string{"plan", "--root", root, "--configurations", configs, "--shards-x64", "6", "--shards-arm64", "4", "--base", "HEAD^", "--registry-mode", "head", "--event-name", event, "--event-path", payload, "--out", out}, flags...), &stdout, &stderr, d())
		if status != 0 {
			log, _, _ := strings.Cut(stderr.String(), "Usage of ")
			t.Fatalf("exit %d: %s", status, strings.TrimSpace(log))
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[[2]string]bool{}
		for _, placed := range everyPlaced(p) {
			pair := [2]string{placed.configuration, placed.label}
			if seen[pair] {
				t.Errorf("duplicate planned target %v", pair)
			}
			seen[pair] = true
		}
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("labels %q: planned labels = %v; want %v", labelNames, seen, want)
		}
		for _, entry := range p.entries() {
			for _, group := range entry.Groups {
				at := slices.IndexFunc(file.Configurations, func(c configurations.Configuration) bool { return c.Name == group.Configuration })
				if !slices.Equal(group.Flags, file.Configurations[at].Flags) {
					t.Errorf("%s changed flags: %v", group.Configuration, group.Flags)
				}
			}
		}
	}

	envoyLane := "lane:" + holds["envoy-go"]
	for _, tc := range []struct {
		name, event, state, association, userType string
		labels, flags                             []string
		full                                      bool
	}{
		{name: "plain PR", event: "pull_request"},
		{name: "one lane", event: "pull_request", labels: []string{envoyLane}},
		{name: "upper-case lane", event: "pull_request", labels: []string{strings.ToUpper(envoyLane)}},
		{name: "mixed-case lane", event: "pull_request", labels: []string{"Lane:" + strings.ToUpper(holds["envoy-go"][:1]) + holds["envoy-go"][1:]}},
		{name: "unknown labels do not bypass", event: "pull_request", labels: []string{"full-ci", "large-pr", "lane:envoy-go"}},
		{name: "every lane together", event: "pull_request", labels: append(slices.Clone(everyLane), "full-ci", "large-pr")},
		{name: "trusted large approval", event: "pull_request_review", state: "approved", association: "MEMBER", labels: []string{"large-pr"}, full: true},
		{name: "installed App approval", event: "pull_request_review", state: "approved", association: "CONTRIBUTOR", userType: "Bot", labels: []string{"large-pr"}, full: true},
		{name: "dispatch of all", event: "workflow_dispatch", flags: []string{"--dispatch-mode", "all"}, full: true},
		{name: "main schedule", event: "schedule", full: true},
		{name: "merge group", event: "merge_group", full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := wantPR
			if tc.full {
				want = wantFull
			}
			check(t, tc.event, tc.state, tc.association, tc.userType, tc.labels, tc.flags, want)
		})
	}
	// No lane label enables its suite, in lower case as the lane workflow wrote it or in upper case.
	for _, lane := range slices.Sorted(maps.Values(holds)) {
		t.Run("lane "+lane, func(t *testing.T) {
			check(t, "pull_request", "", "", "", []string{"lane:" + lane}, nil, wantPR)
			check(t, "pull_request", "", "", "", []string{"LANE:" + strings.ToUpper(lane)}, nil, wantPR)
		})
	}
}

func TestPlanRefusesUntrustedApproval(t *testing.T) {
	for i, fields := range []map[string]any{
		{"pull_request": map[string]any{"labels": []map[string]string{{"name": "large-pr"}}}, "review": map[string]any{"state": "approved", "author_association": "CONTRIBUTOR"}},
		{"pull_request": map[string]any{"labels": []map[string]string{{"name": "large-pr"}}, "draft": true}, "review": map[string]any{"state": "approved", "author_association": "OWNER"}},
		{"pull_request": map[string]any{}, "review": map[string]any{"state": "approved", "author_association": "OWNER"}},
		{"pull_request": map[string]any{"labels": []map[string]string{{"name": "large-pr"}}}, "review": map[string]any{"state": "commented", "author_association": "OWNER"}},
		{},
	} {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("event-%d.json", i))
		writeJSON(t, path, fields)
		if _, err := readRunPolicy("pull_request_review", path); err == nil {
			t.Errorf("accepted untrusted event %v", fields)
		}
	}
	if _, err := readRunPolicy("pull_request", filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("accepted unreadable PR event")
	}
	if _, err := readRunPolicy("push", ""); err == nil {
		t.Error("accepted unsupported event")
	}
}

func TestPlanKeepsTaggedFilterAcrossPolicy(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	goFile(t, filepath.Join(root, "fast", "memory_test.go"), "memory", "func TestFast(t *testing.T) {}")
	goFile(t, filepath.Join(root, "slow", "memory_test.go"), "memory", "func TestSlow(t *testing.T) {}")
	c := configurations.Configuration{Name: "memory", Architecture: "arm64", Job: "shard", Command: "test", Tag: "memory", Flags: []string{"--config=memory"},
		PatternSets: []configurations.PatternSet{{From: "fast/unit", Patterns: []string{"//fast:test"}}, {From: "envoy-go/unit", Patterns: []string{"//slow:test"}}}}
	fast := c
	fast.PatternSets = fast.PatternSets[:1]
	file := configurations.File{HeldBackSuites: slowSuites, Configurations: []configurations.Configuration{c}}
	answers := map[string][]target{c.Expression(): {{Label: "//fast:test"}, {Label: "//slow:test"}}, fast.Expression(): {{Label: "//fast:test"}}}
	for _, policy := range []runPolicy{{}, {pullRequest: true}} {
		p, err := plan(&file, planOptions{root: root, shards: map[string]int{"arm64": 1}, base: "HEAD^", registryMode: "head", policy: policy}, deps{query: (&fakeQuery{answers: answers}).query}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Shard[0].Groups[0].Flags; !slices.Equal(got, []string{"--config=memory", "--test_filter=^(TestFast)$,^(TestSlow)$"}) {
			t.Errorf("policy %+v changed flags to %v", policy, got)
		}
	}
}

// TestPlanHoldsTheEmbedderOnAPullRequest: on an ordinary pull request the plan of
// .github/ci/configurations.json holds the embedder's preview pattern set (dispatch-browser-pr) as
// it holds every held-back suite: with no label, with stale lane: labels in any case, with
// full-ci and with large-pr, browser-embedder, whose full-lane and preview sets share
// e2e_embedder, plans nothing, and the rest of the plan is every set of a source no hold names. A
// merge group plans both of the embedder's sets. It replaces
// TestPlanKeepsTheFastEmbedderOnAPullRequest, which kept the preview set on a pull request: R3
// removes it from the ordinary push.
func TestPlanHoldsTheEmbedderOnAPullRequest(t *testing.T) {
	file, configs := readRepositoryConfigurations(t)
	root, commits, _ := planCheckout(t, file, "base", "head")
	embedder := slices.IndexFunc(file.Configurations, func(c configurations.Configuration) bool { return c.Name == "browser-embedder" })
	if embedder < 0 {
		t.Fatalf("%s holds no browser-embedder", repositoryConfigurations)
	}
	held := func(job string) bool { return file.HeldBackSuites[job] != "" || job == "dispatch-browser-pr" }
	plan := func(t *testing.T, event string, labelNames []string) *shardPlan {
		t.Helper()
		labels := []map[string]string{}
		for _, name := range labelNames {
			labels = append(labels, map[string]string{"name": name})
		}
		payload := filepath.Join(t.TempDir(), "event.json")
		writeJSON(t, payload, map[string]any{"pull_request": map[string]any{"labels": labels}})
		r := runPlanCommand(t, planArgs{root: root, configs: configs, base: commits[0], flags: []string{"--event-name", event, "--event-path", payload}}, deps{query: newSetQuery(file).query, inputs: noInputs})
		if r.status != 0 {
			t.Fatalf("%s with labels %q: %s", event, labelNames, r)
		}
		return r.plan
	}
	q := newSetQuery(file)
	for _, labels := range [][]string{
		nil,
		{"lane:dispatch_browser"},
		{"lane:dispatch_browser_pr", "lane:test"},
		{"LANE:DISPATCH_BROWSER", "Lane:Dispatch_Browser_PR"},
		{"full-ci"},
		{"large-pr"},
		{"large-pr", "full-ci", "lane:dispatch_browser", "lane:dispatch_browser_pr"},
	} {
		t.Run(fmt.Sprintf("pull request labelled %q", labels), func(t *testing.T) {
			p := plan(t, "pull_request", labels)
			for _, e := range p.entries() {
				for _, g := range e.Groups {
					if g.Configuration == "browser-embedder" {
						t.Errorf("an ordinary pull request plans %v of browser-embedder in %s", g.Labels, e.Entry)
					}
				}
			}
			if diff := pairsDiffer(plannedPairs(p), q.wantPairs(file, func(job string) bool { return !held(job) })); diff != "" {
				t.Errorf("an ordinary pull request: %s", diff)
			}
		})
	}
	t.Run("merge group", func(t *testing.T) {
		want := map[[2]string]bool{}
		for _, label := range q.want(file.Configurations[embedder], every) {
			want[[2]string{"browser-embedder", label}] = true
		}
		got := map[[2]string]bool{}
		for pair := range plannedPairs(plan(t, "merge_group", nil)) {
			if pair[0] == "browser-embedder" {
				got[pair] = true
			}
		}
		if diff := pairsDiffer(got, want); diff != "" {
			t.Errorf("a merge group's browser-embedder: %s", diff)
		}
	})
}
