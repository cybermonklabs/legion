package nativeclient

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsdial"
)

// The end of a context's link (dialNATS): every close of its connection and every reconnect ends
// it as a loss, whoever closes or reconnects the connection and whatever handlers its options
// set, and no message a resumed connection takes reaches the session.

// linkSubject is the subject each test's link subscribes.
const linkSubject = "link.test"

// natsStandIn is a NATS server of the test's own that names each connection by the order it
// accepted it: it sends each connection its INFO, answers each PING with a PONG, and answers each
// SUB with one message on that subscription, "connection <n>" for the nth connection, so a message
// a resumed connection took says so.
type natsStandIn struct {
	listener net.Listener
	mu       sync.Mutex
	conns    []net.Conn
}

func startNATSStandIn(t *testing.T) *natsStandIn {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &natsStandIn{listener: listener}
	t.Cleanup(s.close)
	go s.serve()
	return s
}

func (s *natsStandIn) url() string { return "nats://" + s.listener.Addr().String() }

func (s *natsStandIn) serve() {
	for n := 1; ; n++ {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		go speakNATS(conn, n)
	}
}

func speakNATS(conn net.Conn, n int) {
	defer conn.Close()
	if _, err := conn.Write([]byte(`INFO {"server_id":"link","version":"2.10.0","proto":1,"headers":true,"max_payload":1048576}` + "\r\n")); err != nil {
		return
	}
	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		switch {
		case len(fields) == 0:
		case fields[0] == "PING":
			if _, err := conn.Write([]byte("PONG\r\n")); err != nil {
				return
			}
		case fields[0] == "SUB" && len(fields) >= 3:
			payload := fmt.Sprintf("connection %d", n)
			if _, err := fmt.Fprintf(conn, "MSG %s %s %d\r\n%s\r\n", fields[1], fields[len(fields)-1], len(payload), payload); err != nil {
				return
			}
		}
	}
}

// drop closes the stand-in's end of its first connection, as a server that went away does.
func (s *natsStandIn) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[0].Close()
}

func (s *natsStandIn) close() {
	s.listener.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.conns {
		conn.Close()
	}
}

// linkEnds is what a link under test told and handed on, in order: "lost", "delivered <data>"
// for each message Forward handed on, and "returned" once Forward returned.
type linkEnds chan string

func (e linkEnds) events() linkEvents {
	return linkEvents{lost: func() { e <- "lost" }, failed: func(error) {}}
}

// forward runs l's Forward on a goroutine of its own, telling ends each message it hands on and
// its return.
func (e linkEnds) forward(l *natsLink) {
	go func() {
		l.Forward(func(msg *nats.Msg) bool {
			e <- "delivered " + string(msg.Data)
			return true
		})
		e <- "returned"
	}()
}

// dialLink dials a context's link to s as a session does (dialNATS), with options after the
// session's own options, its losses and messages told to ends.
func dialLink(t *testing.T, s *natsStandIn, ends linkEnds, options ...nats.Option) *natsLink {
	t.Helper()
	cfg := SessionConfig{Session: "s1", Servers: []string{s.url()},
		Plan: natsdial.Plan{DialBound: time.Second, PassBudget: 2 * time.Second, RedialWait: time.Millisecond}, NATS: options}
	cid, err := native.ContextID("s1", "scope", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	l, err := dialNATS(&cfg, moduleClock{clocktest.New(time.Now())})(testwait.Context(t), cid, ends.events())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l.(*natsLink)
}

// endedWithNothingResumed waits until the link has told its loss and Forward has returned, which
// it does at the first message a resumed connection takes, failing t at once if the link hands on
// a message of any connection but the first.
func endedWithNothingResumed(t *testing.T, ends linkEnds, what string) {
	t.Helper()
	lost, returned := false, false
	for !lost || !returned {
		switch event := testwait.Receive(t, what, ends); event {
		case "lost":
			lost = true
		case "returned":
			returned = true
		case "delivered connection 1":
		default:
			t.Fatalf("%s: the link handed on %q, which a resumed connection took, instead of ending", what, event)
		}
	}
}

// A reconnect a holder of the connection forces (nats.Conn.ForceReconnect, as natscred's keeper
// rotates a session's token by), which nats.go makes with AllowReconnect off, ends the link as a
// loss: the link tells its session, which closes it, and hands on none of the messages the
// resumed connection's subscriptions take. Catches: a link that watches only its connection's
// close, which a forced reconnect never comes to, so the resumed connection's frames reach the
// session with no new authenticated tail.
func TestAForcedReconnectEndsTheLinkAsALoss(t *testing.T) {
	t.Parallel()
	s := startNATSStandIn(t)
	ends := make(linkEnds, 16)
	l := dialLink(t, s, ends)
	if err := l.Subscribe(testwait.Context(t), []string{linkSubject}); err != nil {
		t.Fatal(err)
	}
	ends.forward(l)
	if got := testwait.Receive(t, "the first connection's message", ends); got != "delivered connection 1" {
		t.Fatalf("the link first told %q, want the first connection's message", got)
	}
	if err := l.conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	endedWithNothingResumed(t, ends, "the link's loss and Forward's return after a forced reconnect")
}

// A reconnect forced before the link watches its connection, here from the ConnectedCB a caller's
// option sets, which nats.go runs once the dial has connected, ends the link as well, whether the
// reconnect is still under way when the link starts to watch or has already resumed the
// connection. Catches: a link that only reads reconnects to come, which misses one that began
// while the session was still setting the connection up.
func TestAReconnectForcedFromTheConnectedCallbackEndsTheLink(t *testing.T) {
	t.Parallel()
	s := startNATSStandIn(t)
	ends := make(linkEnds, 16)
	l := dialLink(t, s, ends, func(o *nats.Options) error {
		o.ConnectedCB = func(c *nats.Conn) { _ = c.ForceReconnect() }
		return nil
	})
	// The subscription's flush can fail while the reconnect is under way; nats.go keeps it.
	_ = l.Subscribe(testwait.Context(t), []string{linkSubject})
	ends.forward(l)
	endedWithNothingResumed(t, ends, "the link's loss and Forward's return after a reconnect its ConnectedCB forced")
}

// Forward hands on nothing a connection takes once it has reconnected, and returns, even before
// anything has told the link of the reconnect: nats.go counts the reconnect before it
// resubscribes the resumed connection. Catches: a link whose end at a reconnect runs after the
// resumed connection's first messages, so a frame of that connection reaches the session before
// its loss does.
func TestForwardHandsOnNothingAResumedConnectionTook(t *testing.T) {
	t.Parallel()
	s := startNATSStandIn(t)
	conn, err := nats.Connect(s.url(), nats.NoReconnect(), nats.Name("nativeclient-"+t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	l := &natsLink{conn: conn, msgs: make(chan *nats.Msg, 16), stop: make(chan struct{})}
	ends := make(linkEnds, 16)
	ends.forward(l)
	if err := l.Subscribe(testwait.Context(t), []string{linkSubject}); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the first connection's message", ends); got != "delivered connection 1" {
		t.Fatalf("Forward first handed on %q, want the first connection's message", got)
	}
	if err := conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "Forward's return after its connection reconnected", ends); got != "returned" {
		t.Fatalf("Forward handed on %q after its connection reconnected", got)
	}
	if got := conn.Stats().Reconnects; got != 1 {
		t.Fatalf("the connection reconnected %d times, want once", got)
	}
}

// A close that runs no closed handler ends the link too: its holder's own Close under
// NoCallbacksAfterClientClose, which a session's caller can set through SessionConfig.NATS, and the
// holder's Drain, which ends in that Close; and a close by nats.go itself after a holder replaced
// the closed handler, as internal/bus does on a connection it discards. Catches: a link that hears
// of a close only through its connection's closed handler, so its session goes on holding a closed
// connection and never dials again.
func TestACloseThatRunsNoClosedHandlerEndsTheLink(t *testing.T) {
	t.Parallel()
	t.Run("the holder's Close with callbacks off", func(t *testing.T) {
		t.Parallel()
		ends := make(linkEnds, 16)
		l := dialLink(t, startNATSStandIn(t), ends, nats.NoCallbacksAfterClientClose())
		l.conn.Close()
		if got := testwait.Receive(t, "the link's loss after its holder closed the connection with callbacks off", ends); got != "lost" {
			t.Fatalf("the link told %q, want its loss", got)
		}
	})
	t.Run("the holder's Drain with callbacks off", func(t *testing.T) {
		t.Parallel()
		ends := make(linkEnds, 16)
		l := dialLink(t, startNATSStandIn(t), ends, nats.NoCallbacksAfterClientClose())
		if err := l.conn.Drain(); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the link's loss after its holder drained the connection with callbacks off", ends); got != "lost" {
			t.Fatalf("the link told %q, want its loss", got)
		}
	})
	t.Run("the server's end after a holder replaced the closed handler", func(t *testing.T) {
		t.Parallel()
		s := startNATSStandIn(t)
		ends := make(linkEnds, 16)
		l := dialLink(t, s, ends)
		l.conn.SetClosedHandler(nil)
		s.drop()
		if got := testwait.Receive(t, "the link's loss after the server ended a connection whose closed handler a holder replaced", ends); got != "lost" {
			t.Fatalf("the link told %q, want its loss", got)
		}
		if !l.conn.IsClosed() {
			t.Fatalf("the link's connection is %s, want it closed", l.conn.Status())
		}
	})
}
