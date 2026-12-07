package mergebot

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Order is the window's admission list in the order the bot judges it (R2,
// dispatch://INFRA-7964/spec#b-r-order): the admissions the window frees first, in the delivery
// order of their pull requests, then every other admission, which goes into no group.
//
// The window's list is in the order the queue cap gives places only while places are short, and
// in the order of the heads otherwise (mergewindow.Evaluation), so the bot sorts it itself. The
// delivery order is the window's own (mergewindow.CompareRank): a pull request with an issue
// before one with none, a lower priority number first, then the issue's board rank. A rank that
// was not read has no order, so it goes after every rank that was read. Two pull requests the
// rank order leaves equal, two issues of different projects at one priority among them, go in
// number order, the oldest pull request first, so one pass's group is the same group however the
// window listed it. The order a pull request became ready in orders nothing.
//
// prs are the snapshot's pull requests, which carry each rank; an admission of a pull request
// the snapshot does not hold ranks lowest and goes into no group (Build).
func Order(admissions []mergewindow.Admission, prs []mergewindow.PullRequest) []mergewindow.Admission {
	ranks := make(map[int]mergewindow.DeliveryRank, len(prs))
	for _, p := range prs {
		ranks[p.Number] = p.Rank
	}
	ordered := slices.Clone(admissions)
	slices.SortStableFunc(ordered, func(a, b mergewindow.Admission) int {
		ra, rb := ranks[a.Number], ranks[b.Number]
		order := cmp.Or(
			compareBool(a.Kind == mergewindow.Free, b.Kind == mergewindow.Free),
			compareBool(ra.Known, rb.Known),
		)
		if order == 0 && ra.Known {
			switch mergewindow.CompareRank(ra, rb) {
			case mergewindow.Above:
				order = -1
			case mergewindow.Below:
				order = 1
			}
		}
		return cmp.Or(order, cmp.Compare(a.Number, b.Number))
	})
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
