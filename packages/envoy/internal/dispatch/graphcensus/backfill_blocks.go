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

func writeBlockBatch(ctx context.Context, database *store.Store, batch []blockRow, rule int) (written []blockRow, tuples int64, err error) {
	documents := func(batch []blockRow) []string {
		documents := make([]string, len(batch))
		for index, row := range batch {
			documents[index] = row.artifactID
		}
		return documents
	}
	err = writeUnderOwners(ctx, database, "blocks", batch,
		func(ctx context.Context, tx pgx.Tx, batch []blockRow) error {
			return lockDocumentOwners(ctx, tx, `id = any($1::uuid[])`, documents(batch))
		},
		func(ctx context.Context, tx pgx.Tx, batch []blockRow) error {
			if err := lockBlockIndexRows(ctx, tx, documents(batch)); err != nil {
				return err
			}
			held, stated, err := writeHeldBlocks(ctx, tx, batch, rule)
			written, tuples = append(written, held...), tuples+stated
			return err
		})
	return written, tuples, err
}

func writeHeldBlocks(ctx context.Context, tx pgx.Tx, batch []blockRow, rule int) ([]blockRow, int64, error) {
	held, err := heldBlockRows(ctx, tx, batch)
	if err != nil || len(held) == 0 {
		return nil, 0, err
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
	var stated int64
	if err := tx.QueryRow(ctx, `
		select count(*) from graph_tuples
		where from_kind = $1 and from_id = any($2::text[]) and to_kind = '`+graphstore.KindValue+`' and `+
		kindIn("kind", []string{graphstore.AttributeVisibility, graphstore.AttributeState, graphstore.AttributeProject, graphstore.AttributeParties}),
		refs.BlockNodeKind, addresses).Scan(&stated); err != nil {
		return nil, 0, fmt.Errorf("count the base attributes a block batch states: %w", err)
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
	return held, int64(len(tuples)) + stated, nil
}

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

var HeldBlockRowsStatement = `
		select d.artifact_id::text, d.block_id
		from document_blocks d
		join unnest($1::text[], $2::text[]) as b (artifact_id, block_id)
			on d.artifact_id = b.artifact_id::uuid and d.block_id = b.block_id
		where d.node_kind is null and not ` + refs.DocumentRetired(`d.artifact_id`) + `
		order by d.artifact_id, d.block_id
		for update of d
	`
