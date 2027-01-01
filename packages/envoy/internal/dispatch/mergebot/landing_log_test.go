package mergebot_test

import (
	"bufio"
	"strings"
	"testing"
)

func TestMergeBotLandingLogsEachFailureWithItsReason(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = lostStackAnswer{landingGitHub: g}
	holdNewStagings(r)
	r.landSteps(t, g, 2)
	staging := r.first(t).ID.String()
	var lines []string
	scanner := bufio.NewScanner(strings.NewReader(r.logs.String()))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "staging="+staging) && strings.Contains(line, "the stack merge of #3 has no recorded request") && strings.Contains(line, "repo="+stagingRepo) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("landing failure logged %d warnings naming the staging and its reason, want 1:\n%s", len(lines), r.logs.String())
	}
}

// TestMergeBotWarnsOfAMergeCallGitHubDidNotActOn checks that a squash call GitHub answered without
// acting on it, as for bad credentials, a missing permission or a rate limit, is logged once at WARN
// with its reason and pull request: such an answer does not end by itself, and the bot calls again
// after each wait until someone acts.
func TestMergeBotWarnsOfAMergeCallGitHubDidNotActOn(t *testing.T) {
	r, g := newLandingRig(t)
	withLandingGit(r, g, nil)
	g.notApplied = map[int]bool{2: true}
	r.step(t)
	if got := g.merges(); len(got) != 2 || got[1] != "merge #2 head-2" {
		t.Fatalf("merges = %v; want #1, then #2's call GitHub did not act on", got)
	}
	logs := r.logs.String()
	if lines := logLines(logs, "level=WARN", "GitHub did not act on the merge call", "number=2", `reason="Bad credentials"`); len(lines) != 1 {
		t.Fatalf("%d WARN lines name #2's call GitHub did not act on and its reason, want 1:\n%s", len(lines), logs)
	}
	if lines := logLines(logs, "level=INFO", "GitHub did not act on the merge call"); len(lines) != 0 {
		t.Fatalf("the call GitHub did not act on is also logged at INFO: %v", lines)
	}
}
