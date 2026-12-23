package mergewindow

import "github.com/sjawhar/envoy/internal/dispatch/deliveryrank"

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

// CompareRank orders a against b by delivery rank: a pull request with an issue is above one
// with none, and two with none are equal; two pull requests of one issue are equal, and two
// issues of any projects compare as deliveryrank.CompareRanked orders them, by effective rank,
// then own rank, each by board rank as bytes, then creation time, then key; an issue's priority
// orders nothing. It reads no Known: a rank that was not read has no order, so a caller asks Known
// first. It is the total order of what the window puts in a sequence: the order in which the
// queue cap gives places (capOrder) and the order of posts (postOrder). A hold compares
// effective ranks alone (compareEffective).
func CompareRank(a, b DeliveryRank) Order {
	return compareBy(a, b, deliveryrank.CompareRanked)
}

func compareEffective(a, b DeliveryRank) Order {
	return compareBy(a, b, func(a, b deliveryrank.Ranked) deliveryrank.Order {
		return deliveryrank.Compare(a.Effective, b.Effective)
	})
}

func compareBy(a, b DeliveryRank, order func(a, b deliveryrank.Ranked) deliveryrank.Order) Order {
	switch {
	case !a.HasIssue && !b.HasIssue:
		return Equal
	case !b.HasIssue:
		return Above
	case !a.HasIssue:
		return Below
	}
	switch order(a.Ranked, b.Ranked) {
	case deliveryrank.Higher:
		return Above
	case deliveryrank.Below:
		return Below
	}
	return Equal
}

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
	return 0
}
