//go:build odatrace

package hooktest

import (
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The vote point, testnats.VoteRequest, held as hooks_test.go describes. A new consumer's
// group on an R3 cluster elects its first leader once a copy other than the candidate's grants its
// vote, and that leader answers the consumer's create. The group's name comes from the consumer's
// assignment (testnats.MetaApply), held on every member before any copy of the group exists, so the
// vote holds are armed before the group's first vote. Held on two copies, the create is not
// answered; released, it is. The control is an unheld create, answered. nats-server v2.10.29 has
// no such point (hooks.go's missing), and the row skips there. consumernames'
// anEnsureWhoseHeldCandidateReadsAbsent holds VoteRequest to keep a candidate it deletes unled.
func TestForcedOrderHoldsAVoteRequestBeforeACopyOfTheGroupJudgesIt(t *testing.T) {
	if ok, why := testnats.VoteRequest.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.VoteRequest, why)
	}
	cluster := testnats.StartCluster(t, 3)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "VOTE", Subjects: []string{"vote.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	create := func(name string) <-chan error {
		return answer(func() error {
			_, err := js.AddConsumer("VOTE", &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy})
			return err
		})
	}
	answered(t, create("M"), "the unheld create of M")

	applies := make([]*testnats.Hold, len(cluster.Servers))
	for i, srv := range cluster.Servers {
		applies[i] = hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream("VOTE"), testnats.Consumer("N"))
	}
	done := create("N")
	group := ""
	for _, hold := range applies {
		event := hold.Reached(t)
		if group == "" {
			group = event.Group
		}
		if event.Group == "" || event.Group != group {
			t.Fatalf("held %s, want N's one Raft group %q on every member", event, group)
		}
	}
	votes := make([]*testnats.Hold, len(cluster.Servers)-1)
	for i := range votes {
		votes[i] = hooks.Hold(testnats.VoteRequest, testnats.RaftGroup(group))
	}
	for _, hold := range applies {
		hold.Release()
	}
	copies := map[string]bool{}
	for _, vote := range votes {
		event := vote.Reached(t)
		t.Logf("held %s", event)
		copies[event.Server] = true
	}
	if len(copies) != len(votes) {
		t.Fatalf("the vote holds parked the copies of %s on %v, want %d copies", group, copies, len(votes))
	}
	// The answer gets a window it must not win: no fact orders it against a read here.
	select {
	case err := <-done:
		answeredWhileHeld(t, "the create of N", err)
	case <-time.After(votedWindow):
	}
	for _, vote := range votes {
		vote.Release()
	}
	answered(t, done, "the create of N")
}

// votedWindow is how long TestForcedOrderHoldsAVoteRequestBeforeACopyOfTheGroupJudgesIt watches for
// an answer to the create whose group's votes are held. The create is answered at the step a create
// whose consumer assignment was held is, once its group has a leader. Timed on a build Job of six
// CPUs, five runs each, that create is answered 57 to 59 ms after the holds are released, and, with
// a hook that parks nothing, 57 to 62 ms after the third hold is reached, so 5 s is about 80 times
// the longest; a CI runner is slower than that Job.
const votedWindow = 5 * time.Second
