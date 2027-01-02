package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errMoveArchiveUnavailable = errors.New("the document's move archive cannot be built from its stored updates")

var errMoveArchiveGate = fmt.Errorf("%w: a Dispatch process of an earlier release still writes documents without move archives", ErrServiceUnavailable)

type moveArchive struct {
	generation      int64
	deletes         int64
	checkpoint      []byte
	head            *int64
	archivedAt      *int64
	archivedDeletes *int64
	correspondence  moveCorrespondence
}

func (a moveArchive) validAt(generation, deletes int64) bool {
	return a.head != nil && a.archivedAt != nil && a.archivedDeletes != nil &&
		*a.archivedAt == generation && *a.archivedDeletes == deletes
}

const readMoveArchiveStatement = `
	select coalesce(s.generation, 0), s.move_checkpoint, s.move_checkpoint_head, s.move_generation, s.move_deletes,
		s.move_correspondence,
		coalesce((select max(d.delete_count) from artifact_deletions d where d.artifact_id = $1::uuid), 0)
	from (select $1::uuid as artifact_id) a
	left join doc_room_state s on s.artifact_id = a.artifact_id`

func readMoveArchive(ctx context.Context, q store.Queryer, room string) (moveArchive, error) {
	var archive moveArchive
	var correspondence []byte
	if err := q.QueryRow(ctx, readMoveArchiveStatement, room).Scan(&archive.generation, &archive.checkpoint, &archive.head,
		&archive.archivedAt, &archive.archivedDeletes, &correspondence, &archive.deletes); err != nil {
		return moveArchive{}, fmt.Errorf("read the document's move archive: %w", err)
	}
	if len(correspondence) > 0 {
		if err := json.Unmarshal(correspondence, &archive.correspondence); err != nil {
			return moveArchive{}, fmt.Errorf("decode the document's move correspondence: %w", err)
		}
	}
	return archive, nil
}

const hasMoveArchiveSQL = `exists (
	select from doc_room_state s left join artifact_deletions d on d.artifact_id = s.artifact_id
	where s.artifact_id = $1::uuid and s.move_checkpoint_head is not null
		and s.move_generation = s.generation and s.move_deletes = coalesce(d.delete_count, 0)
)`

func hasMoveArchive(ctx context.Context, pool *store.Pool, room string) (bool, error) {
	checks, err := pool.DocumentChecks()
	if err != nil {
		return false, err
	}
	var present bool
	err = checks.QueryRow(ctx, `select `+hasMoveArchiveSQL, room).Scan(&present)
	return present, err
}

const writeMoveArchiveStatement = `
	insert into doc_room_state (artifact_id, move_checkpoint, move_checkpoint_head, move_generation, move_deletes, move_correspondence)
	values ($1::uuid, $2::bytea, $3::bigint, $4::bigint, $5::bigint, $6::text::jsonb)
	on conflict (artifact_id) do update set move_checkpoint = excluded.move_checkpoint,
		move_checkpoint_head = excluded.move_checkpoint_head, move_generation = excluded.move_generation,
		move_deletes = excluded.move_deletes, move_correspondence = excluded.move_correspondence`

const writeMoveCorrespondenceStatement = `
	update doc_room_state set move_correspondence = $2::text::jsonb
	where artifact_id = $1::uuid and move_generation = $3::bigint and move_deletes = $4::bigint`

const advanceMoveCheckpointStatement = `
	update doc_room_state set move_checkpoint = $2::bytea, move_checkpoint_head = $3::bigint
	where artifact_id = $1::uuid and move_checkpoint_head = $4::bigint and move_generation = $5::bigint and move_deletes = $6::bigint`

func earlierMoveProcesses(ctx context.Context, tx pgx.Tx, serialize bool) (bool, error) {
	if serialize {
		if err := processes.LockRegistry(ctx, tx); err != nil {
			return false, err
		}
	}
	return processes.EarlierMoveArchive(ctx, tx)
}

type moveRow struct {
	version int64
	update  []byte
}

func readMoveRows(ctx context.Context, q store.Queryer, room string, after, through int64, cuts *guardedCuts) ([]moveRow, error) {
	rows, err := q.Query(ctx, `
		select version, update from doc_updates
		where artifact_id = $1 and version > $2 and version <= $3
		order by version asc
	`, room, after, through)
	if err != nil {
		return nil, fmt.Errorf("read the document's updates for its move archive: %w", err)
	}
	defer rows.Close()
	var read []moveRow
	for rows.Next() {
		var row moveRow
		if err := rows.Scan(&row.version, &row.update); err != nil {
			return nil, fmt.Errorf("scan a document update for its move archive: %w", err)
		}
		kept, _, err := cuts.split(row.version, row.update)
		if err != nil {
			return nil, err
		}
		row.update = kept
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's updates for its move archive: %w", err)
	}
	return read, nil
}

func queuedRoomRows(ctx context.Context, room string, after, through int64) ([][]byte, bool) {
	if through <= after {
		return nil, true
	}
	queued := make(map[int64][]byte)
	ledger := ledgerFrom(ctx)
	if flush := ledger.flushFor(room); flush != nil {
		for index, class := range flush.classes {
			queued[int64(flush.versions[index])] = class.update
		}
	}
	if write := ledger.liveWriteFor(room); write != nil {
		for index, update := range write.updates {
			queued[int64(write.versions[index])] = update
		}
	}
	updates := make([][]byte, 0, through-after)
	for version := after + 1; version <= through; version++ {
		update, found := queued[version]
		if !found {
			return nil, false
		}
		updates = append(updates, update)
	}
	return updates, true
}

type moveState struct {
	live       *crdt.Doc
	shadow     *moveShadow
	prior      moveCorrespondence
	generation int64
	deletes    int64
	seeded     bool
}

func (m *moveState) release() {
	if m == nil {
		return
	}
	if m.live != nil {
		m.live.Destroy()
	}
	if m.shadow != nil {
		m.shadow.doc.Destroy()
	}
}

func sameMoveState(live *crdt.Doc, shadow *moveShadow) bool {
	return maps.Equal(live.StateVector(), shadow.doc.StateVector()) &&
		sameMoveIDs(crdt.DeleteSetFromDoc(live), crdt.DeleteSetFromDoc(shadow.doc))
}

func loadMoveState(ctx context.Context, q store.Queryer, logger *slog.Logger, room string, through int64, archive moveArchive, generation, deletes int64, extras [][]byte, maxPending int) (*moveState, error) {
	cuts, err := readGuardedCuts(ctx, q, room, through)
	if err != nil {
		return nil, err
	}
	rows, err := readMoveRows(ctx, q, room, 0, through, cuts)
	if err != nil {
		return nil, err
	}
	updates := make([][]byte, 0, len(rows))
	for _, row := range rows {
		updates = append(updates, row.update)
	}
	live, err := documentThrough(ctx, logger, room, persistence.Version(through), memoryUpdates(updates), maxPending)
	if err != nil {
		return nil, err
	}
	if live == nil {
		live = newCappedDocumentCopy(maxPending)
	}
	state := &moveState{live: live, generation: generation, deletes: deletes}
	for _, extra := range extras {
		if err := decodeStoredState(live, extra); err != nil {
			state.release()
			return nil, fmt.Errorf("%w: apply an update this transaction stored: %w", ErrDocumentUnloadable, err)
		}
	}
	if archive.validAt(generation, deletes) {
		state.prior = archive.correspondence
		shadow, err := archivedMoveShadow(archive, rows, extras)
		if err == nil && !sameMoveState(live, shadow) {
			err = fmt.Errorf("%w: its checkpoint and tail read otherwise than its stored updates", errMoveArchiveUnavailable)
		}
		if err != nil {
			if shadow != nil {
				shadow.doc.Destroy()
			}
			logTo(logger).Error("dispatch: a document's move archive does not read as its stored updates; its moved updates wait",
				"room", room, "checkpoint", *archive.head, "through", through, "error", err)
			return state, nil
		}
		state.shadow = shadow
		return state, nil
	}
	shadow, err := seededMoveShadow(rows, extras)
	if err == nil && !sameMoveState(live, shadow) {
		shadow.doc.Destroy()
		shadow, err = nil, fmt.Errorf("%w: its stored updates read otherwise with no garbage collection", errMoveArchiveUnavailable)
	}
	if err != nil {
		logTo(logger).Warn("dispatch: a document's stored updates make no move archive; its moves wait", "room", room, "through", through, "error", err)
		return state, nil
	}
	state.shadow, state.seeded = shadow, true
	return state, nil
}

func archivedMoveShadow(archive moveArchive, rows []moveRow, extras [][]byte) (*moveShadow, error) {
	shadow, err := loadMoveShadow(archive.checkpoint)
	if err != nil {
		return nil, err
	}
	if err := applyMoveRows(shadow, rows, *archive.head, extras); err != nil {
		return shadow, err
	}
	return shadow, nil
}

func seededMoveShadow(rows []moveRow, extras [][]byte) (*moveShadow, error) {
	shadow, err := loadMoveShadow(nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errMoveArchiveUnavailable, err)
	}
	if err := applyMoveRows(shadow, rows, 0, extras); err != nil {
		shadow.doc.Destroy()
		return nil, fmt.Errorf("%w: %w", errMoveArchiveUnavailable, err)
	}
	return shadow, nil
}

func applyMoveRows(shadow *moveShadow, rows []moveRow, after int64, extras [][]byte) error {
	for _, row := range rows {
		if row.version <= after {
			continue
		}
		if err := shadow.apply(row.update); err != nil {
			return fmt.Errorf("apply stored update %d: %w", row.version, err)
		}
	}
	for _, extra := range extras {
		if err := shadow.apply(extra); err != nil {
			return fmt.Errorf("apply an update this transaction stored: %w", err)
		}
	}
	return nil
}

func moveArchiveWrite(room string, state *moveState, projected moveProjection, version int64) (writeStatement, bool, error) {
	full := func(shadow *moveShadow, head int64, correspondence moveCorrespondence) (writeStatement, bool, error) {
		encoded, err := json.Marshal(correspondence)
		if err != nil {
			return writeStatement{}, false, fmt.Errorf("encode the document's move correspondence: %w", err)
		}
		return writeStatement{
			sql:  writeMoveArchiveStatement,
			args: []any{room, crdt.EncodeStateAsUpdateV1(shadow.doc, nil), head, state.generation, state.deletes, string(encoded)},
			what: "write the document's move archive",
		}, true, nil
	}
	switch {
	case state.seeded:
		return full(projected.Shadow, version, projected.Correspondence)
	case !projected.Changes.empty():
		encoded, err := json.Marshal(projected.Correspondence)
		if err != nil {
			return writeStatement{}, false, fmt.Errorf("encode the document's move correspondence: %w", err)
		}
		return writeStatement{
			sql:  writeMoveCorrespondenceStatement,
			args: []any{room, string(encoded), state.generation, state.deletes},
			what: "write the document's move correspondence",
		}, true, nil
	}
	return writeStatement{}, false, nil
}

func decodeMoveRecords(raws []json.RawMessage) (*moveRecord, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	var merged moveRecord
	moved := make(map[string]bool)
	for _, raw := range raws {
		var record moveRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return nil, fmt.Errorf("%w: %v", errMoveRecord, err)
		}
		if len(record.Source) == 0 || len(record.Source) != len(record.Destination) {
			return nil, fmt.Errorf("%w: a move names %d sources and %d destinations", errMoveRecord, len(record.Source), len(record.Destination))
		}
		for _, source := range record.Source {
			if moved[source.BlockID] {
				return nil, fmt.Errorf("%w: block %q moves twice in one update", errMoveRecord, source.BlockID)
			}
			moved[source.BlockID] = true
		}
		merged.Source = append(merged.Source, record.Source...)
		merged.Destination = append(merged.Destination, record.Destination...)
	}
	return &merged, nil
}

func movedContentChanged(update []byte) bool {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	return err != nil || !ids.Inserts.IsEmpty() || !ids.Deletes.IsEmpty()
}

func (p *PgVersioned) pendingMoveRoom(ctx context.Context, tx pgx.Tx, room string) (*pendingRoom, error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending, nil
	}
	read, err := readAppendGate(ctx, tx, room, nil)
	if err != nil {
		return nil, err
	}
	var recovered *int64
	if read.pruneCeiling != nil {
		ceiling, recovering, err := p.recoverPruneTx(ctx, tx, room)
		if err != nil {
			return nil, err
		}
		recovered = ceilingOf(ceiling, recovering)
		if read, err = readAppendGate(ctx, tx, room, recovered); err != nil {
			return nil, err
		}
	}
	pending := recordPendingRoom(ctx, tx, room, read.historyHead(), read.deletes, recovered)
	if pending == nil {
		return nil, errUnjoined
	}
	return pending, nil
}

func (p *PgVersioned) planDerivedMove(ctx context.Context, tx pgx.Tx, room string, stored, head, generation, deletes int64, update []byte, record *moveRecord) (*writeStatement, error) {
	refuse := func(reason string, err error) (*writeStatement, error) {
		if err != nil {
			return nil, fmt.Errorf("%w: room %s: %s: %w", errMoveProjection, room, reason, err)
		}
		return nil, fmt.Errorf("%w: room %s: %s", errMoveProjection, room, reason)
	}
	extras, complete := queuedRoomRows(ctx, room, stored, head)
	if !complete {
		return refuse("the transaction stored updates of the document whose bytes it no longer holds", nil)
	}
	archive, err := readMoveArchive(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	if !archive.validAt(generation, deletes) {
		earlier, err := earlierMoveProcesses(ctx, tx, true)
		if err != nil {
			return nil, err
		}
		if earlier {
			return nil, errMoveArchiveGate
		}
	}
	state, err := loadMoveState(ctx, tx, p.log(), room, stored, archive, generation, deletes, extras, p.maxPendingItems)
	if err != nil {
		return nil, err
	}
	defer state.release()
	if state.shadow == nil {
		return refuse("the document has no move archive that reads as its stored updates", nil)
	}
	projected, err := projectMoveFrame(state.live, state.shadow, state.prior, update, record)
	if err != nil {
		return refuse("the move does not project", err)
	}
	defer projected.Shadow.doc.Destroy()
	if !bytes.Equal(projected.Update, update) {
		return refuse("the move needs a repair that the live write does not publish", nil)
	}
	statement, write, err := moveArchiveWrite(room, state, projected, head+1)
	if err != nil || !write {
		return nil, err
	}
	return &statement, nil
}

type moveCheckpointAdvance struct {
	checkpoint []byte
	previous   []byte
	snapshot   *crdt.Snapshot
	from, to   int64
	generation int64
	deletes    int64
}

func (p *PgVersioned) readMoveCheckpointAdvance(ctx context.Context, q store.Queryer, room string, point int64, cuts *guardedCuts) (*moveCheckpointAdvance, error) {
	archive, err := readMoveArchive(ctx, q, room)
	if err != nil {
		return nil, err
	}
	if !archive.validAt(archive.generation, archive.deletes) {
		return nil, nil
	}
	advance := &moveCheckpointAdvance{
		previous:   archive.checkpoint,
		from:       *archive.head,
		to:         point,
		generation: archive.generation,
		deletes:    archive.deletes,
	}
	if advance.from > point {
		state, err := loadMoveState(ctx, q, p.log(), room, advance.from, archive, archive.generation, archive.deletes, nil, p.maxPendingItems)
		if err != nil {
			return nil, err
		}
		defer state.release()
		if state.shadow == nil {
			return nil, fmt.Errorf("%w: room %s's checkpoint does not read as update %d", errMoveArchiveUnavailable, room, advance.from)
		}
		return advance, nil
	}
	rows, err := readMoveRows(ctx, q, room, *archive.head, point, cuts)
	if err != nil {
		return nil, fmt.Errorf("%w: room %s's updates %d to %d do not read for its move archive: %w", errMoveArchiveUnavailable, room, *archive.head, point, err)
	}
	shadow, err := archivedMoveShadow(archive, rows, nil)
	if shadow != nil {
		defer shadow.doc.Destroy()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: room %s's move archive does not take its updates %d to %d: %w", errMoveArchiveUnavailable, room, *archive.head, point, err)
	}
	advance.snapshot = crdt.CaptureSnapshot(shadow.doc)
	if advance.from < point {
		advance.checkpoint = crdt.EncodeStateAsUpdateV1(shadow.doc, nil)
	}
	return advance, nil
}

func (a *moveCheckpointAdvance) write(ctx context.Context, tx pgx.Tx, room string, point int64) error {
	archive, err := readMoveArchive(ctx, tx, room)
	if err != nil {
		return err
	}
	if !archive.validAt(archive.generation, archive.deletes) {
		return nil
	}
	if a == nil || a.from != *archive.head || a.to != point || a.generation != archive.generation || a.deletes != archive.deletes ||
		!bytes.Equal(a.previous, archive.checkpoint) {
		return fmt.Errorf("%w: room %s's move archive at %d changed during compaction through %d", errMoveArchiveUnavailable, room, *archive.head, point)
	}
	if a.from >= point {
		return nil
	}
	tag, err := tx.Exec(ctx, advanceMoveCheckpointStatement, room, a.checkpoint, a.to, a.from, a.generation, a.deletes)
	if err != nil {
		return fmt.Errorf("advance the document's move checkpoint: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: room %s's move checkpoint did not advance from update %d to %d", errMoveArchiveUnavailable, room, a.from, a.to)
	}
	return nil
}
