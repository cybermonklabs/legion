package marks

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ReadDocument stores the version of the document that the person read, and answers the stored mark.
func ReadDocument(ctx context.Context, tx pgx.Tx, login, artifactID string, version int) (model.DocumentRead, error) {
	var stored int
	var at time.Time
	if err := tx.QueryRow(ctx, `
		insert into user_document_reads (login, artifact_id, version) values ($1, $2::uuid, $3)
		on conflict (login, artifact_id) do update set version = excluded.version, read_at = now()
		returning version, read_at
	`, login, artifactID, version).Scan(&stored, &at); err != nil {
		return model.DocumentRead{}, err
	}
	return model.DocumentRead{ArtifactID: artifactID, Version: &stored, ReadAt: &at}, nil
}
