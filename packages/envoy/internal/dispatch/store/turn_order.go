package store

import (
	"cmp"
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
	aside    bool
}

type lockWait struct {
	mode    turnMode
	work    turnMode
	each    bool
	stepped bool
}

func (w lockWait) stops(t *turn, lock turnLock) bool {
	mode := t.known[lock]
	return w.each || w.mode.conflicts(mode) || w.work.conflicts(mode) && !t.waitedRound || w.stepped && (mode == turnExclusive || t.foundBusy(lock))
}

type lockWaits struct{ ofWrites, ofSteps lockWait }

func (w *lockWaits) of(t *turn) lockWait {
	switch {
	case w == nil:
		return lockWait{}
	case t.step:
		return w.ofSteps
	}
	return w.ofWrites
}

type lockLine map[turnLock]*lockWaits

func (l lockLine) add(lock turnLock, aside bool, change func(*lockWait)) {
	if l[lock] == nil {
		l[lock] = &lockWaits{}
	}
	change(&l[lock].ofSteps)
	if !aside {
		change(&l[lock].ofWrites)
	}
}

func (q *turnQueue) order() *turnOrder {
	o := &turnOrder{queue: q, waits: make(map[*turn]turnWait, len(q.turns)), heldUp: make(map[*turn]bool, len(q.turns))}
	before := make(lockLine, len(q.byLock))
	for _, t := range q.turns {
		for lock, mode := range t.claims {
			before.add(lock, false, func(wait *lockWait) {
				switch {
				case t.state == turnWorking:
					wait.work = max(wait.work, mode)
				case t.keepsItsPlace():
					wait.mode = max(wait.mode, mode)
				}
				wait.each = wait.each || t.standsAt(lock)
			})
		}
	}
	for _, t := range slices.SortedStableFunc(slices.Values(q.turns), inPlaceOrder) {
		if !t.waiting() {
			continue
		}
		locks := slices.DeleteFunc(slices.Clone(t.order), func(lock turnLock) bool { return !before[lock].of(t).stops(t, lock) })
		inMemory := len(locks) > 0
		if !inMemory {
			locks = t.found
		}
		o.waits[t] = turnWait{locks: locks, inMemory: inMemory, aside: o.waitsForARead(t)}
		switch {
		case t.step:
			for _, lock := range locks {
				before.add(lock, o.waits[t].aside, func(wait *lockWait) {
					wait.stepped, wait.each = true, wait.each || t.known[lock] == turnShared
				})
			}
		case t.kept || len(locks) > 0 || t.state == turnLoading:
			for lock := range t.known {
				before.add(lock, o.standsAside(t, lock), func(wait *lockWait) { wait.mode = max(wait.mode, t.stopsOthersAs(lock)) })
			}
		}
	}
	return o
}

func inPlaceOrder(a, b *turn) int {
	if a.number == b.number && a.kept != b.kept {
		if b.kept {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.number, b.number)
}

func (t *turn) waiting() bool { return t.state != turnInLine && t.state != turnWorking }

func (t *turn) keepsItsPlace() bool {
	return t.state == turnInLine && (!t.step || len(t.known) == 1)
}

func (t *turn) standsAt(lock turnLock) bool {
	return t.state == turnInLine && t.claims[lock] != 0 && t.stands == lock
}

func (t *turn) foundBusy(lock turnLock) bool { return slices.Contains(t.found, lock) }

func (t *turn) stops(lock turnLock, mode turnMode) bool {
	return t.claims[lock].conflicts(mode) || t.standsAt(lock)
}

func (o *turnOrder) wantsBefore(t, other *turn, lock turnLock, mode turnMode) bool {
	return t.waiting() && t.stopsOthersAs(lock).conflicts(mode) && (other.step || !o.standsAside(t, lock))
}

func (o *turnOrder) standsAside(t *turn, lock turnLock) bool {
	return lock.load == "" && o.waits[t].aside
}

func (o *turnOrder) waitsForARead(t *turn) bool {
	return len(o.queue.loads) > 0 && slices.ContainsFunc(t.order, func(lock turnLock) bool {
		return lock.load != "" && o.queue.loads[lock] != nil || (t.step || lock.load != "") && slices.ContainsFunc(o.queue.byLock[lock], func(other *turn) bool {
			return o.waits[other].aside && o.holdsUp(other, t, lock)
		})
	})
}

func (o *turnOrder) passes(t, step *turn) bool {
	wait := o.waits[step]
	if !step.step || t.number > step.gaveBack && !wait.inMemory {
		return false
	}
	for _, lock := range wait.locks {
		if mode := max(t.known[lock], t.released[lock]); mode == turnExclusive || mode == turnShared && (t.foundBusy(lock) || step.known[lock] == turnShared) {
			return false
		}
	}
	return true
}

func (o *turnOrder) holdsUp(t, other *turn, lock turnLock) bool {
	mode := other.known[lock]
	switch {
	case t == other:
		return false
	case t.keepsItsPlace():
		return t.stops(lock, mode)
	case t.number >= other.number:
		return false
	}
	return t.standsAt(lock) || o.wantsBefore(t, other, lock, mode) && !o.passes(other, t)
}

func (o *turnOrder) isHeldUp(t *turn) bool {
	held, known := o.heldUp[t]
	if known {
		return held
	}
	for lock := range t.known {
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
		mode := t.known[lock]
		return other != t && (other.stops(lock, mode) || o.holdsUp(other, t, lock) ||
			(o.wantsBefore(other, t, lock, mode) || t.foundBusy(lock) && !other.yieldsAt(lock) && o.wantsBefore(other, t, lock, turnExclusive)) && other.goesBefore(t) && !o.isHeldUp(other))
	})
}

func (t *turn) goesBefore(other *turn) bool {
	return !t.kept && cmp.Or(cmp.Compare(t.gaveBack, other.gaveBack), cmp.Compare(t.number, other.number)) < 0
}

func (o *turnOrder) mayGo(t *turn) bool {
	for lock := range t.known {
		if o.stopsAt(t, lock) {
			return false
		}
	}
	return true
}
