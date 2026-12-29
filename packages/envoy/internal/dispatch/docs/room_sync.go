package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

type roomSyncHandler struct {
	channels  []roomSyncChannel
	connected func(ctx context.Context)
	nextWake  func() time.Duration
	woke      func(ctx context.Context)
	attach    func(lane *roomSyncLane)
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
	catchUps := r.service.catchUps
	return []roomSyncHandler{
		{
			channels: []roomSyncChannel{
				{name: documentHeadChannel, notified: catchUps.headNotified},
				{name: documentChangedChannel, notified: catchUps.changed},
			},
			connected: r.connected,
			nextWake:  catchUps.wakeIn,
			woke:      catchUps.woke,
			attach:    catchUps.attach,
		},
		{channels: []roomSyncChannel{{name: documentAwarenessChannel, notified: r.awareness}}},
		{
			channels:  []roomSyncChannel{{name: issueOpenChangedChannel, notified: r.service.issueOpenChanged}},
			connected: r.service.recheckResidentIssues,
		},
		{
			channels:  []roomSyncChannel{{name: documentRemovedChannel, notified: r.service.documentRemoved}},
			connected: r.service.recheckRemovedRooms,
		},
		{
			channels:  []roomSyncChannel{{name: documentFoldedChannel, notified: r.service.foldNotified}},
			connected: r.service.reviseRoomCharges,
		},
		{channels: []roomSyncChannel{{name: documentQueryChannel, notified: r.service.roomQueries.query}}},
		{channels: []roomSyncChannel{{name: documentAnswerChannel, notified: r.service.roomQueries.answer}}},
	}
}

func (r *roomSync) connected(ctx context.Context) {
	r.service.catchUps.sweep(ctx)
	if r.listening != nil {
		r.listening()
	}
}

func (r *roomSync) register(hub *pglisten.Hub) (run func(ctx context.Context)) {
	handlers := r.handlers()
	lanes := make([]*roomSyncLane, 0, len(handlers))
	for _, handler := range handlers {
		lane := newRoomSyncLane(handler)
		lanes = append(lanes, lane)
		for _, channel := range handler.channels {
			notified := channel.notified
			hub.Handle(channel.name, func(payload string) {
				lane.push(func(ctx context.Context) { notified(ctx, payload) })
			})
		}
		if connected := handler.connected; connected != nil {
			hub.OnConnected(func() { lane.push(connected) })
		}
		if handler.attach != nil {
			handler.attach(lane)
		}
	}
	return func(ctx context.Context) {
		var running sync.WaitGroup
		for _, lane := range lanes {
			laneCtx := poolguard.ForConcurrentWorker(ctx)
			running.Add(1)
			go func() {
				defer running.Done()
				lane.run(laneCtx)
			}()
		}
		running.Wait()
	}
}

type roomSyncLane struct {
	handler roomSyncHandler
	mu      sync.Mutex
	queue   []func(context.Context)
	ready   chan struct{}
}

func newRoomSyncLane(handler roomSyncHandler) *roomSyncLane {
	return &roomSyncLane{handler: handler, ready: make(chan struct{}, 1)}
}

func (l *roomSyncLane) push(work func(context.Context)) {
	l.mu.Lock()
	l.queue = append(l.queue, work)
	l.mu.Unlock()
	select {
	case l.ready <- struct{}{}:
	default:
	}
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
	if _, err := s.conn.Exec(ctx, `select pg_notify($1, $2)`, channel, payload); err != nil {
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
	select ` + announceDocumentHead("$2::text", "state.head", "$3::text", "state.generation") + `
	from state`

func announceDocumentReplacement(ctx context.Context, tx pgx.Tx, room string, head int64, processID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		queueAnnounceDocumentReplacement(b, room, head, processID)
		return nil
	})
}

func queueAnnounceDocumentReplacement(b *store.WriteBatch, room string, head int64, processID string) {
	b.Queue(writeRoomStateWhat+" and announce the replaced history",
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

func AnnounceDocumentRemoved(ctx context.Context, tx pgx.Tx, artifactID string) (RoomSyncSends, error) {
	return announceOnRemovedChannel(ctx, tx, writeRoomStateWhat+" and announce the document's removal", announceDocumentRemovedStatement, artifactID, artifactID)
}

func announceDocumentRetired(ctx context.Context, tx pgx.Tx, artifactID string) (RoomSyncSends, error) {
	return announceOnRemovedChannel(ctx, tx, "announce the document's retirement", announceDocumentRetiredStatement, artifactID)
}

func announceOnRemovedChannel(ctx context.Context, tx pgx.Tx, what, statement string, args ...any) (RoomSyncSends, error) {
	if err := writeExec(ctx, tx, what, statement, args...); err != nil {
		return RoomSyncSends{}, err
	}
	if noteRoomSyncSends(ctx, tx, documentRemovedChannel, 1) {
		return RoomSyncSends{}, nil
	}
	return RoomSyncSends{removed: 1}, nil
}

// RoomSyncSends is what a transaction no ledger knows sent to the other processes' rooms
// (AnnounceDocumentRemoved), for its writer to count once that transaction's commit has returned
// (Service.CountRoomSyncSends): Postgres delivers a transaction's notifications at its commit and
// drops them at its rollback. A ledger's commit counts the sends of the transaction it knows, so
// such a transaction is handed the zero value, which counts nothing.
type RoomSyncSends struct {
	removed int
}

// CountRoomSyncSends counts sent in the service's room-sync counter (roomMetrics.syncSends).
func (s *Service) CountRoomSyncSends(sent RoomSyncSends) {
	countRoomSyncSends(s.metered.syncSends, documentRemovedChannel, sent.removed)
}

func noteRoomSyncSends(ctx context.Context, tx pgx.Tx, channel string, n int) bool {
	ledger := ledgerFrom(ctx)
	if ledger == nil || tx == nil || !ledger.knows(tx) {
		return false
	}
	ledger.noteRoomSyncSends(channel, n)
	return true
}

func (l *Ledger) knows(tx pgx.Tx) bool {
	if l.writes == nil {
		return l.tx == tx || l.ownTx
	}
	return l.tx == tx || l.writes.Tx() == tx
}

func (l *Ledger) noteRoomSyncSends(channel string, n int) {
	if l.roomSyncSends == nil {
		l.roomSyncSends = make(map[string]int)
	}
	l.roomSyncSends[channel] += n
}

func noteDocumentChanges(ctx context.Context, tx pgx.Tx, documents int) {
	noteRoomSyncSends(ctx, tx, documentHeadChannel, documents)
	noteRoomSyncSends(ctx, tx, documentChangedChannel, documents)
}

func (p *PgVersioned) countDocumentChange() {
	counter := p.roomSyncSends.Load()
	countRoomSyncSends(counter, documentHeadChannel, 1)
	countRoomSyncSends(counter, documentChangedChannel, 1)
}
