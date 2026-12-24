package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const (
	awarenessCoalesceWindow    = 50 * time.Millisecond
	awarenessExpiry            = 30 * time.Second
	maxAwarenessClientsPerRoom = maxRoomConnections * maxAwarenessClientsPerSocket
	awarenessTombstoneAge      = time.Nanosecond
	maxAwarenessBytesPerRoom   = maxAwarenessClientsPerRoom * roomSyncPayloadLimit
)

type awarenessMessage struct {
	Sender string `json:"s"`
	Room   string `json:"r"`
	Data   string `json:"d,omitempty"`
	Query  bool   `json:"q,omitempty"`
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
	notifyAwareness(ctx context.Context, payload string) error
	relayClock() clock.Clock
	relaySender() string
	hasLocalConnection(room string) bool
	holdsRoomForReaders(room string) bool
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

type awarenessRelay struct {
	host      awarenessHost
	mu        sync.Mutex
	pending   map[string]map[uint64]awarenessEntry
	flushing  map[string]bool
	inbound   map[string]map[uint64]int
	local     map[string]map[uint64]uint64
	sends     duty.Work
	oversized atomic.Uint64
}

func newAwarenessRelay(host awarenessHost) *awarenessRelay {
	return &awarenessRelay{
		host:     host,
		pending:  make(map[string]map[uint64]awarenessEntry),
		flushing: make(map[string]bool),
		inbound:  make(map[string]map[uint64]int),
		local:    make(map[string]map[uint64]uint64),
	}
}

var _ cluster.Relay = (*awarenessRelay)(nil)

// Publish is ygo's hand-off of a change a room of this process made itself, and nothing of it is
// sent: an edit crosses processes as a stored row, through the catch-up, and an awareness change
// reaches the relay from the room's own observer instead (watchRoomAwareness), which names every
// client the change touched where the lane behind Publish keeps one blob per room, the latest
// only (see the top of this file).
func (r *awarenessRelay) Publish(context.Context, cluster.Outbound) error {
	return nil
}

// Start is called once by Server.AttachRelay. What other processes send arrives through room
// sync's awareness lane (received), not through a subscription of the relay's own, so there is
// nothing to start.
func (r *awarenessRelay) Start(context.Context, cluster.Sink) error {
	return nil
}

// RoomActivated is ygo's word that room became resident here, once its load has finished. The
// room's awareness is given the relay's observer, which records what each change touched and
// frees a departed client's entry as the client leaves (watchRoomAwareness). A room a reader of
// this process is connecting to then queries the other processes for their readers' states; one
// only a write or a settlement loaded does not, since nothing here would show them.
func (r *awarenessRelay) RoomActivated(room string) {
	if aw, resident := r.host.roomAwareness(room); resident {
		r.watchRoomAwareness(room, aw)
	}
	if r.host.hasLocalConnection(room) {
		r.query(room)
	}
}

// RoomDeactivated is ygo's word that a room instance retired. Its clients' list goes with it,
// unless a successor instance is already resident under the name. Its awareness, the watcher
// registered on it included, goes with the instance itself.
func (r *awarenessRelay) RoomDeactivated(room string) {
	if _, resident := r.host.roomAwareness(room); resident {
		return
	}
	r.mu.Lock()
	delete(r.local, room)
	r.mu.Unlock()
}

// Close sends every batch still pending and waits for every send under way, then refuses any
// more. Service.Shutdown calls it after ygo's server has shut down, and before it closes the
// sender these sends go through. A Close after the first returns at once.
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
	for _, payload := range payloads {
		if err := r.host.notifyAwareness(ctx, payload); err != nil {
			r.host.log().Warn("dispatch: relay a document room's awareness to the other processes", "room", room, "error", err)
			return
		}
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

func (r *awarenessRelay) awarenessNotifications(room string, batch map[uint64]awarenessEntry) []string {
	framing, err := json.Marshal(awarenessMessage{Sender: r.host.relaySender(), Room: room, Data: "-"})
	if err != nil {
		r.host.log().Error("dispatch: frame a document room's awareness notification", "room", room, "error", err)
		return nil
	}
	budget := roomSyncPayloadLimit - (len(framing) - 1)
	fits := func(entries, size int) bool {
		return base64.StdEncoding.EncodedLen(varUintLen(uint64(entries))+size) <= budget
	}
	clients := slices.Sorted(maps.Keys(batch))
	var (
		payloads []string
		group    [][]byte
		size     int
	)
	emit := func() {
		if len(group) == 0 {
			return
		}
		update := encodeAwarenessEntries(group)
		payload, err := json.Marshal(awarenessMessage{Sender: r.host.relaySender(), Room: room, Data: base64.StdEncoding.EncodeToString(update)})
		if err != nil {
			r.host.log().Error("dispatch: encode a document room's awareness notification", "room", room, "error", err)
		} else {
			payloads = append(payloads, string(payload))
		}
		group, size = nil, 0
	}
	for _, client := range clients {
		entry := batch[client].raw
		if !fits(1, len(entry)) {
			dropped := r.oversized.Add(1)
			r.host.log().Warn("dispatch: drop an awareness state too large to relay to the other processes",
				"room", room, "client", client, "bytes", len(entry), "limit", roomSyncPayloadLimit, "dropped_total", dropped)
			continue
		}
		if !fits(len(group)+1, size+len(entry)) {
			emit()
		}
		group = append(group, entry)
		size += len(entry)
	}
	emit()
	return payloads
}

func (r *awarenessRelay) query(room string) {
	payload, err := json.Marshal(awarenessMessage{Sender: r.host.relaySender(), Room: room, Query: true})
	if err != nil {
		r.host.log().Error("dispatch: encode a document room's awareness query", "room", room, "error", err)
		return
	}
	r.sends.Go(func() {
		ctx, cancel := r.host.relayClock().WithTimeout(context.Background(), roomSyncSendTimeout)
		defer cancel()
		if err := r.host.notifyAwareness(ctx, string(payload)); err != nil {
			r.host.log().Warn("dispatch: ask the other processes for a document room's awareness", "room", room, "error", err)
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
	if !r.host.holdsRoomForReaders(message.Room) {
		return
	}
	entries, err := decodeAwarenessEntries(update)
	if err != nil {
		r.host.log().Debug("dispatch: drop an awareness notification the relay cannot read", "room", message.Room, "error", err)
		return
	}
	defer r.mark(message.Room, entries, -1)
	r.mark(message.Room, entries, 1)
	err = r.host.injectAwareness(ctx, message.Room, update)
	if err != nil && !errors.Is(err, context.Canceled) {
		r.host.log().Debug("dispatch: apply another process's awareness to a document room", "room", message.Room, "error", err)
	}
	if aw, resident := r.host.roomAwareness(message.Room); resident {
		reclaimAwarenessSlots(r.host.log(), message.Room, aw)
	}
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

func (s *Service) holdsRoomForReaders(room string) bool {
	return s.hasLocalConnection(room) && s.roomHeld(room)
}

var _ awarenessHost = (*Service)(nil)

func (s *Service) roomAwareness(room string) (*awareness.Awareness, bool) {
	return s.srv.GetAwareness(room)
}

func (s *Service) injectAwareness(ctx context.Context, room string, update []byte) error {
	return s.srv.Inject(ctx, cluster.Inbound{Room: room, Kind: cluster.KindAwareness, Data: update})
}

func (s *Service) notifyAwareness(ctx context.Context, payload string) error {
	return s.roomSyncSender.Notify(ctx, documentAwarenessChannel, payload)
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
