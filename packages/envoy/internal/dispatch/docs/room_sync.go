package docs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const documentAwarenessChannel = "dispatch_doc_awareness"

const roomSyncLaneLimit = 1_024

type roomSyncHandler struct {
	overflowed func()
	nextWake   func() time.Duration
	woke       func(ctx context.Context)
}

type roomSync struct {
	service   *Service
	awareness func(ctx context.Context, payload string)
}

func newRoomSync(service *Service) *roomSync {
	return &roomSync{service: service, awareness: service.awarenessRelay.receivedOnPostgres}
}

func (s *Service) ProcessID() string {
	return s.processID
}

func (s *Service) RegisterRoomSync(hub *pglisten.Hub) (run func(ctx context.Context)) {
	return newRoomSync(s).register(hub)
}

func (r *roomSync) catchUpLane() *roomSyncLane {
	catchUps := r.service.catchUps
	lane := newRoomSyncLane(roomSyncHandler{overflowed: r.service.Reread, nextWake: catchUps.wakeIn, woke: catchUps.woke})
	catchUps.attach(lane)
	return lane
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

func (r *roomSync) register(hub *pglisten.Hub) (run func(ctx context.Context)) {
	catchUps, awareness := r.catchUpLane(), newRoomSyncLane(roomSyncHandler{})
	hub.Handle(documentAwarenessChannel, r.service.roomFaults.AroundLegacy(documentAwarenessChannel, func(payload string) {
		if !awareness.push(func(ctx context.Context) { r.awarenessNotified(ctx, payload) }) {
			r.service.dropRoomSync(documentAwarenessChannel, 1)
		}
	}))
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
	connection := bus.Connection()
	for {
		var again <-chan time.Time
		stop := func() bool { return true }
		if wait := r.lookAgainAfter(connection); changed != nil && wait > 0 {
			timer := r.service.clock.NewTimer(wait)
			again, stop = timer.C(), timer.Stop
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-again:
		}
		stop()
		if ctx.Err() != nil {
			return
		}
		changed = bus.ConnectionChanged()
		if connection = bus.Connection(); connection != envoybus.RoomRenewing {
			r.service.roomBusConnectionChanged()
		}
	}
}

func (r *roomSync) lookAgainAfter(connection envoybus.RoomConnection) time.Duration {
	switch {
	case connection == envoybus.RoomRenewing:
		return envoybus.RoomRenewalLimit
	case connection == envoybus.RoomCut:
		return r.service.roomFaults.OutageRenewal(r.service.awarenessRelay.outageTimes.renewal)
	default:
		return 0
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
		if work := l.pop(); work != nil {
			work(ctx)
			continue
		}
		if l.takeDropped() && l.handler.overflowed != nil {
			l.handler.overflowed()
		}
		var timer *time.Timer
		var wake <-chan time.Time
		if l.handler.nextWake != nil && l.handler.woke != nil {
			if wait := l.handler.nextWake(); wait > 0 {
				timer = time.NewTimer(wait)
				wake = timer.C
			}
		}
		select {
		case <-ctx.Done():
		case <-l.ready:
		case <-wake:
			l.handler.woke(ctx)
		}
		if timer != nil {
			timer.Stop()
		}
	}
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
	on conflict (artifact_id) do update set generation = doc_room_state.generation + 1, head = excluded.head,
		move_checkpoint = null, move_checkpoint_head = null, move_generation = null,
		move_deletes = null, move_correspondence = null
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
	on conflict (artifact_id) do update set removed = true, removed_at = now(),
		move_checkpoint = null, move_checkpoint_head = null, move_generation = null,
		move_deletes = null, move_correspondence = null`

func (l *Ledger) knows(tx pgx.Tx) bool {
	if l.writes == nil {
		return l.tx == tx || l.ownTx
	}
	return l.tx == tx || l.writes.Tx() == tx
}
