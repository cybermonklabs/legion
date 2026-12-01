package mergewindow

import "math"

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

// CompareRank orders a against b by the spec's delivery rank (R1): a pull request with an issue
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

// noPriority is where an issue with no priority sorts: after every priority Dispatch assigns.
const noPriority = math.MaxInt

func priorityOf(r DeliveryRank) int {
	if r.Priority == nil {
		return noPriority
	}
	return *r.Priority
}
