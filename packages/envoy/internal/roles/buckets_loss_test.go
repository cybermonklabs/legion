package roles

import (
	"context"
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
		title  = "the holder whose read was lost"
	)
	for _, row := range []struct {
		name, bucket, key, value, want string
		read                           func(context.Context, *Buckets) (string, error)
	}{
		{"RoleClaim", bus.RoleClaimBucket, role, `{"holder_session_id":"` + holder + `"}`, holder, func(ctx context.Context, b *Buckets) (string, error) {
			claim, err := b.RoleClaim(ctx, role)
			return claim.HolderSessionID, err
		}},
		{"Holder", bus.SessionBucket, holder, `{"self_subscribed":true,"title":"` + title + `"}`, title, func(ctx context.Context, b *Buckets) (string, error) {
			entry, err := b.Holder(ctx, holder)
			return entry.Title, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.DIRECT.GET.KV_"+row.bucket+".$KV."+row.bucket+"."+row.key)
			client := bustest.HeldClient(t, relay.URL(), bus.WithPromptReconnect())
			bustest.Fixture(client.Connection())
			js := client.JS()
			if _, err := bus.EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.MemoryStorage}); err != nil {
				t.Fatalf("create the bucket %s: %v", row.bucket, err)
			}
			kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), js, row.bucket)
			if err != nil {
				t.Fatalf("open the bucket %s: %v", row.bucket, err)
			}
			if _, err := kv.Put(row.key, []byte(row.value)); err != nil {
				t.Fatalf("write the record the row reads: %v", err)
			}
			buckets := NewBuckets(client, Windows{})
			buckets.clock = clocktest.New(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC))
			ctx := testwait.Context(t)
			if got, err := row.read(ctx, buckets); err != nil || got != row.want {
				t.Fatalf("control: before the relay was armed the read answered %q, %v; want %q", got, err, row.want)
			}

			relay.Arm(1)
			type answer struct {
				got string
				err error
			}
			answers := make(chan answer, 1)
			go func() {
				got, err := row.read(ctx, buckets)
				answers <- answer{got: got, err: err}
			}()
			testwait.Until(t, "the relay to drop the read's get (the last read is its count of gets)", func() (int, bool) {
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
			if got.err != nil || got.got != row.want {
				t.Fatalf("the read whose get the drop cut off answered %q, %v; want %q, read again on the connection that came back", got.got, got.err, row.want)
			}
			if sent := relay.Sent(); sent != 2 {
				t.Fatalf("the relay counted %d gets since it was armed, want 2: the one the drop cut off and the one made again on the connection that came back", sent)
			}
		})
	}
}

type staleClaimReader struct {
	*bus.KeyReader
	entry nats.KeyValueEntry
}

func (kv staleClaimReader) Get(string) (nats.KeyValueEntry, error) {
	return kv.entry, nil
}

func TestTheControllerClaimReadUsesTheLeaderWhenADirectCopyIsBehind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, url := testnats.Start(t)
	client := bustest.HeldClient(t, url)
	conn := client.Connection()
	bustest.Fixture(conn)
	claims, err := bus.EnsureKeyValue(ctx, conn, client.JS(), &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	const role = "legion-infra-controller"
	if _, err := claims.Put(role, []byte(`{"holder_session_id":"ses_before"}`)); err != nil {
		t.Fatal(err)
	}
	old, err := claims.Get(role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claims.Put(role, []byte(`{"holder_session_id":"ses_after"}`)); err != nil {
		t.Fatal(err)
	}
	reader, err := client.OpenKeyReader(ctx, bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	buckets := NewBuckets(client, Windows{})
	buckets.roles = &staleClaimReader{KeyReader: reader, entry: old}
	if direct, err := buckets.RoleClaim(ctx, role); err != nil || direct.HolderSessionID != "ses_before" {
		t.Fatalf("direct read must see the predecessor, got %+v, %v", direct, err)
	}
	current, err := (leaderBucketClaims{buckets}).RoleClaim(ctx, role)
	if err != nil || current.HolderSessionID != "ses_after" || current.Revision <= old.Revision() {
		t.Fatalf("controller claim read after takeover = %+v, %v, want the succeeding holder's newer claim", current, err)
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
