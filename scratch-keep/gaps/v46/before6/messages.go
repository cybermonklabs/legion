package nativeclient

import (
	"cmp"
	"maps"
	"math"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type messageState int

const (
	messageHeardOf messageState = iota
	messageWaits
	messageIsWithHost
	messageIsRefusing
	messageIsRefused
	messageIsHandled
)

func (s messageState) hasEnded() bool { return s == messageIsRefused || s == messageIsHandled }

type messageCopy struct {
	spot
	store     string
	heardWith uint64
	isPassed  bool
	isShown   bool
}

type message struct {
	state  messageState
	isHad  bool
	copies []messageCopy
}

const ownPlaces = 256

type messages struct {
	store   string
	log     string
	known   map[string]*message
	places  []spot
	handled *native.SessionHandled
	hostHad uint64
}

func newMessages() *messages { return &messages{known: map[string]*message{}} }

func bySeq(have spot, seq uint64) int { return cmp.Compare(have.Seq, seq) }

func (m *messages) enters(store string) { m.store, m.places, m.hostHad = store, nil, 0 }

func (m *messages) isNew(id string) bool {
	k := m.known[id]
	return k == nil || k.state == messageHeardOf
}

func (m *messages) becomes(id string, state messageState) { m.known[id].state = state }

func (m *messages) isTold(id, store string, at spot, read uint64) *messageCopy {
	k := m.known[id]
	if k == nil {
		k = &message{}
		m.known[id] = k
	}
	if i, found := slices.BinarySearchFunc(m.places, at.Seq, bySeq); found && store == m.store {
		m.places = slices.Delete(m.places, i, i+1)
	}
	heard := messageCopy{spot: at, store: store, heardWith: read}
	if i := slices.IndexFunc(k.copies, func(c messageCopy) bool { return c.store == store && c.Seq == at.Seq }); i >= 0 {
		heard.isShown = k.copies[i].isShown
		k.copies[i] = heard
		return &k.copies[i]
	}
	k.copies = append(k.copies, heard)
	return &k.copies[len(k.copies)-1]
}

func (m *messages) shows(id string, at spot, read uint64) {
	m.isTold(id, m.store, at, read).isShown = true
}

func (m *messages) isHad(id string) { m.known[id].isHad = true }

func (m *messages) atHost() uint64 {
	highest := m.hostHad
	for _, k := range m.known {
		highest = max(highest, m.atHostAs(k))
	}
	return highest
}

func (m *messages) atHostAs(k *message) (highest uint64) {
	for _, c := range k.copies {
		if k.isHad && c.store == m.store && c.isShown {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

func (m *messages) passes(through, read uint64) {
	for _, k := range m.known {
		if k.state != messageHeardOf {
			continue
		}
		for i, c := range k.copies {
			k.copies[i].isPassed = c.isPassed || c.store == m.store && c.Seq <= through && c.heardWith < read
		}
	}
}

func (m *messages) numberOf(id string) uint64 { return m.known[id].numberIn(m.store) }

func (k *message) numberIn(store string) (lowest uint64) {
	for _, c := range k.copies {
		if c.store == store && !c.isPassed && (lowest == 0 || c.Seq < lowest) {
			lowest = c.Seq
		}
	}
	return lowest
}

func (m *messages) hold() (lowest uint64) {
	for _, k := range m.known {
		if k.state.hasEnded() {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && (lowest == 0 || seq < lowest) {
			lowest = seq
		}
	}
	return lowest
}

func (m *messages) ownEnd() uint64 {
	if hold := m.hold(); hold != 0 {
		return hold
	}
	return math.MaxUint64
}

func (m *messages) isOwedARead(number uint64) bool {
	for _, k := range m.known {
		if k.state != messageHeardOf {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && seq <= number {
			return true
		}
	}
	return false
}

func (m *messages) takesPlace(at spot) {
	if i, found := slices.BinarySearchFunc(m.places, at.Seq, bySeq); !found {
		m.places = slices.Insert(m.places, i, at)
	}
}

func (m *messages) placeWithin(number spot) spot {
	if hold := m.hold(); hold != 0 && hold <= number.Seq {
		return m.placeBelow(hold)
	}
	return number
}

func (m *messages) placeBelow(seq uint64) (at spot) {
	if i, _ := slices.BinarySearchFunc(m.places, seq, bySeq); i > 0 {
		at = m.places[i-1]
	}
	for _, k := range m.known {
		if !k.state.hasEnded() {
			continue
		}
		for _, c := range k.copies {
			if c.store == m.store && at.Seq < c.Seq && c.Seq < seq {
				at = c.spot
			}
		}
	}
	return at
}

func (m *messages) hasPlace(at spot) bool {
	if slices.Contains(m.places, at) {
		return true
	}
	for _, k := range m.known {
		if k.state.hasEnded() && slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store == m.store && c.spot == at }) {
			return true
		}
	}
	return false
}

func (m *messages) isHandled(id string) {
	k := m.known[id]
	k.state = messageIsHandled
	for _, c := range k.copies {
		if h := m.handled; h == nil || h.LogID == c.LogID && c.LogSeq > h.LogSeq || h.LogID != c.LogID && c.LogID == m.log {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: id}
		}
	}
}

func (m *messages) forgets(answered uint64) {
	maps.DeleteFunc(m.known, func(_ string, k *message) bool {
		if k.state != messageHeardOf && k.state != messageIsHandled ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		if k.state == messageIsHandled {
			for _, c := range k.copies {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}
