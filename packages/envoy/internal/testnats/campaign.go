//go:build odatrace && unix

package testnats

import (
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// Campaign has the running members start a vote in each Raft group that knows no leader, from the
// one peer of the group with the least ID, at a campaign's timeout rather than at the end of the
// group's 4 to 9 s election timeout (natsserver.Server.MeasureCampaign, which only the hooked
// server forced-order.sh builds declares), and answers how many votes it started. nats-server has a
// group an assignment creates campaign at once, and a group it recovered at its start wait out that
// election timeout: a test that restarts every member calls this while it waits for the recovered
// groups to elect their leaders, so no election waits for that timer. A group with a leader, or with
// a vote under way, is left as it is.
func (c *Cluster) Campaign() int {
	started := 0
	for _, server := range c.Servers {
		if srv := server.natsServer(); srv != nil {
			started += srv.MeasureCampaign()
		}
	}
	return started
}

// ObserveFollowers puts each running member's copy of consumer's Raft group, on stream in the
// global account, into observer mode, except the copy of the consumer's leader
// (natsserver.Server.MeasureObserveConsumer, which only the hooked server forced-order.sh builds
// declares), and answers those members' names. An observer starts no vote, so, with every copy but
// the leader's observing, no copy starts one, and each goes on naming the leader after that leader
// deletes its own copy, as the leader does on applying the consumer's removal; a copy that does
// start one clears the leader of each copy its vote request reaches, observer or not
// (processVoteRequest). A copy that has lost the leader, on a member that still holds the
// assignment, answers a read of the consumer with the 503 of error code 10008 rather than nothing
// (nats-server v2.15.1 jsConsumerInfoRequest, isGroupLeaderless). It fails t when a running member
// that does not lead the consumer holds no copy of its group.
func (c *Cluster) ObserveFollowers(t testing.TB, stream, consumer string) []string {
	t.Helper()
	var observed []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil || srv.JetStreamIsConsumerLeader(natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, consumer) {
			continue
		}
		if !srv.MeasureObserveConsumer(natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, consumer) {
			t.Fatalf("member %s holds no copy of consumer %s on %s to observe, or leads it", c.Name(i), consumer, stream)
		}
		observed = append(observed, c.Name(i))
	}
	return observed
}
