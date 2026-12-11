package docs

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The version's ask strip works from its rendering. A version written without settling the
// document first takes the stored attributes off each ask block a version may not keep them on
// (storableVersionTree). The base decides that by walking the whole tree for an ask block
// carrying one, reads every ask block of the document to tell which of them has an ask, and
// renders the whole document again whenever the strip changed anything.
//
// An agent edit's version is written from a rendering - its markdown, its block offsets and its
// layout, which the write's splice left (spliceWritten) - and its tree holds a stand-in for every
// top-level block the edit never read. Nothing here walks that tree. The offsets record each
// typed block's id and the attributes its opening line wrote (pmdoc.BlockOffset), which are
// exactly the inputs the strip's choice turns on, so the choice costs the document's ask blocks
// and nothing more: no block is read, no tree is walked and no document is rendered where no ask
// block's strip would change it. Where one would, that block alone is read, stripped and spliced
// into the rendering (pmdoc.Layout.Splice), so the version's bytes are the bytes a whole render
// of the stripped tree writes and every other block is neither read nor rendered.

// askBlockType is the node type of an ask block, which the rendering's offsets name it by.
const askBlockType = "ask"

// renderedAskBlock is what a rendering says of one of its ask blocks without reading it: the
// block's id and which of the strip's inputs its opening line wrote.
type renderedAskBlock struct {
	// id is the block's own block id, which its ask row and its copy's candidates are keyed by.
	id string
	// from and to are the block's own byte range in the rendering's markdown, which says which
	// top-level block holds it (topLevelBlocksOf).
	from, to int
	// stored is whether the block holds an attribute a version can store (storedAskAttributes):
	// the one input that sends a document to the strip at all (holdsStoredAskAttribute).
	stored bool
	// kept is whether it holds an attribute a version keeps of an ask - a state other than open,
	// an answerer, a time or a copy's provenance - which says the asks of this document's blocks
	// are read at all (keptAskBlocks, holdsKeptAskAttribute).
	kept bool
	// unkept is whether the strip of a block that has an ask would change it: it holds the
	// answer's words or selection, or an open state (withoutUnkeptAskAttributes).
	unkept bool
}

// renderedAskBlocks is every ask block of a rendering, in document order, as its block offsets
// carry them. A rendering that identified no ask block answers none, which is every document
// holding none.
func renderedAskBlocks(offsets []pmdoc.BlockOffset) []renderedAskBlock {
	var blocks []renderedAskBlock
	for _, offset := range offsets {
		if offset.Type != askBlockType {
			continue
		}
		block := renderedAskBlock{id: offset.ID, from: offset.From, to: offset.To}
		for _, attribute := range offset.Attributes {
			if !slices.Contains(pmdoc.ServerAttributesInMarkdown(offset.Type), attribute.Name) {
				continue
			}
			block.stored = true
			switch {
			case attribute.Name == "answer" || attribute.Name == "selected":
				block.unkept = true
			case attribute.Name == "state" && attribute.Value == asks.StateOpen:
				block.unkept = true
			default:
				block.kept = true
			}
		}
		blocks = append(blocks, block)
	}
	return blocks
}

// holdsStoredAskAttributeInRendering is holdsStoredAskAttribute over a rendering's ask blocks:
// whether one of them holds an attribute a version can store, the one rendering the fleet is
// read for.
func holdsStoredAskAttributeInRendering(blocks []renderedAskBlock) bool {
	return slices.ContainsFunc(blocks, func(block renderedAskBlock) bool { return block.stored })
}

// storableVersionRendering is storableVersionTree for a version written from a rendering
// (captureWrite): the rendering a version stores, with each ask block a version may keep no
// stored attribute on stripped and spliced back into it. It answers rendered itself where no ask
// block's strip would change it, and where another build serves, whose pages read the attributes.
//
// write is the transaction's write of the document, whose state the rendering describes: an ask
// block the rendering names that the rendering's tree stands in for is read from that state
// (askBlockNodes), one block and no more.
func (s *Service) storableVersionRendering(ctx context.Context, tx pgx.Tx, artifactID string, write *liveWrite, rendered renderedTree) (renderedTree, error) {
	// kept for one release: roll-window-attributes
	blocks := renderedAskBlocks(rendered.offsets)
	if !holdsStoredAskAttributeInRendering(blocks) {
		return rendered, nil
	}
	// kept for one release: roll-window-attributes
	if twoBuilds, err := anotherBuildServes(ctx, tx); err != nil || twoBuilds {
		return rendered, err
	}
	stripped, err := s.strippedAskBlocks(ctx, tx, artifactID, write, rendered, blocks)
	if err != nil || len(stripped) == 0 {
		return rendered, err
	}
	return spliceStrippedBlocks(rendered, stripped)
}

// strippedAskBlocks is, for each top-level block of rendered whose ask blocks the strip changes,
// that block with the change made, under its index among the document's top-level blocks. It is
// empty where the strip changes nothing.
//
// Which blocks those are is read from the rendering alone wherever the rendering can say it: an
// ask block that has an ask keeps everything but the answer's words and an open state
// (withoutUnkeptAskAttributes), so an indexed, answered ask holding only its state and answerer
// is neither read nor rendered, as the base strips nothing there and reuses the rendering. An
// ask block no row indexes may still be a copy of another document's ask, which the rows cannot
// say: its block is read and its wording matched against the candidates, as
// readCopiedAskSources matches them, and the strip its match chooses applied.
//
// kept for one release: stored-ask-state
func (s *Service) strippedAskBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	write *liveWrite,
	rendered renderedTree,
	blocks []renderedAskBlock,
) (map[int]*pmdoc.Node, error) {
	// kept for one release: stored-ask-state
	keeping := slices.ContainsFunc(blocks, func(block renderedAskBlock) bool { return block.kept })
	var rows map[string]model.Ask
	if keeping {
		var err error
		if rows, err = loadAskBlocks(ctx, tx, artifactID); err != nil {
			return nil, err
		}
	}
	var wanted []renderedAskBlock
	for _, block := range blocks {
		if !block.stored {
			continue
		}
		if _, indexed := rows[block.id]; indexed && !block.unkept {
			// The lighter strip takes off what this block does not hold, so it changes nothing
			// and the block is neither read nor rendered.
			continue
		}
		wanted = append(wanted, block)
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	nodes, err := s.askBlockNodes(ctx, rendered, write, wanted)
	if err != nil {
		return nil, err
	}
	// kept for one release: stored-ask-state
	// The copies are read only where an ask block holds an attribute a version keeps: with none,
	// every block holds only what both strips take off, so the match cannot change what any of
	// them leaves, and the base reads neither the rows nor the copies there either
	// (keptAskBlocks).
	var copies map[string]bool
	if keeping {
		if copies, err = s.copiedAskBlocks(ctx, tx, artifactID, rows, nodes); err != nil {
			return nil, err
		}
	}
	changed := map[int]*pmdoc.Node{}
	for _, block := range wanted {
		held, read := nodes[block.id]
		if !read {
			continue
		}
		strip := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		if _, indexed := rows[block.id]; indexed || copies[block.id] {
			strip = withoutUnkeptAskAttributes
		}
		top := held.top
		source := changed[top]
		if source == nil {
			source = held.holder
		}
		next, took := withBlocksOfTypeChanged(source, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
			if id := node.ID(); id != block.id {
				return node, false
			}
			taken := attributesOf(node)
			if !strip(taken) {
				return node, false
			}
			copied := *node
			copied.Attrs = taken.Attrs
			return &copied, true
		})
		if !took {
			continue
		}
		changed[top] = next
	}
	return changed, nil
}

// askBlockRead is one ask block the strip may change: the top-level block holding it, as the
// rendering's tree holds it or as a read of the write's state gave it, the ask block itself
// inside that holder, and the holder's index among the document's top-level blocks.
type askBlockRead struct {
	holder *pmdoc.Node
	node   *pmdoc.Node
	top    int
}

// askBlockNodes is the node of each of wanted, with the top-level block of rendered holding it.
// A block the rendering's tree holds is taken from that tree; a block standing in a top-level
// block the edit never read (pmdoc.StandIn) is read from the write's own state, inside one
// speculation that restores the document, one block at a time and no more.
func (s *Service) askBlockNodes(ctx context.Context, rendered renderedTree, write *liveWrite, wanted []renderedAskBlock) (map[string]askBlockRead, error) {
	placed, tops := topLevelBlocksOf(rendered.offsets, wanted)
	if rendered.tree == nil {
		return nil, fmt.Errorf("the version's ask strip holds no tree of the rendering its %d ask blocks stand in", len(wanted))
	}
	if tops != len(rendered.tree.Children) || len(placed) != len(wanted) {
		return nil, fmt.Errorf("the version's ask strip placed %d of %d ask blocks among the rendering's %d top-level blocks, against the tree's %d",
			len(placed), len(wanted), tops, len(rendered.tree.Children))
	}
	nodes := make(map[string]askBlockRead, len(wanted))
	unread := map[int]struct{}{}
	for _, block := range wanted {
		top := placed[block.id]
		child := rendered.tree.Children[top]
		if child.Unfilled() {
			unread[top] = struct{}{}
			nodes[block.id] = askBlockRead{top: top}
			continue
		}
		node := askBlockNodeOf(child, block.id)
		if node == nil {
			return nil, fmt.Errorf("the version's ask strip found no ask block %s in top-level block %d", block.id, top)
		}
		nodes[block.id] = askBlockRead{holder: child, node: node, top: top}
	}
	if len(unread) == 0 {
		return nodes, nil
	}
	read, err := s.readTopLevelBlocks(ctx, write, rendered.tree, unread)
	if err != nil {
		return nil, err
	}
	for _, block := range wanted {
		held := nodes[block.id]
		if held.holder != nil {
			continue
		}
		holder := read[held.top]
		node := askBlockNodeOf(holder, block.id)
		if node == nil {
			return nil, fmt.Errorf("the version's ask strip found no ask block %s in top-level block %d", block.id, held.top)
		}
		nodes[block.id] = askBlockRead{holder: holder, node: node, top: held.top}
	}
	return nodes, nil
}

// readTopLevelBlocks reads each top-level block of tops from the state write's operations left,
// inside one speculation on the document they ran on with the write's own updates as priors,
// which restores that document (pmdoc.ReadBlockInTransaction). The blocks are the caller's own:
// the read copies what it reads. Several readers of a version's blocks go through it - the
// version's ask strip (askBlockNodes) and the approval carry (Service.carryBlockReader) - so
// its refusals name the read itself and no one of them.
func (s *Service) readTopLevelBlocks(ctx context.Context, write *liveWrite, tree *pmdoc.Node, tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
	if write == nil {
		return nil, fmt.Errorf("a block read of the version reads a block the transaction never read, and the transaction holds no write")
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	read := make(map[int]*pmdoc.Node, len(tops))
	if _, _, err := s.speculateOperation(write, doc, func(txn *crdt.Transaction) error {
		wanted := make(map[int]int, len(tops))
		for top := range tops {
			live, stands := tree.Children[top].LiveIndex()
			if !stands || live < 0 {
				return fmt.Errorf("%w: a block read of the version stands top-level block %d for no live block", pmdoc.ErrStandIn, top)
			}
			wanted[live] = top
		}
		var readErr error
		txn.GetXmlFragment(fragmentName).EachChild(func(live int, child crdt.XMLNode) bool {
			top, wanted := wanted[live]
			if !wanted {
				return true
			}
			element, isElement := child.(*crdt.YXmlElement)
			if !isElement {
				readErr = fmt.Errorf("%w: live top-level child %d is no element", pmdoc.ErrStandIn, live)
				return false
			}
			block, _, err := pmdoc.ReadBlockInTransaction(txn, element)
			if err != nil {
				readErr = documentSchemaError(err)
				return false
			}
			currentBlockWork().readBlock(block.ID())
			read[top] = block
			return len(read) < len(tops)
		})
		if readErr != nil {
			return readErr
		}
		for top := range tops {
			if read[top] == nil {
				return fmt.Errorf("%w: a block read of the version stands top-level block %d for no live block", pmdoc.ErrStandIn, top)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return read, nil
}

// topLevelBlocksOf places each ask block of wanted among the document's top-level blocks: the
// index of the top-level block whose bytes hold it, by id, and how many top-level blocks the
// rendering holds. A top-level block is an offset no earlier offset encloses, and every one of
// them carries an id by the time a batch has run (stampAskBlockIDs, pmdoc.EnsureBlockIDs), so
// the count is the document's own.
//
// wanted is in document order, as the offsets gave it (renderedAskBlocks), so one pass over the
// offsets places all of them, allocating only the answer. A block the pass does not reach
// leaves the answer shorter than wanted, which the caller reads as a rendering it cannot place
// its ask blocks in.
func topLevelBlocksOf(offsets []pmdoc.BlockOffset, wanted []renderedAskBlock) (map[string]int, int) {
	placed := make(map[string]int, len(wanted))
	tops, end, next := -1, -1, 0
	for _, offset := range offsets {
		if offset.From >= end {
			tops++
			end = offset.To
		}
		if next < len(wanted) && offset.ID == wanted[next].id && offset.From == wanted[next].from {
			placed[offset.ID] = tops
			next++
		}
	}
	return placed, tops + 1
}

// askBlockNodeOf is the ask block node of node carrying id, wherever it stands under it, and nil
// where none does.
func askBlockNodeOf(node *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if found != nil || child.Type != askBlockType {
			return found == nil
		}
		if held := child.ID(); held == id {
			found = child
		}
		return found == nil
	})
	return found
}

// spliceStrippedBlocks is rendered with each block of stripped written again in its place, by
// pmdoc.Layout.AgentSplice, which writes exactly the bytes a whole render of the new document
// writes, reads no block the change leaves alone, and declines as an agent edit's splice
// declines, a document holding a block the narrowed verbatim-text rule flags among them. A
// splice the layout declines leaves the version to a whole render of the stripped tree, as the
// base renders it.
func spliceStrippedBlocks(rendered renderedTree, stripped map[int]*pmdoc.Node) (renderedTree, error) {
	tree := strippedTree(rendered.tree, stripped)
	if rendered.layout == nil {
		return renderWholeStrippedTree(tree)
	}
	runs := make([]pmdoc.BlockRun, 0, 2*len(stripped)+1)
	for index := range tree.Children {
		edit := pmdoc.BlockKept
		if _, changed := stripped[index]; changed {
			edit = pmdoc.BlockChanged
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
	}
	markdown, offsets, layout, ok, _, _ := rendered.layout.AgentSplice(rendered.markdown, rendered.offsets, runs, func(index int) (*pmdoc.Node, error) {
		block := tree.Children[index]
		if block.Unfilled() {
			// The splice reads a block beyond the ones the strip changed only where a guard asks
			// for it (a flipped list marker, a moved first block), which no change of an ask
			// block's attributes makes. Reading one the edit never read would render it empty,
			// so the splice declines instead.
			return nil, fmt.Errorf("%w: the version's ask strip was asked to render top-level block %d, which the edit never read", pmdoc.ErrStandIn, index)
		}
		return block, nil
	})
	if !ok {
		return renderWholeStrippedTree(tree)
	}
	for index := range tree.Children {
		if _, changed := stripped[index]; changed {
			id := tree.Children[index].ID()
			currentBlockWork().renderedBlock(id, "")
		}
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets, layout: layout, token: rendered.token, head: rendered.head}, nil
}

// strippedTree is tree with each top-level block of stripped in its place: the children are
// copied, and every block the strip left alone is the tree's own node.
func strippedTree(tree *pmdoc.Node, stripped map[int]*pmdoc.Node) *pmdoc.Node {
	next := *tree
	next.Children = append([]*pmdoc.Node(nil), tree.Children...)
	for index, block := range stripped {
		next.Children[index] = block
	}
	return &next
}

// renderWholeStrippedTree is the rendering of a stripped tree the splice declined, rendered whole
// as the base renders it. A tree holding a block the edit never read cannot be rendered at all,
// and the refusal says so.
func renderWholeStrippedTree(tree *pmdoc.Node) (renderedTree, error) {
	if holdsUnreadBlock(tree) {
		return renderedTree{}, fmt.Errorf("%w: the version's ask strip declined its splice on a document holding a block the edit never read", pmdoc.ErrStandIn)
	}
	done := wholeRenderAt("storableVersionTree", wholeCauseAskStrip)
	defer done()
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets}, nil
}

// wholeCauseAskStrip marks the whole render a version makes where the splice of its stripped ask
// blocks was declined: the layout cannot continue that render, so the stripped document is
// rendered whole, as the base renders every stripped document.
const wholeCauseAskStrip = "ask strip"

// copiedAskBlocks reports, for each ask block of nodes that no row indexes, whether it is a copy
// of an ask on another document of its owner: the candidates are found by block id and the match
// compares the block's wording with each candidate's and its history's, exactly as
// readCopiedAskSources matches them. A document whose every read block has a row asks nothing.
//
// kept for one release: stored-ask-state
func (s *Service) copiedAskBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	rows map[string]model.Ask,
	nodes map[string]askBlockRead,
) (map[string]bool, error) {
	var blocks []askBlock
	var unindexed []string
	for id, read := range nodes {
		if _, indexed := rows[id]; indexed {
			continue
		}
		block, err := parseAskBlock(read.node)
		if err != nil {
			// A block settlement cannot read is no copy of anything, as readableAskBlocks leaves
			// it out of the blocks the copies are matched over.
			continue
		}
		blocks = append(blocks, block)
		unindexed = append(unindexed, id)
	}
	if len(unindexed) == 0 {
		return nil, nil
	}
	slices.Sort(unindexed)
	owner, err := documentOwner(ctx, tx, artifactID)
	if err != nil {
		return nil, err
	}
	sources, err := readCopiedAskSources(ctx, tx, artifactID, owner, blocks, unindexed)
	if err != nil {
		return nil, err
	}
	copies := make(map[string]bool, len(sources))
	for id := range sources {
		copies[id] = true
	}
	return copies, nil
}

// askWordingDigest is the digest of one ask wording: the SHA-256 of a length-prefixed encoding of
// the four fields a copy's match compares (askBlock.asks) - the question, the options in order,
// each its label and then its description, whether several may be chosen, and the urgency. Every
// field and every boundary between them is written, so two wordings the exact comparison calls
// equal carry one digest and two it tells apart carry two: an option split in two that joins to
// the same text encodes its own lengths and so digests differently.
//
// It is the comparison the strip's copy match is to run on once the layout keeps a digest for
// each ask block it writes: until then,
// the match reads the blocks it has no row for and compares their wordings field by field
// (copiedAskBlocks, readCopiedAskSources), and this is reached through AskWordingDigestForTest,
// which holds the two against each other.
func askWordingDigest(wording model.AskEditPrevious) [sha256.Size]byte {
	hash := sha256.New()
	var header [9]byte
	write := func(tag byte, value string) {
		header[0] = tag
		binary.BigEndian.PutUint64(header[1:], uint64(len(value)))
		hash.Write(header[:])
		hash.Write([]byte(value))
	}
	write('q', wording.Question)
	binary.BigEndian.PutUint64(header[1:], uint64(len(wording.Options)))
	header[0] = 'n'
	hash.Write(header[:])
	for _, option := range wording.Options {
		write('l', option.Label)
		write('d', option.Description)
	}
	multiple := "0"
	if wording.Multiple {
		multiple = "1"
	}
	write('m', multiple)
	write('u', wording.Urgency)
	var digest [sha256.Size]byte
	hash.Sum(digest[:0])
	return digest
}

// AskWordingDigestForTest is the digest of the ask wording wording, the JSON of a
// model.AskEditPrevious, as askWordingDigest takes it: two wordings the exact comparison calls
// equal answer one digest. The edit-cost tests reach it by reflection, so no test file of this
// package names a symbol only this tree has.
func (s *Service) AskWordingDigestForTest(wording []byte) []byte {
	var decoded model.AskEditPrevious
	if err := json.Unmarshal(wording, &decoded); err != nil {
		return nil
	}
	digest := askWordingDigest(decoded)
	return digest[:]
}
