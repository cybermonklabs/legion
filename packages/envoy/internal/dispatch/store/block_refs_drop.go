package store

// DeleteDroppedBlockRefs is the block index's delete of the block references a document version
// dropped (refs' queueBlockRefs): of the document $1, each row that names no pair of the version
// ($2 block ids, $3 kinds, $4 target kinds, $5 target ids, one pair each), or, where $6 and $7
// scope the pass to some kinds and blocks, each such row of those alone. The version's insert of
// its pairs follows it in the same transaction.
//
// It first takes the locks of every target the version's pairs name, as the insert's key trigger
// takes them for each row (dispatch_share_item_targets, 20261218184331): each target's name lock
// shared, then the session lock of each conversation file a target resolves through. They are
// taken in an uncorrelated subquery Postgres runs once, before the delete removes any row. Taken
// later, by the insert, a version that drops a reference to an item and adds another to it would
// hold the dropped row, which its delete locked, while its insert waited on the lock a write of
// that item (an issue's or a document's insert, a session's placement) holds; the write's re-read
// of the item's citations would then wait on the dropped row, and Postgres would abort one of the
// two with 40P01. Taken first, the write waits for the whole version or the version for the whole
// write (TestABlockIndexThatDropsAndAddsACitationBesideItsTargetsWriteCommits).
const DeleteDroppedBlockRefs = `
	delete from block_refs r
	-- CONTROL: the one-time filter removed; the insert's key trigger takes the locks after the delete.
	where r.artifact_id = $1 and not exists (
		select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
		where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)
	  and ($6::text[] is null or (r.kind = any($6::text[]) and r.block_id = any($7::text[])))`
