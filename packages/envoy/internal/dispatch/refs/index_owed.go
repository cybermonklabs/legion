package refs

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// owedIndexesNamed is the most documents that one answer names as behind in the block index. It
// counts the others.
const owedIndexesNamed = 20

// BlockIndexBehind is true of an artifact while the block index does not hold its newest version.
func BlockIndexBehind(artifact string) string {
	return `(exists (select 1 from document_block_versions behind_version
		where behind_version.artifact_id = ` + artifact + ` and behind_version.version is null)
		and not ` + DocumentRetired(artifact) + `)`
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
