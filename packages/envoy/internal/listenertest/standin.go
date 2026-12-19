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

// Rule is how a stand-in answers one frame: the reply words it sends on the frame's reply subject,
// in order (bus.RelayReplyReceived, RelayReplyProgress, RelayReplyDone, RelayReplyNak), nil for
// none.
type Rule func(Frame) []string

// The rules a session's stand-in usually answers by.
var (
	// Received answers each frame received, and no more: the session holds it unwritten.
	Received Rule = Reply(bus.RelayReplyReceived)
	// Progress answers each frame received, then progress: the session holds it and its ack
	// wait starts again.
	Progress Rule = Reply(bus.RelayReplyReceived, bus.RelayReplyProgress)
	// Done answers each frame received, then done, as a session that wrote it does.
	Done Rule = Reply(bus.RelayReplyReceived, bus.RelayReplyDone)
	// Nak answers each frame nak: the session cannot take it.
	Nak Rule = Reply(bus.RelayReplyNak)
	// Nothing answers no frame, as a session that never answers.
	Nothing Rule = Reply()
)

// Reply is the rule that answers each frame with words.
func Reply(words ...string) Rule {
	return func(Frame) []string { return words }
}

// Frame is one relay frame a stand-in received: the message as the listener published it on the
// session's relay subject (bus.DeliverSubject), its reply subject the one a reply goes to, and its
// number among the frames the stand-in received, counting from 1.
type Frame struct {
	Msg    *nats.Msg
	Number int
}

// StandIn is a session's stand-in in consumer delivery: it takes the session's relay frames on a
// NATS connection the test gives, as a plugin does, answers each by its rule, and counts the frames
// it received and the replies it sent, by word. A connection probe (bus.ConnectionProbeHeader) is
// no frame: it is answered done, as the plugins answer it, unless the stand-in is silenced, and
// counted apart (Probes).
type StandIn struct {
	t       testing.TB
	conn    *nats.Conn
	session string
	rule    Rule
	sub     *nats.Subscription

	frames chan Frame
	// received counts the frames the stand-in received; probes the probes.
	received atomic.Int64
	probes   atomic.Int64
	silent   atomic.Bool
	closed   atomic.Bool

	mu        sync.Mutex
	sent      map[string]int
	probeDone int
}

// StartStandIn subscribes conn to sessionID's relay subject and answers each frame by rule (nil is
// Nothing), until the test ends or Close. conn is the test's: the stand-in unsubscribes and leaves it
// open.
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

// take is the subscription's callback: a probe is answered done, and a frame by the rule, then
// queued for Next.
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

// send publishes word on reply and counts it once nats.go took it. A send the stand-in's close cut
// short fails nothing; any other failure fails the test.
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

// Reply sends word as the answer to frame, as a session that answers later does, and counts it.
func (s *StandIn) Reply(frame Frame, word string) {
	s.send(frame.Msg.Reply, word, false)
}

// Next is the next frame the stand-in received that no Next has returned, waited for through the
// shared wait.
func (s *StandIn) Next(t testing.TB) Frame {
	t.Helper()
	return testwait.Receive(t, fmt.Sprintf("the next frame of %s's stand-in (%d received so far)", s.session, s.received.Load()), s.frames)
}

// Frames is how many frames the stand-in received.
func (s *StandIn) Frames() int { return int(s.received.Load()) }

// Probes is how many connection probes the stand-in received.
func (s *StandIn) Probes() int { return int(s.probes.Load()) }

// Sent is how many replies of word the stand-in sent, the probes' done among them.
func (s *StandIn) Sent(word string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[word]
}

// Receipts is how many receipts the stand-in sent to frames: each received and each done, less the
// probes' done.
func (s *StandIn) Receipts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[bus.RelayReplyReceived] + s.sent[bus.RelayReplyDone] - s.probeDone
}

// Silence stops the stand-in answering anything, frames and probes alike, while silent is true; a
// frame it takes meanwhile is still counted and queued for Next.
func (s *StandIn) Silence(silent bool) { s.silent.Store(silent) }

// Close unsubscribes the stand-in, after which it takes nothing; the test's cleanup calls it.
func (s *StandIn) Close() {
	if s.closed.Swap(true) {
		return
	}
	if err := s.sub.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) && !errors.Is(err, nats.ErrBadSubscription) {
		s.t.Errorf("listenertest: unsubscribe the stand-in of %s: %v", s.session, err)
	}
}

// Flush waits for the server to answer a flush of the stand-in's connection within ctx: every reply
// the stand-in sent before has reached the server.
func (s *StandIn) Flush(ctx context.Context) error { return s.conn.FlushWithContext(ctx) }
