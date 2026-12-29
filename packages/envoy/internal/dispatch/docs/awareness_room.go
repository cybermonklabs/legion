package docs

import (
	"maps"
	"sync"
	"time"
)

type heardClient struct {
	sender string
	client uint64
}

type heardState struct {
	order uint64
	live  bool
	at    time.Time
}

type awarenessRefusal struct {
	order  uint64
	at     time.Time
	liveAt time.Time
}

type browserPlace struct {
	sender string
	page   *pageAwareness
}

type heardOwner struct {
	place browserPlace
	clock uint64
	at    time.Time
}

func (o heardOwner) stands(now time.Time) bool {
	return o.place.page != nil || now.Sub(o.at) < awarenessExpiry
}

type roomTurn struct {
	sync.Mutex
	users int
}

type awarenessRoom struct {
	turn       roomTurn
	pending    map[uint64]awarenessEntry
	flushing   bool
	flushAgain bool
	inbound    map[uint64]int
	local      map[uint64]uint64
	states     map[heardClient]heardState
	owners     map[uint64]heardOwner
	untold     map[uint64]struct{}
	outage     time.Time
	refused    map[string]awarenessRefusal
}

func (room *awarenessRoom) follows(entry awarenessEntry, place browserPlace, came bool, now time.Time) bool {
	owner, owned := room.owners[entry.client]
	elsewhere := owned && owner.place != place && owner.stands(now)
	if elsewhere && (entry.clock < owner.clock || entry.clock == owner.clock && !came) {
		return false
	}
	if entry.removed {
		delete(room.owners, entry.client)
	} else {
		room.owners[entry.client] = heardOwner{place: place, clock: entry.clock, at: now}
	}
	return true
}

func (room *awarenessRoom) takePending() map[uint64]awarenessEntry {
	batch := room.pending
	if batch != nil {
		room.pending, room.flushing, room.flushAgain = nil, true, false
	}
	return batch
}

func (r *awarenessRelay) roomIn(name string) *awarenessRoom {
	if room := r.rooms[name]; room != nil {
		return room
	}
	return &r.unknown
}

func (r *awarenessRelay) ensureRoom(name string) *awarenessRoom {
	room := r.rooms[name]
	if room == nil {
		room = &awarenessRoom{
			inbound: make(map[uint64]int),
			local:   make(map[uint64]uint64),
			states:  make(map[heardClient]heardState),
			owners:  make(map[uint64]heardOwner),
			untold:  make(map[uint64]struct{}),
			refused: make(map[string]awarenessRefusal),
		}
		r.rooms[name] = room
	}
	return room
}

func (r *awarenessRelay) takeTurn(name string) (end func()) {
	r.mu.Lock()
	turn := &r.ensureRoom(name).turn
	turn.users++
	r.mu.Unlock()
	turn.Lock()
	return func() {
		defer turn.Unlock()
		r.mu.Lock()
		defer r.mu.Unlock()
		turn.users--
		r.forget(name)
	}
}

func (r *awarenessRelay) forget(name string) {
	room := r.roomIn(name)
	if room.turn.users > 0 || room.flushing {
		return
	}
	maps.DeleteFunc(room.untold, func(client uint64, _ struct{}) bool {
		_, owned := room.owners[client]
		_, waits := room.pending[client]
		_, listed := room.local[client]
		return !owned && !waits && !listed
	})
	records := len(room.pending) + len(room.inbound) + len(room.local) + len(room.states) + len(room.owners) + len(room.untold)
	if records == 0 && room.outage.IsZero() && len(room.refused) == 0 {
		delete(r.rooms, name)
	}
}

func (r *awarenessRelay) sweep(now time.Time) {
	if now.Sub(r.heardSwept) < awarenessExpiry {
		return
	}
	r.heardSwept = now
	for name, room := range r.rooms {
		if now.Sub(room.outage) >= awarenessOutageAnswered {
			room.outage = time.Time{}
		}
		maps.DeleteFunc(room.refused, func(_ string, refusal awarenessRefusal) bool { return now.Sub(refusal.at) >= awarenessOrderKept })
		maps.DeleteFunc(room.states, func(_ heardClient, state heardState) bool { return now.Sub(state.at) > awarenessOrderKept })
		maps.DeleteFunc(room.owners, func(_ uint64, owner heardOwner) bool { return !owner.stands(now) })
		r.forget(name)
	}
}

func (r *awarenessRelay) dropRecords(room string, count int) {
	if count == 0 {
		return
	}
	dropped := r.recordDrops.Add(uint64(count))
	r.host.log().Warn("dispatch: drop new awareness IDs at the room's coordination record bound",
		"room", room, "dropped", count, "limit", maxAwarenessRecordsPerRoom, "dropped_total", dropped)
}
