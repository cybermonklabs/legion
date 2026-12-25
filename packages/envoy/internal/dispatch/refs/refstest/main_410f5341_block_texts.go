package refstest

// Main410f5341RecordedBlockTextAt is the statement of refs.RecordedBlockTextAt
// (internal/dispatch/refs/block_texts.go, RecordedBlockTextAt) as main has it at commit 410f5341
// of cybermonklabs/legion, frozen: main added the reader after e4cb76f8, so it has no statement in
// main_e4cb76f8_block_texts.go. It reads document_block_texts by name, as every build before the
// block-text rule does. It binds the document as $1, the block as $2 and the version as $3, and
// answers the text recorded of the block at exactly that version, or "" where the document has no
// such version or the version recorded no text of the block.
const Main410f5341RecordedBlockTextAt = `
		select coalesce((
			select text from document_block_texts where artifact_id = $1 and block_id = $2 and version = $3
			  and exists (select 1 from artifact_versions where artifact_id = $1 and number = $3)
		), '')
	`
