package mergebot_test

import (
	"bufio"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// TestMergeBotLogsAnUntestedTreeOnMainAtError checks the log of a landed tree that is not the
// tested tree. Where main did not move under the group's merges and no member left, the trees must
// be equal, so a difference means main holds code no group tested: the bot logs it once at ERROR
// and stops nothing, also where a stage-mode resume finishes the landing. Where main moved or a
// member left, the difference is expected and the bot logs it at INFO.
func TestMergeBotLogsAnUntestedTreeOnMainAtError(t *testing.T) {
	t.Parallel()
	const difference = "main's tree after the group's last merge is not the tested tree"
	requireTreeLog := func(t *testing.T, r *stagingRig, logs string, untested bool) {
		t.Helper()
		staging := "staging=" + r.first(t).ID.String()
		errorLines := logLines(logs, "level=ERROR", staging, "tested_tree=tree")
		infoLines := logLines(logs, "level=INFO", staging, difference)
		switch {
		case untested && (len(errorLines) != 1 || !strings.Contains(errorLines[0], "tree=another-tree") || len(infoLines) != 0):
			t.Fatalf("%d ERROR and %d INFO lines name the tree difference; want one ERROR naming tree=another-tree and no INFO:\n%s", len(errorLines), len(infoLines), logs)
		case !untested && (len(errorLines) != 0 || len(infoLines) != 1):
			t.Fatalf("%d ERROR and %d INFO lines name the tree difference; want one INFO and no ERROR:\n%s", len(errorLines), len(infoLines), logs)
		}
	}
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	for _, row := range []struct {
		name      string
		conflicts map[int][]string
		arrange   func(g *landingGitHub)
		merges    []string
		untested  bool
	}{
		{name: "main_did_not_move_and_no_member_left", arrange: func(*landingGitHub) {}, merges: all, untested: true},
		{name: "main_moved_before_the_first_merge", arrange: func(g *landingGitHub) { g.pushMain() }, merges: all},
		{name: "main_moved_between_merges", arrange: func(g *landingGitHub) {
			g.onMerge = func() { g.onMerge = nil; outsidePush(g) }
		}, merges: all},
		{name: "a_member_left", conflicts: map[int][]string{2: {"pkg/x.go"}}, arrange: func(*landingGitHub) {},
			merges: []string{"merge #1 head-1", "merge #3 head-3", "merge #4 head-4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			withLandingGit(r, g, row.conflicts)
			g.wrongTree = true
			row.arrange(g)
			r.step(t)
			requireLanded(t, r, g, row.merges...)
			requireTreeLog(t, r, r.logs.String(), row.untested)
		})
	}
	t.Run("a_stage_mode_resume_where_main_did_not_move_and_no_member_left", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		g.wrongTree = true
		held := true
		r.b.Stagings = finishHeld{landingStore: r.s, held: &held}
		r.step(t)
		if merges := g.merges(); len(merges) != 4 || landed(t, r) {
			t.Fatalf("merges = %v, landed %t; want every member merged and the finish held; logs=%s", merges, landed(t, r), r.logs.String())
		}
		held = false
		r.b.Modes = mergebot.Modes{stagingRepo: mergebot.ModeStage}
		before := len(r.logs.String())
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("the stage-mode resume did not finish the landing; logs=%s", r.logs.String())
		}
		requireTreeLog(t, r, r.logs.String()[before:], true)
	})
}

type finishHeld struct {
	landingStore
	held *bool
}

func (s finishHeld) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	if *s.held {
		return false, errors.New("the process stopped before the finish")
	}
	return s.landingStore.FinishLanding(ctx, repo, staging)
}
