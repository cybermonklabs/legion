package roles

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestABucketsReadLostWithItsConnectionInFlightIsReadAgainOnTheNewConnection(t *testing.T) {
	const (
		role   = "reviewer"
		holder = "ses_buckets_read_lost"
	)
	_, url := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.DIRECT.GET.KV_"+bus.RoleClaimBucket+".$KV."+bus.RoleClaimBucket+"."+role)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	js := client.JS()
	if _, err := bus.EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), js, bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	if _, err := kv.Put(role, []byte(`{"holder_session_id":"`+holder+`"}`)); err != nil {
		t.Fatalf("write the claim the row reads: %v", err)
	}
	buckets := NewBuckets(client, Windows{})
	buckets.clock = clocktest.New(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC))
	ctx := testwait.Context(t)
	if claim, err := buckets.RoleClaim(ctx, role); err != nil || claim.HolderSessionID != holder {
		t.Fatalf("control: before the relay was armed the claim read %+v, %v; want %s's", claim, err, holder)
	}

	relay.Arm(1)
	type answer struct {
		holder string
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		claim, err := buckets.RoleClaim(ctx, role)
		answers <- answer{holder: claim.HolderSessionID, err: err}
	}()
	testwait.Until(t, "the relay to drop the read's get of the role's claim (the last read is its count of gets)", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	conn := client.Connection()
	relay.Drop()
	testwait.Until(t, "the client to reconnect once the relay cut its link (the last read is whether it was connected again on a later connection)", func() (bool, bool) {
		now := client.Connection()
		again := (now != conn || conn.Stats().Reconnects > 0) && now.IsConnected()
		return again, again
	})

	got := testwait.Receive(t, "the answer of the read whose get the drop cut off", answers)
	if got.err != nil || got.holder != holder {
		t.Fatalf("the read whose get the drop cut off answered holder %q, %v; want %s's claim, read again on the connection that came back", got.holder, got.err, holder)
	}
	if sent := relay.Sent(); sent != 2 {
		t.Fatalf("the relay counted %d gets of the role's claim since it was armed, want 2: the one the drop cut off and the one made again on the connection that came back", sent)
	}
}
