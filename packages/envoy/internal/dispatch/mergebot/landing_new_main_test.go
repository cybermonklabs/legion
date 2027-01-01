package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type landingGit struct {
	mergebot.StagingBuilder
	g *landingGitHub
}

func (b landingGit) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if !req.Push {
		numbers := make([]string, len(req.Members))
		for i, m := range req.Members {
			numbers[i] = fmt.Sprintf("#%d", m.Number)
		}
		b.g.mu.Lock()
		b.g.record("git check %s on %s", strings.Join(numbers, ","), req.Base)
		b.g.mu.Unlock()
	}
	return b.StagingBuilder.Stage(ctx, req)
}

func withLandingGit(r *stagingRig, g *landingGitHub) {
	r.b.Builder = landingGit{StagingBuilder: r.builder, g: g}
}

func callIndex(calls []string, call string, from int) int {
	if i := slices.Index(calls[from:], call); i >= 0 {
		return from + i
	}
	return -1
}

func requireLanded(t *testing.T, r *stagingRig, g *landingGitHub, want ...string) {
	t.Helper()
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("merges = %v, want %v; staging = %+v failure = %q calls = %v logs = %s",
			got, want, r.first(t), landingFailure(t, r), g.calls, r.logs.String())
	}
}

func requireDeparture(t *testing.T, r *stagingRig, number int, reason, test string) {
	t.Helper()
	d, ok := departures(t, r, r.first(t).ID)[number]
	if !ok || d.reason != reason || d.test != test {
		t.Fatalf("#%d departure = %+v (%t); want %s naming %q", number, d, ok, reason, test)
	}
}

func sentPushes(r *stagingRig) int {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	return len(r.builder.sent)
}

func requireOneStaging(t *testing.T, r *stagingRig, pushes int) {
	t.Helper()
	if stagings, sent := r.all(t), sentPushes(r); len(stagings) != 1 || sent != pushes {
		t.Fatalf("stagings = %d, pushes %d -> %d; want no new test because main moved", len(stagings), pushes, sent)
	}
}

func landUntilLanded(t *testing.T, r *stagingRig, g *landingGitHub, steps int) {
	t.Helper()
	for range steps {
		if landed(t, r) {
			return
		}
		r.landSteps(t, g, 1)
	}
}

// outsidePush moves main to a commit of no landing. The caller holds g.mu.
func outsidePush(g *landingGitHub) string {
	g.commitN++
	sha := fmt.Sprintf("outside-%d", g.commitN)
	g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
	g.main = sha
	return sha
}

// A change of main during or after the test stops nothing (spec R6): the bot waits until the merge
// window judged the main it finds, has git merge each unit's tested head into that main just before
// the unit's merge, and lands on it with no new test.
func TestMergeBotLandsOnTheNewMain(t *testing.T) {
	t.Parallel()
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	t.Run("main moved before the first merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		g.pushMain()
		moved := g.main
		r.step(t)
		if got := g.merges(); len(got) != 0 || landingFailure(t, r) != "" {
			t.Fatalf("before the window judged the moved main: merges = %v, failure = %q; want a wait", got, landingFailure(t, r))
		}
		for _, m := range r.group.Members {
			if g.check(m.Head) == "success" {
				t.Fatalf("head %s holds merge-bot success before the window judged the moved main", m.Head)
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		if first := g.commits["squash-2-of-1"]; len(first.Parents) != 1 || first.Parents[0] != moved {
			t.Fatalf("#1's squash = %+v; want it on the moved main %s", first, moved)
		}
		if i := callIndex(g.calls, "git check #1 on "+moved, 0); i < 0 || i > callIndex(g.calls, "merge #1 head-1", 0) {
			t.Fatalf("calls = %v; want git to check #1 on the moved main before its merge", g.calls)
		}
		requireOneStaging(t, r, pushes)
	})
	t.Run("main moved between merges", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		var moved string
		g.onMerge = func() {
			if moved == "" {
				moved = outsidePush(g)
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		at := callIndex(g.calls, "merge #1 head-1", 0)
		if check := callIndex(g.calls, "git check #2 on "+moved, at); check < 0 || check > callIndex(g.calls, "merge #2 head-2", at) {
			t.Fatalf("calls = %v; want git to check #2 on the moved main %s before its merge", g.calls, moved)
		}
		if second := g.commits["squash-3-of-2"]; len(second.Parents) != 1 || second.Parents[0] != moved {
			t.Fatalf("#2's squash = %+v; want it on the moved main %s", second, moved)
		}
		requireOneStaging(t, r, pushes)
	})
	t.Run("a member that conflicts with the moved main leaves and the others merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		var moved string
		g.onMerge = func() {
			if moved == "" {
				moved = outsidePush(g)
				r.builder.mu.Lock()
				r.builder.landConflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}, FileCount: 1}
				r.builder.mu.Unlock()
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, "merge #1 head-1", "merge #3 head-3", "merge #4 head-4")
		requireDeparture(t, r, 2, mergebot.LeftConflict, "pkg/x.go")
		if d := departures(t, r, r.first(t).ID); len(d) != 1 {
			t.Fatalf("departures = %+v; want #2 alone", d)
		}
		if callIndex(g.calls, "git check #2 on "+moved, 0) < 0 {
			t.Fatalf("calls = %v; want git to check #2 on the moved main %s", g.calls, moved)
		}
		if lines := logLines(r.logs.String(), "dispatch: merge bot", "#2 conflicts with main"); len(lines) == 0 {
			t.Fatalf("no merge bot line says that #2 conflicts with main:\n%s", r.logs.String())
		}
		requireOneStaging(t, r, pushes)
	})
	t.Run("a merge found done after main moved counts", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		g.lose[2] = true
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == 2 {
				g.onMerge = nil
				outsidePush(g)
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(actions) != 4 || actions[1].ConfirmedAt.IsZero() || actions[1].Layers[0].Commit != g.pulls[2].mergeCommit {
			t.Fatalf("journal = %+v, %v; want #2's merge at its tested head confirmed as the bot's", actions, err)
		}
	})
}

// TestMergeBotStagesNothingFromAGroupJudgedBeforeALandingMerge: a group that the merge window judged
// while a landing was in flight can hold a member that the landing merged after that judgment, on
// the main under that merge. Once the landing ends, the bot stages nothing from such a group (spec
// R6: no group is tested again because main moved), and it stages a group judged on the main it
// finds.
func TestMergeBotStagesNothingFromAGroupJudgedBeforeALandingMerge(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	pushes := sentPushes(r)
	landUntilLanded(t, r, g, 8)
	requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4")
	actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(actions) != 4 || actions[3].Main == "" || actions[3].Main == g.main {
		t.Fatalf("journal = %+v, %v; want #4's merge on the main its last judgment saw", actions, err)
	}
	judged := actions[3].Main
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 4, Head: "head-4"}}, judged
	r.recordGroup(t)
	r.step(t)
	r.step(t)
	if all := r.all(t); len(all) != 1 || sentPushes(r) != pushes {
		t.Fatalf("from a group judged on %s, under #4's merge, the bot started %d stagings and pushes %d -> %d; want none",
			judged, len(all)-1, pushes, sentPushes(r))
	}
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 5, Head: "head-5"}}, g.main
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || !slices.ContainsFunc(all, func(s mergebot.Staging) bool { return s.BaseSHA == g.main }) {
		t.Fatalf("control: from a group judged on %s, the main it finds, the bot started %d stagings, want 1: %+v", g.main, len(all)-1, all)
	}
}
