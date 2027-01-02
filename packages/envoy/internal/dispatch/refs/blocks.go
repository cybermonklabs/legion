package refs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Pointer is one reference a typed block's `block[]` attribute holds (pmdoc.BlockPointer): the
// typed block's id and type, the link that the attribute makes, the block reference it names,
// and the block types the attribute points at (none: any block).
type Pointer struct {
	Block, BlockType string
	Kind             graphstore.LinkKind
	Target           text.Ref
	Targets          []string
}

// BlockNodeKind is what the node and tuple store calls one block of a document, and
// BlockSupertag the supertag every one of them carries. A block's own type - paragraph,
// decision, check - is the `type` column of its row and a supertag of the block schema
// (migration 20261109051232); what makes the row a block is `block`, the supertag of the closed
// list that names one.
const (
	BlockNodeKind = "block"
	BlockSupertag = "block"
)

// BlockRefKindsSQL is a select of every tuple kind the block index writes into block_refs, one
// row each, so of every kind of tuple out of a block that a block_refs row is the projection of: a
// block's mention (blockPairs) and the name of every `block[]` attribute the store's type nodes
// declare, the kind of each pointer that attribute makes (pointerPairs: a pointer's kind is its
// attribute's name as a document writes it, pmdoc.BlockPointer's Attribute, and never its
// store_name). It reads the store's attribute nodes rather than the schema a process installed,
// so it answers the same for every build reading one store: a build older than the store installs
// no attribute whose `since` is above it (pmdoc.Install), and an attribute node stated gone is
// installed by none, while the block_refs rows of its kind stand until a version re-indexes their
// documents. So an attribute node is read at any state. A tuple of any other kind out of a block -
// its placement, in_document and part_of, or one another writer states of it - is no part of that
// projection, and the store census holds the block_refs rows to the tuples of these kinds alone
// (graphcensus).
const BlockRefKindsSQL = `select 'mentions'
		union select attribute.attributes->>'name' from graph_nodes attribute
		where attribute.kind = 'attribute' and attribute.attributes->>'kind' = '` + string(pmdoc.BlockAttributeBlockList) + `'`

// BlockRefKinds reads the kinds BlockRefKindsSQL selects through q. A read whose plan may reach
// graph_nodes only by its key reads them here first, by a statement of its own in the caller's
// transaction, and binds them as a text[] parameter (`t.kind = any($N::text[])`), so the read of
// the store's attribute nodes is no part of its plan: the store's held statement of a document
// (heldDocumentBlocks). An attribute node that names no attribute is no kind.
func BlockRefKinds(ctx context.Context, q store.Queryer) ([]string, error) {
	var kinds []string
	if err := q.QueryRow(ctx, `select array_agg(linked.kind) from (`+BlockRefKindsSQL+`) linked (kind)
		where linked.kind is not null`).Scan(&kinds); err != nil {
		return nil, fmt.Errorf("read the kinds block_refs projects: %w", err)
	}
	return kinds, nil
}

// BlockIndex is what a document's block index holds: each block's row - the sha256 of its text,
// when the row was written and whether it names the block's node - by block id; the links its
// blocks hold, each with the block types it points at, when its row was written, the source
// event it stands at and whether it names its block's node; and the version the document's
// blocks stand at (blockStand), which the revision fence is decided on. respellable is, by block
// id, the version a block's text last changed in, for each block whose changed version another
// renderer version stored or none stamped (pmdoc.OtherRenderer), which a version the document no
// longer has counts as: the next version may hold such a block's tree in this renderer version's
// spelling (BlockIndexing.KeepRespelled). placed is, for the Held of an indexing the transaction
// has queued and not written, the far end that indexing gave each block's part_of, by block id,
// which the store holds only once the write phase has run; it is nil for an index read from the
// tables, whose placements the plan reads from the store. partial says that the index holds only
// what the typed-node pass needs (ReadTypedIndex): the links of typedKinds, and in blocks the node
// of each block that a plan over it placed. Only Whole and PlanDecisionNodes take such an index.
type BlockIndex struct {
	blocks      map[string]storedBlock
	respellable map[string]int
	links       []indexedLink
	stand       blockStand
	placed      map[string]blockFarEnd
	partial     bool
}

// indexedLink is one block_refs row the index holds: its pair, with the node it hangs on where
// that is not its block's (blockPair.nodeKind), when the row was written, the source event it
// stands at, and whether it names its node.
type indexedLink struct {
	blockPair
	createdAt time.Time
	sourceSeq *int64
	named     bool
}

// ReadBlockIndex reads what q's block index holds for artifactID: its blocks, its links,
// each with the block types it points at, so a plan can tell a link whose attribute now names other
// types, and the version its blocks stand at, all in the read phase of the write that plans the
// indexing (PlanBlocks).
func ReadBlockIndex(ctx context.Context, q store.Queryer, artifactID string) (BlockIndex, error) {
	blocks, respellable, err := storedBlocks(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	links, err := storedLinks(ctx, q, artifactID, nil)
	if err != nil {
		return BlockIndex{}, err
	}
	stand, err := readBlockStand(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	return BlockIndex{blocks: blocks, respellable: respellable, links: links, stand: stand}, nil
}

// ReadTypedIndex reads the part of the block index of artifactID that PlanDecisionNodes plans
// against, for a write that leaves the other blocks to a later pass: it holds the owner's lock, and a
// read of every block there would grow with the document.
func ReadTypedIndex(ctx context.Context, q store.Queryer, artifactID string) (BlockIndex, error) {
	links, err := storedLinks(ctx, q, artifactID, typedKinds)
	if err != nil {
		return BlockIndex{}, err
	}
	return BlockIndex{links: links, partial: true}, nil
}

// Whole is i with everything that ReadBlockIndex reads. What i holds stands over what q reads, since
// the write phase of a plan that i is the Held of may not have run.
func (i BlockIndex) Whole(ctx context.Context, q store.Queryer, artifactID string) (BlockIndex, error) {
	if !i.partial {
		return i, nil
	}
	whole, err := ReadBlockIndex(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	for id, placed := range i.blocks {
		if row, stored := whole.blocks[id]; stored {
			row.node = placed.node
			whole.blocks[id] = row
		}
	}
	whole.links = slices.DeleteFunc(whole.links, func(link indexedLink) bool { return slices.Contains(typedKinds, link.kind.String()) })
	whole.links = append(whole.links, i.links...)
	whole.placed = i.placed
	return whole, nil
}

// storedLinks is the rows of block_refs of artifactID, of every kind where kinds is nil.
func storedLinks(ctx context.Context, q store.Queryer, artifactID string, kinds []string) ([]indexedLink, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, `
		select block_id, kind, to_kind, to_id, to_types, created_at, source_seq, node_kind, node_address
		from block_refs where artifact_id = $1 and ($2::text[] is null or kind = any($2::text[]))
	`, artifactID, kinds)
	if err != nil {
		return nil, fmt.Errorf("read the block mentions of %s: %w", artifactID, err)
	}
	defer rows.Close()
	var links []indexedLink
	for rows.Next() {
		var link indexedLink
		var field string
		var nodeKind, nodeAddress *string
		if err := rows.Scan(&link.blockID, &field, &link.target.Kind, &link.target.ID, &link.toTypes,
			&link.createdAt, &link.sourceSeq, &nodeKind, &nodeAddress); err != nil {
			return nil, fmt.Errorf("scan a block mention of %s: %w", artifactID, err)
		}
		link.kind = graphstore.SchemaLink(field)
		link.named = nodeKind != nil && nodeAddress != nil
		// A row marked with a node other than its block's - an ask block's shaped, on the ask's
		// node - is stated out of that node, as its retraction is once the row goes.
		if link.named && *nodeKind != BlockNodeKind {
			link.nodeKind, link.nodeAddress = *nodeKind, *nodeAddress
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the block mentions of %s: %w", artifactID, err)
	}
	return links, nil
}

// indexedBefore is the latest version a pass indexed before version, 0 for none
// (document_indexed_versions): the versions between it and version are the ones this pass covers
// that no pass indexed (textSince). The stand's newest indexed version answers it where that one
// is older than version, as it is on the request path and for an indexing planned on the Held of an
// earlier one in the same transaction; a pass at a version some pass already indexed, or below it,
// reads it.
func indexedBefore(ctx context.Context, q store.Queryer, artifactID string, version int, stand blockStand) (int, error) {
	if stand.latestIndexed == nil {
		return 0, nil
	}
	if *stand.latestIndexed < version {
		return *stand.latestIndexed, nil
	}
	return LatestIndexedBelow(ctx, q, artifactID, version)
}

// textSince is, for each block whose text this pass records (bodies, its text in this version),
// the version that text has stood since and that version's time, which the block's row takes as
// its changed_version and changed_at. It is this version where the pass covers no other. A pass
// covers more than one where writes left their index, or a build before wrote versions during the
// roll, and then the text stands since the earliest of
// the owed versions from which every version up to this one holds a block of that same text, as
// the renderer cuts the version's stored text (versionBlockTexts), read in form, the database's
// form (PlanBlocks), through the accessor (Form.TextOf) with the schema version it declares
// (Form.SchemaVersionOf, 0 for none, as for every version on a schema with no such column). So a
// version that rewrote a block and a later one that left it alone, indexed in one pass, date the
// change to the first, and the text-change time a reader takes from the row (c-spec-tie) is that
// version's. The owed versions are read newest first and only while some block still matches. The
// read is the plan's, in its write's read phase.
func textSince(ctx context.Context, q store.Queryer, form versions.Form, artifactID string, version int, versionAt time.Time, indexedBefore int, bodies []*string) ([]int32, []time.Time, error) {
	since := make([]int32, len(bodies))
	at := make([]time.Time, len(bodies))
	pending := make([]int, len(bodies))
	for index := range bodies {
		since[index], at[index], pending[index] = int32(version), versionAt, index
	}
	if indexedBefore >= version-1 {
		return since, at, nil
	}
	rows, err := q.Query(ctx, `
		select v.number, `+form.TextOf("v")+`, coalesce(`+form.SchemaVersionOf("v")+`, 0), v.created_at
		from artifact_versions v
		where v.artifact_id = $1::uuid and v.number > $2 and v.number < $3 and `+form.IsDocument("v")+`
		order by v.number desc
	`, artifactID, indexedBefore, version)
	if err != nil {
		return nil, nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", artifactID, version, err)
	}
	defer rows.Close()
	for len(pending) > 0 && rows.Next() {
		var number int32
		var stored versions.Stored
		var created time.Time
		if err := rows.Scan(&number, &stored.Text, &stored.SchemaVersion, &created); err != nil {
			return nil, nil, fmt.Errorf("read a version of %s no pass indexed: %w", artifactID, err)
		}
		held := versionBlockTexts(stored)
		standing := pending[:0]
		for _, index := range pending {
			if _, holds := held[*bodies[index]]; holds {
				since[index], at[index] = number, created
				standing = append(standing, index)
			}
		}
		pending = standing
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", artifactID, version, err)
	}
	return since, at, nil
}

// versionBlockTexts is the text of every block of a version's stored text, as the renderer cuts it
// for the block index (versionBlockOffsets). A version that does not read back, or declares a
// schema version this build does not read, holds no block textSince can match.
func versionBlockTexts(stored versions.Stored) map[string]struct{} {
	rendered, offsets, err := versionBlockOffsets(stored)
	if err != nil {
		return nil
	}
	texts := make(map[string]struct{}, len(offsets))
	for _, offset := range offsets {
		texts[rendered[offset.From:offset.To]] = struct{}{}
	}
	return texts
}

// versionBlockOffsets is a version's stored text as the renderer cuts it for the block index: the
// version read back (versions.Stored.Tree, which admits it by the schema version it declares
// before the parse) and rendered with its block offsets, which index that rendering. A file version
// holds no text, and so no block. The error says why this build cannot read a version: its declared
// schema version is one this build does not read, or it does not read back.
func versionBlockOffsets(stored versions.Stored) (string, []pmdoc.BlockOffset, error) {
	if stored.File {
		return "", nil, nil
	}
	tree, err := stored.Tree()
	if err != nil {
		return "", nil, err
	}
	return pmdoc.RenderWithBlockOffsets(tree)
}

// IndexedVersion is what a version's own row and its document's row say of its block index: the
// document's ref_key, which every block's address starts with; the actor the row records as the
// version's writer, which every node and tuple the index writes carries; and the project the
// document belongs to, or for an agent conversation's file the session it is between, which every
// block node the index writes carries (graphstore.Node's Project and Parties). A conversation
// holds no markdown document (api's agentOwnsFilesOnly), so no block has parties today; the record
// keeps the one rule every document's node follows. Issue is the issue that holds the document, ""
// for one a project holds, which a decision's or an ask's tie to another issue is read against
// (DecisionFacts). A version no row records - a caller indexing blocks of its own, as the seed
// does - leaves the writer nobody, the zero actor, exactly as a node of the store written on a
// credential that names nobody carries. A writer whose version row is only queued hands it over
// from what that row will hold (docs' planBlockIndex), since no read of the row answers yet; one
// whose row is stored reads it (ReadIndexedVersion).
type IndexedVersion struct {
	RefKey  string
	Writer  model.Actor
	Project string
	Parties []string
	Issue   string
}

// VersionBlocks is the version a block-index pass indexes (PlanBlocks), the inputs that travel
// together from the writer that wrote or read the version into the plan: the document
// (ArtifactID), what the version's own row says of its index (Record), the version's number and
// its time, its markdown, its rendered blocks (Blocks), the Mentions of its text (Located), its
// `block[]` values (Pointers), and the server's origins its text was read against (Origins),
// whose dashboard URLs are references and which each block's excerpt is cut around (BlockExcerpt);
// what the typed-node pass read of the version (Typed, DecisionFacts), and what the caller states
// beside the pass under the same event (Beside).
type VersionBlocks struct {
	ArtifactID string
	Record     IndexedVersion
	Number     int
	At         time.Time
	Markdown   string
	Blocks     []pmdoc.BlockOffset
	Located    []text.Located
	Pointers   []Pointer
	Origins    text.Origins
	Typed      TypedFacts
	Beside     graphstore.Uncaused
	// PublicationSeq is set only by a late index: its own publication event, rather than the
	// indexed version's cause, supplies the position of a previously unlisted mention.
	PublicationSeq *int64
	// Ages answers since when each changed text stands, for a caller that read them before its
	// lock. With none, the plan reads the versions itself (textSince).
	Ages *TextAges
	// MostWrites is how many rows and links the plan may write (BlockIndexing.Writes) before it answers
	// ErrTooManyBlockWrites. 0 is no limit.
	MostWrites int
	// MostMoves is the same limit for the stored blocks that take another number.
	MostMoves int
}

//carry:part block_indexing.go

//carry:part owed_blocks.go

//carry:part block_indexing.go

//carry:part block_links.go

//carry:part embedding_window_rows.go

//carry:part block_indexing.go

// blockSumHex is a block text's sha256 as document_blocks stores it: the hex of the 32 bytes,
// held in an array so the pass over a document's blocks can hash each one into a buffer of its
// own and compare it against the stored sum with no string made (string(sum[:]) == stored
// allocates nothing).
type blockSumHex [2 * sha256.Size]byte

// blockTextSum writes the sha256 (hex) of a block's text (markdown[From:To]) into sum.
func blockTextSum(sum *blockSumHex, body string) {
	hashed := sha256.Sum256([]byte(body))
	hex.Encode(sum[:], hashed[:])
}

// BlockTextSum is the sha256 (hex) of a block's text (markdown[From:To]), as document_blocks
// stores it in text_sha256.
func BlockTextSum(body string) string {
	var sum blockSumHex
	blockTextSum(&sum, body)
	return string(sum[:])
}

// HoldsBlockText says that sum, which the index stores for block, is still the sum of its text in markdown. A list that
// changed only its marker keeps its row (otherMarkerAlone).
func HoldsBlockText(sum, markdown string, block pmdoc.BlockOffset) bool {
	var own blockSumHex
	blockTextSum(&own, markdown[block.From:block.To])
	return sum == string(own[:]) || otherMarkerAlone(sum, markdown, block)
}

// otherMarkerAlone says that block is a list and sum is that of its text with the other marker. The renderer gives lists
// that follow one another alternating markers, so one edit can change those of every list below it.
func otherMarkerAlone(sum, markdown string, block pmdoc.BlockOffset) bool {
	text, list := pmdoc.WithOtherListMarker(markdown, block)
	return list && sum == BlockTextSum(text)
}

// FirstMarkerSum answers, for the sum that a list among blocks has with either marker, its sum with the first one, and
// any other sum as it is. A reader that finds a block by its stored sum compares both sides through it.
func FirstMarkerSum(markdown string, blocks []pmdoc.BlockOffset) func(sum string) string {
	first := map[string]string{}
	for _, block := range blocks {
		other, list := pmdoc.WithOtherListMarker(markdown, block)
		if !list {
			continue
		}
		if body := markdown[block.From:block.To]; pmdoc.FirstListMarker(body) {
			first[BlockTextSum(other)] = BlockTextSum(body)
		} else {
			first[BlockTextSum(body)] = BlockTextSum(other)
		}
	}
	return func(sum string) string { return cmp.Or(first[sum], sum) }
}

// storedBlock is what the document's index already holds of one block: the sha256 of its text, its
// type, when its document_blocks row was written, which is the time a membership of the document is
// dated from (in_document), the node that row names, "" for a row that names none, its number
// (numberBlocks), nil for none, and the parent that ReadBlockIndex read of the row, "" for none. The Held of an indexing has no parents
// here, but in BlockIndex.placed.
type storedBlock struct {
	sum    string
	typ    string
	joined time.Time
	node   string
	parent string
	number *int32
}

// namedNode is the node a block's row names once a pass has written or placed it: its address
// wherever that fits the store's key, since the parents' projection names it on every placed
// row, and none otherwise.
func namedNode(refKey, blockID string, fits bool) string {
	if !fits {
		return ""
	}
	return blockNodeAddress(refKey, blockID)
}

func (i BlockIndex) unindexed() bool {
	return len(i.blocks) == 0 ||
		i.stand.held && i.stand.version == nil && i.stand.storeVersion == nil && i.stand.latestIndexed == nil
}

// NodeOf is the node the document_blocks row of block blockID names in the index as it stands -
// as ReadBlockIndex read it, or as a planned indexing leaves it (BlockIndexing.Held) before its
// write phase has run - and false where the index holds no row of that block or its row names no
// node.
func (i BlockIndex) NodeOf(blockID string) (string, bool) {
	block, held := i.blocks[blockID]
	return block.node, held && block.node != ""
}

// storedBlocks is each block the document's index holds, by id, and, by id, the version its text
// last changed in for each block whose changed version another renderer version stored or none
// stamped (pmdoc.OtherRenderer), which a version the document no longer has counts as.
//
// It reads the node columns, the row's created_at and the renderer stamp of its changed version
// beside the digest, in the one read of the document's rows the plan takes, because the pass
// writes a node and a membership for every row that names none (PlanBlocks) and a second read of
// the same rows would cost a scan of the document for every version.
func storedBlocks(ctx context.Context, q store.Queryer, artifactID string) (map[string]storedBlock, map[string]int, error) {
	rows, err := q.Query(ctx, `
		select b.block_id, b.text_sha256, b.type, coalesce(b.parent_block_id, ''), b.created_at,
		       case when b.node_kind is not null then coalesce(b.node_address, '') else '' end,
		       b.position, b.changed_version, v.renderer_version
		from document_blocks b
		left join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1
	`, artifactID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	stored := make(map[string]storedBlock)
	var respellable map[string]int
	for rows.Next() {
		var id string
		var held storedBlock
		var changedVersion int
		var stamp *int
		if err := rows.Scan(&id, &held.sum, &held.typ, &held.parent, &held.joined, &held.node, &held.number, &changedVersion, &stamp); err != nil {
			return nil, nil, fmt.Errorf("scan a block of %s: %w", artifactID, err)
		}
		stored[id] = held
		if pmdoc.OtherRenderer(stamp) {
			if respellable == nil {
				respellable = make(map[string]int)
			}
			respellable[id] = changedVersion
		}
	}
	return stored, respellable, rows.Err()
}

<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
//carry:part block_links.go
=======
// blockPair is one link a block holds: the block's id, the edge's kind and its target, and the
// block types it points at (nil: any). nodeKind and nodeAddress name the node the link hangs on
// where it is not the block's own: an ask block's shaped hangs on the ask's node, whose row is
// marked ('ask', <ask id>) (TypedFacts.pairs). writer, where it is not nil, states the pair's tuple
// in place of the version's writer.
type blockPair struct {
	blockID     string
	kind        graphstore.LinkKind
	target      Target
	toTypes     []string
	nodeKind    string
	nodeAddress string
	writer      *model.Actor
}
>>>>>>> 7d74987e09d8

//carry:part block_targets.go

//carry:part block_first_versions.go

//carry:part owed_blocks.go

//carry:part block_first_versions.go

// uniqueBlocks keeps the nodes of blocks (versionNodes.node), in order: the first block of each
// id, as the node GET …/blocks addresses by that id: a rendered version can repeat an id
// (pmdoc/block_ids.go), and document_blocks holds one row per id. It skips an empty id, and one
// that is not valid UTF-8 or holds a NUL, which a Postgres text[] cannot hold. It skips an id
// longer than text.MaxBlockIDBytes too, which a B-tree key of the index cannot hold, and reports
// how many blocks it skipped for that and the longest such id's bytes.
func uniqueBlocks(blocks []pmdoc.BlockOffset) (nodes []pmdoc.BlockOffset, long, longest int) {
	view := versionNodes{blocks: blocks, repeated: repeatedBlockIDs(blocks)}
	nodes = make([]pmdoc.BlockOffset, 0, len(blocks))
	for position, block := range blocks {
		switch {
		case view.node(position):
			nodes = append(nodes, block)
		case longBlockID(block.ID):
			long, longest = long+1, max(longest, len(block.ID))
		}
	}
	return nodes, long, longest
}

// innermostBlocks names, for each start (ascending), the position among nodes.blocks of the
// tightest node whose [From, To) holds it, or -1. The blocks are in document order, each parent
// before its children.
func innermostBlocks(nodes versionNodes, starts []int) []int {
	blocks := nodes.blocks
	holders := make([]int, len(starts))
	stack := make([]int, 0, 8)
	next := 0
	for i, start := range starts {
		for ; next < len(blocks) && blocks[next].From <= start; next++ {
			if !nodes.node(next) {
				continue
			}
			for len(stack) > 0 && blocks[stack[len(stack)-1]].To <= blocks[next].From {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, next)
		}
		for len(stack) > 0 && blocks[stack[len(stack)-1]].To <= start {
			stack = stack[:len(stack)-1]
		}
		holders[i] = -1
		if len(stack) > 0 {
			holders[i] = stack[len(stack)-1]
		}
	}
	return holders
}
