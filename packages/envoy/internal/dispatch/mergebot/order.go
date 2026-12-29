package mergebot

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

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

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}
