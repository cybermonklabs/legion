package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const sumsThatStaySQL = `array(
		select block.sum from unnest($3::bytea[]) with ordinality as block (sum, place)
		where block.sum in (select unnest(excluded.sums) union all select unnest(kept.sums))
		order by block.place)`

const keepEditorBlocksStatement = `
	insert into document_editor_blocks as kept (artifact_id, sums) values ($1, $2)
	on conflict (artifact_id) do update set sums = ` + sumsThatStaySQL + `
	where kept.sums is distinct from ` + sumsThatStaySQL

func queueEditorBlocks(b *store.WriteBatch, artifactID, markdown string, layout *pmdoc.Layout) {
	if long, byEditor := blockcut.Sums(markdown, layout); len(byEditor) > 0 {
		b.Queue("keep the sums of the long texts that the editor's code wrote", keepEditorBlocksStatement, artifactID, byEditor, long)
	}
}

func (s *Service) withEditorBlocks(ctx context.Context, artifactID string, document *pmdoc.RenderedDocument) (*pmdoc.RenderedDocument, error) {
	if _, edits := s.codec.Editor(); !edits || document == nil {
		return document, nil
	}
	return blockcut.WithKnown(document, func() (sums [][]byte, err error) {
		err = s.queryFrom(ctx).QueryRow(ctx, `select sums from document_editor_blocks where artifact_id = $1`, artifactID).Scan(&sums)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read which texts of document %s the editor's code wrote: %w", artifactID, err)
		}
		return sums, nil
	})
}
