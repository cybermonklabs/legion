package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ForgetDocument deletes what the reference tables hold for the document artifactID, inside the
// transaction that is about to delete the document's own row (api.removeArtifact): the
// refs rows written from it, the rows it owes the re-index queues, the backoff its own mentions
// were deferred under (ClearExcerptBackoff's row), the version its mentions' excerpts were last
// checked at (reference_excerpt_freshness), and the version they are owed whole at
// (reference_excerpt_owed, OweExcerpts). None of them carries a foreign key to artifacts(id), so
// each would outlive the document. Every one of them is keyed by the document's uuid
// (refs.from_id, refs_grammar_owed.id, refs_forms_owed.id, refs_store_forms_owed.id,
// refs_result_forms_owed.id, refs_decisions_forms_owed.id, refs_decisions_forms_seed_owed.id,
// reference_excerpt_backoff.artifact_id, reference_excerpt_freshness.artifact_id,
// reference_excerpt_owed.artifact_id), and a document minted later at the same reference key is a
// new uuid, so it inherits none of them: a row left here would sit unread rather than reach
// anybody.
//
// What points AT the document is left where it stands: a removal is refused while another node
// cites the document or a block of it (DocumentIsCited), and that test is read in this same
// transaction. The indexers of other nodes take neither the issue's row nor this document's
// room lock, so a citation committed after that test still lands. What its row then points at is
// the reference key and not the row: that key resolves to nothing, until a later document of the
// same title on the same issue mints it again, and the citation then reads as a citation of that
// document, as a citation written outside Dispatch does; for a document that held nothing that is
// accepted.
//
// The queue rows are keyed by kind and id, and a document is owed under two kinds of the whole
// grammar's queue - `artifact`, its own block index, and `scope`, the sources around it - so the
// id alone is read there, where a source settling its own index reads both (settleOwed). The
// forms queue is settled after the delete from refs, which owes it the document whose edges it
// deletes (migration 20261117025906), with the excerpt freshness and owed row in that same
// statement, and the queues that delete relays into after that, the result forms queue, the store
// forms queue and the live Decisions queue, in the statement that deletes the backoff: the delete
// from the forms queue relays the row it removes into all three while the document's row still
// stands, and a delete beside it would run before the relay. The Decisions bootstrap queue's row
// goes in that statement too, since nothing relays into it.
//
// Each statement is a try (store.TryWrite, lock_timeout 1 ms): a queue's drain or an indexer holds
// these rows without the issue's owner lock or the document's room, so a row it holds refuses the
// statement at once with store.ErrRowsBusy, which the removal rolls back and waits out outside its
// transaction rather than inside it.
func ForgetDocument(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if _, err := store.TryWrite(ctx, tx, `delete from refs where from_kind = 'artifact' and from_id = $1`, artifactID); err != nil {
		return fmt.Errorf("delete the references of the removed document %s: %w", artifactID, err)
	}
	if _, err := store.TryWrite(ctx, tx, `
		with grammar as (delete from refs_grammar_owed where id = $1::uuid),
		freshness as (delete from reference_excerpt_freshness where artifact_id = $1::uuid),
		owed as (delete from reference_excerpt_owed where artifact_id = $1::uuid)
		delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid
	`, artifactID); err != nil {
		return fmt.Errorf("settle the index owed by the removed document %s and delete its excerpt freshness and owed row: %w", artifactID, err)
	}
	if _, err := store.TryWrite(ctx, tx, `
		-- kept for one release: store-forms-ref-repair
		with store as (delete from refs_store_forms_owed where kind = 'artifact' and id = $1::uuid),
		-- kept for one release: result-forms-ref-repair
		result as (delete from refs_result_forms_owed where kind = 'artifact' and id = $1::uuid),
		-- kept for one release: decisions-ref-repair
		seed as (delete from refs_decisions_forms_seed_owed where kind = 'artifact' and id = $1::uuid),
		-- kept for one release: decisions-ref-repair
		decisions as (delete from refs_decisions_forms_owed where kind = 'artifact' and id = $1::uuid)
		delete from reference_excerpt_backoff where artifact_id = $1::uuid
	`, artifactID); err != nil {
		return fmt.Errorf("settle the relayed forms index owed by the removed document %s and clear its reference excerpt backoff: %w", artifactID, err)
	}
	return nil
}

// DocumentIsCited answers whether any other node cites the document whose id is artifactID and
// whose reference key is refKey, or a block of it. A removal reads it in its transaction, tx, to
// refuse a document somebody's text names (api.artifactIsUntouched), since the row it would delete
// is the row that reference resolves to, and reads it as a try (store.TryRow), as it reads the rest
// of that test: the lock_timeout that test sets would refuse a plain read as soon, but with the
// server's own error, where a try's refusal carries the statement the removal waits for outside
// its transaction (store.Pool.WaitForRefusedTry).
//
// Three tables hold a link by its target, and a citation of a document can be in any of them:
// refs, where a document's, a comment's, a message's and an ask's question's own mentions are;
// block_refs, where the mentions a document's blocks hold are; and ask_block_refs, where a link
// written in an option or in the answer of an ask is, since an ask's own refs row holds the links
// of its question alone (itemBlockLinks).
//
// The document's own mentions are not citations of it: a refs row from it (from_kind 'artifact'
// with its id) and a block_refs row of one of its own blocks go with it (ForgetDocument, the
// artifact row's own cascade). A part of an ask counts whatever its position: a part a later
// revision dropped keeps its link row, and ask_block_refs carries no key to artifacts, so such a
// row would outlive the document as a live part's would.
//
// A block of the document is named by its id's prefix, the reference key and '#', so its blocks'
// ids are exactly those from `<ref_key>#` up to `<ref_key>$`, not including it, in byte order: each
// table is read twice, by an equality on the document's own address through its index of targets,
// and by that range of its blocks in "C" through its block range index (migration
// 20261215080457), whose block kinds the statement writes as literals (blockNodeKinds) so a
// generic plan proves the index's predicate too. A `like` of the prefix in the database's
// collation can use no index, so each such read was a scan of the whole table: on the census of
// 2026-11-28, 991,424 rows of refs and 1,303,188 of block_refs, past five seconds cold.
func DocumentIsCited(ctx context.Context, tx batchSender, artifactID, refKey string) (bool, error) {
	var cited bool
	if err := store.TryRow(ctx, tx, func(row pgx.Row) error { return row.Scan(&cited) },
		documentCitationsQuery, artifactID, artifactID, refKey, refKey+"#", refKey+"$"); err != nil {
		return false, fmt.Errorf("read what cites the document %s: %w", artifactID, err)
	}
	return cited, nil
}

// documentCitationsQuery is DocumentIsCited's statement: $1 and $2 the document's id, $3 its
// reference key, and $4 and $5 the ends of the range of its blocks' ids.
var documentCitationsQuery = `
	select exists(select 1 from refs r
	              where r.to_kind = 'artifact' and r.to_id = $3
	                and not (r.from_kind = 'artifact' and r.from_id = $2))
	       or exists(select 1 from refs r
	                 where r.to_kind in ` + blockNodeKinds + ` and r.to_kind = 'block'
	                   and r.to_id collate "C" >= $4 and r.to_id collate "C" < $5
	                   and not (r.from_kind = 'artifact' and r.from_id = $2))
	       or exists(select 1 from block_refs b
	                 where b.to_kind = 'artifact' and b.to_id = $3 and b.artifact_id <> $1)
	       or exists(select 1 from block_refs b
	                 where b.to_kind in ` + blockNodeKinds + ` and b.to_kind = 'block'
	                   and b.to_id collate "C" >= $4 and b.to_id collate "C" < $5 and b.artifact_id <> $1)
	       or exists(select 1 from ask_block_refs a where a.to_kind = 'artifact' and a.to_id = $3)
	       or exists(select 1 from ask_block_refs a
	                 where a.to_kind in ` + blockNodeKinds + ` and a.to_kind = 'block'
	                   and a.to_id collate "C" >= $4 and a.to_id collate "C" < $5)`
