package main

import (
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
//     ci.yaml predates #8936, which selected as a pull request.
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

// A slow suite's head report has no route here: neither a selected dispatch of the head that
// selected exactly the declared slow suites nor the pull request's own run proves one.
func TestSelectionProblemsRefuseEverySlowHeadSuite(t *testing.T) {
	t.Parallel()
	m := &proofManifest{
		PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"},
		Suites:      []suiteInput{{Suite: "envoy-go", Slow: true}, {Suite: "envoy-go-race", Slow: true}},
	}
	for _, name := range []string{"legacy-selected-dispatch-48952913656.json", "current-pull-request-48944246441.json"} {
		sel := readFixture(t, name)
		problems := selectionProblems(m, &runRecord{Side: "head", Event: sel.EventName, Commit: sel.SHA, Suites: []string{"envoy-go"}, Selection: sel})
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, "slow suite envoy-go has no head route") }) {
			t.Errorf("%s as the head run of slow suite envoy-go: problems %q, want one saying it has no head route", name, problems)
		}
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
		if problems := run(selected, side); len(problems) != 0 {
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
