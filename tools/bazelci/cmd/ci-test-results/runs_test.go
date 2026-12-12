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
		fields := readFixture(t, c.name)
		if fields.PullRequest == nil {
			t.Errorf("%s: no pull request", c.name)
			continue
		}
		if got := fields.PullRequest.Number; c.number == 0 && got != nil || c.number != 0 && (got == nil || *got != c.number) {
			t.Errorf("%s: pull request number %v, want %d", c.name, got, c.number)
		}
		if got := fields.labels(); !slices.Equal(got, c.labels) {
			t.Errorf("%s: labels %v, want %v", c.name, got, c.labels)
		}
	}
	dir := t.TempDir()
	for _, c := range []struct{ labels, want string }{
		{`"lane:test"`, "pull_request.labels is no list"},
		{`[5]`, "pull_request.labels[0]"},
		{`[null]`, "pull_request.labels[0]"},
		{`[""]`, "pull_request.labels[0]"},
		{`[{"color": "BFD4F2"}]`, "pull_request.labels[0]"},
		{`[{"name": 5}]`, "pull_request.labels[0]"},
		{`["lane:test", {"name": "lane:lint"}]`, "pull_request.labels mixes label names and label objects"},
	} {
		name := filepath.Join(dir, "event-fields.json")
		content := `{"event_name": "pull_request", "sha": "fd24ed93ec291f44bc8955d104be76ace649fdcd", "selects_as_pull_request": true, "pull_request": {"number": 8908, "labels": ` + c.labels + `}}`
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readEventFields(name); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("labels %s: %v, want a refusal naming %q", c.labels, err, c.want)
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
