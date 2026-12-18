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

// Room sync is how the envoy-dispatch processes on one Postgres learn of each other's document
// work. Postgres is the only channel between them (the message bus can be down while
// the server serves), so each process holds two connections of its own beside its pools:
//
//   - the process's one shared LISTEN connection (a pglisten.Hub that cmd/dispatch builds; the
//     delivery hub and the event stream relay keep listeners of their own), on which the
//     room-sync channels below are registered (Service.RegisterRoomSync). It is named in
//     pg_stat_activity as ListenerApplicationPrefix and the process's id (Service.ProcessID).
//     Holding it is what makes a process a member (roomSyncMembers): a process that dies drops
//     it with its socket, so membership needs no heartbeat and nothing to collect.
//   - one NOTIFY connection (roomSyncSender), which sends what a process announces outside a
//     transaction of its own. It is not a connection of the shared pool, so a request holding one
//     of that pool's transactions sends through it without taking a second (poolguard.ErrNestedAcquire).
//
// A document's durable change is still announced inside the transaction that made it
// (announceDocumentReplacement, appendUpdateTxClass, Ledger.announceAppends), not through the
// sender: Postgres delivers it only if that transaction commits, which is the guarantee a
// listener reading the stored rows relies on. What a process does with it is catch its own room
// of the document up to the stored head (roomCatchUps), so a room another process's write left
// behind takes that write in and stays open; only a room whose stored history was replaced under
// it is closed and reloaded.

// documentHeadChannel carries each stored change of a document to every envoy-dispatch process,
// as JSON: {"r": artifact id, "v": the head the change left, "p": the sending process's id
// (Service.ProcessID), "g": the history generation the change left} (announceDocumentHead). The
// head and the generation are the document's room state row (doc_room_state) as the announcing
// transaction left it. A process drops its own and catches its room of that document up when
// the head is past what the room holds, or the generation past the one the room loaded
// (roomCatchUps.headNotified). The builds before this one send no "g" and drop the one they
// read (encoding/json), so a payload without it is one of theirs.
const documentHeadChannel = "dispatch_doc_head"

// documentChangedChannel carries the bare artifact id of a document whose stored history has just
// changed, which is what the builds before documentHeadChannel send and read; every change is
// still announced on it too, beside its documentHeadChannel twin, so those builds keep hearing
// this one's during a roll. A bare notification that is not the twin of this process's own head
// announcement wakes a catch-up (roomCatchUps.changed).
const documentChangedChannel = "dispatch_doc_changed"

const (
	// documentAwarenessChannel carries a room's awareness (cursors, presence) between processes,
	// and the queries for it; awareness_relay.go has its wire format.
	documentAwarenessChannel = "dispatch_doc_awareness"
	// issueOpenChangedChannel carries the key of an issue that was closed or reopened, sent by the
	// trigger migration 20261101181500 puts on issues.closed_at (Service.issueOpenChanged).
	issueOpenChangedChannel = "dispatch_issue_open_changed"
	// documentRemovedChannel carries the bare id of a document whose row a removal has just
	// deleted (api's removeArtifact), whose retirement has just retired it, or whose delete by an
	// earlier build has just marked it, sent inside that write's own transaction
	// (AnnounceDocumentRemoved, announceDocumentRetired), so every process closes its room of it (Service.documentRemoved).
	// It is a close, not a change: none of the three stores a version, so no head announcement
	// (documentHeadChannel) would reach a catch-up, and a catch-up of a room already at the stored
	// head closes nothing.
	documentRemovedChannel = "dispatch_doc_removed"
	// documentQueryChannel carries one process's question about a room to every other member,
	// and documentAnswerChannel each member's answer to it; room_query.go has their wire format.
	documentQueryChannel  = "dispatch_doc_query"
	documentAnswerChannel = "dispatch_doc_answer"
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

// roomSyncMembership is the from and where of every read of the members: each connection to this
// database that holds a process's shared LISTEN connection. Every Dispatch process connects as one
// database role, so each sees the others' application_name.
const roomSyncMembership = `from pg_stat_activity
	where datname = current_database() and application_name like '` + ListenerApplicationPrefix + `%'`

const roomSyncMembersStatement = `
	select application_name ` + roomSyncMembership + `
	order by application_name`

// roomSyncMembers returns the ids (Service.ProcessID) of the processes whose shared listener
// holds a connection right now, this process's own included while its hub does. It reads
// through q, so a caller inside a transaction passes that transaction and takes no second
// connection of the pool. A process whose hub is redialing is not a member until its next
// LISTEN stands.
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

// roomSyncHandler is one lane's room-sync channels and what runs their notifications. Every func
// runs on the handler's own goroutine (roomSyncLane), never on the hub's, so a handler that waits
// - on a lock, on the database - delays only its own lane's notifications, and the hub keeps
// reading and pinging the process's listener connection for every subsystem registered on it.
type roomSyncHandler struct {
	channels []roomSyncChannel
	// connected runs after each LISTEN stands, ahead of every notification that connection
	// carries; nil for a lane with nothing to catch up.
	connected func(ctx context.Context)
	// nextWake and woke are a clock on the lane's goroutine: nextWake is how long until the
	// handler next wants woke run when no notification comes first, zero for never. Both or
	// neither.
	nextWake func() time.Duration
	woke     func(ctx context.Context)
	// attach, when set, is handed the lane once it exists, for a handler that queues work of its
	// own on it (roomCatchUps.request).
	attach func(lane *roomSyncLane)
}

type roomSyncChannel struct {
	name     string
	notified func(ctx context.Context, payload string)
}

type roomSync struct {
	service *Service
	// awareness handles documentAwarenessChannel: the service's awareness relay
	// (awarenessRelay.received). The other handlers are the service's own methods, called where
	// the channel names them (handlers); this one is a field because the awareness tests wrap it
	// to see what the relay has handled.
	awareness func(ctx context.Context, payload string)
	// listening runs after each LISTEN's connected work has run (connected). Nil outside tests: a
	// test waits on it before the write whose notification it expects, since a notification sent
	// before the LISTEN reaches nobody.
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

// handlers is every channel room sync LISTENs on and what runs each one's notifications: the one
// place a channel is tied to its handler. documentHeadChannel and documentChangedChannel share
// the catch-up's lane, because the follower tells a write's bare announcement from an old build's
// by the head announcement right before it (roomCatchUps.changed). The issue-open lane re-reads
// the issue of every resident room after each LISTEN (Service.recheckResidentIssues), since a
// close or a reopen notified while the hub had no connection reached nobody. The removal lane is
// its own, because closing a room of a row that has gone (Service.documentRemoved) must not wait
// behind a catch-up reading another document's stored history; it reads the rows of this
// process's rooms after each LISTEN too (Service.recheckRemovedRooms), since a removal or a
// retirement notified while the hub had no connection reached nobody and nothing announces it
// again.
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

// connected is what runs after each LISTEN stands, on the catch-up's lane: every notification sent
// while the hub had no connection reached nobody and is never sent again, so each room this
// process has loaded is caught up (roomCatchUps.sweep). The test hook runs after it, so a test
// that waits on the hook waits for the sweep too.
func (r *roomSync) connected(ctx context.Context) {
	r.service.catchUps.sweep(ctx)
	if r.listening != nil {
		r.listening()
	}
}

// register registers every handler's channels on hub and returns what runs the lanes. Each handler
// gets a lane of its own, and what the hub calls - on its own goroutine, which must not block -
// only queues work there.
//
// Each lane runs on a context with a pool hold mark of its own (poolguard.ForConcurrentWorker). The
// pool's one-connection guard is per mark, so lanes sharing one would refuse each other: while
// the catch-up lane held a transaction or an open cursor, the issue-open lane's read of the
// issue would be taken for the same caller's second connection and refused, and the close or
// reopen it was handling would reach no room here. The caller runs this off the process's
// lifetime, outside any transaction of the shared pool, which is what a fresh mark per lane
// needs.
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

// roomSyncLane runs one handler's work in arrival order on a goroutine of its own. Its queue has
// no bound, so the hub never waits on a handler: it is as long as the notifications the handler
// has yet to reach. The catch-up's timed wake (roomSyncHandler.nextWake, woke) is this lane's own
// timer too, so no part of the catch-up runs on the hub's goroutine.
type roomSyncLane struct {
	handler roomSyncHandler
	mu      sync.Mutex
	queue   []func(context.Context)
	// ready holds a token while queue may be non-empty; push never blocks on it.
	ready chan struct{}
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
	// roomSyncPayloadLimit bounds one notification's payload sent through the sender (an
	// awareness batch, a room query's answer), under Postgres's 8000-byte NOTIFY limit with room
	// for the sender's framing.
	roomSyncPayloadLimit = 7_900
	// roomSyncSendTimeout bounds one batch's or one answer's sends, so a sender that cannot reach
	// Postgres holds neither the goroutine sending them, nor the lane answering, nor Shutdown for
	// longer.
	roomSyncSendTimeout = 2 * time.Second
)

// roomSyncSender is the process's NOTIFY connection: a dedicated connection of its own, opened at
// the first send and opened again after one fails. Sends go one at a time, in the order they take
// their turn. It never touches the shared pool, so a request inside one of that pool's
// transactions can send through it, and what it sends is delivered at once rather than at that
// transaction's commit.
type roomSyncSender struct {
	dial func(ctx context.Context) (*pgx.Conn, error)
	// turn holds a token while a send or the close owns conn; waiting for it honours the
	// caller's ctx, which a mutex would not.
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
		// The connection failed rather than Postgres refusing the send (send keeps the
		// connection for a refusal), so this is the first anyone heard of its death.
		err = s.send(ctx, channel, payload)
	}
	return err
}

// send is one attempt, on the turn's holder. A connection that fails for any reason but a refusal
// of this one statement is closed and forgotten, so the next attempt dials.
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

// statementRefused is whether err is Postgres refusing one statement on conn, which stays usable:
// an ERROR the server sent, on a connection still open. A FATAL or PANIC is the server ending the
// session (an administrator's pg_terminate_backend, a restart), and anything else is the socket.
func statementRefused(conn *pgx.Conn, err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Severity == "ERROR" && !conn.IsClosed()
}

// drop closes the connection within pglisten's ping timeout, so a half-open socket's Terminate
// cannot hold the turn.
func (s *roomSyncSender) drop() {
	if s.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pglisten.DefaultPingTimeout)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

// close closes the connection and refuses every later send. Service.Shutdown calls it once the
// rooms are drained, the last point the document service sends anything.
func (s *roomSyncSender) close() {
	s.turn <- struct{}{}
	defer func() { <-s.turn }()
	s.closed = true
	s.drop()
}

// announceDocumentHead is the select list that announces a document's stored change to every
// envoy-dispatch process, given the SQL expressions of the document's id (text), the head the
// change leaves (bigint), the sending process's id (text) and the history generation the change
// leaves (bigint): a documentHeadChannel notification whose payload is {"r": room, "v": head,
// "p": process, "g": generation}, then the bare id on documentChangedChannel, which is what the
// builds before documentHeadChannel read. Head first and bare second, in one select list, so a
// listener hears the two one after the other (Postgres delivers one transaction's notifications
// together, in the order they were sent): that is how room sync tells the bare twin of its own
// process's announcement from an old build's bare announcement (roomCatchUps.changed).
//
// The head and the generation are the document's room state row (doc_room_state) as this
// transaction leaves it, read from the write that leaves it in the same statement, so no
// listener hears a head or a generation the row does not hold.
//
// The channels are named in the statement, not passed, so the statement reads as what it is.
func announceDocumentHead(room, head, process, generation string) string {
	return `pg_notify('` + documentHeadChannel + `', json_build_object(` +
		`'r', ` + room + `, 'v', ` + head + `, 'p', ` + process + `, 'g', ` + generation + `)::text), ` +
		`pg_notify('` + documentChangedChannel + `', ` + room + `)`
}

// writeRoomStateWhat begins what every statement that writes a document's room state row is
// reported as where the database refuses it, so one log query finds every such failure whichever
// writer made it.
const writeRoomStateWhat = "write the document's room state"

// announceDocumentReplacementStatement writes the room state row of the document $1 names (the
// uuid the rows are keyed by) for a transaction that replaces its stored history - a prune's
// checkpoint, a rebuild, a history delete - and announces the row it leaves: the generation one
// above the one the row held, and $4 as the head, the version that history stands at once this
// transaction has run. A document with no row yet gets one at generation 1, since a room that
// loaded it with no row recorded generation 0 and must find itself replaced. $2 is the same id
// as text, for the notification, and $3 the sending process.
//
// The write names its own columns alone, so the columns a later change adds to the row survive
// it, and the announcement reads the head and the generation from that write's returning, in
// this one statement.
var announceDocumentReplacementStatement = `
	with state as (
		insert into doc_room_state (artifact_id, generation, head) values ($1, 1, $4::bigint)
		on conflict (artifact_id) do update set generation = doc_room_state.generation + 1, head = excluded.head
		returning generation, head
	)
	select ` + announceDocumentHead("$2::text", "state.head", "$3::text", "state.generation") + `
	from state`

// announceDocumentReplacement writes room's room state row inside tx, the transaction that
// replaced its stored history and holds the document's advisory lock (lockDocumentRoom), and
// announces the change there, with head, the version the history stands at once that transaction
// has run, and processID, the sending process. It is a prune's checkpoint's, a rebuild's and a
// deletion's write and announcement, one per transaction; an append folds both into its own
// insert rather than spending a second statement on them under that lock (appendUpdateTxClass),
// and a transaction a caller joined makes both once at its commit (Ledger.announceAppends). A
// prune's second transaction replaces nothing its first did not, so it writes no row and
// announces the one it reads (announceRoomState). A compaction and a snapshot write no row and
// announce nothing: they change neither the document's state nor its head.
//
// It goes through write, so a transaction whose writes are queued writes and announces in its
// write phase, after the writes it announces, and any other does both at once; a caller building
// that phase's batch itself queues the statement on it (queueAnnounceDocumentReplacement). The
// head is the one the caller is leaving, and the generation is read in the statement, not handed
// to it, so it is the one the row holds.
//
// Inside that transaction for two reasons. Postgres delivers a notification only if the
// transaction that sent it commits, so an append the gate refused (ErrRoomBehindHead), or one
// whose commit failed, wakes nobody's catch-up and leaves the row as it was: nothing announces a
// change the store does not hold, and no row records a generation no history took. And the lock
// orders the announcement with the history it announces - a listener that hears this and reads
// the stored rows (catchUpRoom) reads a head at or past the version this transaction wrote,
// never one before it.
//
// The announcement is a statement, not a trigger on doc_updates, and there is no queue table: a
// trigger or a table would need a migration that locks doc_updates, a table at or above 1 GiB.
// Nothing durable is wanted of it either. What a process does with it - catch up the room it
// holds - is worth nothing once that process is gone, so rows nobody would ever read back are the
// whole cost of a table.
func announceDocumentReplacement(ctx context.Context, tx pgx.Tx, room string, head int64, processID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		queueAnnounceDocumentReplacement(b, room, head, processID)
		return nil
	})
}

// queueAnnounceDocumentReplacement puts announceDocumentReplacement's statement on b, the write
// phase's batch of the transaction that made the change, after the writes it announces.
func queueAnnounceDocumentReplacement(b *store.WriteBatch, room string, head int64, processID string) {
	b.Queue(writeRoomStateWhat+" and announce the replaced history",
		announceDocumentReplacementStatement, room, room, processID, head)
}

// announceRoomStateStatement announces the room state row of the document $1 names (the uuid the
// rows are keyed by) as it stands, writing nothing: $2 is the same id as text, for the
// notification, and $3 the sending process.
var announceRoomStateStatement = `
	select ` + announceDocumentHead("$2::text", "state.head", "$3::text", "state.generation") + `
	from doc_room_state as state where state.artifact_id = $1`

// announceRoomState announces room's room state row inside tx, writing none of it: the
// announcement of a transaction that finishes a replacement an earlier transaction recorded and
// so leaves the generation and the head that one wrote. A prune's second transaction is the one
// caller (PruneAfter), and the row it reads is the one its first transaction committed.
func announceRoomState(ctx context.Context, tx pgx.Tx, room, processID string) error {
	return writeExec(ctx, tx, "announce the document's room state", announceRoomStateStatement, room, room, processID)
}

// announceDocumentRemovedStatement writes the room state row of the document a removal has just
// deleted ($2, the uuid the rows are keyed by) and announces the removal of it ($1, the same id
// as text) on documentRemovedChannel. The row keeps the generation and the head it held and reads
// removed from now on, so a process that missed the notification reads the removal from the row;
// a document with no row yet gets one at (0, 0). Keeping the pair costs nothing and loses
// nothing: an artifact id is a uuid no document takes again, and a room of a removed document is
// closed on this channel rather than by a generation.
//
// The same statement deletes every other removed row whose removal is more than a day old. The
// rows are kept for the readers that missed the notification, which a day outlives, and the
// removals are what reads them, so the cleanup runs where they do and needs no sweep. It names
// no row of its own document, so no two of the statement's writes touch one row.
//
// The channel is named in the statement, not passed, so the statement reads as what it is, as
// announceDocumentHead's are.
const announceDocumentRemovedStatement = `
	with state as (
		insert into doc_room_state (artifact_id, removed, removed_at) values ($2::uuid, true, now())
		on conflict (artifact_id) do update set removed = true, removed_at = now()
	), stale as (
		delete from doc_room_state
		where removed and removed_at < now() - interval '1 day' and artifact_id <> $2::uuid
	)
	select pg_notify('` + documentRemovedChannel + `', $1::text)`

// announceDocumentRetiredStatement announces a retirement ($1, the document's id) on the removal's
// channel and writes no room state: a retired document keeps its artifact row, which a restore
// takes out of its retirement, and its history stands, so its row stays as that history left it.
const announceDocumentRetiredStatement = `select pg_notify('` + documentRemovedChannel + `', $1::text)`

// AnnounceDocumentRemoved tells every envoy-dispatch process to close its room of artifactID, the
// document whose row tx deletes (api's removeArtifact, the removal of an untouched document), and
// marks its room state row removed (announceDocumentRemovedStatement). The removal's transaction
// is package api's, so this is the seam it sends through: a package function taking that
// transaction, as other document work a route runs inside its own transaction is
// (MoveApprovalAsk, WriteAskResolution, RecordTaskProgress). It needs no room and no state of this
// process, which is what the API interface's methods are for. The row's write and the
// notification are one write (write): queued on ctx's ledger when the caller joined one, so it
// goes in the transaction's write phase in the order the caller made it, beside the removal's own
// writes.
//
// Inside that transaction, for the first of the two reasons announceDocumentReplacement gives:
// Postgres delivers a notification only if the transaction that sent it commits, so a removal
// refused, or one whose commit failed, closes nobody's room and marks no row removed - nothing
// announces the removal of a document whose row is still live.
//
// The removing process hears its own announcement, and that is wanted rather than merely
// tolerated: it needs no process id in the payload and no filter, and the removal closes its own
// room after the commit anyway (Service.Evict), which is the ordering the person at that process
// is owed. Whichever close runs second finds the name holding no room and closes nothing.
func AnnounceDocumentRemoved(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return writeExec(ctx, tx, writeRoomStateWhat+" and announce the document's removal", announceDocumentRemovedStatement, artifactID, artifactID)
}

// announceDocumentRetired tells every envoy-dispatch process to close its room of artifactID, the
// document tx just retired (RetireDocument), whose mark keeps its row and refuses its socket, as
// AnnounceDocumentRemoved does for a removal and in the same write order, and writes no room state
// (announceDocumentRetiredStatement).
func announceDocumentRetired(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return writeExec(ctx, tx, "announce the document's retirement", announceDocumentRetiredStatement, artifactID)
}
