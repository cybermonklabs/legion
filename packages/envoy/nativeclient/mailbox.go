package nativeclient

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type spot = native.SessionPlace

type reading int

const (
	noReading reading = iota
	readingStands
	readingAgain
)

type seenCopy struct {
	spot
	id string
}

type doneCopy struct {
	byHost  bool
	highest uint64
}

type listNumber struct {
	logID string
	seq   uint64
}

type liveCopy struct {
	seenCopy
	store  string
	before uint64
	list   listNumber
	isGap  bool
}

type fate int

const (
	dropped fate = iota
	alreadyKnown
	nextInLine
)

var (
	errNoProgress = errors.New("the page says that there is more, and reaches no further than the one before it")
	errNoMailbox  = errors.New("the page does not name the session's mailbox, and names neither more nor a wait")
	errOtherStore = errors.New("the page is of another mailbox store than the number that it was asked for")
)

type mailbox struct {
	session string

	store      string
	log        string
	otherStore bool
	reading    reading
	number     spot
	copies     []seenCopy
	done       map[string]doneCopy
	handled    *native.SessionHandled
	answered   spot
	reach      uint64
	more       bool
	until      time.Time
}

func newMailbox(session string) *mailbox {
	return &mailbox{session: session, done: map[string]doneCopy{}}
}

func (m *mailbox) connected() {
	m.reach = max(m.reach, m.number.Seq)
	m.reading, m.number, m.more, m.until = noReading, spot{}, false, time.Time{}
}

func (m *mailbox) moved(store string) {
	if store == m.store {
		return
	}
	known := m.store != ""
	m.store, m.otherStore = store, false
	if !known {
		return
	}
	m.connected()
	m.copies, m.answered, m.reach = nil, spot{}, 0
	for id, d := range m.done {
		m.done[id] = doneCopy{byHost: d.byHost}
	}
}

func (m *mailbox) hears(seq uint64) {
	if seq > m.number.Seq {
		m.reach = max(m.reach, seq)
	}
}

func (m *mailbox) again() {
	if m.reading == readingStands {
		m.reading, m.reach = readingAgain, max(m.reach, m.number.Seq)
	}
}

func (m *mailbox) rests() bool { return m.more || !m.until.IsZero() }

func (m *mailbox) isDone(id string) bool {
	_, done := m.done[id]
	return done
}

func (m *mailbox) arrives(c liveCopy, first listNumber, free bool, open func(id string) bool) fate {
	if m.store == "" {
		m.store = c.store
	}
	if c.store != m.store {
		m.otherStore = true
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	switch known := m.isDone(c.id) || open(c.id); {
	case c.Seq <= m.number.Seq:
	case fits && free:
		m.takes(c.seenCopy)
		m.number = c.spot
		if known {
			return alreadyKnown
		}
		return nextInLine
	default:
		m.hears(c.Seq)
	}
	return dropped
}

func (m *mailbox) takes(c seenCopy) {
	if d, done := m.done[c.id]; done {
		d.highest = max(d.highest, c.Seq)
		m.done[c.id] = d
	}
	at, found := slices.BinarySearchFunc(m.copies, c.Seq, func(have seenCopy, seq uint64) int { return cmp.Compare(have.Seq, seq) })
	if !found {
		m.copies = slices.Insert(m.copies, at, c)
	}
}

func (m *mailbox) page(p native.SessionMailPage, after *uint64, now time.Time, open func(id string) bool) (fresh []native.SessionMailCopy, err error) {
	through, named := p.Through[m.session]
	switch {
	case !named && !p.More && p.RetryAfterMs == 0:
		return nil, errNoMailbox
	case after != nil && p.MailboxID != m.store:
		return nil, errOtherStore
	case after != nil && p.More && through.Seq <= *after:
		return nil, errNoProgress
	}
	m.moved(p.MailboxID)
	m.log = p.LogID
	if named && after == nil {
		m.reading, m.number = readingStands, through
		m.copies = slices.DeleteFunc(m.copies, func(c seenCopy) bool { return !open(c.id) })
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	for _, c := range p.Copies {
		if c.Session != m.session || m.isDone(c.MessageID) && c.Seq <= m.answered.Seq {
			continue
		}
		known := m.isDone(c.MessageID) || open(c.MessageID) ||
			slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID })
		m.takes(seenCopy{spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, c.MessageID})
		if !known {
			fresh = append(fresh, c)
		}
	}
	m.more, m.until, m.otherStore = p.More, time.Time{}, false
	if p.RetryAfterMs != 0 {
		m.until = now.Add(waitOf(p.RetryAfterMs).wait)
	}
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) finished(id string, byHost bool) {
	d := doneCopy{byHost: byHost, highest: m.done[id].highest}
	for _, c := range m.copies {
		if c.id != id {
			continue
		}
		d.highest = max(d.highest, c.Seq)
		if byHost && m.isNewer(c) {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: c.id}
		}
	}
	m.done[id] = d
}

func (m *mailbox) isNewer(c seenCopy) bool {
	switch h := m.handled; {
	case h == nil:
		return true
	case h.LogID == c.LogID:
		return c.LogSeq > h.LogSeq
	default:
		return c.LogID == m.log
	}
}

func (m *mailbox) place() (at spot, moves bool) {
	if m.reading == noReading {
		return spot{}, false
	}
	at = m.answered
	for _, c := range m.copies {
		if c.Seq > m.number.Seq {
			break
		}
		if !m.isDone(c.id) {
			return at, at.Seq > m.answered.Seq
		}
		at = c.spot
	}
	return m.number, m.number.Seq > m.answered.Seq
}

func (m *mailbox) isWithin(at spot) bool {
	if m.reading == noReading || at.Seq > m.number.Seq {
		return false
	}
	return at == m.number || slices.ContainsFunc(m.copies, func(c seenCopy) bool { return c.spot == at })
}

func (m *mailbox) confirmed(at spot, reads bool) {
	if at.Seq > m.answered.Seq {
		m.answered = at
	}
	m.forget(reads)
}

func (m *mailbox) forget(reads bool) {
	m.copies = slices.DeleteFunc(m.copies, func(c seenCopy) bool { return c.Seq <= m.answered.Seq && m.isDone(c.id) })
	if reads {
		return
	}
	maps.DeleteFunc(m.done, func(_ string, d doneCopy) bool { return d.highest != 0 && d.highest <= m.answered.Seq })
}
