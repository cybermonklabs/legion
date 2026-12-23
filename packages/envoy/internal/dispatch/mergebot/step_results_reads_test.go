package mergebot

import "testing"

func TestAReadOutsideAStepDoesNotStopTheBot(t *testing.T) {
	t.Parallel()
	var reads stepResultsReads
	reads.add("acme/widgets", "ACME-1", IssueResults{Read: true, CIHeads: 12}, nil)
}
