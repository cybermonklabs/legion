package docs

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const misreadWarning = "dispatch: a document's stored updates do not fold into a state that reads back as them"

type PgVersioned struct {
	persistenceSeams
	store           *store.Store
	locksMu         sync.Mutex
	locks           map[string]*roomLock
	processID       string
	owners          *roomowner.Owners
	roomBus         *roombus.Bus
	openHere        func(room string) bool
	openElsewhere   func(room string) bool
	unfoldableMu    sync.Mutex
	unfoldable      map[string]rowVersion
	foldBufferLimit int64
	foldSlots       chan struct{}
	pruneSlots      chan struct{}
	maxPendingItems int
	closeMargin     time.Duration
	logger          *slog.Logger
	noteStored      atomic.Pointer[func(room string, head int64)]
	headCommitted   func(room string, generation, head int64)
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

//carry:part room_tx.go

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
// Version, the version that history stands at, Generation, the history generation its room
// state row holds (doc_room_state, 0 where no row stands), and log, which a room is charged by.
// All four come from one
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
	apart      [][]byte
	log        storedLog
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
	var apart [][]byte
	stored, err := p.loadStored(ctx, room, nil, false, refuseUncutRows, func(ctx context.Context, head persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		update, err = stateThrough(ctx, p.logger, room, head, updates, p.maxPendingItems)
		if err != nil {
			return err
		}
		guarded, err := cuts.guarded(ctx)
		if err != nil {
			return err
		}
		if sink, deferred := ctx.Value(guardedLoadKey{}).(*guardedPart); deferred {
			*sink = guarded
			return nil
		}
		update, apart, err = stateWithGuarded(ctx, update, guarded, p.maxPendingItems)
		return err
	})
	if err != nil {
		return StoredLoad{}, err
	}
	return StoredLoad{
		Update:     update,
		Version:    persistence.Version(stored.stamp.Version),
		Generation: stored.generation,
		apart:      apart,
		log:        stored,
	}, nil
}

// Load is LoadRoom without the generation: ygo's VersionedPersistence interface, which its
// conformance suite reads, and the read of the callers that build no room from what they load and
// compare no generation (lostAtStoredHead's store read). A socket's
// admission check reads LoadRoom instead (loadTree), because the state it decodes reaches a
// room's load through a preload, which that load takes only while the head and the generation
// the preload carries are still the stored ones (takePreload).
func (p *PgVersioned) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := p.LoadRoom(ctx, room)
	if _, err := wholeState(loaded.Update, loaded.apart, err); err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

// loadStored folds the stored edits up to the version that end reads in the same snapshot, or up to the head
// where end is nil. The stamp and the generation are those of the whole history in both cases, and the rows and
// bytes those of the edits it folds.
func (p *PgVersioned) loadStored(ctx context.Context, room string, end func(context.Context, pgx.Tx) (int64, error), forEdit bool, uncut uncutRows, use func(ctx context.Context, through persistence.Version, updates updateSource, cuts *guardedCuts) error) (storedLog, error) {
	if err := ctx.Err(); err != nil {
		return storedLog{}, err
	}
	var stored storedLog
	err := store.Within(ctx, p.log(), coldReadTimeout, "a stored document's load", func(ctx context.Context) (err error) {
		stored, err = p.loadStoredWithin(ctx, room, end, forEdit, uncut, use)
		return err
	})
	return stored, loadTimedOut(err)
}

func (p *PgVersioned) loadStoredWithin(ctx context.Context, room string, end func(context.Context, pgx.Tx) (int64, error), forEdit bool, uncut uncutRows, use func(ctx context.Context, through persistence.Version, updates updateSource, cuts *guardedCuts) error) (storedLog, error) {
	rooms, err := p.store.Pool.Rooms()
	if err != nil {
		return storedLog{}, err
	}
	tx, err := rooms.Snapshot(ctx, coldReadTimeout)
	if err != nil {
		return storedLog{}, fmt.Errorf("begin document load: %w", err)
	}
	defer store.Rollback(ctx, tx)
	bound := int64(math.MaxInt64)
	if end != nil {
		if bound, err = end(ctx, tx); err != nil {
			return storedLog{}, err
		}
	}
	stored, err := readStoredLogThrough(ctx, tx, room, bound, forEdit)
	if err != nil {
		return storedLog{}, err
	}
	if stored.through == 0 {
		if err := tx.Commit(ctx); err != nil {
			return storedLog{}, fmt.Errorf("commit document load: %w", err)
		}
		return stored, nil
	}
	var cuts *guardedCuts
	if stored.marked {
		if cuts, err = readGuardedCuts(ctx, tx, room, stored.through); err != nil {
			return storedLog{}, err
		}
		cuts.uncut = uncut
	}
	through := persistence.Version(stored.through)
	if err := p.foldRead(ctx, tx, room, through, stored.rows, stored.bytes, "document load", cuts, func(updates updateSource) error {
		return use(ctx, through, updates, cuts)
	}); err != nil {
		return storedLog{}, err
	}
	if stored.rows > 1 {
		p.noted(room, stored.through)
	}
	return stored, nil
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
	tx, err := checks.Snapshot(ctx, 0)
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

// AppendParkedUpdate stores an update that waits for an edit its room has not received
// (storeParkedEntry). The update counts as a change, with its author and a settlement owed, only
// where the document holds another process's update that the entry was not measured on: one that is
// stored and that the room has not taken in, or one that the room took in since (countUnmeasured).
// The gate bounds it as any append. It stores nothing, and answers version 0, when the room's
// instance holds an update that the store never will (roomCursor.refusalDropped), which the gate
// reads under the document's lock (gateAppend, appendRoomTx).
func (p *PgVersioned) AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.appendUpdates(ctx, room, []BrowserUpdate{unplacedUpdate(ctx, update)}, false)
}

func (p *PgVersioned) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	if err := refuseUpdateItemCap(update); err != nil {
		return 0, err
	}
	version, _, err := p.appendUpdatesTx(ctx, tx, room, []BrowserUpdate{{Update: update, ContentChanged: contentChanged, direct: true}}, appendDerived, nil, false)
	return version, err
}

//carry:part room_tx.go

//carry:part prune.go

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

//carry:part prune.go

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
	tx, err := p.pool().Snapshot(ctx)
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
	guarded, err := cuts.guarded(ctx)
	if err != nil {
		return nil, err
	}
	update, err = wholeState(stateWithGuarded(ctx, update, guarded, p.maxPendingItems))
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
	err := p.withRoomTx(ctx, room, true, p.pool(), func(ctx context.Context, tx pgx.Tx) error {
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
			select jsonb_agg(`+guardedMarkerSQL+`)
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
		state, err = wholeState(stateWithGuarded(ctx, kept, guarded, p.maxPendingItems))
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("read a guarded document snapshot: %w", err)
	}
	return state, persistence.Version(version), true, nil
}

//carry:part room_tx.go

//carry:part prune.go

//carry:part rebuild_write.go

const (
	DeleteUpdatesStatement        = `delete from doc_updates where artifact_id = $1`
	DeleteCheckpointStatement     = `delete from doc_checkpoints where artifact_id = $1`
	DeleteSnapshotsStatement      = `delete from doc_snapshots where artifact_id = $1`
	DeleteCompactionOwedStatement = `delete from doc_compaction_owed where artifact_id = $1`
)

var documentDataDeletes = []string{
	DeleteUpdatesStatement,
	DeleteCheckpointStatement,
	DeleteSnapshotsStatement,
	`delete from doc_guarded_ranges where artifact_id = $1`,
	DeleteCompactionOwedStatement,
}

func (p *PgVersioned) Delete(ctx context.Context, room string) error {
	return p.withRoomTx(ctx, room, true, p.pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, deletion := range documentDataDeletes {
			if _, err := tx.Exec(ctx, deletion, room); err != nil {
				return fmt.Errorf("delete document data: %w", err)
			}
		}
		generation, err := announceDocumentReplacement(ctx, tx, room, 0)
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

//carry:part prune.go

//carry:part room_tx.go

//carry:part prune.go

//carry:part room_tx.go

func (p *PgVersioned) pool() *store.Pool {
	return p.store.Pool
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
