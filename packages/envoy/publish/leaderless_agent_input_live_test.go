//go:build natslive

package publish_test

import "testing"

// With the stream's leader and one peer stopped, an instruction and a control to the session,
// published through the member of the copy left running, are each an outage of no leader, and the
// same rows are stored once the stream has a leader again (outlivesNoLeader, libs-v-send-dial). It
// catches a Publisher that reads a leaderless stream as a refusal, which would drop every agent
// input sent during an election.
func TestAnAgentInputRowToAStreamWithNoLeaderIsAnOutageThatTheSameRowOutlives(t *testing.T) {
	t.Parallel()
	outlivesNoLeader(t, agentInputLane)
}
