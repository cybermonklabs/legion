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
	cluster.MoveStreamLeader(t, "MOVED", to)
	after, err := js.StreamInfo("MOVED")
	if err != nil || after.Cluster == nil || after.Cluster.Leader != cluster.Name(to) || !settled(after.Cluster, 3) {
		t.Fatalf("after MoveStreamLeader to %s the stream read %s (%v), want it led by %s with every copy current", cluster.Name(to), describeStream(after), err, cluster.Name(to))
	}
}
