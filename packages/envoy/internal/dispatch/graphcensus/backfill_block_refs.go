package graphcensus

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockRefRow struct {
	artifactID, blockID string
	address             string
	kind, toKind, toID  string
	createdAt           time.Time
	sourceSeq           *int64
	event               int64
	blockNodeStands     bool
}

func backfillBlockRefs(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: "block_ref"}
	after := []any{"", "", "", ""}
	for {
		batch, err := readBlockRefRows(ctx, database, after)
		if err != nil {
			return done, err
		}
		if len(batch) == 0 {
			break
		}
		last := batch[len(batch)-1]
		after = []any{last.address, last.kind, last.toKind, last.toID}
		writable := make([]blockRefRow, 0, len(batch))
		for _, row := range batch {
			if !row.blockNodeStands {
				done.Skipped++
				continue
			}
			writable = append(writable, row)
		}
		if len(writable) > 0 {
			written, err := retryBlockRefBatch(ctx, database, writable)
			if err != nil {
				return done, err
			}
			done.Rows += written
			done.Tuples += written
		}
		if len(batch) < backfillBatch {
			break
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from block_refs r
		where r.node_kind is null and octet_length(r.from_node) <= `+addressBound+`
		  and octet_length(r.to_id) <= `+addressBound+`
		  and not `+refs.DocumentRetired(`r.artifact_id`)).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the block references still naming no node: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

func readBlockRefRows(ctx context.Context, database *store.Store, after []any) ([]blockRefRow, error) {
	rows, err := database.Pool.Query(ctx, BlockRefRowsStatement, after[0], after[1], after[2], after[3], backfillBatch, graphstore.NoEvent)
	if err != nil {
		return nil, fmt.Errorf("read the block references naming no node: %w", err)
	}
	defer rows.Close()
	var batch []blockRefRow
	for rows.Next() {
		var row blockRefRow
		if err := rows.Scan(&row.artifactID, &row.blockID, &row.address, &row.kind, &row.toKind,
			&row.toID, &row.createdAt, &row.sourceSeq, &row.event, &row.blockNodeStands); err != nil {
			return nil, fmt.Errorf("read a block reference naming no node: %w", err)
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

var BlockRefRowsStatement = `
		select r.artifact_id::text, r.block_id, r.from_node, r.kind, r.to_kind, r.to_id,
		       r.created_at, r.source_seq, coalesce((
		           select case when e.type = 'references.published'
		                       then coalesce((e.payload->>'version_event_id')::bigint, $6)
		                       else e.id end
		           from events e where e.id = r.source_seq
		       ), r.source_seq, $6),
		       ` + blockNodeStands(`r`) + `
		from block_refs r
		where r.node_kind is null and octet_length(r.from_node) <= ` + addressBound + `
		  and octet_length(r.to_id) <= ` + addressBound + `
		  and (r.from_node, r.kind, r.to_kind, r.to_id) > ($1, $2, $3, $4)
		  and not ` + refs.DocumentRetired(`r.artifact_id`) + `
		order by r.from_node, r.kind, r.to_kind, r.to_id
		limit $5
	`

func blockNodeStands(alias string) string {
	return `coalesce((select true from graph_nodes block
		where block.kind = '` + refs.BlockNodeKind + `' and block.id = ` + alias + `.from_node
			and block.state <> '` + graphstore.StateGone + `' limit 1), false)`
}

const blockRefBatchTries = 5

var blockRefBatchBackoff = retry.Backoff{Base: 100 * time.Millisecond, Cap: time.Second}

// retryBlockRefBatch tries a batch that deadlocked again. A batch locks what its references name before it takes them, and
// a change of such an item's keys waits there. An item that is created only now has no row to lock, and its creation gives
// its keys to the references that already name it in no order, so a batch can still deadlock with a creation.
func retryBlockRefBatch(ctx context.Context, database *store.Store, batch []blockRefRow) (int64, error) {
	for try := 1; ; try++ {
		written, err := writeBlockRefBatch(ctx, database, batch)
		if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			return written, err
		}
		if try == blockRefBatchTries {
			first := batch[0]
			return 0, fmt.Errorf("the batch from reference %q of block %s to %s %s on deadlocked %d times; every batch before it is written, and another run goes on from it: %w",
				first.kind, first.address, first.toKind, first.toID, try, err)
		}
		if err := clock.Real().Sleep(ctx, blockRefBatchBackoff.Ceiling(try)); err != nil {
			return 0, fmt.Errorf("wait before a deadlocked block reference batch is tried again: %w", err)
		}
	}
}

func writeBlockRefBatch(ctx context.Context, database *store.Store, batch []blockRefRow) (int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the block reference batch: %w", err)
	}
	defer tx.Rollback(ctx)
	documents := make([]string, 0, len(batch))
	for _, row := range batch {
		documents = append(documents, row.artifactID)
	}
	if err := lockBlockDocuments(ctx, tx, documents); err != nil {
		return 0, err
	}
	if err := lockBlockRefSources(ctx, tx, batch); err != nil {
		return 0, err
	}
	held, err := heldBlockRefRows(ctx, tx, batch)
	if err != nil {
		return 0, err
	}
	if len(held) == 0 {
		return 0, nil
	}
	tuples := make([]graphstore.Tuple, 0, len(held))
	artifacts := make([]string, 0, len(held))
	blockIDs := make([]string, 0, len(held))
	kinds := make([]string, 0, len(held))
	toKinds := make([]string, 0, len(held))
	toIDs := make([]string, 0, len(held))
	addresses := make([]string, 0, len(held))
	for _, row := range held {
		tuples = append(tuples, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: row.address, Kind: row.kind,
			ToKind: row.toKind, ToID: row.toID,
			At: row.createdAt, Who: backfillActor, SourceEvent: row.event,
			LegacySourceSeq: row.sourceSeq, Asserted: true,
		})
		artifacts = append(artifacts, row.artifactID)
		blockIDs = append(blockIDs, row.blockID)
		kinds = append(kinds, row.kind)
		toKinds = append(toKinds, row.toKind)
		toIDs = append(toIDs, row.toID)
		addresses = append(addresses, row.address)
	}
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		return 0, fmt.Errorf("append the tuples of a block reference batch: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		update block_refs r
		set node_kind = $7, node_address = p.address
		from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[])
			as p (artifact_id, block_id, kind, to_kind, to_id, address)
		where r.artifact_id = p.artifact_id::uuid and r.block_id = p.block_id
		  and r.kind = p.kind and r.to_kind = p.to_kind and r.to_id = p.to_id
	`, artifacts, blockIDs, kinds, toKinds, toIDs, addresses, refs.BlockNodeKind); err != nil {
		return 0, fmt.Errorf("name the nodes of a block reference batch on their rows: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a block reference batch: %w", err)
	}
	return int64(len(held)), nil
}

// lockBlockRefSources locks what the batch's references and their tuples name, before the batch takes a reference.
func lockBlockRefSources(ctx context.Context, tx pgx.Tx, batch []blockRefRow) error {
	var inputs store.GraphSourceLockInputs
	for _, row := range batch {
		document, err := uuid.Parse(row.artifactID)
		if err != nil {
			return fmt.Errorf("lock what the references of document %q name: %w", row.artifactID, err)
		}
		inputs.DocumentIDs = append(inputs.DocumentIDs, document)
		inputs.DocumentToKinds = append(inputs.DocumentToKinds, row.toKind)
		inputs.DocumentToIDs = append(inputs.DocumentToIDs, row.toID)
		inputs.TupleFromKinds = append(inputs.TupleFromKinds, refs.BlockNodeKind)
		inputs.TupleFromIDs = append(inputs.TupleFromIDs, row.address)
		inputs.TupleKinds = append(inputs.TupleKinds, row.kind)
		inputs.TupleToKinds = append(inputs.TupleToKinds, row.toKind)
		inputs.TupleToIDs = append(inputs.TupleToIDs, row.toID)
	}
	return store.LockGraphSources(ctx, tx, store.OwnerWritesTextReferences, inputs)
}

func heldBlockRefRows(ctx context.Context, tx pgx.Tx, batch []blockRefRow) ([]blockRefRow, error) {
	artifacts := make([]string, 0, len(batch))
	blockIDs := make([]string, 0, len(batch))
	kinds := make([]string, 0, len(batch))
	toKinds := make([]string, 0, len(batch))
	toIDs := make([]string, 0, len(batch))
	for _, row := range batch {
		artifacts = append(artifacts, row.artifactID)
		blockIDs = append(blockIDs, row.blockID)
		kinds = append(kinds, row.kind)
		toKinds = append(toKinds, row.toKind)
		toIDs = append(toIDs, row.toID)
	}
	rows, err := tx.Query(ctx, HeldBlockRefRowsStatement, artifacts, blockIDs, kinds, toKinds, toIDs)
	if err != nil {
		return nil, fmt.Errorf("read the block references of a batch again under their documents' locks: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([5]string, error) {
		var key [5]string
		err := row.Scan(&key[0], &key[1], &key[2], &key[3], &key[4])
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan the block references of a batch read again: %w", err)
	}
	still := make(map[[5]string]struct{}, len(keys))
	for _, key := range keys {
		still[key] = struct{}{}
	}
	held := make([]blockRefRow, 0, len(keys))
	for _, row := range batch {
		if _, ok := still[[5]string{row.artifactID, row.blockID, row.kind, row.toKind, row.toID}]; ok {
			held = append(held, row)
		}
	}
	return held, nil
}

var HeldBlockRefRowsStatement = `
		select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id
		from block_refs r
		join unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[])
			as p (artifact_id, block_id, kind, to_kind, to_id)
			on r.artifact_id = p.artifact_id::uuid and r.block_id = p.block_id
			and r.kind = p.kind and r.to_kind = p.to_kind and r.to_id = p.to_id
		where r.node_kind is null and ` + blockNodeStands(`r`) + `
		  and not ` + refs.DocumentRetired(`r.artifact_id`) + `
		order by r.artifact_id, r.block_id, r.to_kind, r.to_id, r.kind
		for update of r
	`
