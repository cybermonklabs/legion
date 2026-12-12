package nativeclient

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context takes a live message as a frame only when native.DecodeFrame takes its header (which
// holds Nats-Stream to ENVOY_MAILBOXES, every header its kind needs, and Nats-TTL to a republished
// frame) and when the mailbox it names is one the context may read; it drops and counts every
// other message. A copy frame holds its copy with the verified origin native.ReadOrigin reads from
// the frame, or the permanent refusal it takes its place with (machine_refusals.go). A taken frame
// waits in the live buffer until a tail answer decides its mailbox_stream_id: until then it is
// neither compared with any position nor given to the host.

// subscribe takes a confirmed live subscription: the identity is held again only from the answer
// of a tail request sent now. A subscription confirmed again with no Disconnected between is a
// reconnect all the same. At the session's end the connection only carries the context's
// retirement: the reconnect recovers nothing else.
func (m *Machine) subscribe(c *contextState, now time.Time) {
	if c.subscribed {
		m.disconnect(c)
	}
	c.subscribed = true
	c.held = ""
	c.tail = nil
	if m.ending {
		return
	}
	m.sendTail(c, now, tailConnect)
	m.arm(c, TimerHeartbeat, now.Add(m.periods.Heartbeat))
	if c.reg != nil || !c.registered {
		m.register(c, now)
	}
	m.rolesReconnected(c, now)
}

// disconnect drops what went with the connection: the buffered frames, the requests in progress
// and the read. A copy with the host, a dead letter's refused copy and a position write go on, and
// a dead letter or retirement in flight is sent again on the next connection.
func (m *Machine) disconnect(c *contextState) {
	c.subscribed = false
	c.held = ""
	c.tail = nil
	for _, e := range c.buf {
		if e.gap == nil {
			m.count(c, CountDisconnected, "")
		}
	}
	c.buf, c.frames, c.bytes = nil, 0, 0
	c.attempt = nil
	c.reading, c.readHold = false, false
	c.gapDue, c.gapReported, c.gapQueued = false, false, false
	if c.reg != nil {
		c.reg.pending = false
	}
	if it := c.item; it != nil && it.refusal != nil && it.refusal.id != "" {
		it.refusal.id = ""
		m.disarm(c, TimerDeadLetter)
	}
	if rt := c.retiring; rt != nil && rt.id != "" {
		rt.id = ""
		m.disarm(c, TimerRetirement)
	}
	m.disarm(c, TimerTail)
	m.disarm(c, TimerCatchup)
	m.disarm(c, TimerRegistration)
	m.disarm(c, TimerHeartbeat)
	m.rolesDisconnected(c)
}

// take applies the frame-acceptance rule to one live message, and buffers the frame it takes.
func (m *Machine) take(c *contextState, now time.Time, header map[string][]string, data []byte) {
	f, err := native.DecodeFrame(header)
	if err != nil {
		detail := err.Error()
		if fe := (*native.FrameError)(nil); errors.As(err, &fe) {
			detail = fe.Reason
		}
		m.count(c, CountFrameRefused, detail)
		return
	}
	size := len(data)
	for name, values := range header {
		for _, value := range values {
			size += len(name) + len(value)
		}
	}
	if f.Mailbox == native.MailboxKindRole {
		m.takeRole(c, now, f, data, size)
		return
	}
	// A session mailbox the context may read is its own or another of its session, which a
	// replacement context's merged view reads.
	if sid, _, _ := strings.Cut(strings.TrimPrefix(f.Subject, native.SessionMailboxPrefix), "."); sid != m.session {
		m.count(c, CountWrongMailbox, f.Subject)
		return
	}
	replay, ok := m.replayOf(c, header, &f)
	if !ok {
		return
	}
	e := &entry{frame: f, size: size}
	if f.Item.Copy != nil {
		e.copy, e.refusal = m.decodeCopy(&f, data)
		if replay != "" {
			if e.refusal != nil {
				// The replay's copy was refused, and dead-lettered, when the context first met it.
				m.count(c, e.refusal.reason, e.refusal.detail)
				return
			}
			e.copy.Replay = replay
		}
	}
	if c.frames+1 > m.bufferFrames || c.bytes+e.size > m.bufferBytes {
		m.overflow(c, now)
		return
	}
	c.arrivals++
	e.arrived = c.arrivals
	c.buf = append(c.buf, e)
	c.frames++
	c.bytes += e.size
}

// replayOf is the operator identity of frame f, whose header is header, when it is a frame of an
// operator's replay: a catch-up frame that carries listenerwire.CatchupReplayHeader. It is "" for
// every other frame, and false, counted, for a replay frame the context does not take: one whose
// value is no operator identity, one of another mailbox than its own, which a replay never reads,
// and one that carries no copy, since a replay shows the host copies alone.
func (m *Machine) replayOf(c *contextState, header map[string][]string, f *native.Frame) (string, bool) {
	values := header[listenerwire.CatchupReplayHeader]
	if len(values) == 0 || f.Kind != native.FrameKindCatchup {
		return "", true
	}
	// DecodeFrame refused a header name that holds two values.
	switch identity := values[0]; {
	case !native.ValidSubjectToken(identity):
		m.count(c, CountFrameRefused, native.RefusalInvalidHeader)
	case f.Subject != c.mailbox:
		m.count(c, CountWrongMailbox, f.Subject)
	case f.Item.Copy == nil:
		m.count(c, CountReplayDropped, f.Item.Type)
	default:
		return identity, true
	}
	return "", false
}

// decodeCopy is the copy frame f carries with body data, with the verified origin
// native.ReadOrigin reads from the frame alone, or the permanent refusal it takes its place with:
// a family copy the host must not see, or a body that is no envelope.
func (m *Machine) decodeCopy(f *native.Frame, data []byte) (*Copy, *deadLetter) {
	cp := f.Item.Copy
	origin, err := native.ReadOrigin(f.Subject, cp.OriginSubject, cp.OriginProject, m.session)
	if err != nil {
		return nil, originRefusal(err)
	}
	var env listenerwire.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, envelopeRefusal(err)
	}
	if err := env.Validate(); err != nil {
		return nil, envelopeRefusal(err)
	}
	return &Copy{
		MailboxSubject:    f.Subject,
		MailboxSeq:        f.Sequence,
		PublicationDigest: cp.PublicationDigest,
		Origin:            origin,
		Envelope:          env,
	}, nil
}

// overflow discards the buffer's volatile copies, the frame that would pass its bound among them,
// and reads again from the context's position: the stored mailbox still holds every copy.
func (m *Machine) overflow(c *contextState, now time.Time) {
	kept := c.buf[:0]
	for _, e := range c.buf {
		if e.gap != nil {
			kept = append(kept, e)
			continue
		}
		m.count(c, CountBufferOverflow, "")
	}
	m.count(c, CountBufferOverflow, "")
	clear(c.buf[len(kept):])
	c.buf, c.frames, c.bytes = kept, 0, 0
	if a := c.attempt; a != nil {
		// Its accepted frames are gone, so its answer completes no read.
		a.result = nil
		if !a.closed {
			m.closeAttempt(c)
		}
	}
	m.startRead(c, now)
}

// route moves the waiting frames whose identity is decided, in arrival order, to the work they
// wait for: a replay's copy to the host's queue, a catch-up frame to its attempt's chain, a
// republished frame to live handling. It stops at the first frame it cannot decide, which waits
// for a tail answer: that frame starts one tail request when none is pending, and only once.
func (m *Machine) route(c *contextState, now time.Time) {
	for i := 0; i < len(c.buf); {
		e := c.buf[i]
		if e.state != entryWaiting {
			i++
			continue
		}
		if c.held == "" {
			return
		}
		if e.frame.MailboxStreamID != c.held {
			if c.tail == nil && !e.tailStarted {
				e.tailStarted = true
				m.sendTail(c, now, tailIdentity)
			}
			return
		}
		if !c.ready() {
			return
		}
		switch {
		case e.copy != nil && e.copy.Replay != "":
			e.state = entryReplay
			i++
			continue
		case e.frame.Kind != native.FrameKindCatchup:
			e.state = entryLive
			i++
			continue
		}
		if m.chain(c, e) {
			e.state = entryChained
			i++
			continue
		}
		m.remove(c, i)
	}
}

// chain applies the catch-up chain rule to frame e and counts it when it fails: a catch-up frame is
// taken only for the pending attempt, and only when its Nats-Last-Sequence is the attempt's chain
// head. A break ends the attempt's frames.
func (m *Machine) chain(c *contextState, e *entry) bool {
	a := c.attempt
	switch {
	case a == nil || a.closed || e.frame.CatchupRequestID != a.id:
		m.count(c, CountStaleFrame, e.frame.CatchupRequestID)
		return false
	case e.frame.LastSequence != a.head:
		m.count(c, CountChainBreak, e.frame.CatchupRequestID)
		m.closeAttempt(c)
		return false
	}
	a.head = e.frame.Sequence
	return true
}

// decide takes a tail answer naming identity id, sent when frame sentAt was the last to arrive. It
// drops and counts each buffered frame of another identity that arrived before the request was
// sent, with no use of its sequence; one that arrived later waits for a tail answer of its own. A
// new identity takes the stream_replaced path before any frame's sequence is used, with restored,
// the restored_through the answer names, as the bound of what the restore kept.
func (m *Machine) decide(c *contextState, id string, sentAt uint64, restored *uint64) {
	for i := 0; i < len(c.buf); {
		e := c.buf[i]
		if e.gap != nil || e.frame.MailboxStreamID == id {
			i++
			continue
		}
		if e.arrived <= sentAt {
			m.count(c, CountWrongIdentity, e.frame.MailboxStreamID)
			m.remove(c, i)
			continue
		}
		e.state = entryWaiting
		i++
	}
	c.held = id
	m.decideRoles(c, id, sentAt)
	switch c.pos.MailboxStreamID {
	case "":
		// A context with no position starts under the current identity.
		c.pos.MailboxStreamID = id
	case id:
		// The identity the view is bound to stands: no replacement is owed.
		c.replacing, c.restoredThrough = "", nil
	default:
		// The read in progress counts in the replaced stream's sequences, so it ends here; its
		// accepted frames were of that stream, and the loop above settled them. So does a dead
		// letter's refused copy: the restarted view meets it again under the new identity.
		if c.attempt != nil {
			c.attempt = nil
			c.readHold = false
			m.disarm(c, TimerCatchup)
		}
		if it := c.item; it != nil && it.refusal != nil {
			c.item = nil
			m.disarm(c, TimerDeadLetter)
		}
		m.dropGapEntries(c)
		if c.replacing != id || restored != nil {
			// A later answer naming the same new identity but no restored_through keeps the one an
			// earlier answer named.
			c.restoredThrough = nil
			if restored != nil {
				through := *restored
				c.restoredThrough = &through
			}
		}
		c.replacing = id
		if !c.replaceQueued {
			c.replaceQueued = true
			c.notices = append(c.notices, notice{kind: noticeReplaced})
		}
	}
}

// dropGapEntries removes the retention gap a read's answer placed among its frames, with the read.
func (m *Machine) dropGapEntries(c *contextState) {
	for i := 0; i < len(c.buf); {
		if c.buf[i].gap != nil {
			m.remove(c, i)
			continue
		}
		i++
	}
	c.gapQueued = false
}

// remove takes entry i out of the buffer.
func (m *Machine) remove(c *contextState, i int) {
	if e := c.buf[i]; e.gap == nil {
		c.frames--
		c.bytes -= e.size
	}
	c.buf = slices.Delete(c.buf, i, i+1)
}

// first is the index of the first buffered entry in state s, or -1.
func (c *contextState) first(s entryState) int {
	for i, e := range c.buf {
		if e.state == s {
			return i
		}
	}
	return -1
}
