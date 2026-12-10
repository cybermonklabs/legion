package main

import (
	"bytes"
	"encoding/json"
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

// TestPlanRunPolicy compares the (configuration, label) pairs the real plan command writes for
// each event, not a policy boolean. A mixed configuration retains its fast labels; browser/build
// groups disappear when held back; overlaps occur once; a full_runs_only set is in no pull
// request's plan, whatever its labels, lanes or approval, and in every full run's, while a set
// named worker-image/worker-image that does not declare the field is in every plan; a fast set on
// either side of a set the plan leaves out stays; no plan changes the configurations it reads;
// and the flags of every retained group and the Dispatch admission evidence stay unchanged. A
// local plan with --no-base requests what a local plan with a base requests, the configurations
// that read the base among them, whose groups alone pass the no-base fact in place of the base.
// A plan of no event name alone, with a base or none, is marked local, so no plan of an event of
// CI is one run --local takes.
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
	// requestedBy is each pair the plan can write, with the set that requests it: "" for a fast
	// set, the lane of a held-back suite's set, or "full runs only" for a full_runs_only set.
	const byField = "full runs only"
	requestedBy := map[[2]string]string{}
	for job, lane := range slowSuites {
		c := configurations.Configuration{Name: "suite-" + job, Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=600"},
			PatternSets: []configurations.PatternSet{{From: job + "/unit", Patterns: []string{"//" + job + ":slow"}}}}
		// The Dispatch admission evidence is the sets that declare it.
		c.PatternSets[0].DispatchAdmission = lane == "dispatch_two_builds"
		if lane == "dispatch_browser" {
			c.Job, c.BrowserJob, c.Architecture = "browser", "alone", "x86-64"
		}
		if lane == "envoy_smoke" {
			c.Command = "build"
		}
		answers[c.Expression()] = []target{{Label: "//" + job + ":slow"}}
		requestedBy[[2]string{c.Name, "//" + job + ":slow"}] = lane
		file.Configurations = append(file.Configurations, c)
	}
	mixed := configurations.Configuration{Name: "mixed", Architecture: "arm64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=900"},
		PatternSets: []configurations.PatternSet{
			{From: "fast/unit", Patterns: []string{"//fast:unit"}},
			{From: "envoy-go/unit", Patterns: []string{"//envoy-go:other", "//fast:unit"}},
		}}
	answers[mixed.Expression()] = []target{{Label: "//fast:unit"}, {Label: "//envoy-go:other"}, {Label: "//fast:unit"}}
	fast := mixed
	fast.PatternSets = fast.PatternSets[:1]
	answers[fast.Expression()] = []target{{Label: "//fast:unit"}}
	requestedBy[[2]string{"mixed", "//fast:unit"}] = ""
	requestedBy[[2]string{"mixed", "//envoy-go:other"}] = "envoy_go"
	// A configuration whose one set, of a job of any name, declares full_runs_only: a pull
	// request's plan leaves out that set, and so the whole configuration.
	image := configurations.Configuration{Name: "x86-64-full-runs", Architecture: "x86-64", Job: "shard", Command: "test",
		Flags:       []string{"--test_timeout=60,300,900,1200", "--test_env=HOME", "--test_env=LEGION_REVISION=0000000000000000000000000000000000000000"},
		PatternSets: []configurations.PatternSet{{From: "image-build/image", FullRunsOnly: true, Patterns: []string{"//image:build", "//image:steps"}}}}
	// The worker image's configuration and set names on a set that declares no full_runs_only:
	// every plan requests it, since the field decides, not a name.
	named := configurations.Configuration{Name: "x86-64-worker-image", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=1200"},
		PatternSets: []configurations.PatternSet{{From: "worker-image/worker-image", Patterns: []string{"//packages/daemon:worker_image"}}}}
	// Fast sets before, between and after a full_runs_only set and a held-back suite's set.
	// Each event's query is of the sets it requests, in their order, so a set that is lost or
	// leaked makes a query the fake holds no answer for.
	around := configurations.Configuration{Name: "around", Architecture: "x86-64", Job: "shard", Command: "test", Flags: []string{"--test_timeout=300"},
		PatternSets: []configurations.PatternSet{
			{From: "fast/before", Patterns: []string{"//around:before"}},
			{From: "image-build/around", FullRunsOnly: true, Patterns: []string{"//around:image"}},
			{From: "fast/between", Patterns: []string{"//around:between"}},
			{From: "envoy-go/unit", Patterns: []string{"//around:envoy_go"}},
			{From: "fast/after", Patterns: []string{"//around:after"}},
		}}
	// answer makes the query of the sets of c at the indexes keep give each pattern of them as
	// a label.
	answer := func(c configurations.Configuration, keep ...int) {
		sets := []configurations.PatternSet{}
		var got []target
		for _, i := range keep {
			sets = append(sets, c.PatternSets[i])
			for _, pattern := range c.PatternSets[i].Patterns {
				got = append(got, target{Label: pattern})
			}
		}
		c.PatternSets = sets
		answers[c.Expression()] = got
	}
	answer(image, 0)
	answer(named, 0)
	answer(around, 0, 1, 2, 3, 4) // a full run
	answer(around, 0, 2, 3, 4)    // an approval, and a pull request with lane:envoy_go
	answer(around, 0, 2, 4)       // any other pull request
	requestedBy[[2]string{image.Name, "//image:build"}] = byField
	requestedBy[[2]string{image.Name, "//image:steps"}] = byField
	requestedBy[[2]string{named.Name, "//packages/daemon:worker_image"}] = ""
	requestedBy[[2]string{"around", "//around:before"}] = ""
	requestedBy[[2]string{"around", "//around:image"}] = byField
	requestedBy[[2]string{"around", "//around:between"}] = ""
	requestedBy[[2]string{"around", "//around:envoy_go"}] = "envoy_go"
	requestedBy[[2]string{"around", "//around:after"}] = ""
	// Two configurations that read the base, a shard's and a lint configuration's: every plan
	// requests them, a plan with no base too.
	readsShard := configurations.Configuration{Name: "arm64-reads-base", Architecture: "arm64", Job: "shard", Command: "test",
		Flags:       []string{"--test_timeout=900", baseFlag, "--test_env=REGISTRY_MODE"},
		PatternSets: []configurations.PatternSet{{From: "registry/registry", Patterns: []string{"//registry:registry_test"}}}}
	readsLint := configurations.Configuration{Name: "lint-reads-base", Architecture: "arm64", Job: "lint", Command: "test", Flags: []string{baseFlag},
		PatternSets: []configurations.PatternSet{{From: "lint/base-reading-steps", Patterns: []string{"//lint:contract", "//lint:boundary"}}}}
	answer(readsShard, 0)
	answer(readsLint, 0)
	requestedBy[[2]string{readsShard.Name, "//registry:registry_test"}] = ""
	requestedBy[[2]string{readsLint.Name, "//lint:contract"}] = ""
	requestedBy[[2]string{readsLint.Name, "//lint:boundary"}] = ""
	file.Configurations = append(file.Configurations, mixed, image, named, around, readsShard, readsLint)
	// wanted says whether a plan requests the pair: a full run requests every pair, an approval
	// every held-back suite's, a pull request the suite of its lane, and none of them but a full
	// run a full_runs_only set's.
	wanted := func(pair [2]string, full, approval bool, lane string) bool {
		switch by := requestedBy[pair]; {
		case full || by == "":
			return true
		case by == byField:
			return false
		default:
			return approval || by == lane
		}
	}
	// The admission evidence holds the whole Dispatch compatibility suite in every event.
	admission := &dispatchAdmission{SchemaVersion: 1, Inputs: []string{"file.txt"}, Configurations: []admissionConfiguration{{
		Configuration: "suite-dispatch-two-builds", Architecture: "arm64", StartupFlags: []string{}, Flags: []string{"--test_timeout=600"}, Labels: []string{"//dispatch-two-builds:slow"},
	}}}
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
		full, approval, none, noBase              bool
		lane                                      string
	}{
		{name: "plain PR", event: "pull_request"},
		{name: "one lane", event: "pull_request", labels: []string{"lane:envoy_go"}, lane: "envoy_go"},
		{name: "case insensitive lane", event: "pull_request", labels: []string{"LANE:ENVOY_GO"}, lane: "envoy_go"},
		{name: "a lane beside worker-image labels", event: "pull_request", labels: []string{"lane:envoy_go", "lane:worker_image", "lane:worker-image"}, lane: "envoy_go"},
		{name: "unknown labels do not bypass", event: "pull_request", labels: []string{"full-ci", "large-pr", "lane:envoy-go", "lane:worker_image", "LANE:WORKER-IMAGE", "worker-image", "lane:worker-image/worker-image"}},
		{name: "trusted large approval", event: "pull_request_review", state: "approved", association: "MEMBER", labels: []string{"large-pr", "lane:worker_image"}, approval: true},
		{name: "installed App approval", event: "pull_request_review", state: "approved", association: "CONTRIBUTOR", userType: "Bot", labels: []string{"large-pr"}, approval: true},
		{name: "full scratch dispatch", event: "workflow_dispatch", full: true},
		{name: "dispatch with formal-models-deep false", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": false, "formal-models-models": ""}, full: true},
		{name: "dispatch with formal-models-deep \"false\"", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": "false"}, full: true},
		// A formal-models-deep dispatch runs the formal models alone: it plans no target, whatever
		// the other fields of its payload say.
		{name: "formal-models-deep dispatch", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": true, "formal-models-models": "airlock"}, labels: []string{"lane:envoy_go"}, none: true},
		{name: "formal-models-deep dispatch as a string", event: "workflow_dispatch", inputs: map[string]any{"formal-models-deep": "true", "formal-models-models": ""}, none: true},
		{name: "main schedule", event: "schedule", full: true},
		{name: "merge group", event: "merge_group", full: true},
		// A local plan names no event and no payload.
		{name: "local plan with no event", full: true},
		// A local plan with --no-base requests the same targets.
		{name: "local plan with no base", full: true, noBase: true},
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
			args := []string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "6", "--shards-arm64", "4", "--registry-mode", "head", "--out", out}
			if tc.noBase {
				args = append(args, "--no-base")
			} else {
				args = append(args, "--base", "HEAD^")
			}
			if tc.event != "" {
				args = append(args, "--event-name", tc.event, "--event-path", event)
			}
			var stdout, stderr bytes.Buffer
			status := runWith(args, &stdout, &stderr, d())
			if status != 0 {
				t.Fatalf("exit %d: %s", status, &stderr)
			}
			p, err := readPlan(out)
			if err != nil {
				t.Fatal(err)
			}
			want := map[[2]string]bool{}
			for pair := range requestedBy {
				if !tc.none && wanted(pair, tc.full, tc.approval, tc.lane) {
					want[pair] = true
				}
			}
			if tc.none && (len(p.Shard) != 0 || len(p.Browser) != 0 || len(p.Lint) != 0) {
				t.Errorf("a formal-models-deep dispatch planned entries: shard %v, browser %v, lint %v", p.Shard, p.Browser, p.Lint)
			}
			if tc.none && !strings.Contains(stderr.String(), "mixed not planned: a formal-models-deep dispatch runs the formal models alone") {
				t.Errorf("the plan does not say why it left the configurations out:\n%s", &stderr)
			}
			leftOut := strings.Contains(stderr.String(), "image-build/image (x86-64-full-runs) left out: it is full_runs_only")
			if pullRequest := !tc.full && !tc.none; leftOut != pullRequest {
				t.Errorf("the plan says it left out the full_runs_only set: %t; want %t:\n%s", leftOut, pullRequest, &stderr)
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
					want := slices.Clone(file.Configurations[at].Flags)
					var mark *comparison
					if tc.noBase && slices.Contains(want, baseFlag) {
						want[slices.Index(want, baseFlag)] = noBaseFlag
						mark = noComparison()
					}
					if !slices.Equal(group.Flags, want) || !reflect.DeepEqual(group.Comparison, mark) {
						t.Errorf("%s: flags %q, comparison %+v; want %q, %+v", group.Configuration, group.Flags, group.Comparison, want, mark)
					}
				}
			}
			if wantNamed := []string{"arm64-reads-base", "lint-reads-base"}; tc.noBase && !slices.Equal(p.NoBaseConfigurations, wantNamed) {
				t.Errorf("no_base_configurations %q; want %q", p.NoBaseConfigurations, wantNamed)
			}
			if !tc.noBase && (p.Comparison != nil || p.NoBaseConfigurations != nil || !fullCommit.MatchString(p.CIBaseSHA)) {
				t.Errorf("a plan with a base holds comparison %+v, no_base_configurations %q, ci_base_sha %q", p.Comparison, p.NoBaseConfigurations, p.CIBaseSHA)
			}
			if p.Local != (tc.event == "") {
				t.Errorf("the plan of the event %q holds local %t; want local in a plan of no event name alone", tc.event, p.Local)
			}
			if !reflect.DeepEqual(p.DispatchAdmission, admission) {
				t.Errorf("dispatch admission %+v; want %+v", p.DispatchAdmission, admission)
			}
		})
	}
	// Every lane adds only its suite, including a mixed configuration's additional labels, and
	// never a full_runs_only set; and no plan changes the configurations it reads.
	before, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, lane := range slowSuites {
		t.Run("lane "+lane, func(t *testing.T) {
			event := filepath.Join(t.TempDir(), "event.json")
			writeJSON(t, event, map[string]any{"pull_request": map[string]any{"labels": []map[string]string{{"name": "lane:" + lane}}}})
			policy, err := readRunPolicy("pull_request", event)
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan(&file, planOptions{root: root, shards: map[string]int{"x86-64": 6, "arm64": 4}, cold: costs, base: "HEAD^", registryMode: "head", policy: policy}, d(), &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			got := map[[2]string]bool{}
			for _, placed := range everyPlaced(p) {
				got[[2]string{placed.configuration, placed.label}] = true
			}
			want := map[[2]string]bool{}
			for pair := range requestedBy {
				if wanted(pair, false, false, lane) {
					want[pair] = true
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("planned %v; want %v", got, want)
			}
		})
	}
	if after, err := json.Marshal(file); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the plans changed the configurations they read (%v):\n%s\nwant\n%s", err, after, before)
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
	if policy, err := readRunPolicy("workflow_dispatch", path); err != nil || !policy.formalModelsDeep || policy.pullRequest || policy.holdBack {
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
	// A full run's policy, a trusted approval's and a pull request's.
	for _, policy := range []runPolicy{{}, {pullRequest: true}, {pullRequest: true, holdBack: true}} {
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
		if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "6", "--shards-arm64", "4", "--base", "HEAD^", "--registry-mode", "head", "--event-name", tc.event, "--event-path", event, "--out", out}, &stdout, &stderr, deps{query: (&fakeQuery{answers: answers}).query}); status != 0 {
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
