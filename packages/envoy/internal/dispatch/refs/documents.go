package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ForgetDocument(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return store.AsOwner(ctx, tx, store.OwnerWritesTextReferences, func(tx pgx.Tx) error { return forgetDocument(ctx, tx, artifactID) })
}

func forgetDocument(ctx context.Context, q Execer, artifactID string) error {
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
		-- kept for one release: one-source-ref-repair
		one_source as (delete from refs_one_source_owed where kind = 'artifact' and id = $1::uuid),
		-- kept for one release: one-source-ref-repair
		one_source_seed as (delete from refs_one_source_seed_owed where kind = 'artifact' and id = $1::uuid),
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

func DocumentIsCited(ctx context.Context, q store.Queryer, artifactID, refKey string) (bool, error) {
	var cited bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from text_links l
			where (`+LinkedTo("l", "'artifact'", "$2")+`
					or l.to_kind = 'block' and l.to_id collate "C" >= $2 || '#' and l.to_id collate "C" < $2 || '$')
				and not (l.from_kind = 'artifact' and l.from_id = $1) and not `+linkOfDirectPost("l")+`)
	`, artifactID, refKey).Scan(&cited); err != nil {
		return false, fmt.Errorf("read what cites the document %s: %w", artifactID, err)
	}
	return cited, nil
}
