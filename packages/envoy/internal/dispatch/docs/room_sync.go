package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const documentHeadChannel = "dispatch_doc_head"

const documentChangedChannel = "dispatch_doc_changed"

const (
	documentAwarenessChannel = "dispatch_doc_awareness"
	issueOpenChangedChannel  = "dispatch_issue_open_changed"
	documentRemovedChannel   = "dispatch_doc_removed"
	documentQueryChannel     = "dispatch_doc_query"
	documentAnswerChannel    = "dispatch_doc_answer"
)

const awarenessOutageRenewal = 15 * time.Second

const (
	ListenerApplicationPrefix       = store.ListenerApplicationPrefix
	roomSyncSenderApplicationPrefix = store.RoomSyncSenderApplicationPrefix
)

const roomSyncMembership = `from pg_stat_activity
	where datname = current_database() and application_name like '` + ListenerApplicationPrefix + `%'`

const roomSyncMembersStatement = `
	select application_name ` + roomSyncMembership + `
	order by application_name`

func roomSyncMembers(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, roomSyncMembersStatement)
	if err != nil {
		return nil, fmt.Errorf("read the room-sync members: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the room-sync members: %w", err)
	}
	return roomSyncMemberIDs(names), nil
}

func roomSyncMemberIDs(names []string) []string {
	members := make([]string, 0, len(names))
	for _, name := range names {
		members = append(members, strings.TrimPrefix(name, ListenerApplicationPrefix))
	}
	return members
}

const (
	roomSyncLaneLimit      = 1_024
	roomSyncQueryLaneLimit = 256
)

type roomSyncHandler struct {
	channels   []roomSyncChannel
	limit      int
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
	listening func()
}

func newRoomSync(service *Service) *roomSync {
	return &roomSync{service: service, awareness: service.awarenessRelay.received}
}

func (s *Service) ProcessID() string {
	return s.processID
}

func (s *Service) RegisterRoomSync(hub *pglisten.Hub) (run func(ctx context.Context)) {
	return newRoomSync(s).register(hub)
}

func (r *roomSync) handlers() []roomSyncHandler {
	catchUps, reread := r.service.catchUps, r.service.Reread
	return []roomSyncHandler{
		{
			channels: []roomSyncChannel{
				{name: documentHeadChannel, notified: catchUps.headNotified},
				{name: documentChangedChannel, notified: catchUps.changed},
			},
			overflowed: reread,
			nextWake:   catchUps.wakeIn,
			woke:       catchUps.woke,
			attach:     catchUps.attach,
		},
		{channels: []roomSyncChannel{{name: documentAwarenessChannel, notified: r.awareness}}},
		{
			channels:   []roomSyncChannel{{name: issueOpenChangedChannel, notified: r.issueOpenChanged}},
			overflowed: reread,
		},
		{
			channels:   []roomSyncChannel{{name: documentRemovedChannel, notified: r.documentRemoved}},
			overflowed: reread,
		},
		{
			channels: []roomSyncChannel{{name: documentQueryChannel, notified: r.service.roomQueries.query}},
			limit:    roomSyncQueryLaneLimit,
		},
	}
}

func (r *roomSync) issueOpenChanged(ctx context.Context, issue string) {
	r.service.Signalled(ctx, roombus.Signal{Change: roombus.ChangeIssue, Issue: issue})
}

func (r *roomSync) documentRemoved(ctx context.Context, room string) {
	r.service.Signalled(ctx, roombus.Signal{Change: roombus.ChangeRemoved, Room: room})
}

func (r *roomSync) connected() {
	r.service.hooks.countListenStand()
	r.service.Reread()
	if r.listening != nil {
		r.listening()
	}
}

func (r *roomSync) heard(lane *roomSyncLane, channel roomSyncChannel) func(payload string) {
	return func(payload string) {
		if r.service.roomFaults.DropsLegacy(channel.name) {
			return
		}
		if !lane.push(func(ctx context.Context) { channel.notified(ctx, payload) }) {
			r.service.metered.syncDrops.Inc([2]string{"channel", channel.name})
		}
	}
}

func (r *roomSync) register(hub *pglisten.Hub) (run func(ctx context.Context)) {
	handlers := r.handlers()
	lanes := make([]*roomSyncLane, 0, len(handlers))
	for _, handler := range handlers {
		lane := newRoomSyncLane(handler)
		lanes = append(lanes, lane)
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
		for _, lane := range lanes {
			running.Go(func() { lane.run(poolguard.ForConcurrentWorker(ctx)) })
		}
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
		if changed != nil && !bus.Connected() {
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
	handler.limit = cmp.Or(handler.limit, roomSyncLaneLimit)
	return &roomSyncLane{handler: handler, ready: make(chan struct{}, 1)}
}

func (l *roomSyncLane) push(work func(context.Context)) (queued bool) {
	l.mu.Lock()
	queued = len(l.queue) < l.handler.limit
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

var errRoomSyncSenderClosed = errors.New("the room-sync sender is closed")

const (
	roomSyncPayloadLimit = 7_900
	roomSyncSendTimeout  = 2 * time.Second
)

type roomSyncSender struct {
	dial   func(ctx context.Context) (*pgx.Conn, error)
	turn   chan struct{}
	conn   *pgx.Conn
	closed bool
	sent   *metrics.Counter
}

func newRoomSyncSender(service *Service) *roomSyncSender {
	name := roomSyncSenderApplicationPrefix + service.processID
	return &roomSyncSender{
		dial: func(ctx context.Context) (*pgx.Conn, error) {
			return service.store.Pool.Dedicated(ctx, name)
		},
		turn: make(chan struct{}, 1),
		sent: service.metered.syncSends,
	}
}

func (s *roomSyncSender) Notify(ctx context.Context, channel, payload string) error {
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.turn }()
	if s.closed {
		return errRoomSyncSenderClosed
	}
	reused := s.conn != nil
	err := s.send(ctx, channel, payload)
	if err != nil && reused && s.conn == nil && ctx.Err() == nil {
		err = s.send(ctx, channel, payload)
	}
	if err == nil {
		countRoomSyncSends(s.sent, channel, 1)
	}
	return err
}

func (s *roomSyncSender) send(ctx context.Context, channel, payload string) error {
	if s.conn == nil {
		conn, err := s.dial(ctx)
		if err != nil {
			return fmt.Errorf("open the room-sync sender's connection: %w", err)
		}
		s.conn = conn
	}
	if err := runBackgroundTx(ctx, "notify "+channel, s.conn.Begin, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, channel, payload)
		return err
	}); err != nil {
		if !statementRefused(s.conn, err) {
			s.drop()
		}
		return fmt.Errorf("notify %s: %w", channel, err)
	}
	return nil
}

func statementRefused(conn *pgx.Conn, err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Severity == "ERROR" && !conn.IsClosed()
}

func (s *roomSyncSender) drop() {
	if s.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pglisten.DefaultPingTimeout)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

func (s *roomSyncSender) close() {
	s.turn <- struct{}{}
	defer func() { <-s.turn }()
	s.closed = true
	s.drop()
}

func announceDocumentHead(room, head, process, generation string) string {
	return `pg_notify('` + documentHeadChannel + `', json_build_object(` +
		`'r', ` + room + `, 'v', ` + head + `, 'p', ` + process + `, 'g', ` + generation + `)::text), ` +
		`pg_notify('` + documentChangedChannel + `', ` + room + `)`
}

const writeRoomStateWhat = "write the document's room state"

var announceDocumentReplacementStatement = `
	with state as (
		insert into doc_room_state (artifact_id, generation, head) values ($1, 1, $4::bigint)
		on conflict (artifact_id) do update set generation = doc_room_state.generation + 1, head = excluded.head
		returning generation, head
	)
	select ` + announceDocumentHead("$2::text", "state.head", "$3::text", "state.generation") + `, state.generation
	from state`

func announceDocumentReplacement(ctx context.Context, tx pgx.Tx, room string, head int64, processID string) (generation int64, err error) {
	err = write(ctx, tx, func(b *store.WriteBatch) error {
		queueAnnounceDocumentReplacement(b, room, head, processID).QueryRow(func(row pgx.Row) error {
			return row.Scan(nil, nil, &generation)
		})
		return nil
	})
	return generation, err
}

func queueAnnounceDocumentReplacement(b *store.WriteBatch, room string, head int64, processID string) store.Queued {
	return b.Queue(writeRoomStateWhat+" and announce the replaced history",
		announceDocumentReplacementStatement, room, room, processID, head)
}

var announceRoomStateStatement = `
	select ` + announceDocumentHead("$2::text", "state.head", "$3::text", "state.generation") + `
	from doc_room_state as state where state.artifact_id = $1`

func announceRoomState(ctx context.Context, tx pgx.Tx, room, processID string) error {
	return writeExec(ctx, tx, "announce the document's room state", announceRoomStateStatement, room, room, processID)
}

const announceDocumentRemovedStatement = `
	with state as (
		insert into doc_room_state (artifact_id, removed, removed_at) values ($2::uuid, true, now())
		on conflict (artifact_id) do update set removed = true, removed_at = now()
	), stale as (
		delete from doc_room_state
		where removed and removed_at < now() - interval '1 day' and artifact_id <> $2::uuid
	)
	select pg_notify('` + documentRemovedChannel + `', $1::text)`

const announceDocumentRetiredStatement = `select pg_notify('` + documentRemovedChannel + `', $1::text)`

func (l *Ledger) knows(tx pgx.Tx) bool {
	if l.writes == nil {
		return l.tx == tx || l.ownTx
	}
	return l.tx == tx || l.writes.Tx() == tx
}

func (p *PgVersioned) countDocumentChange() {
	counter := p.roomSyncSends.Load()
	countRoomSyncSends(counter, documentHeadChannel, 1)
	countRoomSyncSends(counter, documentChangedChannel, 1)
}
