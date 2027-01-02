package textversions

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var stampFoldedSpecs = `
	update public.search_text_versions_spec s set spec_vector_bytes = ` + versions.SearchSizeOf("a") + `
	  from public.artifacts d, public.search_text_versions v, public.artifact_versions a
	 where d.id = $1::uuid and v.kind = 'issue' and v.id = d.issue_key and v.spec_artifact_id = d.id and v.spec_version = any($2::integer[])
	   and a.artifact_id = d.id and a.number = v.spec_version
	   and s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version'`

const tryCursorQuery = `select from public.search_text_versions_fill where id = 1 for update nowait`

// HoldFoldedSpecs is the versions.HoldSpecs of the keyword table. For a document of an issue it locks the cursor row until the
// fold's transaction ends, so no batch of the pass writes a mark with the size from before, and where a batch holds that row
// it fails at once with lock_not_available. It does not ask first whether an issue version names one of these versions: a
// batch that is under way could write that issue version after the answer. The function that it returns gives the marks of
// the issue versions that name them the size that the words now take in their column. A fold moves the words and changes
// none, and the pass of each release reads another size as words that changed.
func HoldFoldedSpecs(ctx context.Context, tx pgx.Tx, artifactID string, numbers []int) (written func(context.Context) error, err error) {
	var ofAnIssue bool
	if err := tx.QueryRow(ctx, `select exists (select from public.artifacts where id = $1::uuid and issue_key is not null)`, artifactID).Scan(&ofAnIssue); err != nil {
		return nil, fmt.Errorf("read whether document %s is an issue's: %w", artifactID, err)
	}
	if !ofAnIssue {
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
