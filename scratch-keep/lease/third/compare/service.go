package main

import (
	"math/bits"

	model "thirdcomparison/compare/model"
)

// A record is an answer that has arrived, with the places in the sequence at which its question went out and it came.
// The service decided it somewhere in between.
type record struct {
	event         model.Event
	sent, arrived int
}

const (
	labels    = 32 // each new epoch can halve the gap it goes to, so n answers need 2 to the n
	phases    = 4
	isLive    = 0
	isFreed   = 1
	isLost    = 2
	isBetween = 3
)

// Owners of an epoch. An unseen session is one whose name the service does not give to this one.
const (
	noOwner = iota
	ownerSelf
	ownerTwin
	ownerUnseen
	ownerNamed // and the names B, C, ... after it
)

func ownerOf(h model.Holder) int {
	switch h.Kind {
	case model.Self:
		return ownerSelf
	case model.SameSession:
		return ownerTwin
	case model.HiddenSession:
		return ownerUnseen
	}
	return ownerNamed + int(h.Name[0]-'B')
}

// history is what the search for a possible service knows of one sequence.
//
// The service has the epochs in order. Each is live, and after that it can be released or its lease lost. Between two
// epochs that an answer names there can be any number that none names, with any owner. So the places in time are, for
// each named epoch, live, released, lost and between it and the next. An answer fits only some places, and one that had
// come before a question went out was decided before the answer to that question.
type history struct {
	records []record
	// learned is the place at which an answer first named an epoch as this process's own while it was not over, or -1.
	learned *[labels]int
	owners  [labels]int
	named   uint32
	place   [mostAnswers]int
	// anyRelease lets an own epoch be released before the library has learned of it. No library does that.
	anyRelease bool
}

func (h *history) owns(epoch, owner int) bool {
	return h.owners[epoch] == noOwner || h.owners[epoch] == owner
}

// fits says whether the service could give the answer at this place, and who has to own the epoch for that.
func (h *history) fits(r record, epoch, phase int) (owner int, ok bool) {
	e := r.event
	isNamed := epoch > 0 && phase != isBetween
	freed := func() bool {
		if phase != isFreed || !isNamed {
			return false
		}
		// Only this process releases its own epoch, after it has learned of it.
		return h.owners[epoch] != ownerSelf || h.anyRelease || h.learned[epoch] >= 0 && r.arrived > h.learned[epoch]
	}
	switch {
	case e.Result == model.Unavailable, e.Result == model.NotAllowed:
		return noOwner, true
	case e.Kind == model.MailEnd || e.Op == model.Release && e.Kind == model.Answer:
		isOwn := isNamed && epoch == e.Epoch
		switch e.Result {
		case model.Done:
			return ownerSelf, isOwn && phase == isFreed
		case model.Superseded:
			return noOwner, isOwn && phase == isFreed && freed() || epoch > e.Epoch && phase != isLost || epoch == e.Epoch && phase == isBetween
		case model.ClaimAgain:
			return noOwner, epoch >= e.Epoch && phase >= isLost
		}
	case e.Result == model.Held, e.Result == model.Lease:
		owner = ownerSelf
		if e.Result == model.Lease {
			owner = ownerOf(e.Holder)
		}
		return owner, isNamed && epoch == e.Epoch && phase == isLive && h.owns(epoch, owner)
	case e.Result == model.Released:
		return noOwner, isNamed && epoch == e.Epoch && freed()
	case e.Result == model.NoLease:
		// The holder can also be a session that this one may not see: a read says no_lease for it.
		if isNamed && phase == isLive {
			return ownerUnseen, h.owns(epoch, ownerUnseen)
		}
		return noOwner, phase >= isLost
	case e.Result == model.Refused:
		owner = ownerOf(e.Holder)
		if !isNamed {
			return noOwner, phase == isBetween
		}
		return owner, h.owns(epoch, owner) && (phase == isLive || phase == isLost && owner == ownerSelf)
	}
	return noOwner, false
}

// isPossible says whether some service could have given these answers. With mayRestore its leases may come back once
// from an earlier moment, without a higher epoch.
func (h *history) isPossible(mayRestore bool) bool {
	h.owners, h.named = [labels]int{}, 1
	for _, r := range h.records {
		if r.event.Epoch != 0 {
			h.named |= 1 << r.event.Epoch
		}
		owner := noOwner
		switch {
		case r.event.Epoch == 0:
		case r.event.Result == model.Held && r.event.Kind == model.Answer, r.event.Kind == model.MailEnd, r.event.Op == model.Release, r.event.Result == model.Released && r.event.Holder.Kind == model.Self:
			owner = ownerSelf
		case r.event.Result == model.Lease:
			owner = ownerOf(r.event.Holder)
		}
		if owner != noOwner {
			if !h.owns(r.event.Epoch, owner) {
				return false
			}
			h.owners[r.event.Epoch] = owner
		}
	}
	return h.places(0, mayRestore)
}

func (h *history) places(i int, mayRestore bool) bool {
	if i == len(h.records) {
		return h.isInOrder(mayRestore)
	}
	r := h.records[i]
	for rest := h.named; rest != 0; rest &= rest - 1 {
		epoch := bits.TrailingZeros32(rest)
		for phase := range phases {
			if epoch == 0 && phase != isBetween {
				continue
			}
			owner, ok := h.fits(r, epoch, phase)
			if !ok {
				continue
			}
			had := h.owners[epoch]
			if owner != noOwner && phase != isBetween {
				if had != noOwner && had != owner {
					continue
				}
				h.owners[epoch] = owner
			}
			h.place[i] = epoch*phases + phase
			if h.goesOn(i, mayRestore) && h.places(i+1, mayRestore) {
				return true
			}
			h.owners[epoch] = had
		}
	}
	return false
}

// goesOn says whether the place of record i can stand beside those before it, if the leases never come back.
func (h *history) goesOn(i int, mayRestore bool) bool {
	if mayRestore {
		return true
	}
	for j := range i {
		a, b := h.records[j], h.records[i]
		if a.arrived < b.sent && h.place[j] > h.place[i] || b.arrived < a.sent && h.place[i] > h.place[j] {
			return false
		}
	}
	return true
}

// isInOrder looks for the moment of a restore: each record is decided before or after it, both parts go on in time,
// and after it the service has one earlier state and then only epochs that are higher than any before.
func (h *history) isInOrder(mayRestore bool) bool {
	if !mayRestore {
		return true
	}
	n := len(h.records)
	for after := range 1 << n {
		if h.isRestoredAt(after, n) {
			return true
		}
	}
	return false
}

func (h *history) isRestoredAt(after, n int) bool {
	highest, back := -1, -1
	for i := range n {
		if after>>i&1 == 0 {
			highest = max(highest, h.place[i])
		}
	}
	for i := range n {
		if after>>i&1 != 0 && h.place[i] <= highest {
			state := h.place[i] / phases
			if h.place[i]%phases == isBetween {
				state = labels + state
			}
			if back >= 0 && back != state {
				return false
			}
			back = state
		}
		for j := range n {
			isBefore := h.records[i].arrived < h.records[j].sent
			if isBefore && (after>>i&1 > after>>j&1 || after>>i&1 == after>>j&1 && h.place[i] > h.place[j]) {
				return false
			}
		}
	}
	return true
}
