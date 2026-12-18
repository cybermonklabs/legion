//go:build unix

package wirerecord_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestPendingCountWaitEndsWhileAStoreReadIsHeld(t *testing.T) {
	t.Parallel()
	parent, admin, js := snapshotStore(t)
	if _, err := js.CreateConsumer(parent, "WIRE", jetstream.ConsumerConfig{Durable: "idle", AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, admin.ConnectedUrl())
	conn := testnats.Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	held := proxy.Withhold("$JS.API.STREAM.MSG.GET.WIRE", "")
	t.Cleanup(held.Release)
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	short, err := wirerecord.AwaitPendingCounted(ctx, conn)
	if err != nil || ctx.Err() != nil {
		t.Fatalf("the pending-count wait did not end before its caller's context: short=%v error=%v context=%v", short, err, ctx.Err())
	}
	select {
	case <-held.Held():
	default:
		t.Fatal("the pending-count wait returned without reaching the held store read")
	}
	if len(short) == 0 {
		t.Fatal("the pending-count wait reported every durable counted while its store read remained held")
	}
	held.Release()
	read, err := wirerecord.Snapshot(ctx, conn)
	if err != nil {
		t.Fatalf("read the snapshot after the pending-count wait's bound: %v", err)
	}
	if len(read.Streams) != 1 || len(read.Streams[0].Consumers) != 1 {
		t.Fatalf("snapshot after the wait = %+v, want WIRE and its idle durable", read)
	}
	var info jetstream.ConsumerInfo
	if err := json.Unmarshal(read.Streams[0].Consumers[0].Info, &info); err != nil {
		t.Fatal(err)
	}
	if info.Name != "idle" || info.NumPending != 3 || info.Delivered.Stream != 0 || info.AckFloor.Stream != 0 {
		t.Fatalf("snapshot after the wait = %+v, want idle with all 3 messages pending and no delivery or acknowledgement", info)
	}
}
