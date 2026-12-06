package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/ci/internal/prtitle"
)

// TestAFailedReadIsAWarning runs edit and completion repair whole with no GITHUB_TOKEN and no gh
// on PATH, so the first read fails: each writes its error outcome and prints the warning, and only
// completion exits 1.
func TestAFailedReadIsAWarning(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	t.Setenv("PATH", t.TempDir())
	rows := []struct {
		name    string
		args    []string
		subject string
		read    string
		status  int
	}{
		{
			name:    "edit repair exits 0",
			args:    []string{"edit", "repair", "--repo", "acme/widgets", "--pull-request", "7358", "--head", head, "--apply"},
			subject: "edit #7358 at " + head,
			read:    "GET repos/acme/widgets/pulls/7358: ",
		},
		{
			name:    "completion repair exits 1",
			args:    []string{"completion", "repair", "--repo", "acme/widgets", "--run", "47575678391", "--apply"},
			subject: "completion, run 47575678391",
			read:    "GET repos/acme/widgets/actions/runs/47575678391: ",
			status:  1,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), row.args, &stdout, &stderr, func(string) string { return "" })
			if status != row.status {
				t.Errorf("exit status %d, want %d; stderr %q", status, row.status, stderr.String())
			}
			var out prtitle.Outcome
			if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
				t.Fatalf("standard output %q is no outcome: %v", stdout.String(), err)
			}
			if out.Result != prtitle.Error || !strings.HasPrefix(out.Reason, row.read) {
				t.Fatalf("outcome %s: %q, want error: %q...", out.Result, out.Reason, row.read)
			}
			lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
			warning := "::warning title=pr-title-repair::" + row.subject + ": error: " + out.Reason
			if len(lines) != 2 || !strings.HasPrefix(lines[0], "pr-title-repair: ") || lines[1] != warning {
				t.Errorf("stderr %q, want the summary line, then %q", lines, warning)
			}
		})
	}
}

func TestAnnotate(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	const refused = "POST repos/acme/widgets/actions/runs/47575678390/rerun: HTTP 403: Resource not accessible by integration"
	const floor = "GET repos/acme/widgets/commits/" + head + "/check-runs was not sent: GitHub's last answer left 40 of 5000 REST calls, and the floor kept is 50"
	rows := []struct {
		name       string
		out        prtitle.Outcome
		annotation string
		status     int
	}{
		{
			name:       "edit: a refused re-run is a warning, and the step stays green",
			out:        prtitle.Outcome{Mode: "edit", PullRequest: 7358, Head: head, Run: 47575678390, Result: prtitle.Error, Reason: refused},
			annotation: "::warning title=pr-title-repair::edit #7358 at " + head + ", run 47575678390: error: " + refused,
		},
		{
			name:       "completion: a refused re-run is a warning, and the run fails",
			out:        prtitle.Outcome{Mode: "completion", PullRequest: 7358, Head: head, TriggerRun: 47575678390, Run: 47575678390, Result: prtitle.Error, Reason: refused},
			annotation: "::warning title=pr-title-repair::completion #7358 at " + head + ", run 47575678390: error: " + refused,
			status:     1,
		},
		{
			name: "completion: a read refused before the pull request is known names the run it was started for",
			out: prtitle.Outcome{Mode: "completion", TriggerRun: 47575678391, Result: prtitle.Error,
				Reason: "GET repos/acme/widgets/actions/runs/47575678391: HTTP 404: Not Found"},
			annotation: "::warning title=pr-title-repair::completion, run 47575678391: error: GET repos/acme/widgets/actions/runs/47575678391: HTTP 404: Not Found",
			status:     1,
		},
		{
			name:       "edit: the budget's floor is a warning, and the step stays green",
			out:        prtitle.Outcome{Mode: "edit", PullRequest: 7358, Head: head, Result: prtitle.Budget, Reason: floor},
			annotation: "::warning title=pr-title-repair::edit #7358 at " + head + ": budget: " + floor,
		},
		{
			name:       "completion: the budget's floor is a warning, and the run fails",
			out:        prtitle.Outcome{Mode: "completion", PullRequest: 7358, Head: head, TriggerRun: 47575678390, Result: prtitle.Budget, Reason: floor},
			annotation: "::warning title=pr-title-repair::completion #7358 at " + head + ", run 47575678390: budget: " + floor,
			status:     1,
		},
		{
			name: "edit: a repair prints no annotation",
			out:  prtitle.Outcome{Mode: "edit", PullRequest: 7358, Head: head, Run: 47575678390, Result: prtitle.Repaired, Reason: "run 47575678390's attempt 1 started before the edit"},
		},
		{
			name: "completion: a repair prints no annotation",
			out:  prtitle.Outcome{Mode: "completion", PullRequest: 7358, Head: head, TriggerRun: 47575678390, Run: 47575678390, Result: prtitle.Repaired, Reason: "run 47575678390's attempt 1 started before the edit"},
		},
		{
			name: "edit: a current-text refusal prints no annotation",
			out:  prtitle.Outcome{Mode: "edit", PullRequest: 7358, Head: head, Run: 47575678390, Result: prtitle.CurrentText, Reason: "no title or body edit came after run 47575678390's attempt 1"},
		},
		{
			name: "completion: a current-text refusal prints no annotation",
			out:  prtitle.Outcome{Mode: "completion", PullRequest: 7358, Head: head, TriggerRun: 47575678390, Run: 47575678390, Result: prtitle.CurrentText, Reason: "no title or body edit came after run 47575678390's attempt 1"},
		},
		{
			name: "a reason's percent sign, carriage return and newline are escaped",
			out: prtitle.Outcome{Mode: "edit", PullRequest: 7358, Head: head, Result: prtitle.Error,
				Reason: "gh api GET repos/acme/widgets/pulls/7358: exit status 1: 100% of\r\nthe budget"},
			annotation: "::warning title=pr-title-repair::edit #7358 at " + head + ": error: gh api GET repos/acme/widgets/pulls/7358: exit status 1: 100%25 of%0D%0Athe budget",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			annotation, status := annotate(row.out)
			if annotation != row.annotation {
				t.Errorf("annotation %q, want %q", annotation, row.annotation)
			}
			if status != row.status {
				t.Errorf("exit status %d, want %d", status, row.status)
			}
		})
	}
}
