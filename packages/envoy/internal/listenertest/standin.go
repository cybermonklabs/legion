package listenertest

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Rule is how a stand-in answers one frame: the reply words that it sends on the frame's reply
// subject, in order.
type Rule func(Frame) []string

// Done answers each frame received, then done, as a session that wrote it does.
var Done Rule = func(Frame) []string { return []string{bus.RelayReplyReceived, bus.RelayReplyDone} }

// Frame is one relay frame that a stand-in received on its session's relay subject
// (bus.DeliverSubject). Its reply subject is the one a reply goes to.
type Frame struct {
	Msg *nats.Msg
}

// StandIn stands in for a session that takes relay frames: it takes them on a NATS connection that
// the test gives and answers each by its rule. A connection probe (bus.ConnectionProbeHeader) is no
// frame, and is answered done.
type StandIn struct {
	t       testing.TB
	conn    *nats.Conn
	session string
	rule    Rule
	sub     *nats.Subscription
	frames  chan Frame
	closed  atomic.Bool
}

// StartStandIn subscribes conn to sessionID's relay subject and answers each frame by rule, until
// the test ends or Close. The stand-in leaves conn open.
func StartStandIn(t testing.TB, conn *nats.Conn, sessionID string, rule Rule) *StandIn {
	t.Helper()
	s := &StandIn{t: t, conn: conn, session: sessionID, rule: rule, frames: make(chan Frame, 1024)}
	sub, err := conn.Subscribe(bus.DeliverSubject(sessionID), s.take)
	if err != nil {
		t.Fatalf("listenertest: subscribe the stand-in of %s to its relay subject: %v", sessionID, err)
	}
	s.sub = sub
	t.Cleanup(s.Close)
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("listenertest: flush the stand-in's subscription of %s: %v", sessionID, err)
	}
	return s
}

func (s *StandIn) take(msg *nats.Msg) {
	if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
		s.reply(msg.Reply, bus.RelayReplyDone)
		return
	}
	frame := Frame{Msg: msg}
	for _, word := range s.rule(frame) {
		s.reply(msg.Reply, word)
	}
	select {
	case s.frames <- frame:
	default:
		s.t.Errorf("listenertest: the stand-in of %s holds %d frames no test read, and drops the next", s.session, cap(s.frames))
	}
}

func (s *StandIn) reply(subject, word string) {
	err := s.conn.Publish(subject, []byte(word))
	if err != nil && !(s.closed.Load() && errors.Is(err, nats.ErrConnectionClosed)) {
		s.t.Errorf("listenertest: the stand-in of %s replies %s on %s: %v", s.session, word, subject, err)
	}
}

// Next waits for the next frame that no Next has returned.
func (s *StandIn) Next(t testing.TB) Frame {
	t.Helper()
	return testwait.Receive(t, fmt.Sprintf("the next frame of %s's stand-in", s.session), s.frames)
}

// Close unsubscribes the stand-in, after which it takes nothing; the test's cleanup calls it.
func (s *StandIn) Close() {
	if s.closed.Swap(true) {
		return
	}
	if err := s.sub.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) && !errors.Is(err, nats.ErrBadSubscription) {
		s.t.Errorf("listenertest: unsubscribe the stand-in of %s: %v", s.session, err)
	}
}
