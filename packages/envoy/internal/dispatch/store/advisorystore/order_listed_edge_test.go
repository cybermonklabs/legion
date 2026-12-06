package advisorystore

import (
	"slices"
	"testing"
)

// An exempt edge stays out of the topological sort, but must not hide an unlisted cycle.
// Two planted writes and a planted exempt bridge close
// spec-terms -> issue-rank -> owner-lock/issue -> spec-terms. The fixture supplies its own
// exemption, independent of production KnownCycles.
func TestACycleThroughAListedCyclesExemptEdgeFails(t *testing.T) {
	records := []Record{
		took("api/planted.go:10 writeA", []string{SpecTerms.Name}, IssueRank.Name),
		took("api/planted.go:20 writeB", []string{OwnerIssue.Name}, SpecTerms.Name),
		took("api/planted.go:30 bridge", []string{IssueRank.Name}, OwnerIssue.Name),
	}
	skip := map[Edge]bool{{IssueRank.Name, OwnerIssue.Name}: true}
	cycles := NewGraph(records).Cycles(skip)
	if len(cycles) != 1 || !slices.Equal(cycles[0].Classes, []string{IssueRank.Name, OwnerIssue.Name, SpecTerms.Name}) {
		t.Fatalf("the planted cycle through the exempt edge %s -> %s gives %v, want the one cycle %s -> %s -> %s -> %s",
			IssueRank.Name, OwnerIssue.Name, cycles, SpecTerms.Name, IssueRank.Name, OwnerIssue.Name, SpecTerms.Name)
	}
}
