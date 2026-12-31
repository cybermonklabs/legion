package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

const misreadWarning = "dispatch: a document's stored updates do not fold into a state that reads back as them"

type PgVersioned struct {
	store                   *store.Store
	locksMu                 sync.Mutex
	locks                   map[string]*roomLock
	afterAppendCommit       func(room string, version persistence.Version)
	afterAppendCommitFailed func(room string, cause error)
	beforeAppendRollback    func(room string, conn *pgxpool.Conn)
	afterAppendRelease      func(room string)
	storedHistoryHeld       func(room string)
	processID               string
	owners                  *roomowner.Owners
	roomBus                 *roombus.Bus
	openHere                func(room string) bool
	beforePruneLock         func(room string)
	unfoldableMu            sync.Mutex
	unfoldable              map[string]rowVersion
	duringCompactionFold    func(room string)
	duringHistoryMerge      func(readBack *crdt.Doc) *crdt.Doc
	beforeFold              func(room string)
	foldBufferLimit         int64
	foldSlots               chan struct{}
	pruneSlots              chan struct{}
	maxPendingItems         int
	closeMargin             time.Duration
	logger                  *slog.Logger
	noteStored              atomic.Pointer[func(room string, head int64)]
	roomSyncSends           atomic.Pointer[metrics.Counter]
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
	sem   *semaphore.Weighted
	users int
}

// NewPgVersioned stands alone until New gives it a process's owners and bus: it owns documents under
// a UUID of its own and reaches no other process, so it takes no document that another one owns.
func NewPgVersioned(database *store.Store) *PgVersioned {
	process := uuid.NewString()
	bus := roombus.New(roombus.Unreachable(), process, roombus.Options{})
	return &PgVersioned{
		store:           database,
		owners:          roomowner.New(process, bus.Probe),
		roomBus:         bus,
		foldSlots:       make(chan struct{}, bufferedFolds),
		pruneSlots:      make(chan struct{}, 1),
		maxPendingItems: maxUpdateItems,
		closeMargin:     closeMargin,
	}
}

// StoredLoad is a room's stored history as one load of it read it: Update, the state through
// Version, the version that history stands at, and Generation, the history generation its room
// state row holds (doc_room_state, 0 where no row stands). All three come from one
// repeatable-read snapshot (loadStored), so the generation is the one that history was written
// at, not one a replacement raised while the load ran.
//
// ygo's own load result (persistence.LoadResult) carries the bytes and the head alone, so the
// generation travels in this result of this package's: every reader that builds a room from what
// it loads reads LoadRoom and records the generation on the room's cursor (roomLoad.read), and
// every decision taken under the document's advisory lock compares that generation with the row's
// (historyReplaced). Load answers ygo's interface from the same read, without the generation, for
// the readers that build no room and compare no generation.
type StoredLoad struct {
	Update     []byte
	Version    persistence.Version
	Generation int64
}

func (loaded StoredLoad) loadResult() persistence.LoadResult {
	return persistence.LoadResult{Update: loaded.Update, Version: loaded.Version}
}

// LoadRoom returns the room's state at its head (stateThrough), constrained by a pending prune
// checkpoint when one exists, with the head and the history generation of that same read, as
// every document load reads (loadStored): in one repeatable-read transaction on the rooms pool,
// folded once that transaction has committed when the rows total at most foldBufferBytes, so a
// fold holds no connection a room load waits for, and inside it while it streams them when they
// total more; and noted once it has read more than one row. A room's load decodes the state it
// returns once more, in the room's load hook (onLoadDocument).
func (p *PgVersioned) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	var update []byte
	stamp, generation, err := p.loadStored(ctx, room, func(ctx context.Context, head persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		update, err = stateThrough(ctx, p.logger, room, head, updates, p.maxPendingItems)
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
		update, err = stateWithGuarded(ctx, update, guarded, p.maxPendingItems)
		return err
	})
	if err != nil {
		return StoredLoad{}, err
	}
	return StoredLoad{Update: update, Version: persistence.Version(stamp.Version), Generation: generation}, nil
}

// Load is LoadRoom without the generation: ygo's VersionedPersistence interface, which its
// conformance suite reads, and the read of the callers that build no room from what they load and
// compare no generation (lostAtStoredHead's store read). A socket's
// admission check reads LoadRoom instead (loadTree), because the state it decodes reaches a
// room's load through a preload, which that load takes only while the head and the generation
// the preload carries are still the stored ones (takePreload).
func (p *PgVersioned) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := p.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func (p *PgVersioned) loadStored(ctx context.Context, room string, use func(ctx context.Context, head persistence.Version, updates updateSource, cuts *guardedCuts) error) (DocumentStamp, int64, error) {
	if err := ctx.Err(); err != nil {
		return DocumentStamp{}, 0, err
	}
	var stamp DocumentStamp
	var generation int64
	err := store.Within(ctx, p.log(), coldReadTimeout, "a stored document's load", func(ctx context.Context) (err error) {
		stamp, generation, err = p.loadStoredWithin(ctx, room, use)
		return err
	})
	return stamp, generation, loadTimedOut(err)
}

const beginStoredRead = "begin isolation level repeatable read read only; "

func (p *PgVersioned) loadStoredWithin(ctx context.Context, room string, use func(ctx context.Context, head persistence.Version, updates updateSource, cuts *guardedCuts) error) (DocumentStamp, int64, error) {
	rooms, err := p.store.Pool.Rooms()
	if err != nil {
		return DocumentStamp{}, 0, err
	}
	tx, err := rooms.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, BeginQuery: beginStoredRead + store.AllowIdleSetting(coldReadTimeout)})
	if err != nil {
		return DocumentStamp{}, 0, fmt.Errorf("begin document load: %w", err)
	}
	defer store.Rollback(ctx, tx)
	stored, err := readStoredLog(ctx, tx, room)
	if err != nil {
		return DocumentStamp{}, 0, err
	}
	head := persistence.Version(stored.stamp.Version)
	if head == 0 {
		if err := store.Commit(ctx, tx); err != nil {
			return DocumentStamp{}, 0, fmt.Errorf("commit document load: %w", err)
		}
		return stored.stamp, stored.generation, nil
	}
	var cuts *guardedCuts
	if stored.marked {
		if cuts, err = readGuardedCuts(ctx, tx, room, int64(head)); err != nil {
			return DocumentStamp{}, 0, err
		}
	}
	if err := p.foldRead(ctx, tx, room, head, stored.rows, stored.bytes, "document load", cuts, func(updates updateSource) error {
		return use(ctx, head, updates, cuts)
	}); err != nil {
		return DocumentStamp{}, 0, err
	}
	if stored.rows > 1 {
		p.noted(room, int64(head))
	}
	return stored.stamp, stored.generation, nil
}

func (p *PgVersioned) Head(ctx context.Context, room string) (persistence.Version, error) {
	checks, err := p.store.Pool.DocumentChecks()
	if err != nil {
		return 0, err
	}
	return p.head(ctx, checks, room)
}

func (p *PgVersioned) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	checks, err := p.store.Pool.DocumentChecks()
	if err != nil {
		return DocumentStamp{}, err
	}
	return readDocumentStamp(ctx, checks, room)
}

func (p *PgVersioned) DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error) {
	if len(rooms) == 0 {
		return nil, nil
	}
	checks, err := p.store.Pool.DocumentChecks()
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
	tx, err := checks.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("read document stamp: %w", err)
	}
	defer store.Rollback(ctx, tx)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		if len(stamps) == len(rooms) {
			stamps = stamps[:len(stamps)-1]
		}
		return stamps, fmt.Errorf("read document stamp: %w", err)
	}
	return stamps, nil
}

func (p *PgVersioned) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{{Update: update, ContentChanged: true}})
}

// integrate, since it waits for an edit the room has not received (storeParkedEntry) - as one
// update with no class, no credit and no pending authors, and without marking the document owing a
// as any append does. It stores nothing, and answers version 0, when that cursor's instance holds
// an update the store never will (roomCursor.refusalDropped), which the gate reads under the
// document's lock (gateAppend, appendRoomTx).
func (p *PgVersioned) AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.appendUpdates(ctx, room, []BrowserUpdate{{Update: update}}, false)
}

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

const documentRoomLockSQL = `select pg_advisory_xact_lock(hashtext($1))`

func lockDocumentRoom(ctx context.Context, tx pgx.Tx, room string) error {
	if err := store.ExecLockWait(ctx, tx, documentRoomLockSQL, room); err != nil {
		return fmt.Errorf("lock document room: %w", err)
	}
	return nil
}

func LockDocumentRoom(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return lockDocumentRoom(ctx, tx, artifactID)
}

func historyHeadUnderDocumentLock(ctx context.Context, tx pgx.Tx, room string) (historyHead, int64, error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending.historyHead(), pending.deletes, nil
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return historyHead{}, 0, err
	}
	read, err := readAppendGate(ctx, tx, room, nil)
	if err != nil {
		return historyHead{}, 0, err
	}
	keepLockedRoom(ctx, tx, room, read)
	return read.historyHead(), read.deletes, nil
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
	var stored historyHead
	var deletes int64
	if err := tx.QueryRow(ctx, `
		select coalesce(max(version), 0), `+historyGenerationSQL+`,
			(select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates
		where artifact_id = $1 and ($2::bigint is null or version <= $2)
	`, room, recovered).Scan(&stored.head, &stored.generation, &deletes); err != nil {
		return 0, nil, fmt.Errorf("read latest document update: %w", err)
	}
	return stored.head, recordPendingRoom(ctx, tx, room, stored, deletes, recovered), nil
}

func recordPendingRoom(ctx context.Context, tx pgx.Tx, room string, stored historyHead, deletes int64, recovered *int64) *pendingRoom {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	pending := &pendingRoom{head: stored.head, generation: stored.generation, deletes: deletes, recovered: recovered}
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
	update, err := stateThrough(ctx, p.logger, room, version, storedUpdates(tx, room, version, cuts), p.maxPendingItems)
	if err != nil {
		return nil, err
	}
	guarded, err := cuts.guarded()
	if err != nil {
		return nil, err
	}
	update, err = stateWithGuarded(ctx, update, guarded, p.maxPendingItems)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit materialize document: %w", err)
	}
	return update, nil
}

func (p *PgVersioned) CaptureSnapshot(ctx context.Context, room, name string, state []byte) (persistence.Version, error) {
	var version persistence.Version
	err := p.withRoomTx(ctx, room, true, p.pool(), 0, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := p.recoverPruneTx(ctx, tx, room); err != nil {
			return err
		}
		var err error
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
		state, err = stateWithGuarded(ctx, kept, guarded, p.maxPendingItems)
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("read a guarded document snapshot: %w", err)
	}
	return state, persistence.Version(version), true, nil
}

func (p *PgVersioned) takeRoom(ctx context.Context, q store.Queryer, room string) (roomowner.Held, error) {
	claim, err := p.owners.Judge(ctx, q, room)
	if err != nil {
		return roomowner.Held{}, err
	}
	return p.owners.Take(ctx, q, claim)
}

func (p *PgVersioned) giveUpUnlessOpen(q store.Queryer, room string) {
	if p.openHere != nil && p.openHere(room) {
		return
	}
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	if err := p.owners.Release(ctx, q, room); err != nil {
		p.log().Warn("dispatch: give up a document that no room holds open", "room", room, "error", err)
	}
}

func (p *PgVersioned) PruneAfter(ctx context.Context, room string, target persistence.Version, rolledBack []byte) error {
	held, err := p.takeRoom(ctx, p.pool(), room)
	if err != nil {
		return fmt.Errorf("take the document to prune: %w", err)
	}
	defer p.giveUpUnlessOpen(p.pool(), room)
	if p.beforePruneLock != nil {
		p.beforePruneLock(room)
	}
	conn, release, err := p.holdPruneRoom(ctx, room)
	if err != nil {
		return err
	}
	defer release()
	if err := store.ExecSessionLockWait(ctx, conn, `select pg_advisory_lock(hashtext($1))`, room); err != nil {
		return fmt.Errorf("lock document room: %w", err)
	}
	if err := p.pruneTransactions(ctx, conn, room, held, target, rolledBack); err != nil {
		return err
	}
	unlockCtx, cancel := duty.LeaseCall()
	defer cancel()
	if _, err := conn.Exec(unlockCtx, unlockRoomSessionStatement, room); err != nil {
		p.log().Warn("dispatch: free the document prune's room lock; the close of its connection frees it instead", "room", room, "error", err)
	}
	return nil
}

func (p *PgVersioned) pruneTransactions(ctx context.Context, conn *pgx.Conn, room string, held roomowner.Held, target persistence.Version, rolledBack []byte) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin checkpoint document prune: %w", err)
	}
	defer func(tx pgx.Tx) {
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(cleanup)
	}(tx)
	if err := p.owners.Check(ctx, tx, held); err != nil {
		return fmt.Errorf("checkpoint document prune: %w", err)
	}
	var exists bool
	var head int64
	if err := tx.QueryRow(ctx, `
		select count(*) > 0, coalesce(max(version) filter (where version <= $2), 0)
		from doc_updates where artifact_id = $1
	`, room, int64(target)).Scan(&exists, &head); err != nil {
		return fmt.Errorf("check document room: %w", err)
	}
	if !exists && target != 0 {
		return persistence.ErrRoomNotFound
	}
	if _, err := tx.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)
		on conflict (artifact_id) do update set ceiling = excluded.ceiling, state = excluded.state
	`, room, head, rolledBack); err != nil {
		return fmt.Errorf("checkpoint document prune: %w", err)
	}
	generation, err := announceDocumentReplacement(ctx, tx, room, head, p.processID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit checkpoint document prune: %w", err)
	}
	p.publishDocumentHead(room, generation, head)

	tx, err = conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin finish document prune: %w", err)
	}
	defer func(tx pgx.Tx) {
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(cleanup)
	}(tx)
	if err := p.owners.Check(ctx, tx, held); err != nil {
		return fmt.Errorf("finish document prune: %w", err)
	}
	if _, err := tx.Exec(ctx, finishPruneStatement, room, head); err != nil {
		return fmt.Errorf("delete pruned document updates: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from doc_checkpoints where artifact_id = $1`, room); err != nil {
		return fmt.Errorf("clear document prune checkpoint: %w", err)
	}
	if err := announceRoomState(ctx, tx, room, p.processID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit document prune: %w", err)
	}
	p.publishDocumentHead(room, generation, head)
	return nil
}

func (p *PgVersioned) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	if err := validateUpdate(seed, p.maxPendingItems); err != nil {
		return RebuildReport{}, wrapUnlessTooLarge(itemCapError(seed, p.maxPendingItems, err), "validate rebuilt document seed")
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return RebuildReport{}, err
	}
	current, err := readHistoryHead(ctx, tx, room)
	if err != nil {
		return RebuildReport{}, err
	}
	if current.head != int64(loaded) || current.generation != generation {
		cause := fmt.Sprintf("changed while it was being rebuilt (the rebuild read the history at head %d, generation %d, and the stored history stands at head %d, generation %d), by another rebuild, a prune, a delete or an edit",
			loaded, generation, current.head, current.generation)
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, cause, readAgainFirst)
	}
	held, err := p.owners.Take(ctx, tx, claim)
	if errors.Is(err, roomowner.ErrFenced) && (p.roomBus.Connected() || p.roomBus.Alone()) {
		held, err = p.owners.TakeAgain(ctx, tx, claim)
	}
	ledgerFrom(ctx).tookOwnership(tx, held)
	if errors.Is(err, roomowner.ErrFenced) {
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, "could not be taken for rebuild because its ownership changed or another transaction locked its ownership row", readAgainFirst)
	} else if err != nil {
		return RebuildReport{}, err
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
		queueAnnounceDocumentReplacement(b, room, report.Head, p.processID)
		return nil
	}); err != nil {
		return RebuildReport{}, err
	}
	handRoomSignals(ctx, tx, headSignal(room, current.generation+1, report.Head))
	ledgerFrom(ctx).replacedHistory(tx, room)
	if pending != nil {
		*pending = pendingRoom{head: report.Head, generation: current.generation + 1, deletes: pending.deletes, rebuilt: true, appended: 1, changed: true}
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

func (p *PgVersioned) Delete(ctx context.Context, room string) error {
	return p.withRoomTx(ctx, room, true, p.pool(), 0, func(ctx context.Context, tx pgx.Tx) error {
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
		generation, err := announceDocumentReplacement(ctx, tx, room, 0, p.processID)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit delete document: %w", err)
		}
		p.publishDocumentHead(room, generation, 0)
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

const historyGenerationSQL = `coalesce((select generation from doc_room_state where artifact_id = $1), 0)`

func readHistoryHead(ctx context.Context, q store.Queryer, room string) (historyHead, error) {
	var state historyHead
	if err := q.QueryRow(ctx, `select `+headVersion+`, `+historyGenerationSQL, room).
		Scan(&state.head, &state.generation); err != nil {
		return historyHead{}, fmt.Errorf("read document head and history generation: %w", err)
	}
	return state, nil
}

func (p *PgVersioned) historyHead(ctx context.Context, room string) (historyHead, error) {
	checks, err := p.store.Pool.DocumentChecks()
	if err != nil {
		return historyHead{}, err
	}
	return readHistoryHead(ctx, checks, room)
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

const tryLockRoomTxStatement = `select pg_try_advisory_xact_lock(hashtext($1))`

const unlockRoomSessionStatement = `select pg_advisory_unlock(hashtext($1))`

func queueRoomLock(opening *store.LockBatch, room string) {
	store.QueueLockWait(opening, "", documentRoomLockSQL, room)
}

type connectionSource interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

func (p *PgVersioned) withRoomTx(ctx context.Context, room string, wait bool, source connectionSource, bound time.Duration, fn func(context.Context, pgx.Tx) error) error {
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
	opening := &store.LockBatch{}
	opening.Queue(`begin`)
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
		deadline, _ := ctx.Deadline()
		left := max(time.Until(deadline), time.Millisecond)
		opening.Queue(store.LimitTransactionToDeadlineQuery, fmt.Sprintf("%dms", store.AtLeastMilliseconds(left)))
	}
	locked := true
	if wait {
		queueRoomLock(opening, room)
	} else {
		opening.Queue(tryLockRoomTxStatement, room).QueryRow(func(row pgx.Row) error { return row.Scan(&locked) })
	}
	tx := &roomTx{roomConn: conn.Conn()}
	if err := store.SendBatch(ctx, tx, opening); err != nil {
		tx.end()
		return fmt.Errorf("lock document room: %w", err)
	}
	defer tx.end()
	if !locked {
		return errRoomLockBusy
	}
	return fn(ctx, tx)
}

type roomTx struct {
	*roomConn
	closed bool
}

type roomConn = pgx.Conn

var _ pgx.Tx = (*roomTx)(nil)

// Begin opens no nested transaction. pgx would open a savepoint here, which no room writer wants:
// each is one transaction of a few statements, and a savepoint would be another round trip under
// the document's lock.
func (tx *roomTx) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("a room writer's transaction opens no nested transaction")
}

// Commit ends the transaction, as pgx's own does: a COMMIT the database answers with ROLLBACK -
// a transaction already aborted - is reported as pgx.ErrTxCommitRollback rather than taken for a
// commit. A COMMIT that the database answers with COMMIT is stored, whatever error follows that
// answer (store.Commit). A COMMIT pgx never sent, since ctx had ended, leaves the transaction open with the
// document's lock, for its writer's rollback to end (end); any other failure ended the
// transaction or the connection.
func (tx *roomTx) Commit(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tag, err := tx.Exec(ctx, `commit`)
	tx.closed = err == nil || !pgconn.SafeToRetry(err)
	if store.AnsweredCommit(tag) {
		return nil
	}
	if err != nil {
		return err
	}
	if tag.String() == "ROLLBACK" {
		return pgx.ErrTxCommitRollback
	}
	return nil
}

// Rollback ends a transaction that did not commit, and answers pgx.ErrTxClosed for one already
// ended, so a caller may defer it beside its commit as it defers pgx's own.
func (tx *roomTx) Rollback(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	_, err := tx.Exec(ctx, `rollback`)
	return err
}

func (tx *roomTx) end() {
	if tx.closed {
		return
	}
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_ = tx.Rollback(ctx)
}

// LargeObjects is the one method of pgx.Tx this transaction cannot answer: pgx builds the handle
// from a transaction of its own. No room writer reads or writes a large object.
func (tx *roomTx) LargeObjects() pgx.LargeObjects {
	panic("a room writer's transaction has no large objects")
}

func (tx *roomTx) Conn() *pgx.Conn {
	return tx.roomConn
}

func (p *PgVersioned) holdPruneRoom(ctx context.Context, room string) (*pgx.Conn, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	lock := p.acquireRoomLock(room)
	if err := lock.sem.Acquire(ctx, 1); err != nil {
		p.releaseRoomLock(room, lock)
		return nil, nil, err
	}
	unhold := func() {
		lock.sem.Release(1)
		p.releaseRoomLock(room, lock)
	}
	select {
	case p.pruneSlots <- struct{}{}:
	case <-ctx.Done():
		unhold()
		return nil, nil, ctx.Err()
	}
	conn, err := p.store.Pool.Dedicated(ctx, pruneApplicationPrefix+p.processID)
	if err != nil {
		<-p.pruneSlots
		unhold()
		return nil, nil, fmt.Errorf("acquire document prune connection: %w", err)
	}
	return conn, func() {
		closeCtx, cancel := duty.LeaseCall()
		defer cancel()
		if err := conn.Close(closeCtx); err != nil {
			logTo(p.logger).Error("dispatch: close the document prune's connection", "room", room, "error", err)
		}
		<-p.pruneSlots
		unhold()
	}, nil
}

const pruneApplicationPrefix = "dispatch-prune "

func (p *PgVersioned) holdRoom(ctx context.Context, room string, wait bool, acquire func(context.Context) (*pgxpool.Conn, error)) (*pgxpool.Conn, context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, ctx, nil, err
	}
	lock := p.acquireRoomLock(room)
	if wait {
		if err := lock.sem.Acquire(ctx, 1); err != nil {
			p.releaseRoomLock(room, lock)
			return nil, ctx, nil, err
		}
	}
	conn, err := acquire(ctx)
	if err != nil {
		if wait {
			lock.sem.Release(1)
		}
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, err
	}
	if !wait && !lock.sem.TryAcquire(1) {
		conn.Release()
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, errRoomLockBusy
	}
	marked, releaseMark := poolguard.HoldsConnection(ctx)
	return conn, marked, func() {
		releaseMark()
		conn.Release()
		lock.sem.Release(1)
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
		lock = &roomLock{sem: semaphore.NewWeighted(1)}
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
