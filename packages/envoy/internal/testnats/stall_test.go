//go:build unix

package testnats

import (
	"bytes"
	"fmt"
	"net"
	"sync/atomic"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A StallRelay stalled while its client writes a message holds no Reload of the server behind it,
// and so no other client of that server. A Reload holds each client of its server at the end of an
// operation until every connection has reached one (relay.hold), and a StallRelay's reader stops
// at its stall after a read that takes the start of a 64 KiB PUB, as the delivery package's
// hand-back rows have it do (writeFiller). A StallRelay that forwarded that start would leave the
// server's relay part-way through the PUB, which nothing moves on until nats-server closes the
// connection as stale, about four minutes later, and every client of the server would wait that
// long behind the Reload. The StallRelay forwards only whole operations (toServer).
//
// Each subtest starts a server of its own (accountsServer), so its Reload holds no other test's
// clients, and connects one client through a StallRelay and another straight to the server's URL,
// which subscribes to the message. It stalls the relay, with Stall or with Freeze, has the first
// client write the message into its socket, and waits until the relay's reader has stopped at its
// stall. This test deliberately reloads the server with twice as many configured accounts on a
// goroutine of its own, and once the Reload holds the server's clients (or has returned) requires
// the other client's flush to be answered and the Reload to return. It then moves the relay and
// requires the message to reach the subscriber whole, and on the frozen link, which keeps what
// the server sends (Freeze), the first client's flush to be answered too. A stalled link drops
// what the server sends for good (Stall), so no flush on it can be answered.
//
// The negative control is a toServer that forwards each read as it comes: the Reload holds the
// other client's flush, and the row fails naming that flush when the shared wait gives up.
func TestAStallRelayStalledPartWayThroughAMessageHoldsNoReloadOfItsServer(t *testing.T) {
	t.Parallel()
	for _, link := range []struct {
		name  string
		stall func(*StallRelay)
		// keeps says the link keeps what the server sends while it is stalled, so a flush on it is
		// answered once it moves.
		keeps bool
	}{
		{"stalled", (*StallRelay).Stall, false},
		{"frozen", (*StallRelay).Freeze, true},
	} {
		t.Run(link.name, func(t *testing.T) {
			t.Parallel()
			const accounts = 1
			server, users := accountsServer(t, accounts)
			uri := users[0]
			stall := StartStallRelay(t, uri)
			through := Connect(t, stall.URL())
			t.Cleanup(through.Close)
			direct := Connect(t, uri)
			t.Cleanup(direct.Close)
			const subject = "testnats.stall.message"
			received := make(chan *natsgo.Msg, 1)
			if _, err := direct.ChanSubscribe(subject, received); err != nil {
				t.Fatalf("subscribe to the message: %v", err)
			}
			if err := direct.FlushWithContext(Context(t)); err != nil {
				t.Fatalf("flush the subscription: %v", err)
			}

			link.stall(stall)
			message := bytes.Repeat([]byte("0123456789abcdef"), (64<<10)/16)
			if err := through.Publish(subject, message); err != nil {
				t.Fatalf("publish the 64 KiB message through the stall relay: %v", err)
			}
			testwait.Until(t, "nats.go to write the message into its socket", func() (int, bool) {
				buffered, err := through.Buffered()
				if err != nil {
					t.Fatalf("read what nats.go holds of the message: %v", err)
				}
				return buffered, buffered == 0
			})
			stall.AwaitParked(t)

			reload := &fatalRecorder{TB: t}
			var refused error
			reloaded := make(chan struct{})
			go func() {
				defer close(reloaded)
				refused = server.Reload(reload, accountsConfig(2*accounts))
			}()
			held := server.relay
			testwait.Until(t, "the Reload to hold the server's clients, or to return", func() (string, bool) {
				select {
				case <-reloaded:
					return "returned", true
				default:
				}
				held.mu.Lock()
				defer held.mu.Unlock()
				return fmt.Sprintf("%d holds in force", held.holds), held.holds > 0
			})
			requireFlushed(t, direct, "the flush of the client connected straight to the server, sent while the Reload holds the server's clients")
			testwait.Receive(t, "the Reload to return", reloaded)
			if reload.message != "" {
				t.Fatalf("the Reload failed: %s", reload.message)
			}
			if refused != nil {
				t.Fatalf("the server refused %d accounts: %v", 2*accounts, refused)
			}

			stall.Move()
			if msg := testwait.Receive(t, "the message, once the stall relay moves", received); !bytes.Equal(msg.Data, message) {
				t.Fatalf("the subscriber received %d bytes once the stall relay moved, not the %d bytes of the message", len(msg.Data), len(message))
			}
			if link.keeps {
				requireFlushed(t, through, "the flush of the client connected through the stall relay, sent once the relay moves")
			}
		})
	}
}

// A StallRelay's socket keeps the smallest receive buffer however much its client sends through it.
// A kernel that tunes a socket's receive buffer to what its reader takes would grow the relay's as
// the relay reads, and once Stall stops the reads, the next window the socket offers would take in
// what the client wrote after the stall. A row that needs those bytes to wait in the client's own
// kernel send queue, where the client's reset discards them, would then find them in the relay's
// receive queue, which the relay forwards after Move whatever the client did
// (keepSmallestReceiveBuffer).
//
// The row relays 16 MiB of 64 KiB PUBs to a server that reads and drops them, waits until that
// server has read every byte, and requires the receive buffer of the relay's socket to be what it
// was before the client wrote. The negative control is a relay that sets the smallest receive
// buffer on its listener alone: gVisor keeps tuning a socket that only took the listener's size,
// and the row fails there; Linux tunes no such socket, so on Linux the row passes either way.
func TestAStallRelayKeepsTheSmallestReceiveBufferHoweverMuchItsClientSends(t *testing.T) {
	t.Parallel()
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the server that drops what the relay forwards: %v", err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	var drained atomic.Int64
	go func() {
		for {
			conn, err := sink.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				read := make([]byte, 64<<10)
				for {
					n, err := conn.Read(read)
					drained.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	relay := StartStallRelay(t, "nats://"+sink.Addr().String())
	client, err := net.Dial("tcp", relay.listener.Addr().String())
	if err != nil {
		t.Fatalf("connect through the stall relay: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	accepted := testwait.Until(t, "the stall relay to accept the client's socket", func() (net.Conn, bool) {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		if len(relay.conns) == 0 {
			return nil, false
		}
		return relay.conns[0].client, true
	})
	before := receiveBuffer(t, accepted)

	const relayed = 16 << 20
	op := append([]byte("PUB testnats.stall.window 65536\r\n"), make([]byte, 64<<10)...)
	op = append(op, "\r\n"...)
	deadline, _ := Context(t).Deadline()
	if err := client.SetWriteDeadline(deadline); err != nil {
		t.Fatalf("set the client's write deadline: %v", err)
	}
	var sent int64
	for range relayed / (64 << 10) {
		n, err := client.Write(op)
		sent += int64(n)
		if err != nil {
			t.Fatalf("write through the stall relay: %v", err)
		}
	}
	testwait.Until(t, "the server behind the stall relay to read every byte the client sent", func() (string, bool) {
		read := drained.Load()
		return fmt.Sprintf("%d of %d bytes", read, sent), read == sent
	})
	if after := receiveBuffer(t, accepted); after != before {
		t.Fatalf("the stall relay's socket took a receive buffer of %d bytes once it had relayed %d bytes, not the %d it had before: a stalled client's bytes would no longer wait in its own send queue", after, sent, before)
	}
}

// receiveBuffer reads the receive buffer of conn's socket (SO_RCVBUF).
func receiveBuffer(t *testing.T, conn net.Conn) int {
	t.Helper()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatalf("reach the stall relay's socket: %v", err)
	}
	var size int
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		size, readErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	}); err != nil {
		t.Fatalf("reach the stall relay's socket: %v", err)
	}
	if readErr != nil {
		t.Fatalf("read the stall relay's receive buffer: %v", readErr)
	}
	return size
}

// requireFlushed fails the test unless conn's flush, which what names, is answered, and waits for
// that answer through the shared wait (testwait.Returns), whose give-up names it. The flush has no
// bound of its own: its context ends only with the test, shown a deadline as nats.go requires one
// (clock.WithShownDeadline), so the shared wait's give-up is the one end of the wait.
func requireFlushed(t *testing.T, conn *natsgo.Conn, what string) {
	t.Helper()
	ctx, release := clock.WithShownDeadline(t.Context())
	defer release()
	var err error
	testwait.Returns(t, "an answer to "+what, func() { err = conn.FlushWithContext(ctx) })
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
