package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ForgetDocument deletes the words and the meanings that the index holds of a removed document.
func ForgetDocument(ctx context.Context, tx pgx.Tx, artifact string) error {
	for _, statement := range []string{
		`delete from document_search where artifact_id = $1`,
		`delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`,
		`delete from embeddings where kind = 'document' and id = $1::text`,
		`delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`,
	} {
		if _, err := tx.Exec(ctx, statement, artifact); err != nil {
			return err
		}
	}
	return nil
}
