//go:build unix

package testnats

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

func TestMoveStreamLeaderStepsTheLeaderDownToTheChosenMember(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	cluster.CreateStream(t, natsgo.StreamConfig{Name: "MOVED", Subjects: []string{"moved"}, Replicas: 3})
	js := cluster.JetStream(t)
	from := cluster.Member(AwaitSettledStream(t, js, "MOVED").Cluster.Leader)
	to := (from + 1) % len(cluster.Servers)
	watch := Connect(t, cluster.URL())
	stepDowns, err := watch.SubscribeSync("$JS.API.STREAM.LEADER.STEPDOWN.MOVED")
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitInterest(t, stepDowns.Subject)
	cluster.MoveStreamLeader(t, "MOVED", to)
	if _, err := stepDowns.NextMsgWithContext(Context(t)); err != nil {
		t.Fatalf("MoveStreamLeader from %s to %s sent no step-down request: %v", cluster.Name(from), cluster.Name(to), err)
	}
	after, err := js.StreamInfo("MOVED")
	if err != nil || after.Cluster == nil || after.Cluster.Leader != cluster.Name(to) || !settled(after.Cluster, 3) {
		t.Fatalf("after MoveStreamLeader to %s the stream read %s (%v), want it led by %s with every copy current", cluster.Name(to), describeStream(after), err, cluster.Name(to))
	}
}
