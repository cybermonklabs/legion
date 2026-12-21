package mergebot_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Each place the bot refuses a journal row records the refusal's kind, one of mergebot's refusal
// kinds, beside the refusal's words, and when it refused the row; the row also records when its
// failure went out. A reader of the journal tells the kinds apart by the kind, never by the words.
func TestMergeBotJournalsEachRefusalsKindAndTimes(t *testing.T) {
	t.Run("GitHub refuses the merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.refuse[2] = "Pull Request is not mergeable"
		r.step(t)
		if a := refusedRow(t, r, 2, mergebot.RefusedByGitHub); a.Refused != "Pull Request is not mergeable" {
			t.Fatalf("the refused row's reason is %q, want GitHub's words", a.Refused)
		}
	})
	t.Run("GitHub fails the stack merge", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 3
		r.step(t)
		r.step(t)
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
	// The merge's commit id is GitHub's text, the pull request's merge_commit_sha as GitHub answers
	// it, so the refusal that names it is stored with a lone carriage return in it a line feed.
	for _, merge := range []struct{ name, commit, stored string }{
		{"", "squash-1-of-1", "squash-1-of-1"},
		{", its merge's id holding a lone CR", "squash-1-of-1\routside", "squash-1-of-1\noutside"},
	} {
		t.Run("merged outside the landing"+merge.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.lose[1] = true
			r.step(t)
			g.mu.Lock()
			g.commits[merge.commit] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
			g.pulls[1].mergeCommit = merge.commit
			g.mu.Unlock()
			r.step(t)
			a := refusedRow(t, r, 1, mergebot.RefusedMergedOutside)
			if want := fmt.Sprintf("merged outside the landing: #1's merge %s is not one commit on %s", merge.stored, a.Main); a.Refused != want {
				t.Fatalf("the refused row's reason is %q, want %q, naming the merge that is not the bot's", a.Refused, want)
			}
		})
	}
}

// refusedRow is the journal row of r's staging whose bottom layer is number. It must record a
// refusal of kind, when the bot refused it, at or after the row's write, and its failure posted at
// or after the refusal: each refusal the bot records comes before the failure it posts for it.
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

// journalRow is the journal row of r's staging whose bottom layer is number.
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
