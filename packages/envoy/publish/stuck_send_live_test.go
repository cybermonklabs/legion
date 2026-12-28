//go:build natslive

package publish

import (
	"bytes"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type stuckDialer struct {
	net.Dialer
	write       []byte
	stuck, free chan struct{}
}

func (d *stuckDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.Dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &stuckConn{Conn: conn, dialer: d}, nil
}

type stuckConn struct {
	net.Conn
	dialer *stuckDialer
	once   sync.Once
}

func (c *stuckConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, c.dialer.write) {
		c.once.Do(func() {
			close(c.dialer.stuck)
			<-c.dialer.free
		})
	}
	return c.Conn.Write(b)
}

// The socket takes a publish only after the call's wait has passed. nats.go holds the connection's
// lock for as long as the write lasts, and reads the call's context only after it. The call still
// ends at its wait, as an outage of no acknowledgement, and so does a later call on the subject,
// which never gets the turn that the stuck send keeps. Once the socket takes the publish the stream
// stores it, and a retry under its id answers duplicate. It catches a call that ends only when the
// socket does, and one that gives its subject's turn away while its send can still go out.
func TestACallEndsAtItsWaitWhileItsSendIsStuck(t *testing.T) {
	t.Parallel()
	const subject = "notifications.stuck"
	_, uri := testnats.Start(t)
	ctx := testwait.Context(t)
	d := &stuckDialer{write: []byte("HPUB " + subject), stuck: make(chan struct{}), free: make(chan struct{})}
	free := sync.OnceFunc(func() { close(d.free) })
	conn, err := nats.Connect(uri, nats.Name("publish-"+t.Name()), nats.SetCustomDialer(d))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(free)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{subject}, Storage: jetstream.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
	p, err := New(conn, Options{Clock: fake})
	if err != nil {
		t.Fatal(err)
	}

	ended := make(chan error, 1)
	for _, id := range []string{"stuck", "behind the stuck"} {
		go func() { _, err := p.publish(ctx, subject, id, nil); ended <- err }()
		testwait.Receive(t, "the socket's write to be stuck", d.stuck)
		fake.AwaitArmedAt(t, "the call's wait", fake.Now().Add(DefaultAcknowledgementWait))
		fake.Advance(DefaultAcknowledgementWait)
		err := testwait.Receive(t, "the call to end at its wait", ended)
		if outage := (*Outage)(nil); !errors.As(err, &outage) || outage.Reason != ReasonNoAcknowledgement {
			t.Fatalf("the call of %q ended with %v, want an outage of no acknowledgement", id, err)
		}
		p.calls.mu.Lock()
		state := p.calls.subjects[subject]
		p.calls.mu.Unlock()
		if state == nil || len(state.turn) != 1 {
			t.Fatalf("after the call of %q the stuck send does not hold its subject's turn", id)
		}
	}
	free()
	again, err := p.publish(ctx, subject, "stuck", nil)
	if err != nil || again != (Stored{Result: ResultDuplicate, Sequence: 1}) {
		t.Fatalf("the retry of the stuck publish is %+v, %v, want a duplicate of sequence 1", again, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("the stream holds %d messages, want the stuck publish's alone", info.State.Msgs)
	}
}
