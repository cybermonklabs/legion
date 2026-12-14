//go:build odatrace && unix

package testnats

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
