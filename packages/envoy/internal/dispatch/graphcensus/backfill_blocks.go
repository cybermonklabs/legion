package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockRow struct {
	artifactID, blockID string
	address, refKey     string
	createdAt           time.Time
	event               int64
	project, session    string
}

func backfillBlocks(ctx context.Context, database *store.Store, rule int) (KindBackfill, error) {
	done := KindBackfill{Kind: refs.BlockNodeKind}
	documents := map[string]struct{}{}
	after := ""
	for {
		rows, err := readBlockRows(ctx, database, after)
		if err != nil {
			return done, err
		}
		if len(rows) == 0 {
			break
		}
		after = rows[len(rows)-1].address
		writable := make([]blockRow, 0, len(rows))
		for _, row := range rows {
			if _, parties := graphstore.SessionScope(row.project, row.session); partiesRefused(parties) {
				done.Skipped++
				continue
			}
			writable = append(writable, row)
		}
		written, tuples, err := writeBlockBatch(ctx, database, writable, rule)
		if err != nil {
			return done, err
		}
		done.Rows += int64(len(written))
		done.Nodes += int64(len(written))
		done.Tuples += tuples
		for _, row := range written {
			documents[row.artifactID] = struct{}{}
		}
		if len(rows) < backfillBatch {
			break
		}
	}
	stale, err := markStaleDocuments(ctx, database, rule)
	if err != nil {
		return done, err
	}
	for _, document := range stale {
		documents[document] = struct{}{}
	}
	done.Owed = int64(len(documents))
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from document_blocks d
		where d.node_kind is null and octet_length(d.node_id) <= `+addressBound+`
		  and not `+refs.DocumentRetired(`d.artifact_id`)).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the blocks still naming no node: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

func readBlockRows(ctx context.Context, database *store.Store, after string) ([]blockRow, error) {
	rows, err := database.Pool.Query(ctx, BlockRowsStatement, after, backfillBatch, graphstore.NoEvent)
	if err != nil {
		return nil, fmt.Errorf("read the blocks naming no node: %w", err)
	}
	defer rows.Close()
	var batch []blockRow
	for rows.Next() {
		var row blockRow
		if err := rows.Scan(&row.artifactID, &row.blockID, &row.address, &row.refKey,
			&row.createdAt, &row.event, &row.project, &row.session); err != nil {
			return nil, fmt.Errorf("read a block naming no node: %w", err)
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

// BlockRowsStatement is readBlockRows' selection: at most $2 of the block rows naming no node
// whose address fits the store's bound and whose document is not retired (refs.DocumentRetired),
// past the address $1, in address order, each with its document's ref_key, when it was written,
// the event that recorded the version it was last written at, or $3, the store's sentinel, where
// none is found, and its document's project and its conversation's session. The documents of the
// rows it selects are the ones the block batch marks (writeBlockBatch), so it is one of the
// statements that decide what this build marks, and it is named so the test that holds the
// marking rule to them reads it (refs.BlockIndexMarkingRule).
//
// It leaves a retired document's rows out because the batch writes nothing of them: a walk that
// listed them would take their documents' owner locks on every run only to read them retired.
// The filter only spares the walk those rows and decides nothing: the selection reads before the
// batch holds any owner lock, so a retirement can commit after it, and the batch's read again
// under the locks (HeldBlockRowsStatement) is the one that leaves out a document retired
// meanwhile. The clause probes artifact_retirements' primary key by each row's document, so each
// batch still reads document_blocks_naming_no_node in its order, from the address $1 on
// (TestTheBackfillsWalksReadOnlyTheirBatch). The documents it selects are those it selected before
// less the retired ones, which take no new version, so the marking rule stays, with its digest
// recorded anew (docs' markingStatementDigests).
//
// Each batch reads document_blocks_naming_no_node (migration 20261119020900) from the address $1
// on: that index holds the rows this walk reads, keyed in its order, and its predicate is the
// walk's own two clauses. node_id's own index is a hash, which keeps no order, so with no other
// index each batch read every row still naming no node and sorted them, and a run took time
// growing with the square of the rows (TestTheBackfillsWalksReadOnlyTheirBatch).
//
// The event is resolved once per (document, changed version) of the batch and joined back to
// the rows, not once per row: every block of one version of one document shares that pair. The
// pairs' lookups are a materialized CTE, so the plan runs them once per batch: inlined, the
// generic plan a prepared statement settles on reran them for each row of the batch, 7,200
// lookups for a batch of 120 rows and 60 pairs. The word `materialized` changes the plan and not
// the rows (TestTheBlockBatchAnswersTheSameRowsWithItsLookupsMaterializedOrNot), so the marking
// rule stays, with its digest recorded anew (docs' markingStatementDigests). Each lookup probes
// events_artifact_version_number (migration 20261119020700) by the document and the version, whose
// expressions it compares as that index writes them, and whose predicate its own type clause
// proves: with no index to serve it, each one read the whole of events, so a run took time growing
// with the square of the data (TestTheBackfillsEventReadsProbeTheirIndexes).
var BlockRowsStatement = `
		with batch as (
			select d.artifact_id, d.block_id, d.node_id, d.created_at, d.changed_version,
			       a.ref_key, a.issue_key, a.project_key, a.session_id
			from document_blocks d
			join artifacts a on a.id = d.artifact_id
			where d.node_kind is null and octet_length(d.node_id) <= ` + addressBound + `
			  and d.node_id > $1 and not ` + refs.DocumentRetired(`d.artifact_id`) + `
			order by d.node_id
			limit $2
		),
		caused as materialized (
			select version.artifact_id, version.changed_version, found.id
			from (
				select distinct artifact_id, issue_key, project_key, changed_version
				from batch
			) version
			left join lateral (
				select e.id from events e
				where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
				      = coalesce(version.issue_key, version.artifact_id::text, version.project_key)
				  and e.type = 'artifact.version'
				  and e.payload->>'artifact_id' = version.artifact_id::text
				  and e.payload->'version'->>'number' = version.changed_version::text
				order by e.id desc limit 1
			) found on true
		)
		select batch.artifact_id::text, batch.block_id, batch.node_id, batch.ref_key,
		       batch.created_at, coalesce(caused.id, $3), coalesce(batch.project_key, ''), coalesce(batch.session_id, '')
		from batch
		left join caused on caused.artifact_id = batch.artifact_id
			and caused.changed_version is not distinct from batch.changed_version
		order by batch.node_id
	`

func writeBlockBatch(ctx context.Context, database *store.Store, batch []blockRow, rule int) ([]blockRow, int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("begin the block batch: %w", err)
	}
	defer tx.Rollback(ctx)
	documents := make([]string, 0, len(batch))
	for _, row := range batch {
		documents = append(documents, row.artifactID)
	}
	if err := lockBlockDocuments(ctx, tx, documents); err != nil {
		return nil, 0, err
	}
	held, err := heldBlockRows(ctx, tx, batch)
	if err != nil {
		return nil, 0, err
	}
	if len(held) == 0 {
		return nil, 0, nil
	}
	nodes := make([]graphstore.Node, 0, len(held))
	tuples := make([]graphstore.Tuple, 0, len(held))
	addresses := make([]string, 0, len(held))
	blockIDs := make([]string, 0, len(held))
	artifacts := make([]string, 0, len(held))
	for _, row := range held {
		project, parties := graphstore.SessionScope(row.project, row.session)
		record := refs.IndexedVersion{RefKey: row.refKey, Writer: backfillActor, Project: project, Parties: parties}
		node, member, fits := refs.BlockInDocument(record, row.blockID, row.createdAt, row.event)
		if !fits {
			return nil, 0, fmt.Errorf("block %s of %s is past the address bound the batch's read holds its rows to", row.blockID, row.refKey)
		}
		nodes = append(nodes, node)
		tuples = append(tuples, member)
		addresses = append(addresses, node.ID)
		blockIDs = append(blockIDs, row.blockID)
		artifacts = append(artifacts, row.artifactID)
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return nil, 0, fmt.Errorf("write the nodes of a block batch: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		update document_blocks d
		set node_kind = $4, node_address = b.address
		from unnest($1::text[], $2::text[], $3::text[]) as b (artifact_id, block_id, address)
		where d.artifact_id = b.artifact_id::uuid and d.block_id = b.block_id
	`, artifacts, blockIDs, addresses, refs.BlockNodeKind); err != nil {
		return nil, 0, fmt.Errorf("name the nodes of a block batch on their rows: %w", err)
	}
	owed := slices.Clone(artifacts)
	slices.Sort(owed)
	if _, err := tx.Exec(ctx, BlockBatchMarkStatement, slices.Compact(owed), rule); err != nil {
		return nil, 0, fmt.Errorf("mark the documents of a block batch owed this release's block index: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("commit a block batch: %w", err)
	}
	return held, int64(len(tuples)) + statedOf(nodes), nil
}

// BlockBatchMarkStatement is writeBlockBatch's mark of the documents $1, the documents of a block
// batch whose rows it named the nodes of, owed this release's block index at the marking rule $2
// (refs.BlockIndexMarkingRule). Every such document is marked, whatever mark it holds: a mark
// standing there is dated again, and keeps the higher of its rule and $2, so a mark of a higher
// rule stays that rule's to drain. Where no mark stands the row takes $2, whatever rule a mark
// cleared before left on it, since the rule is read only where a mark stands (refs.OwedRuleKept).
var BlockBatchMarkStatement = `
	update document_block_versions set store_owed_at = now(),
		store_owed_rule = ` + refs.OwedRuleKept("", "$2::integer") + `
	where artifact_id = any($1::uuid[])
`

func heldBlockRows(ctx context.Context, tx pgx.Tx, batch []blockRow) ([]blockRow, error) {
	artifacts := make([]string, 0, len(batch))
	blockIDs := make([]string, 0, len(batch))
	for _, row := range batch {
		artifacts = append(artifacts, row.artifactID)
		blockIDs = append(blockIDs, row.blockID)
	}
	rows, err := tx.Query(ctx, HeldBlockRowsStatement, artifacts, blockIDs)
	if err != nil {
		return nil, fmt.Errorf("read the blocks of a batch again under their documents' locks: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var key [2]string
		err := row.Scan(&key[0], &key[1])
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan the blocks of a batch read again: %w", err)
	}
	still := make(map[[2]string]struct{}, len(keys))
	for _, key := range keys {
		still[key] = struct{}{}
	}
	held := make([]blockRow, 0, len(keys))
	for _, row := range batch {
		if _, ok := still[[2]string{row.artifactID, row.blockID}]; ok {
			held = append(held, row)
		}
	}
	return held, nil
}

// HeldBlockRowsStatement is heldBlockRows' read of the rows of a batch, the document of $1 and the
// block of $2 beside it, that still name no node and whose document is not retired
// (refs.DocumentRetired), each locked `for update`, in key order. The documents of the rows it
// answers are the ones the block batch marks (BlockBatchMarkStatement), so it is one of the
// statements that decide what this build marks, and it is named so the test that holds the
// marking rule to them reads it (refs.BlockIndexMarkingRule).
//
// It is the read that decides whether the batch writes a retired document's rows, and it writes
// none of them: a retired document keeps its rows as they stood when it was retired. It runs after
// lockBlockDocuments took the documents' owner locks, the lock docs' RetireDocument takes
// (lockArtifactOwner), in a statement of its own, whose snapshot is taken once those locks are
// held: a retirement that committed before it is read, and one that has not waits for the batch's
// transaction to end. The selection's own filter (BlockRowsStatement) was read before the locks,
// so a document retired since passes it, and this read is what leaves it out.
var HeldBlockRowsStatement = `
		select d.artifact_id::text, d.block_id
		from document_blocks d
		join unnest($1::text[], $2::text[]) as b (artifact_id, block_id)
			on d.artifact_id = b.artifact_id::uuid and d.block_id = b.block_id
		where d.node_kind is null and not ` + refs.DocumentRetired(`d.artifact_id`) + `
		order by d.artifact_id, d.block_id
		for update of d
	`
