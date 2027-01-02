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

// HoldFoldedSpecs is the versions.HoldSpecs of the keyword table. Where the spec of an issue version is one of these versions
// of a document, it locks the cursor row until the fold's transaction ends, so no batch of the pass writes a mark with the
// size from before, and where a batch holds that row it fails at once with lock_not_available. The function that it returns
// gives the marks of those issue versions the size that the words now take in their column. A fold moves the words and
// changes none, and the pass of each release reads another size as words that changed.
func HoldFoldedSpecs(ctx context.Context, tx pgx.Tx, artifactID string, numbers []int) (written func(context.Context) error, err error) {
	var named bool
	if err := tx.QueryRow(ctx, `select exists (select from public.artifacts d, public.search_text_versions v where `+namesFoldedSpecs+`)`, artifactID, numbers).Scan(&named); err != nil {
		return nil, fmt.Errorf("read whether an issue version names a folded version of document %s: %w", artifactID, err)
	}
	if !named {
		return func(context.Context) error { return nil }, nil
	}
	if _, err := tx.Exec(ctx, tryCursorQuery); err != nil {
		return nil, fmt.Errorf("lock the keyword table's cursor for the folded versions of document %s: %w", artifactID, err)
	}
	return func(ctx context.Context) error {
		if _, err := tx.Exec(ctx, stampFoldedSpecs, artifactID, numbers); err != nil {
			return fmt.Errorf("stamp the size of the folded versions of document %s: %w", artifactID, err)
		}
		return nil
	}, nil
}
