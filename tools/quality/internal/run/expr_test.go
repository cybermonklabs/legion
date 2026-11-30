package run

import (
	"errors"
	"strings"
	"testing"
)

// prContexts is a pull request's contexts as the prepush command builds them.
func prContexts() Contexts {
	return Contexts{
		Github: map[string]any{
			"event_name":  "pull_request",
			"sha":         "c0ffee",
			"ref":         "refs/pull/7/merge",
			"repository":  "cybermonklabs/legion",
			"run_attempt": "1",
			"event": map[string]any{
				"action": "synchronize",
				"pull_request": map[string]any{
					"number": 7.0,
					"draft":  false,
					"labels": []any{map[string]any{"name": "lane:test"}},
					"head":   map[string]any{"sha": "head1", "ref": "feat/x", "repo": map[string]any{"full_name": "cybermonklabs/legion"}},
					"base":   map[string]any{"sha": "base1", "ref": "main"},
				},
				"repository": map[string]any{"full_name": "cybermonklabs/legion", "default_branch": "main"},
			},
		},
		Absent:   map[string]bool{"github.event.merge_group": true},
		Env:      map[string]string{"LANE": "fast"},
		VarsRead: true,
		Vars:     map[string]string{},
		Inputs:   map[string]any{"changes-result": "success", "matched-filters": `["test","docs"]`},
		Needs:    map[string]Need{"changes": {Result: "success", Outputs: map[string]string{"docs": "true", "test": "false"}}},
		Steps: map[string]StepState{
			"filter": {Outputs: map[string]string{"test": "true"}, Outcome: ResultSuccess, Conclusion: ResultSuccess},
		},
		Unread: map[string]string{"cache": "out-of-scope: transport"},
		Runner: map[string]any{"os": "Linux", "arch": "X64", "temp": "/tmp/rt"},
	}
}

func TestConditionReadsTheContexts(t *testing.T) {
	c := prContexts()
	for _, tc := range []struct {
		expr string
		want bool
	}{
		{"", true},
		{"github.event_name == 'pull_request' || github.event_name == 'merge_group'", true},
		{"${{ !github.event.pull_request.draft && (github.event_name != 'merge_group' || github.run_attempt == '1') }}", true},
		{"needs.changes.outputs.docs == 'true'", true},
		{"needs.changes.outputs.test == 'true'", false},
		{"contains(github.event.pull_request.labels.*.name, 'lane:test')", true},
		{"inputs.changes-result != 'success' || inputs.matched-filters == 'all' || contains(fromJSON(inputs.matched-filters), 'docs')", true},
		{"github.event.merge_group.base_sha || steps.filter.outputs.test", true},
		{"${{ !cancelled() }}", true},
		{"failure()", false},
	} {
		got, err := Condition(tc.expr, c)
		if err != nil {
			t.Errorf("Condition(%q): %v", tc.expr, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Condition(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}
	// A failed job: the implicit success() is false, failure() true.
	c.JobStatus = ResultFailure
	if got, _ := Condition("github.event_name == 'pull_request'", c); got {
		t.Error("an implicit success() holds in a failed job")
	}
	if got, _ := Condition("failure()", c); !got {
		t.Error("failure() is false in a failed job")
	}
}

func TestInterpolateWritesValuesAsGitHub(t *testing.T) {
	c := prContexts()
	got, err := Interpolate("sha=${{ github.sha }} n=${{ github.event.pull_request.number }} d=${{ github.event.pull_request.draft }} ${{ format('{0}-{1}', runner.os, runner.arch) }} none=${{ github.event.merge_group.base_sha }} q='${{ 'a}}b' }}'", c)
	if err != nil {
		t.Fatal(err)
	}
	want := "sha=c0ffee n=7 d=false Linux-X64 none= q='a}}b'"
	if got != want {
		t.Fatalf("Interpolate = %q, want %q", got, want)
	}
	if _, err := Interpolate("${{ github.sha ", c); err == nil {
		t.Fatal("an unclosed expression is accepted")
	}
}

// An expression that reads a value this command does not hold is refused, never read as empty.
func TestUnknownContextIsIncomplete(t *testing.T) {
	c := prContexts()
	for _, tc := range []struct{ expr, path string }{
		{"github.event.pull_request.title == 'x'", "github.event.pull_request.title"},
		{"github.event.review.state", "github.event.review"},
		{"github.triggering_actor", "github.triggering_actor"},
		{"secrets.PRIVATE_NAME_TERMS", "secrets.private_name_terms"},
		{"inputs.nope", "inputs.nope"},
		{"needs.build.result == 'success'", "needs.build"},
		{"steps.cache.outputs.cache-hit != 'true'", "steps.cache"},
		{"job.services.postgres.id", "job.services"},
		{"runner.name", "runner.name"},
		{"jobs.x.result", "jobs"},
	} {
		_, err := Condition(tc.expr, c)
		var u *UnknownContextError
		if !errors.As(err, &u) {
			t.Errorf("Condition(%q) = %v, want an *UnknownContextError", tc.expr, err)
			continue
		}
		if u.Path != tc.path {
			t.Errorf("Condition(%q) names %s, want %s", tc.expr, u.Path, tc.path)
		}
		if _, err := Interpolate("x=${{ "+tc.expr+" }}", c); !errors.As(err, &u) {
			t.Errorf("Interpolate of %q = %v, want an *UnknownContextError", tc.expr, err)
		}
	}
	// The repository's variables are unknown until read.
	c.VarsRead = false
	if _, err := Condition("vars.QUALITY_REPORT != 'off'", c); err == nil || !strings.Contains(err.Error(), "variables") {
		t.Errorf("an unread vars context is %v, want refused", err)
	}
	c.VarsRead = true
	if got, err := Condition("vars.QUALITY_REPORT != 'off'", c); err != nil || !got {
		t.Errorf("an unset variable read %v, %v; want true", got, err)
	}
}

// A workflow a pull request starts has no inputs: each reads as null, as GitHub reads the
// workflow_dispatch inputs of a run of another event.
func TestInputsOfAPullRequestRunAreNull(t *testing.T) {
	c := prContexts()
	c.Inputs, c.NoInputs = nil, true
	got, err := Interpolate("[${{ inputs.every-job }}]", c)
	if err != nil || got != "[]" {
		t.Fatalf("inputs.every-job of a pull request's run is %q, %v; want empty", got, err)
	}
	c.NoInputs = false
	if _, err := Interpolate("${{ inputs.every-job }}", c); err == nil {
		t.Fatal("an undeclared input of a called workflow is known")
	}
}

// A secret's value never enters an expression: CI reads it there and this command does not hold
// it, so `if: secrets.X != ”` would decide differently. A step's env that names the secret whole
// is the one place a secret is handed on, and that is no expression evaluation.
func TestSecretsAreNeverReadIntoExpressions(t *testing.T) {
	c := prContexts()
	c.Secrets = map[string]string{"PRIVATE_NAME_TERMS": ""}
	var u *UnknownContextError
	if _, err := Condition("secrets.PRIVATE_NAME_TERMS != ''", c); !errors.As(err, &u) {
		t.Fatalf("a condition on a held secret = %v, want refused", err)
	}
	if _, err := Interpolate("--terms=${{ secrets.PRIVATE_NAME_TERMS }}", c); !errors.As(err, &u) {
		t.Fatalf("a secret written into text = %v, want refused", err)
	}
}

// A step that did not finish (cancelled) never reads as a success to a later condition. act's
// step status holds no cancelled, so it reads as a failure.
func TestACancelledStepIsNoSuccess(t *testing.T) {
	c := prContexts()
	c.Steps = map[string]StepState{"x": {Outcome: ResultCancelled, Conclusion: ResultCancelled}}
	for expr, want := range map[string]bool{"steps.x.outcome == 'success'": false, "steps.x.conclusion == 'success'": false, "steps.x.outcome == 'failure'": true} {
		if got, err := Condition(expr, c); err != nil || got != want {
			t.Errorf("%s is %v, %v; want %v", expr, got, err, want)
		}
	}
}
