package mergewindow

import (
	"cmp"
	"math"
	"slices"
)

// Order is how one delivery rank stands against another.
type Order int

const (
	// Equal: neither delivers first.
	Equal Order = iota
	// Above: the first delivers before the second.
	Above
	// Below: the second delivers before the first.
	Below
)

// CompareRank orders a against b by delivery rank: a pull request with an issue
// is above one with none, and two with none are equal; a lower priority number is above a higher
// one, and an issue with no priority is below P3; at equal priority, two issues of one project
// compare their board ranks as bytes, the smaller above, and two issues of different projects are
// equal. It reads no Known: a rank that was not read has no order, so a caller asks Known first.
func CompareRank(a, b DeliveryRank) Order {
	switch {
	case !a.HasIssue && !b.HasIssue:
		return Equal
	case !b.HasIssue:
		return Above
	case !a.HasIssue:
		return Below
	}
	if pa, pb := priorityOf(a), priorityOf(b); pa != pb {
		if pa < pb {
			return Above
		}
		return Below
	}
	switch {
	case a.Project != b.Project, a.BoardRank == b.BoardRank:
		return Equal
	case a.BoardRank < b.BoardRank:
		return Above
	}
	return Below
}

// lentRank is one member of a pull request's effective rank (window.sources), a set of delivery
// ranks: a rank it counts at, and what lends it. A member order is false for is the rank of the
// pull request at place of this snapshot: the pull request's own, or a ready upper layer's that
// lands it (window.lend). A member order is true for is lent along a merge order (order.go): the
// own rank of the pull request at place of snapshot snap (0 for this one, k for
// Snapshot.Peers[k-1]), or, at place -1, a rank the order could not read, whose rank.Unread names
// what was not read.
type lentRank struct {
	rank        DeliveryRank
	snap, place int
	order       bool
}

// same is whether l and o are one member: one pull request's rank, or one rank not read.
func (l lentRank) same(o lentRank) bool {
	return l.snap == o.snap && l.place == o.place && l.rank.Unread == o.rank.Unread
}

// rankSetAbove is the one comparison of two effective ranks (window.sources), each a set of
// delivery ranks: whether one member of a is above every member of b by CompareRank (above). A
// rank not read is above none and below none, so it makes no member above and no member below;
// with mayBe it counts as above instead, since it may be (counts): whether a may hold b is then
// asked (window.countsAgainstRun). Every comparison of two effective ranks goes through it.
func rankSetAbove(a, b []lentRank, mayBe bool) bool {
	pair := above
	if mayBe {
		pair = counts
	}
	return slices.ContainsFunc(a, func(x lentRank) bool {
		return (x.rank.Known || mayBe) && !slices.ContainsFunc(b, func(y lentRank) bool { return !pair(x.rank, y.rank) })
	})
}

// above is whether q is above x by CompareRank, each read.
func above(q, x DeliveryRank) bool {
	return q.Known && x.Known && CompareRank(q, x) == Above
}

// counts is whether q may be above x: above by CompareRank, or one of the two not read.
func counts(q, x DeliveryRank) bool {
	return !q.Known || !x.Known || CompareRank(q, x) == Above
}

// covers is whether m changes no comparison of a set that holds l: l is read and above m, or of
// m's very rank. A member some other member is above is below every rank that one is below, so
// leaving it out of a set changes no answer of rankSetAbove.
func covers(l, m DeliveryRank) bool {
	if !l.Known || !m.Known {
		return false
	}
	return CompareRank(l, m) == Above ||
		l.HasIssue == m.HasIssue && l.Project == m.Project && priorityOf(l) == priorityOf(m) && l.BoardRank == m.BoardRank
}

// dominated is whether a member of set other than m is read and above m.
func dominated(m lentRank, set []lentRank) bool {
	return slices.ContainsFunc(set, func(o lentRank) bool { return !o.same(m) && above(o.rank, m.rank) })
}

// postOrder orders a before b (-1), after it (1) or with it (0), as the evaluator posts
// verdicts (installationOrder): a rank read before one not read, then CompareRank's order, and two
// ranks CompareRank leaves equal, two projects at one priority, by board rank and then project.
// It keeps every order CompareRank gives and makes the rest total, so a sort by it is the same
// at every pass whatever order the ranks came in.
func postOrder(a, b DeliveryRank) int {
	switch {
	case a.Known != b.Known:
		if a.Known {
			return -1
		}
		return 1
	case !a.Known:
		return 0
	}
	switch CompareRank(a, b) {
	case Above:
		return -1
	case Below:
		return 1
	}
	return cmp.Or(cmp.Compare(a.BoardRank, b.BoardRank), cmp.Compare(a.Project, b.Project))
}

// noPriority is where an issue with no priority sorts: after every priority Dispatch assigns.
const noPriority = math.MaxInt

func priorityOf(r DeliveryRank) int {
	if r.Priority == nil {
		return noPriority
	}
	return *r.Priority
}
