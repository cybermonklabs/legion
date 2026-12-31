package mergebot_test

import (
	"testing"
)

// TestMergeBotWaitsOnAMergeCallByTheKindItsRowRecords checks that the bot tells a merge call
// that never reached GitHub, or that GitHub did not act on, by the call kind its row records and
// not by the words of its failure: a row whose call end was never stamped and whose words are
// others still waits before the next call. A row from an earlier release, which holds only the
// words, waits as before, and a row that records neither is no failed call and waits for nothing.
func TestMergeBotWaitsOnAMergeCallByTheKindItsRowRecords(t *testing.T) {
	t.Parallel()
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	for _, tc := range []struct {
		name, plan string
		waits      bool
	}{
		{"kind_with_other_words", `{"reason":"GitHub answered 403 to the squash","call_kind":"not_applied"}`, true},
		{"kind_not_sent_with_other_words", `{"reason":"the grants proxy refused the tunnel","call_kind":"not_sent"}`, true},
		{"words_of_an_earlier_release", `{"reason":"GitHub did not act on the merge call"}`, true},
		{"neither_kind_nor_words", `{"reason":"readiness changed before the merge"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			g.notApplied = map[int]bool{2: true}
			r.step(t)
			if got := g.merges(); len(got) != 2 || got[1] != all[1] {
				t.Fatalf("merges = %v; want #1, then #2's call GitHub did not act on", got)
			}
			tag, err := r.p.Exec(t.Context(), `update merge_bot_merges set failure_plan=(failure_plan-'call_ended_at'-'reason'-'call_kind')||$3::jsonb
				where repo=$1 and staging=$2 and (layers->0->>'number')::integer=2 and action='failure_posted'`, stagingRepo, r.first(t).ID, tc.plan)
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
