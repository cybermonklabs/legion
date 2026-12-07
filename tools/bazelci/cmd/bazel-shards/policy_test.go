package main

import (
	"bytes"
	"fmt"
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
// boolean. A mixed configuration retains its fast labels; browser/build groups disappear when
// held back; overlaps occur once; and the flags of every retained group stay unchanged.
func TestPlanRunPolicy(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	writePreviousPin(t, root, strings.Repeat("a", 40))
	file := configurations.File{HeldBackSuites: slowSuites}
	answers := map[string][]target{}
	d := func() deps {
		return deps{query: (&fakeQuery{answers: answers}).query, inputs: func([]string) ([]string, error) {
			return []string{"file.txt"}, nil
		}}
	}
	wantFull, wantPR := map[[2]string]bool{}, map[[2]string]bool{}
	for job, lane := range slowSuites {
		c := configurations.Configuration{Name: "suite-" + job, Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=600"},
			PatternSets: []configurations.PatternSet{{From: job + "/unit", Patterns: []string{"//" + job + ":slow"}}}}
		if lane == "dispatch_browser" {
			c.Job, c.BrowserJob, c.Architecture = "browser", "alone", "x86-64"
		}
		if lane == "envoy_smoke" {
			c.Command = "build"
		}
		answers[c.Expression()] = []target{{Label: "//" + job + ":slow"}}
		wantFull[[2]string{c.Name, "//" + job + ":slow"}] = true
		file.Configurations = append(file.Configurations, c)
	}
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
	cold := evenColdSeconds(t, file)
	costs, err := readColdSeconds(cold, &file)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, event, state, association, userType string
		labels                                    []string
		inputs                                    map[string]any
		full, none                                bool
		lane                                      string
	}{
		{name: "plain PR", event: "pull_request"},
		{name: "one lane", event: "pull_request", labels: []string{"lane:envoy_go"}, lane: "envoy_go"},
		{name: "case insensitive lane", event: "pull_request", labels: []string{"LANE:ENVOY_GO"}, lane: "envoy_go"},
		{name: "unknown labels do not bypass", event: "pull_request", labels: []string{"full-ci", "large-pr", "lane:envoy-go"}},
		{name: "trusted large approval", event: "pull_request_review", state: "approved", association: "MEMBER", labels: []string{"large-pr"}, full: true},
		{name: "installed App approval", event: "pull_request_review", state: "approved", association: "CONTRIBUTOR", userType: "Bot", labels: []string{"large-pr"}, full: true},
		{name: "full scratch dispatch", event: "workflow_dispatch", full: true},
		{name: "dispatch with formal-models-deep false", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": false, "formal-models-models": ""}, full: true},
		{name: "dispatch with formal-models-deep \"false\"", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": "false"}, full: true},
		// A formal-models-deep dispatch runs the formal models alone: it plans no target, whatever
		// the other fields of its payload say.
		{name: "formal-models-deep dispatch", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": true, "formal-models-models": "airlock"}, labels: []string{"lane:envoy_go"}, none: true},
		{name: "formal-models-deep dispatch as a string", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": "true", "formal-models-models": ""}, none: true},
		{name: "main schedule", event: "schedule", full: true},
		{name: "merge group", event: "merge_group", full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []map[string]string{}
			for _, name := range tc.labels {
				labels = append(labels, map[string]string{"name": name})
			}
			event := filepath.Join(t.TempDir(), "event.json")
			payload := map[string]any{
				"pull_request": map[string]any{"labels": labels},
				"review":       map[string]any{"state": tc.state, "author_association": tc.association, "user": map[string]string{"type": tc.userType}},
			}
			if tc.inputs != nil {
				payload["inputs"] = tc.inputs
			}
			writeJSON(t, event, payload)
			out := filepath.Join(t.TempDir(), "plan.json")
			var stdout, stderr bytes.Buffer
			status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--cold-seconds", cold, "--shards-x64", "6", "--shards-arm64", "4", "--base", "HEAD^", "--registry-mode", "head", "--event-name", tc.event, "--event-path", event, "--out", out}, &stdout, &stderr, d())
			if status != 0 {
				t.Fatalf("exit %d: %s", status, &stderr)
			}
			p, err := readPlan(out)
			if err != nil {
				t.Fatal(err)
			}
			want := map[[2]string]bool{}
			for pair := range wantFull {
				if !tc.none && (tc.full || wantPR[pair] || (tc.lane == "envoy_go" && (pair[0] == "suite-envoy-go" || pair == [2]string{"mixed", "//envoy-go:other"}))) {
					want[pair] = true
				}
			}
			if tc.none && (len(p.Shard) != 0 || len(p.Browser) != 0 || len(p.Lint) != 0) {
				t.Errorf("a formal-models-deep dispatch planned entries: shard %v, browser %v, lint %v", p.Shard, p.Browser, p.Lint)
			}
			if tc.none && !strings.Contains(stderr.String(), "mixed not planned: a formal-models-deep dispatch runs the formal models alone") {
				t.Errorf("the plan does not say why it left the configurations out:\n%s", &stderr)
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
				t.Errorf("planned labels = %v; want %v", seen, want)
			}
			for _, entry := range p.entries() {
				for _, group := range entry.Groups {
					at := slices.IndexFunc(file.Configurations, func(c configurations.Configuration) bool { return c.Name == group.Configuration })
					if !slices.Equal(group.Flags, file.Configurations[at].Flags) {
						t.Errorf("%s changed flags: %v", group.Configuration, group.Flags)
					}
				}
			}
		})
	}
	// Every lane adds only its suite, including a mixed configuration's additional labels.
	for job, lane := range slowSuites {
		t.Run("lane "+lane, func(t *testing.T) {
			p, err := plan(&file, planOptions{root: root, shards: map[string]int{"x86-64": 6, "arm64": 4}, cold: costs, base: "HEAD^", registryMode: "head", policy: runPolicy{pullRequest: true, lanes: map[string]bool{lane: true}}}, d(), &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			got := map[[2]string]bool{}
			for _, placed := range everyPlaced(p) {
				got[[2]string{placed.configuration, placed.label}] = true
			}
			want := map[[2]string]bool{{"mixed", "//fast:unit"}: true, {"suite-" + job, "//" + job + ":slow"}: true}
			if lane == "envoy_go" {
				want[[2]string{"mixed", "//envoy-go:other"}] = true
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("planned %v; want %v", got, want)
			}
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

// TestDispatchPolicyReadsFormalModelsDeep: a dispatch's formal-models-deep is read off its payload
// as a boolean GitHub writes either way; any other value refuses the plan rather than requesting
// every target or none by a guess, and an unreadable payload is refused too. A dispatch with no
// payload named, as a local plan, requests every target.
func TestDispatchPolicyReadsFormalModelsDeep(t *testing.T) {
	for _, value := range []any{"yes", 1, "True", []string{"true"}, map[string]bool{"x": true}, ""} {
		path := filepath.Join(t.TempDir(), "event.json")
		writeJSON(t, path, map[string]any{"inputs": map[string]any{"formal-models-deep": value}})
		if policy, err := readRunPolicy("workflow_dispatch", path); err == nil {
			t.Errorf("formal-models-deep %#v gave %+v; want a refusal", value, policy)
		}
	}
	if _, err := readRunPolicy("workflow_dispatch", filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("accepted an unreadable dispatch event")
	}
	if policy, err := readRunPolicy("workflow_dispatch", ""); err != nil || policy.formalModelsDeep {
		t.Errorf("a dispatch with no payload gave %+v, %v; want every target", policy, err)
	}
	path := filepath.Join(t.TempDir(), "event.json")
	writeJSON(t, path, map[string]any{"inputs": map[string]any{"formal-models-deep": true}})
	if policy, err := readRunPolicy("workflow_dispatch", path); err != nil || !policy.formalModelsDeep || policy.pullRequest {
		t.Errorf("formal-models-deep true gave %+v, %v; want a formal-models-deep policy", policy, err)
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
	costs, err := readColdSeconds(evenColdSeconds(t, file), &file)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []runPolicy{{}, {pullRequest: true}} {
		p, err := plan(&file, planOptions{root: root, shards: map[string]int{"arm64": 1}, cold: costs, base: "HEAD^", registryMode: "head", policy: policy}, deps{query: (&fakeQuery{answers: answers}).query}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Shard[0].Groups[0].Flags; !slices.Equal(got, []string{"--config=memory", "--test_filter=^(TestFast)$,^(TestSlow)$"}) {
			t.Errorf("policy %+v changed flags to %v", policy, got)
		}
	}
}

// TestPlanKeepsTheFastEmbedderOnAPullRequest: browser-embedder holds the held-back full lane's
// set and the fast dispatch-browser-pr set, which share e2e_embedder. The written plan of an
// ordinary pull request keeps the embedder entry with the fast set's labels, e2e_embedder once,
// and the configuration's flags; a merge group's adds the full lane's step target.
func TestPlanKeepsTheFastEmbedderOnAPullRequest(t *testing.T) {
	root, _ := gitRepo(t, "base", "head")
	embedder := configurations.Configuration{Name: "browser-embedder", Architecture: "x86-64", Job: "browser", BrowserJob: "embedder", Command: "test", Flags: []string{"--test_env=LANG=C.UTF-8"},
		PatternSets: []configurations.PatternSet{
			{From: "dispatch-browser/embedder", Patterns: []string{"//.github/ci/jobs:dispatch-browser_steps", "//packages/dispatch:e2e_embedder"}},
			{From: "dispatch-browser-pr/embedder", Patterns: []string{"//.github/ci/jobs:dispatch-browser-pr_steps", "//packages/dispatch:e2e_embedder"}},
		}}
	fast := embedder
	fast.PatternSets = embedder.PatternSets[1:]
	answers := map[string][]target{
		embedder.Expression(): {{Label: "//.github/ci/jobs:dispatch-browser_steps"}, {Label: "//packages/dispatch:e2e_embedder"}, {Label: "//.github/ci/jobs:dispatch-browser-pr_steps"}, {Label: "//packages/dispatch:e2e_embedder"}},
		fast.Expression():     {{Label: "//.github/ci/jobs:dispatch-browser-pr_steps"}, {Label: "//packages/dispatch:e2e_embedder"}},
	}
	configs := filepath.Join(root, "configurations.json")
	writeJSON(t, configs, configurations.File{HeldBackSuites: slowSuites, Configurations: []configurations.Configuration{embedder}})
	cold := evenColdSeconds(t, configurations.File{Configurations: []configurations.Configuration{embedder}})
	event := filepath.Join(t.TempDir(), "event.json")
	writeJSON(t, event, map[string]any{"pull_request": map[string]any{"labels": []any{}}})
	for _, tc := range []struct {
		event string
		want  []string
	}{
		{"pull_request", []string{"//.github/ci/jobs:dispatch-browser-pr_steps", "//packages/dispatch:e2e_embedder"}},
		{"merge_group", []string{"//.github/ci/jobs:dispatch-browser-pr_steps", "//.github/ci/jobs:dispatch-browser_steps", "//packages/dispatch:e2e_embedder"}},
	} {
		out := filepath.Join(t.TempDir(), "plan.json")
		var stdout, stderr bytes.Buffer
		if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--cold-seconds", cold, "--shards-x64", "6", "--shards-arm64", "4", "--base", "HEAD^", "--registry-mode", "head", "--event-name", tc.event, "--event-path", event, "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
			t.Fatalf("%s: exit %d: %s", tc.event, status, &stderr)
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Browser) != 1 || p.Browser[0].Entry != "embedder" || len(p.Browser[0].Groups) != 1 {
			t.Fatalf("%s: browser entries %+v; want the one embedder entry", tc.event, p.Browser)
		}
		group := p.Browser[0].Groups[0]
		if !slices.Equal(group.Labels, tc.want) || !slices.Equal(group.Flags, embedder.Flags) {
			t.Errorf("%s: embedder labels %v, flags %v; want %v and %v", tc.event, group.Labels, group.Flags, tc.want, embedder.Flags)
		}
	}
}
