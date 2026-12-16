package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixtures under testdata/event-fields are event-fields.json artifacts that real runs of
// ci.yaml recorded:
//
//   - current-pull-request-48944246441.json: pull-request run 48944246441 of #8908, at main's
//     ci.yaml after #8936 (blob 1a34dcbe), which records GitHub's whole pull_request object with
//     its label objects. It is reduced with
//     `jq '{event_name, ref, sha, selects_as_pull_request, pull_request: (.pull_request | {number, draft, labels}), merge_group, inputs}'`,
//     because the pull request's title and body name this deployment's issue keys, which the
//     repository may not hold; each label object is kept whole.
//   - legacy-pull-request-48861162274.json: pull-request run 48861162274 of #8908 before #8936,
//     whose producer recorded the label names alone.
//   - legacy-selected-dispatch-48952913656.json: dispatch run 48952913656 of a branch whose
//     ci.yaml predates #8936, which selected as a pull request with the lane labels it was given.
//   - current-ordinary-dispatch-48952997106.json: dispatch run 48952997106 of a scratch branch
//     after #8936, with every-job false: an ordinary dispatch, which requests the full eligible
//     population. The branch's ci.yaml records its event fields with main's own step.
func readFixture(t *testing.T, name string) *eventFields {
	t.Helper()
	fields, err := readEventFields(filepath.Join("testdata", "event-fields", name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fields
}

// writeEventFields writes event-fields.json content to a new file and returns its path.
func writeEventFields(t *testing.T, content []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "event-fields.json")
	if err := os.WriteFile(name, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestReadEventFieldsReadsBothLabelShapes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		number int64
		labels []string
	}{
		{"current-pull-request-48944246441.json", 8908, []string{"lane:daemon_go_tests"}},
		{"legacy-pull-request-48861162274.json", 8908, []string{"lane:daemon_go_tests"}},
		{"legacy-selected-dispatch-48952913656.json", 0, []string{"lane:envoy_go", "lane:envoy_go_race"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fields := readFixture(t, c.name)
			if fields.PullRequest == nil {
				t.Fatal("no pull request")
			}
			if got := fields.PullRequest.Number; c.number == 0 && got != nil || c.number != 0 && (got == nil || *got != c.number) {
				t.Errorf("pull request number %v, want %d", got, c.number)
			}
			if got := fields.labels(); !slices.Equal(got, c.labels) {
				t.Errorf("labels %v, want %v", got, c.labels)
			}
		})
	}
	t.Run("an empty list", func(t *testing.T) {
		fields, err := readEventFields(writeEventFields(t, []byte(`{"event_name": "pull_request", "sha": "fd24ed93ec291f44bc8955d104be76ace649fdcd", "selects_as_pull_request": true, "pull_request": {"number": 8908, "labels": []}}`)))
		if err != nil {
			t.Fatal(err)
		}
		if fields.PullRequest.Labels == nil || len(fields.labels()) != 0 {
			t.Errorf("labels %#v, want an empty list", fields.PullRequest.Labels)
		}
	})
}

func TestReadEventFieldsRefusesOtherLabelShapes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ labels, want string }{
		{`null`, "pull_request.labels is no list"},
		{`"lane:test"`, "pull_request.labels is no list"},
		{`[5]`, "pull_request.labels[0]"},
		{`[null]`, "pull_request.labels[0]"},
		{`[""]`, "pull_request.labels[0]"},
		{`[{"color": "BFD4F2"}]`, "pull_request.labels[0]"},
		{`[{"name": 5}]`, "pull_request.labels[0]"},
		{`["lane:test", {"name": "lane:lint"}]`, "pull_request.labels mixes label names and label objects"},
	} {
		t.Run(c.labels, func(t *testing.T) {
			content := `{"event_name": "pull_request", "sha": "fd24ed93ec291f44bc8955d104be76ace649fdcd", "selects_as_pull_request": true, "pull_request": {"number": 8908, "labels": ` + c.labels + `}}`
			if _, err := readEventFields(writeEventFields(t, []byte(content))); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want a refusal naming %q", err, c.want)
			}
		})
	}
	// The recorded current pull-request run with only its labels made null.
	t.Run("current-pull-request-48944246441.json with null labels", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "event-fields", "current-pull-request-48944246441.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields["pull_request"].(map[string]any)["labels"] = nil
		content, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readEventFields(writeEventFields(t, content)); err == nil || !strings.Contains(err.Error(), "pull_request.labels is no list: null") {
			t.Errorf("%v, want a refusal naming pull_request.labels", err)
		}
	})
}

func TestSelectionProblemsRefuseASlowHeadSuiteWithOtherLaneLabels(t *testing.T) {
	t.Parallel()
	selected := readFixture(t, "legacy-selected-dispatch-48952913656.json")
	for _, c := range []struct {
		name  string
		slow  []string
		right bool
	}{
		{"exactly the declared slow suites' lane labels", []string{"envoy-go", "envoy-go-race"}, true},
		{"an unneeded slow suite's lane label too", []string{"envoy-go"}, false},
		{"a declared slow suite's lane label missing", []string{"envoy-go", "envoy-go-race", "envoy-go-race-api"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &proofManifest{PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"}}
			for _, suite := range c.slow {
				m.Suites = append(m.Suites, suiteInput{Suite: suite, Slow: true})
			}
			problems := selectionProblems(m, &runRecord{Side: "head", Event: selected.EventName, Commit: selected.SHA, Suites: []string{"envoy-go"}, Selection: selected})
			refused := slices.ContainsFunc(problems, func(p string) bool {
				return strings.HasPrefix(p, "slow suite envoy-go needs an exact-head dispatch selecting exactly")
			})
			if c.right && len(problems) != 0 || !c.right && !refused {
				t.Errorf("labels %v for slow suites %v: problems %q", selected.labels(), c.slow, problems)
			}
		})
	}
}

func TestSelectionProblemsRefuseAFullPopulationDispatch(t *testing.T) {
	t.Parallel()
	m := &proofManifest{
		PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"},
		Suites:      []suiteInput{{Suite: "envoy-go", Slow: true}, {Suite: "envoy-go-race", Slow: true}, {Suite: "daemon-go-tests", Slow: false}},
	}
	run := func(sel *eventFields, side string, suites ...string) []string {
		return selectionProblems(m, &runRecord{Side: side, Event: sel.EventName, Commit: sel.SHA, Suites: suites, Selection: sel})
	}
	ordinary := readFixture(t, "current-ordinary-dispatch-48952997106.json")
	for side, route := range map[string]string{"head": "no selective head proof", "base": "no base proof", "measurement": "no measurement proof"} {
		problems := run(ordinary, side, "envoy-go")
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, route) }) {
			t.Errorf("an ordinary dispatch as the %s run: problems %q, want one naming %q", side, problems, route)
		}
	}
	selected := readFixture(t, "legacy-selected-dispatch-48952913656.json")
	for _, side := range []string{"head", "base", "measurement"} {
		if problems := run(selected, side, "envoy-go", "envoy-go-race"); len(problems) != 0 {
			t.Errorf("a selected dispatch as the %s run: problems %q, want none", side, problems)
		}
	}
	for _, name := range []string{"current-pull-request-48944246441.json", "legacy-pull-request-48861162274.json"} {
		if problems := run(readFixture(t, name), "head", "daemon-go-tests"); len(problems) != 0 {
			t.Errorf("%s as the head run: problems %q, want none", name, problems)
		}
	}
	number := int64(8908)
	for _, c := range []struct {
		name string
		sel  eventFields
	}{
		{"a dispatch that selects as a pull request but records none", eventFields{EventName: "workflow_dispatch", SHA: ordinary.SHA, SelectsAsPullRequest: true}},
		{"a dispatch that records a pull request but does not select as one", eventFields{EventName: "workflow_dispatch", SHA: ordinary.SHA, PullRequest: &pullRequestFields{}}},
		{"a pull request run that does not select as one", eventFields{EventName: "pull_request", SHA: ordinary.SHA, PullRequest: &pullRequestFields{Number: &number}}},
	} {
		if problems := run(&c.sel, "base"); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "matches no selection ci.yaml records") }) {
			t.Errorf("%s: problems %q, want one refusing its shape", c.name, problems)
		}
	}
}

func TestEveryJobLeavesOutEachDispatchThatRunsAJobAlone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, ref string
		inputs    string
		want      bool
	}{
		{"an ordinary dispatch of a branch", "refs/heads/feature", `{}`, false},
		{"an every-job dispatch of a branch", "refs/heads/feature", `{"every-job": "true"}`, true},
		{"a dispatch of main", "refs/heads/main", `{}`, true},
		{"a dispatch of a tag", "refs/tags/v1", `{}`, true},
		{"a two-builds-previous dispatch of a tag", "refs/tags/v1", `{"two-builds-previous": "v0"}`, false},
		{"a formal-models-deep dispatch of main", "refs/heads/main", `{"formal-models-deep": "true"}`, false},
		{"a lean-cores-depth dispatch of a tag", "refs/tags/v1", `{"lean-cores-depth": "ci"}`, false},
		{"a lean-cores-depth dispatch of a branch with every-job", "refs/heads/feature", `{"every-job": "true", "lean-cores-depth": "deep"}`, false},
		{"an empty lean-cores-depth on main", "refs/heads/main", `{"lean-cores-depth": ""}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			content := `{"event_name": "workflow_dispatch", "ref": "` + c.ref + `", "sha": "fd24ed93ec291f44bc8955d104be76ace649fdcd", "inputs": ` + c.inputs + `}`
			fields, err := readEventFields(writeEventFields(t, []byte(content)))
			if err != nil {
				t.Fatal(err)
			}
			if got := fields.everyJob(); got != c.want {
				t.Errorf("everyJob() = %v, want %v", got, c.want)
			}
		})
	}
}
