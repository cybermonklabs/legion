package docs

import (
	"context"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
//     writer's, every block of it. For an issue room indexed under its tree artifact, whose one
//     pass reads every fragment, that is every credited block of each fragment this transaction
//     seeded (seededFragmentAuthors): the ledger records a seed under the document it seeded.
//   - A block this transaction's live write added, or whose id its stamp re-minted, is the author
//     that write registers for it (writtenAskAuthors): its own actor, or the one it carried.
//   - Any other is the one the settlement writing the version read (settled), else the one the
//     durable record holds (doc_ask_block_authors, readRecordedAskAuthors): the one browser whose
//     update introduced it, as the room's update observer recorded it.
//   - A block none of those names is the session that wrote the first version holding it, where
//     that version's row records one author alone and that author is a session
//     (firstVersionAuthors). A build without the typed-node pass records the authors of ask
//     blocks alone, so a decision or a reading its write added is named this way when this
//     build's block index reaches it. That writer is inferred, not recorded: firstVersionAuthors
//     says when it is not the block's author, and why only a session is named this way.
//
// A block several browsers' update introduced is recorded under SettlementActor, who is nobody,
// and a block whose first version several people wrote, or one person, is absent: its node takes
// no author, so its decision waits for a person's review and its reading carries no author.
func blockAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string, settled *askBlockSources) (map[string]model.Actor, error) {
	authors := make(map[string]model.Actor, len(ids))
	ledger := ledgerFrom(ctx)
	var seeded map[string]model.Actor
	if ledger != nil {
		if seed, own := ledger.seeds[artifactID]; own {
			for _, id := range ids {
				authors[id] = seed.actor
			}
			return authors, nil
		}
		seeded = seededFragmentAuthors(ledger, artifactID)
	}
	var written map[string]model.Actor
	if write := ledger.liveWriteFor(artifactID); write != nil && write.actor != nil {
		written = writtenAskAuthors(write)
	}
	var rest []string
	for _, id := range ids {
		if actor, own := seeded[id]; own {
			authors[id] = actor
		} else if actor, own := written[id]; own {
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

// firstVersionAuthors is, of ids, blocks of document artifactID, the session that wrote each one's
// first version, by block id: the earliest version a block index stated the block's text at
// (document_block_texts), where that version's row records exactly one author
// (artifact_versions.authors) and that author is a session (graphstore.AuthorOf). A block no index
// has stated, such as one the version being indexed introduces, has no first version yet and is
// absent, and so is one whose first version records several authors or none, one whose
// version's authors are no JSON array (a row can hold the JSON null, which names nobody), and one
// whose first version a person wrote, or a credential that names nobody.
//
// The one writer of that version is not always the block's author. A version whose write left its
// blocks to the block-index reconciliation (deferBlockIndexBlocks) has its texts stated at the
// version that reconciliation indexes, which can be a later one, so a block such a version
// introduced can read a later version's one writer, perhaps the wrong session, as its author.
// And the earliest version that states an id can hold an earlier block under the same id, one a
// later write deleted. A decision credited that way to a session still waits for a person's
// review, as every decision a session decided does; one credited to a person would be that
// person's own, which waits for nobody's review (decisionread), although no write of theirs made
// it. So a version a person wrote names nobody.
//
// The version is one of the block's own document (refs.BlockDocumentSQL), as refs reads a block's
// first version (blockFirstVersion): for an issue room, whose one pass reads every fragment under
// the room's tree artifact, artifactID is that tree, whose rows of the blocks' texts each record a
// version of the document whose fragment holds the block, which the block's issue_room_blocks row
// names; for a document that is its own room, artifactID itself. A block of an issue room that has
// stood in more than one fragment (refs.MovedRoomBlockSQL) has rows recording versions of more
// than one document, and no row says which, so Dispatch knows no first version of it, and it is
// absent.
//
// The length is read inside a case, which computes jsonb_array_length only for a row whose
// authors is an array: that function refuses a scalar or an object, and its error would fail the
// index of the whole document. An and beside the type test would not keep it off such a row,
// since the planner may evaluate an and's terms in any order.
func firstVersionAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string) (map[string]model.Actor, error) {
	rows, err := tx.Query(ctx, `
		select first.block_id, v.authors
		from (
			select t.artifact_id, t.block_id, min(t.version) as version from document_block_texts t
			where t.artifact_id = $1::uuid and t.block_id = any($2::text[])
			group by t.artifact_id, t.block_id
		) first
		join artifact_versions v on v.artifact_id = `+refs.BlockDocumentSQL("first")+` and v.number = first.version
		where case when jsonb_typeof(v.authors) = 'array' then jsonb_array_length(v.authors) end = 1
		  and not `+refs.MovedRoomBlockSQL("first.artifact_id", "first.block_id")+`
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
		if kind, _, proved := graphstore.AuthorOf(written[0]); proved && kind == graphstore.KindSession {
			authors[id] = written[0]
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the first versions of the blocks of %s: %w", artifactID, err)
	}
	return authors, nil
}

// seededFragmentAuthors is the author of each credited block of every document ledger's
// transaction seeded into the issue room room (SeedText into its fragment), that seed's actor, by
// block id; none where it seeded no fragment of room.
func seededFragmentAuthors(ledger *Ledger, room string) map[string]model.Actor {
	var authors map[string]model.Actor
	for document, seed := range ledger.seeds {
		if string(seed.room) != room || seed.room.isDocument(document) {
			continue
		}
		if authors == nil {
			authors = map[string]model.Actor{}
		}
		maps.Copy(authors, seededAskAuthors(seed))
	}
	return authors
}
