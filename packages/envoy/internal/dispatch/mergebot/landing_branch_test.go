package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type confirmFailsOnce struct {
	landingStore
	number int
	failed *bool
}

func (s confirmFailsOnce) ConfirmMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, found bool) error {
	if !*s.failed && layers[0].Number == s.number {
		*s.failed = true
		return errors.New("the process stopped before it recorded the merge")
	}
	return s.landingStore.ConfirmMerge(ctx, id, layers, found)
}

// A merge counts as the bot's only where the pull request merged into the landing's branch. The
// bot reads the base after its own squash call answers, when it settles the journal, and when it
// recovers a finished landing in stage mode; a merge into another branch is refused on its row,
// with its own kind also where the squash carries another run's trailers.
func TestMergeBotCountsNoMergeIntoAnotherBranch(t *testing.T) {
	t.Parallel()
	retarget := func(g *landingGitHub, number int) {
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == number {
				g.onMerge = nil
				g.pulls[number].base = "release"
			}
		}
	}
	retargetWithAnotherRun := func(g *landingGitHub, number int) {
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == number {
				g.onMerge = nil
				g.pulls[number].base = "release"
				commit := g.commits[g.main]
				commit.Message += "\n\nTrain-Run: wrong-run"
				g.commits[g.main] = commit
			}
		}
	}
	refused := func(t *testing.T, r *stagingRig, number int) {
		t.Helper()
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(actions, func(a mergebot.MergeAction) bool { return a.Layers[0].Number == number })
		if i < 0 || !actions[i].ConfirmedAt.IsZero() || actions[i].RefusedKind != mergebot.RefusedAnotherBranch ||
			!strings.Contains(actions[i].Refused, fmt.Sprintf("#%d merged into release, not %s", number, botBranch)) {
			t.Fatalf("journal = %+v; want #%d's merge into release refused as none of the bot's", actions, number)
		}
	}
	for _, move := range []struct {
		name     string
		retarget func(*landingGitHub, int)
	}{{"", retarget}, {" with another run's trailers", retargetWithAnotherRun}} {
		t.Run("the squash call answered"+move.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			move.retarget(g, 2)
			r.step(t)
			if failure := landingFailure(t, r); !strings.Contains(failure, "#2 merged into release, not "+botBranch) {
				t.Fatalf("landing failure %q; want the landing to end on #2's merge into another branch", failure)
			}
			refused(t, r, 2)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
				t.Fatalf("merges = %v; want none after #2's merge into another branch", got)
			}
		})
		t.Run("the journal settled after a stop"+move.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			g.lose[2] = true
			move.retarget(g, 2)
			r.step(t)
			r.b.Modes[stagingRepo] = mergebot.ModeStage
			r.step(t)
			if !discarded(t, r) {
				t.Fatalf("setup: the stage-mode step did not end the landing: staging=%+v failure=%q", r.first(t), landingFailure(t, r))
			}
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.step(t)
			refused(t, r, 2)
		})
	}
	t.Run("a finished landing recovered in stage mode", func(t *testing.T) {
		r, g := newLandingRig(t)
		withLandingGit(r, g, nil)
		var failed bool
		r.b.Stagings = confirmFailsOnce{landingStore: r.s, number: 4, failed: &failed}
		r.step(t)
		if got := g.merges(); len(got) != 4 || !failed || landed(t, r) {
			t.Fatalf("setup: merges = %v, #4's confirmation failed %t, landed %t; want four merges and #4 not recorded", got, failed, landed(t, r))
		}
		g.mu.Lock()
		g.pulls[4].base = "release"
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.ModeStage
		r.step(t)
		if failure := landingFailure(t, r); !strings.Contains(failure, "#4 merged into release, not "+botBranch) || landed(t, r) {
			t.Fatalf("landing failure %q, landed %t; want the recovery to end the landing on #4's merge into another branch", failure, landed(t, r))
		}
		refused(t, r, 4)
	})
}
