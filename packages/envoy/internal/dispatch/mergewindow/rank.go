package mergewindow

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"

type Order int

const (
	Equal Order = iota
	Above
	Below
)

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
