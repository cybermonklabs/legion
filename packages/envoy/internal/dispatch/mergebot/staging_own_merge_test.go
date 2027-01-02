package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ownMergeCase is GitHub's conflict result for a staged member and what the bot's own merge of
// its head on its base answers.
type ownMergeCase struct {
	// pending is a conflict result that GitHub has not computed at the base (UNKNOWN, or a
	// CONFLICTING answer at an older base, which the readiness read stores as pending); else
	// GitHub answers CONFLICTING at the base.
	pending bool
	// conflict is whether the bot's own merge of the head on the base conflicts.
	conflict bool
}

func ownMergeCases() map[string]ownMergeCase {
	return map[string]ownMergeCase{
		"conflicting_and_clean":     {},
		"pending_and_clean":         {pending: true},
		"conflicting_and_conflicts": {conflict: true},
		"pending_and_conflicts":     {pending: true, conflict: true},
	}
}

// answer sets GitHub's conflict result for pr as c gives it, and the bot's own merge's answer.
func (c ownMergeCase) answer(r *stagingRig, pr *mergewindow.PullRequest) {
	o := pr.GitHubReadiness
	o.MergeChecks = nil
	if c.pending {
		o.Conflict, o.MergeabilityPending = "UNKNOWN", true
	} else {
		o.Conflict = mergewindow.MergeableConflicting
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	if c.conflict {
		r.builder.conflict = &conflicts.StageConflict{Number: pr.Number, Files: []string{"shared.go"}, FileCount: 1}
	}
}

// ownMerged is whether the bot merged number's head on base with its own worker and pushed
// nothing.
func ownMerged(r *stagingRig, number int, head, base string) bool {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	return slices.ContainsFunc(r.builder.merged, func(req conflicts.StageRequest) bool {
		return req.Base == base && !req.Push && slices.Equal(req.Members, []conflicts.StageMember{{Number: number, Head: head}})
	})
}

// GitHub's answer that a member conflicts with its base can be wrong for the base its staging ends
// on: on 2027-01-01, 17 members of 8 stagings left as not_mergeable, though each head merged clean
// on main as it stood when its staging ended. A conflict result that would make a staged member
// leave, GitHub's CONFLICTING or a result GitHub has not computed at the base, counts only where
// the bot's own merge of the head on that base conflicts too: a clean merge keeps the member, and
// its other facts decide; a conflict makes it leave as not_mergeable.
//
// Fails where the staging's conclusion takes GitHub's conflict result as the fact: a member whose
// head merges clean on the base leaves, as not_mergeable or as a conflict result not read.
func TestAStagedMemberLeavesForAConflictOnlyWhereTheBotsOwnMergeConflicts(t *testing.T) {
	t.Parallel()
	for name, c := range ownMergeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 {
				t.Fatalf("setup: the staging did not start its run: %+v", st)
			}
			pr := &r.readiness.Snapshot.PullRequests[0]
			c.answer(r, pr)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if c.conflict {
				if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != string(mergebot.LeftOutNotMergeable) {
					t.Fatalf("a member whose head conflicts with its base = %s with departures %+v; want #1 alone to leave as not_mergeable", st.Verdict, got)
				}
				return
			}
			if st.Verdict != mergebot.StagingPassed || len(departures(t, r, st.ID)) != 0 {
				t.Fatalf("a member whose head merges clean on its base = %s with departures %+v; want the staging to pass with it; %s",
					st.Verdict, departures(t, r, st.ID), r.logs.String())
			}
			if !ownMerged(r, 1, pr.Head, "base") {
				t.Fatalf("the bot kept #1 without its own merge of %s on base: %+v", pr.Head, r.builder.merged)
			}
		})
	}
}

// A landing checks each member's readiness again before it merges, on the same facts: a conflict
// result of GitHub's that the bot's own merge of the head on the base does not confirm keeps the
// member, and the landing merges it; a confirmed conflict ends the landing before any merge, with
// the member gone as not_mergeable.
//
// Fails where the landing takes GitHub's conflict result as the fact: it ends on a member whose
// head merges clean on the base.
func TestALandingMemberLeavesForAConflictOnlyWhereTheBotsOwnMergeConflicts(t *testing.T) {
	t.Parallel()
	for name, c := range ownMergeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			i := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
			pr := &r.readiness.Snapshot.PullRequests[i]
			c.answer(r, pr)
			r.landSteps(t, g, 4)
			st := r.first(t)
			if c.conflict {
				if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 ||
					len(got) != 1 || !strings.Contains(got[2].test, string(mergebot.LeftOutNotMergeable)) {
					t.Fatalf("a landing member whose head conflicts with its base = %s with merges %v and departures %+v; want the landing ended before any merge, #2 gone as not_mergeable",
						st.Verdict, g.merges(), got)
				}
				return
			}
			if len(g.merges()) != len(r.group.Members) || !landed(t, r) {
				t.Fatalf("a landing member whose head merges clean on its base stopped the landing: merges %v, staging %+v; %s", g.merges(), st, r.logs.String())
			}
			if !ownMerged(r, 2, pr.Head, "base") {
				t.Fatalf("the landing kept #2 without the bot's own merge of %s on base: %+v", pr.Head, r.builder.merged)
			}
		})
	}
}
