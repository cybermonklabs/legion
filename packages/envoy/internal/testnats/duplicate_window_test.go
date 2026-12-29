package testnats_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestTheDuplicateWindowHoldsAcrossASnapshotRestore(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	const stream = "DUPLICATE_WINDOW"
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: stream, Subjects: []string{"window.>"}, Storage: jetstream.FileStorage, Replicas: 3, Duplicates: 72 * time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	store := func(id string) *jetstream.PubAck {
		t.Helper()
		ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: "window.copy", Data: []byte(id), Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}})
		if err != nil {
			t.Fatalf("store %s: %v", id, err)
		}
		return ack
	}
	held := store("held")
	snap, err := testnats.SnapshotStream(ctx, conn, stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(ctx, stream); err != nil {
		t.Fatal(err)
	}
	members := make([]*natsgo.Conn, len(cluster.Servers))
	for i, server := range cluster.Servers {
		members[i] = testnats.Connect(t, server.URL())
		t.Cleanup(members[i].Close)
	}
	if err := testnats.RestoreStream(ctx, conn, stream, snap, members...); err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, legacy, stream, 3)

	if again := store("held"); !again.Duplicate || again.Sequence != held.Sequence {
		t.Fatalf("nats-server %s stored the held message's id again after the restore at %d (duplicate %v), want it refused as the duplicate of %d",
			conn.ConnectedServerVersion(), again.Sequence, again.Duplicate, held.Sequence)
	}
	if fresh := store("fresh"); fresh.Duplicate || fresh.Sequence != held.Sequence+1 {
		t.Fatalf("nats-server %s answered a new id after the restore with %d (duplicate %v), want it stored at %d",
			conn.ConnectedServerVersion(), fresh.Sequence, fresh.Duplicate, held.Sequence+1)
	}
	if err := js.DeleteStream(ctx, stream); err != nil {
		t.Fatalf("delete the fixture stream before stopping its cluster: %v", err)
	}
}
