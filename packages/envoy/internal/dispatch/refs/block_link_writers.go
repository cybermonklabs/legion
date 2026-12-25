package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// blockNonLinkKinds are the kinds of a block's edge that graph_edges answers from no block_refs
// row: its membership of its document (part_of, and the in_document tuple the view spells as it)
// and the relations of the store's own class out of a block (storeArmPointers): a requirement's
// constrained_by, which a person writes on the block's node, and the changed_by_run a run's write
// appends out of it. A read held to the writers of block links takes every other kind of a
// block's edge from block_refs and these from the view, so each edge comes once. No document's
// link writes these: they are the block node's own, so each stands while a document whose block
// is that node is one the reader may read (blockNodeHeld).
var blockNonLinkKinds = append([]string{graphstore.TuplePartOf}, storeArmPointers...)

// blockLinkKind is true of the edge kind kindExpr that a block's link carries (blockNonLinkKinds).
func blockLinkKind(kindExpr string) string {
	return kindExpr + ` not in (` + store.QuoteLiterals(blockNonLinkKinds) + `)`
}

// blockNodeHeld is true of the block node at address while a document whose block is that node
// is one the reader may read (documentBlockReadable): the rule of an edge out of the node itself
// rather than out of a link one document wrote there (blockNonLinkKinds). A block row names its
// node by its store address, or, where it names none, by its node id, and each is probed by its
// own index's key.
func blockNodeHeld(address, seen string, viewer func() string) string {
	return `(exists (select 1 from document_blocks holder where holder.node_kind = '` + BlockNodeKind + `' and holder.node_address = ` + address + `
			and ` + documentBlockReadable("holder", seen, viewer) + `)
		or exists (select 1 from document_blocks holder where holder.node_id = ` + address + ` and holder.node_kind is null
			and ` + documentBlockReadable("holder", seen, viewer) + `))`
}

func documentBlockReadable(block, seen string, viewer func() string) string {
	return `(` + documentOfBlockReadable(block+`.artifact_id`, seen, viewer) + ` and ` + unhiddenKind(BlockNodeKind, blockStoreAddress(block), seen) + `)`
}

func blockStoreAddress(block string) string {
	return `coalesce(` + block + `.node_address, ` + block + `.node_id)`
}

func documentOfBlockReadable(artifactID, seen string, viewer func() string) string {
	return `exists (select 1 from artifacts block_document where block_document.id = ` + artifactID + `
		and ` + documentReadable("block_document", seen, viewer) + ` offset 0)`
}

func writtenBlockReadable(artifactID, blockID, seen string, viewer func() string) string {
	return `(` + documentOfBlockReadable(artifactID, seen, viewer) + `
		and not exists (select 1 from document_blocks written_block where written_block.artifact_id = ` + artifactID + `
			and written_block.block_id = ` + blockID + ` and not ` + unhiddenKind(BlockNodeKind, blockStoreAddress("written_block"), seen) + `))`
}

func linkReadable(row, seen string, viewer func() string) string {
	return linkWritten(row, writtenBlockReadable(`row_writer.artifact_id`, `row_writer.block_id`, seen, viewer))
}

func linkWritten(row, condition string) string {
	return `exists (select 1 from unnest(` + row + `.artifact_ids, ` + row + `.block_ids) as row_writer (artifact_id, block_id) where ` + condition + `)`
}

type blockLinkEnd struct {
	toKind, toID, address string
}

func linksInto(toKind, toID string) blockLinkEnd { return blockLinkEnd{toKind: toKind, toID: toID} }

func linksOutOf(address string) blockLinkEnd { return blockLinkEnd{address: address} }

func (e blockLinkEnd) out() bool { return e.address != "" }

func (e blockLinkEnd) rows(alias string) string {
	if e.out() {
		return alias + `.from_node = ` + e.address
	}
	return alias + `.to_kind = ` + e.toKind + ` and ` + alias + `.to_id = ` + e.toID
}

func (e blockLinkEnd) tuples() string {
	if e.out() {
		return `t.from_id = ` + e.address
	}
	return `t.to_kind = ` + e.toKind + ` and t.to_id = ` + e.toID
}

func (e blockLinkEnd) relation() string {
	if e.out() {
		return `t.kind, t.to_kind, t.to_id`
	}
	return `t.kind, t.from_kind, t.from_id`
}

func (e blockLinkEnd) block() string {
	if e.out() {
		return e.address
	}
	return `newest.from_id`
}

func blockLinkRows(end blockLinkEnd, seen string, viewer func() string) string {
	return `select link.kind, link.from_id, link.to_kind, link.to_id, link.at, link.seq,
				array_agg(link.artifact_id order by link.artifact_id, link.block_id) as artifact_ids,
				array_agg(link.block_id order by link.artifact_id, link.block_id) as block_ids
			from (` + rowArmLinks(end) + `
				union all
				` + tupleArmLinks(end, seen, viewer) + `) link
			group by link.kind, link.from_id, link.to_kind, link.to_id, link.at, link.seq`
}

func rowArmLinks(end blockLinkEnd) string {
	return `select unnoded.kind, unnoded.from_node as from_id, unnoded.to_kind, unnoded.to_id, unnoded.created_at as at, unnoded.source_seq as seq,
					unnoded.artifact_id, unnoded.block_id
				from block_refs unnoded
				where ` + end.rows("unnoded") + ` and ` + rowNamesNoNode(`unnoded.node_kind`) + `
					and ` + blockRefListed("unnoded", "unnoded.to_id")
}

func tupleArmLinks(end blockLinkEnd, seen string, viewer func() string) string {
	narrow := end.tuples() + ` and t.from_kind = '` + BlockNodeKind + `' and not ` + graphstore.FindingIDSQL(`t.from_id`) + `
					and t.kind <> '` + TupleInDocument + `' and t.kind <> '` + graphstore.TuplePartOf + `' and t.to_kind <> '` + graphstore.KindValue + `'
					and not ` + tupleWriterUnreadable(seen, viewer)
	return `select newest.kind, newest.from_id, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq, link_writer.artifact_id, link_writer.block_id
				from (` + graphstore.CurrentTupleRead(end.relation(), `t.kind, t.from_id, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`, narrow) + `) newest
				cross join lateral ` + addressWriters(end.block()) + `
				where newest.asserted
					and link_writer.kind = newest.kind and link_writer.to_kind = newest.to_kind and link_writer.to_id = newest.to_id
					and (newest.kind = 'mentions' or block_ref_listed(block_pointer_targets(` + end.block() + `, newest.kind), newest.to_id))
					and exists (select 1 from graph_nodes live
						where live.kind = '` + BlockNodeKind + `' and live.id = ` + end.block() + ` and live.state <> '` + graphstore.StateGone + `' offset 0)`
}

// tupleWriterUnreadable is true of the tuple t of a block's link that a writer the reader may not
// read wrote, so the link stands at the newest tuple a readable writer wrote. A tuple whose event
// names a document is that document's block of the same id (eventWriterUnreadable). Any other
// tuple is its writer rows at its address: those of its time and its sequence, or of its time
// where either has no sequence and no row matches both, and it is unreadable only where such rows
// exist and the reader may read none of them. A retraction matches no row, since its writer
// deleted its row with it, and stands unless its event names its document.
func tupleWriterUnreadable(seen string, viewer func() string) string {
	sameLink := `link_writer.kind = t.kind and link_writer.to_kind = t.to_kind and link_writer.to_id = t.to_id`
	exactly := `link_writer.created_at = t.at and link_writer.source_seq is not distinct from t.legacy_source_seq`
	writtenAt := `(` + exactly + `
						or link_writer.created_at = t.at and (link_writer.source_seq is null or t.legacy_source_seq is null)
							and not exists (select 1 from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and ` + exactly + `))`
	byRows := `t.asserted
						and exists (select 1 from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and not (` + writtenAt + `))
						and coalesce((select bool_and(not ` + writtenBlockReadable(`link_writer.artifact_id`, `link_writer.block_id`, seen, viewer) + `)
							from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and ` + writtenAt + `), false)`
	return `coalesce(` + eventWriterUnreadable("t", seen, viewer) + `,
						` + byRows + `)`
}

// eventWriterUnreadable is whether the tuple at alias, out of a document block's node, was written
// by a block the reader may not read, where its event names a document: a version, a document's
// creation, an issue's creation with its spec. Its writer is that document's block of the same id,
// wherever the block stands now. It is null where the event names no document.
func eventWriterUnreadable(tuple, seen string, viewer func() string) string {
	return `(select bool_or(not ` + writtenBlockReadable(`writing_document.id`, `substr(`+tuple+`.from_id, strpos(`+tuple+`.from_id, '#') + 1)`, seen, viewer) + `) from events writing_event
						join artifacts writing_document on writing_document.id = ` + store.CastableUUID(`case writing_event.type
							when 'artifact.version' then writing_event.payload->>'artifact_id' when 'artifact.created' then writing_event.payload->'artifact'->>'id'
							when 'issue.created' then writing_event.payload->>'primary_artifact_id' end`) + `
						where writing_event.id = ` + tuple + `.source_event and writing_event.type in ('artifact.version', 'artifact.created', 'issue.created'))`
}

// readableBlockNodeRows is each relation of the store's own class (storeArmPointers) out of a
// document block's node that narrow keeps of the tuples t - those into one node, or those out of
// one block - at the newest of its tuples that a writer the reader may read wrote: a tuple whose
// event names a document is that document's block's (eventWriterUnreadable), as a run's
// changed_by_run out of the blocks a version changed is, and one whose event names none, as a
// requirement's constrained_by written on the block's node, stands while a document whose block
// is that node is one the reader may read (blockNodeHeld). relation is the columns of t the read
// does not fix, and its columns are each relation's kind, block, target, time and sequence.
func readableBlockNodeRows(narrow, relation, seen string, viewer func() string) string {
	narrow += ` and t.from_kind = '` + BlockNodeKind + `' and not ` + graphstore.FindingIDSQL(`t.from_id`) + `
					and t.kind in (` + store.QuoteLiterals(storeArmPointers) + `)
					and not coalesce(` + eventWriterUnreadable("t", seen, viewer) + `, false)`
	return `select newest.kind, newest.from_id, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq
				from (` + graphstore.CurrentTupleRead(relation, `t.kind, t.from_id, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted, t.source_event`, narrow) + `) newest
				where newest.asserted
					and exists (select 1 from graph_nodes live
						where live.kind = '` + BlockNodeKind + `' and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `' offset 0)
					and coalesce(not ` + eventWriterUnreadable("newest", seen, viewer) + `, ` + blockNodeHeld("newest.from_id", seen, viewer) + `)`
}

func addressWriters(address string) string {
	return `(select * from block_refs link_writer
					where link_writer.node_kind = '` + BlockNodeKind + `' and link_writer.node_address = ` + address + ` offset 0) link_writer`
}

// readableLinks is each link of a document's block at the end the read fixes that a writer the
// reader may read wrote: its kind, block, target, time and sequence. graph_edges answers such a
// link by the address it was written from, and two documents can hold one address: a block keeps
// its node id when its document moves (document_blocks.node_id is written once), while the
// document states its links out of the address its ref_key and block id spell each time it is
// indexed, so a document moved out of an issue and a later one at that issue and slug, or one
// moved there, hold the same address. So a link here is read from block_refs with the documents
// that wrote it, and stands while one of them is a block the reader may read
// (writtenBlockReadable); a link whose rows name their node stands at the newest of its tuples a
// writer the reader may read wrote (tupleWriterUnreadable).
func readableLinks(end blockLinkEnd, seen string, viewer func() string) string {
	return `select link.kind, link.from_id, link.to_kind, link.to_id, link.at, link.seq from (` + blockLinkRows(end, seen, viewer) + `) link
			where ` + linkReadable("link", seen, viewer)
}

// heldRefsInto is the arm over refs that a read held to the writers of block links keeps of the
// links into the node kind and target name that a block holds: such a row names no writer, so it
// keeps the rule of its address, as the view's arm over refs does. Its columns are graph_edges' as
// the inbound edge statement reads them.
func heldRefsInto(kind, target, seen string) string {
	return `select r.kind, r.from_kind, r.from_id, r.created_at, r.source_seq, null::text, null::text
			from refs r where r.to_kind = ` + kind + ` and r.to_id = ` + target + ` and r.from_kind = '` + BlockNodeKind + `'
			and r.kind <> '` + graphstore.TuplePartOf + `' and ` + gatedEnd("r.from_kind", "r.from_id", false, seen)
}

func heldLinksInto(kind, target, keyed, keyedIDs, seen string, viewer func() string) string {
	links := `select link.kind, '` + BlockNodeKind + `', link.from_id, link.at, link.seq, null::text, null::text, true
			from (` + readableLinks(linksInto(kind, target), seen, viewer) + `) link where ` + blockLinkKind("link.kind") + `
			union all
			select node.kind, '` + BlockNodeKind + `', node.from_id, node.at, node.legacy_source_seq, null::text, null::text, true
			from (` + readableBlockNodeRows(`t.to_kind = `+kind+` and t.to_id = `+target, `t.kind, t.from_kind, t.from_id`, seen, viewer) + `) node`
	if keyed != "" {
		links += `
			union all
			select link.kind, '` + BlockNodeKind + `', link.from_id, link.at, link.seq, k.node_id, null::text, true
			from ` + keyedIDs + ` k (node_id)
			cross join lateral (` + readableLinks(linksInto(`'`+keyed+`'`, `k.node_id`), seen, viewer) + `) link
			where ` + blockLinkKind("link.kind") + ` and ` + gatedKind(keyed, "k.node_id", seen)
	}
	return links
}

// heldKeyedLinkArms are keyedBlockArm's arms of the block_refs rows into the block k.node_id, of
// storage kind blockKind, for a read held to the writers of block links: that read reads a
// document block's link into the block by its writers (heldLinksInto), so of these rows it keeps
// only the links of the rows another node names, as an answered ask's shaped row names its ask,
// each as graph_edges answers it and under the read's rule of its source.
func heldKeyedLinkArms(blockKind string) []string {
	return []string{keyedTupleArm(blockKind, `b.node_kind <> '`+BlockNodeKind+`'`)}
}

func heldLinksOutOf(kind, id, seen string, viewer func() string) string {
	return `select r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null::text, null::text
			from refs r where r.from_kind = ` + kind + ` and r.from_id = ` + id + ` and r.kind <> '` + graphstore.TuplePartOf + `'
				and ` + gatedEnd("r.to_kind", "r.to_id", true, seen) + `
			union all
			select link.kind, link.to_kind, link.to_id, link.at, link.seq, null::text, null::text
			from (` + readableLinks(linksOutOf(id), seen, viewer) + `) link
			where ` + blockLinkKind("link.kind") + ` and ` + gatedEnd("link.to_kind", "link.to_id", true, seen) + `
			union all
			select node.kind, node.to_kind, node.to_id, node.at, node.legacy_source_seq, null::text, null::text
			from (` + readableBlockNodeRows(`t.from_id = `+id+` and t.to_kind <> '`+graphstore.KindValue+`'`, `t.kind, t.to_kind, t.to_id`, seen, viewer) + `) node
			where ` + gatedEnd("node.to_kind", "node.to_id", true, seen)
}
