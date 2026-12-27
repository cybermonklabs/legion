package roles

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestABucketsReadIsMadeOnTheConnectionThatReplacedAClosedOne(t *testing.T) {
	t.Parallel()
	const (
		role   = "reviewer"
		holder = "ses_buckets_read_replaced"
	)
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	kv, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	if _, err := kv.Put(role, []byte(`{"holder_session_id":"`+holder+`"}`)); err != nil {
		t.Fatalf("write the claim: %v", err)
	}
	buckets := NewBuckets(client, Windows{})
	ctx := testwait.Context(t)
	if claim, err := buckets.RoleClaim(ctx, role); err != nil || claim.HolderSessionID != holder {
		t.Fatalf("control: before its connection closed the claim read %+v, %v; want %s's", claim, err, holder)
	}
	closed := client.Connection()
	closed.Close()
	testwait.Until(t, "the client to serve on another connection", func() (bool, bool) {
		now := client.Connection()
		replaced := now != closed && now.IsConnected()
		return replaced, replaced
	})
	if claim, err := buckets.RoleClaim(ctx, role); err != nil || claim.HolderSessionID != holder {
		t.Fatalf("once another connection replaced the closed one the claim read %+v, %v; want %s's", claim, err, holder)
	}
}
