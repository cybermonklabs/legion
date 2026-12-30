package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	awarenessCoalesceWindow    = 50 * time.Millisecond
	awarenessExpiry            = 30 * time.Second
	maxAwarenessClientsPerRoom = maxRoomConnections * maxAwarenessClientsPerSocket
	maxAwarenessRecordsPerRoom = 2 * maxAwarenessClientsPerRoom
	awarenessTombstoneAge      = time.Nanosecond
	maxAwarenessBytesPerRoom   = maxAwarenessClientsPerRoom * roomSyncPayloadLimit
	awarenessOrderKept         = 2 * time.Minute
	roomsOwnClient             = 0
)

type awarenessMessage struct {
	Sender string `json:"s"`
	Room   string `json:"r"`
	Data   string `json:"d,omitempty"`
	Query  bool   `json:"q,omitempty"`
	Outage bool   `json:"o,omitempty"`
	Order  uint64 `json:"n,omitempty"`
	Came   bool   `json:"c,omitempty"`
}

type awarenessEntry struct {
	client  uint64
	clock   uint64
	raw     []byte
	removed bool
}

func decodeAwarenessEntries(update []byte) ([]awarenessEntry, error) {
	decoder := encoding.NewDecoder(update)
	count, err := decoder.ReadVarUint()
	if err != nil {
		return nil, err
	}
	entries := make([]awarenessEntry, 0, min(count, 1024))
	for range count {
		start := len(update) - decoder.Remaining()
		client, err := decoder.ReadVarUint()
		if err != nil {
			return nil, err
		}
		clock, err := decoder.ReadVarUint()
		if err != nil {
			return nil, err
		}
		state, err := decoder.ReadVarString()
		if err != nil {
			return nil, err
		}
		end := len(update) - decoder.Remaining()
		entries = append(entries, awarenessEntry{client: client, clock: clock, raw: update[start:end], removed: state == "null"})
	}
	return entries, nil
}

func encodeAwarenessEntries(entries [][]byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(uint64(len(entries)))
		for _, entry := range entries {
			encoder.WriteRaw(entry)
		}
	})
}

func browserEntries(entries []awarenessEntry) []awarenessEntry {
	return slices.DeleteFunc(entries, func(entry awarenessEntry) bool { return entry.client == roomsOwnClient })
}

func varUintLen(v uint64) int {
	n := 1
	for ; v >= 0x80; v >>= 7 {
		n++
	}
	return n
}

type awarenessHost interface {
	roomAwareness(room string) (*awareness.Awareness, bool)
	injectAwareness(ctx context.Context, room string, update []byte) error
	notifyAwareness(ctx context.Context, room string, payloads ...string) error
	roomBusDown() bool
	roomsWithReaders() []string
	relayClock() clock.Clock
	relaySender() string
	hasLocalConnection(room string) bool
	coalesceAwareness(flush func())
	awarenessWindows() awarenessWindows
	log() *slog.Logger
	countAwarenessChange(room string, client uint64, change awarenessChange)
}

type awarenessChange int

const (
	relayedState awarenessChange = iota
	relayedRemoval
	ownRemoval
)

type awarenessWindows struct {
	beforeWatch        func(room string, aw *awareness.Awareness)
	beforeSnapshot     func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeRecord       func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAnswerRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeResolve      func(room string, batch map[uint64]awarenessEntry)
	beforeRaise        func(room string, batch map[uint64]awarenessEntry)
}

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

type heardRoom struct {
	states  map[heardClient]heardState
	owners  map[uint64]heardOwner
	untold  map[uint64]struct{}
	refused map[string]awarenessRefusal
}

func (h heardRoom) follows(entry awarenessEntry, place browserPlace, came bool, now time.Time) bool {
	owner, owned := h.owners[entry.client]
	elsewhere := owned && owner.place != place && owner.stands(now)
	if elsewhere && (entry.clock < owner.clock || entry.clock == owner.clock && !came) {
		return false
	}
	if entry.removed {
		delete(h.owners, entry.client)
	} else {
		h.owners[entry.client] = heardOwner{place: place, clock: entry.clock, at: now}
	}
	return true
}

type roomTurn struct {
	sync.Mutex
	users int
}

type awarenessRelay struct {
	host        awarenessHost
	mu          sync.Mutex
	pending     map[string]map[uint64]awarenessEntry
	flushing    map[string]bool
	inbound     map[string]map[uint64]int
	local       map[string]map[uint64]uint64
	heard       map[string]heardRoom
	heardSwept  time.Time
	turns       map[string]*roomTurn
	order       atomic.Uint64
	busChanges  atomic.Uint64
	sends       duty.Work
	oversized   atomic.Uint64
	recordDrops atomic.Uint64
}

func newAwarenessRelay(host awarenessHost) *awarenessRelay {
	return &awarenessRelay{
		host:     host,
		pending:  make(map[string]map[uint64]awarenessEntry),
		flushing: make(map[string]bool),
		inbound:  make(map[string]map[uint64]int),
		local:    make(map[string]map[uint64]uint64),
		heard:    make(map[string]heardRoom),
		turns:    make(map[string]*roomTurn),
	}
}

var _ cluster.Relay = (*awarenessRelay)(nil)

func (r *awarenessRelay) Publish(context.Context, cluster.Outbound) error {
	return nil
}

func (r *awarenessRelay) Start(context.Context, cluster.Sink) error {
	return nil
}

func (r *awarenessRelay) RoomActivated(room string) {
	if aw, resident := r.host.roomAwareness(room); resident {
		r.watchRoomAwareness(room, aw)
	}
	if r.host.hasLocalConnection(room) {
		r.query(room)
	}
}

func (r *awarenessRelay) RoomDeactivated(room string) {
	if _, resident := r.host.roomAwareness(room); resident {
		return
	}
	r.mu.Lock()
	delete(r.local, room)
	r.forget(room)
	r.mu.Unlock()
}

func (r *awarenessRelay) Close() error {
	r.mu.Lock()
	if r.sends.Stopped() {
		r.mu.Unlock()
		return nil
	}
	r.sends.Stop()
	rooms := slices.Collect(maps.Keys(r.pending))
	r.mu.Unlock()
	for _, room := range rooms {
		r.flush(room)
	}
	r.sends.Wait()
	return nil
}

func (r *awarenessRelay) record(room string, aw *awareness.Awareness, entries []awarenessEntry) {
	if len(entries) == 0 {
		return
	}
	dropped := 0
	defer func() { r.dropRecords(room, dropped) }()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sends.Stopped() {
		return
	}
	batch, armed := r.pending[room]
	if !armed {
		batch = make(map[uint64]awarenessEntry, min(len(entries), maxAwarenessClientsPerRoom))
	}
	clients := r.local[room]
	for _, entry := range entries {
		held, listed := clients[entry.client]
		_, queued := batch[entry.client]
		if !listed && !queued && len(clients)+len(batch) >= maxAwarenessRecordsPerRoom {
			dropped++
			continue
		}
		if entry.removed {
			if listed && entry.clock < held {
				if _, live := awarenessClientStanding(r.host.log(), aw, entry.client); live {
					continue
				}
				entry.clock, entry.raw = held, awarenessRemoval(entry.client, held)
			}
			delete(clients, entry.client)
			if carried, pending := batch[entry.client]; pending && carried.clock > entry.clock {
				continue
			}
			batch[entry.client] = entry
			continue
		}
		clock, state := entry.clock, entry.raw
		if !listed || clock < held {
			standing, live := awarenessClientStanding(r.host.log(), aw, entry.client)
			if !live {
				continue
			}
			clock, state = max(standing, held), nil
		}
		if clients == nil {
			clients = make(map[uint64]uint64)
			r.local[room] = clients
		}
		clients[entry.client] = clock
		batch[entry.client] = awarenessEntry{client: entry.client, clock: clock, raw: state}
	}
	if len(clients) == 0 {
		delete(r.local, room)
	}
	if len(batch) == 0 || armed || !r.sends.Begin(1) {
		return
	}
	r.pending[room] = batch
	r.host.coalesceAwareness(func() {
		defer r.sends.Done()
		r.flush(room)
	})
}

func (r *awarenessRelay) dropRecords(room string, count int) {
	if count == 0 {
		return
	}
	dropped := r.recordDrops.Add(uint64(count))
	r.host.log().Warn("dispatch: drop new awareness IDs at the room's coordination record bound",
		"room", room, "dropped", count, "limit", maxAwarenessRecordsPerRoom, "dropped_total", dropped)
}

func awarenessClientStanding(logger *slog.Logger, aw *awareness.Awareness, client uint64) (uint64, bool) {
	entries, err := decodeAwarenessEntries(aw.EncodeUpdate([]uint64{client}))
	if err != nil || len(entries) != 1 {
		logTo(logger).Debug("dispatch: read what a room's awareness holds of one client",
			"client", client, "entries", len(entries), "error", err)
		return 0, false
	}
	return entries[0].clock, !entries[0].removed
}

func (r *awarenessRelay) flush(room string) {
	for batch := r.takeBatch(room); batch != nil; batch = r.nextBatch(room) {
		if ahead := r.host.awarenessWindows().beforeResolve; ahead != nil {
			ahead(room, batch)
		}
		r.resolve(room, batch)
		if len(batch) == 0 {
			continue
		}
		r.send(room, batch)
	}
}

func (r *awarenessRelay) takeBatch(room string) map[uint64]awarenessEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, sending := r.flushing[room]; sending {
		r.flushing[room] = true
		return nil
	}
	batch := r.pending[room]
	if len(batch) == 0 {
		return nil
	}
	delete(r.pending, room)
	r.flushing[room] = false
	return batch
}

func (r *awarenessRelay) nextBatch(room string) map[uint64]awarenessEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	batch := r.pending[room]
	if !r.flushing[room] || len(batch) == 0 {
		delete(r.flushing, room)
		r.forget(room)
		return nil
	}
	delete(r.pending, room)
	r.flushing[room] = false
	return batch
}

func (r *awarenessRelay) send(room string, batch map[uint64]awarenessEntry) {
	payloads := r.awarenessNotifications(room, batch)
	ctx, cancel := r.host.relayClock().WithTimeout(context.Background(), roomSyncSendTimeout)
	defer cancel()
	if err := r.host.notifyAwareness(ctx, room, payloads...); err != nil {
		r.host.log().Warn("dispatch: relay a document room's awareness to the other processes", "room", room, "error", err)
	}
}

func (r *awarenessRelay) resolve(room string, batch map[uint64]awarenessEntry) {
	unread := make([]uint64, 0, len(batch))
	for client, entry := range batch {
		if entry.raw == nil {
			unread = append(unread, client)
		}
	}
	if len(unread) == 0 {
		return
	}
	aw, resident := r.host.roomAwareness(room)
	if !resident {
		for _, client := range unread {
			delete(batch, client)
		}
		return
	}
	states := aw.GetStates()
	held := unread[:0]
	for _, client := range unread {
		if _, holds := states[client]; holds {
			held = append(held, client)
			continue
		}
		delete(batch, client)
	}
	if len(held) == 0 {
		return
	}
	entries, err := decodeAwarenessEntries(aw.EncodeUpdate(held))
	if err != nil {
		r.host.log().Debug("dispatch: drop the awareness states of a room the relay cannot read", "room", room, "error", err)
		for _, client := range held {
			delete(batch, client)
		}
		return
	}
	if ahead := r.host.awarenessWindows().beforeRaise; ahead != nil {
		ahead(room, batch)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	clients := r.local[room]
	waiting := r.pending[room]
	for _, entry := range entries {
		batch[entry.client] = entry
		if stood, listed := clients[entry.client]; listed {
			if entry.clock > stood {
				clients[entry.client] = entry.clock
			}
			continue
		}
		gone, recorded := waiting[entry.client]
		if !recorded || !gone.removed || gone.clock >= entry.clock {
			continue
		}
		if _, live := awarenessClientStanding(r.host.log(), aw, entry.client); live {
			delete(waiting, entry.client)
			if len(waiting) == 0 {
				delete(r.pending, room)
			}
			if clients == nil {
				clients = make(map[uint64]uint64)
				r.local[room] = clients
			}
			clients[entry.client] = entry.clock
			continue
		}
		waiting[entry.client] = awarenessEntry{
			client:  entry.client,
			clock:   entry.clock,
			raw:     awarenessRemoval(entry.client, entry.clock),
			removed: true,
		}
	}
}

func (r *awarenessRelay) arrivals(room string, clients []uint64) (staying, arrived []uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	untold := r.heard[room].untold
	for _, client := range clients {
		if _, is := untold[client]; is {
			delete(untold, client)
			arrived = append(arrived, client)
			continue
		}
		staying = append(staying, client)
	}
	return staying, arrived
}

func (r *awarenessRelay) awarenessNotifications(room string, batch map[uint64]awarenessEntry) []string {
	outage := r.host.roomBusDown()
	framing, err := json.Marshal(awarenessMessage{
		Sender: r.host.relaySender(), Room: room, Data: "-", Outage: outage, Order: math.MaxUint64, Came: true,
	})
	if err != nil {
		r.host.log().Error("dispatch: frame a document room's awareness notification", "room", room, "error", err)
		return nil
	}
	budget := roomSyncPayloadLimit - (len(framing) - 1)
	fits := func(entries, size int) bool {
		return base64.StdEncoding.EncodedLen(varUintLen(uint64(entries))+size) <= budget
	}
	staying, arrived := r.arrivals(room, slices.Sorted(maps.Keys(batch)))
	var (
		payloads []string
		group    [][]byte
		size     int
	)
	emit := func(came bool) {
		if len(group) == 0 {
			return
		}
		update := encodeAwarenessEntries(group)
		payload, err := json.Marshal(awarenessMessage{
			Sender: r.host.relaySender(), Room: room, Data: base64.StdEncoding.EncodeToString(update),
			Outage: outage, Order: r.order.Add(1), Came: came,
		})
		if err != nil {
			r.host.log().Error("dispatch: encode a document room's awareness notification", "room", room, "error", err)
		} else {
			payloads = append(payloads, string(payload))
		}
		group, size = nil, 0
	}
	pack := func(clients []uint64, came bool) {
		for _, client := range clients {
			entry := batch[client].raw
			if !fits(1, len(entry)) {
				dropped := r.oversized.Add(1)
				r.host.log().Warn("dispatch: drop an awareness state too large to relay to the other processes",
					"room", room, "client", client, "bytes", len(entry), "limit", roomSyncPayloadLimit, "dropped_total", dropped)
				continue
			}
			if !fits(len(group)+1, size+len(entry)) {
				emit(came)
			}
			group = append(group, entry)
			size += len(entry)
		}
		emit(came)
	}
	pack(staying, false)
	pack(arrived, true)
	return payloads
}

func (r *awarenessRelay) query(room string) {
	r.sends.Go(func() { r.ask(room) })
}

func (r *awarenessRelay) ask(room string) {
	payload, err := json.Marshal(awarenessMessage{Sender: r.host.relaySender(), Room: room, Query: true, Outage: r.host.roomBusDown()})
	if err != nil {
		r.host.log().Error("dispatch: encode a document room's awareness query", "room", room, "error", err)
		return
	}
	ctx, cancel := r.host.relayClock().WithTimeout(context.Background(), roomSyncSendTimeout)
	defer cancel()
	if err := r.host.notifyAwareness(ctx, room, string(payload)); err != nil {
		r.host.log().Warn("dispatch: ask the other processes for a document room's awareness", "room", room, "error", err)
	}
}

func (r *awarenessRelay) busConnectionChanged() {
	if r.busChanges.Add(1) > 1 {
		return
	}
	r.sends.Go(func() {
		for {
			seen := r.busChanges.Load()
			for _, room := range r.host.roomsWithReaders() {
				if r.sends.Stopped() {
					return
				}
				r.ask(room)
			}
			if r.busChanges.CompareAndSwap(seen, 0) {
				return
			}
		}
	})
}

func (r *awarenessRelay) localClients(room string, aw *awareness.Awareness) map[uint64]uint64 {
	r.mu.Lock()
	listed := slices.Collect(maps.Keys(r.local[room]))
	r.mu.Unlock()
	if len(listed) == 0 {
		return nil
	}
	states := aw.GetStates()
	clients := make(map[uint64]uint64, len(listed))
	for _, client := range listed {
		if state, ok := states[client]; ok {
			clients[client] = state.Clock
		}
	}
	return clients
}

func awarenessRemoval(client, clock uint64) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(client)
		encoder.WriteVarUint(clock)
		encoder.WriteVarString("null")
	})
}

func (r *awarenessRelay) localRemoval(room string, aw *awareness.Awareness) []byte {
	clients := r.localClients(room, aw)
	if len(clients) == 0 {
		return nil
	}
	entries := make([][]byte, 0, len(clients))
	for _, client := range slices.Sorted(maps.Keys(clients)) {
		entries = append(entries, awarenessRemoval(client, clients[client]))
	}
	return encodeAwarenessEntries(entries)
}

func (r *awarenessRelay) received(ctx context.Context, payload string) {
	var message awarenessMessage
	if err := json.Unmarshal([]byte(payload), &message); err != nil || message.Room == "" {
		r.host.log().Debug("dispatch: drop an awareness notification that does not parse", "error", err)
		return
	}
	if message.Sender == r.host.relaySender() {
		return
	}
	if message.Query {
		r.answer(message.Room)
		return
	}
	update, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		r.host.log().Debug("dispatch: drop an awareness notification that does not decode", "room", message.Room, "error", err)
		return
	}
	entries, err := decodeAwarenessEntries(update)
	if err != nil {
		r.host.log().Debug("dispatch: drop an awareness notification the relay cannot read", "room", message.Room, "error", err)
		return
	}
	if entries = browserEntries(entries); len(entries) == 0 {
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
	defer r.mark(message.Room, entries, -1)
	r.mark(message.Room, entries, 1)
	r.inject(ctx, message.Room, entries)
	if aw, resident := r.host.roomAwareness(message.Room); resident {
		reclaimAwarenessSlots(r.host.log(), message.Room, aw)
	}
}

func (r *awarenessRelay) inject(ctx context.Context, room string, entries []awarenessEntry) {
	states := make([][]byte, len(entries))
	for i, entry := range entries {
		states[i] = entry.raw
	}
	err := r.host.injectAwareness(ctx, room, encodeAwarenessEntries(states))
	if err != nil && !errors.Is(err, context.Canceled) {
		r.host.log().Debug("dispatch: apply awareness to a document room", "room", room, "error", err)
	}
}

func (r *awarenessRelay) announce(page *pageAwareness, entry awarenessEntry) {
	defer r.takeTurn(page.room)()
	if page.left {
		return
	}
	aw, resident := r.host.roomAwareness(page.room)
	if !resident {
		return
	}
	came := !page.came
	if !r.takes(page, entry, came) {
		return
	}
	page.came, page.aw = true, aw
	r.inject(context.Background(), page.room, []awarenessEntry{entry})
	if reloaded, resident := r.host.roomAwareness(page.room); resident {
		page.aw = reloaded
	}
	if came {
		r.record(page.room, page.aw, []awarenessEntry{{client: entry.client, clock: entry.clock}})
	}
}

func (r *awarenessRelay) takes(page *pageAwareness, entry awarenessEntry, came bool) bool {
	now := r.host.relayClock().Now()
	dropped := 0
	defer func() { r.dropRecords(page.room, dropped) }()
	r.mu.Lock()
	defer r.mu.Unlock()
	room := r.heardIn(page.room)
	_, waiting := room.untold[entry.client]
	if came && !waiting && len(room.untold) >= maxAwarenessRecordsPerRoom {
		dropped = 1
		return false
	}
	if !room.follows(entry, browserPlace{page: page}, came, now) {
		return false
	}
	if came {
		room.untold[entry.client] = struct{}{}
	}
	return true
}

func (r *awarenessRelay) leave(page *pageAwareness) {
	defer r.takeTurn(page.room)()
	page.left = true
	if !page.came {
		return
	}
	if !r.vacates(page) {
		return
	}
	clock, live := awarenessClientStanding(r.host.log(), page.aw, page.client)
	if !live {
		return
	}
	removal := awarenessEntry{client: page.client, clock: clock, raw: awarenessRemoval(page.client, clock), removed: true}
	if aw, resident := r.host.roomAwareness(page.room); resident && aw == page.aw {
		r.inject(context.Background(), page.room, []awarenessEntry{removal})
	}
	if _, live := awarenessClientStanding(r.host.log(), page.aw, page.client); !live {
		return
	}
	if err := page.aw.ApplyUpdate(encodeAwarenessEntries([][]byte{removal.raw}), nil); err != nil {
		r.host.log().Debug("dispatch: remove a page's awareness from a closed document room", "room", page.room, "error", err)
	}
}

func (r *awarenessRelay) vacates(page *pageAwareness) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	owners := r.heard[page.room].owners
	if owners[page.client].place.page != page {
		return false
	}
	delete(owners, page.client)
	return true
}

func (r *awarenessRelay) heardIn(name string) heardRoom {
	room, known := r.heard[name]
	if !known {
		room = heardRoom{
			states:  make(map[heardClient]heardState),
			owners:  make(map[uint64]heardOwner),
			untold:  make(map[uint64]struct{}),
			refused: make(map[string]awarenessRefusal),
		}
		r.heard[name] = room
	}
	return room
}

func (r *awarenessRelay) takeTurn(name string) (end func()) {
	r.mu.Lock()
	turn := r.turns[name]
	if turn == nil {
		turn = &roomTurn{}
		r.turns[name] = turn
	}
	turn.users++
	r.mu.Unlock()
	turn.Lock()
	return func() {
		defer turn.Unlock()
		r.mu.Lock()
		defer r.mu.Unlock()
		if turn.users--; turn.users == 0 {
			delete(r.turns, name)
		}
		r.forget(name)
	}
}

func (r *awarenessRelay) forget(name string) {
	room := r.heard[name]
	now := r.host.relayClock().Now()
	maps.DeleteFunc(room.refused, func(_ string, refusal awarenessRefusal) bool { return now.Sub(refusal.at) >= awarenessOrderKept })
	_, taken := r.turns[name]
	_, sending := r.flushing[name]
	if taken || sending {
		return
	}
	maps.DeleteFunc(room.untold, func(client uint64, _ struct{}) bool {
		_, owned := room.owners[client]
		_, waits := r.pending[name][client]
		_, listed := r.local[name][client]
		return !owned && !waits && !listed
	})
	if len(room.states) == 0 && len(room.owners) == 0 && len(room.untold) == 0 && len(room.refused) == 0 {
		delete(r.heard, name)
	}
}

func (r *awarenessRelay) unheard(message awarenessMessage, entries []awarenessEntry) []awarenessEntry {
	now := r.host.relayClock().Now()
	dropped := 0
	defer func() { r.dropRecords(message.Room, dropped) }()
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.heardSwept) >= awarenessExpiry {
		r.heardSwept = now
		for name, room := range r.heard {
			maps.DeleteFunc(room.states, func(_ heardClient, state heardState) bool { return now.Sub(state.at) > awarenessOrderKept })
			maps.DeleteFunc(room.owners, func(_ uint64, owner heardOwner) bool { return !owner.stands(now) })
			r.forget(name)
		}
	}
	room := r.heardIn(message.Room)
	refusal := room.refused[message.Sender]
	stale := message.Order != 0 && message.Order <= refusal.order && now.Sub(refusal.at) < awarenessOrderKept
	entries = slices.DeleteFunc(entries, func(entry awarenessEntry) bool {
		client := heardClient{sender: message.Sender, client: entry.client}
		before, known := room.states[client]
		if !known && stale {
			dropped++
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
		if message.Order != 0 && message.Order <= before.order {
			return true
		}
		room.states[client] = heardState{order: message.Order, live: !entry.removed, at: now}
		here := room.owners[entry.client].place.page != nil
		if !room.follows(entry, browserPlace{sender: message.Sender}, message.Came, now) {
			return entry.removed
		}
		if here && !entry.removed {
			delete(r.local[message.Room], entry.client)
			delete(room.untold, entry.client)
		}
		return false
	})
	return entries
}

func (r *awarenessRelay) hearsRemote(room string) bool {
	now := r.host.relayClock().Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	heard := r.heard[room]
	for _, refusal := range heard.refused {
		if !refusal.liveAt.IsZero() && now.Sub(refusal.liveAt) < awarenessExpiry {
			return true
		}
	}
	for _, state := range heard.states {
		if state.live && now.Sub(state.at) < awarenessExpiry {
			return true
		}
	}
	return false
}

func (r *awarenessRelay) answer(room string) {
	aw, resident := r.host.roomAwareness(room)
	if !resident {
		return
	}
	clients := r.localClients(room, aw)
	if len(clients) == 0 {
		return
	}
	entries, err := decodeAwarenessEntries(aw.EncodeUpdate(slices.Collect(maps.Keys(clients))))
	if err != nil {
		r.host.log().Debug("dispatch: drop an awareness update the relay cannot read", "room", room, "error", err)
		return
	}
	entries = slices.DeleteFunc(entries, func(entry awarenessEntry) bool { return entry.removed })
	if len(entries) == 0 {
		return
	}
	if ahead := r.host.awarenessWindows().beforeAnswerRecord; ahead != nil {
		ahead(room, aw, entries)
	}
	r.record(room, aw, entries)
}

func (r *awarenessRelay) watchRoomAwareness(room string, aw *awareness.Awareness) {
	if ahead := r.host.awarenessWindows().beforeWatch; ahead != nil {
		ahead(room, aw)
	}
	aw.OnUpdate(func(event awareness.UpdateEvent) {
		entries := r.touched(room, aw, event)
		if ahead := r.host.awarenessWindows().beforeRecord; ahead != nil {
			ahead(room, aw, entries)
		}
		r.record(room, aw, entries)
		if len(event.Removed) > 0 {
			reclaimAwarenessSlots(r.host.log(), room, aw)
		}
	})
}

func (r *awarenessRelay) touched(room string, aw *awareness.Awareness, event awareness.UpdateEvent) []awarenessEntry {
	entries := make([]awarenessEntry, 0, len(event.Added)+len(event.Updated)+len(event.Removed))
	left := make([]awarenessEntry, 0, len(event.Removed))
	r.mu.Lock()
	inbound := r.inbound[room]
	relayed := r.local[room]
	for _, changed := range [][]uint64{event.Added, event.Updated} {
		for _, client := range changed {
			if inbound[client] == 0 {
				entries = append(entries, awarenessEntry{client: client})
			} else {
				r.host.countAwarenessChange(room, client, relayedState)
			}
		}
	}
	for _, client := range event.Removed {
		if inbound[client] == 0 {
			left = append(left, awarenessEntry{client: client, clock: relayed[client], removed: true})
			r.host.countAwarenessChange(room, client, ownRemoval)
		} else {
			r.host.countAwarenessChange(room, client, relayedRemoval)
		}
	}
	r.mu.Unlock()
	if ahead := r.host.awarenessWindows().beforeSnapshot; ahead != nil {
		ahead(room, aw, entries)
	}
	for i, entry := range entries {
		if meta, known := aw.Meta(entry.client); known {
			entries[i].clock = meta.Clock
		}
	}
	if len(left) == 0 {
		return entries
	}
	departed := make([]uint64, len(left))
	for i, entry := range left {
		departed[i] = entry.client
	}
	snapshot, err := decodeAwarenessEntries(aw.EncodeUpdate(departed))
	if err != nil {
		r.host.log().Debug("dispatch: read the awareness of a room's departed clients", "room", room, "error", err)
	}
	read := make(map[uint64]awarenessEntry, len(snapshot))
	for _, entry := range snapshot {
		read[entry.client] = entry
	}
	for _, gone := range left {
		if entry, found := read[gone.client]; found {
			if !entry.removed {
				continue
			}
			if entry.clock > gone.clock {
				gone.clock = entry.clock
			}
		}
		gone.raw = awarenessRemoval(gone.client, gone.clock)
		entries = append(entries, gone)
	}
	return entries
}

func (r *awarenessRelay) mark(room string, entries []awarenessEntry, delta int) {
	if len(entries) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	clients := r.inbound[room]
	if clients == nil {
		if delta < 0 {
			return
		}
		clients = make(map[uint64]int, len(entries))
		r.inbound[room] = clients
	}
	for _, entry := range entries {
		if count := clients[entry.client] + delta; count > 0 {
			clients[entry.client] = count
		} else {
			delete(clients, entry.client)
		}
	}
	if len(clients) == 0 {
		delete(r.inbound, room)
	}
}

func reclaimAwarenessSlots(logger *slog.Logger, room string, aw *awareness.Awareness) {
	if freed := aw.PurgeTombstones(awarenessTombstoneAge); freed > 0 {
		logTo(logger).Debug("dispatch: free the entries of a document room's departed awareness clients",
			"room", room, "freed", freed)
	}
}

func (s *Service) hasLocalConnection(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return len(state.connected) > 0
}

var _ awarenessHost = (*Service)(nil)

func (s *Service) roomAwareness(room string) (*awareness.Awareness, bool) {
	return s.srv.GetAwareness(room)
}

func (s *Service) injectAwareness(ctx context.Context, room string, update []byte) error {
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	return s.srv.Inject(withResidentRoom(ctx), cluster.Inbound{Room: room, Kind: cluster.KindAwareness, Data: update})
}

func (s *Service) notifyAwareness(ctx context.Context, room string, payloads ...string) error {
	for _, payload := range payloads {
		s.roomBus.PublishAwareness(room, []byte(payload))
	}
	for _, payload := range payloads {
		if err := s.roomSyncSender.Notify(ctx, documentAwarenessChannel, payload); err != nil {
			return err
		}
	}
	return nil
}

// AwarenessHeard applies what another process sent on the room bus.
func (s *Service) AwarenessHeard(ctx context.Context, _ string, body []byte) {
	s.awarenessRelay.received(ctx, string(body))
}

func (s *Service) roomBusConnectionChanged() {
	s.awarenessRelay.busConnectionChanged()
}

func (s *Service) roomBusDown() bool {
	return !s.roomBus.Connected()
}

func (s *Service) roomsWithReaders() []string {
	var rooms []string
	s.rooms.Range(func(key, _ any) bool {
		if room := key.(string); s.hasLocalConnection(room) {
			rooms = append(rooms, room)
		}
		return true
	})
	return rooms
}

func (s *Service) relaySender() string {
	return s.processID
}

func (s *Service) relayClock() clock.Clock {
	return s.clock
}

func (s *Service) countAwarenessChange(room string, client uint64, change awarenessChange) {
	s.hooks.countAwarenessChange(room, client, change)
}

func (s *Service) coalesceAwareness(flush func()) {
	time.AfterFunc(awarenessCoalesceWindow, flush)
}

func (s *Service) awarenessWindows() awarenessWindows {
	return awarenessWindows{
		beforeWatch:        s.beforeAwarenessWatch,
		beforeRecord:       s.beforeAwarenessRecord,
		beforeAnswerRecord: s.beforeAwarenessAnswerRecord,
		beforeResolve:      s.beforeAwarenessResolve,
	}
}

func (s *Service) removeLocalAwareness(room string) {
	aw, resident := s.srv.GetAwareness(room)
	if !resident {
		return
	}
	removal := s.awarenessRelay.localRemoval(room, aw)
	if removal == nil {
		return
	}
	if err := aw.ApplyUpdate(removal, nil); err != nil {
		s.log().Warn("dispatch: remove a closing document room's awareness", "room", room, "error", err)
	}
}
