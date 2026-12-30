package nativeclient

import (
	"errors"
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
	*messages
	session string

	otherStore bool
	reading    reading
	number     spot
	shown      uint64
	answered   spot
	stands     spot
	reach      uint64
	more       bool
	until      time.Time
	pastGaps   bool
	sentMost   uint64
}

func newMailbox(session string) *mailbox {
	return &mailbox{messages: newMessages(), session: session}
}

func (m *mailbox) connected() { if broken == "mailbox34-44" { m.connected__70(); return };
	m.reach = max(m.reach, m.number.Seq)
	m.reading, m.number = noReading, spot{}
}

func (m *mailbox) moved(store string) bool { if broken == "rev-16" { return m.moved__59(store) }; if broken == "v35-3" { return m.moved__78(store) }; if broken == "mailbox34-50" { return m.moved__79(store) };
	if store == m.store {
		return false
	}
	m.enters(store)
	m.otherStore = false
	m.connected()
	m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, 0, 0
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

func (m *mailbox) arrives(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate { if broken == "rec-21" { return m.arrives__19(c, first, free, read, isHeld) }; if broken == "rec-22" { return m.arrives__20(c, first, free, read, isHeld) }; if broken == "rec-23" { return m.arrives__21(c, first, free, read, isHeld) }; if broken == "rec-40" { return m.arrives__35(c, first, free, read, isHeld) }; if broken == "rec-42" { return m.arrives__37(c, first, free, read, isHeld) }; if broken == "rec-45" { return m.arrives__40(c, first, free, read, isHeld) }; if broken == "rev-5" { return m.arrives__55(c, first, free, read, isHeld) }; if broken == "rev-6" { return m.arrives__56(c, first, free, read, isHeld) }; if broken == "mailbox34-53" { return m.arrives__71(c, first, free, read, isHeld) }; if broken == "mailbox34-54" { return m.arrives__72(c, first, free, read, isHeld) }; if broken == "mailbox34-55" { return m.arrives__73(c, first, free, read, isHeld) }; if broken == "mailbox34-57" { return m.arrives__74(c, first, free, read, isHeld) }; if broken == "mailbox34-62" { return m.arrives__77(c, first, free, read, isHeld) };
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) page(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) { if broken == "rate-1" { return m.page__67(p, after, until, read, isHeld) }; if broken == "mailbox34-8" { return m.page__68(p, after, until, read, isHeld) }; if broken == "mailbox34-41" { return m.page__69(p, after, until, read, isHeld) }; if broken == "mailbox34-6" { return m.page__113(p, after, until, read, isHeld) }; if broken == "mailbox34-7" { return m.page__114(p, after, until, read, isHeld) }; if broken == "mailbox34-9" { return m.page__115(p, after, until, read, isHeld) }; if broken == "mailbox34-10" { return m.page__116(p, after, until, read, isHeld) }; if broken == "mailbox34-11" { return m.page__117(p, after, until, read, isHeld) }; if broken == "mailbox34-12" { return m.page__118(p, after, until, read, isHeld) }; if broken == "mailbox34-13" { return m.page__119(p, after, until, read, isHeld) }; if broken == "mailbox34-14" { return m.page__120(p, after, until, read, isHeld) }; if broken == "mailbox34-15" { return m.page__121(p, after, until, read, isHeld) }; if broken == "mailbox34-16" { return m.page__122(p, after, until, read, isHeld) }; if broken == "mailbox34-17" { return m.page__123(p, after, until, read, isHeld) }; if broken == "mailbox34-18" { return m.page__124(p, after, until, read, isHeld) }; if broken == "v39-29" { return m.page__175(p, after, until, read, isHeld) };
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) pageIsDropped(p native.SessionMailPage, after *uint64, read uint64) { if broken == "rec-25" { m.pageIsDropped__22(p, after, read); return }; if broken == "v39-7" { m.pageIsDropped__88(p, after, read); return }; if broken == "v39-8" { m.pageIsDropped__89(p, after, read); return }; if broken == "v39-9" { m.pageIsDropped__90(p, after, read); return }; if broken == "v39-34" { m.pageIsDropped__98(p, after, read); return };
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && after == nil && isPresent {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if isPresent {
			m.hears(c.Seq)
		}
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) standsBelow(p native.SessionMailPage) { if broken == "v39-1" { m.standsBelow__168(p); return }; if broken == "v39-2" { m.standsBelow__169(p); return }; if broken == "v39-5" { m.standsBelow__171(p); return };
	low := p.Through[m.session].Seq + 1
	if i := slices.IndexFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }); i >= 0 {
		low = min(low, p.Copies[i].Seq)
	}
	if m.shown == 0 || low < m.shown {
		m.shown = low
	}
	own := m.placeBelow(low)
	if low <= m.answered.Seq {
		m.answered = own
	}
	if low <= m.stands.Seq {
		m.stands = own
	}
}

func (m *mailbox) place() (at spot, moves bool) {
	at = m.placeWithin(m.number)
	return at, at.Seq > m.stands.Seq
}

func (m *mailbox) isWithin(at spot) bool {
	return m.reading != noReading && at.Seq <= m.number.Seq && (at == m.number || m.hasPlace(at))
}

func (m *mailbox) confirmed(at spot) { if broken == "rev-7" { m.confirmed__57(at); return }; if broken == "mailbox34-38" { m.confirmed__130(at); return }; if broken == "mailbox34-39" { m.confirmed__131(at); return }; if broken == "v38-27" { m.confirmed__166(at); return };
	m.stands = at
	if own, _ := m.place(); own.Seq < at.Seq {
		at = own
	}
	m.answered = at
}

func (m *mailbox) arrives__19(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.number.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__20(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__21(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) pageIsDropped__22(p native.SessionMailPage, after *uint64, read uint64) {
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && after == nil && isPresent {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if isPresent {
			m.hears(c.Seq)
		}
		_ = read
		continue
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) arrives__35(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			_ = read
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__37(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__40(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.shows(c.id, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__55(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__56(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) confirmed__57(at spot) {
	m.stands = at
	if own, _ := m.place(); own.Seq < at.Seq {
		at = own
	}
	if at.Seq > m.answered.Seq {
		m.answered = at
	}
}

func (m *mailbox) moved__59(store string) bool {
	if store == m.store {
		return false
	}
	m.enters(store)
	m.otherStore = false
	m.connected()
	m.answered, m.stands, m.reach, m.sentMost = spot{}, spot{}, m.hold(), 0
	m.more, m.until = false, time.Time{}
	return true
}

func (m *mailbox) page__67(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__68(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	{
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__69(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) connected__70() {
	m.reach = max(m.reach, m.number.Seq)
	m.reading, m.number = noReading, spot{}
	m.forgets(^uint64(0), func(string) bool { return false })
}

func (m *mailbox) arrives__71(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if false {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__72(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if k := m.known[c.id]; !c.isGap && c.Seq > m.answered.Seq && k != nil && k.end != endNone {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__73(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if k := m.known[c.id]; !c.isGap && c.Seq > m.answered.Seq && (k == nil || k.end == endNone) {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__74(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, c.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.Seq > m.number.Seq && !m.isNew(c.id, isHeld) {
		m.number = c.spot
	}
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) arrives__77(c liveCopy, first listNumber, free bool, read uint64, isHeld func(string) bool) fate {
	if m.store == "" {
		m.enters(c.store)
	}
	if c.store != m.store {
		m.otherStore = true
		if !c.isGap && c.id != "" {
			m.isTold(c.id, m.store, c.spot, read)
		}
		return dropped
	}
	fits := m.reading == readingStands && !m.rests() && !c.isGap && c.before == m.number.Seq && c.Seq > m.number.Seq &&
		c.list.logID == first.logID && c.list.seq >= first.seq
	if fits && free {
		isNew := m.isNew(c.id, isHeld)
		m.shows(c.id, c.spot, read)
		m.number = c.spot
		if isNew {
			return nextInLine
		}
		return alreadyKnown
	}
	m.hears(c.Seq)
	if !c.isGap && c.id != "" && c.Seq > m.answered.Seq {
		m.isTold(c.id, m.store, c.spot, read)
	}
	return dropped
}

func (m *mailbox) moved__78(store string) bool {
	if store == m.store {
		return false
	}
	m.enters(store)
	m.otherStore = false
	m.connected()
	m.answered, m.stands, m.reach = spot{}, spot{}, 0
	m.more, m.until = false, time.Time{}
	return true
}

func (m *mailbox) moved__79(store string) bool {
	if store == m.store {
		return false
	}
	m.enters(store)
	m.otherStore = false
	m.connected()
	m.stands, m.reach, m.sentMost = spot{}, 0, 0
	m.more, m.until = false, time.Time{}
	return true
}

func (m *mailbox) pageIsDropped__88(p native.SessionMailPage, after *uint64, read uint64) {
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && after == nil && isPresent && false {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if isPresent {
			m.hears(c.Seq)
		}
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) pageIsDropped__89(p native.SessionMailPage, after *uint64, read uint64) {
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && isPresent {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if isPresent {
			m.hears(c.Seq)
		}
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) pageIsDropped__90(p native.SessionMailPage, after *uint64, read uint64) {
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && after == nil {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if isPresent {
			m.hears(c.Seq)
		}
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) pageIsDropped__98(p native.SessionMailPage, after *uint64, read uint64) {
	isPresent := p.MailboxID == m.store
	if _, named := p.Through[m.session]; named && after == nil && isPresent {
		m.standsBelow(p)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		m.isTold(c.MessageID, p.MailboxID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
}

func (m *mailbox) page__113(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			true
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__114(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			after == nil && through.Seq > 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__115(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			len(p.GivenAgain) > 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__116(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			len(p.Copies) > 0
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__117(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__118(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__119(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			false
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__120(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && m.pastGaps || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__121(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq >= *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__122(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = len(p.Gaps) < 32 && (after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }))
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__123(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && through.Seq > *after || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) page__124(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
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
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = m.pastGaps || after != nil && through.Seq > *after || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}

func (m *mailbox) confirmed__130(at spot) {
	m.stands = at
	m.answered = at
}

func (m *mailbox) confirmed__131(at spot) {
	m.stands = at
	if own, _ := m.place(); own.Seq < at.Seq && at.Seq <= m.number.Seq {
		at = own
	}
	m.answered = at
}

func (m *mailbox) confirmed__166(at spot) {
	m.stands = at
	if own, _ := m.place(); own.Seq < at.Seq && own.Seq != 0 {
		at = own
	}
	m.answered = at
}

func (m *mailbox) standsBelow__168(p native.SessionMailPage) {
	low := p.Through[m.session].Seq + 1
	if i := slices.IndexFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }); i >= 0 {
		low = min(low, p.Copies[i].Seq)
	}
	if m.shown == 0 || low < m.shown {
		m.shown = low
	}
	own := m.placeBelow(low)
	if low <= m.stands.Seq {
		m.stands = own
	}
}

func (m *mailbox) standsBelow__169(p native.SessionMailPage) {
	low := p.Through[m.session].Seq + 1
	if i := slices.IndexFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }); i >= 0 {
		low = min(low, p.Copies[i].Seq)
	}
	if m.shown == 0 || low < m.shown {
		m.shown = low
	}
	own := m.placeBelow(low)
	if low <= m.answered.Seq {
		m.answered = own
	}
}

func (m *mailbox) standsBelow__171(p native.SessionMailPage) {
	low := m.answered.Seq + m.stands.Seq + m.sentMost + 1
	if i := slices.IndexFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session }); i >= 0 {
		low = min(low, p.Copies[i].Seq)
	}
	if m.shown == 0 || low < m.shown {
		m.shown = low
	}
	own := m.placeBelow(low)
	if low <= m.answered.Seq {
		m.answered = own
	}
	if low <= m.stands.Seq {
		m.stands = own
	}
}

func (m *mailbox) page__175(p native.SessionMailPage, after *uint64, until time.Time, read uint64, isHeld func(string) bool) (fresh []native.SessionMailCopy, err error) {
	through, named := p.Through[m.session]
	switch {
	case !named && !p.More && p.RetryAfterMs == 0:
		return nil, errNoMailbox
	case after != nil && p.MailboxID != m.store:
		return nil, errOtherStore
	case p.More && after != nil && through.Seq <= *after:
		return nil, errNoProgress
	}
	m.moved(p.MailboxID)
	m.log = p.LogID
	if named && after == nil {
		m.reading, m.number = readingStands, through
		m.standsBelow(p)
	}
	if through.Seq > m.number.Seq {
		m.number = through
	}
	if named {
		m.passes(through.Seq, read, isHeld)
		m.pastGaps = after != nil && (m.pastGaps || through.Seq > *after) || !p.More && p.RetryAfterMs == 0 ||
			slices.ContainsFunc(p.Copies, func(c native.SessionMailCopy) bool { return c.Session == m.session })
	}
	if through.Seq != 0 {
		m.takesPlace(through)
	}
	for _, c := range p.Copies {
		if c.Session != m.session {
			continue
		}
		if m.isNew(c.MessageID, isHeld) && !slices.ContainsFunc(fresh, func(f native.SessionMailCopy) bool { return f.MessageID == c.MessageID }) {
			fresh = append(fresh, c)
		}
		m.shows(c.MessageID, spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, read)
	}
	m.more, m.until, m.otherStore = p.More, until, false
	if m.reach <= m.number.Seq || !m.rests() {
		m.reach = 0
	}
	return fresh, nil
}
