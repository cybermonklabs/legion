package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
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
	// nextWake returns zero with no pending wake and a negative duration once it is due.
	nextWake func() time.Duration
	woke     func(ctx context.Context)
	attach   func(lane *roomSyncLane)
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
	issues := issueRoomSync{service: r.service}
	removals := removedRoomCloser{service: r.service}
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
		issues.handler(),
		{
			channels:  []roomSyncChannel{{name: documentRemovedChannel, notified: removals.notified}},
			connected: removals.recheck,
			nextWake:  removals.wakeIn,
			woke:      removals.woke,
			attach:    func(lane *roomSyncLane) { removals.lane = lane },
		},
		{channels: []roomSyncChannel{{name: documentQueryChannel, notified: r.service.roomQueries.query}}},
		{channels: []roomSyncChannel{{name: documentAnswerChannel, notified: r.service.roomQueries.answer}}},
	}
}

var removedRoomBackoff = retry.Backoff{Base: time.Second, Cap: 30 * time.Second}

type removedRoomRetry struct {
	doc   weak.Pointer[crdt.Doc]
	delay time.Duration
	due   time.Time
}

type removedRoomCloser struct {
	service      *Service
	lane         *roomSyncLane
	pending      map[string]removedRoomRetry
	recheckDue   time.Time
	recheckDelay time.Duration
}

func (r *removedRoomCloser) recheck(ctx context.Context) {
	rooms, err := r.service.residentRemovedRooms(ctx)
	r.recheckDue = time.Time{}
	if ctx.Err() == nil && roomRemovalTimedOut(err) {
		r.recheckDelay = removedRoomBackoff.Next(r.recheckDelay)
		r.recheckDue = time.Now().Add(r.recheckDelay)
		return
	}
	r.recheckDelay = 0
	r.lane.sweepRooms(ctx, rooms, r.notified, nil, false)
}

func (r *removedRoomCloser) notified(ctx context.Context, room string) {
	doc := r.service.srv.GetDoc(room)
	if pending, ok := r.pending[room]; ok && pending.doc.Value() == doc && doc != nil {
		return
	}
	r.close(ctx, room, doc, 0)
}

func (r *removedRoomCloser) close(ctx context.Context, room string, doc *crdt.Doc, previous time.Duration) {
	delete(r.pending, room)
	err := r.service.closeDeletedRoom(ctx, room, doc)
	if err == nil || ctx.Err() != nil {
		return
	}
	r.service.log().Error("dispatch: close the editor room of a removed document", "artifact", room, "error", err)
	if doc == nil || r.service.srv.GetDoc(room) != doc {
		return
	}
	if !roomRemovalTimedOut(err) {
		return
	}
	delay := removedRoomBackoff.Next(previous)
	if r.pending == nil {
		r.pending = make(map[string]removedRoomRetry)
	}
	r.pending[room] = removedRoomRetry{doc: weak.Make(doc), delay: delay, due: time.Now().Add(delay)}
}

func roomRemovalTimedOut(err error) bool {
	return err != nil && (errors.Is(err, context.DeadlineExceeded) || store.ReadSQLState(err).Is("55P03", "57014", "25P04"))
}

func (r *removedRoomCloser) earliestRetry() (string, removedRoomRetry) {
	var room string
	earliest := removedRoomRetry{due: r.recheckDue}
	for id, pending := range r.pending {
		if earliest.due.IsZero() || pending.due.Before(earliest.due) {
			room, earliest = id, pending
		}
	}
	return room, earliest
}

func (r *removedRoomCloser) wakeIn() time.Duration {
	_, pending := r.earliestRetry()
	return roomSyncDelay(time.Now(), pending.due)
}

func (r *removedRoomCloser) woke(ctx context.Context) {
	room, pending := r.earliestRetry()
	if pending.due.IsZero() || pending.due.After(time.Now()) {
		return
	}
	if room == "" {
		r.recheck(ctx)
		return
	}
	r.close(ctx, room, pending.doc.Value(), pending.delay)
}

func (r *roomSync) connected(ctx context.Context) {
	r.service.catchUps.sweep(ctx, r.listening)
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
		if handler.connected != nil {
			hub.OnConnected(lane.pushConnected)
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
	handler       roomSyncHandler
	mu            sync.Mutex
	queue         []func(context.Context)
	connectQueued bool
	ready         chan struct{}
	sweep         *roomSweep
}

func newRoomSyncLane(handler roomSyncHandler) *roomSyncLane {
	return &roomSyncLane{handler: handler, ready: make(chan struct{}, 1)}
}

func (l *roomSyncLane) push(work func(context.Context)) {
	l.mu.Lock()
	l.queue = append(l.queue, work)
	l.mu.Unlock()
	l.wake()
}

func (l *roomSyncLane) pushConnected() {
	l.mu.Lock()
	if l.connectQueued {
		l.mu.Unlock()
		return
	}
	l.connectQueued = true
	l.queue = append(l.queue, l.runConnected)
	l.mu.Unlock()
	l.wake()
}

func (l *roomSyncLane) runConnected(ctx context.Context) {
	l.mu.Lock()
	l.connectQueued = false
	l.mu.Unlock()
	l.handler.connected(ctx)
}

func (l *roomSyncLane) wake() {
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
	if len(l.queue) == 1 {
		l.queue = l.queue[:0]
	} else {
		l.queue = l.queue[1:]
	}
	return work
}

type roomSweep struct {
	rooms   []string
	pending map[string]struct{}
	visit   func(context.Context, string)
	done    func()
	turn    func(context.Context)
}

func (l *roomSyncLane) sweepRooms(ctx context.Context, rooms []string, visit func(context.Context, string), done func(), immediate bool) {
	if l.sweep == nil && len(rooms) == 0 {
		if done != nil {
			done()
		}
		return
	}
	sweep := l.sweep
	start := sweep == nil
	if start {
		sweep = &roomSweep{
			rooms:   make([]string, 0, len(rooms)),
			pending: make(map[string]struct{}, len(rooms)),
			visit:   visit,
			done:    done,
			turn:    l.sweepRoom,
		}
		l.sweep = sweep
	}
	for _, room := range rooms {
		if _, queued := sweep.pending[room]; !queued {
			sweep.rooms = append(sweep.rooms, room)
			sweep.pending[room] = struct{}{}
		}
	}
	if start {
		if immediate {
			l.sweepRoom(ctx)
		} else {
			l.push(sweep.turn)
		}
	}
}

func (l *roomSyncLane) sweepRoom(ctx context.Context) {
	sweep := l.sweep
	room := sweep.rooms[0]
	sweep.rooms[0] = ""
	sweep.rooms = sweep.rooms[1:]
	delete(sweep.pending, room)
	sweep.visit(ctx, room)
	if ctx.Err() == nil && len(sweep.rooms) != 0 {
		l.push(sweep.turn)
		return
	}
	l.sweep = nil
	if ctx.Err() == nil && sweep.done != nil {
		sweep.done()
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
