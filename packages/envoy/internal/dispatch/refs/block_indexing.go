package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var ErrTooManyBlockWrites = errors.New("the block index of the version takes more rows and links than its write may make")

// BlockIndexing is one version's block index, planned against what the index holds
// (PlanBlocks), so the targets it moves and the facts it states in the node and tuple store are
// known before anything is written, and written by Queue, which puts its statements on a write
// phase's batch and does nothing else. An indexing that lost the revision fence (Won) writes
// nothing at all - no projection row and no tuple - since what it would state is what the winning
// version already stated.
type BlockIndexing struct {
	artifactID     string
	refKey         string
	version        int
	versionAt      time.Time
	firstIndexing  bool
	publicationSeq *int64
	won            bool
	part           bool
	// batch is what an early batch writes (PlanBlockBatch), and nil for a pass that writes all.
	batch *blockChoice
	// form is the database's form, which every read of a stored version the pass makes goes
	// through (textSince, respelledBlocks): as PlanBlocks took it, and versions.HeadForm for the
	// typed-node pass's share of an index (planTies, PlanOpenedAskTies), which only the server,
	// on a migrated database, plans.
	form versions.Form
	// rule is the marking rule of the build planning the pass (BlockIndexMarkingRule), which the
	// fence decides the pass's win at the version the row stands at on, and whether its stand
	// clears the document's mark (queueStand).
	rule int
	// namesSurvivingRows says the pass names the node of every surviving block_refs row of the
	// document that names none, stating the link that row projects (queueBlockRefs), because
	// such a row may be another release's: on the drain of this build's mark (blockStand.owed)
	// and where the pass reads the store's statement of the document as stale (blockStand.stale).
	namesSurvivingRows bool
	// deleted are the blocks the version no longer holds; ids, types, sums and excerpts the
	// blocks whose text it changed (new, changed or restored), and since and sinceAt the version
	// each one's text stands since and that version's time (textSince); textIDs and texts the
	// block texts it records, nil for a deleted block, and textVersions the version each is
	// recorded at.
	deleted, ids, types, sums, excerpts, textIDs []string
	texts                                        []*string
	since, textVersions                          []int32
	sinceAt                                      []time.Time
	// candidates are the blocks among ids whose changed version another renderer version stored
	// or none stamped and that aloneCandidates keeps, which KeepRespelled reads and decides;
	// respelledIDs, respelledSums and respelledExcerpts are those it keeps the changed version of,
	// with their text's sha256 and excerpt at this version, which Queue writes.
	candidates                                     []respellCandidate
	respelledIDs, respelledSums, respelledExcerpts []string
	pairs                                          []blockPair
	unchanged                                      []bool
	// scope, where it is not nil, is the rows of block_refs the reconcile may delete: those of
	// its kinds held by its blocks, the typed-node pass's own ties (PlanDecisionNodes,
	// PlanOpenedAskTies). Every other row of the document is left as it stands.
	scope *pairScope
	// These parallel slices project the blocks placed by this indexing pass:
	// their number (numberBlocks), nil where the row keeps its own, and their parent, nil for a top-level block.
	placedIDs       []string
	placedParents   []*string
	placedPositions []*int32
	// moved is what Moved answers: first the targets of the links the version inserts, deletes,
	// retypes or rehomes, linkMoves of them, then those of the links in a block whose text it
	// changed.
	moved     []Target
	linkMoves int
	// rehomed is each surviving link whose node the pass moves (planBlockRefs): a block retyped
	// between an ask and a decision holds the same pair, which hangs on another node now. Each
	// carries the node it hangs on after the move, which queueBlockRefs writes into its row.
	rehomed []indexedLink
	// dropped is each stored link the version holds no more, as block_refs keys it, one whose
	// address does not fit the store's key among them: it has a row and no tuple.
	dropped []blockPair
	// copied is each surviving null-stamped link that took its newest tuple's positive
	// publication position, which queueCopied writes into its row.
	copied []indexedLink
	// planned is each pair's link as planBlockRefs leaves it, in the order of pairs: the
	// created_at and source_seq queueBlockRefs writes for each row it inserts.
	planned []indexedLink
	held    BlockIndex
	// stated is what the pass states in the node and tuple store, held for the event that causes
	// the write (graphstore.Uncaused).
	stated graphstore.Uncaused
}

// PlanBlocks plans the block index of version (VersionBlocks) against index, what the document's
// block index holds: one ReadBlockIndex read, or the Held of the caller's own earlier indexing of
// the document that is not written yet. form is the database's form - versions.HeadForm for the
// server, which serves a migrated database, and the form the seed read from the catalogue
// (versionstest.ReadForm), which on --no-migrate can be the previous release's - and every read of a
// stored version the pass makes, here and in KeepRespelled, goes through it (textSince,
// respelledBlocks). rule is the marking rule of the build planning it (BlockIndexMarkingRule, or
// the rule a docs.Service carries), which the fence reads (queueStand).
// It does the indexing's whole work - each block's text sum, its excerpt, the links its mentions
// and its pointers write, and what the node and tuple store is told of them - and reads, through
// q, only what the store itself holds of the document where the plan compares the render against
// it: each block's parent, the document's own references on a first or late indexing, a late
// pass's found named rows' tuple publications, the store's statement where that is stale,
// and the pointer tuples at each block it states
// gone (retractGonePointers). A version writer plans the indexing in its read phase and queues it
// in its write phase (docs.indexDocument). now is the transaction's now(), which a row the
// indexing inserts takes from its column's default.
//
// The plan makes the version's blocks graph nodes, and each mention written inside a block an edge
// out of the innermost block holding its start. version.Blocks are its rendered blocks in
// document order, each parent before its children, and the first holder of a repeated id is the
// node; version.Located must be the Mentions of the document's text (NewReader), the one reading
// of it a version's index takes, so a mention's offset places it in the block holding it however
// the text wrote the reference. A block whose id is longer than text.MaxBlockIDBytes, which no
// key of the index can hold, is no node: a mention inside it starts at the innermost node holding
// it, if any, and the plan logs a warning naming the document, the longest such id's length and
// the bound.
//
// A block whose text (markdown[From:To]) is unchanged keeps the version its text last changed in;
// a new, changed or restored block takes the version its text stands since (textSince) - this
// version, or where the pass covers versions no pass indexed, the earliest of them from which its
// text stood - dated that version's time, and its text is recorded in document_block_texts at that
// version; its excerpt is its text as BlockExcerpt cuts it, the excerpt a document's mention has
// shown since migration 0092, around the dashboard URLs of version.Origins. A block the version
// no longer holds is deleted, recorded there with no text, its node's state stated gone, and the
// edges at it stop resolving until a version holds its id again. Such a block also takes its
// pointer tuples with it: each prevented_by of a risk it covered as a check, and each
// constrained_by it held as a requirement, is retracted beside the facts the pass states
// (retractGonePointers), and a version that restores the block restores none of them. A block the
// version holds keeps the state and the visibility its node has, unless it was gone, when it comes
// back live (blockNode restates every node it writes). The windows the version's blocks are
// embedded in are not planned here and not written by this index: the row it records marks the
// document owed them, and the block-index tick's window arm writes them (Queue,
// DocumentsOwedWindows).
//
// version.Pointers are its `block[]` values (pmdoc.BlockPointers, which lists none of a typed
// block repeating the id of a typed block before it): each whose block is a node is an edge of its
// attribute's kind from that block, carrying the attribute's targets as to_types, which the
// readers list only while its target has an allowed type (block_ref_listed). A value is written in
// its typed block's opening line, so the extraction also finds it as a mention held by that block:
// the block's mention of a target is kept only while the block itself holds more references to it
// than its pointers do (a string attribute citing it too, say).
//
// version.Typed is what the typed-node pass read of the version (DecisionFacts; the zero
// TypedFacts for a caller that reads none, which writes every decision and reading as its type's
// node and no tie of theirs): a decision's and a reading's node takes its type's supertag, a
// reading in an answered ask takes that ask's node for its part_of, and the pairs the plan
// reconciles carry each decision's from_ask and decided_by and each ask block's shaped, marked
// with the ask's node, and none of their ties to another issue (TypedFacts.pairs). So every
// block_refs row of the document has this one writer, the typed-node pass's above the deferral
// bound included (PlanDecisionNodes), and the two write one set of rows for one version. The
// typed-node pass's own facts of the version - the node of each decision and reading the store
// holds otherwise than the version leaves it, each one's author and each decision's values - are
// planned here too, into the same write (TypedFacts.indexedFacts), since the two passes run over
// one version together and one write of the store takes each node once.
//
// A block whose text moved keeps its changed version and time as well where another renderer
// version stored its changed version, or none stamped it (pmdoc.OtherRenderer), and the text
// recorded for the block there is that renderer's spelling of its tree here. Of the blocks whose
// text moved and whose changed version such a renderer version stored, the plan names those
// aloneCandidates keeps as its candidates, and reads nothing for them: KeepRespelled, which the
// caller runs in its read phase right after the plan, reads their recorded texts and stored
// versions and decides (respelledBlocks). Each block it keeps has its row take this text's sha256
// and excerpt, and no text is recorded for it at this version: a pin to an earlier version still
// reads unchanged, and the block's recorded text keeps the earlier spelling until its text next
// changes. Such a block counts as unchanged in Moved and Cited. Its row is still one the pass
// writes, so its node is stated live as every such block's is (planBlockNodes), which moves
// nothing of a block the version holds. Every other block whose text moved takes the version its
// text stands since (textSince).
//
// What the pass states in the node and tuple store (Stated) is held for the event that caused the
// write (graphstore.Uncaused): the block nodes it writes, and the tuples the projection rows
// beside them are the projection of. The nodes are written by the pass itself, first among its
// statements after the fence, because the foreign key on (node_kind, node_address) is checked
// inside each statement that writes a projection row and there is no node to name otherwise; the
// tuples are not, because on the request path no event exists while the pass runs. The caller
// appends them once it has queued that event, in the same transaction, right after it, where
// refs.QueueStamp runs. The base attributes of the nodes the pass wrote ride with them, so a block
// stated gone by a version carries the event that deleted it, and a block_refs row the pass
// inserts outside a first indexing takes that event as its tuple's legacy_source_seq
// (graphstore.UncausedTuple). A pass that lost the revision fence states nothing and answers the
// zero write, for which graphstore.QueueCaused writes nothing. Each block whose words the version
// added, changed or restored, and each it dropped, is marked changed (graphstore.Node's Changed),
// so where the caller appends the write on a write phase made for a run of the command bar
// (store.NewWriteBatch over a context store.WithRun gave the run), each of them, and no other
// block, carries that run's changed_by_run (graphstore.QueueCaused).
//
// A block of the document whose row names no node - a row a build before this release wrote,
// which the backfill has not reached - takes its node and its membership of the document here,
// whether this version touched its text or not, because the row learns the address of that node
// in this same pass (the parents' projection) and the foreign key on it is checked inside the
// statement that writes it.
//
// A pass over a document that holds this build's mark (store_owed_at, blockStand.owed) is the
// drain of that mark, and it names the node of every block_refs row of the document that names
// none as well, stating the link that row projects (queueBlockRefs). The mark is set where this
// build leaves the document's blocks to a later pass - the backfill, a deferred version, a
// re-index owed - and the release before this one can index the document before that pass runs,
// which writes its rows with no node. A row of a pair that survives is what that release leaves,
// and a pass that named a row's node only when it inserted the row would leave it naming none
// until someone ran the backfill again. The drain is not the only pass that meets such a row: a
// pass that reads the store's statement as stale names it too (below).
//
// Where another release indexed the document after the store last stated its blocks
// (blockStand.stale), the rows the pass compares the render with are that release's, and they no
// longer name everything the store holds: the release before this one deletes the rows of the
// blocks and the links its version drops, inserts the rows of those it adds naming no node, and
// states no node gone, retracts no tuple and asserts none. The pass then also reads the store's
// own statement of the document (heldDocumentBlocks) and states, from the render, what a version
// dropping those rows would have stated: each block the store holds present that the version does
// not hold, gone (goneSinceStated), and each link the store asserts out of a block of the
// document, of a kind a pair of a version writes (heldLinkKinds), that no pair of the version
// writes, retracted (unheldLinks). A tuple another writer states out of a block - a requirement's
// constrained_by, a changed_by_run - is no such link, and the pass leaves it where it stands. That
// is no repair: what decides each statement is the version's render, and the store is read only
// for what it would go on asserting against it, as planBlockParents reads it for the parents.
// Such a pass also names the node of every block_refs row that survives naming none, stating the
// link that row projects, as the drain does, whether or not the document holds the mark: a
// version this build writes before any tick of this build reads the event of that release's
// version is such a pass, and it moves store_version to its own version, after which no tick
// marks the document (docs' markVersionedDocuments) and no drain reaches the row. A pass over a
// document only this release indexed reads none of it.
//
// version.Beside is what the caller states under the same event and has the pass write with its
// own (the person who removed an answered ask, and the removal's facts): a write planned with
// graphstore.PlanUncaused that queues nothing of its own. Its nodes go in the pass's one node
// write, after the pass's own and without a node the pass already writes, so the QueueCaused of
// Stated moves them and states their base attributes, and its tuples are appended to the pass's
// facts as they stand. A pass that loses the fence states Beside alone, and Queue writes its
// nodes and nothing else. The zero Beside changes nothing.
func PlanBlocks(ctx context.Context, q store.Queryer, form versions.Form, index BlockIndex, rule int, now time.Time, version VersionBlocks) (BlockIndexing, error) {
	indexing := BlockIndexing{artifactID: version.ArtifactID, refKey: version.Record.RefKey, version: version.Number, versionAt: version.At, form: form, rule: rule, held: index, publicationSeq: version.PublicationSeq}
	beside := version.Beside
	// The fence decides first, so a pass that loses it plans nothing and writes nothing of its own.
	if !index.stand.admits(version.Number, rule) {
		if len(beside.Nodes) > 0 || len(beside.Tuples) > 0 {
			indexing.stated = graphstore.PlanUncaused(beside.Nodes, nil)
			indexing.stated.Tuples = append(indexing.stated.Tuples, beside.Tuples...)
		}
		return indexing, nil
	}
	stale := index.stand.stale()
	indexing.won, indexing.namesSurvivingRows = true, index.stand.owed || stale
	writer := version.Record.Writer
	nodes := indexing.indexedNodes(version.Blocks)
	texts := indexing.planBlockTexts(index, version.Markdown, version.Origins, nodes, now)
	if version.MostWrites > 0 && indexing.Writes() > version.MostWrites {
		return BlockIndexing{}, ErrTooManyBlockWrites
	}
	if err := indexing.planTextSince(ctx, q, index, version.Ages); err != nil {
		return BlockIndexing{}, err
	}
	indexing.candidates = aloneCandidates(version.Blocks, indexing.candidates)
	statement, typedTuples, err := indexing.planBlockNodes(ctx, q, stale, nodes, texts, version, now)
	if err != nil {
		return BlockIndexing{}, err
	}
	parents, placed, err := indexing.planBlockParents(ctx, q, index, nodes, version.Typed.askParents, nil, writer)
	if err != nil {
		return BlockIndexing{}, err
	}
	if version.MostMoves > 0 && indexing.renumbered(index) > version.MostMoves {
		return BlockIndexing{}, ErrTooManyBlockWrites
	}
	indexing.stated.Tuples = append(indexing.stated.Tuples, parents...)
	indexing.pairs = version.Typed.pairs(blockPairs(nodes, version.Located, version.Typed.withTies(version.Pointers)))
	heldLinks, err := indexing.planLinks(ctx, q, index, statement, texts.changed, writer)
	if err != nil {
		return BlockIndexing{}, err
	}
	if version.MostWrites > 0 && indexing.Writes() > version.MostWrites {
		return BlockIndexing{}, ErrTooManyBlockWrites
	}
	// The typed-node pass's values and authors come last, as its write followed the index's, and
	// after them the caller's own facts beside the pass.
	for _, tuple := range typedTuples {
		indexing.stated.Tuples = append(indexing.stated.Tuples, graphstore.UncausedTuple{Tuple: tuple})
	}
	indexing.stated.Tuples = append(indexing.stated.Tuples, beside.Tuples...)
	indexing.numberHeld(texts.held)
	indexing.held = BlockIndex{blocks: texts.held, respellable: texts.respellable, links: heldLinks, stand: index.stand.indexedAt(version.Number, rule), placed: placed}
	return indexing, nil
}

// indexedNodes is the step of a pass that reads the version's render (blocks): it answers the
// version's nodes (versionNodes), which every later step reads where they stand rather than
// from a copy, and it logs a warning naming the document and the version for the blocks past
// either bound.
func (b *BlockIndexing) indexedNodes(blocks []pmdoc.BlockOffset) versionNodes {
	artifactID, version, refKey := b.artifactID, b.version, b.refKey
	nodes := versionNodes{blocks: blocks, refKey: refKey, repeated: repeatedBlockIDs(blocks)}
	long, longest, unaddressable := 0, 0, 0
	for position, block := range blocks {
		switch {
		case longBlockID(block.ID):
			long, longest = long+1, max(longest, len(block.ID))
		case nodes.node(position) && !nodes.fits(position):
			unaddressable++
		}
	}
	if long > 0 {
		slog.Warn("dispatch: block ids past the bound are not graph nodes; a mention inside one of their blocks starts at the block holding it",
			"artifact", artifactID, "version", version, "blocks", long, "longest_bytes", longest, "bound_bytes", text.MaxBlockIDBytes)
	}
	if unaddressable > 0 {
		slog.Warn("dispatch: block addresses past the bound are no nodes of the store; their rows carry no node address and the pass states no fact about them",
			"artifact", artifactID, "version", version, "blocks", unaddressable, "ref_key_bytes", len(refKey), "bound_bytes", MaxBlockNodeBytes)
	}
	return nodes
}

// planBlockTexts is the step of a pass that compares each of the version's nodes with the row
// the index holds of it, reading its text out of markdown: it records on the indexing the blocks
// whose text this version changed, with their types, sums, excerpts (BlockExcerpt, around the
// dashboard URLs of origins) and texts, and the blocks it deleted, and answers what the later
// steps read of them (blockTexts). now is the transaction's now(), the time a row the pass
// inserts is dated by.
func (b *BlockIndexing) planBlockTexts(index BlockIndex, markdown string, origins text.Origins, nodes versionNodes, now time.Time) blockTexts {
	stored, refKey := maps.Clone(index.blocks), b.refKey
	b.firstIndexing = index.unindexed()
	// The blocks whose text this version changed (new, changed or restored), and those it
	// deleted. held is each block's row as the indexing leaves it, which a later indexing of the
	// document in this transaction plans against (Held): a row the pass writes names its node
	// wherever its address fits, since the parents' projection names it on every placed row.
	// A block the index holds whose changed version another renderer version stored, or none
	// stamped, may hold its tree in that renderer's spelling, and is a candidate for
	// KeepRespelled; every other block whose text moved takes this version, which this build
	// renders, so the index holds it as respellable no longer.
	held := make(map[string]storedBlock, len(nodes.blocks))
	respellable := maps.Clone(index.respellable)
	// The blocks of this version whose row names no node, each with the time that row was
	// written: a pre-store row, which the node step (planBlockNodes) gives its node and its
	// membership.
	var nodeless []nodelessBlock
	// Beside each block whose text this version changed, whether its address fits and whether
	// the pass inserts its row: such a block joins the document here and states its membership
	// of it, dated as the insert dates the row, by its column's default, now.
	var written []writtenBlock
	// A block whose text no version moved needs no string of its sum: the comparison against
	// the sum the index holds reads the hex out of one buffer this loop keeps, and only a
	// block this version writes a row for takes a string of its own.
	var sum blockSumHex
	for position, block := range nodes.blocks {
		if !nodes.node(position) {
			continue
		}
		fits := nodes.fits(position)
		body := markdown[block.From:block.To]
		previous, kept := stored[block.ID]
		delete(stored, block.ID)
		if !b.batch.writes(block.ID) {
			if kept {
				held[block.ID] = previous
			}
			continue
		}
		blockTextSum(&sum, body)
		if kept && previous.node == "" {
			nodeless = append(nodeless, nodelessBlock{id: block.ID, typ: block.Type, joined: previous.joined, fits: fits})
		}
		if kept && (previous.sum == string(sum[:]) || otherMarkerAlone(previous.sum, markdown, block)) {
			held[block.ID] = storedBlock{sum: previous.sum, typ: previous.typ, joined: previous.joined, node: namedNode(refKey, block.ID, fits)}
			continue
		}
		hexSum := string(sum[:])
		joined := now
		if kept {
			joined = previous.joined
		}
		held[block.ID] = storedBlock{sum: hexSum, typ: block.Type, joined: joined, node: namedNode(refKey, block.ID, fits)}
		excerpt := BlockExcerpt(body, origins)
		if storedAt, other := respellable[block.ID]; other {
			b.candidates = append(b.candidates, respellCandidate{block: block, body: body, sum: hexSum, excerpt: excerpt, storedAt: storedAt})
			delete(respellable, block.ID)
		}
		b.ids, b.types, b.sums = append(b.ids, block.ID), append(b.types, block.Type), append(b.sums, hexSum)
		b.excerpts = append(b.excerpts, excerpt)
		b.textIDs, b.texts = append(b.textIDs, block.ID), append(b.texts, &body)
		written = append(written, writtenBlock{fits: fits, inserted: !kept})
	}
	for id, block := range stored {
		if !b.batch.deletes(id) {
			held[id] = block
			delete(stored, id)
		}
	}
	// In id order, so the rows this pass writes and the facts it states come in an order a
	// reader of the log can predict, which a map's iteration would not give.
	b.deleted = slices.Sorted(maps.Keys(stored))
	for _, id := range b.deleted {
		b.textIDs, b.texts = append(b.textIDs, id), append(b.texts, nil)
		delete(respellable, id)
	}
	// The same changed blocks by id, which the node step and the link step look a block up in.
	changed := make(map[string]struct{}, len(b.ids))
	for _, id := range b.ids {
		changed[id] = struct{}{}
	}
	return blockTexts{held: held, respellable: respellable, nodeless: nodeless, written: written, changed: changed}
}

// KeepUnchangedVersion gives node, a block of a document whose block index is owed as
// OwedBlockNode built it, whose Text the caller set to its whole text at the owed version, the
// last change the block-index reconciliation records for it when it indexes that version, by
// the rule planBlockTexts keeps a row's changed version by: where the index holds a row of the
// block (document_blocks) whose text_sha256 is that text's sha256 (BlockTextSum), the block answers
// the row's changed version, that change's time and that version's authors, and belongs to its
// document at that version; a block the index holds no row of, or one whose text the owed version
// moved, keeps the owed version OwedBlockNode gave it. The reconciliation also keeps the changed
// version of a block whose text only another renderer version's spelling moved (KeepRespelled), by
// reading both texts' trees (pmdoc.FragmentReadsAs) and the earlier version's whole markdown; this
// read makes neither, so such a block answers the owed version while the index is owed.
// Authors that do not decode (storedActors) fail.
func KeepUnchangedVersion(ctx context.Context, q store.Queryer, node *model.GraphNode) error {
	var sum string
	var changed int
	var changedAt time.Time
	var authors []byte
	err := q.QueryRow(ctx, `
		select b.text_sha256, b.changed_version, b.changed_at, v.authors
		from document_blocks b
		left join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1::uuid and b.block_id = $2`, node.Parent.ID, node.BlockID).Scan(&sum, &changed, &changedAt, &authors)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the indexed row of block %s: %w", node.ID, err)
	}
	if sum != BlockTextSum(node.Text) {
		return nil
	}
	changers, err := storedActors(authors)
	if err != nil {
		return fmt.Errorf("decode the authors of version %d of block %s: %w", changed, node.ID, err)
	}
	node.ChangedVersion, node.ChangedAt, node.ChangedBy, node.ParentVersion = changed, &changedAt, changers, &changed
	return nil
}

// planTextSince is the step of a pass that dates the texts planBlockTexts recorded: a changed
// block's row and its text are recorded at the version its text stands since (textSince), and a
// deleted block's text at this version, so the text a reader reads at an indexed version is the
// latest row at or before it, as ever, and the row a block's changed_version names. It fails with
// ErrTextAgesMoved where ages are of other versions than index asks for.
//
// A pass in batches can leave a text recorded above the last version that a pass indexed: a
// deletion, or the text of a batch that a new version overtook. A text that another block has held
// for longer would be dated below that one, and a reader takes the latest. So a text that is not
// dated after the last one recorded of its block takes this version and its time.
func (b *BlockIndexing) planTextSince(ctx context.Context, q store.Queryer, index BlockIndex, ages *TextAges) error {
	b.textVersions = make([]int32, len(b.textIDs))
	for position := range b.textVersions {
		b.textVersions[position] = int32(b.version)
	}
	if len(b.ids) == 0 {
		return nil
	}
	before, err := indexedBefore(ctx, q, b.artifactID, b.version, index.stand)
	if err != nil {
		return err
	}
	texts := b.texts[:len(b.ids)]
	switch {
	case ages == nil:
		if b.since, b.sinceAt, err = textSince(ctx, q, b.form, b.artifactID, b.version, b.versionAt, before, texts); err != nil {
			return err
		}
	case ages.Before != before || ages.Version != b.version:
		return ErrTextAgesMoved
	default:
		b.since, b.sinceAt = ages.textSince(b.version, b.versionAt, texts)
	}
	if before < b.version-1 {
		recorded, err := newestRecordedTexts(ctx, q, b.artifactID, b.ids)
		if err != nil {
			return err
		}
		for position, id := range b.ids {
			if newest, held := recorded[id]; held && newest >= int(b.since[position]) {
				b.since[position], b.sinceAt[position] = int32(b.version), b.versionAt
			}
		}
	}
	copy(b.textVersions, b.since)
	return nil
}

// blockTexts is what planBlockTexts finds of the version's blocks against the rows the index
// holds, for the steps that state the blocks' nodes (planBlockNodes) and the links they hold
// (planLinks): held, each block's row as the indexing leaves it; respellable, the blocks the
// index holds as respellable once the indexing is written, before KeepRespelled keeps any;
// nodeless, the blocks whose row names no node; written, beside each of BlockIndexing.ids in
// order, what the pass writes of that block; and changed, the same blocks by id.
type blockTexts struct {
	held        map[string]storedBlock
	respellable map[string]int
	nodeless    []nodelessBlock
	written     []writtenBlock
	changed     map[string]struct{}
}

// writtenBlock is one block whose document_blocks row the pass writes: whether its address fits
// the store's key (versionNodes.fits), and whether the pass inserts its row.
type writtenBlock struct {
	fits, inserted bool
}

// planLinks is the step of a pass that plans the links the version's blocks hold (the
// indexing's pairs) against those index holds (planBlockRefs), adds what it states of them to
// the pass's write, and answers the links the index holds once the indexing is written.
// statement is the store's own statement of the document where that is stale (planBlockNodes),
// and changed the blocks whose text this version changed (blockTexts).
func (b *BlockIndexing) planLinks(
	ctx context.Context,
	q store.Queryer,
	index BlockIndex,
	statement map[string][]heldLink,
	changed map[string]struct{},
	writer model.Actor,
) ([]indexedLink, error) {
	// The links the version drops, in the order the index listed them, then those it adds and
	// those whose block types it changes, in the order the insert writes them: the targets the
	// two statements stand for. Then the target of every link the version writes in a block whose
	// text it changed, whose excerpt moved.
	links, heldLinks, err := b.planBlockRefs(ctx, q, index, writer)
	if err != nil {
		return nil, err
	}
	b.stated.Tuples = append(b.stated.Tuples, links...)
	// Where the store's statement is stale, the links another release's version dropped have
	// no row left for the delete to drop, and the store still asserts them (unheldLinks). They
	// move no count and no panel, and neither do the blocks goneSinceStated names: what a reader
	// is shown of a block and its links is read through their rows (graph_edges answers a
	// block's tuple only while its document_blocks or block_refs row stands), and that release
	// deleted those rows, and moved what they showed, when it wrote its version.
	b.stated.Tuples = append(b.stated.Tuples, unheldLinks(statement, b.refKey, b.pairs, links, b.versionAt, writer)...)
	// A pair held by a block whose text this version moved is a link whose excerpt moved with
	// it: the blocks the node step (planBlockNodes) stated nodes for, until KeepRespelled takes
	// the blocks it keeps out of that set and sets these targets again (moveChangedBlockLinks).
	b.linkMoves = len(b.moved)
	b.moveChangedBlockLinks(changed)
	return heldLinks, nil
}

// moveChangedBlockLinks sets the targets Moved answers after the first linkMoves, those of the
// links the version inserts, deletes, retypes or rehomes: the target of every link the version
// writes in a block whose text it changed (changed), whose excerpt moved.
func (b *BlockIndexing) moveChangedBlockLinks(changed map[string]struct{}) {
	b.moved = b.moved[:b.linkMoves]
	for _, pair := range b.pairs {
		if _, wrote := changed[pair.blockID]; wrote {
			b.moved = append(b.moved, pair.target)
		}
	}
}

// KeepRespelled decides which of the plan's candidates hold the text recorded for them at their
// changed version in another renderer version's spelling of the same tree (respelledBlocks),
// reading through q in the database's form, as PlanBlocks took it, and takes each it keeps out of
// the blocks the version changes: its row keeps its changed version and time and takes this
// text's sha256 and excerpt (Queue), no text is recorded for it (textIDs, texts and textVersions
// leave it out, and ids, since and sinceAt with the rest of the changed rows), a link it holds is
// not counted for its excerpt, and the index holds it as respellable still (Held). It is the read
// half of the plan, run in the caller's read phase right after PlanBlocks and before every other
// use of the indexing (Moved, Cited, Held, Queue), so the parse and render it makes
// (pmdoc.FragmentReadsAs) hold no transaction id. It reads nothing when the plan named no
// candidate (aloneCandidates), as for a pass that lost the revision fence, so a version that moves
// no such block pays nothing for it.
func (b *BlockIndexing) KeepRespelled(ctx context.Context, q store.Queryer) error {
	kept, err := respelledBlocks(ctx, q, b.form, b.artifactID, b.candidates)
	b.candidates = nil
	if err != nil || len(kept) == 0 {
		return err
	}
	keep := make(map[string]struct{}, len(kept))
	for _, candidate := range kept {
		keep[candidate.block.ID] = struct{}{}
		b.respelledIDs, b.respelledSums = append(b.respelledIDs, candidate.block.ID), append(b.respelledSums, candidate.sum)
		b.respelledExcerpts = append(b.respelledExcerpts, candidate.excerpt)
		b.held.respellable[candidate.block.ID] = candidate.storedAt
	}
	changed := make(map[string]struct{}, len(b.ids))
	for index, id := range b.ids {
		if _, respelled := keep[id]; respelled {
			continue
		}
		at := len(changed)
		b.ids[at], b.types[at], b.sums[at], b.excerpts[at] = id, b.types[index], b.sums[index], b.excerpts[index]
		b.since[at], b.sinceAt[at] = b.since[index], b.sinceAt[index]
		changed[id] = struct{}{}
	}
	b.ids, b.types, b.sums, b.excerpts = b.ids[:len(changed)], b.types[:len(changed)], b.sums[:len(changed)], b.excerpts[:len(changed)]
	b.since, b.sinceAt = b.since[:len(changed)], b.sinceAt[:len(changed)]
	recorded := 0
	for index, id := range b.textIDs {
		if _, respelled := keep[id]; !respelled {
			b.textIDs[recorded], b.texts[recorded], b.textVersions[recorded] = id, b.texts[index], b.textVersions[index]
			recorded++
		}
	}
	b.textIDs, b.texts, b.textVersions = b.textIDs[:recorded], b.texts[:recorded], b.textVersions[:recorded]
	b.moveChangedBlockLinks(changed)
	return nil
}

// Moved is the targets of the links the indexing inserts or deletes, of those whose block types it
// changes and of those whose node it moves (rehome), whose counts move - a node is counted once
// for each block citing it - and of the links it writes in a block whose text it changes, whose
// excerpts move, a link's excerpt being the text of the block holding it.
func (b BlockIndexing) Moved() []Target {
	return b.moved
}

// Writes is the number of rows and links that the indexing writes, deletes or changes. A row that
// only moves counts for none.
func (b BlockIndexing) Writes() int {
	return len(b.ids) + len(b.respelledIDs) + len(b.deleted) + b.linkMoves
}

// renumbered counts the blocks of index that the plan gives another number.
func (b *BlockIndexing) renumbered(index BlockIndex) int {
	count := 0
	for position, id := range b.placedIDs {
		held, stored := index.blocks[id]
		if given := b.placedPositions[position]; stored && given != nil && (held.number == nil || *held.number != *given) {
			count++
		}
	}
	return count
}

// Won says the indexing won the revision fence: a pass that lost it - one holding the same
// version as the document's blocks stand at, or a lower one - writes nothing.
func (b BlockIndexing) Won() bool {
	return b.won
}

// Stated is what the indexing states in the node and tuple store, held for the event that causes
// its write: the caller hands it to graphstore.QueueCaused right after that event, in the same
// write phase. A pass that lost the fence states only what the caller had it state beside it
// (PlanBlocks' beside), the zero write where that is none.
func (b BlockIndexing) Stated() graphstore.Uncaused {
	return b.stated
}

// Cited is, of the blocks the indexing changes, restores or deletes (textIDs), each that a source
// cites (citedBlocks), as q holds them before the indexing is written: such a block's text is what
// every link to it and its own Referenced by panel show, so the version moved what they show. A
// block whose citing link the indexing itself inserts or deletes is among Moved already, so the
// read names the same targets the written index would.
func (b BlockIndexing) Cited(ctx context.Context, q store.Queryer) ([]Target, error) {
	return citedBlocks(ctx, q, b.artifactID, b.textIDs)
}

// Held is what the document's block index holds once the indexing is written.
func (b BlockIndexing) Held() BlockIndex {
	return b.held
}

// Queue queues the indexing's writes on a write phase's batch, which its caller runs in the
// transaction holding the document's owner lock: the revision fence first (queueStand), then the
// nodes of the blocks it states (graphstore.QueueNodes), then the blocks KeepRespelled kept,
// which take this text's sha256 and excerpt and keep their changed version and time, then the
// blocks the version deleted, which document_blocks loses, and the blocks it changed, with their
// excerpts, parents, positions and node columns; the text each of those blocks has at this
// version, a deleted block's as no text, after which the edges at it stop resolving until a
// version holds its id again; placements on rows not written above; the links its blocks hold;
// and the version recorded as indexed (document_indexed_versions). It
// queues no window of its own. A pass that lost the fence queues nothing of its own: only the node
// write of what the caller had it state beside it (VersionBlocks.Beside), where there is any. One
// whose row the fence's statement refuses fails the batch there (queueStand). Whether the stand
// clears the document's mark is the stand's own statement's to decide, and none of the statements
// after it reads the mark, so a pass whose stand leaves a mark of a higher rule writes what it
// writes otherwise and no statement of it assumes the mark gone.
//
// A pair (block, target) that survives keeps its created version, time and source event. A new
// pair takes this version and the date and position its plan gives it (planBlockRefs): versionAt
// and the source event QueueStamp gives it, except where the document's own refs row for that
// target exists, the block's text is not newer than that row and, on a late pass, no block of the
// document held that target before it. Then the pair takes that row's created_at on the document's
// first indexing (no block rows yet), and that row's source_seq on a first indexing or a late pass.
func (b BlockIndexing) Queue(batch *store.WriteBatch) {
	if !b.won {
		graphstore.QueueNodes(batch, b.stated)
		return
	}
	artifactID, version := b.artifactID, b.version
	if !b.part {
		b.queueStand(batch)
	}
	graphstore.QueueNodes(batch, b.stated)
	if len(b.respelledIDs) > 0 {
		batch.QueueList(len(b.respelledIDs), fmt.Sprintf("record the blocks version %d of %s holds respelled", version, artifactID), `
			update document_blocks d set text_sha256 = r.sum, excerpt = r.excerpt
			from unnest($2::text[], $3::text[], $4::text[]) as r (id, sum, excerpt)
			where d.artifact_id = $1 and d.block_id = r.id
		`, artifactID, b.respelledIDs, b.respelledSums, b.respelledExcerpts)
	}
	if len(b.deleted) > 0 {
		batch.Queue(fmt.Sprintf("delete the blocks version %d of %s no longer holds", version, artifactID), `
			delete from document_blocks where artifact_id = $1 and block_id = any($2)
		`, artifactID, b.deleted)
	}
	if len(b.ids) > 0 {
		parents, positions := b.takeUpsertPlacements()
		batch.Queue(fmt.Sprintf("record the blocks version %d of %s changed", version, artifactID), `
			insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at, parent_block_id, position)
			select $1::uuid, b.id, a.ref_key || '#' || b.id,
			       case when b.position is not null or octet_length(a.ref_key || '#' || b.id) <= $9 then $8 end,
			       case when b.position is not null then $12::text || '#' || b.id
			            when octet_length(a.ref_key || '#' || b.id) <= $9 then a.ref_key || '#' || b.id end,
			       b.type, b.sum, b.excerpt, b.since, b.since_at, b.parent, b.position
			from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::int[], $7::timestamptz[], $10::text[], $11::int[])
			     as b (id, type, sum, excerpt, since, since_at, parent, position)
			cross join (select ref_key from artifacts where id = $1::uuid) a
			on conflict (artifact_id, block_id) do update set
				type = excluded.type,
				text_sha256 = excluded.text_sha256,
				excerpt = excluded.excerpt,
				changed_version = excluded.changed_version,
				changed_at = excluded.changed_at,
				node_kind = case when excluded.position is not null then excluded.node_kind else document_blocks.node_kind end,
				node_address = case when excluded.position is not null then excluded.node_address else document_blocks.node_address end,
				parent_block_id = case when excluded.position is not null then excluded.parent_block_id else document_blocks.parent_block_id end,
				position = coalesce(excluded.position, document_blocks.position)
		`, artifactID, b.ids, b.types, b.sums, b.excerpts, b.since, b.sinceAt, BlockNodeKind, MaxBlockNodeBytes, parents, positions, b.refKey)
	}
	if len(b.textIDs) > 0 {
		batch.Queue(fmt.Sprintf("record the block texts of version %d of %s", version, artifactID), `
			insert into document_block_text_store (artifact_id, block_id, version, kept_text)
			select $1::uuid, t.id, t.version, t.text from unnest($2::text[], $3::text[], $4::int[]) as t (id, text, version)
			on conflict (artifact_id, block_id, version) do update set kept_text = excluded.kept_text
		`, artifactID, b.textIDs, b.texts, b.textVersions)
	}
	b.queueBlockParents(batch)
	b.queueBlockRefs(batch)
	if b.part {
		return
	}
	batch.Queue(fmt.Sprintf("record version %d of %s indexed", version, artifactID), `
		insert into document_indexed_versions (artifact_id, version) values ($1, $2)
		on conflict (artifact_id, version) do nothing
	`, artifactID, version)
}

// citedBlocks is, of the document's blocks named by ids, each that a source cites (a block_refs row
// points at its node, or a refs row whose source is no direct post), as a block target.
func citedBlocks(ctx context.Context, q store.Queryer, artifactID string, ids []string) ([]Target, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cited, err := scanTargets(q.Query(ctx, `
		select 'block', b.node_id
		from (
			select a.ref_key || '#' || t.id as node_id
			from unnest($2::text[]) as t (id)
			cross join (select ref_key from artifacts where id = $1::uuid) a
		) b
		where exists (select 1 from refs r where r.to_kind = 'block' and r.to_id = b.node_id
		              and not `+DirectPostSource(`r.from_kind`, `r.from_id`)+`)
		   or exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = b.node_id)
	`, artifactID, ids))
	if err != nil {
		return nil, fmt.Errorf("read the cited blocks of %s: %w", artifactID, err)
	}
	return cited, nil
}
