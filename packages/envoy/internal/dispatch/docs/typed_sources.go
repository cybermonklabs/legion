package docs

import (
	"context"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// typedSources is what the typed-node pass over a version of artifactID reads from this service,
// in tx, the transaction that writes the version (refs.TypedSources): who introduced each of its
// decisions and readings (blockAuthors), and the ask each ask block holding a reading shows
// (readingShownAsks, over tree, the tree the version was rendered from). settled is what a settlement read
// of the document's credited blocks (settlementReconciliation.sources), nil for any other writer.
func typedSources(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, settled *askBlockSources) refs.TypedSources {
	return refs.TypedSources{
		Authors: func(ids []string) (map[string]model.Actor, error) {
			return blockAuthors(ctx, tx, artifactID, ids, settled)
		},
		Shown: func(ids []string) (map[string]refs.ShownAsk, error) {
			return readingShownAsks(ctx, tx, artifactID, tree, ids)
		},
	}
}

// blockAuthors is, of ids, credited blocks of document artifactID (askBlockIDs), each one's author
// as this service records it for a settlement to read, by block id: the author of the write that
// introduced the block, the rule an ask block's row is opened by (askBlockSources.author).
//
//   - A document this transaction seeds (SeedText: an issue's first document, a new upload) is its
//     writer's, every block of it.
//   - A block this transaction's live write added, or whose id its stamp re-minted, is the author
//     that write registers for it (writtenAskAuthors): its own actor, or the one it carried.
//   - Any other is the one the settlement writing the version read (settled), else the one the
//     durable record holds (doc_ask_block_authors, readRecordedAskAuthors): the one browser whose
//     update introduced it, as the room's update observer recorded it.
//   - A block none of those names is the author of the first version that holds it, where that
//     version's row records one author alone (firstVersionAuthors): one writer wrote that version,
//     so that writer introduced the block. A build without the typed-node pass records the authors
//     of ask blocks alone, so a decision or a reading its write added is named this way when this
//     build's block index reaches it.
//
// A block several browsers' update introduced is recorded under SettlementActor, who is nobody,
// and a block whose first version several people wrote is absent: its node takes no author, since
// such a version cannot say which of them introduced it.
func blockAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string, settled *askBlockSources) (map[string]model.Actor, error) {
	authors := make(map[string]model.Actor, len(ids))
	ledger := ledgerFrom(ctx)
	if ledger != nil {
		if seed, seeded := ledger.seeds[artifactID]; seeded {
			for _, id := range ids {
				authors[id] = seed.actor
			}
			return authors, nil
		}
	}
	var written map[string]model.Actor
	if write := ledger.liveWriteFor(artifactID); write != nil && write.actor != nil {
		written = writtenAskAuthors(write)
	}
	var rest []string
	for _, id := range ids {
		if actor, own := written[id]; own {
			authors[id] = actor
		} else {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return authors, nil
	}
	sources := settled
	if sources == nil {
		recorded, err := readRecordedAskAuthors(ctx, tx, artifactID)
		if err != nil {
			return nil, err
		}
		sources = &askBlockSources{recorded: recorded}
	}
	var unnamed []string
	for _, id := range rest {
		if actor, named := sources.author(id, model.Actor{}); named && (actor.Kind != "" || actor.ID != "") {
			authors[id] = actor
		} else {
			unnamed = append(unnamed, id)
		}
	}
	if len(unnamed) == 0 {
		return authors, nil
	}
	first, err := firstVersionAuthors(ctx, tx, artifactID, unnamed)
	if err != nil {
		return nil, err
	}
	maps.Copy(authors, first)
	return authors, nil
}

// firstVersionAuthors is, of ids, blocks of document artifactID, the author of each one's first
// version, by block id: the earliest version a block index stated the block's text at
// (document_block_texts), where that version's row records exactly one author
// (artifact_versions.authors). A block no index has stated, such as one the version being indexed
// introduces, has no first version yet and is absent, and so is one whose first version records
// several authors or none.
//
// Its limit is the deferred index: a version whose write left its blocks to the block-index
// reconciliation (deferBlockIndexBlocks) has its texts stated at the version that reconciliation
// indexes, which can be a later one, so a block such a version introduced can read a later
// version's one writer as its author.
func firstVersionAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string) (map[string]model.Actor, error) {
	rows, err := tx.Query(ctx, `
		select first.block_id, v.authors
		from (
			select t.block_id, min(t.version) as version from document_block_texts t
			where t.artifact_id = $1::uuid and t.block_id = any($2::text[])
			group by t.block_id
		) first
		join artifact_versions v on v.artifact_id = $1::uuid and v.number = first.version
		where jsonb_array_length(v.authors) = 1
	`, artifactID, ids)
	if err != nil {
		return nil, fmt.Errorf("read the first versions of the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	authors := make(map[string]model.Actor, len(ids))
	for rows.Next() {
		var id string
		var written []model.Actor
		if err := rows.Scan(&id, &written); err != nil {
			return nil, fmt.Errorf("scan the first version of a block of %s: %w", artifactID, err)
		}
		if actor := written[0]; actor.Kind != "" || actor.ID != "" {
			authors[id] = actor
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the first versions of the blocks of %s: %w", artifactID, err)
	}
	return authors, nil
}
