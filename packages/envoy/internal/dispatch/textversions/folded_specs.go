package textversions

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const namesFoldedSpecs = `d.id = $1::uuid and v.kind = 'issue' and v.id = d.issue_key and v.spec_artifact_id = d.id and v.spec_version = any($2::integer[])`

var stampFoldedSpecs = `
	update public.search_text_versions_spec s set spec_vector_bytes = ` + versions.SearchSizeOf("a") + `
	  from public.artifacts d, public.search_text_versions v, public.artifact_versions a
	 where ` + namesFoldedSpecs + ` and a.artifact_id = d.id and a.number = v.spec_version
	   and s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version'`

const tryCursorQuery = `select from public.search_text_versions_fill where id = 1 for update nowait`

// StampFoldedSpecs gives the marks of the issue versions whose spec is one of these versions of a document the size that
// its words now take in their column. A fold moves the words and keeps them, and the pass of each release reads another size
// as words that changed. It runs in the fold's transaction, and holds the cursor row until that ends, so no batch of the
// pass writes a mark with the size from before. Where a batch holds that row, it fails at once with lock_not_available.
func StampFoldedSpecs(ctx context.Context, tx pgx.Tx, artifactID string, numbers []int) error {
	var named bool
	if err := tx.QueryRow(ctx, `select exists (select from public.artifacts d, public.search_text_versions v where `+namesFoldedSpecs+`)`, artifactID, numbers).Scan(&named); err != nil {
		return fmt.Errorf("read whether an issue version names a folded version of document %s: %w", artifactID, err)
	}
	if !named {
		return nil
	}
	if _, err := tx.Exec(ctx, tryCursorQuery); err != nil {
		return fmt.Errorf("lock the keyword table's cursor for the folded versions of document %s: %w", artifactID, err)
	}
	if _, err := tx.Exec(ctx, stampFoldedSpecs, artifactID, numbers); err != nil {
		return fmt.Errorf("stamp the size of the folded versions of document %s: %w", artifactID, err)
	}
	return nil
}
