// Package editortexts remembers, for each document, what the document editor's code has already said of
// its texts, so that an upload does not ask again: which long texts that code wrote (package blockcut),
// and which blocks of an upload read as the stored ones in their place, though they are spelled otherwise
// (package docupload). A row of document_editor_texts is only ever a saving: what it does not hold is
// read once more.
package editortexts

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const writtenThatStandSQL = `array(
		select distinct sum from unnest(excluded.written || kept.written) known (sum)
		where sum = any ($3::bytea[]) order by sum)`

const keepWrittenStatement = `
	insert into document_editor_texts as kept (artifact_id, written) values ($1, $2)
	on conflict (artifact_id) do update set written = ` + writtenThatStandSQL + `
	where kept.written is distinct from ` + writtenThatStandSQL

// KeepWritten keeps which long texts of markdown the editor's code wrote, and forgets those that stand
// in it no more. It queues nothing where that code wrote none of them. layout is the layout of markdown.
func KeepWritten(b *store.WriteBatch, artifactID, markdown string, layout *pmdoc.Layout) {
	if long, written := blockcut.Sums(markdown, layout); len(written) > 0 {
		b.Queue("keep the sums of the long texts that the editor's code wrote", keepWrittenStatement, artifactID, written, long)
	}
}

const keepAlikeStatement = `
	insert into document_editor_texts as kept (artifact_id, alike) values ($1, $2)
	on conflict (artifact_id) do update
	set alike = (kept.alike || excluded.alike)[greatest(1, cardinality(kept.alike || excluded.alike) + 1 - $3::int):]`

const mostAlike = 4096

// KeepAlike keeps the sums of docupload.Reading.Alike beside the newest earlier ones.
func KeepAlike(b *store.WriteBatch, artifactID string, sums [][]byte) {
	if len(sums) > 0 {
		b.Queue("keep which blocks of an upload read as the stored ones", keepAlikeStatement, artifactID, sums, mostAlike)
	}
}

// WithWritten is document, whose layout says which of its long texts the editor's code wrote.
func WithWritten(ctx context.Context, q store.Queryer, artifactID string, document *pmdoc.RenderedDocument) (*pmdoc.RenderedDocument, error) {
	return blockcut.WithKnown(document, func() ([][]byte, error) {
		return sumsOf(ctx, q, `select written from document_editor_texts where artifact_id = $1`, artifactID)
	})
}

// Alike are the sums that KeepAlike kept for the document.
func Alike(ctx context.Context, q store.Queryer, artifactID string) ([][]byte, error) {
	return sumsOf(ctx, q, `select alike from document_editor_texts where artifact_id = $1`, artifactID)
}

func sumsOf(ctx context.Context, q store.Queryer, statement, artifactID string) (sums [][]byte, err error) {
	if err := q.QueryRow(ctx, statement, artifactID).Scan(&sums); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read what the editor's code said of the texts of document %s: %w", artifactID, err)
	}
	return sums, nil
}
