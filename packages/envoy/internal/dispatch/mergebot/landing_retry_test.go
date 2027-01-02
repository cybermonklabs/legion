package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type notSentSquash struct {
	*landingGitHub
	number int
	sent   *bool
}

func (w notSentSquash) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	w.mu.Lock()
	first := number == w.number && !*w.sent
	if first {
		*w.sent = true
		w.record("merge #%d %s", number, head)
	}
	w.mu.Unlock()
	if !first {
		return w.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
	}
	return "", &mergebot.MergeNotSent{Reason: "no route to the proxy"}
}

// TestMergeBotWaitsOnAMergeCallByTheKindItsRowRecords checks that the bot journals the kind of a
// merge call that never reached GitHub, or that GitHub did not act on, and tells such a call by
// that kind and not by the words of its failure: a row whose call end was never stamped and whose
// words are others still waits before the next call. A row from an earlier release, which holds
// only the words, waits by those words, and a row that records neither is no failed call and
// waits for nothing.
func TestMergeBotWaitsOnAMergeCallByTheKindItsRowRecords(t *testing.T) {
	t.Parallel()
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	for _, tc := range []struct {
		name, call, plan string
		waits            bool
	}{
		{"kind_with_other_words", "not_applied", `{"reason":"GitHub answered 403 to the squash","call_kind":"not_applied"}`, true},
		{"kind_not_sent_with_other_words", "not_sent", `{"reason":"the grants proxy refused the tunnel","call_kind":"not_sent"}`, true},
		{"words_of_an_earlier_release", "not_applied", `{"reason":"GitHub did not act on the merge call"}`, true},
		{"neither_kind_nor_words", "not_sent", `{"reason":"readiness changed before the merge"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			if tc.call == "not_sent" {
				r.b.Writes = notSentSquash{landingGitHub: g, number: 2, sent: new(bool)}
			} else {
				g.notApplied = map[int]bool{2: true}
			}
			r.step(t)
			if got := g.merges(); len(got) != 2 || got[1] != all[1] {
				t.Fatalf("merges = %v; want #1, then #2's call that GitHub did not take", got)
			}
			const failedCall = `repo=$1 and staging=$2 and (layers->0->>'number')::integer=2 and action='failure_posted'`
			var journalled string
			if err := r.p.QueryRow(t.Context(), `select coalesce(failure_plan->>'call_kind','') from merge_bot_merges where `+failedCall,
				stagingRepo, r.first(t).ID).Scan(&journalled); err != nil || journalled != tc.call {
				t.Fatalf("#2's failed call is journalled with the call kind %q (%v); want %q", journalled, err, tc.call)
			}
			tag, err := r.p.Exec(t.Context(), `update merge_bot_merges set failure_plan=(failure_plan-'call_ended_at'-'reason'-'call_kind')||$3::jsonb where `+failedCall,
				stagingRepo, r.first(t).ID, tc.plan)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rewrite #2's failed call as %s = %v rows, %v; want one row", tc.plan, tag.RowsAffected(), err)
			}
			r.step(t)
			if got := g.merges(); tc.waits != (len(got) == 2) {
				t.Fatalf("merges = %v after a step inside the wait of a row %s; want a wait %t", got, tc.plan, tc.waits)
			}
			if !tc.waits {
				return
			}
			moveMergeCallsBack(t, r, 16)
			stepUntilLanded(t, r, 3)
			requireLanded(t, r, g, all[0], all[1], all[1], all[2], all[3])
		})
	}
}

type failedStackMerges struct{ *landingGitHub }

func (failedStackMerges) StackMerge(context.Context, string, int, string) (mergebot.StackMerge, error) {
	return mergebot.StackMerge{Status: mergebot.StackMergeFailed, Message: "Merge conflict"}, nil
}

// TestMergeBotLeavesAStackLayerAtOnceWhereGitHubFailsItsStackMerge checks that a stack merge GitHub
// fails makes its layer leave as refused at once, also in a unit of one layer: after the upper layer
// of a two-layer unit left for the failed call, and where the upper layer left first, not ready.
// The other members land, and GitHub gets one call for each unit.
func TestMergeBotLeavesAStackLayerAtOnceWhereGitHubFailsItsStackMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		old   bool
		calls []string
	}{
		{"two_layers", false, []string{"merge #1 head-1", "merge-async #3 head-3", "merge-async #2 head-2", "merge #4 head-4"}},
		{"one_layer", true, []string{"merge #1 head-1", "merge-async #2 head-2", "merge #4 head-4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t, 2, 3)
			withLandingGit(r, g, nil)
			g.stacks[2] = []int{2}
			if tc.old {
				g.baseOf = map[int]string{3: "old-head-2"}
			}
			r.b.Writes = failedStackMerges{g}
			stepUntilLanded(t, r, 20)
			requireLanded(t, r, g, tc.calls...)
			requireDeparture(t, r, 2, mergebot.LeftRefused, "GitHub failed the stack merge of #2: Merge conflict")
		})
	}
}

type refusedDepartureStops struct {
	landingStore
	stop *bool
}

func (s refusedDepartureStops) RecordLandingDeparture(ctx context.Context, left ...mergebot.StagingLeft) error {
	if *s.stop && len(left) > 0 && left[0].Reason == mergebot.LeftRefused {
		*s.stop = false
		return errors.New("the server stopped before it recorded the departure")
	}
	return s.landingStore.RecordLandingDeparture(ctx, left...)
}

// TestMergeBotLeavesAOneLayerStackAtOnceWhereGitHubRefusesItsCall checks that a stack call of one
// layer that GitHub refuses makes that layer leave as refused at once, as a call of more layers
// does, and not after a second call as a refused squash does. Where the process stops before it
// records the departure, the next step records it from the journal row and calls GitHub no more.
func TestMergeBotLeavesAOneLayerStackAtOnceWhereGitHubRefusesItsCall(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "in_one_step", true: "after_a_stop_before_the_departure"}[stop], func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t, 2, 3)
			withLandingGit(r, g, nil)
			g.stacks[2] = []int{2}
			g.baseOf = map[int]string{3: "old-head-2"}
			g.refuse[2] = "Approval withdrawn"
			r.b.Stagings = refusedDepartureStops{landingStore: r.s, stop: &stop}
			stepUntilLanded(t, r, 6)
			requireLanded(t, r, g, "merge #1 head-1", "merge-async #2 head-2", "merge #4 head-4")
			requireDeparture(t, r, 2, mergebot.LeftRefused, "Approval withdrawn")
			if stop {
				t.Fatal("control: the process did not stop before the departure of #2")
			}
		})
	}
}

// TestMergeBotCountsAMergeFoundAfterARefusalAsItsOwn checks that a merge by another actor at the
// tested head, seen at a read after GitHub refused the bot's call, counts as the bot's merge: one
// journal row holds its squash, the member does not leave, and no row stays open for the sweeps.
// The rows put the merge at the second or third read after the first or the second refusal.
func TestMergeBotCountsAMergeFoundAfterARefusalAsItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		calls, reads int
	}{{"first_refusal_second_read", 1, 2}, {"first_refusal_third_read", 1, 3}, {"second_refusal_second_read", 2, 2}, {"second_refusal_third_read", 2, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			g.refuse[4] = "Merge already in progress"
			reads := 0
			g.onPullRead = func(number int) {
				calls := 0
				for _, c := range g.calls {
					if c == "merge #4 head-4" {
						calls++
					}
				}
				if number != 4 || g.pulls[4].merged || calls != tc.calls {
					return
				}
				if reads++; reads == tc.reads {
					g.apply(4)
				}
			}
			for range 20 {
				r.step(t)
				if r.first(t).EndedAt.IsZero() {
					moveMergeCallEndsBack(t, r, 16)
				}
			}
			if !g.pulls[4].merged {
				t.Fatalf("control: #4 did not merge outside the landing; calls=%v", g.calls)
			}
			if lines := logLines(r.logs.String(), "different subject"); len(lines) > 0 {
				t.Errorf("the sweep fails at each pass: %s", lines[len(lines)-1])
			}
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			squash := 0
			for _, a := range rows {
				if a.Layers[len(a.Layers)-1].Commit == g.pulls[4].mergeCommit {
					squash++
				}
			}
			if squash != 1 {
				t.Errorf("%d journal rows hold #4's squash %s, want one; journal=%v", squash, g.pulls[4].mergeCommit, journal(t, r))
			}
			if d, left := departures(t, r, r.first(t).ID)[4]; left {
				t.Errorf("#4 merged at its tested head and is recorded as a departure: %+v", d)
			}
			open, err := r.s.UnsettledMerges(t.Context(), stagingRepo)
			if err != nil {
				t.Fatal(err)
			}
			if len(open) != 0 {
				t.Errorf("%d merge rows are not settled; journal=%v", len(open), journal(t, r))
			}
			if !landed(t, r) || landingFailure(t, r) != "" {
				t.Errorf("the landing did not land with #4: staging=%+v failure=%q calls=%v", r.first(t), landingFailure(t, r), g.calls)
			}
		})
	}
}
