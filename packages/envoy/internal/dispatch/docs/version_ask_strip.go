package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A version written without settling the document first strips the stored attributes from
// each ask block that may not keep them (storableVersionTree).
//
// An agent edit's version is written from a rendering - its markdown, its block offsets and its
// layout, which the write's splice left (spliceWritten) - and its tree holds a stand-in for every
// top-level block the edit never read. Nothing here walks those unread blocks. The offsets record each
// typed block's id and the attributes its opening line wrote (pmdoc.BlockOffset), which are
// exactly the inputs the strip's choice turns on, so the choice costs the document's ask blocks
// and nothing more: no block is read, no tree is walked and no document is rendered where no ask
// block's strip would change it. Where one would, that block alone is read, stripped and spliced
// into the rendering (pmdoc.Layout.AgentSplice), so the version's bytes are the bytes a whole
// render of the stripped tree writes; the splice reads a block beyond the stripped ones only where
// it decides that block again, and a splice it declines reads and renders the document whole.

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

// renderedAskBlocks is every ask block of a rendering made under schema, in document order, as
// its block offsets carry them. A rendering that identified no ask block answers none, which is
// every document holding none.
func renderedAskBlocks(schema pmdoc.SchemaContext, offsets []pmdoc.BlockOffset) []renderedAskBlock {
	var blocks []renderedAskBlock
	for _, offset := range offsets {
		if !schema.TypeWaitsOnPerson(offset.Type) {
			continue
		}
		server := schema.ServerAttributesInMarkdown(offset.Type)
		block := renderedAskBlock{id: offset.ID, from: offset.From, to: offset.To}
		for _, attribute := range offset.Attributes {
			if !slices.Contains(server, attribute.Name) {
				continue
			}
			block.stored = true
			switch {
			case attribute.Name == "answer" || attribute.Name == "selected":
				block.unkept = true
			case attribute.Name == "state" && attribute.Value == string(pmdoc.AskStateOpen):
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
	blocks := renderedAskBlocks(rendered.schema, rendered.offsets)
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
	out, err := spliceStrippedBlocks(write, rendered, stripped, func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
		return s.readTopLevelBlocks(ctx, write, rendered.tree, tops)
	})
	if err != nil {
		return renderedTree{}, err
	}
	// The blocks the strip changed are the version's blocks whose stored text is not the rendering
	// of the state's (versionState.transformed).
	out.state = rendered.state.withOrdinals(slices.Sorted(maps.Keys(stripped)))
	return out, nil
}

// askBlockRead is one ask block the strip may change: the top-level block holding it, as the
// rendering's tree holds it or as a read of the write's state gave it, the ask block itself
// inside that holder, and the holder's index among the document's top-level blocks.
type askBlockRead struct {
	holder *pmdoc.Node
	node   *pmdoc.Node
	top    int
}

// askWordingsForCopy borrows the layout's canonical wording. A nil entry is a recorded malformed
// ask, not a reason to read it again. A rendering without a record reads that holder once and
// retains the extracted facts for this classification and its holder for any ensuing strip.
func (s *Service) askWordingsForCopy(ctx context.Context, rendered *renderedTree, write *liveWrite, blocks []renderedAskBlock, indexed func(string) bool) (map[string]*pmdoc.AskWording, error) {
	wordings := make(map[string]*pmdoc.AskWording)
	wanted := make(map[string]bool)
	for _, block := range blocks {
		if !indexed(block.id) && block.stored {
			wanted[block.id] = true
		}
	}
	rendered.layout.WalkAskWordings(func(id string, wording *pmdoc.AskWording) {
		if _, seen := wordings[id]; wanted[id] && !seen {
			wordings[id] = wording
		}
	})
	var missing []renderedAskBlock
	seenMissing := make(map[string]bool)
	for _, block := range blocks {
		if _, recorded := wordings[block.id]; wanted[block.id] && !recorded && !seenMissing[block.id] {
			seenMissing[block.id] = true
			missing = append(missing, block)
		}
	}
	if len(missing) == 0 {
		return wordings, nil
	}
	nodes, err := s.askBlockNodes(ctx, *rendered, write, missing)
	if err != nil {
		return nil, err
	}
	holders := make(map[int]*pmdoc.Node)
	for id, read := range nodes {
		wordings[id] = nil
		if block, err := parseAskBlockForSchema(rendered.schema, read.node); err == nil {
			wordings[id] = block.canonicalWording()
		}
		holders[read.top] = read.holder
	}
	rendered.tree = rendered.tree.Replacing(holders)
	return wordings, nil
}

// holdsUnkeptAskAttribute is the read-only predicate for withoutUnkeptAskAttributes, used before
// copying an ask's attribute map.
func holdsUnkeptAskAttribute(node *pmdoc.Node) bool {
	_, selected := node.Attrs.Block["selected"]
	_, answer := node.Attrs.Block["answer"]
	state, _ := pmdoc.AskOf(node).State()
	return selected || answer || state == pmdoc.AskStateOpen
}

// askBlockNodes is the node of each of wanted, with the top-level block of rendered holding it.
// A block the rendering's tree holds is taken from that tree; a block standing in a top-level
// block the edit never read (pmdoc.SparseDocument) is read from the write's own state, inside one
// speculation that restores the document, one block at a time and no more.
func (s *Service) askBlockNodes(ctx context.Context, rendered renderedTree, write *liveWrite, wanted []renderedAskBlock) (map[string]askBlockRead, error) {
	// A whole tree can hold empty paragraphs that render no offset. Place its asks
	// by their actual top-level holder rather than counting only written blocks.
	if whole, err := rendered.tree.Whole(); err == nil && whole != nil {
		nodes := make(map[string]askBlockRead, len(wanted))
		wantedIDs := make(map[string]struct{}, len(wanted))
		for _, block := range wanted {
			wantedIDs[block.id] = struct{}{}
		}
		for top, holder := range whole.Children {
			pmdoc.Walk(holder, func(node *pmdoc.Node) bool {
				if rendered.schema.TypeWaitsOnPerson(node.Type) {
					if _, wanted := wantedIDs[node.ID()]; wanted {
						nodes[node.ID()] = askBlockRead{holder: holder, node: node, top: top}
					}
				}
				return true
			})
		}
		if len(nodes) != len(wanted) {
			return nil, fmt.Errorf("the version's ask strip found %d of %d ask blocks in its tree", len(nodes), len(wanted))
		}
		return nodes, nil
	}
	placed, tops := topLevelBlocksOf(rendered.offsets, wanted)
	if rendered.tree == nil {
		return nil, fmt.Errorf("the version's ask strip holds no tree of the rendering its %d ask blocks stand in", len(wanted))
	}
	if tops != rendered.tree.Blocks() || len(placed) != len(wanted) {
		return nil, fmt.Errorf("the version's ask strip placed %d of %d ask blocks among the rendering's %d top-level blocks, against the tree's %d",
			len(placed), len(wanted), tops, rendered.tree.Blocks())
	}
	nodes := make(map[string]askBlockRead, len(wanted))
	unread := map[int]struct{}{}
	for _, block := range wanted {
		top := placed[block.id]
		child, read := rendered.tree.Block(top)
		if !read {
			unread[top] = struct{}{}
			nodes[block.id] = askBlockRead{top: top}
			continue
		}
		node := askBlockNodeOf(rendered.schema, child, block.id)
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
		node := askBlockNodeOf(rendered.schema, holder, block.id)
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
// version's ask strip (askBlockNodes, spliceStrippedBlocks) and the approval carry
// (Service.carryBlockReader) - so its refusals name the read itself and no one of them.
func (s *Service) readTopLevelBlocks(ctx context.Context, write *liveWrite, tree *pmdoc.SparseDocument, tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
	if write == nil {
		return nil, fmt.Errorf("a block read of the version reads a block the transaction never read, and the transaction holds no write")
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	read := make(map[int]*pmdoc.Node, len(tops))
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		wanted := make(map[int]int, len(tops))
		for top := range tops {
			live, stands := tree.LiveIndex(top)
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
			block, _, err := write.schema.ReadBlockInTransaction(txn, element)
			if err != nil {
				readErr = documentSchemaError(err)
				return false
			}
			write.blockWork().readBlock(block.ID())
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

// topLevelBlockWalk places preorder offsets in their top-level holders. An empty last child
// starts at its container's end and is still enclosed, as refs' aloneCandidates treats it.
type topLevelBlockWalk struct {
	count, end int
}

func (walk *topLevelBlockWalk) step(from, to int) (ordinal int, starts bool) {
	if walk.count > 0 && from <= walk.end {
		return walk.count - 1, false
	}
	walk.count++
	walk.end = to
	return walk.count - 1, true
}

// topLevelBlocksOf places each ask block of wanted among the document's top-level blocks: the
// index of the top-level block whose bytes hold it, by id, and how many top-level blocks the
// rendering holds. A top-level block is an offset no earlier offset encloses, and every one of
// them carries an id by the time a batch has run (stampSparseAskBlockIDs, pmdoc.EnsureBlockIDs), so
// the count is the document's own.
//
// wanted is in document order, as the offsets gave it (renderedAskBlocks), so one pass over the
// offsets places all of them, allocating only the answer. A block the pass does not reach
// leaves the answer shorter than wanted, which the caller reads as a rendering it cannot place
// its ask blocks in.
func topLevelBlocksOf(offsets []pmdoc.BlockOffset, wanted []renderedAskBlock) (map[string]int, int) {
	placed := make(map[string]int, len(wanted))
	var walk topLevelBlockWalk
	next := 0
	for _, offset := range offsets {
		top, _ := walk.step(offset.From, offset.To)
		if next < len(wanted) && offset.ID == wanted[next].id && offset.From == wanted[next].from {
			placed[offset.ID] = top
			next++
		}
	}
	return placed, walk.count
}

// askBlockNodeOf is the node of node carrying id whose type waits on a person under schema,
// wherever it stands under it, and nil where none does.
func askBlockNodeOf(schema pmdoc.SchemaContext, node *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(child.Type) {
			return true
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
// writes and declines as an agent edit's splice declines. read reads top-level blocks the edit
// never read from the write's state (Service.readTopLevelBlocks): the splice asks for one beyond
// the stripped blocks where it decides that block again, a kept block holding text written as it
// stands whose follower the strip changed among them. A splice the layout declines, or a
// rendering holding no layout, leaves the version to a whole render of the stripped tree
// (renderWholeStrippedTree).
func spliceStrippedBlocks(write *liveWrite, rendered renderedTree, stripped map[int]*pmdoc.Node, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (renderedTree, error) {
	schema := rendered.schema
	if schema.Identity() == (pmdoc.StoredTaskContext{}) && rendered.layout != nil {
		schema = rendered.layout.SchemaContext()
	}
	tree := rendered.tree.Replacing(stripped)
	if rendered.layout == nil {
		return renderWholeStrippedTree(write, schema, tree, wholeCauseNoRendering, read)
	}
	runs := make([]pmdoc.BlockRun, 0, 2*len(stripped)+1)
	changedHolders := make([]int, 0, len(stripped))
	for index := range tree.Blocks() {
		edit := pmdoc.BlockKept
		if _, changed := stripped[index]; changed {
			changedHolders = append(changedHolders, index)
			edit = pmdoc.BlockChanged
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
	}
	markdown, offsets, layout, ok, cause, _ := rendered.layout.AgentSplice(rendered.markdown, rendered.offsets, runs, func(index int) (*pmdoc.Node, error) {
		if block, held := tree.Block(index); held {
			return block, nil
		}
		if read == nil {
			return nil, fmt.Errorf("%w: the version's ask strip was asked to render top-level block %d, which the edit never read, and reads no block", pmdoc.ErrStandIn, index)
		}
		blocks, err := read(map[int]struct{}{index: {}})
		if err != nil {
			return nil, err
		}
		return blocks[index], nil
	})
	if !ok {
		return renderWholeStrippedTree(write, schema, tree, cause, read)
	}
	layout = layout.WithAttributeStrippedStoredTaskIDs(rendered.layout, markdown, changedHolders)
	for index := range tree.Blocks() {
		if block, changed := stripped[index]; changed {
			write.blockWork().renderedBlock(block.ID(), "")
		}
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets, layout: layout, schema: schema, token: rendered.token, head: rendered.head}, nil
}

// renderWholeStrippedTree renders a stripped tree whole, counted on write with cause: the cause
// the splice declined for, or that the rendering holds no layout to splice into. A tree holding
// blocks the edit never read takes them from read first, one read of the rest of the document,
// counted with the same cause.
func renderWholeStrippedTree(write *liveWrite, schema pmdoc.SchemaContext, tree *pmdoc.SparseDocument, cause string, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (renderedTree, error) {
	done := write.wholeRenderAt("storableVersionTree", cause)
	defer done()
	whole, err := tree.Whole()
	if err != nil {
		if read == nil {
			return renderedTree{}, fmt.Errorf("%w: the version's ask strip renders whole (%s) a document holding blocks the edit never read, and reads no block", pmdoc.ErrStandIn, cause)
		}
		blocks, err := read(tree.Unread())
		if err != nil {
			return renderedTree{}, err
		}
		write.countWholeRead("storableVersionTree")
		if whole, err = tree.WithBlocks(blocks); err != nil {
			return renderedTree{}, err
		}
		tree = pmdoc.WholeDocument(whole)
	}
	write.countWholeRender()
	markdown, offsets, err := documentMarkdownForSchema(schema, whole)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets, schema: schema, tasks: schema.StoredTaskIDsFromText(markdown)}, nil
}
