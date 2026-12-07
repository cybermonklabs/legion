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
// first.
func CompareRank(a, b DeliveryRank) Order {
	switch {
	case !a.HasIssue && !b.HasIssue:
		return Equal
	case !b.HasIssue:
		return Above
	case !a.HasIssue:
		return Below
	}
	switch deliveryrank.CompareRanked(a.Ranked, b.Ranked) {
	case deliveryrank.Higher:
		return Above
	case deliveryrank.Below:
		return Below
	}
	return Equal
}

// postOrder orders a before b (-1), after it (1) or with it (0), as the evaluator posts
// verdicts (installationOrder): a rank read before one not read, then CompareRank's order. Two
// read ranks CompareRank leaves equal are of one issue, or of no issue, so they are one rank, and
// installationOrder orders their posts by repository and head.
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
