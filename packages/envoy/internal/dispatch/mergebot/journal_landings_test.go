package mergebot_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The journal records when each layer of a row landed, from what the bot already reads of the
// merge: the committer date of the squash commit its own merge call made, and GitHub's merged_at of
// each pull request it finds merged, confirms from a stack merge, or settles as merged outside its
// landing or as a partial merge. A layer that did not merge records no time.
func TestMergeBotJournalsWhenEachLayerLanded(t *testing.T) {
	t.Run("its own merge call", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.step(t)
		requireLandings(t, r, g, 1, map[int]bool{1: true})
	})
	t.Run("a merge it found done", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		r.step(t)
		requireLandings(t, r, g, 1, map[int]bool{1: true})
	})
	t.Run("a stack merge", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 1
		for range 3 {
			r.step(t)
		}
		requireLandings(t, r, g, 2, map[int]bool{2: true, 3: true})
	})
	t.Run("a merge outside the landing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		g.mu.Lock()
		g.commits["squash-1-of-1"] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
		g.mu.Unlock()
		r.step(t)
		requireLandings(t, r, g, 1, map[int]bool{1: true})
	})
	t.Run("a stack whose lower layer alone merged", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 5
		r.step(t)
		g.mergeOutside(2)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
		}
		g.mu.Unlock()
		r.step(t)
		requireLandings(t, r, g, 2, map[int]bool{2: true, 3: false})
	})
}

// requireLandings holds the journal row of r's staging whose bottom layer is number to record, for
// each of its layers, the time that layer's pull request merged on GitHub where landed says it
// landed, and no time where it says it did not.
func requireLandings(t *testing.T, r *stagingRig, g *landingGitHub, number int, landed map[int]bool) {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if len(a.Layers) == 0 || a.Layers[0].Number != number {
			continue
		}
		if len(a.Layers) != len(landed) {
			t.Fatalf("the row of #%d has layers %+v, want %d", number, a.Layers, len(landed))
		}
		for _, layer := range a.Layers {
			g.mu.Lock()
			want := g.pulls[layer.Number].mergedAt
			g.mu.Unlock()
			if !landed[layer.Number] {
				want = time.Time{}
			}
			if want.IsZero() && landed[layer.Number] {
				t.Fatalf("setup: #%d did not merge on GitHub", layer.Number)
			}
			if !layer.LandedAt.Equal(want) {
				t.Fatalf("the row of #%d records #%d landed at %s, want %s; journal=\n%s", number, layer.Number, layer.LandedAt, want, strings.Join(journal(t, r), "\n"))
			}
		}
		return
	}
	t.Fatalf("the journal holds no row of #%d:\n%s", number, strings.Join(journal(t, r), "\n"))
}
