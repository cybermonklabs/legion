package roles

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of Buckets whose request reached the server, and whose answer the drop of its
// connection then cut off, is read again on the connection that comes back, inside the read's own
// bound (within, bus.Reconnected), and answers the record the bucket holds: the loss says nothing
// of the record, so answering it would leave Dispatch's outbox holding the event unresolved until
// its next batch (roles.ResolveHolder). The row RoleClaim reads a role's claim from the role
// bucket, and the row Holder a holder's record from the session bucket.
//
// The client reaches the hub through a hold (testnats.ReplyHold) that withholds the answer to the
// row's direct get once it is armed, so that read is in flight with no answer coming once the hold
// reports the answer withheld; the hold then drops every link it relays and holds nothing more.
// The client redials at once (WithPromptReconnect) and the read answers the record, which only a
// get made again on the new connection can bring. The read's bound is production's readTimeout on
// the Buckets' fake clock, which the row never moves, so no bound of the read's own ends it before
// the reconnect on a loaded machine: every wait is the test's own deadline (testwait).
//
// The control of each row is a read before the hold is armed, which answers the record. The
// negative control is within with no read made again after the loss (bus.Reconnected), which
// answers the loss: each row fails at its check of the read's answer.
func TestABucketsReadLostWithItsConnectionInFlightIsReadAgainOnTheNewConnection(t *testing.T) {
	const (
		role   = "reviewer"
		holder = "ses_buckets_read_lost"
		title  = "the holder whose read was lost"
	)
	record, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, Title: title})
	if err != nil {
		t.Fatalf("encode the holder's record: %v", err)
	}
	for _, row := range []struct {
		name, bucket, key string
		value             []byte
		// read is the row's read of Buckets, answering the field the row compares with want.
		read func(context.Context, *Buckets) (string, error)
		want string
	}{
		{"RoleClaim", bus.RoleClaimBucket, role, []byte(`{"holder_session_id":"` + holder + `"}`), func(ctx context.Context, b *Buckets) (string, error) {
			claim, err := b.RoleClaim(ctx, role)
			return claim.HolderSessionID, err
		}, holder},
		{"Holder", bus.SessionBucket, holder, record, func(ctx context.Context, b *Buckets) (string, error) {
			entry, err := b.Holder(ctx, holder)
			return entry.Title, err
		}, title},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			client, err := bus.Connect([]string{hold.URL()}, bus.WithPromptReconnect())
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			bustest.Fixture(client.Connection())
			js := client.JS()
			if _, err := bus.EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.MemoryStorage}); err != nil {
				t.Fatalf("create the bucket %s: %v", row.bucket, err)
			}
			kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), js, row.bucket)
			if err != nil {
				t.Fatalf("open the bucket %s: %v", row.bucket, err)
			}
			if _, err := kv.Put(row.key, row.value); err != nil {
				t.Fatalf("write the record the row reads: %v", err)
			}
			buckets := NewBuckets(client, Windows{})
			buckets.clock = clocktest.New(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC))
			ctx := testwait.Context(t)
			// The control, which also opens the bucket's handle, so the read below sends its get alone.
			if got, err := row.read(ctx, buckets); err != nil || got != row.want {
				t.Fatalf("control: before the hold was armed the read answered %q, %v; want %q", got, err, row.want)
			}

			held := hold.Hold("$JS.API.DIRECT.GET.KV_" + row.bucket + ".$KV." + row.bucket + "." + row.key)
			type answer struct {
				got string
				err error
			}
			answers := make(chan answer, 1)
			go func() {
				got, err := row.read(ctx, buckets)
				answers <- answer{got: got, err: err}
			}()
			testwait.Receive(t, "the hold to withhold the answer to the read's get", held.Withheld())
			conn := client.Connection()
			hold.Drop()
			// nats.go's own status: client.Connected's flag moves only on the connection's callbacks,
			// after nats.go's report of the drop, so it can still read the connection up from before it.
			testwait.Until(t, "the client to reconnect once the hold dropped its link (the last read is whether it was connected again on a later connection)", func() (bool, bool) {
				now := client.Connection()
				again := (now != conn || conn.Stats().Reconnects > 0) && now.IsConnected()
				return again, again
			})

			got := testwait.Receive(t, "the answer of the read whose get the drop cut off", answers)
			if got.err != nil || got.got != row.want {
				t.Fatalf("the read whose get the drop cut off answered %q, %v; want %q, read again on the connection that came back", got.got, got.err, row.want)
			}
		})
	}
}
