//go:build testhooks

package advisorystore

import (
	"slices"
	"testing"
)

// A cycle that runs through a listed cycle's exempt edge is not the listed cycle: the listed cycles
// do not hold it, so the check fails on it. Here two planted writes close spec-terms -> issue-rank
// -> owner-lock/issue -> spec-terms, which shares only issue-rank -> owner-lock/issue with the
// listed cycle.
func TestACycleThroughAListedCyclesExemptEdgeFails(t *testing.T) {
	t.Parallel()
	records := []Record{
		took("api/planted.go:10 writeA", []string{OwnerProject.Name}, IssueRank.Name),
		took("api/planted.go:20 writeB", []string{IssueRank.Name}, OwnerIssue.Name),
		took("api/planted.go:30 writeC", []string{OwnerIssue.Name}, OwnerProject.Name),
		took("api/planted.go:40 writeD", []string{SpecTerms.Name}, IssueRank.Name),
		took("api/planted.go:50 writeE", []string{OwnerIssue.Name}, SpecTerms.Name),
	}
	for _, c := range NewGraph(records).Cycles(listedCycle) {
		if slices.Contains(c.Classes, SpecTerms.Name) {
			return
		}
	}
	t.Fatalf("the cycle %s -> %s -> %s -> %s, which the listed cycles do not hold, passes the check because it shares the exempt edge %s -> %s",
		SpecTerms.Name, IssueRank.Name, OwnerIssue.Name, SpecTerms.Name, IssueRank.Name, OwnerIssue.Name)
}
