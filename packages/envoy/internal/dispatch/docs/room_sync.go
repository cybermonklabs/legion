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

// ListenerApplicationPrefix and roomSyncSenderApplicationPrefix begin the application_name of a
// process's shared LISTEN connection (its pglisten.Hub, which cmd/dispatch dials under this
// prefix and Service.ProcessID) and of its NOTIFY sender; each is followed by the process's id.
// The membership query matches the listener's prefix, space included, so the sender
// ("dispatch-sender ...") is never counted as a member. Postgres truncates an application_name
// past 63 bytes; the listener's, a 36-byte uuid included, is 54, and the sender's 52.
const (
	ListenerApplicationPrefix       = "dispatch-listener "
	roomSyncSenderApplicationPrefix = "dispatch-sender "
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

// ProcessID is this process's id among the envoy-dispatch processes on its database, minted once
// when the service is built. cmd/dispatch names the process's listener connection with it, after
// ListenerApplicationPrefix, which is what makes the process a member (roomSyncMembers).
func (s *Service) ProcessID() string {
	return s.processID
}

// RegisterRoomSync registers every room-sync channel on hub, the process's one shared listener,
// and returns run, which runs the handlers off it. hub must not be running yet (pglisten.Hub
// takes no registration once Run starts). run does the handlers' work until ctx ends and returns
// once every one of them has stopped; the caller runs it beside hub.Run. Notifications the hub
// hears before run starts wait on their lanes for it. It is per-process by design: it serves the
// rooms resident in this process, and the hub's connection is this process's membership
// (roomSyncMembers).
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
}

func newRoomSyncSender(service *Service) *roomSyncSender {
	name := roomSyncSenderApplicationPrefix + service.processID
	return &roomSyncSender{
		dial: func(ctx context.Context) (*pgx.Conn, error) {
			return service.store.Pool.Dedicated(ctx, name)
		},
		turn: make(chan struct{}, 1),
	}
}

// Notify sends payload on channel through the sender's connection. A send that fails on a
// connection an earlier send opened is sent once more on a new one: that connection may have
// died while idle, and the error is the first anyone hears of it. A refusal from Postgres itself
// (a payload over its limit) keeps the connection and is not retried.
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

func announceDocumentHead(room, head, process string) string {
	return `pg_notify('` + documentHeadChannel + `', json_build_object('r', ` + room + `, 'v', ` + head + `, 'p', ` + process + `)::text), ` +
		`pg_notify('` + documentChangedChannel + `', ` + room + `)`
}

var announceDocumentChangeStatement = `select ` + announceDocumentHead(
	"$2::text", "(select coalesce(max(version), 0) from doc_updates where artifact_id = $1 and version >= "+historyFloor+")", "$3::text")

func announceDocumentChange(ctx context.Context, tx pgx.Tx, room, processID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		queueAnnounceDocumentChange(b, room, processID)
		return nil
	})
}

func queueAnnounceDocumentChange(b *store.WriteBatch, room, processID string) {
	b.Queue("announce the document's change", announceDocumentChangeStatement, room, room, processID)
}

const announceDocumentRemovedStatement = `select pg_notify('` + documentRemovedChannel + `', $1::text)`

// AnnounceDocumentRemoved tells every envoy-dispatch process to close its room of artifactID, the
// document whose row tx deletes (api's removeArtifact, the removal of an untouched document) or
// that tx just retired (RetireDocument), whose mark keeps its row and refuses its socket. The
// removal's transaction is package api's, so this is the seam it sends through: a package
// function taking that transaction, as other document work a route runs inside its own
// transaction is (MoveApprovalAsk, WriteAskResolution, RecordTaskProgress). It needs no room and
// no state of this process, which is what the API interface's methods are for. The notification
// is a write (write): queued on ctx's ledger when the caller joined one, so it goes in the
// transaction's write phase in the order the caller made it, beside the removal's own writes.
//
// Inside that transaction, for the first of the two reasons announceDocumentChange gives:
// Postgres delivers a notification only if the transaction that sent it commits, so a removal
// refused, or one whose commit failed, closes nobody's room - nothing announces the removal of a
// document whose row is still live.
//
// The removing process hears its own announcement, and that is wanted rather than merely
// tolerated: it needs no process id in the payload and no filter, and the removal closes its own
// room after the commit anyway (Service.Evict), which is the ordering the person at that process
// is owed. Whichever close runs second finds the name holding no room and closes nothing.
func AnnounceDocumentRemoved(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return writeExec(ctx, tx, "announce the document's removal", announceDocumentRemovedStatement, artifactID)
}
