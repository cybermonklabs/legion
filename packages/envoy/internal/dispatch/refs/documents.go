package refs

import (
	"context"
	"fmt"
)

// ForgetDocument deletes what the reference tables hold for the document artifactID, inside the
// transaction that is about to delete the document's own row (api's removeTestArtifact, the test
// hook's physical removal): the refs rows written from it, the rows it owes the re-index queues,
// the backoff its own mentions were deferred under (ClearExcerptBackoff's row), the version its
// mentions' excerpts were last checked at (reference_excerpt_freshness), and the version they are
// owed whole at (reference_excerpt_owed, OweExcerpts). None of them carries a foreign key to
// artifacts(id), so each would outlive the document. Every one of them is keyed by the document's
// uuid (refs.from_id, refs_grammar_owed.id, refs_forms_owed.id, refs_store_forms_owed.id,
// refs_result_forms_owed.id, refs_decisions_forms_owed.id, refs_decisions_forms_seed_owed.id,
// reference_excerpt_backoff.artifact_id, reference_excerpt_freshness.artifact_id,
// reference_excerpt_owed.artifact_id), and a document minted later at the same reference key is a
// new uuid, so it inherits none of them: a row left here would sit unread rather than reach
// anybody.
//
// What points at the document is left where it stands: a citation names the reference key, not
// the row, so it resolves to nothing until a later document at the same address takes the key.
//
// The queue rows are keyed by kind and id, and a document is owed under two kinds of the whole
// grammar's queue - `artifact`, its own block index, and `scope`, the sources around it - so the
// id alone is read there. The forms queue is settled after the delete from refs, which owes it the
// document whose edges it deletes (migration 20261117025906), with the excerpt freshness and owed
// row in that same statement. The queues that delete relays into - the result forms queue, the
// store forms queue and the live Decisions queue - are settled in the statement that deletes the
// backoff: the delete from the forms queue relays the row it removes into all three while the
// document's row still stands, and a delete beside it would run before the relay. The Decisions
// bootstrap queue's row goes in that statement too, since nothing relays into it.
func ForgetDocument(ctx context.Context, q Execer, artifactID string) error {
	if _, err := q.Exec(ctx, `delete from refs where from_kind = 'artifact' and from_id = $1`, artifactID); err != nil {
		return fmt.Errorf("delete the references of the removed document %s: %w", artifactID, err)
	}
	if _, err := q.Exec(ctx, `
		with grammar as (delete from refs_grammar_owed where id = $1::uuid),
		freshness as (delete from reference_excerpt_freshness where artifact_id = $1::uuid),
		owed as (delete from reference_excerpt_owed where artifact_id = $1::uuid)
		delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid
	`, artifactID); err != nil {
		return fmt.Errorf("settle the index owed by the removed document %s and delete its excerpt freshness and owed row: %w", artifactID, err)
	}
	if _, err := q.Exec(ctx, `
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
