package advisorystore

import (
	"slices"
	"testing"
)

// A cycle that runs through a listed cycle's exempt edge is not the listed cycle: KnownCycles does
// not hold it, so the check fails on it (dispatch://INFRA-7303/spec#b-r-order). Here two planted
// writes close spec-terms -> issue-rank -> owner-lock/issue -> spec-terms, which shares only the
// board PATCH's issue-rank -> owner-lock/issue with the listed cycle. The recorded graph of CI's
// dispatch-lock-order job holds such a cycle today: a create holds its seed document's
// document-room when it takes issue-rank, and lockArtifactOwner holds owner-lock/issue when it
// takes document-room.
func TestACycleThroughAListedCyclesExemptEdgeFails(t *testing.T) {
	records := []Record{
		took("api/issue_create.go createIssueFrom", []string{OwnerProject.Name}, IssueRank.Name),
		took("api/issue_patch.go writeIssue", []string{IssueRank.Name}, OwnerIssue.Name),
		took("api/replies.go moveThreadReadIn", []string{OwnerIssue.Name}, OwnerProject.Name),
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
