//go:build testhooks

package advisorystore

import (
	"slices"
	"testing"
)

// A cycle that runs through a listed cycle's exempt edge is not the listed cycle: KnownCycles does
// not hold it, so the check fails on it. Here two planted writes close spec-terms -> issue-rank ->
// owner-lock/issue -> spec-terms, which shares only the board PATCH's issue-rank ->
// owner-lock/issue with the listed cycle.
func TestACycleThroughAListedCyclesExemptEdgeFails(t *testing.T) {
	t.Parallel()
	records := []Record{
		took("api/issues/issuekit/issue_create.go CreateIssueFrom", []string{OwnerProject.Name}, IssueRank.Name),
		took("api/core/issue_patch_rank.go WriteIssue", []string{IssueRank.Name}, OwnerIssue.Name),
		took("api/inbox/replies.go moveThreadReadIn", []string{OwnerIssue.Name}, OwnerProject.Name),
		took("api/planted.go:10 writeA", []string{SpecTerms.Name}, IssueRank.Name),
		took("api/planted.go:20 writeB", []string{OwnerIssue.Name}, SpecTerms.Name),
	}
	for _, c := range NewGraph(records).Cycles(exemptEdges()) {
		if slices.Contains(c.Classes, SpecTerms.Name) {
			return
		}
	}
	t.Fatalf("the cycle %s -> %s -> %s -> %s, which KnownCycles does not hold, passes the check because it shares the exempt edge %s -> %s",
		SpecTerms.Name, IssueRank.Name, OwnerIssue.Name, SpecTerms.Name, IssueRank.Name, OwnerIssue.Name)
}
