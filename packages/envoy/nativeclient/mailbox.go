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

const ownPlaces = 256

type listNumber struct {
	logID string
	seq   uint64
}

type storeID struct{ store, id string }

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
	own        []spot
	heard      map[storeID]uint64
	shown      uint64
	done       map[string]uint64
	handled    *native.SessionHandled
	answered   spot
	stands     spot
	reach      uint64
	more       bool
	until      time.Time
	pastGaps   bool
	sentMost   uint64
}

func newMailbox(session string) *mailbox {
	return &mailbox{session: session, done: map[string]uint64{}, heard: map[storeID]uint64{}}
}

func (m *mailbox) connected() {
	m.reach = max(m.reach, m.number.Seq)
	m.reading, m.number = noReading, spot{}
}

func (m *mailbox) moved(store string) bool {
	if store == m.store {
		return false
	}
	for _, c := range m.copies {
		if c.id != "" {
			m.notes(m.store, c.id, c.Seq)
		}
	}
	for id, d := range m.done {
		m.notes(m.store, id, d)
		m.done[id] = 0
	}
	m.store, m.otherStore = store, false
	m.connected()
	m.copies, m.own, m.answered, m.stands, m.reach, m.sentMost = nil, nil, spot{}, spot{}, 0, 0
	m.more, m.until = false, time.Time{}
	return true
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

func (m *mailbox) isFinished(c seenCopy) bool { return c.id == "" || m.isDone(c.id) }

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
	known := m.isDone(c.id) || open(c.id)
	if known && c.Seq > m.answered.Seq {
		m.takes(c.seenCopy)
	}
	switch {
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
		if !known && c.id != "" {
			m.hasNumber(c.store, c.id, c.Seq)
		}
	}
	return dropped
}

func (m *mailbox) takes(c seenCopy) {
	if d, done := m.done[c.id]; done {
		m.done[c.id] = max(d, c.Seq, m.heard[storeID{m.store, c.id}])
	}
	at, found := slices.BinarySearchFunc(m.copies, c.Seq, func(have seenCopy, seq uint64) int { return cmp.Compare(have.Seq, seq) })
	switch {
	case !found:
		m.copies = slices.Insert(m.copies, at, c)
	case m.copies[at].id == "":
		m.copies[at] = c
	}
}

func (m *mailbox) page(p native.SessionMailPage, after *uint64, until time.Time, open func(id string) bool) (fresh []native.SessionMailCopy, err error) {
	through, named := p.Through[m.session]
	switch {
	case !named && !p.More && p.RetryAfterMs == 0:
		return nil, errNoMailbox
	case after != nil && p.MailboxID != m.store:
		return nil, errOtherStore
	case p.More && (after == nil && !named || after != nil && through.Seq <= *after):
		return nil, errNoProgress
	}
	m.moved(p.MailboxID)
	m.log = p.LogID
	if named && after == nil {
		m.reading, m.number = readingStands, through
		m.copies = slices.DeleteFunc(m.copies, func(c seenCopy) bool { return !open(c.id) && !m.isFinished(c) })
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		known := m.isDone(c.MessageID) || open(c.MessageID) ||
			slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID })
		m.takes(seenCopy{spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, c.MessageID})
		if !known {
			fresh = append(fresh, c)
		}
	}
	if through.Seq != 0 {
		m.takes(seenCopy{spot: through})
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) pageIsDropped(p native.SessionMailPage, after *uint64) {
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		m.hasNumber(p.MailboxID, c.MessageID, c.Seq)
		if p.MailboxID == m.store {
			m.hears(c.Seq)
		}
	}
	if _, named := p.Through[m.session]; named && after == nil && p.MailboxID == m.store {
		m.standsBelow(p)
	}
}

func (m *mailbox) hasNumber(store, id string, seq uint64) {
	if d, done := m.done[id]; done && store == m.store {
		m.done[id] = max(d, seq)
		return
	}
	m.notes(store, id, seq)
}

func (m *mailbox) notes(store, id string, seq uint64) {
	h := storeID{store, id}
	m.heard[h] = max(m.heard[h], seq)
}

func (m *mailbox) standsBelow(p native.SessionMailPage) {
	low := p.Through[m.session].Seq + 1
	if i := slices.IndexFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }); i >= 0 {
		low = min(low, p.Copies[i].Seq)
	}
	if m.shown == 0 || low < m.shown {
		m.shown = low
	}
	own := m.ownBelow(low)
	if low <= m.answered.Seq {
		m.answered = own
	}
	if low <= m.stands.Seq {
		m.stands = own
	}
}

func (m *mailbox) finished(id string, byHost bool) {
	d := max(m.done[id], m.heard[storeID{m.store, id}])
	for _, c := range m.copies {
		if c.id != id {
			continue
		}
		d = max(d, c.Seq)
		if byHost {
			m.names(c)
		}
	}
	m.done[id] = d
}

func (m *mailbox) names(c seenCopy) {
	if m.isNewer(c) {
		m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: c.id}
	}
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
	for _, c := range m.copies {
		if c.Seq > m.number.Seq {
			break
		}
		if !m.isFinished(c) {
			if own := m.ownBelow(c.Seq); own.Seq > at.Seq {
				at = own
			}
			return at, at.Seq > m.stands.Seq
		}
		at = c.spot
	}
	return m.number, m.number.Seq > m.stands.Seq
}

func bySeq(have spot, seq uint64) int { return cmp.Compare(have.Seq, seq) }

func (m *mailbox) ownBelow(seq uint64) spot {
	if i, _ := slices.BinarySearchFunc(m.own, seq, bySeq); i > 0 {
		return m.own[i-1]
	}
	return spot{}
}

func (m *mailbox) numberOf(id string) uint64 {
	if i := slices.IndexFunc(m.copies, func(c seenCopy) bool { return c.id == id }); i >= 0 {
		return m.copies[i].Seq
	}
	return m.heard[storeID{m.store, id}]
}

func (m *mailbox) isWithin(at spot) bool {
	if m.reading == noReading || at.Seq > m.number.Seq {
		return false
	}
	return at == m.number || slices.Contains(m.own, at) || slices.ContainsFunc(m.copies, func(c seenCopy) bool { return c.spot == at })
}

func (m *mailbox) confirmed(at spot, reads bool) {
	m.stands = at
	if own, _ := m.place(); own.Seq < at.Seq {
		at = own
	}
	if at.Seq > m.answered.Seq {
		m.answered = at
	}
	m.forget(reads)
}

func (m *mailbox) forget(reads bool) {
	m.copies = slices.DeleteFunc(m.copies, func(c seenCopy) bool {
		if c.Seq > m.answered.Seq || !m.isFinished(c) {
			return false
		}
		if i, found := slices.BinarySearchFunc(m.own, c.Seq, bySeq); !found {
			m.own = slices.Insert(m.own, i, c.spot)
		}
		return true
	})
	m.own = slices.Delete(m.own, 0, max(0, len(m.own)-ownPlaces))
	maps.DeleteFunc(m.heard, func(h storeID, seq uint64) bool { return h.store == m.store && seq <= m.number.Seq })
	if reads {
		return
	}
	maps.DeleteFunc(m.done, func(_ string, d uint64) bool { return d != 0 && d <= m.answered.Seq })
}
