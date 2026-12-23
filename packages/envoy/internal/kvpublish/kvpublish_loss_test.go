package kvpublish_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnects lets a test connection reconnect without end, as the writer's own connection does:
// testnats.Connect makes one that does not.
func reconnects(options *nats.Options) error {
	options.AllowReconnect, options.MaxReconnect = true, -1
	return nil
}

const lossBucket = "kvpublish_loss"

// A write whose acknowledgement a drop of its connection lost ends at that loss as an outage,
// while the connection is still down, and a write made again once the connection is back lands.
// The connection goes through a hold (testnats.ReplyHold) that withholds the stream's
// acknowledgement of the second write, then is cut and refuses every reconnect until it is
// restored. Every write's context is the test's give-up (testwait.Context) shown with a deadline
// (clock.WithShownDeadline): under -timeout 0, where the give-up names none, kvpublish would bound
// a context with no deadline by its own 5 s, so nothing but the loss ends the held write.
//
// The control is publish through nats.go's own request (conn.RequestMsgWithContext): nothing ends
// its wait at the drop, the write is still waiting at the give-up, and the row fails there, naming
// the write whose acknowledgement the drop lost.
func TestAWriteWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: lossBucket}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	conn := testnats.Connect(t, hold.URL(), reconnects)
	t.Cleanup(conn.Close)
	subject := "$KV." + lossBucket + ".key"
	if _, err := kvpublish.Put(ctx, conn, subject, []byte("first")); err != nil {
		t.Fatalf("control: a write with nothing held: %v", err)
	}

	held := hold.Hold(subject)
	written := make(chan error, 1)
	go func() {
		_, err := kvpublish.Put(ctx, conn, subject, []byte("second"))
		written <- err
	}()
	testwait.Receive(t, "the hold to withhold the second write's acknowledgement", held.Withheld())
	hold.Cut()
	err = testwait.Receive(t, "the write whose acknowledgement the drop lost to answer", written)
	if !kvpublish.IsOutage(err) || !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the write whose acknowledgement the drop lost answered %v, want an outage that is the loss (bus.ErrRequestLostWithConnection)", err)
	}

	hold.Restore()
	testwait.Until(t, "a write made again once the connection is back to land (the last read is its error)", func() (error, bool) {
		_, err := kvpublish.Put(ctx, conn, subject, []byte("third"))
		return err, err == nil
	})
}
