package mergebot

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Order puts free admissions first, then the others, and known ranks before unread ranks.
// Within each of those classes it preserves every precedence from mergewindow.CompareRank.
// Among admissions with no remaining predecessor, the window's earliest readiness and then
// pull-request number choose the next one (mergewindow.CompareAdmissionReadiness).
//
// CompareRank is a strict partial order: two projects can be unordered while two members of
// one project have an order. A pairwise sort with readiness as its fallback can invert that
// precedence through a third member, so Order selects a linear extension of the whole set,
// as the window's queue-cap selection does.
//
// prs are the snapshot's pull requests, which carry each rank; an admission of a pull request
// the snapshot does not hold ranks lowest and goes into no group (Build).
func Order(admissions []mergewindow.Admission, prs []mergewindow.PullRequest) []mergewindow.Admission {
	ranks := make(map[int]mergewindow.DeliveryRank, len(prs))
	for _, p := range prs {
		ranks[p.Number] = p.Rank
	}
	precedes := func(i, j int) bool {
		a, b := &admissions[i], &admissions[j]
		ra, rb := ranks[a.Number], ranks[b.Number]
		if order := cmp.Or(
			compareBool(a.Kind == mergewindow.Free, b.Kind == mergewindow.Free),
			compareBool(ra.Known, rb.Known),
		); order != 0 {
			return order < 0
		}
		return ra.Known && mergewindow.CompareRank(ra, rb) == mergewindow.Above
	}
	// Count each admission's predecessors once. Removing one updates only its successors,
	// avoiding a rescan of every pair at each selection or an allocated adjacency matrix.
	predecessors := make([]int, len(admissions))
	for i := range admissions {
		for j := range admissions {
			if precedes(j, i) {
				predecessors[i]++
			}
		}
	}
	ordered := slices.Clone(admissions)
	for at := range ordered {
		next := -1
		for i := range admissions {
			if predecessors[i] == 0 && (next < 0 || mergewindow.CompareAdmissionReadiness(admissions[i], admissions[next]) < 0) {
				next = i
			}
		}
		// A strict partial order always has a remaining admission without predecessors.
		ordered[at] = admissions[next]
		predecessors[next] = -1
		for i := range admissions {
			if predecessors[i] > 0 && precedes(next, i) {
				predecessors[i]--
			}
		}
	}
	return ordered
}

// compareBool orders a true before a false.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}
