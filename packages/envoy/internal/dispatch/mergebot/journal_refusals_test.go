package mergebot_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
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
	// it to the bot's App client, so the refusal that names it is stored with a lone carriage return
	// in it a line feed. A release before this conversion can have recorded the same refusal raw,
	// with its kind or before the kind, and stopped before its failure post. The landing then
	// refuses the row again through RefuseMerge's guard, which takes the raw refusal as the same
	// one: the row holds the refusal converted, its kind and the time that release recorded, null
	// where it recorded none, and a later step writes it no more.
	for _, merge := range []struct {
		name, commit, stored string
		seeded               bool
		kind                 string
	}{
		{"", "squash-1-of-1", "squash-1-of-1", false, ""},
		{", its merge's id holding a lone CR", "squash-1-of-1\routside", "squash-1-of-1\noutside", false, ""},
		{", over that refusal stored raw with its kind", "squash-1-of-1\routside", "squash-1-of-1\noutside", true, mergebot.RefusedMergedOutside},
		{", over that refusal stored raw before the kind", "squash-1-of-1\routside", "squash-1-of-1\noutside", true, ""},
	} {
		t.Run("merged outside the landing"+merge.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			_, client := newStandInGitHub(t, g)
			r.b.StagingGitHub = pullReads{landingGitHub: g, reads: mergebotgithub.New(client)}
			g.lose[1] = true
			r.step(t)
			g.mu.Lock()
			g.commits[merge.commit] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
			g.pulls[1].mergeCommit = merge.commit
			g.mu.Unlock()
			const reason = "merged outside the landing: #1's merge %s is not one commit on %s"
			var earlier mergebot.MergeAction
			if merge.seeded {
				earlier = journalRow(t, r, 1)
				if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set refused_kind=$2,refused_reason=$3,refused_at=case when $2='' then null else clock_timestamp() end where id=$1`,
					earlier.ID, merge.kind, fmt.Sprintf(reason, merge.commit, earlier.Main)); err != nil {
					t.Fatal(err)
				}
				earlier = journalRow(t, r, 1)
			}
			// Every step runs before the checks, so a tree that stores the refusal otherwise takes
			// the same steps, and the tree comparison compares what each tree's steps wrote.
			r.step(t)
			a := journalRow(t, r, 1)
			r.step(t)
			later := journalRow(t, r, 1)
			if merge.seeded && merge.kind == "" {
				if a.RefusedKind != mergebot.RefusedMergedOutside || !a.RefusedAt.IsZero() || a.Action != mergebot.MergeFailurePosted {
					t.Fatalf("the row of #1 records the refusal %q of kind %q at %s and is %s; want kind %s, no time and failure_posted; logs=%s",
						a.Refused, a.RefusedKind, a.RefusedAt, a.Action, mergebot.RefusedMergedOutside, r.logs.String())
				}
			} else {
				requireRefusal(t, r, 1, mergebot.RefusedMergedOutside, a)
			}
			if want := fmt.Sprintf(reason, merge.stored, a.Main); a.Refused != want {
				t.Fatalf("the refused row's reason is %q, want %q, naming the merge that is not the bot's", a.Refused, want)
			}
			if merge.seeded && !a.RefusedAt.Equal(earlier.RefusedAt) {
				t.Fatalf("the row of #1 records its refusal at %s, want %s, as the earlier release recorded it", a.RefusedAt, earlier.RefusedAt)
			}
			if later.Refused != a.Refused || later.RefusedKind != a.RefusedKind || !later.RefusedAt.Equal(a.RefusedAt) {
				t.Fatalf("a later step wrote the refusal %q of kind %q at %s over %q of kind %q at %s", later.Refused, later.RefusedKind, later.RefusedAt, a.Refused, a.RefusedKind, a.RefusedAt)
			}
		})
	}
}

// refusedRow is the journal row of r's staging whose bottom layer is number, which must record a
// refusal of kind (requireRefusal).
func refusedRow(t *testing.T, r *stagingRig, number int, kind string) mergebot.MergeAction {
	t.Helper()
	a := journalRow(t, r, number)
	requireRefusal(t, r, number, kind, a)
	return a
}

// requireRefusal holds a, the journal row of r's staging whose bottom layer is number, to a refusal
// of kind, when the bot refused it, at or after the row's write, and its failure posted at or after
// the refusal: each refusal the bot records comes before the failure it posts for it.
func requireRefusal(t *testing.T, r *stagingRig, number int, kind string, a mergebot.MergeAction) {
	t.Helper()
	switch {
	case a.RefusedKind != kind || a.Refused == "":
		t.Fatalf("the row of #%d records the refusal %q of kind %q, want kind %q; journal=\n%s", number, a.Refused, a.RefusedKind, kind, strings.Join(journal(t, r), "\n"))
	case a.RefusedAt.IsZero() || a.RefusedAt.Before(a.IntendedAt):
		t.Fatalf("the row of #%d, written at %s, records its refusal at %s, want a time at or after its write", number, a.IntendedAt, a.RefusedAt)
	case a.Action != mergebot.MergeFailurePosted || a.FailurePostedAt.IsZero() || a.FailurePostedAt.Before(a.RefusedAt):
		t.Fatalf("the row of #%d is %s with its failure posted at %s, refused at %s; want failure_posted at or after the refusal", number, a.Action, a.FailurePostedAt, a.RefusedAt)
	}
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
