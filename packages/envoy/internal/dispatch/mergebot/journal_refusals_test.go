package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestRefusalKindsAreTheKindsOfTheTableEachOnce(t *testing.T) {
	t.Parallel()
	kinds := make([]string, len(mergebot.Refusals))
	for i, refusal := range mergebot.Refusals {
		kinds[i] = refusal.Kind
	}
	if !slices.Equal(mergebot.RefusalKinds, kinds) {
		t.Errorf("RefusalKinds is %q, want the kinds of Refusals, %q", mergebot.RefusalKinds, kinds)
	}
	for i, kind := range kinds {
		switch {
		case kind == "":
			t.Error(`Refusals holds the kind "", which a row no refusal stopped holds`)
		case slices.Contains(kinds[:i], kind):
			t.Errorf("Refusals names the kind %s twice", kind)
		}
	}
}

func TestMergeBotJournalsEachRefusalsKindAndTimes(t *testing.T) {
	t.Run("GitHub refuses the merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.refuse[2] = "Pull Request is not mergeable"
		r.landSteps(t, g, 2)
		if a := refusedRow(t, r, 2, mergebot.RefusedByGitHub); a.Refused != "Pull Request is not mergeable" {
			t.Fatalf("the refused row's reason is %q, want GitHub's words", a.Refused)
		}
	})
	t.Run("GitHub fails the stack merge", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 3
		r.landSteps(t, g, 2)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
		}
		g.mu.Unlock()
		r.step(t)
		if a := refusedRow(t, r, 2, mergebot.RefusedStackMergeFailed); !strings.Contains(a.Refused, "Merge conflict") {
			t.Fatalf("the refused row's reason is %q, want one holding GitHub's words", a.Refused)
		}
	})
	t.Run("merged outside the landing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		g.mu.Lock()
		g.commits["squash-1-of-1"] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
		g.mu.Unlock()
		r.step(t)
		if a := refusedRow(t, r, 1, mergebot.RefusedMergedOutside); !strings.Contains(a.Refused, "squash-1-of-1") {
			t.Fatalf("the refused row's reason is %q, want one naming the merge that is not the bot's", a.Refused)
		}
	})
	t.Run("merged into another branch", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.onMerge = func() {
			g.onMerge = nil
			g.pulls[1].base = "release"
		}
		r.step(t)
		if a := refusedRow(t, r, 1, mergebot.RefusedAnotherBranch); !strings.Contains(a.Refused, "#1 merged into release, not "+botBranch) {
			t.Fatalf("the refused row's reason is %q, want one naming the branch #1 merged into", a.Refused)
		}
	})
}

func refusedRow(t *testing.T, r *stagingRig, number int, kind string) mergebot.MergeAction {
	t.Helper()
	a := journalRow(t, r, number)
	switch {
	case a.RefusedKind != kind || a.Refused == "":
		t.Fatalf("the row of #%d records the refusal %q of kind %q, want kind %q; journal=\n%s", number, a.Refused, a.RefusedKind, kind, strings.Join(journal(t, r), "\n"))
	case a.RefusedAt.IsZero() || a.RefusedAt.Before(a.IntendedAt):
		t.Fatalf("the row of #%d, written at %s, records its refusal at %s, want a time at or after its write", number, a.IntendedAt, a.RefusedAt)
	case a.Action != mergebot.MergeFailurePosted || a.FailurePostedAt.IsZero() || a.FailurePostedAt.Before(a.RefusedAt):
		t.Fatalf("the row of #%d is %s with its failure posted at %s, refused at %s; want failure_posted at or after the refusal", number, a.Action, a.FailurePostedAt, a.RefusedAt)
	}
	return a
}

func journalRow(t *testing.T, r *stagingRig, number int) mergebot.MergeAction {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if len(a.Layers) > 0 && a.Layers[0].Number == number {
			return a
		}
	}
	t.Fatalf("the journal holds no row of #%d:\n%s", number, strings.Join(journal(t, r), "\n"))
	return mergebot.MergeAction{}
}
