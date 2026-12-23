package nativeclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The session's agent-stream control subject (contracts.AgentStreamControlSubject) carries
// Dispatch's controls of the session's live agent stream: watch, which Dispatch publishes with no
// reply subject, and replay, history and interrupt, each a request whose answer goes to its reply
// subject, at most once, on the reply subject the request came with. Inside the session account
// another session can aim a response at this subject, which arrives as a publish acknowledgement
// with no header and no reply subject, so the session takes a message with no reply subject only
// when it decodes exactly as the watch control, and a request only with a reply subject and
// decoding as that request. It drops and counts anything else.

// The kinds of an agent-stream control (packages/contracts/src/agent-stream.ts).
const (
	ControlWatch     = "watch"
	ControlReplay    = "replay"
	ControlHistory   = "history"
	ControlInterrupt = "interrupt"
)

// AgentStreamControl is one control of the session's live agent stream, which the host's
// AgentStream takes.
type AgentStreamControl struct {
	// Kind is ControlWatch, ControlReplay, ControlHistory or ControlInterrupt.
	Kind string
	// Before is a history request's cursor, and TurnID an interrupt's turn.
	Before string
	TurnID string
}

// controlFields are the fields of a control of each kind, exactly: {"v":1,"type":…} and the
// fields of its kind, as Dispatch writes it.
var controlFields = map[string][]string{
	ControlWatch:     {"type", "v"},
	ControlReplay:    {"type", "v"},
	ControlHistory:   {"before", "type", "v"},
	ControlInterrupt: {"turnId", "type", "v"},
}

// decodeControl is the control msg carries, or why msg is none the session takes.
func decodeControl(msg *nats.Msg) (AgentStreamControl, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(msg.Data, &fields); err != nil {
		return AgentStreamControl{}, fmt.Errorf("no control: %w", err)
	}
	var version int
	var c AgentStreamControl
	if json.Unmarshal(fields["v"], &version) != nil || version != contracts.AgentStreamProtocol || json.Unmarshal(fields["type"], &c.Kind) != nil {
		return AgentStreamControl{}, errors.New("no control of this protocol")
	}
	want, ok := controlFields[c.Kind]
	if !ok {
		return AgentStreamControl{}, fmt.Errorf("no control of kind %q", c.Kind)
	}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		return AgentStreamControl{}, fmt.Errorf("a %s control with the fields %q", c.Kind, got)
	}
	switch c.Kind {
	case ControlHistory:
		if json.Unmarshal(fields["before"], &c.Before) != nil || !contracts.ValidHistoryCursor(c.Before) {
			return AgentStreamControl{}, errors.New("a history control whose cursor is no string of 1 to the cursor bound's bytes")
		}
	case ControlInterrupt:
		if json.Unmarshal(fields["turnId"], &c.TurnID) != nil || !contracts.ValidTurnID(c.TurnID) {
			return AgentStreamControl{}, errors.New("an interrupt control whose turn id is no string of 1 to the turn id bound's characters")
		}
	}
	if msg.Reply == "" && c.Kind != ControlWatch {
		return AgentStreamControl{}, fmt.Errorf("a %s control with no reply subject", c.Kind)
	}
	return c, nil
}

// control takes msg, a message on the session's agent-stream control subject, which came on
// context c's connection: a control the session takes goes to the host's AgentStream, and the
// answer the host gives a request goes to the request's reply subject, once (controlReplies).
func (s *Session) control(c *contextLink, msg *nats.Msg) {
	control, err := decodeControl(msg)
	if err != nil {
		s.count(c.id, CountControlRefused, err.Error())
		return
	}
	if control.Kind != ControlWatch && !s.controls.take(msg.Reply) {
		s.count(c.id, CountControlRefused, fmt.Sprintf("a %s request the session took already, on %s", control.Kind, msg.Reply))
		return
	}
	l, reply := c.link, msg.Reply
	s.tasks.Go(func() {
		answer, err := s.host.AgentStream(s.ctx, control)
		if err != nil || control.Kind == ControlWatch {
			return
		}
		if err := l.Publish(&nats.Msg{Subject: reply, Data: answer}); err != nil {
			s.post(func() { s.count(c.id, CountRequestUnsent, "agent stream answer: "+err.Error()) })
		}
	})
}

// The recent cache covers repeated controls on one link. Overlap pins cannot be count-evicted:
// the last subscribed link must pass its flushed delivery barrier after every older link closes.
type controlReplies struct {
	taken    map[string]struct{}
	order    []string
	next     int
	pinned   map[string]struct{}
	overlaps map[*contextLink]struct{}
	epoch    uint64
}

func (r *controlReplies) begin(c *contextLink) {
	if r.overlaps == nil {
		r.overlaps = map[*contextLink]struct{}{}
	}
	r.overlaps[c] = struct{}{}
	r.epoch++
	if len(r.overlaps) > 1 {
		if r.pinned == nil {
			r.pinned = map[string]struct{}{}
		}
		for reply := range r.taken {
			r.pinned[reply] = struct{}{}
		}
	}
}

func (r *controlReplies) end(c *contextLink) {
	if _, ok := r.overlaps[c]; !ok {
		return
	}
	delete(r.overlaps, c)
	r.epoch++
	if len(r.overlaps) == 0 {
		r.overlaps = nil
		r.pinned = nil
	}
}

func (r *controlReplies) drained(c *contextLink, epoch uint64) {
	if _, ok := r.overlaps[c]; ok && r.epoch == epoch && len(r.overlaps) == 1 {
		r.pinned = nil
	}
}

func (r *controlReplies) take(reply string) bool {
	if _, ok := r.pinned[reply]; ok {
		return false
	}
	if _, ok := r.taken[reply]; ok {
		return false
	}
	if r.taken == nil {
		r.taken = make(map[string]struct{})
	}
	if len(r.order) < messageBuffer {
		r.order = append(r.order, reply)
	} else {
		delete(r.taken, r.order[r.next])
		r.order[r.next] = reply
		r.next = (r.next + 1) % messageBuffer
	}
	r.taken[reply] = struct{}{}
	if r.pinned != nil {
		r.pinned[reply] = struct{}{}
	}
	return true
}

func (s *Session) endControls(c *contextLink) {
	s.controls.end(c)
	c.controlBarrier = nil
	s.drainControls()
}

func (s *Session) drainControls() {
	if len(s.controls.overlaps) != 1 || s.controls.pinned == nil {
		return
	}
	for c := range s.controls.overlaps {
		if c.link == nil || c.controlBarrier != nil {
			return
		}
		c.controlBarrier = &nats.Msg{}
		c.controlEpoch = s.controls.epoch
		l, gen, marker := c.link, c.gen, c.controlBarrier
		s.tasks.Go(func() {
			ctx, cancel := clock.WithShownTimeout(s.clock, s.ctx, s.storeAnswer)
			err := l.DrainBarrier(ctx, marker)
			cancel()
			if err != nil {
				s.post(func() { s.linkLost(c, gen) })
			}
		})
	}
}
