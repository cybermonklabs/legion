package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const deferBlockIndexBlocks = 2000

// wholeCauseOwedIndex records one whole-path entry for each edit whose latest
// version owes its block index, whether this transaction pays it or defers it.
const wholeCauseOwedIndex = "owed index"

// indexWholeSite is the site a version's block index counts a whole pass of the document at, the
// recorder's `whole` row for the states the index hands its version on in (wholeCauseOwedIndex).
const indexWholeSite = "indexDocument"

// documentIndexOwed reports whether document artifactID already owes its block index to a pass
// after the commit, read in tx, the version write's own transaction, which holds the document
// owner's lock: its document_block_versions row holds a mark a build of marking rule rule lists
// (store_owed_at, refs.OwedMarkListed), which is what this build sets wherever it leaves a
// version's blocks to a later pass - a version past the write's bound (oweDocumentIndex), a
// re-index, the backfill (refs.RebuildAll).
//
// The null version every release reads and drains is not that state: the document's
// document_blocks rows are the ones an earlier version left, so the next version's index plans
// against them and writes what it changes, which is the work it would do anyway. This build's
// own mark says the rows of a whole version are missing or stale, which is the pass this write
// hands its blocks to. A document with no row of that table owes nothing: migration 0122's
// trigger writes the row with the version that needs one.
func documentIndexOwed(ctx context.Context, tx pgx.Tx, artifactID string, rule int) (bool, error) {
	var owed bool
	err := tx.QueryRow(ctx, `
		select `+refs.OwedMarkListed("b", "$2::integer")+`
		from document_block_versions b where b.artifact_id = $1
	`, artifactID, rule).Scan(&owed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether document %s owes its block index: %w", artifactID, err)
	}
	return owed, nil
}

func (s *Service) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	versionAt, err := ledger.Now(ctx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	rendered := ledger.writtenRendering(artifactID)
	if rendered.tree != nil && rendered.markdown != markdown {
		s.log().Warn("dispatch: a document version left its reference excerpts and blocks to the reconciliation: the tree its transaction wrote does not render as the version's markdown",
			"artifact", artifactID, "version", version)
		rendered = renderedTree{}
	}
	changes, stated, err := s.indexDocument(ctx, tx, artifactID, version, versionAt, markdown, rendered, nil, true)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	if rendered.tree != nil && len(rendered.offsets) <= s.blockIndexBound {
		// The version's block index is written in this request, so its totals are recorded with
		// it, as the block-index pass records them with the index it writes (indexStoredVersion):
		// otherwise the first edit of this rendering measures every block as an owed index.
		if _, err := recordVersionTotals(ctx, tx, artifactID, version, markdown, rendered.tree, ledger.writtenLayout(artifactID)); err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
	}
	return changes, stated, nil
}

func (s *Service) indexDeferredVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	blocks := indexOffsetBlocks(ctx, tx, rendered.offsets)
	typedTree, err := s.versionTree(ctx, artifactID, markdown, blocks, rendered.tree, rendered.offsets, rendered.layout)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, typedTree, blockPointers(blocks, rendered.tree),
		typedSources(ctx, tx, artifactID, typedTree, settled))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	index, err := heldBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	decisions, err := refs.PlanDecisionNodes(ctx, tx, index, artifactID, version, versionAt, facts, removalsOf(ctx, artifactID))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	recordBlockIndex(ctx, tx, artifactID, decisions.Held())
	if err := write(ctx, tx, decisions.Queue); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	reader := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins)
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, reader.Mentions(markdown), decisions.Moved(), nil, false, nil, false)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	return changes, decisions.Stated(), endWholeVersionIndex(ctx, tx, end, clearOwed)
}

func (s *Service) indexDocument(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, rendered renderedTree, settled *askBlockSources, deferBlocks bool) (model.ReferenceChanges, graphstore.Uncaused, error) {
	if deferBlocks && rendered.tree != nil && len(rendered.offsets) > s.blockIndexBound {
		s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: it holds more blocks than a write indexes in its own request",
			"artifact", artifactID, "version", version, "blocks", len(rendered.offsets), "bound", s.blockIndexBound)
		return s.indexDeferredVersion(ctx, tx, artifactID, version, versionAt, markdown, rendered, settled)
	}
	owed := false
	if rendered.tree != nil {
		var err error
		if owed, err = documentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		write := joinedLiveWrite(ctx, artifactID)
		counted := write != nil && write.owedIndex
		if owed && !counted {
			s.blockWork().wholeDocument(indexWholeSite, wholeCauseOwedIndex)
		}
		owed = owed || counted
		if blocks := len(rendered.offsets); owed && blocks > s.blockIndexBound {
			s.log().Info("dispatch: a document version left its blocks to the block-index reconciliation: the document already owes one and holds more blocks than a write indexes in its own request",
				"artifact", artifactID, "version", version, "blocks", blocks, "bound", s.blockIndexBound)
			rendered = renderedTree{}
		}
	}
	if rendered.tree == nil {
		if err := queueDocumentIndexOwed(ctx, tx, artifactID, s.markingRule); err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		changes, err := s.indexUnrenderedVersion(ctx, tx, artifactID, version, versionAt, markdown)
		if err != nil {
			return model.ReferenceChanges{}, graphstore.Uncaused{}, err
		}
		removals, err := queueRemovals(ctx, tx, artifactID)
		return changes, removals, err
	}
	return s.indexVersion(ctx, tx, artifactID, version, versionAt, markdown, indexOffsetBlocks(ctx, tx, rendered.offsets), &rendered, owed, settled, nil)
}

func offsetBlocks(offsets []pmdoc.BlockOffset) []model.ArtifactBlock {
	return fillOffsetBlocks(make([]model.ArtifactBlock, len(offsets)), offsets)
}

// indexBlockBuffer is one reusable projection of a version's block offsets (indexOffsetBlocks),
// pooled in indexBlockBuffers only while requests need it. The pool may discard idle buffers,
// and returned buffers hold no document strings.
type indexBlockBuffer struct {
	blocks []model.ArtifactBlock
}

var indexBlockBuffers = sync.Pool{New: func() any { return new(indexBlockBuffer) }}

// indexOffsetBlocks borrows a projection until the ledger ends. In particular,
// queued parent writes hold pointers into these entries, so returning it at the
// end of indexVersion would let a later plan overwrite an earlier plan's parent.
func indexOffsetBlocks(ctx context.Context, tx pgx.Tx, offsets []pmdoc.BlockOffset) []model.ArtifactBlock {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return offsetBlocks(offsets)
	}
	buffer := indexBlockBuffers.Get().(*indexBlockBuffer)
	if cap(buffer.blocks) < len(offsets) {
		buffer.blocks = make([]model.ArtifactBlock, len(offsets))
	} else {
		buffer.blocks = buffer.blocks[:len(offsets)]
	}
	ledger.indexBuffers = append(ledger.indexBuffers, buffer)
	return fillOffsetBlocks(buffer.blocks, offsets)
}

func fillOffsetBlocks(blocks []model.ArtifactBlock, offsets []pmdoc.BlockOffset) []model.ArtifactBlock {
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To,
			Attributes: offset.Attributes,
		}
	}
	return blocks
}

var wholeVersionBeginQuery = "begin; " + store.StatementTimeoutSetting(wholeVersionStatementTimeout)

const wholeVersionStatementTimeout = versionInsertStatementTimeout

func withWholeVersionBound(ctx context.Context) context.Context {
	return context.WithValue(ctx, wholeVersionBound{}, true)
}

func underWholeVersionBound(ctx context.Context) bool {
	bounded, _ := ctx.Value(wholeVersionBound{}).(bool)
	return bounded
}

type wholeVersionBound struct{}

const (
	wholeVersionReadsBefore = "dispatch.whole_version_reads_before"
	wholeVersionWriteBefore = "dispatch.whole_version_write_before"
)

func boundWholeVersionIndex(ctx context.Context, tx pgx.Tx) (end func() error, err error) {
	if underWholeVersionBound(ctx) {
		return func() error { return nil }, nil
	}
	keep := func(setting string) string {
		return `select set_config('` + setting + `', current_setting('statement_timeout'), true)`
	}
	giveBack := func(setting string) string {
		return `select set_config('statement_timeout', current_setting('` + setting + `'), true)`
	}
	reads := &pgx.Batch{}
	reads.Queue(keep(wholeVersionReadsBefore))
	reads.Queue(store.StatementTimeoutConfig(wholeVersionStatementTimeout))
	if err := tx.SendBatch(ctx, reads).Close(); err != nil {
		return nil, fmt.Errorf("bound the reads of a whole version's index: %w", err)
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("bound a whole version's index", keep(wholeVersionWriteBefore))
		b.Queue("bound a whole version's index", store.StatementTimeoutConfig(wholeVersionStatementTimeout))
		return nil
	}); err != nil {
		return nil, err
	}
	return func() error {
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("give back the bound before a whole version's index", giveBack(wholeVersionWriteBefore))
			return nil
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, giveBack(wholeVersionReadsBefore)); err != nil {
			return fmt.Errorf("give back the bound in force before a whole version's index: %w", err)
		}
		return nil
	}, nil
}

func (s *Service) indexRenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, blocks []model.ArtifactBlock, tree *pmdoc.Node, settled *askBlockSources, publicationSeq *int64) (model.ReferenceChanges, graphstore.Uncaused, error) {
	return s.indexVersion(ctx, tx, artifactID, version, versionAt, markdown, blocks, &renderedTree{tree: tree}, false, settled, publicationSeq)
}

// indexVersion is indexRenderedVersion, with whole saying the pass reads the document's index
// and its text whole rather than deriving what the version changed: the index of a document that
// owes its block index to a pass after the commit (indexDocument), whose stored rows are the
// rows of a version no pass has filled the index for and so say nothing of what this version
// changed.
func (s *Service) indexVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string, blocks []model.ArtifactBlock, rendered *renderedTree, whole bool, settled *askBlockSources, publicationSeq *int64) (model.ReferenceChanges, graphstore.Uncaused, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	index, err := s.versionBlockIndex(ctx, tx, artifactID, markdown, blocks, whole)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	var tree *pmdoc.Node
	var recorded *pmdoc.Layout
	if rendered != nil {
		tree, recorded = rendered.tree, rendered.layout
	}
	// The document's own edges, read here because the derived scan stands on them: they say
	// whether the blocks the index names hold every mention the document cites. The
	// reconciliation of those edges below plans against this same read.
	held, err := versionHeldTargets(ctx, tx, artifactID)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	reader := refs.NewReader(ctx, tx, record.Writer, "artifact", artifactID, s.origins)
	located := s.versionMentions(reader, markdown, blocks, index, held, s.versionLayout(artifactID, markdown, recorded))
	var offsets []pmdoc.BlockOffset
	if rendered != nil {
		offsets = rendered.offsets
	}
	pointers := blockPointers(blocks, tree)
	tree, err = s.versionTree(ctx, artifactID, markdown, blocks, tree, offsets, recorded)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	facts, err := refs.DecisionFacts(ctx, tx, artifactID, record, blocks, tree, pointers, typedSources(ctx, tx, artifactID, tree, settled))
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	moved, indexBlocks, stated, won, err := planBlockIndex(ctx, tx, s.markingRule, index, refs.VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version, At: versionAt,
		Markdown: markdown, Blocks: blocks, Located: located, Pointers: pointers,
		Origins: s.origins, Typed: facts, Beside: removalsOf(ctx, artifactID),
		PublicationSeq: publicationSeq,
	})
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	if err := write(ctx, tx, indexBlocks); err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, located, moved, refs.MentionExcerpts(markdown, blocks, located, s.origins), won, held, true)
	if err != nil {
		return model.ReferenceChanges{}, graphstore.Uncaused{}, err
	}
	return changes, stated, endWholeVersionIndex(ctx, tx, end, clearOwed)
}

// versionBlockIndex is what the pass over one version's blocks plans against (refs.PlanBlocks):
// the document's block index as the transaction's own queued indexing of it leaves it, and as
// the stored rows hold it otherwise.
//
// A pass that holds the version's blocks derives it against those rows rather than reading every
// one of them (refs.DeriveBlockIndex): it streams them and keeps the rows of the blocks the
// version changed, dropped or holds no node for, which is the work the plan then does. That pass
// is counted `streamed`, never `whole`: it reads and allocates nothing in proportion to the
// document. Two passes read the rows whole instead (refs.ReadBlockIndexOver): one with no block
// list - a document this build cannot read, which the reconciliation indexes from its stored
// markdown alone - which has nothing to compare the rows with, and one over a document that owes
// its block index (whole), whose rows no pass has filled.
func (s *Service) versionBlockIndex(ctx context.Context, tx pgx.Tx, artifactID, markdown string, blocks []model.ArtifactBlock, whole bool) (refs.BlockIndex, error) {
	var queued refs.BlockIndex
	if ledger := queueFor(ctx, tx); ledger != nil {
		queued = ledger.blockIndexes[artifactID]
	}
	if whole || len(blocks) == 0 {
		return refs.ReadBlockIndexOver(ctx, tx, artifactID, queued)
	}
	s.blockWork().streamedPass(indexWholeSite)
	return refs.DeriveBlockIndex(ctx, tx, artifactID, markdown, blocks, queued)
}

// versionHeldTargets is the document's own edges as the version's index stands on them: the
// targets the transaction's own queued reconciliation of them leaves, when there is one, and the
// stored rows otherwise (refs.HeldTargets), which is the order the reconciliation this pass
// queues reads them in (planReplacementOver). The derived mention scan is held to them: an index
// that accounts for every one of them accounts for every mention of the document
// (refs.BlockIndex.ScannedBlocks).
func versionHeldTargets(ctx context.Context, tx pgx.Tx, artifactID string) ([]refs.Target, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if queued, held := ledger.referenced[refs.Target{Kind: "artifact", ID: artifactID}]; held {
			return queued, nil
		}
	}
	return refs.HeldTargets(ctx, tx, "artifact", artifactID)
}

// versionMentions is the mentions of markdown the index of one version resolves, in document
// order, through r, the Reader of that version's writer: the Mentions of the whole text where
// index derived nothing (a whole read, a reference written outside every block the version
// lists, or a document citing a target no block of it links to), and the mentions the blocks
// index names hold otherwise (refs.BlockIndex.ScannedBlocks): the blocks the version changed,
// the blocks holding a stored link, and every block that writes a reference at all, which the one
// walk of the markdown's bytes for references finds (mentions.CandidateOffsets), since a bare key
// or `#id` in an unchanged block can resolve only at this version. held is the document's own
// edges (refs.HeldTargets), which the index is held to accounting for.
//
// layout is the layout of the render markdown came from, where the pass holds one
// (versionLayout), and nil otherwise. Where it is not the layout of this markdown - the blocks it
// records do not stand where the version's blocks stand - the scan reads each block's code
// context from the markdown itself.
func (s *Service) versionMentions(r *refs.Reader, markdown string, blocks []model.ArtifactBlock, index refs.BlockIndex, held []refs.Target, layout *pmdoc.Layout) []text.Located {
	scan, derived := index.ScannedBlocks(blocks, held, mentions.CandidateOffsets(markdown))
	if !derived {
		return r.Mentions(markdown)
	}
	read := scannedBlocks(markdown, blocks, scan)
	if layout != nil && read.tiles {
		if located, ok := layoutMentions(r, layout, markdown, s.origins, read.blocks); ok {
			return located
		}
	}
	if located, ok := markdownMentions(r, markdown, read.blocks); ok {
		return located
	}
	return r.Mentions(markdown)
}

// scannedBlocks is the top-level blocks at the positions scan names (refs.BlockIndex.ScannedBlocks),
// with their ordinals among the document's top-level blocks and their ranges, and whether those
// blocks tile the markdown. blocks are the version's rendered blocks in document order, each
// parent before its children, and a block encloses the blocks that start after it and at or
// before its end (refs' aloneCandidates: an empty block at the end of its container starts
// where the container ends), so a block starting past the last top-level block's end starts a
// top-level block of its own.
func scannedBlocks(markdown string, blocks []model.ArtifactBlock, scan []int) scannedRead {
	read := scannedRead{blocks: make([]scannedBlock, 0, len(scan)), tiles: true}
	next, end := 0, 0
	var walk topLevelBlockWalk
	top := -1
	for position, block := range blocks {
		ordinal, starts := walk.step(block.From, block.To)
		if !starts {
			continue
		}
		if top = position; block.From != end {
			read.tiles = false
		}
		end = block.To + len("\n\n")
		if next >= len(scan) || scan[next] != position {
			continue
		}
		next++
		read.blocks = append(read.blocks, scannedBlock{id: block.ID, ordinal: ordinal, from: block.From, to: block.To})
	}
	if top >= 0 && blocks[top].To+len("\n") != len(markdown) {
		read.tiles = false
	}
	return read
}

func blockPointers(blocks []model.ArtifactBlock, tree *pmdoc.Node) []refs.Pointer {
	if len(blocks) == 0 || !pmdoc.HasLinkKinds() {
		return nil
	}
	var found []pmdoc.BlockPointer
	if tree != nil && !holdsUnreadBlock(tree) {
		found = pmdoc.BlockPointers(tree)
	} else {
		found = blockPointersOfBlocks(blocks)
	}
	pointers := make([]refs.Pointer, len(found))
	for index, pointer := range found {
		pointers[index] = refs.Pointer{Block: pointer.Block, BlockType: pointer.BlockType, Kind: pointer.Attribute, Target: pointer.Target, Targets: pointer.Targets}
	}
	return pointers
}

// versionTree supplies the typed-node pass's inputs. A sparse version takes the layout's
// immutable facts, including ask wording for copied-answer matching, without reading live blocks.
// A rendering with no layout reads the top-level holders the edit left unread instead.
func (s *Service) versionTree(ctx context.Context, artifactID, markdown string, blocks []model.ArtifactBlock, tree *pmdoc.Node, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) (*pmdoc.Node, error) {
	if tree == nil {
		// blockPointers reads block[] links straight from blocks when tree is nil
		// (blockPointersOfBlocks), so a version with no tree parses markdown only
		// when the typed-node pass has decisions, readings, or asks to walk.
		if len(blocks) == 0 || !refs.HoldsTypedBlocks(blocks) {
			return nil, nil
		}
		read, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			s.log().Warn("dispatch: a document version's block pointers and typed nodes are not indexed: its markdown does not read back",
				"artifact", artifactID, "error", LoggedError(err))
			return nil, nil
		}
		return read, nil
	}
	if !holdsUnreadBlock(tree) || !refs.HoldsTypedBlocks(blocks) {
		return tree, nil
	}
	if facts, measured := layout.TypedFactsTree(); measured {
		return facts, nil
	}
	unread := map[int]struct{}{}
	var walk topLevelBlockWalk
	for _, offset := range offsets {
		top, _ := walk.step(offset.From, offset.To)
		if offset.Type != "decision" && offset.Type != "reading" && !pmdoc.TypeWaitsOnPerson(offset.Type) {
			continue
		}
		if top < 0 || top >= len(tree.Children) {
			return nil, fmt.Errorf("%w: a typed block's offset names no top-level block", pmdoc.ErrStandIn)
		}
		if tree.Children[top].Unfilled() {
			unread[top] = struct{}{}
		}
	}
	if len(unread) == 0 {
		return tree, nil
	}
	read, err := s.readTopLevelBlocks(ctx, joinedLiveWrite(ctx, artifactID), tree, unread)
	if err != nil {
		return nil, err
	}
	owned := *tree
	owned.Children = slices.Clone(tree.Children)
	for index, block := range read {
		owned.Children[index] = block
	}
	return &owned, nil
}

// blockPointersOfBlocks is what pmdoc.BlockPointers lists over the tree a version was rendered
// from, read instead off the blocks that render named: each typed block's own `block[]` values
// (pmdoc.BlockPointersOf), in document order, and none from a typed block repeating the id of a
// typed block before it, which is the rule BlockPointers keeps over the tree and which
// BlockPointersOf leaves to its caller. A pass with no tree reads them here rather than parsing
// the whole markdown back, so the index of a version costs its own blocks and not the document.
//
// A block's attributes reach it written, as the markdown carries them
// (blockwire.BlockAttributeValue), so a `block[]` value is read back through the one reader of that
// spelling (pmdoc.ParseBlockPointerValue) and every other value stands as it is written: only a
// pointer attribute's value is read, and a pointer value no reader can read lists no pointer, as
// a value that is no canonical reference lists none.
func blockPointersOfBlocks(blocks []model.ArtifactBlock) []pmdoc.BlockPointer {
	var found []pmdoc.BlockPointer
	var held map[string]struct{}
	var attrs pmdoc.BlockValues
	for _, block := range blocks {
		if !pmdoc.IsTypedBlock(block.Type) {
			continue
		}
		if block.ID != "" {
			if _, repeated := held[block.ID]; repeated {
				continue
			}
			if held == nil {
				held = map[string]struct{}{}
			}
			held[block.ID] = struct{}{}
		}
		if len(block.Attributes) == 0 {
			continue
		}
		if attrs == nil {
			attrs = make(pmdoc.BlockValues, len(block.Attributes))
		}
		clear(attrs)
		for _, attribute := range block.Attributes {
			if values, err := pmdoc.ParseBlockPointerValue(attribute.Value); err == nil {
				attrs[attribute.Name] = values
				continue
			}
			attrs[attribute.Name] = attribute.Value
		}
		found = append(found, pmdoc.BlockPointersOf(block.ID, block.Type, pmdoc.Attrs{Block: attrs})...)
	}
	return found
}

func (s *Service) indexUnrenderedVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, markdown string) (model.ReferenceChanges, error) {
	end, err := boundWholeVersionIndex(ctx, tx)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	reader := refs.NewReader(ctx, tx, writer, "artifact", artifactID, s.origins)
	changes, clearOwed, err := replaceVersionRefs(ctx, tx, artifactID, version, versionAt, reader.Mentions(markdown), nil, nil, false, nil, false)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, endWholeVersionIndex(ctx, tx, end, clearOwed)
}

func endWholeVersionIndex(ctx context.Context, tx pgx.Tx, end func() error, clearOwed WriteStep) error {
	if err := end(); err != nil {
		return err
	}
	if clearOwed == nil {
		return nil
	}
	return write(ctx, tx, clearOwed)
}

func replaceVersionRefs(ctx context.Context, tx pgx.Tx, artifactID string, version int, versionAt time.Time, located []text.Located, moved []refs.Target, excerpts map[refs.Target]model.GraphExcerpt, blocksIndexed bool, held []refs.Target, readHeld bool) (changes model.ReferenceChanges, clearOwed WriteStep, err error) {
	replacement, _, err := planReplacementOver(ctx, tx, "artifact", artifactID, text.Refs(located), &versionAt, held, readHeld)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if blocksIndexed {
		replacement = replacement.SettlingForms()
	}
	counted := slices.Concat(replacement.Changed(), moved)
	if excerpts != nil {
		recorded, err := refs.ExcerptsMoved(ctx, tx, artifactID, version, replacement.Held(), excerpts)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		counted = append(counted, recorded...)
	} else {
		byRow, err := fleetOwesExcerptsByRow(ctx, tx)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		if byRow {
			clearOwed = func(b *store.WriteBatch) error {
				refs.ClearExcerpts(b, artifactID)
				return nil
			}
		}
	}
	changes, err = refs.CountedChanges(ctx, tx, counted)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, clearOwed, write(ctx, tx, func(b *store.WriteBatch) error {
		if excerpts != nil {
			replacement.QueueWithExcerpts(b, version, excerpts)
			refs.QueueRecordExcerpts(b, artifactID, version, excerpts)
		} else {
			replacement.Queue(b)
			refs.OweExcerpts(b, artifactID, version)
		}
		return nil
	})
}

func fleetOwesExcerptsByRow(ctx context.Context, db store.Queryer) (bool, error) {
	return processes.ExcerptsOwedByRow(ctx, db)
}

func planBlockIndex(ctx context.Context, tx pgx.Tx, rule int, index refs.BlockIndex, version refs.VersionBlocks) ([]refs.Target, WriteStep, graphstore.Uncaused, bool, error) {
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	indexing, err := refs.PlanBlocks(ctx, tx, versions.HeadForm, index, rule, now, version)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		return nil, nil, graphstore.Uncaused{}, false, err
	}
	recordBlockIndex(ctx, tx, version.ArtifactID, indexing.Held())
	indexBlocks := func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}
	return slices.Concat(indexing.Moved(), cited), indexBlocks, indexing.Stated(), indexing.Won(), nil
}

func heldBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string) (refs.BlockIndex, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if index, held := ledger.blockIndexes[artifactID]; held {
			return index, nil
		}
	}
	return refs.ReadBlockIndex(ctx, tx, artifactID)
}

func recordBlockIndex(ctx context.Context, tx pgx.Tx, artifactID string, index refs.BlockIndex) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.blockIndexes == nil {
		ledger.blockIndexes = make(map[string]refs.BlockIndex)
	}
	ledger.blockIndexes[artifactID] = index
}

func indexedVersionOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (refs.IndexedVersion, error) {
	address, err := addressOfDocument(ctx, tx, artifactID)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	writer, err := versionWriterOf(ctx, tx, artifactID, version)
	if err != nil {
		return refs.IndexedVersion{}, err
	}
	record := refs.IndexedVersion{RefKey: address.RefKey, Issue: address.IssueKey, Writer: writer}
	record.Project, record.Parties = graphstore.SessionScope(address.Project, address.Session)
	return record, nil
}

func versionWriterOf(ctx context.Context, tx pgx.Tx, artifactID string, version int) (model.Actor, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued && pending.Number == version {
			if len(pending.Authors) > 0 {
				return pending.Authors[0], nil
			}
			return model.Actor{}, nil
		}
	}
	record, err := refs.ReadIndexedVersion(ctx, tx, artifactID, version)
	if err != nil {
		return model.Actor{}, err
	}
	return record.Writer, nil
}

func planReplacement(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time) (refs.Replacement, error) {
	replacement, _, err := planReplacementOver(ctx, tx, fromKind, fromID, found, insertedAt, nil, false)
	return replacement, err
}

func planReplacementOver(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, insertedAt *time.Time, stored []refs.Target, read bool) (refs.Replacement, bool, error) {
	ledger := queueFor(ctx, tx)
	source := refs.Target{Kind: fromKind, ID: fromID}
	var replacement refs.Replacement
	held, known := stored, read
	if ledger != nil {
		if queued, ok := ledger.referenced[source]; ok {
			held, known, read = queued, true, false
		}
	}
	if known {
		replacement = refs.PlanReplaceFrom(held, fromKind, fromID, found, insertedAt)
	} else {
		var err error
		if replacement, err = refs.PlanReplace(ctx, tx, fromKind, fromID, found, insertedAt); err != nil {
			return refs.Replacement{}, false, err
		}
	}
	if ledger != nil {
		if ledger.referenced == nil {
			ledger.referenced = make(map[refs.Target][]refs.Target)
		}
		ledger.referenced[source] = replacement.Held()
	}
	return replacement, read, nil
}

func planReplaceCounted(
	ctx context.Context,
	tx pgx.Tx,
	fromKind, fromID string,
	found []text.Ref,
	insertedAt *time.Time,
	moved []refs.Target,
) (model.ReferenceChanges, WriteStep, error) {
	replacement, err := planReplacement(ctx, tx, fromKind, fromID, found, insertedAt)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}, nil
}

func planAskPartIndex(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, at time.Time) (refs.ItemIndexing, refs.ItemIndex, error) {
	ledger := queueFor(ctx, tx)
	index, held := refs.ItemIndex{}, false
	var ahead *refs.ItemIndexRead
	if ledger != nil {
		if index, held = ledger.askParts[ask.ID]; !held {
			ahead = ledger.partReads[ask.ID]
			delete(ledger.partReads, ask.ID)
		}
	}
	if !held {
		var err error
		if ahead != nil {
			index, err = ahead.Index(ctx, tx)
		} else {
			index, err = refs.ReadItemIndex(ctx, tx, refs.ItemAsk, ask.ID)
		}
		if err != nil {
			return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
	}
	indexing, err := refs.PlanAskParts(index, r, ask, indexed, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, err
	}
	if ledger != nil {
		if ledger.askParts == nil {
			ledger.askParts = make(map[string]refs.ItemIndex)
		}
		ledger.askParts[ask.ID] = indexing.Held()
	}
	return indexing, index, nil
}

// planAskQuestionAfterParts plans the reconciliation of the ask's own references that a write of
// its parts alone queues after them, a new edge dated at, settling the forms queue in the
// statement that settles the whole grammar's (refs.Replacement.SettlingForms): the question is
// the rest of the ask's text, so with it the write has indexed the whole of it, after every
// delete that index made. It reads the text the ask's own refs rows hold, which its caller read
// through refs.AskIndexedText: its question, and nothing for an ask a document block holds, whose
// question the document indexes. It plans against the question's edges as the transaction's own
// queued reconciliation of them leaves them, when there is one, else as the read of the ask's
// part index found them (refs.ItemIndex.HeldRefs), which costs the write no read of its own, else
// as read in tx (planReplacementOver), and answers too whether it planned against that index's read.
func planAskQuestionAfterParts(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, at time.Time, index refs.ItemIndex) (refs.Replacement, bool, error) {
	held, read := index.HeldRefs()
	found := text.Refs(r.Mentions(indexed.Question))
	replacement, fromRead, err := planReplacementOver(ctx, tx, "ask", ask.ID, found, &at, held, read)
	if err != nil {
		return refs.Replacement{}, false, fmt.Errorf("index ask %s: %w", ask.ID, err)
	}
	return replacement.SettlingForms(), fromRead, nil
}

func planAskPartsCounted(
	ctx context.Context,
	tx pgx.Tx,
	r *refs.Reader,
	ask model.Ask,
	indexed refs.AskText,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, WriteStep, error) {
	indexing, index, err := planAskPartIndex(ctx, tx, r, ask, indexed, at)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if questionReconciled {
		indexing = indexing.SettlingForms()
		counted, err := refs.CountedChanges(ctx, tx, indexing.Moved())
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}, nil
	}
	question, fromRead, err := planAskQuestionAfterParts(ctx, tx, r, ask, indexed, at, index)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	counted, err := refs.CountedChanges(ctx, tx, slices.Concat(indexing.Moved(), question.Changed()))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if fromRead && len(question.Changed()) == 0 {
		indexing = indexing.SettlingForms().SettlingGrammar()
		return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}, nil
	}
	return refs.MergeChanges(beside, counted), func(b *store.WriteBatch) error {
		indexing.Queue(b)
		question.Queue(b)
		return nil
	}, nil
}

// planAskReferences is planReplaceCounted for the ask's own references: the ones the text its
// refs rows are written from cites, which its caller read through refs.AskIndexedText and passes
// as indexed, read with the whole grammar through r (refs.Reader.Mentions). An ask a document
// block holds writes none: its question is the block's, which the document's own index holds. A
// caller that read the ask from the database asks the block index whether its block still stands
// (refs.AskBlockHeld); settlement takes the block of the tree it settles.
func planAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText) (model.ReferenceChanges, WriteStep, error) {
	found := text.Refs(r.Mentions(indexed.Question))
	return planReplaceCounted(ctx, tx, "ask", ask.ID, found, nil, nil)
}

func planEditedAskReferences(ctx context.Context, tx pgx.Tx, r *refs.Reader, ask model.Ask, indexed refs.AskText, previous string) (model.ReferenceChanges, WriteStep, error) {
	found := text.Refs(r.Mentions(indexed.Question))
	moved := refs.EditedTargets(indexed.Before(previous), indexed.Question, r.Origins(), found)
	return planReplaceCounted(ctx, tx, "ask", ask.ID, found, nil, moved)
}

const ExcerptsOwedChannel = "dispatch_excerpts_owed"

const (
	referenceExcerptBatch        = 20
	referenceExcerptRetryCeiling = 6 * time.Hour
)

type excerptSchedule struct {
	minGap    time.Duration
	retryBase time.Duration
	idle      func()
}

var referenceExcerptSchedule = excerptSchedule{minGap: 2 * time.Second, retryBase: time.Minute}

const ReferenceExcerptLease = "reference-excerpts"

func (s *Service) RunReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	s.runReferenceExcerptReconciliation(ctx, leases, wake, referenceExcerptSchedule)
}

func (s *Service) runReferenceExcerptReconciliation(ctx context.Context, leases duty.Leases, wake <-chan struct{}, schedule excerptSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	marked := false
	duty.RunWoken(ctx, duty.WokenLoop{
		Lease:  ReferenceExcerptLease,
		Leases: leases,
		Logger: s.logger,
		Wake:   wake,
		MinGap: schedule.minGap,
		Retry:  schedule.minGap,
		Idle:   schedule.idle,
		Pass: func(ctx context.Context) time.Time {
			if !marked {
				marked = s.markStaleExcerpts(ctx)
			}
			return s.reconcileExcerptPass(ctx, schedule)
		},
	})
}

func (s *Service) markStaleExcerpts(ctx context.Context) bool {
	var report refs.StaleExcerptsReport
	marked, err := refs.MarkStaleExcerpts(refs.WithStaleExcerptsReport(ctx, &report), s.store.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: mark stale reference excerpts", "error", err)
		}
		return false
	}
	switch {
	case marked > 0:
		s.log().Info("dispatch: marked stale reference excerpts owed",
			"mentions", marked, "batches", report.Batches, "longest_batch", report.LongestBatch)
	case report.Batches > 0:
		s.log().Info("dispatch: checked stale reference excerpts",
			"batches", report.Batches, "longest_batch", report.LongestBatch)
	}
	return true
}

func (s *Service) reconcileExcerptPass(ctx context.Context, schedule excerptSchedule) time.Time {
	documents, full, err := s.reconcileReferenceExcerpts(ctx, schedule.retryBase)
	if documents > 0 {
		s.log().Info("dispatch: reconciled reference excerpts", "documents", documents)
	}
	switch {
	case ctx.Err() != nil:
		return time.Time{}
	case err != nil:
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	case full:
		return time.Now()
	}
	var next time.Time
	if judged := s.excerptMoment(); judged == nil {
		next, err = refs.NextExcerptRetry(ctx, s.store.Pool)
	} else {
		var wait time.Duration
		var owed bool
		if wait, owed, err = refs.NextExcerptRetryAt(ctx, s.store.Pool, judged); err == nil && owed {
			next = time.Now().Add(wait)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		s.log().Error("dispatch: reconcile reference excerpts", "error", err)
		return time.Now().Add(schedule.retryBase)
	}
	return next
}

func (s *Service) excerptMoment() *time.Time {
	return store.MomentOn(s.excerptClock)
}

func (s *Service) ReconcileReferenceExcerpts(ctx context.Context) (documents int, full bool, err error) {
	return s.reconcileReferenceExcerpts(ctx, referenceExcerptSchedule.retryBase)
}

func (s *Service) reconcileReferenceExcerpts(ctx context.Context, retryBase time.Duration) (documents int, full bool, err error) {
	drifted, err := refs.DriftedExcerptsAt(ctx, s.store.Pool, referenceExcerptBatch, s.excerptMoment())
	if err != nil {
		return 0, false, err
	}
	moved := 0
	deferDocument := func(document refs.ExcerptDrift) {
		if err := refs.DeferExcerptsAt(ctx, s.store.Pool, document.FromID, document.Version, retryBase, referenceExcerptRetryCeiling, s.excerptMoment()); err != nil {
			if ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not defer a document; the next batch reads it again",
					"artifact", document.FromID, "error", err)
			}
			return
		}
		moved++
	}
	for _, document := range drifted {
		var excerpts map[refs.Target]model.GraphExcerpt
		var cut *string
		markdown, blocks, hasState, err := s.textWithBlocksAndState(ctx, document.FromID)
		switch {
		case ctx.Err() != nil:
			return documents, false, ctx.Err()
		case errors.Is(err, ErrDocNewerContent):
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document holding an element this build cannot read; its mentions stay owed for a build that reads it",
				"artifact", document.FromID, "version", document.Version, "error", LoggedError(err))
			deferDocument(document)
			continue
		case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
			s.log().Warn("dispatch: reference excerpt reconciliation cannot read the document; its mentions keep the document's name",
				"artifact", document.FromID, "error", LoggedError(err))
		case err != nil:
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not read",
				"artifact", document.FromID, "error", LoggedError(err))
			deferDocument(document)
			continue
		default:
			record, err := refs.ReadIndexedVersion(ctx, s.store.Pool, document.FromID, document.Version)
			if err != nil {
				if ctx.Err() != nil {
					return documents, false, ctx.Err()
				}
				s.log().Error("dispatch: reference excerpt reconciliation deferred a document whose version's writer it could not read",
					"artifact", document.FromID, "version", document.Version, "error", err)
				deferDocument(document)
				continue
			}
			reader := refs.NewReader(ctx, s.store.Pool, record.Writer, "artifact", document.FromID, s.origins)
			excerpts = refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), s.origins)
			if hasState {
				cut = &markdown
			}
		}
		if s.afterExcerptRead != nil {
			s.afterExcerptRead(document.FromID)
		}
		outcome, err := s.recordReconciledExcerpts(ctx, document, excerpts, cut)
		if err != nil {
			if ctx.Err() != nil {
				return documents, false, ctx.Err()
			}
			s.log().Error("dispatch: reference excerpt reconciliation deferred a document it could not record",
				"artifact", document.FromID, "error", err)
			deferDocument(document)
			continue
		}
		switch outcome {
		case excerptSkipped:
			moved++
			continue
		case excerptReadMismatch:
			s.log().Warn("dispatch: reference excerpt reconciliation deferred a document whose read was not the text of the version it listed; its mentions stay as they were",
				"artifact", document.FromID, "version", document.Version)
			deferDocument(document)
			continue
		}
		documents++
		moved++
		if document.BackedOff {
			if err := refs.ClearExcerptBackoff(ctx, s.store.Pool, document.FromID); err != nil && ctx.Err() == nil {
				s.log().Error("dispatch: reference excerpt reconciliation could not clear a document's backoff",
					"artifact", document.FromID, "error", err)
			}
		}
	}
	return documents, len(drifted) == referenceExcerptBatch && moved > 0, nil
}

type excerptRecordOutcome int

const (
	excerptRecorded excerptRecordOutcome = iota
	excerptSkipped
	excerptReadMismatch
)

func (s *Service) recordReconciledExcerpts(ctx context.Context, document refs.ExcerptDrift, excerpts map[refs.Target]model.GraphExcerpt, cut *string) (excerptRecordOutcome, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return excerptRecorded, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owner, _, err := lockArtifactOwner(ctx, tx, document.FromID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return excerptSkipped, nil
		}
		return excerptRecorded, err
	}
	if s.afterExcerptLock != nil {
		s.afterExcerptLock(document.FromID)
	}
	if owner.Retired {
		return excerptSkipped, nil
	}
	latest, err := savedVersionNumber(ctx, tx, document.FromID)
	if err != nil {
		return excerptRecorded, err
	}
	if latest > document.Version {
		return excerptSkipped, nil
	}
	stored, stamp, declared, err := readVersionText(ctx, tx, document.FromID, document.Version, cut)
	if err != nil {
		return excerptRecorded, err
	}
	if stored == nil || cut != nil && !holdsRendering(*stored, stamp, declared, *cut) {
		return excerptReadMismatch, nil
	}
	if _, err := refs.RecordExcerpts(ctx, tx, document.FromID, document.Version, excerpts); err != nil {
		return excerptRecorded, err
	}
	if err := tx.Commit(ctx); err != nil {
		return excerptRecorded, err
	}
	return excerptRecorded, nil
}
