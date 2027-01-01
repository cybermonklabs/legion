package sessionmailruns

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	keptFor  = 72 * time.Hour
	farAbove = 1_000_000
)

type message struct {
	name, kind, project, topic string
	id                         string
	at                         time.Time
	hostTakes, readyAfter      time.Duration
	bad                        string
	elsewhere                  bool
}

type stored struct {
	message     *message
	seq, before uint64
	rights      string
	logID       string
	logSeq      uint64
	listSeq     uint64
	at          time.Time
	gap         bool
	missing     bool
	noted       bool
	passed      bool
	// unheard says that the last receipt which passed this copy went out before the library could know of it.
	unheard    bool
	judgedFrom time.Time
}

type mailbox struct {
	id     string
	copies []stored
	last   uint64
}

type logStore struct {
	id   string
	last uint64
	kept []kept
}

type kept struct {
	seq     uint64
	message *message
}

type list struct {
	native.SessionListBase
	id        string
	topics    []string
	rights    string
	others    bool
	takenOff  map[string]string
	leavesOut map[string][]string
}

type record struct {
	mailboxID, logID string
	place            native.SessionPlace
	handled          *native.SessionHandled
	gaps             []native.SessionMailPageGap
	refused          []uint64
	asksReplaces     bool
}

type stores struct {
	world       *Runs
	session     string
	log         logStore
	box         mailbox
	record      record
	list        *list
	ownEnd      bool
	highestList uint64
	placeStays  time.Time
	wantsWhole  bool
	fanOutList  uint64
	fanOutAt    time.Time
	view        uint64
	ids         map[string]int
	losses      map[string]time.Time
	refusedOnce map[string]bool
	moments     map[string]stores
	laterUntil  time.Time
	// removalsStay is how long a list names each removal again, also one that the library has confirmed.
	removalsStay time.Time
	laterWait    time.Duration
	unnoticed    bool
	saysMore     time.Time
	knownAgain   time.Time
	looksAt      int
	namesNone    time.Time
	// pageWaits is the wait that the next page names, whatever it has.
	pageWaits time.Duration
	// pageStays is how long a page that answers a read after a number names that number again.
	pageStays time.Time
	// differ is until when a second server stays with boxBefore, the mailbox before the present one.
	differ    time.Time
	boxBefore string
	movedIn   []string
	lacked    map[string]uint64
	deferred  map[string]time.Time
	kept      time.Duration
	first     native.SessionPlace
}

func newStores(world *Runs, session string) *stores {
	s := &stores{world: world, session: session, kept: keptFor, ids: map[string]int{}, losses: map[string]time.Time{}, refusedOnce: map[string]bool{}, moments: map[string]stores{}, lacked: map[string]uint64{}, deferred: map[string]time.Time{}}
	s.log = logStore{id: s.newID("l"), last: world.World.FirstLog}
	s.box = mailbox{id: s.newID("m"), last: world.World.FirstNumber}
	s.record = record{mailboxID: s.box.id, logID: s.log.id, place: native.SessionPlace{Seq: world.World.FirstNumber, LogID: s.log.id, LogSeq: world.World.FirstLog}}
	s.first = s.record.place
	s.highestList = world.World.FirstLog
	return s
}

func (s *stores) newID(kind string) string {
	s.ids[kind]++
	return fmt.Sprintf("%s.%d", kind, s.ids[kind])
}

// newHexID names a gap or a write as the service does, in 32 hexadecimal digits.
func (s *stores) newHexID(kind string) string {
	s.ids[kind]++
	return fmt.Sprintf("%032x", s.ids[kind])
}

func (s *stores) next() uint64 {
	s.log.last++
	return s.log.last
}

func (s *stores) sees(rights, project string) bool {
	return project == "" || slices.Contains(s.world.World.Rights[rights], project)
}

func (s *stores) publish(m *message) *stored {
	seq := s.next()
	s.log.kept = append(s.log.kept, kept{seq, m})
	if m.topic != "" && (s.list == nil || !slices.Contains(s.list.topics, m.topic) || !s.sees(s.list.rights, m.project)) {
		return nil
	}
	return s.copyInto(m, seq)
}

func (s *stores) copyInto(m *message, logSeq uint64) *stored {
	c := stored{message: m, before: s.box.last, seq: s.box.last + 1, logID: s.log.id, logSeq: logSeq, listSeq: s.fanOutList, at: time.Now(), rights: "full"}
	if s.list != nil {
		c.rights = s.list.rights
	}
	if m.kind == kindGap {
		c.gap = true
	}
	s.box.last = c.seq
	s.box.copies = append(s.box.copies, c)
	return &s.box.copies[len(s.box.copies)-1]
}

func (s *stores) copyOf(seq uint64) *stored {
	i, ok := slices.BinarySearchFunc(s.box.copies, seq, func(c stored, seq uint64) int { return cmp.Compare(c.seq, seq) })
	if !ok {
		return nil
	}
	return &s.box.copies[i]
}

func (s *stores) stands(c *stored) bool { return time.Since(c.at) < s.kept && !c.missing }

func (s *stores) place(seq uint64) native.SessionPlace {
	if seq == s.record.place.Seq {
		return s.record.place
	}
	at := s.record.place
	if at.Seq < s.first.Seq {
		at = s.first
	}
	at.Seq = seq
	for i := range s.box.copies {
		if c := &s.box.copies[i]; c.seq <= seq && !c.gap {
			at.LogID, at.LogSeq = c.logID, c.logSeq
		}
	}
	return at
}

func (s *stores) noteGap(since time.Time, lastLost uint64, open bool) {
	ms := uint64(since.UnixMilli())
	for slices.ContainsFunc(s.record.gaps, func(g native.SessionMailPageGap) bool {
		return g.Since == ms && g.LastLost == lastLost && g.MailboxID == s.box.id
	}) {
		ms++
	}
	s.addGap(native.SessionMailGapKindLost, ms, lastLost, open)
}

func (s *stores) addGap(kind string, ms, lastLost uint64, open bool) {
	s.record.gaps = append(s.record.gaps, native.SessionMailPageGap{
		GapID: s.newHexID("gap"), Kind: kind, Session: s.session, MailboxID: s.box.id, LastLost: lastLost, Since: ms, OpenStart: open,
	})
}

func (s *stores) noteLosses() {
	if s.record.mailboxID != s.box.id {
		s.noteGap(s.losses["mailboxes"], 0, false)
		s.record.mailboxID, s.record.refused = s.box.id, nil
		place := native.SessionPlace{LogID: s.log.id}
		for i := range s.box.copies {
			if c := &s.box.copies[i]; !c.gap && c.logID == s.record.place.LogID && c.logSeq <= s.record.place.LogSeq {
				place = native.SessionPlace{Seq: c.seq, LogID: c.logID, LogSeq: c.logSeq}
			}
		}
		if place.Seq == 0 && s.record.place.Seq == s.world.World.FirstNumber {
			place = s.record.place
		}
		for i := range s.box.copies {
			if c := &s.box.copies[i]; c.seq <= place.Seq {
				c.passed = true
			}
		}
		s.record.place = place
	}
	if s.record.logID != s.log.id {
		s.noteGap(s.losses["log"], 0, false)
		s.record.logID = s.log.id
	}
}

func (s *stores) take(rights string, topics []string, start bool) {
	l := &list{SessionListBase: native.SessionListBase{LogID: s.log.id, ListSeq: s.next(), Write: s.newHexID("write")}, topics: topics, rights: rights, takenOff: map[string]string{}, leavesOut: map[string][]string{}}
	if s.list != nil {
		l.id, l.takenOff = s.list.id, maps.Clone(s.list.takenOff)
	}
	if start || l.id == "" {
		l.id = s.newID("s")
	}
	for _, topic := range topics {
		delete(l.takenOff, topic)
		if out := s.world.how(topic).LeavesOut; len(out) > 0 {
			l.leavesOut[topic] = out
		}
	}
	s.list, s.ownEnd, s.wantsWhole = l, false, false
	for _, project := range s.world.World.Rights["full"] {
		if !s.sees(rights, project) {
			s.lacked[project] = l.ListSeq
		}
	}
	s.highestList = max(s.highestList, l.ListSeq)
	s.fanOutAt = time.Now().Add(s.world.World.ListReadAfter.d())
}

func (s *stores) fansOut() {
	if s.list != nil && !time.Now().Before(s.fanOutAt) {
		s.fanOutList = s.list.ListSeq
	}
}

func (s stores) snapshot() stores {
	s.log.kept = slices.Clone(s.log.kept)
	s.box.copies = slices.Clone(s.box.copies)
	s.record.gaps, s.record.refused = slices.Clone(s.record.gaps), slices.Clone(s.record.refused)
	s.lacked, s.deferred = maps.Clone(s.lacked), maps.Clone(s.deferred)
	s.moments = nil
	return s
}

func (s *stores) restore(store, moment string, fresh, unnoticed bool) {
	then := s.moments[moment].snapshot()
	s.losses[store] = time.Now()
	switch store {
	case "mailboxes":
		if fresh || then.box.id == s.box.id {
			then.box.id = s.newID("m")
		}
		s.boxBefore = s.box.id
		s.box, s.view = then.box, 0
	case "log":
		if fresh {
			then.log.id = s.newID("l")
		}
		s.log = then.log
		if s.list != nil && s.list.LogID != s.log.id {
			l := *s.list
			l.LogID, l.ListSeq = s.log.id, s.next()
			s.list = &l
			s.highestList, s.fanOutList = l.ListSeq, l.ListSeq
		}
	case "records":
		s.record = then.record
		s.record.asksReplaces = true
		s.noteGap(time.Now().Add(-keptFor), 0, true)
	case "lists":
		s.unnoticed = unnoticed
		s.list, s.ownEnd, s.lacked, s.deferred = then.list, then.ownEnd, map[string]uint64{}, map[string]time.Time{}
		maps.Copy(s.lacked, then.lacked)
		maps.Copy(s.deferred, then.deferred)
		if s.list != nil && s.list.LogID != s.log.id {
			l := *s.list
			l.LogID, l.ListSeq = s.log.id, s.next()
			s.list, s.highestList = &l, l.ListSeq
		}
		if s.list != nil {
			s.fanOutList = s.list.ListSeq
		}
	default:
		panic("no such store: " + store)
	}
}

func (s *stores) copyAgain(n int) []*stored {
	var out []*stored
	for _, k := range s.log.kept[max(0, len(s.log.kept)-n):] {
		out = append(out, s.copyInto(k.message, k.seq))
	}
	return out
}

func (s *stores) newestSeen() uint64 {
	if s.view != 0 {
		return min(s.view, s.box.last)
	}
	return s.box.last
}
