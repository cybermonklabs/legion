package listenertest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

type Rule func(Frame) []string

var (
	Received Rule = Reply(bus.RelayReplyReceived)
	Progress Rule = Reply(bus.RelayReplyReceived, bus.RelayReplyProgress)
	Done     Rule = Reply(bus.RelayReplyReceived, bus.RelayReplyDone)
	Nak      Rule = Reply(bus.RelayReplyNak)
	Nothing  Rule = Reply()
)

func Reply(words ...string) Rule {
	return func(Frame) []string { return words }
}

type Frame struct {
	Msg    *nats.Msg
	Number int
}

type StandIn struct {
	t       testing.TB
	conn    *nats.Conn
	session string
	rule    Rule
	sub     *nats.Subscription

	frames   chan Frame
	received atomic.Int64
	probes   atomic.Int64
	silent   atomic.Bool
	closed   atomic.Bool

	mu        sync.Mutex
	sent      map[string]int
	probeDone int
}

func StartStandIn(t testing.TB, conn *nats.Conn, sessionID string, rule Rule) *StandIn {
	t.Helper()
	if rule == nil {
		rule = Nothing
	}
	s := &StandIn{t: t, conn: conn, session: sessionID, rule: rule, frames: make(chan Frame, 1024), sent: map[string]int{}}
	sub, err := conn.Subscribe(bus.DeliverSubject(sessionID), s.take)
	if err != nil {
		t.Fatalf("listenertest: subscribe the stand-in of %s to its relay subject: %v", sessionID, err)
	}
	s.sub = sub
	t.Cleanup(s.Close)
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("listenertest: flush the stand-in's subscription of %s: %v", sessionID, err)
	}
	return s
}

func (s *StandIn) take(msg *nats.Msg) {
	if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
		s.probes.Add(1)
		if !s.silent.Load() {
			s.send(msg.Reply, bus.RelayReplyDone, true)
		}
		return
	}
	frame := Frame{Msg: msg, Number: int(s.received.Add(1))}
	if !s.silent.Load() {
		for _, word := range s.rule(frame) {
			s.send(msg.Reply, word, false)
		}
	}
	select {
	case s.frames <- frame:
	default:
		s.t.Errorf("listenertest: the stand-in of %s holds %d frames no test read; frame %d is dropped from Next but counted", s.session, cap(s.frames), frame.Number)
	}
}

func (s *StandIn) send(reply, word string, probe bool) {
	if err := s.conn.Publish(reply, []byte(word)); err != nil {
		if s.closed.Load() && errors.Is(err, nats.ErrConnectionClosed) {
			return
		}
		s.t.Errorf("listenertest: the stand-in of %s replies %s on %s: %v", s.session, word, reply, err)
		return
	}
	s.mu.Lock()
	s.sent[word]++
	if probe {
		s.probeDone++
	}
	s.mu.Unlock()
}

func (s *StandIn) Reply(frame Frame, word string) {
	s.send(frame.Msg.Reply, word, false)
}

func (s *StandIn) Next(t testing.TB) Frame {
	t.Helper()
	return testwait.Receive(t, fmt.Sprintf("the next frame of %s's stand-in (%d received so far)", s.session, s.received.Load()), s.frames)
}

func (s *StandIn) Frames() int { return int(s.received.Load()) }

func (s *StandIn) Probes() int { return int(s.probes.Load()) }

func (s *StandIn) Sent(word string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[word]
}

func (s *StandIn) Receipts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[bus.RelayReplyReceived] + s.sent[bus.RelayReplyDone] - s.probeDone
}

func (s *StandIn) Silence(silent bool) { s.silent.Store(silent) }

func (s *StandIn) Close() {
	if s.closed.Swap(true) {
		return
	}
	if err := s.sub.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) && !errors.Is(err, nats.ErrBadSubscription) {
		s.t.Errorf("listenertest: unsubscribe the stand-in of %s: %v", s.session, err)
	}
}

func (s *StandIn) Flush(ctx context.Context) error { return s.conn.FlushWithContext(ctx) }
