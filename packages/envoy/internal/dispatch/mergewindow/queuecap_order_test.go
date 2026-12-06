package mergewindow_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A ready dependent lends its rank to its explicit predecessor for the last queue place, as it
// does for conflicts. A peer's rank has no local pull-request index. An unread peer instead lends
// an unread rank, which gives no place while places are short.
func TestQueueCapAdmitsAnExplicitPredecessorAtItsDependentsRank(t *testing.T) {
	t.Parallel()
	for _, peer := range []bool{false, true} {
		name := "local dependent"
		if peer {
			name = "peer dependent without a local index"
		}
		t.Run(name, func(t *testing.T) {
			s := capped(1, nil, pull(1, orderRank("ACME-1", 3)), pull(3, orderRank("ACME-3", 1)))
			dependent := pull(10, orderRank("ACME-4", 0))
			if peer {
				s.Peers = []mergewindow.Snapshot{window(dependent)}
				s.Peers[0].Repo = "acme/other"
			} else {
				s.PullRequests = append(s.PullRequests, dependent)
			}
			s = ordered(s, order{after: after("ACME-4", "ACME-1")})
			v := mergewindow.Evaluate(s, answer(s))
			requireKind(t, v.Heads, 1, mergewindow.Free, freeTitle(1))
			requireWait(t, v.Heads, 3, 0, 1, 0)
			if !peer {
				requireHeld(t, v.Heads, 10, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
			}
			if len(v.Admissions) != 2 || v.Admissions[0].Number != 1 || v.Admissions[0].Kind != mergewindow.Free ||
				!strings.Contains(v.Admissions[0].Rank, "at the rank of ACME-4, which waits for it") {
				t.Fatalf("admissions = %+v, want predecessor #1 first at ACME-4's inherited rank", v.Admissions)
			}
			if peer {
				s.Peers[0].Unread = "Dispatch's facts of the repository not read"
				v = mergewindow.Evaluate(s, answer(s))
				requireNotJudged(t, v.Heads, 1, "Not judged: the pull requests of another repository")
				requireKind(t, v.Heads, 3, mergewindow.Free, freeTitle(3))
			}
		})
	}
}

// A stale repository gives way before both its merge-order hold and its full queue's cap. When
// reads return, the predecessor waits for the cap and the dependent waits for its predecessor.
func TestQueueCapAndMergeOrderGiveWayTogether(t *testing.T) {
	t.Parallel()
	s := ordered(capped(1, inQueue(9), pull(1, orderRank("ACME-1", 3)), pull(2, orderRank("ACME-2", 0))),
		order{after: after("ACME-2", "ACME-1")})
	gap := s
	gap.Unread, gap.QueueUnread, gap.GiveWay = "GitHub not read since 2026-12-05T08:00:00Z", "the merge queue of acme/widgets", true
	v := mergewindow.Evaluate(gap, nil)
	for _, n := range []int{1, 2} {
		requireKind(t, v.Heads, n, mergewindow.GivesWay, gaveWayPrefix+gap.Unread)
	}
	v = mergewindow.Evaluate(s, answer(s))
	requireWait(t, v.Heads, 1, 1, 1, 0)
	requireHeld(t, v.Heads, 2, "Held by ACME-1 (merge order) #1", "ACME-1 "+mergewindow.HoldOrderPending)
}
