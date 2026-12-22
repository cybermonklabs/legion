package roles

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of Buckets whose request the drop of its connection cut off in flight is read again on
// the connection that comes back, inside the read's own bound (within, bus.Reconnected), and
// answers the claim the bucket holds: the loss says nothing of the claim, so answering it would
// leave Dispatch's outbox holding the event unresolved until its next batch (roles.ResolveHolder).
//
// The client reaches the hub through a relay that drops the first direct get of the role's claim
// after it is armed, so that read is in flight with no answer coming; the row reads the relay's
// count of that send, then cuts every link the relay holds. The client redials at once
// (WithPromptReconnect), the relay passes the second get, and the read answers the claim. The
// read's bound is production's readTimeout on the Buckets' fake clock, which the row never moves,
// so no bound of the read's own ends it before the reconnect on a loaded machine: every wait is
// the test's own deadline (testwait).
//
// The control is a read before the relay is armed, which answers the claim. The negative control
// is within as it was, which answered the loss: the row fails at its check of the read's answer.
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
	// The control, which also opens the role bucket's handle, so the read below sends its get alone.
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
	// nats.go's own status: client.Connected's flag moves only on the connection's callbacks, after
	// nats.go's report of the drop, so it can still read the connection up from before it.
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

type behindClaimCopy struct {
	nats.KeyValue
	stale map[string]nats.KeyValueEntry
}

func (copy behindClaimCopy) Get(key string) (nats.KeyValueEntry, error) {
	if entry := copy.stale[key]; entry != nil {
		return entry, nil
	}
	return copy.KeyValue.Get(key)
}

func TestControllerClaimUsesLeaderDespiteStaleDirectRead(t *testing.T) {
	const controller, reviewer = "legion-demo-controller", "reviewer"
	const former, appointed = "ses_former_holder", "ses_new_holder"
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	ctx := testwait.Context(t)
	js := client.JS()
	kv, err := bus.EnsureKeyValue(ctx, client.Connection(), js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	stale := make(map[string]nats.KeyValueEntry)
	for _, role := range []string{controller, reviewer} {
		if _, err := kv.Put(role, []byte(former)); err != nil {
			t.Fatal(err)
		}
		stale[role], err = kv.Get(role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(role, []byte(appointed)); err != nil {
			t.Fatal(err)
		}
	}
	// Inject the older entry only into the direct read. The real stream serves leader reads.
	replica := bus.NewKeyValue(behindClaimCopy{KeyValue: kv.Legacy(), stale: stale}, kv.WatchHandle(), kv.Streams())
	if got, err := replica.Get(controller); err != nil || string(got.Value()) != former {
		t.Fatalf("control: direct read = %v, %v; want the previous holder %s", got, err, former)
	}
	buckets := NewBuckets(client, Windows{})
	buckets.js, buckets.roles = js, &replica
	if got, err := buckets.RoleClaim(ctx, controller); err != nil || got.HolderSessionID != appointed {
		t.Errorf("controller claim = %+v, %v; want newly appointed holder %s", got, err, appointed)
	}
	if got, err := buckets.RoleClaim(ctx, reviewer); err != nil || got.HolderSessionID != former {
		t.Errorf("ordinary claim = %+v, %v; want direct read of %s", got, err, former)
	}
}
