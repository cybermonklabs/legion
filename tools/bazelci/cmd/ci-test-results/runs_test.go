package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) *eventFields {
	t.Helper()
	fields, err := readEventFields(filepath.Join("testdata", "event-fields", name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fields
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
