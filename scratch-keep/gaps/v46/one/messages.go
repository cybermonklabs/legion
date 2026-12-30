package nativeclient

import (
	"cmp"
	"maps"
	"math"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type messageEnd int

const (
	endNone messageEnd = iota
	endRefused
	endHandled
)

type messageCopy struct {
	spot
	store     string
	heardWith uint64
	isPassed  bool
	isShown   bool
}

type message struct {
	end    messageEnd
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

func (m *messages) enters(store string) { if broken == "rec-17" { m.enters__16(store); return }; if broken == "rec-18" { m.enters__17(store); return }; if broken == "v39-19" { m.enters__93(store); return }; m.store, m.places, m.hostHad = store, nil, 0 }

func (m *messages) isNew(id string, isHeld func(string) bool) bool {
	k := m.known[id]
	return (k == nil || k.end == endNone) && !isHeld(id)
}

func (m *messages) isTold(id, store string, at spot, read uint64) *messageCopy { if broken == "rec-11" { return m.isTold__10(id, store, at, read) }; if broken == "rev-8" { return m.isTold__58(id, store, at, read) };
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
		if k.copies[i].isShown {
			heard.spot, heard.isShown = k.copies[i].spot, true
		}
		k.copies[i] = heard
		return &k.copies[i]
	}
	k.copies = append(k.copies, heard)
	return &k.copies[len(k.copies)-1]
}

func (m *messages) shows(id string, at spot, read uint64) {
	c := m.isTold(id, m.store, at, read)
	c.spot, c.isShown = at, true
}

func (m *messages) isHad(id string) { m.known[id].isHad = true }

func (m *messages) atHost() uint64 {
	highest := m.hostHad
	for _, k := range m.known {
		highest = max(highest, m.atHostAs(k))
	}
	return highest
}

func (m *messages) atHostAs(k *message) (highest uint64) { if broken == "rec-9" { return m.atHostAs__8(k) }; if broken == "rec-10" { return m.atHostAs__9(k) }; if broken == "rec-44" { return m.atHostAs__39(k) }; if broken == "rec-46" { return m.atHostAs__41(k) };
	for _, c := range k.copies {
		if k.isHad && c.store == m.store && c.isShown {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

func (m *messages) passes(through, read uint64, isHeld func(string) bool) { if broken == "rec-5" { m.passes__4(through, read, isHeld); return }; if broken == "rec-6" { m.passes__5(through, read, isHeld); return }; if broken == "rec-7" { m.passes__6(through, read, isHeld); return };
	for id, k := range m.known {
		if !m.isNew(id, isHeld) {
			continue
		}
		for i, c := range k.copies {
			k.copies[i].isPassed = c.isPassed || c.store == m.store && c.Seq <= through && c.heardWith < read
		}
	}
}

func (m *messages) numberOf(id string) uint64 { return m.known[id].numberIn(m.store) }

func (k *message) numberIn(store string) (lowest uint64) { if broken == "rec-1" { return k.numberIn__0(store) };
	for _, c := range k.copies {
		if c.store == store && !c.isPassed && (lowest == 0 || c.Seq < lowest) {
			lowest = c.Seq
		}
	}
	return lowest
}

func (m *messages) hold() (lowest uint64) { if broken == "rec-12" { return m.hold__11() };
	for _, k := range m.known {
		if k.end != endNone {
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

func (m *messages) isOwedARead(number uint64, isHeld func(string) bool) bool { if broken == "rec-8" { return m.isOwedARead__7(number, isHeld) }; if broken == "rec-41" { return m.isOwedARead__36(number, isHeld) };
	for id, k := range m.known {
		if seq := k.numberIn(m.store); seq != 0 && seq <= number && m.isNew(id, isHeld) {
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

func (m *messages) isPlace(k *message, c messageCopy) bool { if broken == "rev-2" { return m.isPlace__52(k, c) }; if broken == "rev-3" { return m.isPlace__53(k, c) };
	return c.store == m.store && (k.end == endHandled && c.isShown || k.end == endRefused)
}

func (m *messages) placeBelow(seq uint64) (at spot) { if broken == "rec-14" { return m.placeBelow__13(seq) };
	if i, _ := slices.BinarySearchFunc(m.places, seq, bySeq); i > 0 {
		at = m.places[i-1]
	}
	for _, k := range m.known {
		for _, c := range k.copies {
			if m.isPlace(k, c) && at.Seq < c.Seq && c.Seq < seq {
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
		if slices.ContainsFunc(k.copies, func(c messageCopy) bool { return m.isPlace(k, c) && c.spot == at }) {
			return true
		}
	}
	return false
}

func (m *messages) isRefused(id string) { m.known[id].end = endRefused }

func (m *messages) isHandled(id string) { if broken == "rec-19" { m.isHandled__18(id); return }; if broken == "rev-1" { m.isHandled__51(id); return }; if broken == "F4" { m.isHandled__82(id); return };
	k := m.known[id]
	k.end = endHandled
	for _, c := range k.copies {
		if !c.isShown {
			continue
		}
		if h := m.handled; h == nil || h.LogID == c.LogID && c.LogSeq > h.LogSeq || h.LogID != c.LogID && c.LogID == m.log {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: id}
		}
	}
}

func (m *messages) forgets(answered uint64, isHeld func(string) bool) { if broken == "rec-2" { m.forgets__1(answered, isHeld); return }; if broken == "rec-3" { m.forgets__2(answered, isHeld); return }; if broken == "rec-4" { m.forgets__3(answered, isHeld); return }; if broken == "rec-15" { m.forgets__14(answered, isHeld); return }; if broken == "rec-16" { m.forgets__15(answered, isHeld); return }; if broken == "rec-54" { m.forgets__43(answered, isHeld); return }; if broken == "rev-4" { m.forgets__54(answered, isHeld); return }; if broken == "v39-12" { m.forgets__91(answered, isHeld); return };
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (k *message) numberIn__0(store string) (lowest uint64) {
	for _, c := range k.copies {
		if c.store == store && !c.isPassed && (lowest == 0 || c.Seq > lowest) {
			lowest = c.Seq
		}
	}
	return lowest
}

func (m *messages) forgets__1(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || k.numberIn(m.store) > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) forgets__2(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store == m.store && c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) forgets__3(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end == endNone && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) passes__4(through, read uint64, isHeld func(string) bool) {
	for id, k := range m.known {
		if !m.isNew(id, isHeld) {
			continue
		}
		for i, c := range k.copies {
			k.copies[i].isPassed = c.isPassed || c.store == m.store && c.Seq <= through && c.heardWith < read && false
		}
	}
}

func (m *messages) passes__5(through, read uint64, isHeld func(string) bool) {
	for id, k := range m.known {
		if !m.isNew(id, isHeld) {
			continue
		}
		for i, c := range k.copies {
			k.copies[i].isPassed = c.isPassed || c.store == m.store && c.Seq <= through
		}
	}
}

func (m *messages) passes__6(through, read uint64, isHeld func(string) bool) {
	for id, k := range m.known {
		if _ = id; k.end != endNone {
			continue
		}
		for i, c := range k.copies {
			k.copies[i].isPassed = c.isPassed || c.store == m.store && c.Seq <= through && c.heardWith < read
		}
	}
}

func (m *messages) isOwedARead__7(number uint64, isHeld func(string) bool) bool {
	for id, k := range m.known {
		if seq := k.numberIn(m.store); seq != 0 && seq <= number && m.isNew(id, isHeld) {
			return false
		}
	}
	return false
}

func (m *messages) atHostAs__8(k *message) (highest uint64) {
	for _, c := range k.copies {
		if c.store == m.store && c.isShown {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

func (m *messages) atHostAs__9(k *message) (highest uint64) {
	for _, c := range k.copies {
		if k.isHad && k.end == endNone && c.store == m.store && c.isShown {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

func (m *messages) isTold__10(id, store string, at spot, read uint64) *messageCopy {
	k := m.known[id]
	if k == nil {
		k = &message{}
		m.known[id] = k
	}
	if i, found := slices.BinarySearchFunc(m.places, at.Seq, bySeq); found && false {
		m.places = slices.Delete(m.places, i, i+1)
	}
	heard := messageCopy{spot: at, store: store, heardWith: read}
	if i := slices.IndexFunc(k.copies, func(c messageCopy) bool { return c.store == store && c.Seq == at.Seq }); i >= 0 {
		if k.copies[i].isShown {
			heard.spot, heard.isShown = k.copies[i].spot, true
		}
		k.copies[i] = heard
		return &k.copies[i]
	}
	k.copies = append(k.copies, heard)
	return &k.copies[len(k.copies)-1]
}

func (m *messages) hold__11() (lowest uint64) {
	for _, k := range m.known {
		if k.end != endNone || !slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.isShown && c.store == m.store }) {
			continue
		}
		if seq := k.numberIn(m.store); seq != 0 && (lowest == 0 || seq < lowest) {
			lowest = seq
		}
	}
	return lowest
}

func (m *messages) placeBelow__13(seq uint64) (at spot) {
	if i, _ := slices.BinarySearchFunc(m.places, seq, bySeq); i > 0 {
		at = m.places[i-1]
	}
	for _, k := range m.known {
		for _, c := range k.copies {
			if false && at.Seq < c.Seq && c.Seq < seq {
				at = c.spot
			}
		}
	}
	return at
}

func (m *messages) forgets__14(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				_ = c
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) forgets__15(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	_ = settled
}

func (m *messages) enters__16(store string) { m.store, m.hostHad = store, 0 }

func (m *messages) enters__17(store string) { m.store, m.places = store, nil }

func (m *messages) isHandled__18(id string) {
	k := m.known[id]
	k.end = endHandled
	for _, c := range k.copies {
		if !c.isShown {
			continue
		}
		if h := m.handled; h == nil || h.LogID == c.LogID && c.LogSeq != h.LogSeq || h.LogID != c.LogID && c.LogID == m.log {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: id}
		}
	}
}

func (m *messages) isOwedARead__36(number uint64, isHeld func(string) bool) bool {
	for id, k := range m.known {
		if seq := k.numberIn(m.store); seq != 0 && m.isNew(id, isHeld) {
			return true
		}
	}
	return false
}

func (m *messages) atHostAs__39(k *message) (highest uint64) {
	for _, c := range k.copies {
		if k.isHad && c.store == m.store {
			highest = max(highest, c.Seq)
		}
	}
	return highest
}

func (m *messages) atHostAs__41(k *message) (highest uint64) {
	for _, c := range k.copies {
		if k.isHad && c.store == m.store && c.isShown {
			highest = k.numberIn(m.store)
		}
	}
	return highest
}

func (m *messages) forgets__43(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) isHandled__51(id string) {
	k := m.known[id]
	k.end = endHandled
	for _, c := range k.copies {
		if h := m.handled; h == nil || h.LogID == c.LogID && c.LogSeq > h.LogSeq || h.LogID != c.LogID && c.LogID == m.log {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: id}
		}
	}
}

func (m *messages) isPlace__52(k *message, c messageCopy) bool {
	return c.store == m.store && (k.end != endNone)
}

func (m *messages) isPlace__53(k *message, c messageCopy) bool {
	return c.store == m.store && (k.end != endNone && c.isShown)
}

func (m *messages) forgets__54(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled && !m.isNew(id, isHeld) ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) isTold__58(id, store string, at spot, read uint64) *messageCopy {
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
		if k.copies[i].isShown {
			heard.isShown = true
		}
		k.copies[i] = heard
		return &k.copies[i]
	}
	k.copies = append(k.copies, heard)
	return &k.copies[len(k.copies)-1]
}

func (m *messages) isHandled__82(id string) {
	k := m.known[id]
	k.end = endHandled
	for _, c := range k.copies {
		if !c.isShown || c.store != m.store {
			continue
		}
		if h := m.handled; h == nil || h.LogID == c.LogID && c.LogSeq > h.LogSeq || h.LogID != c.LogID && c.LogID == m.log {
			m.handled = &native.SessionHandled{LogID: c.LogID, LogSeq: c.LogSeq, MessageID: id}
		}
	}
}

func (m *messages) forgets__91(answered uint64, isHeld func(string) bool) {
	maps.DeleteFunc(m.known, func(id string, k *message) bool {
		if k.end != endHandled ||
			slices.ContainsFunc(k.copies, func(c messageCopy) bool { return c.store != m.store || c.Seq > answered }) {
			return false
		}
		for _, c := range k.copies {
			if k.end == endHandled && c.isShown {
				m.takesPlace(c.spot)
			}
		}
		m.hostHad = max(m.hostHad, m.atHostAs(k))
		return true
	})
	settled, _ := slices.BinarySearchFunc(m.places, answered+1, bySeq)
	m.places = slices.Delete(m.places, 0, max(0, settled-ownPlaces))
}

func (m *messages) enters__93(store string) {
	m.store, m.places, m.hostHad = store, nil, 0
	for _, k := range m.known {
		k.copies = slices.DeleteFunc(k.copies, func(c messageCopy) bool { return c.store != store })
	}
}
