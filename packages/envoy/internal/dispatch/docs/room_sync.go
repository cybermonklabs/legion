package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const documentAwarenessChannel = "dispatch_doc_awareness"

const roomSyncLaneLimit = 1_024

type roomSyncHandler struct {
	channels   []roomSyncChannel
	overflowed func()
	nextWake   func() time.Duration
	woke       func(ctx context.Context)
	attach     func(lane *roomSyncLane)
}

type roomSyncChannel struct {
	name     string
	notified func(ctx context.Context, payload string)
}

type roomSync struct {
	service   *Service
	awareness func(ctx context.Context, payload string)
}

func newRoomSync(service *Service) *roomSync {
	return &roomSync{service: service, awareness: func(ctx context.Context, payload string) {
		relay := service.awarenessRelay
		var message awarenessMessage
		if err := json.Unmarshal([]byte(payload), &message); err == nil && message.Room != "" && message.Sender != relay.host.relaySender() && message.Outage {
			relay.hearOutage(message.Room)
		}
		relay.received(ctx, payload)
	}}
}

func (s *Service) ProcessID() string {
	return s.processID
}

func (s *Service) RegisterRoomSync(hub *pglisten.Hub) (run func(ctx context.Context)) {
	return newRoomSync(s).register(hub)
}

func (r *roomSync) handlers() (handlers struct{ catchUps, awareness roomSyncHandler }) {
	catchUps := r.service.catchUps
	handlers.catchUps = roomSyncHandler{
		overflowed: r.service.Reread,
		nextWake:   catchUps.wakeIn,
		woke:       catchUps.woke,
		attach:     catchUps.attach,
	}
	handlers.awareness = roomSyncHandler{channels: []roomSyncChannel{{name: documentAwarenessChannel, notified: r.awarenessNotified}}}
	return handlers
}

func (r *roomSync) awarenessNotified(ctx context.Context, notification string) {
	body, ok := openPostgresAwareness(r.service.roomSeal, notification, r.service.clock.Now())
	if !ok {
		r.service.log().Debug("dispatch: drop an awareness notification that no process of this deployment sealed within the last minute")
		return
	}
	r.awareness(ctx, body)
}

func (r *roomSync) connected() {
	r.service.hooks.countListenStand()
	r.service.Reread()
}

func (r *roomSync) heard(lane *roomSyncLane, channel roomSyncChannel) func(payload string) {
	return func(payload string) {
		if r.service.roomFaults.DropsLegacy(channel.name) {
			return
		}
		if !lane.push(func(ctx context.Context) { channel.notified(ctx, payload) }) {
			r.service.dropRoomSync(channel.name, 1)
		}
	}
}

func (r *roomSync) register(hub *pglisten.Hub) (run func(ctx context.Context)) {
	handlers := r.handlers()
	catchUps, awareness := newRoomSyncLane(handlers.catchUps), newRoomSyncLane(handlers.awareness)
	for _, lane := range []*roomSyncLane{catchUps, awareness} {
		handler := lane.handler
		for _, channel := range handler.channels {
			hub.Handle(channel.name, r.heard(lane, channel))
		}
		if handler.attach != nil {
			handler.attach(lane)
		}
	}
	hub.OnConnected(r.connected)
	reread := r.service.roomReread.start()
	return func(ctx context.Context) {
		var running sync.WaitGroup
		running.Go(func() { catchUps.run(poolguard.ForConcurrentWorker(ctx)) })
		running.Go(func() { awareness.run(poolguard.ForConcurrentWorker(ctx)) })
		running.Go(func() { reread(poolguard.ForConcurrentWorker(ctx)) })
		running.Go(func() { r.runRoomBus(ctx) })
		running.Go(func() { r.watchRoomBus(ctx) })
		running.Wait()
	}
}

func (r *roomSync) runRoomBus(ctx context.Context) {
	if err := r.service.roomBus.Run(ctx, r.service); err != nil {
		r.service.log().Error("dispatch: receive on the room bus; this process's document rooms follow the stored state by the reread alone", "error", err)
	}
}

func (r *roomSync) watchRoomBus(ctx context.Context) {
	bus := r.service.roomBus
	changed := bus.ConnectionChanged()
	for {
		var renewal <-chan time.Time
		stop := func() bool { return true }
		if changed != nil && !bus.Connected() && r.service.awarenessOutageRenewalEnabled() {
			timer := r.service.clock.NewTimer(awarenessOutageRenewal)
			renewal, stop = timer.C(), timer.Stop
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-renewal:
		}
		stop()
		if ctx.Err() != nil {
			return
		}
		changed = bus.ConnectionChanged()
		r.service.roomBusConnectionChanged()
	}
}

type roomSyncLane struct {
	handler roomSyncHandler
	mu      sync.Mutex
	queue   []func(context.Context)
	dropped bool
	ready   chan struct{}
}

func newRoomSyncLane(handler roomSyncHandler) *roomSyncLane {
	return &roomSyncLane{handler: handler, ready: make(chan struct{}, 1)}
}

func (l *roomSyncLane) push(work func(context.Context)) (queued bool) {
	l.mu.Lock()
	queued = len(l.queue) < roomSyncLaneLimit
	if queued {
		l.queue = append(l.queue, work)
	} else {
		l.dropped = true
	}
	l.mu.Unlock()
	if queued {
		l.signal()
	}
	return queued
}

func (l *roomSyncLane) signal() {
	select {
	case l.ready <- struct{}{}:
	default:
	}
}

func (l *roomSyncLane) takeDropped() (dropped bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dropped, l.dropped = l.dropped, false
	return dropped
}

func (l *roomSyncLane) pop() func(context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue) == 0 {
		return nil
	}
	work := l.queue[0]
	l.queue[0] = nil
	l.queue = l.queue[1:]
	return work
}

func (l *roomSyncLane) run(ctx context.Context) {
	for ctx.Err() == nil {
		var wait time.Duration
		if l.handler.nextWake != nil && l.handler.woke != nil {
			wait = l.handler.nextWake()
			if wait < 0 {
				l.handler.woke(ctx)
				continue
			}
		}
		if work := l.pop(); work != nil {
			work(ctx)
			continue
		}
		if l.takeDropped() && l.handler.overflowed != nil {
			l.handler.overflowed()
		}
		var timer *time.Timer
		var wake <-chan time.Time
		if wait > 0 {
			timer = time.NewTimer(wait)
			wake = timer.C
		}
		select {
		case <-ctx.Done():
		case <-l.ready:
		case <-wake:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func roomSyncDelay(now, deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return 0
	}
	if wait := deadline.Sub(now); wait > 0 {
		return wait
	}
	return -time.Nanosecond
}

const (
	// roomSyncPayloadLimit is the longest payload that Postgres takes in a notification.
	roomSyncPayloadLimit = 7_999
	roomSyncSendTimeout  = 2 * time.Second
)

func (s *Service) notifyPostgresAwareness(ctx context.Context, body string) error {
	if s.roomSeal == nil {
		s.unsealed.Do(func() {
			s.log().Warn("dispatch: no key seals the document rooms' awareness for Postgres, so none is sent there; the other processes show no cursor of this one while the room bus is down")
		})
		return nil
	}
	sealed, err := postgresAwareness(s.roomSeal, body, s.clock.Now())
	if err != nil {
		return err
	}
	if _, err := s.store.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentAwarenessChannel, sealed); err != nil {
		return fmt.Errorf("notify %s: %w", documentAwarenessChannel, err)
	}
	s.metered.syncSends.Inc([2]string{"channel", documentAwarenessChannel})
	return nil
}

const writeRoomStateWhat = "write the document's room state"

const announceDocumentReplacementStatement = `
	insert into doc_room_state (artifact_id, generation, head) values ($1, 1, $2::bigint)
	on conflict (artifact_id) do update set generation = doc_room_state.generation + 1, head = excluded.head
	returning generation`

func announceDocumentReplacement(ctx context.Context, tx pgx.Tx, room string, head int64) (generation int64, err error) {
	err = write(ctx, tx, func(b *store.WriteBatch) error {
		queueAnnounceDocumentReplacement(b, room, head).QueryRow(func(row pgx.Row) error {
			return row.Scan(&generation)
		})
		return nil
	})
	return generation, err
}

func queueAnnounceDocumentReplacement(b *store.WriteBatch, room string, head int64) store.Queued {
	return b.Queue(writeRoomStateWhat+" of the replaced history", announceDocumentReplacementStatement, room, head)
}

const announceDocumentRemovedStatement = `
	with stale as (
		delete from doc_room_state
		where removed and removed_at < now() - interval '1 day' and artifact_id <> $1::uuid
	)
	insert into doc_room_state (artifact_id, removed, removed_at) values ($1::uuid, true, now())
	on conflict (artifact_id) do update set removed = true, removed_at = now()`

func (l *Ledger) knows(tx pgx.Tx) bool {
	if l.writes == nil {
		return l.tx == tx || l.ownTx
	}
	return l.tx == tx || l.writes.Tx() == tx
}
