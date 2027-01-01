package session

import (
	"cmp"
	"container/heap"
	"time"

	envoyclock "github.com/sjawhar/envoy/clock"
)

type expiryKind uint8

const (
	expireLive expiryKind = iota
	expireLastSeen
)

const unfollowedRecheck = time.Second

type expiryKey struct {
	id   string
	kind expiryKind
}

type expiryItem struct {
	key      expiryKey
	deadline time.Time
	index    int
}

type expiryHeap []*expiryItem

func (h expiryHeap) Len() int           { return len(h) }
func (h expiryHeap) Less(i, j int) bool { return h[i].deadline.Before(h[j].deadline) }

func (h expiryHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}

func (h *expiryHeap) Push(x any) {
	item := x.(*expiryItem)
	item.index = len(*h)
	*h = append(*h, item)
}

func (h *expiryHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return item
}

func (r *SessionRegistry) scheduleLocked(id string, kind expiryKind, deadline time.Time) {
	if r.ttl <= 0 || deadline.IsZero() {
		return
	}
	r.setExpiryLocked(id, kind, deadline)
	r.armExpiryLocked()
}

func (r *SessionRegistry) setExpiryLocked(id string, kind expiryKind, deadline time.Time) {
	key := expiryKey{id: id, kind: kind}
	if item, ok := r.expiryIndex[key]; ok {
		if kind == expireLastSeen && !deadline.After(item.deadline) {
			return
		}
		item.deadline = deadline
		heap.Fix(&r.expiries, item.index)
		return
	}
	if r.expiryIndex == nil {
		r.expiryIndex = map[expiryKey]*expiryItem{}
	}
	item := &expiryItem{key: key, deadline: deadline}
	heap.Push(&r.expiries, item)
	r.expiryIndex[key] = item
}

func (r *SessionRegistry) armExpiryLocked() {
	if len(r.expiries) == 0 {
		return
	}
	now := r.now()
	earliest := r.expiries[0].deadline
	if recheck := now.Add(unfollowedRecheck); !r.following() && earliest.Before(recheck) {
		earliest = recheck
	}
	if !r.expiryArmedFor.IsZero() && !earliest.Before(r.expiryArmedFor) {
		return
	}
	wait := max(earliest.Sub(now), 0)
	if r.expiryTimer == nil {
		r.expiryTimer = cmp.Or[envoyclock.Clock](r.clock, envoyclock.Real()).AfterFunc(wait, r.expireDue)
	} else {
		r.expiryTimer.Reset(wait)
	}
	r.expiryArmedFor = earliest
}

func (r *SessionRegistry) expireDue() {
	r.mu.Lock()
	defer r.unlockAndNotify()
	r.expiryArmedFor = time.Time{}
	if !r.following() {
		r.armExpiryLocked()
		return
	}
	now := r.now()
	for len(r.expiries) > 0 && !r.expiries[0].deadline.After(now) {
		item := heap.Pop(&r.expiries).(*expiryItem)
		delete(r.expiryIndex, item.key)
		id := item.key.id
		switch item.key.kind {
		case expireLive:
			cs, ok := r.cache.Get(id)
			if !ok || !cs.expiresAt.Equal(item.deadline) {
				continue
			}
			r.setExpiryLocked(id, expireLastSeen, r.retireLocked(id, cs, cs.expiresAt))
			r.cache.Remove(id)
			r.lapsedLocked(Change{SessionID: id, Previous: &cs.entry})
		case expireLastSeen:
			if at, ok := r.seenLocal[id]; ok {
				if until := seenUntil(at, r.ttl, r.retention()); until.After(now) {
					r.setExpiryLocked(id, expireLastSeen, until)
					continue
				}
				delete(r.seenLocal, id)
			}
			if seen, ok := r.lastSeen[id]; ok {
				if seen.expiresAt.After(now) {
					r.setExpiryLocked(id, expireLastSeen, seen.expiresAt)
					continue
				}
				delete(r.lastSeen, id)
			}
		}
	}
	r.armExpiryLocked()
}
