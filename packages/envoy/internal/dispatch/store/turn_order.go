package store

import (
	"cmp"
	"maps"
	"slices"
)

type turnOrder struct {
	queue  *turnQueue
	waits  map[*turn]turnWait
	heldUp map[*turn]bool
}

type turnWait struct {
	locks    []turnLock
	inMemory bool
}

type lockWait struct {
	mode    turnMode
	work    turnMode
	each    bool
	stepped bool
}

func (w lockWait) stops(t *turn, lock turnLock) bool {
	mode := t.wants[lock]
	return w.each || w.mode.conflicts(mode) || w.work.conflicts(mode) && !t.waitedRound || w.stepped && (mode == turnExclusive || t.found[lock])
}

func (q *turnQueue) order() *turnOrder {
	o := &turnOrder{queue: q, waits: make(map[*turn]turnWait, len(q.turns)), heldUp: make(map[*turn]bool, len(q.turns))}
	before := make(map[turnLock]lockWait, len(q.byLock))
	for _, t := range q.turns {
		for lock, mode := range t.claims {
			wait := before[lock]
			switch {
			case t.state == turnWorking:
				wait.work = max(wait.work, mode)
			case t.keepsItsPlace():
				wait.mode = max(wait.mode, mode)
			}
			wait.each = wait.each || t.standsAt(lock)
			before[lock] = wait
		}
	}
	for _, t := range slices.SortedStableFunc(slices.Values(q.turns), readsBefore) {
		if !t.waiting() {
			continue
		}
		locks := slices.DeleteFunc(t.asksFor(), func(lock turnLock) bool { return !before[lock].stops(t, lock) })
		inMemory := len(locks) > 0
		if !inMemory {
			locks = slices.Collect(maps.Keys(t.found))
		}
		o.waits[t] = turnWait{locks: locks, inMemory: inMemory}
		switch {
		case t.step:
			for _, lock := range locks {
				wait := before[lock]
				wait.stepped, wait.each = true, wait.each || t.known[lock] == turnShared
				before[lock] = wait
			}
		case t.kept || len(locks) > 0:
			for lock, mode := range t.known {
				if !q.standsAside(t, lock) {
					wait := before[lock]
					wait.mode = max(wait.mode, mode)
					before[lock] = wait
				}
			}
		}
	}
	return o
}

func readsBefore(a, b *turn) int {
	if a.number == b.number && a.kept != b.kept {
		if a.kept {
			return 1
		}
		return -1
	}
	return cmp.Compare(a.number, b.number)
}

func (t *turn) asksFor() []turnLock {
	locks := slices.Collect(maps.Keys(t.known))
	if t.load != (turnLock{}) && t.known[t.load] == 0 {
		locks = append(locks, t.load)
	}
	return locks
}

func (t *turn) waiting() bool { return t.state != turnInLine && t.state != turnWorking }

func (t *turn) keepsItsPlace() bool {
	return t.state == turnInLine && (!t.step || len(t.known) == 1)
}

func (t *turn) standsAt(lock turnLock) bool {
	return t.state == turnInLine && t.claims[lock] != 0 && t.found[lock]
}

func (t *turn) stops(lock turnLock, mode turnMode) bool {
	return t.claims[lock].conflicts(mode) || t.standsAt(lock)
}

func (o *turnOrder) wants(t *turn, lock turnLock, mode turnMode) bool {
	return t.waiting() && t.known[lock].conflicts(mode) && !o.queue.standsAside(t, lock)
}

func (o *turnOrder) passes(t, step *turn) bool {
	wait := o.waits[step]
	if !step.step || t.number > step.gaveBack && !wait.inMemory {
		return false
	}
	for _, lock := range wait.locks {
		if mode := t.wants[lock]; mode == turnExclusive || mode == turnShared && (t.found[lock] || step.known[lock] == turnShared) {
			return false
		}
	}
	return true
}

func (o *turnOrder) holdsUp(t, other *turn, lock turnLock) bool {
	mode := other.wants[lock]
	switch {
	case t == other:
		return false
	case t.keepsItsPlace():
		return t.stops(lock, mode)
	case t.number >= other.number:
		return false
	}
	return t.standsAt(lock) || o.wants(t, lock, mode) && !o.passes(other, t)
}

func (o *turnOrder) isHeldUp(t *turn) bool {
	held, known := o.heldUp[t]
	if known {
		return held
	}
	for _, lock := range t.asksFor() {
		if slices.ContainsFunc(o.queue.byLock[lock], func(other *turn) bool { return o.holdsUp(other, t, lock) }) {
			held = true
			break
		}
	}
	o.heldUp[t] = held
	return held
}

func (o *turnOrder) stopsAt(t *turn, lock turnLock) bool {
	return slices.ContainsFunc(o.queue.byLock[lock], func(other *turn) bool {
		mode := t.wants[lock]
		return t.isBehind(other) && (other.stops(lock, mode) || o.holdsUp(other, t, lock) ||
			o.wants(other, lock, mode) && other.goesBefore(t) && !o.isHeldUp(other))
	})
}

func (t *turn) goesBefore(other *turn) bool {
	return cmp.Or(cmp.Compare(t.gaveBack, other.gaveBack), cmp.Compare(t.number, other.number)) < 0
}

func (o *turnOrder) mayGo(t *turn) bool {
	for _, lock := range t.asksFor() {
		if o.stopsAt(t, lock) {
			return false
		}
	}
	return true
}
