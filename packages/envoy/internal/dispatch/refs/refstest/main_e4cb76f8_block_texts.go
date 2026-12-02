package refstest

// MainE4cb76f8BlockTextAt is the statement of refs.BlockTextAt (internal/dispatch/refs/block_texts.go,
// BlockTextAt) as main has it at commit e4cb76f8 of cybermonklabs/legion, frozen: the oracle a
// pinned read of a block text under the block-text rule is held to, which reads
// document_block_texts by name as every build before the rule does. It binds the document as $1,
// the block as $2 and the version as $3, and answers whether the document has the version, whether
// a block-aware build indexed it, the document's earliest indexed version, the block's latest text
// at or before the version, and the latest version that recorded the block deleted; main's
// BlockTextAt answers no text where the version is not indexed. dispatch://INFRA-7288's contract
// pull request deletes it with document_block_texts.
const MainE4cb76f8BlockTextAt = `
		select exists (select 1 from artifact_versions where artifact_id = $1 and number = $3),
		       exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $3),
		       (select min(version) from document_indexed_versions where artifact_id = $1),
		       (select text from document_block_texts where artifact_id = $1 and block_id = $2 and version <= $3
		        order by version desc limit 1),
		       (select max(version) from document_block_texts where artifact_id = $1 and block_id = $2 and text is null)
	`

// MainE4cb76f8BlockTextsUpsert is the statement with which refs.BlockIndexing.Queue
// (internal/dispatch/refs/blocks.go) records a version's block texts as main has it at commit
// e4cb76f8 of cybermonklabs/legion, frozen: what a build of an earlier release runs against
// document_block_texts, directly, during an overlap or after a rollback. It binds the document as
// $1, the version as $2, and the block ids and their texts (null for a deletion) as $3 and $4.
const MainE4cb76f8BlockTextsUpsert = `
			insert into document_block_texts (artifact_id, block_id, version, text)
			select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
			on conflict (artifact_id, block_id, version) do update set text = excluded.text
		`
