package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"

	"github.com/reearth/ygo/awareness"
)

func (r *awarenessRelay) hearOutage(room string) {
	now := r.host.relayClock().Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweep(now)
	r.outage, r.ensureRoom(room).outage = now, now
}

func (r *awarenessRelay) received(ctx context.Context, payload string) {
	if message, entries, ok := r.read(payload); ok {
		r.apply(ctx, message, entries)
	}
}

func (r *awarenessRelay) receivedOnPostgres(ctx context.Context, payload string) {
	message, entries, ok := r.read(payload)
	if !ok {
		return
	}
	if message.Outage {
		r.hearOutage(message.Room)
	}
	r.apply(ctx, message, entries)
}

func (r *awarenessRelay) read(payload string) (message awarenessMessage, entries []awarenessEntry, ok bool) {
	if err := json.Unmarshal([]byte(payload), &message); err != nil || message.Room == "" || message.Sender == "" {
		r.host.log().Debug("dispatch: drop an awareness notification that does not parse", "error", err)
		return message, nil, false
	}
	if message.Sender == r.host.relaySender() {
		return message, nil, false
	}
	if message.Query {
		return message, nil, true
	}
	update, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		r.host.log().Debug("dispatch: drop an awareness notification that does not decode", "room", message.Room, "error", err)
		return message, nil, false
	}
	if entries, err = decodeAwarenessEntries(update); err != nil {
		r.host.log().Debug("dispatch: drop an awareness notification the relay cannot read", "room", message.Room, "error", err)
		return message, nil, false
	}
	return message, browserEntries(entries), true
}

func (r *awarenessRelay) apply(ctx context.Context, message awarenessMessage, entries []awarenessEntry) {
	if message.Query {
		r.answer(message.Room)
		return
	}
	if len(entries) == 0 {
		return
	}
	read := r.host.hasLocalConnection(message.Room)
	defer r.takeTurn(message.Room)()
	entries = r.unheard(message, entries)
	if len(entries) == 0 || !read {
		return
	}
	if _, resident := r.host.roomAwareness(message.Room); !resident {
		return
	}
	r.mark(message.Room, entries, 1)
	r.inject(ctx, message.Room, entries)
	r.mark(message.Room, entries, -1)
	if aw, resident := r.host.roomAwareness(message.Room); resident {
		r.reclaimUnlessInbound(message.Room, aw)
	}
}

func (r *awarenessRelay) reclaimUnlessInbound(room string, aw *awareness.Awareness) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.roomIn(room).inbound) == 0 {
		reclaimAwarenessSlots(r.host.log(), room, aw)
	}
}

func (r *awarenessRelay) inject(ctx context.Context, room string, entries []awarenessEntry) {
	var removals, states [][]byte
	for _, entry := range entries {
		if entry.removed {
			removals = append(removals, entry.raw)
		} else {
			states = append(states, entry.raw)
		}
	}
	for _, update := range [][][]byte{removals, states} {
		if len(update) > 0 {
			r.injectUpdate(ctx, room, update)
		}
	}
}

func (r *awarenessRelay) injectUpdate(ctx context.Context, room string, entries [][]byte) {
	err := r.host.injectAwareness(ctx, room, encodeAwarenessEntries(entries))
	if err != nil && !errors.Is(err, context.Canceled) {
		r.host.log().Debug("dispatch: apply awareness to a document room", "room", room, "error", err)
	}
}

func (r *awarenessRelay) unheard(message awarenessMessage, entries []awarenessEntry) []awarenessEntry {
	now := r.host.relayClock().Now()
	dropped := 0
	defer func() { r.dropRecords(message.Room, dropped) }()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweep(now)
	room := r.ensureRoom(message.Room)
	refusal := room.refused[message.Sender]
	stale := message.Order <= refusal.order && now.Sub(refusal.at) < awarenessOrderKept
	return slices.DeleteFunc(entries, func(entry awarenessEntry) bool {
		client := heardClient{sender: message.Sender, client: entry.client}
		before, known := room.states[client]
		if !known && stale {
			return true
		}
		if !known && len(room.states) >= maxAwarenessRecordsPerRoom {
			dropped++
			refusal.order = max(refusal.order, message.Order)
			refusal.at = now
			if !entry.removed {
				refusal.liveAt = now
			}
			room.refused[message.Sender] = refusal
			return true
		}
		if message.Order <= before.order {
			return true
		}
		room.states[client] = heardState{order: message.Order, live: !entry.removed, at: now}
		here := room.owners[entry.client].place.page != nil
		if !room.follows(entry, browserPlace{sender: message.Sender}, message.Came, now) {
			return entry.removed
		}
		if here && !entry.removed {
			delete(room.local, entry.client)
			delete(room.untold, entry.client)
		}
		return false
	})
}

func (r *awarenessRelay) hearsRemote(name string) bool {
	now := r.host.relayClock().Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	room := r.roomIn(name)
	if r.outageStands(room.outage, now) {
		return true
	}
	for _, refusal := range room.refused {
		if !refusal.liveAt.IsZero() && now.Sub(refusal.liveAt) < awarenessExpiry {
			return true
		}
	}
	for _, state := range room.states {
		if state.live && now.Sub(state.at) < awarenessExpiry {
			return true
		}
	}
	return false
}

func (r *awarenessRelay) mark(room string, entries []awarenessEntry, delta int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inbound := r.ensureRoom(room).inbound
	for _, entry := range entries {
		if count := inbound[entry.client] + delta; count > 0 {
			inbound[entry.client] = count
		} else {
			delete(inbound, entry.client)
		}
	}
}
