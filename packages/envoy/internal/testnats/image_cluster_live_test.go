//go:build natslive

package testnats

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// Three containers of HubImage form one JetStream cluster, as the clustered hub's servers do: a
// client of each member reaches that member, a server of the nats-server version HubImage's row of
// .github/ci-images.yaml names, and a stream of three copies has one on each member, a leader and
// two current replicas.
// MoveStreamLeader hands the stream's lead to each member in turn. With the leader on member 0, a
// stopped member 2 leaves the other two storing writes, and once it starts again on its store the
// stream holds three current copies again; a paused member 1 is the same until it is unpaused.
func TestThreeHubImageServersFormOneJetStreamCluster(t *testing.T) {
	upstream, hub := hubServerVersion(t)
	cluster := StartImageCluster(t, HubImage, 3, "")
	for i, url := range cluster.URLs() {
		conn := Connect(t, url)
		version, name := conn.ConnectedServerVersion(), conn.ConnectedServerName()
		conn.Close()
		if version != hub || name != cluster.Name(i) {
			t.Fatalf("member %d's URL reached server %q of nats-server %s, want %q of the hub's %s (HubImage, whose %s row is %s)",
				i, name, version, cluster.Name(i), hub, repoPath(ciImagesFile), upstream)
		}
	}

	const stream = "IMAGE_CLUSTER"
	conn := Connect(t, cluster.Member(0).URL())
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"image.cluster.>"}, Storage: natsgo.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("make %s with three copies: %v", stream, err)
	}
	info := AwaitStreamCopies(t, js, stream, 3)
	copies := []string{info.Cluster.Leader}
	for _, peer := range info.Cluster.Replicas {
		copies = append(copies, peer.Name)
	}
	slices.Sort(copies)
	if want := []string{cluster.Name(0), cluster.Name(1), cluster.Name(2)}; !slices.Equal(copies, want) {
		t.Fatalf("%s's copies are on %v, want one on each of %v", stream, copies, want)
	}
	for i := range 3 {
		cluster.MoveStreamLeader(t, stream, i)
	}

	cluster.MoveStreamLeader(t, stream, 0)
	publish := func(when string) {
		t.Helper()
		if _, err := js.Publish("image.cluster.write", []byte(when), natsgo.MsgId(when), natsgo.Context(Context(t))); err != nil {
			t.Fatalf("store a write %s: %v", when, err)
		}
	}
	publish("with every member running")

	cluster.Member(2).Stop(t)
	cluster.AwaitReady(t)
	publish("with member 2 stopped")
	cluster.Member(2).Start(t)
	cluster.AwaitReady(t)
	AwaitStreamCopies(t, js, stream, 3)

	cluster.Member(1).Pause(t)
	publish("with member 1 paused")
	cluster.Member(1).Unpause(t)
	cluster.AwaitReady(t)
	if info := AwaitStreamCopies(t, js, stream, 3); info.State.Msgs != 3 {
		t.Fatalf("%s holds %d writes once every member serves again, want the 3 stored", stream, info.State.Msgs)
	}
}
