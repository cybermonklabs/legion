package nativeclient

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context takes a live message as a frame only when native.DecodeFrame takes its header and body
// (which holds Nats-Stream to ENVOY_MAILBOXES, every header its kind needs, Nats-TTL to a
// republished frame, and no body to a withheld item), when the Envoy-Mailbox-Predecessor it
// carries, if any, is one native.ParseMailboxPredecessor reads, and when the mailbox it names is
// one the context may read; it drops and counts every other message, so no position moves past it.
// A copy frame holds its copy with the verified origin native.ReadOrigin reads from the frame, the
// permanent refusal it takes its place with (machine_refusals.go), or the copy that waits for a
// newer reader. A taken frame waits in the live buffer until a tail answer decides its
// mailbox_stream_id: until then it is neither compared with any position nor given to the host.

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
// a dead letter, retirement or follow or unfollow in flight is sent again on the next connection.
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
	m.endInherited(c)
	c.inherited.hold = false
	c.formatWaiting = false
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
	if len(c.changes) > 0 {
		c.changes[0].id, c.changes[0].hold = "", false
	}
	m.disarm(c, TimerTail)
	m.disarm(c, TimerCatchup)
	m.disarm(c, TimerRegistration)
	m.disarm(c, TimerChange)
	m.disarm(c, TimerHeartbeat)
	m.rolesDisconnected(c)
}

// take applies the frame-acceptance rule to one live message, and buffers the frame it takes.
func (m *Machine) take(c *contextState, header map[string][]string, data []byte) {
	f, err := native.DecodeFrame(header, data)
	if err != nil {
		detail := err.Error()
		if fe := (*native.FrameError)(nil); errors.As(err, &fe) {
			detail = fe.Reason
		}
		m.count(c, CountFrameRefused, detail)
		return
	}
	if values := header[native.HeaderMailboxPredecessor]; len(values) > 0 {
		if _, ok := native.ParseMailboxPredecessor(values[0]); !ok {
			m.count(c, CountFrameRefused, native.RefusalInvalidHeader)
			return
		}
	}
	size := len(data)
	for name, values := range header {
		for _, value := range values {
			size += len(name) + len(value)
		}
	}
	if f.Mailbox == native.MailboxKindRole {
		m.takeRole(c, f, data, size)
		return
	}
	if !native.AcceptFrameMailbox(f, native.FrameAcceptanceContext{Session: m.session}) && !c.inheritedFrame(&f) {
		m.count(c, CountWrongMailbox, f.Subject)
		return
	}
	if c.inheritedFrame(&f) && c.inherited.attempt.truncated {
		m.count(c, CountBufferOverflow, "")
		return
	}
	replay, ok := m.replayOf(c, header, &f)
	if !ok {
		return
	}
	e := &entry{frame: f, size: size, replay: replay != ""}
	if f.Item.Copy != nil {
		e.copy, e.refusal, e.newer = m.decodeCopy(&f, data)
		if replay != "" {
			if e.refusal != nil {
				// The replay's copy was refused, and dead-lettered, when the context first met it.
				m.count(c, e.refusal.reason, e.refusal.detail)
				return
			}
			if e.copy != nil {
				e.copy.Replay = replay
			}
		}
	}
	if m.overBound(&c.frameBuffer, e.size) {
		if c.inheritedFrame(&f) && slices.ContainsFunc(c.buf, func(e *entry) bool {
			return e.gap == nil && e.frame.CatchupRequestID == f.CatchupRequestID
		}) {
			c.inherited.attempt.truncated = true
			m.count(c, CountBufferOverflow, "")
			return
		}
		m.overflow(c)
		return
	}
	c.arrivals++
	e.arrived = c.arrivals
	c.push(e)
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
// native.ReadOrigin reads from the frame alone; the permanent refusal it takes its place with, a
// family copy the host must not see, a body that is no envelope of a format the library reads, or
// an envelope whose source native.PublisherSourceAllowed refuses on the frame's
// Envoy-Origin-Subject, which fan-out or the role service wrote, never on the envelope's topic,
// which its publisher wrote; or, for an envelope whose format is above that, the copy that waits
// for a newer reader.
func (m *Machine) decodeCopy(f *native.Frame, data []byte) (*Copy, *deadLetter, *NewerFormatCopy) {
	cp := f.Item.Copy
	origin, err := native.ReadOrigin(f.Subject, cp.OriginSubject, cp.OriginProject, m.session)
	if err != nil {
		return nil, originRefusal(err), nil
	}
	env, err := listenerwire.DecodeEnvelope(data)
	if newer := (*listenerwire.UnsupportedEnvelopeFormatError)(nil); errors.As(err, &newer) {
		return nil, nil, &NewerFormatCopy{
			Session:           m.session,
			MailboxSubject:    f.Subject,
			MailboxSeq:        f.Sequence,
			MailboxStreamID:   f.MailboxStreamID,
			PublicationDigest: cp.PublicationDigest,
			Origin:            origin,
			Format:            listenerwire.EnvelopeFormat(newer.Format),
		}
	}
	if err != nil {
		return nil, envelopeRefusal(err), nil
	}
	if !native.PublisherSourceAllowed(env.Source, cp.OriginSubject) {
		return nil, forgedSourceRefusal(env.Source), nil
	}
	return &Copy{
		MailboxSubject:    f.Subject,
		MailboxSeq:        f.Sequence,
		PublicationDigest: cp.PublicationDigest,
		Origin:            origin,
		Envelope:          env,
	}, nil, nil
}

// newerFormatKey names one stored copy: its mailbox_stream_id, mailbox and sequence.
type newerFormatKey struct {
	stream, subject string
	seq             uint64
}

// newerFormat counts copy cp, which waits for a newer reader, and tells the host so, once in the
// machine's life for each stored copy: the host learns of the wait once, and a new session, whose
// reader may still be too old, tells it again.
func (m *Machine) newerFormat(c *contextState, cp *NewerFormatCopy) {
	key := newerFormatKey{stream: cp.MailboxStreamID, subject: cp.MailboxSubject, seq: cp.MailboxSeq}
	if _, told := m.newerFormats[key]; told {
		return
	}
	if m.newerFormats == nil {
		m.newerFormats = map[newerFormatKey]struct{}{}
	}
	m.newerFormats[key] = struct{}{}
	m.count(c, CountNewerFormat, strconv.FormatFloat(float64(cp.Format), 'g', -1, 64))
	m.emit(WaitsForNewerReader{Context: c.id, Copy: *cp})
}

// overflow discards the buffer's volatile copies, the frame that would pass its bound among them,
// and reads again from the context's position: the stored mailbox still holds every copy.
func (m *Machine) overflow(c *contextState) {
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
	m.endInherited(c)
	m.startRead(c)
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
		if c.inheritedFrame(&e.frame) {
			// A predecessor's mailbox is accepted only for what the answer says the read covered.
			if c.inherited.attempt.result == nil {
				i++
				continue
			}
			if m.chainInherited(c, e) {
				i++
				continue
			}
			if c.inherited.attempt == nil {
				// The break ended the attempt, and its frames with it.
				return
			}
			c.remove(i)
			continue
		}
		switch {
		case e.replay:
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
		c.remove(i)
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

// refusalLink is a refusal marker at sequence at, 0 for none, whose Nats-Last-Sequence is last.
// The marker is no link of its mailbox's Envoy-Mailbox-Predecessor chain, so fan-out may delete it
// while the next frame is not yet stored: NATS names it in a republished frame's
// Nats-Last-Sequence only while it stands, and last once it is deleted.
type refusalLink struct {
	at, last uint64
}

// refusalLinkOf is frame f's refusal link where f is a refusal marker, and none otherwise.
func refusalLinkOf(f *native.Frame) refusalLink {
	if f.Item.Marker != native.MarkerRefusal {
		return refusalLink{}
	}
	return refusalLink{at: f.Sequence, last: f.LastSequence}
}

// follows says whether a republished frame whose Nats-Last-Sequence is last comes next after the
// frame at head: last is head, or, where r is a refusal marker at head, r's own Nats-Last-Sequence.
func follows(last, head uint64, r refusalLink) bool {
	return last == head || (r.at != 0 && r.at == head && last == r.last)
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
			c.remove(i)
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
		c.formatWaiting = false
		// The read in progress counts in the replaced stream's sequences, so it ends here; its
		// accepted frames were of that stream, and the loop above settled them. So does a dead
		// letter's refused copy: the restarted view meets it again under the new identity.
		m.endInherited(c)
		c.inherited.progress = nil
		c.inherited.from = ""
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
			c.remove(i)
			continue
		}
		i++
	}
	c.gapQueued = false
}
