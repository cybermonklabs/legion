package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TextsNow is the text of each document as it stands now, by the document's id, with typing that no
// version holds yet. Number is the version whose text it is, and 0 where the text holds newer
// typing. A file, and an id of no document with a version, is not in the answer. Each id is as the
// database spells it (id::text), in the call and in the answer: typing that is not stored yet is
// found by that spelling alone. It is an error inside a transaction.
func (s *Service) TextsNow(ctx context.Context, artifactIDs []string) (map[string]versions.Stored, error) {
	if _, joined := txFromContext(ctx); joined {
		return nil, fmt.Errorf("docs: read documents as they stand now outside every transaction")
	}
	if len(artifactIDs) == 0 {
		return nil, nil
	}
	unstored := make(map[string]bool, len(artifactIDs))
	for _, id := range artifactIDs {
		unstored[id] = s.hasUnstoredEdits(id)
	}
	rows, err := s.store.Pool.Query(ctx, `
		select v.artifact_id::text, v.number, `+versions.TextOf("v")+`,
		       coalesce(`+versions.SchemaVersionOf("v")+`, 0), v.renderer_version,
		       `+editedSinceNewestSQL+`,
		       exists(select 1 from doc_updates where artifact_id = v.artifact_id)
		from unnest($1::uuid[]) wanted(id)
		cross join lateral (
			select id, artifact_id, number, markdown, renderer_version, doc_update_version
			from artifact_versions where artifact_id = wanted.id order by number desc limit 1
		) v where `+versions.IsDocument("v"), artifactIDs)
	if err != nil {
		return nil, fmt.Errorf("read the newest versions and edits of the documents: %w", err)
	}
	type document struct {
		id     string
		stored versions.Stored
		live   bool
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (document, error) {
		var read document
		var changed, edited bool
		err := row.Scan(&read.id, &read.stored.Number, &read.stored.Text,
			&read.stored.SchemaVersion, &read.stored.RendererVersion, &changed, &edited)
		read.live = unstored[read.id] || changed || edited && pmdoc.OtherRenderer(read.stored.RendererVersion)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the newest versions and edits of the documents: %w", err)
	}
	texts := make(map[string]versions.Stored, len(documents))
	for _, read := range documents {
		text := read.stored
		if read.live {
			live, err := s.TextWithSchemaVersion(ctx, read.id)
			switch {
			case err == nil:
				text = live
			case refusesStoredEdits(err):
				s.log().Warn("dispatch: read a document's saved version because its newer edits cannot be read",
					"artifact", read.id, "error", LoggedError(err))
			default:
				return nil, err
			}
		}
		texts[read.id] = text
	}
	return texts, nil
}
