package docs

import (
	"math"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"
)

type resyncReach map[crdt.ClientID]uint64

func (reach resyncReach) with(client crdt.ClientID, end uint64) resyncReach {
	if reach == nil {
		reach = make(resyncReach)
	}
	reach[client] = max(reach[client], end)
	return reach
}

func frameReach(ids crdt.ContentIDs) resyncReach {
	var reach resyncReach
	for _, set := range [2]*crdt.IDSet{ids.Inserts, ids.Deletes} {
		for _, client := range set.Clients() {
			for _, span := range set.Ranges(client) {
				if span.Len == 0 {
					continue
				}
				end := uint64(math.MaxUint64)
				if span.Clock <= math.MaxUint64-span.Len {
					end = span.Clock + span.Len
				}
				reach = reach.with(client, end)
			}
		}
	}
	return reach
}

func (reach resyncReach) pastStore(sv crdt.StateVector) bool {
	for client, end := range reach {
		if end > sv[client] {
			return true
		}
	}
	return false
}

func (reach resyncReach) refusedPart(client crdt.ClientID, from uint64) bool {
	end, ok := reach[client]
	return ok && end > from
}

type parkedResyncs struct {
	mu     sync.Mutex
	active atomic.Bool
	live   weak.Pointer[crdt.Doc]
	resync func(origin any) bool
	frames map[any]*resyncFrame
	owed   map[any]*owedResync
	// blocked is the senders of the frames that had no space.
	blocked map[any]*blockedFrame
	retried map[any]retriedFrame
}

type resyncFrame struct {
	admission                          *schemaAdmission
	reach                              resyncReach
	decided, past, sawLanding, refused bool
	// message is the frame's own message, once a part of it is saved and a part waits.
	message *waitingMessage
	// shrank and freed are what other commits freed since the frame began: space in the queue of
	// waiting parts, and in what the document stores of parts that senders keep.
	shrank, freed, overBudget bool
	deletions                 waitingDeletions
}

type owedResync struct {
	admission *schemaAdmission
	reach     resyncReach
}

func (instance *roomInstance) beginFrame(live *crdt.Doc, origin any, admission *schemaAdmission, update []byte) {
	if instance == nil || admission == nil {
		return
	}
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return
	}
	reach := frameReach(ids)
	if len(reach) == 0 {
		return
	}
	deletions := waitingDeletionsOf(live, ids)
	r := &instance.resyncs
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frames == nil {
		r.frames = make(map[any]*resyncFrame)
	}
	r.frames[origin] = &resyncFrame{admission: admission, reach: reach, deletions: deletions}
	r.active.Store(true)
}

func (instance *roomInstance) noteCommit(txn *crdt.Transaction, view *crdt.ApplyView) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	var sv crdt.StateVector
	read := func() crdt.StateVector {
		if sv == nil {
			sv = view.StateVector()
		}
		return sv
	}
	var landed []any
	r.mu.Lock()
	for origin, frame := range r.frames {
		if !frame.decided && txn.Origin == origin {
			frame.decided, frame.past = true, frame.reach.pastStore(read())
			continue
		}
		frame.sawLanding = frame.sawLanding || isGuardedLanding(txn.Origin)
		if frame.decided && frame.past && !frame.reach.pastStore(read()) {
			frame.past = false
			landed = append(landed, origin)
		}
	}
	for origin, owed := range r.owed {
		if !owed.reach.pastStore(read()) {
			delete(r.owed, origin)
			landed = append(landed, origin)
		}
	}
	asks := false
	for _, blocked := range r.blocked {
		asks = asks || blocked.deletions.ranges > 0
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range landed {
		go r.resyncPeer(origin)
	}
	if live := r.live.Value(); asks && live != nil {
		go instance.askForDeletions(live)
	}
}

func (instance *roomInstance) endFrame(live *crdt.Doc, origin any, stood bool) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	r.mu.Lock()
	frame, listed := r.frames[origin]
	if !listed {
		r.mu.Unlock()
		return
	}
	resync := false
	if !stood || frame.decided {
		delete(r.frames, origin)
		if stood && frame.past {
			resync = r.oweLocked(origin, frame)
		}
		r.updateActiveLocked()
		r.mu.Unlock()
	} else {
		r.mu.Unlock()
		live.View(func(view *crdt.ApplyView) {
			past := frame.reach.pastStore(view.StateVector())
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.frames, origin)
			switch {
			case past:
				resync = r.oweLocked(origin, frame)
			case frame.sawLanding:
				resync = true
			}
			r.updateActiveLocked()
		})
	}
	if resync {
		r.resyncPeer(origin)
	}
}

func (r *parkedResyncs) oweLocked(origin any, frame *resyncFrame) bool {
	if frame.refused {
		return true
	}
	if r.owed == nil {
		r.owed = make(map[any]*owedResync)
	}
	owed, known := r.owed[origin]
	if !known {
		r.owed[origin] = &owedResync{admission: frame.admission, reach: frame.reach}
		return false
	}
	for client, end := range frame.reach {
		owed.reach[client] = max(owed.reach[client], end)
	}
	return false
}

func (instance *roomInstance) refusedSuffix(client crdt.ClientID, from uint64) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	var refused []any
	r.mu.Lock()
	for origin, owed := range r.owed {
		if owed.reach.refusedPart(client, from) {
			delete(r.owed, origin)
			refused = append(refused, origin)
		}
	}
	for origin, blocked := range r.blocked {
		if blocked.reach.refusedPart(client, from) {
			delete(r.blocked, origin)
			refused = append(refused, origin)
		}
	}
	for _, frame := range r.frames {
		if frame.reach.refusedPart(client, from) {
			frame.refused = true
		}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range refused {
		r.resyncPeer(origin)
	}
}

func (instance *roomInstance) forgetSocket(admission *schemaAdmission) {
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for origin, owed := range r.owed {
		if owed.admission == admission {
			delete(r.owed, origin)
		}
	}
	for origin, frame := range r.frames {
		if frame.admission == admission {
			delete(r.frames, origin)
		}
	}
	for origin, blocked := range r.blocked {
		if blocked.admission == admission {
			delete(r.blocked, origin)
		}
	}
	for origin, retried := range r.retried {
		if retried.admission == admission {
			delete(r.retried, origin)
		}
	}
	r.updateActiveLocked()
}

func (r *parkedResyncs) updateActiveLocked() {
	r.active.Store(len(r.frames)+len(r.owed)+len(r.blocked)+len(r.retried) > 0)
}

func (r *parkedResyncs) resyncPeer(origin any) {
	if r.resync != nil {
		r.resync(origin)
	}
}
