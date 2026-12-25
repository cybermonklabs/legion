//go:build natslive

package publish_test

import "testing"

// With the stream's leader and one peer stopped, a state row published through the member of the
// copy left running is an outage of no leader, and the same row is stored once the stream has a
// leader again (outlivesNoLeader). It catches a Publisher that reads a leaderless stream as a
// refusal, which would drop every state row sent during an election.
func TestAStateRowToAStreamWithNoLeaderIsAnOutageThatTheSameRowOutlives(t *testing.T) {
	t.Parallel()
	outlivesNoLeader(t, stateLane)
}
