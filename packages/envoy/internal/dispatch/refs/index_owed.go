package refs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// owedIndexesNamed is the most documents that one answer names as behind in the block index. It
// counts the others.
const owedIndexesNamed = 20

// BlockIndexBehind is true of an artifact while the block index does not hold its newest version. The offset keeps it a
// search by the artifact: without it PostgreSQL can join every document that is behind.
func BlockIndexBehind(artifact string) string {
	return `(exists (select 1 from document_block_versions behind_version
		where behind_version.artifact_id = ` + artifact + ` and behind_version.version is null offset 0)
		and not ` + DocumentRetired(artifact) + `)`
}

// BlockTextVersion is the version whose text block, a row of document_blocks, has in the block index. index is the
// document's row of document_block_versions. It names no version while a pass is owed: the block then has the text
// of the last version that was indexed whole, or of a later one where a batch of the pass wrote the block. The
// answer is null where the document has no row.
func BlockTextVersion(block, index string) string {
	return `(case when ` + index + `.version is not null then ` + index + `.version
		when ` + index + `.artifact_id is not null then greatest(` + block + `.changed_version, (
			select max(whole_version.version) from document_indexed_versions whole_version
			where whole_version.artifact_id = ` + block + `.artifact_id))
		end)`
}

// MayHoldBlocks is true of a document that has a block of one of types, a text[], in its newest text
// or among the rows that the block index still holds of an earlier one.
func MayHoldBlocks(artifact, types string) string {
	return `(exists (select 1 from document_blocks indexed_block
		where indexed_block.artifact_id = ` + artifact + ` and indexed_block.type = any(` + types + `))
		or exists (select 1 from (
			select ` + versions.TextOf("newest_version") + ` as text
			from artifact_versions newest_version
			where newest_version.artifact_id = ` + artifact + ` and ` + versions.IsDocument("newest_version") + `
			order by newest_version.number desc limit 1
		) newest_text, unnest(` + types + `) sought(type)
		where strpos(newest_text.text, ':::' || sought.type) > 0))`
}

// IndexOwed is displaymodel.IndexOwed as JSON, or null where no document is behind. documents is a
// relation of the documents that are, with the columns id, issue_key, slug and named: a document
// that the reader may not see is not named, and only counted.
func IndexOwed(documents string) string {
	named := strconv.Itoa(owedIndexesNamed)
	return `(select jsonb_build_object(
			'documents', coalesce(jsonb_agg(jsonb_build_object('artifact_id', owing.id, 'issue', owing.issue_key, 'slug', owing.slug)
				order by owing.place) filter (where owing.named and owing.place <= ` + named + `), '[]'::jsonb),
			'more', count(*) filter (where not owing.named or owing.place > ` + named + `))
		from (
			select id::text, issue_key, slug, named, row_number() over (order by named desc, issue_key, slug, id) as place
			from ` + documents + ` behind_documents
		) owing
		having count(*) > 0)`
}

// BlockIndexesBehind answers which of documents, each a document's ref_key, the block index is behind of. It leaves
// out each document that who may not see.
func BlockIndexesBehind(ctx context.Context, q store.Queryer, who model.Actor, documents []string) (map[string]bool, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	args := []any{documents, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select a.ref_key from artifacts a
		where a.ref_key = any($1) and a.kind = 'doc'
		  and `+VisibleKind(graphstore.KindArtifact, "a.ref_key", "$2")+documentAccess("a", viewer)+`
		  and `+BlockIndexBehind("a.id"), args...)
	if err != nil {
		return nil, fmt.Errorf("read which documents owe their block index: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which documents owe their block index: %w", err)
	}
	behind := make(map[string]bool, len(keys))
	for _, key := range keys {
		behind[key] = true
	}
	return behind, nil
}
