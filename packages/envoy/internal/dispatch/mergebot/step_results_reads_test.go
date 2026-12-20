package mergebot

import "testing"

// Between steps the bot holds no count (Bot.Step), so a read made there is counted nowhere rather
// than writing to a nil map, which would panic and stop the bot.
func TestAReadOutsideAStepDoesNotStopTheBot(t *testing.T) {
	t.Parallel()
	var reads stepResultsReads
	reads.add("acme/widgets", "ACME-1", IssueResults{Read: true, CIHeads: 12}, nil)
}
