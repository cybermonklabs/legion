//go:build natslive

package presence_test

import (
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const lossSession = "ses_loss"

// lossRig is a server holding the presence bucket with one entry of lossSession, and a reader's
// JetStream client whose connection goes through hold (testnats.ReplyHold), on a connection a bus
// client owns where owned is set and on one no client owns otherwise. Every read of the rows takes
// the test's give-up (testwait.Context) shown with a deadline (clock.WithShownDeadline): under
// -timeout 0, where the give-up names none, the read would be bounded by the client's default
// timeout, jetstream.New's 5 s, so nothing but the loss ends a held read.
type lossRig struct {
	hold *testnats.ReplyHold
	js   jetstream.JetStream
}

func startLossRig(t *testing.T, owned bool) *lossRig {
	t.Helper()
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adminJS.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: native.PresenceBucket}); err != nil {
		t.Fatalf("create the presence bucket: %v", err)
	}
	record := native.Presence{SessionID: lossSession, ClientInstanceID: "a1", Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "devbox", Dir: "/work"}
	if _, err := presence.Write(testnats.Context(t), admin, lossSession, record); err != nil {
		t.Fatalf("write the session's presence: %v", err)
	}
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	var conn *natsgo.Conn
	if owned {
		client, err := bus.Connect([]string{hold.URL()})
		if err != nil {
			t.Fatalf("connect the reader's bus client through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		conn = client.Connection()
	} else {
		// testnats.Connect's connection does not reconnect; a reader's does, without end.
		conn = testnats.Connect(t, hold.URL(), func(options *natsgo.Options) error {
			options.AllowReconnect, options.MaxReconnect = true, -1
			return nil
		})
		t.Cleanup(conn.Close)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return &lossRig{hold: hold, js: js}
}

// lostRead reads lossSession's presence with the replies to requests on prefix held, cuts the
// connection once the hold has withheld one, and requires the read to answer the loss as an
// *Outage while the connection is still down; then restores it and requires a read made again to
// find the session present.
func (r *lossRig) lostRead(t *testing.T, prefix string) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	if got, err := presence.ReadSession(ctx, r.js, lossSession); err != nil || !got.Present {
		t.Fatalf("control: the read with nothing held answered %+v, %v; want the session present", got, err)
	}
	held := r.hold.Hold(prefix)
	read := make(chan error, 1)
	go func() {
		_, err := presence.ReadSession(ctx, r.js, lossSession)
		read <- err
	}()
	testwait.Receive(t, "the hold to withhold a reply to "+prefix, held.Withheld())
	r.hold.Cut()
	err := testwait.Receive(t, "the read whose reply the drop lost to answer", read)
	var outage *presence.Outage
	if !errors.As(err, &outage) || !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the read whose reply the drop lost answered %v, want an *Outage that is the loss (bus.ErrRequestLostWithConnection)", err)
	}
	r.hold.Restore()
	testwait.Until(t, "a read made again once the connection is back to find the session (the last read is its error)", func() (error, bool) {
		got, err := presence.ReadSession(ctx, r.js, lossSession)
		return err, err == nil && got.Present
	})
}

// A presence read whose stream info page a drop of its connection lost ends at that loss as an
// *Outage, while the connection is still down, on a connection no bus client owns, and a read made
// again once the connection is back answers the session's presence. The stream info goes through
// bus.RequestConfirmedOnConn (leaderPage), whose wait follows the connection's own life.
//
// The control is leaderPage through nats.go's own request (conn.RequestWithContext): nothing ends
// its wait at the drop, the read is still waiting at the give-up, and the row fails there, naming
// the read whose reply the drop lost.
func TestASessionReadWhoseStreamInfoReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	startLossRig(t, false).lostRead(t, "$JS.API.STREAM.INFO.KV_"+native.PresenceBucket)
}

// A presence read whose stream message get at the leader a drop of its connection lost ends at
// that loss as an *Outage, while the connection is still down, where a bus client owns the
// connection, and a read made again once the connection is back answers the session's presence.
// The get goes out on the bus's legacy context (bus.JetStreamOn), whose wait ends at the loss of a
// connection a client owns; on one no client owns it waits out the read's bound.
//
// The control is leaderMessages on nats.go's own legacy context (conn.JetStream): nothing ends its
// wait at the drop, the read is still waiting at the give-up, and the row fails there, naming the
// read whose reply the drop lost.
func TestASessionReadWhoseLeaderGetTheDropLostEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	startLossRig(t, true).lostRead(t, "$JS.API.STREAM.MSG.GET.KV_"+native.PresenceBucket)
}
