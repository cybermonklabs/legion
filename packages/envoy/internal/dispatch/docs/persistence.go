package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const misreadWarning = "dispatch: a document's stored updates do not fold into a state that reads back as them"

// RoomsPoolSize bounds the connections document loads use (RoomsPurpose). Loading takes no lock
// and always finishes, so one is enough for the pool to be deadlock-free; a few let cold rooms load
// concurrently. Measured on the real server, eight cold rooms loading at once are no faster at
// eight connections than at one, so this is small on purpose.
const RoomsPoolSize = 4

// RoomsPurpose is where a document load takes its connection. A load runs while the request that
// triggered it holds an open transaction on the shared pool - it happens when an anchored write
// stamps its mark in a room nobody has opened yet - and it is deliberately not part of that
// transaction, because the loaded room outlives the request and must not roll back with it. A
// second connection from the shared pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with the store that loads through them
// (documentPools): one per store, not one per caller who wants to read a document. Its connections
// name themselves dispatch-rooms in pg_stat_activity, so a reader of the database's sessions can
// tell a document load from a request. A test process's connection budget keeps it at one
// connection at least, since a load takes no lock and always finishes (store.Purpose.MinSize).
var RoomsPurpose = store.Purpose{Name: "document rooms", Size: RoomsPoolSize, MinSize: 1, ApplicationName: "dispatch-rooms"}

// documentPools are the purpose pools a document store works through beside the shared pool: its
// loads' (RoomsPurpose), its rooms' browser updates' (RoomAppendsPurpose) and its compactions'
// (CompactionPurpose). Each opens at its first use. Whoever builds the store closes them
// (PgVersioned.Close); a Service closes those of the store it builds (Service.ClosePools).
type documentPools struct {
	rooms       *store.PurposePool
	roomAppends *store.PurposePool
	compaction  *store.PurposePool
}

// newDocumentPools declares the document pools beside database's pool, each at the size budget
// gives it, opening none. A store over no database, a test's service that opens no document,
// declares them over none.
func newDocumentPools(database *store.Store, budget store.Budget) documentPools {
	var base *store.Pool
	if database != nil {
		base = database.Pool
	}
	return documentPools{
		rooms:       store.NewPurposePool(base, budget.Of(RoomsPurpose)),
		roomAppends: store.NewPurposePool(base, budget.Of(RoomAppendsPurpose)),
		compaction:  store.NewPurposePool(base, budget.Of(CompactionPurpose)),
	}
}

// close closes the three pools together (store.ClosePurposePools): none takes a load, an append or
// a compaction once the close begins, and it returns once every connection of each in use has come
// back.
func (d documentPools) close() {
	store.ClosePurposePools(d.compaction, d.roomAppends, d.rooms)
}

// PgVersioned persists a room's Yjs V1 updates in Dispatch's Postgres store.
type PgVersioned struct {
	store                *store.Store
	pools                documentPools
	locksMu              sync.Mutex
	locks                map[string]*roomLock
	afterAppendCommit    func(room string, version persistence.Version)
	beforeAppendRollback func(room string, conn *pgxpool.Conn)
	beforeAppendUnlock   func(room string, conn *pgxpool.Conn)
	afterAppendRelease   func(room string)
	storedHistoryHeld    func(room string)
	processID            string
	unfoldableMu         sync.Mutex
	unfoldable           map[string]rowVersion
	duringCompactionFold func(room string)
	beforeFold           func(room string)
	foldBufferLimit      int64
	foldSlots            chan struct{}
	maxPendingItems      int
	closeMargin          time.Duration
	logger               *slog.Logger
	noteStored           atomic.Pointer[func(room string, head int64)]
}

func (p *PgVersioned) pgVersioned() *PgVersioned {
	return p
}

func (p *PgVersioned) log() *slog.Logger {
	return logTo(p.logger)
}

func (p *PgVersioned) noted(room string, head int64) {
	if note := p.noteStored.Load(); note != nil {
		(*note)(room, head)
	}
}

type roomLock struct {
	sync.Mutex
	users int
}

// NewPgVersioned creates the versioned store for a Dispatch database, with its document pools
// declared beside the database's pool at production's sizes (documentPools). It opens none of
// them; its builder closes them once nothing reads through the store (Close).
func NewPgVersioned(database *store.Store) *PgVersioned {
	return newPgVersioned(database, store.Budget{})
}

// newPgVersioned is NewPgVersioned with its document pools at the sizes budget gives them: a
// Service's store, whose Deps carry the process's budget.
func newPgVersioned(database *store.Store, budget store.Budget) *PgVersioned {
	return &PgVersioned{
		store:           database,
		pools:           newDocumentPools(database, budget),
		foldSlots:       make(chan struct{}, bufferedFolds),
		maxPendingItems: maxUpdateItems,
		closeMargin:     closeMargin,
	}
}

// Close closes the store's document pools (documentPools) and returns once every connection of
// them in use has come back; a load, an append or a compaction after it fails with
// store.ErrPoolClosed. Whoever built the store closes it: a Service the store it builds
// (Service.ClosePools), a test the store it builds with NewPgVersioned. Closing twice does nothing
// more.
func (p *PgVersioned) Close() {
	p.pools.close()
}

// Load returns the room's state at its head (stateThrough), constrained by a pending prune
// checkpoint when one exists, read as every document load reads (loadStored): in one
// repeatable-read transaction on the rooms pool, folded once that transaction has committed when
// the rows total at most foldBufferBytes, so a fold holds no connection a room load waits for, and
// inside it while it streams them when they total more; and noted once it has read more than one
// row. A room's load decodes the state it returns once more, in the room's load hook
// (onLoadDocument).
func (p *PgVersioned) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	var update []byte
	stamp, err := p.loadStored(ctx, room, func(head persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		update, err = stateThrough(p.logger, room, head, updates, p.maxPendingItems)
		if err != nil {
			return err
		}
		guarded, err := cuts.guarded()
		if err != nil {
			return err
		}
		if sink, deferred := ctx.Value(guardedLoadKey{}).(*[]byte); deferred {
			*sink = guarded
			return nil
		}
		update, err = stateWithGuarded(update, guarded, p.maxPendingItems)
		return err
	})
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return persistence.LoadResult{Update: update, Version: persistence.Version(stamp.Version)}, nil
}

func (p *PgVersioned) loadStored(ctx context.Context, room string, use func(head persistence.Version, updates updateSource, cuts *guardedCuts) error) (DocumentStamp, error) {
	if err := ctx.Err(); err != nil {
		return DocumentStamp{}, err
	}
	rooms, err := p.pools.rooms.Open()
	if err != nil {
		return DocumentStamp{}, err
	}
	tx, err := rooms.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return DocumentStamp{}, fmt.Errorf("begin document load: %w", err)
	}
	defer tx.Rollback(ctx)
	stored, err := readStoredLog(ctx, tx, room)
	if err != nil {
		return DocumentStamp{}, err
	}
	head := persistence.Version(stored.stamp.Version)
	if head == 0 {
		if err := tx.Commit(ctx); err != nil {
			return DocumentStamp{}, fmt.Errorf("commit document load: %w", err)
		}
		return stored.stamp, nil
	}
	var cuts *guardedCuts
	if stored.marked {
		if cuts, err = readGuardedCuts(ctx, tx, room, int64(head)); err != nil {
			return DocumentStamp{}, err
		}
	}
	if err := p.foldRead(ctx, tx, room, head, stored.rows, stored.bytes, "document load", cuts, func(updates updateSource) error {
		return use(head, updates, cuts)
	}); err != nil {
		return DocumentStamp{}, err
	}
	if stored.rows > 1 {
		p.noted(room, int64(head))
	}
	return stored.stamp, nil
}

// Head is the version Load folds the room up to now, read through the pool that owns loads, as
// Load reads it: a room load (servicePersistenceAdapter.LoadDoc) asks it.
func (p *PgVersioned) Head(ctx context.Context, room string) (persistence.Version, error) {
	rooms, err := p.pools.rooms.Open()
	if err != nil {
		return 0, err
	}
	return p.head(ctx, rooms, room)
}

// DocumentStamp is the room's DocumentStamp now, read through the pool that owns loads, as Head
// reads the head.
func (p *PgVersioned) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	rooms, err := p.pools.rooms.Open()
	if err != nil {
		return DocumentStamp{}, err
	}
	return readDocumentStamp(ctx, rooms, room)
}

// DocumentStamps is DocumentStamp of each room of rooms, in their order, read through the pool
// that owns loads by DocumentStamp's own statement (documentStampSQL), every room's in one batch,
// so a list's read of many documents no room holds (Service.askedTexts) waits for three round
// trips - the BEGIN, the batch and the rollback - in place of one a document. The batch is sent in
// a repeatable-read read-only transaction of that pool, so its reads share one snapshot and
// Postgres refuses any write in it, and a rollback ends it, never a commit: a read-only
// transaction has nothing to commit. It answers the stamps of the rooms before the first whose
// read failed, and that failure as DocumentStamp answers it; a BEGIN that fails answers no stamp
// and its error as the batch's. A batch that fails only at its end, once every room's row was
// read, is the last room's failure: the read of that room alone ends there.
func (p *PgVersioned) DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error) {
	if len(rooms) == 0 {
		return nil, nil
	}
	pool, err := p.pools.rooms.Open()
	if err != nil {
		return nil, err
	}
	stamps := make([]DocumentStamp, 0, len(rooms))
	batch := &pgx.Batch{}
	for _, room := range rooms {
		batch.Queue(documentStampSQL, room).QueryRow(func(row pgx.Row) error {
			stamp, err := scanDocumentStamp(row)
			if err == nil {
				stamps = append(stamps, stamp)
			}
			return err
		})
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("read document stamp: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		if len(stamps) == len(rooms) {
			stamps = stamps[:len(stamps)-1]
		}
		return stamps, fmt.Errorf("read document stamp: %w", err)
	}
	return stamps, nil
}

// AppendUpdate validates and stores one incremental V1 update as content: a batch of one
// (AppendUpdatesWithCredit), with no credit, gated on the room cursor ctx is marked with, if any.
func (p *PgVersioned) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{{Update: update, ContentChanged: true}})
}

// AppendParkedUpdate stores a room's parked bytes - what a peer's update kept but could not
// integrate, since it waits for an edit the room has not received (storeParked) - as one update
// with no class, no credit and no pending authors, and without marking the document owing a
// settlement: they change nothing a settlement reads, and the commit that later integrates them
// marks the document owed itself. It runs the transaction a room's batch of one does
// (appendUpdates), so it is gated on the room cursor ctx is marked with and announces the change
// as any append does. It stores nothing when that cursor's instance holds an update the store never
// will (roomCursor.refusalDropped), which the gate reads under the document's lock (gateAppend,
// appendRoomTx).
func (p *PgVersioned) AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.appendUpdates(ctx, room, []BrowserUpdate{{Update: update}}, false)
}

// AppendUpdateTx appends an already validated V1 update inside tx, recording whether it changes
// the document's content: settlement versions a document only past a content update. The append
// marks the document owing a settlement, unless ctx marks it as owing none (withUnowedAppend).
//
// Every caller hands it an update this process encoded moments before - a new document's whole
// tree (encodeDocumentTree), the transactions of one write's fork (mergeUpdates), a settlement's
// own repair - so the one refusal decoding such an update into a document of its own ever made is
// the item cap, which the update's header declares (refuseUpdateItemCap). Reading that header
// rather than decoding the update took 88 ms and 36 MB off the request of an 8,000-item
// document's upload, near a quarter of that request's time and a fifth of its allocation, and
// that allocation is what the garbage collector then charged the writes after it on a two-core
// pod (sjawhar/legion#2519). Bytes a caller sends, which no document encoded, are decoded as
// they were (PgVersioned.AppendUpdatesWithCredit).
func (p *PgVersioned) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	if err := refuseUpdateItemCap(update); err != nil {
		return 0, err
	}
	return p.appendUpdateTxClass(ctx, tx, room, update, contentChanged, appendDerived, !isUnowedAppend(ctx))
}

type unowedAppendContextKey struct{}

func withUnowedAppend(ctx context.Context) context.Context {
	return context.WithValue(ctx, unowedAppendContextKey{}, true)
}

func isUnowedAppend(ctx context.Context) bool {
	unowed, _ := ctx.Value(unowedAppendContextKey{}).(bool)
	return unowed
}

func lockDocumentRoom(ctx context.Context, tx pgx.Tx, room string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, room); err != nil {
		return fmt.Errorf("lock document room: %w", err)
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	ledgerFrom(ctx).dropMembersAhead(room)
	return nil
}

// LockDocumentRoom takes the room's lock of the document artifactID inside tx, for a transaction
// of another package that must hold it before it reads live state. It is lockDocumentRoom under
// a name outside this package, as AnnounceDocumentRemoved is for a removal's notification: a
// package function taking the caller's transaction, needing no room and no state of this process.
//
// A caller outside this package takes the owner's lock before this lock, which is the order the
// rule above requires.
func LockDocumentRoom(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return lockDocumentRoom(ctx, tx, artifactID)
}

func headUnderDocumentLock(ctx context.Context, tx pgx.Tx, room string) (head, deletes int64, err error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending.head, pending.deletes, nil
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return 0, 0, err
	}
	read, err := readAppendGate(ctx, tx, room, nil)
	if err != nil {
		return 0, 0, err
	}
	keepLockedRoom(ctx, tx, room, read)
	return read.latest, read.deletes, nil
}

func keepLockedRoom(ctx context.Context, tx pgx.Tx, room string, read appendGateRead) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.lockedRooms == nil {
		ledger.lockedRooms = make(map[string]*appendGateRead, 1)
	}
	ledger.lockedRooms[room] = &read
}

func takeLockedRoom(ctx context.Context, tx pgx.Tx, room string) (bool, *appendGateRead) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return false, nil
	}
	read, locked := ledger.lockedRooms[room]
	if read != nil {
		ledger.lockedRooms[room] = nil
	}
	return locked, read
}

func (p *PgVersioned) headAfterPrune(ctx context.Context, tx pgx.Tx, room string) (int64, *pendingRoom, error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending.head, pending, nil
	}
	ceiling, recovering, err := p.recoverPruneTx(ctx, tx, room)
	if err != nil {
		return 0, nil, err
	}
	recovered := ceilingOf(ceiling, recovering)
	var latest, deletes int64
	if err := tx.QueryRow(ctx, `
		select coalesce(max(version), 0), (select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates
		where artifact_id = $1 and ($2::bigint is null or version <= $2)
	`, room, recovered).Scan(&latest, &deletes); err != nil {
		return 0, nil, fmt.Errorf("read latest document update: %w", err)
	}
	return latest, recordPendingRoom(ctx, tx, room, latest, deletes, recovered), nil
}

func recordPendingRoom(ctx context.Context, tx pgx.Tx, room string, head, deletes int64, recovered *int64) *pendingRoom {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	pending := &pendingRoom{head: head, deletes: deletes, recovered: recovered}
	if ledger.rooms == nil {
		ledger.rooms = make(map[string]*pendingRoom)
	}
	ledger.rooms[room] = pending
	if _, locked := ledger.lockedRooms[room]; locked {
		ledger.lockedRooms[room] = nil
	}
	return pending
}

func ceilingOf(ceiling int64, recovering bool) *int64 {
	if !recovering {
		return nil
	}
	return &ceiling
}

func clearSettlementPending(ctx context.Context, tx pgx.Tx, room string, kept *model.Actor) error {
	encoded, err := encodeActor(kept)
	if err != nil {
		return fmt.Errorf("encode the closed issue's document's edit source: %w", err)
	}
	return writeExec(ctx, tx, "clear the document's pending settlement", clearSettlementPendingStatement, room, encoded)
}

const clearSettlementPendingStatement = `
	with pending as (
		delete from doc_settlements_pending where artifact_id = $1::uuid
		returning artifact_id
	), kept as (
		insert into doc_closed_edit_sources (artifact_id, last_actor)
		select pending.artifact_id, $2::jsonb from pending where $2::jsonb is not null
		on conflict (artifact_id) do update set last_actor = excluded.last_actor
	)
	delete from doc_closed_edit_sources
	where artifact_id = $1::uuid and $2::jsonb is null and exists (select 1 from pending)`

func clearSettlementPendingRow(ctx context.Context, tx pgx.Tx, room string) error {
	return writeExec(ctx, tx, "clear the document's pending settlement", `delete from doc_settlements_pending where artifact_id = $1::uuid`, room)
}

func settlementPending(ctx context.Context, q store.Queryer, room string) (bool, error) {
	var pending bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from doc_settlements_pending where artifact_id = $1)
	`, room).Scan(&pending); err != nil {
		return false, fmt.Errorf("read the document's pending settlement: %w", err)
	}
	return pending, nil
}

// ListVersions returns persisted incremental update metadata newest-first.
func (p *PgVersioned) ListVersions(ctx context.Context, room string) ([]persistence.VersionMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := p.pool().Query(ctx, `
		select version, created_at
		from doc_updates
		where artifact_id = $1
		  and version <= `+headVersion+`
		order by version desc
	`, room)
	if err != nil {
		return nil, fmt.Errorf("list document updates: %w", err)
	}
	defer rows.Close()
	versions := []persistence.VersionMeta{}
	for rows.Next() {
		var version int64
		var updatedAt time.Time
		if err := rows.Scan(&version, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan document update: %w", err)
		}
		versions = append(versions, persistence.VersionMeta{Version: persistence.Version(version), UpdatedAt: updatedAt})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list document updates: %w", err)
	}
	return versions, nil
}

// GetUpdate returns one stored incremental V1 update.
func (p *PgVersioned) GetUpdate(ctx context.Context, room string, version persistence.Version) ([]byte, persistence.VersionMeta, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, persistence.VersionMeta{}, false, err
	}
	var update, markers []byte
	var updatedAt time.Time
	err := p.pool().QueryRow(ctx, `
		select stored.update, stored.created_at, `+rowMarkersSQL+`
		from doc_updates stored
		where stored.artifact_id = $1
		  and stored.version = $2
		  and stored.version <= `+headVersion+`
	`, room, int64(version)).Scan(&update, &updatedAt, &markers)
	if err == pgx.ErrNoRows {
		return nil, persistence.VersionMeta{}, false, nil
	}
	if err != nil {
		return nil, persistence.VersionMeta{}, false, fmt.Errorf("get document update: %w", err)
	}
	kept, guarded, err := splitGuardedBlob(update, markers)
	if err == nil {
		update, err = incrementalWithGuarded(kept, guarded, p.maxPendingItems)
	}
	if err != nil {
		return nil, persistence.VersionMeta{}, false, fmt.Errorf("read a guarded document update: %w", err)
	}
	return update, persistence.VersionMeta{Version: version, UpdatedAt: updatedAt}, true, nil
}

// MaterializeAt rebuilds the V1 state at version (stateThrough), or the latest state before it
// when a requested version is newer than the room head.
func (p *PgVersioned) MaterializeAt(ctx context.Context, room string, version persistence.Version) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, nil
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := p.pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin materialize document: %w", err)
	}
	defer tx.Rollback(ctx)
	head, err := p.head(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	if head == 0 {
		return nil, persistence.ErrRoomNotFound
	}
	if version > head {
		version = head
	}
	cuts, err := readGuardedCuts(ctx, tx, room, int64(version))
	if err != nil {
		return nil, err
	}
	update, err := stateThrough(p.logger, room, version, storedUpdates(ctx, tx, room, version, cuts), p.maxPendingItems)
	if err != nil {
		return nil, err
	}
	guarded, err := cuts.guarded()
	if err != nil {
		return nil, err
	}
	update, err = stateWithGuarded(update, guarded, p.maxPendingItems)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit materialize document: %w", err)
	}
	return update, nil
}

// CaptureSnapshot stores a named V1 state blob at the room's current head.
func (p *PgVersioned) CaptureSnapshot(ctx context.Context, room, name string, state []byte) (persistence.Version, error) {
	var version persistence.Version
	err := p.withRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin capture document snapshot: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		if _, _, err := p.recoverPruneTx(ctx, tx, room); err != nil {
			return err
		}
		version, err = p.head(ctx, tx, room)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into doc_snapshots (artifact_id, name, version, state)
			values ($1, $2, $3, $4)
			on conflict (artifact_id, name)
			do update set version = excluded.version, state = excluded.state, created_at = now()
		`, room, name, int64(version), state); err != nil {
			return fmt.Errorf("capture document snapshot: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit document snapshot: %w", err)
		}
		return nil
	})
	return version, err
}

// RestoreSnapshot returns a named V1 state blob when it exists.
func (p *PgVersioned) RestoreSnapshot(ctx context.Context, room, name string) ([]byte, persistence.Version, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	var state, markers []byte
	var version int64
	err := p.pool().QueryRow(ctx, `
		select s.state, s.version, (
			select jsonb_agg(array[g.client, g.clock, g.length])
			from doc_guarded_ranges g
			where g.artifact_id = s.artifact_id and g.version <= s.version
		)
		from doc_snapshots s where s.artifact_id = $1 and s.name = $2
	`, room, name).Scan(&state, &version, &markers)
	if err == pgx.ErrNoRows {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("restore document snapshot: %w", err)
	}
	kept, guarded, err := splitGuardedBlob(state, markers)
	if err == nil {
		state, err = stateWithGuarded(kept, guarded, p.maxPendingItems)
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("read a guarded document snapshot: %w", err)
	}
	return state, persistence.Version(version), true, nil
}

// PruneAfter makes target the visible head. Its checkpoint is committed before
// deleting newer updates so a crash cannot make them visible again. The checkpoint's transaction
// is the write that changes the document's content - the head reads the checkpoint's ceiling from
// its commit on (headVersion) - so it is the one that announces the change
// (announceDocumentChange).
func (p *PgVersioned) PruneAfter(ctx context.Context, room string, target persistence.Version, rolledBack []byte) error {
	return p.withRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin checkpoint document prune: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from doc_updates where artifact_id = $1)`, room).Scan(&exists); err != nil {
			return fmt.Errorf("check document room: %w", err)
		}
		if !exists && target != 0 {
			return persistence.ErrRoomNotFound
		}
		if _, err := tx.Exec(ctx, `
			insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)
			on conflict (artifact_id) do update set ceiling = excluded.ceiling, state = excluded.state
		`, room, int64(target), rolledBack); err != nil {
			return fmt.Errorf("checkpoint document prune: %w", err)
		}
		if err := announceDocumentChange(ctx, tx, room, p.processID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit checkpoint document prune: %w", err)
		}

		tx, err = conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin finish document prune: %w", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, finishPruneStatement, room, int64(target)); err != nil {
			return fmt.Errorf("delete pruned document updates: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from doc_checkpoints where artifact_id = $1`, room); err != nil {
			return fmt.Errorf("clear document prune checkpoint: %w", err)
		}
		if err := announceDocumentChange(ctx, tx, room, p.processID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit document prune: %w", err)
		}
		return nil
	})
}

// RebuildTx replaces a room's durable history with one fresh update at the next version, inside
// tx, which holds the room's lock until it ends. Its caller has already decided that the history,
// as it stood at loaded, may be replaced: a person's rebuild (RebuildDocument) of a history ygo
// cannot load, or an automatic rebuild (rebuildUpload) whose live state would pass the decode cap,
// with a seed that holds the write's whole result. This method never makes that destructive decision
// itself, and refuses with ErrDocumentLive, writing nothing, when the head it reads under the lock
// is no longer loaded. Another rebuild committed since (on this process or another, which loaded the
// same history and was let through the owner's lock first), or an append landed: either way the
// history the caller judged is not the one it would replace. What the rebuild removes is counted
// under the lock, before its deletes, which go through write with the seed's insert, so a joined
// transaction runs them in its write phase.
func (p *PgVersioned) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, seed []byte) (RebuildReport, error) {
	if err := validateUpdate(seed, p.maxPendingItems); err != nil {
		return RebuildReport{}, wrapUnlessTooLarge(itemCapError(seed, p.maxPendingItems, err), "validate rebuilt document seed")
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return RebuildReport{}, err
	}
	current, err := p.head(ctx, tx, room)
	if err != nil {
		return RebuildReport{}, err
	}
	if current != loaded {
		cause := fmt.Sprintf("changed while it was being rebuilt (its head moved from %d to %d), by another rebuild or an edit", loaded, current)
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, cause, readAgainFirst)
	}
	head, pending, err := p.headAfterPrune(ctx, tx, room)
	if err != nil {
		return RebuildReport{}, err
	}
	report, err := rebuildRemoves(ctx, tx, room, pending)
	if err != nil {
		return RebuildReport{}, err
	}
	report.Head = head + 1
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		for _, deletion := range []string{
			`delete from doc_updates where artifact_id = $1`,
			`delete from doc_checkpoints where artifact_id = $1`,
			`delete from doc_snapshots where artifact_id = $1`,
			`delete from doc_guarded_ranges where artifact_id = $1`,
		} {
			b.Queue("delete rebuilt document data", deletion, room)
		}
		b.Queue("delete rebuilt document's compaction entry", `delete from doc_compaction_owed where artifact_id = $1`, room)
		b.Queue("seed rebuilt document", `
			insert into doc_updates (artifact_id, version, update, content_changed)
			values ($1, $2, $3, true)
		`, room, report.Head, seed)
		queueAnnounceDocumentChange(b, room, p.processID)
		return nil
	}); err != nil {
		return RebuildReport{}, err
	}
	if pending != nil {
		*pending = pendingRoom{head: report.Head, deletes: pending.deletes, rebuilt: true, appended: 1, changed: true}
	}
	return report, nil
}

func rebuildRemoves(ctx context.Context, tx pgx.Tx, room string, pending *pendingRoom) (RebuildReport, error) {
	var report RebuildReport
	var ceiling *int64
	if pending != nil {
		ceiling = pending.recovered
	}
	if err := tx.QueryRow(ctx, `
		select
			(select count(*) from doc_updates where artifact_id = $1 and ($2::bigint is null or version <= $2)),
			(select count(*) from doc_snapshots where artifact_id = $1)
	`, room, ceiling).Scan(&report.RemovedUpdates, &report.RemovedSnapshots); err != nil {
		return RebuildReport{}, fmt.Errorf("count rebuilt document data: %w", err)
	}
	if pending != nil {
		if pending.rebuilt {
			report.RemovedUpdates, report.RemovedSnapshots = 0, 0
		}
		report.RemovedUpdates += pending.appended
	}
	return report, nil
}

// Delete removes all persisted Yjs data for a document room, and announces the change in the same
// transaction (announceDocumentChange).
func (p *PgVersioned) Delete(ctx context.Context, room string) error {
	return p.withRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin delete document: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		for _, query := range []string{
			`delete from doc_snapshots where artifact_id = $1`,
			`delete from doc_updates where artifact_id = $1`,
			`delete from doc_checkpoints where artifact_id = $1`,
			`delete from doc_guarded_ranges where artifact_id = $1`,
			`delete from doc_compaction_owed where artifact_id = $1`,
		} {
			if _, err := tx.Exec(ctx, query, room); err != nil {
				return fmt.Errorf("delete document data: %w", err)
			}
		}
		if err := announceDocumentChange(ctx, tx, room, p.processID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit delete document: %w", err)
		}
		return nil
	})
}

const headVersion = `coalesce(
	(select ceiling from doc_checkpoints where artifact_id = $1),
	(select max(version) from doc_updates where artifact_id = $1),
	0
)`

func (p *PgVersioned) head(ctx context.Context, q store.Queryer, room string) (persistence.Version, error) {
	var version int64
	if err := q.QueryRow(ctx, `select `+headVersion, room).Scan(&version); err != nil {
		return 0, fmt.Errorf("read document head: %w", err)
	}
	return persistence.Version(version), nil
}

const takePruneCheckpointStatement = `delete from doc_checkpoints where artifact_id = $1 returning ceiling`

const takePruneCheckpointWhat = "take the document's prune checkpoint"

const readPruneCheckpointStatement = `select ceiling from doc_checkpoints where artifact_id = $1`

const clearPruneCheckpointStatement = `delete from doc_checkpoints where artifact_id = $1`

const clearPruneCheckpointWhat = "clear recovered document checkpoint"

const finishPruneStatement = `
	with markers as (delete from doc_guarded_ranges where artifact_id = $1 and version > $2)
	delete from doc_updates where artifact_id = $1 and version > $2`

const finishPruneWhat = "recover pruned document updates"

type pruneCheckpoint struct {
	found   bool
	ceiling int64
}

func (c *pruneCheckpoint) scan(row pgx.Row) error {
	switch err := row.Scan(&c.ceiling); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read document prune checkpoint: %w", err)
	}
	c.found = true
	return nil
}

func (p *PgVersioned) recoverPruneTx(ctx context.Context, tx pgx.Tx, room string) (int64, bool, error) {
	var checkpoint pruneCheckpoint
	if err := checkpoint.scan(tx.QueryRow(ctx, readPruneCheckpointStatement, room)); err != nil {
		return 0, false, err
	}
	if !checkpoint.found {
		return 0, false, nil
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue(finishPruneWhat, finishPruneStatement, room, checkpoint.ceiling)
		b.Queue(clearPruneCheckpointWhat, clearPruneCheckpointStatement, room)
		return nil
	}); err != nil {
		return 0, false, err
	}
	return checkpoint.ceiling, true, nil
}

var errRoomLockBusy = errors.New("document room lock is held")

func (p *PgVersioned) withRoomLock(ctx context.Context, room string, fn func(*pgxpool.Conn) error) error {
	return p.lockRoom(ctx, room, true, p.pool(), fn)
}

type connectionSource interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

func (p *PgVersioned) lockRoom(ctx context.Context, room string, wait bool, source connectionSource, fn func(*pgxpool.Conn) error) error {
	conn, ctx, release, err := p.holdRoom(ctx, room, wait, func(ctx context.Context) (*pgxpool.Conn, error) {
		conn, err := source.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("acquire document connection: %w", err)
		}
		return conn, nil
	})
	if err != nil {
		return err
	}
	defer release()
	if wait {
		if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, room); err != nil {
			return fmt.Errorf("lock document room: %w", err)
		}
	} else {
		var locked bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtext($1))`, room).Scan(&locked); err != nil {
			return fmt.Errorf("lock document room: %w", err)
		}
		if !locked {
			return errRoomLockBusy
		}
	}
	defer freeRoomLock(p.logger, conn, room)
	return fn(conn)
}

func freeRoomLock(logger *slog.Logger, conn *pgxpool.Conn, room string) {
	if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock(hashtext($1))`, room); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
		logTo(logger).Error("dispatch: free the document room lock", "room", room, "error", err)
	}
}

func (p *PgVersioned) holdRoom(ctx context.Context, room string, wait bool, acquire func(context.Context) (*pgxpool.Conn, error)) (*pgxpool.Conn, context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, ctx, nil, err
	}
	lock := p.acquireRoomLock(room)
	if wait {
		lock.Lock()
	}
	conn, err := acquire(ctx)
	if err != nil {
		if wait {
			lock.Unlock()
		}
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, err
	}
	if !wait && !lock.TryLock() {
		conn.Release()
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, errRoomLockBusy
	}
	marked, releaseMark := poolguard.HoldsConnection(ctx)
	return conn, marked, func() {
		releaseMark()
		conn.Release()
		lock.Unlock()
		p.releaseRoomLock(room, lock)
	}, nil
}

func (p *PgVersioned) acquireRoomLock(room string) *roomLock {
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	if p.locks == nil {
		p.locks = make(map[string]*roomLock)
	}
	lock := p.locks[room]
	if lock == nil {
		lock = &roomLock{}
		p.locks[room] = lock
	}
	lock.users++
	return lock
}

func (p *PgVersioned) releaseRoomLock(room string, lock *roomLock) {
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	lock.users--
	if lock.users == 0 {
		delete(p.locks, room)
	}
}

func (p *PgVersioned) pool() *store.Pool {
	return p.store.Pool
}

func (s *Service) documentRooms(ctx context.Context, what, sql string, args ...any) ([]string, error) {
	rows, err := s.store.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", what, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var artifactID string
		if err := rows.Scan(&artifactID); err != nil {
			return nil, fmt.Errorf("scan document room: %w", err)
		}
		ids = append(ids, artifactID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s: %w", what, err)
	}
	return ids, nil
}

var _ persistence.VersionedPersistence = (*PgVersioned)(nil)

const maxUpdateItems = 1 << 20

// MaxUpdateItems returns the item limit for one document update.
func MaxUpdateItems() int { return maxUpdateItems }

func updateItems(update []byte) (uint64, bool) {
	decoder := encoding.NewDecoder(update)
	clients, err := decoder.ReadVarUint()
	if err != nil || clients != 1 {
		return 0, false
	}
	items, err := decoder.ReadVarUint()
	return items, err == nil
}

func itemCapRefusal(items uint64, maxItems int) error {
	return fmt.Errorf("%w: its %d items exceed the %d one document update can hold", ErrDocumentTooLarge, items, maxItems)
}

func itemCapError(update []byte, maxItems int, err error) error {
	if items, ok := updateItems(update); ok && items > uint64(maxItems) {
		return fmt.Errorf("%w (%v)", itemCapRefusal(items, maxItems), err)
	}
	return err
}

func refuseUpdateItemCap(update []byte) error {
	items, named := updateItems(update)
	if !named {
		return crdt.ApplyUpdateV1(newDocumentCopy(), update, nil)
	}
	if items > maxUpdateItems {
		return itemCapRefusal(items, maxUpdateItems)
	}
	return nil
}
