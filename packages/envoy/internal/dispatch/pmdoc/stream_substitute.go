package pmdoc

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The substituted document: each operation of an agent edit
// locates its targets over the document as the batch then stands - the blocks the operations
// before it touched as they left them, every other block streamed from the live document - and
// builds no document to do it. NewSubstitutedFinder answers over that document, and the walk here
// reaches its blocks: a block the change keeps is streamed from the live document by liveWalk, and
// a block it changes or inserts is walked from the node the change holds, reporting the same
// events at the positions the new document gives them.

// elementView is one element a pass reaches: an element of the live document, or a node of a block
// the change substitutes. A pass reads an element's name and its attributes and nothing else, so
// the two stand alike behind this view, which is two pointers a hook takes by value: reporting an
// element allocates nothing.
type elementView struct {
	live *crdt.YXmlElement
	node *Node
}

func (v elementView) name() string {
	if v.live != nil {
		return v.live.NodeName
	}
	if v.node == nil {
		return ""
	}
	return v.node.Type
}

// attribute is the value the element holds under key and whether it holds one: the live element's
// own value, or the attribute the node carries, which is the value a read of that element gives.
func (v elementView) attribute(key string) (any, bool) {
	if v.live != nil {
		return v.live.GetAttributeValue(key)
	}
	if v.node == nil {
		return nil, false
	}
	if value, held := v.node.Attrs.carried[key]; held {
		return value, true
	}
	if key == "checked" {
		checked := attrsOf[ListItemAttrs](v.node.Attrs.Core).Checked
		if value, held := checked.Get(); held {
			return value, true
		}
		return nil, checked.Present()
	}
	value, held := v.node.Attrs.Block[key]
	return value, held
}

// id reads a block identity without boxing a typed node's string.
func (v elementView) id() string {
	if v.live != nil {
		value, _ := v.live.GetAttributeValue(BlockIDAttr)
		id, _ := value.(string)
		return id
	}
	if v.node == nil {
		return ""
	}
	return v.node.ID()
}

// blockWalk walks the nodes of the document a change makes of a live one, in the order a read
// builds them, reporting each through the hooks it was given: liveWalk's events, with every
// element an elementView, so a pass reads a block the change substituted and a block streamed from
// the live document alike.
//
// With no runs it is liveWalk over the whole fragment, which is what a finder over the live
// document takes. With runs it walks the document the change makes: the runs cover the live
// document's top-level blocks in order, a kept run's blocks streamed from the live document, a
// changed or inserted run's taken from blocks, and a deleted run's left out. The positions it
// reports are the new document's, counted as the position walk counts them, and the only nodes it
// holds are the ones the change brought: no block of the live document is read.
//
// With no fragment it walks held, nodes its caller holds, from the position start, reporting the
// events a walk of the same blocks streamed from a live document reports: a whole tree a finder
// matches its quotes in is read by the same walk a live document is.
type blockWalk struct {
	fragment *crdt.YXmlFragment
	// runs and blocks are the change, as NewSubstitutedFinder takes it.
	runs   []BlockRun
	blocks []*Node
	held   []*Node
	start  int

	// enterElement and leaveElement bracket each element with its ProseMirror range, as liveWalk's
	// do. openTextNode, textChunk and closeTextNode bracket each text node, with the inline markup
	// its marks carry, which is what a pass reads of them; the node's text arrives in the chunks
	// its items hold, which a hook that needs the whole of it joins itself.
	enterElement  func(e elementView, pos int) error
	leaveElement  func(e elementView, pos, end int) error
	openTextNode  func(pos int, markup inlineMarkup) error
	textChunk     func(chunk string) error
	closeTextNode func(pos, end int) error

	// intoLeaves says the walk descends into the children of a leaf element, as liveWalk's does: a
	// leaf takes one position whatever it holds either way.
	intoLeaves bool
	// stop ends the walk where a hook needs no more of the document.
	stop bool

	// live is the walk over the live document's own blocks, whose position the substituted blocks
	// move on as the walk reaches them.
	live *liveWalk
	// inTopText says the walk is inside a top-level text, whose runs are top-level blocks of their
	// own.
	inTopText bool
	// plan reads the change run by run.
	plan substitution
}

// run walks the document and answers the first refusal a read, the change or a hook gave.
func (w *blockWalk) run() error {
	w.live = &liveWalk{intoLeaves: w.intoLeaves}
	if w.fragment == nil {
		w.live.pos = w.start
		return w.insert(w.held)
	}
	if w.enterElement != nil {
		w.live.enterElement = func(e *crdt.YXmlElement, pos int) error { return w.enter(elementView{live: e}, pos) }
	}
	if w.leaveElement != nil {
		w.live.leaveElement = func(e *crdt.YXmlElement, pos, end int) error { return w.leave(elementView{live: e}, pos, end) }
	}
	// A change takes the runs of a top-level text one by one, so its walk opens every text node
	// even where the pass reads none.
	if w.openTextNode != nil || len(w.runs) > 0 {
		w.live.openTextNode = func(pos int, attrs crdt.Attributes) error {
			if w.inTopText {
				if err := w.topTextRun(); err != nil {
					return err
				}
			}
			if w.openTextNode == nil {
				return nil
			}
			return w.openText(pos, markupOfYAttributes(attrs))
		}
	}
	if w.textChunk != nil {
		w.live.textChunk = func(chunk string) error { return w.chunk(chunk) }
	}
	if w.closeTextNode != nil {
		w.live.closeTextNode = func(pos, end int) error { return w.closeText(pos, end) }
	}
	if len(w.runs) == 0 {
		return w.live.fragment(w.fragment)
	}
	return w.substituted()
}

// substituted walks the live document's top-level children itself, taking each one as the change
// leaves it, and walks the blocks the change brought where they stand.
func (w *blockWalk) substituted() error {
	w.plan = substitution{runs: w.runs, blocks: w.blocks}
	w.live.prepare()
	var err error
	w.fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch c := child.(type) {
		case *crdt.YXmlElement:
			err = w.topElement(c)
		case *crdt.YXmlText:
			w.inTopText = true
			err = w.live.text(c)
			w.inTopText = false
		default:
			err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
		return err == nil && !w.stop
	})
	if err != nil {
		return err
	}
	if w.stop {
		return nil
	}
	inserted, err := w.plan.atEnd()
	if err != nil {
		return err
	}
	return w.insert(inserted)
}

// topElement walks one top-level element of the live document as the change leaves it: the blocks
// the change inserts before it, and then the element itself where the change keeps it, the block it
// changes into where it changes it, and nothing at all where it deletes it.
func (w *blockWalk) topElement(element *crdt.YXmlElement) error {
	inserted, edit, block, err := w.plan.atBlock()
	if err != nil {
		return err
	}
	if err := w.insert(inserted); err != nil {
		return err
	}
	if w.stop {
		return nil
	}
	switch edit {
	case BlockKept:
		return w.live.element(element)
	case BlockChanged:
		return w.substitute(block)
	default:
		// BlockDeleted: an old block the new document no longer holds, which the walk never
		// reaches and whose positions it never counts.
		return nil
	}
}

// topTextRun takes the change's edit of one run of a top-level text, which is a top-level block of
// its own. A change substitutes blocks, and a run of a text is no block to stand a node in the
// place of, so anything but keeping it is refused, as a streamed token refuses a touched index
// inside a top-level text (streamDocument).
func (w *blockWalk) topTextRun() error {
	inserted, edit, _, err := w.plan.atBlock()
	if err != nil {
		return err
	}
	if len(inserted) > 0 || edit != BlockKept {
		return fmt.Errorf("%w: a top-level text run is no block a change can substitute", ErrSchema)
	}
	return nil
}

// insert walks the blocks the change inserts, in order, at the position the walk has reached.
func (w *blockWalk) insert(blocks []*Node) error {
	for _, block := range blocks {
		if err := w.substitute(block); err != nil {
			return err
		}
		if w.stop {
			return nil
		}
	}
	return nil
}

// substitute walks one block the change holds as a node, from the position the walk has reached,
// and leaves the walk past it.
func (w *blockWalk) substitute(block *Node) error {
	if block == nil {
		return fmt.Errorf("%w: the change holds no block where its runs name one", ErrSchema)
	}
	if block.Unfilled() {
		// A stand-in holds none of its block's content, so the walk cannot count its block's
		// positions or read its text: the change brings a block the edit did not read.
		index, _ := block.LiveIndex()
		return fmt.Errorf("%w: the change brings block %d, which this edit did not read", ErrStandIn, index)
	}
	end, err := w.node(block, w.live.pos)
	if err != nil {
		return err
	}
	w.live.pos = end
	return nil
}

// node walks one node of a block the change holds, reporting the events a block streamed from the
// live document reports, and answers the position after it.
func (w *blockWalk) node(node *Node, pos int) (int, error) {
	if node == nil {
		return 0, fmt.Errorf("%w: a substituted block holds no node where it holds a child", ErrSchema)
	}
	if node.Type == "text" {
		return w.textNode(node, pos)
	}
	if err := w.enter(elementView{node: node}, pos); err != nil {
		return 0, err
	}
	if w.stop {
		return pos, nil
	}
	leaf := isLeafNodeType(node.Type)
	// A leaf's children take no position of their own, as liveWalk walks them: the leaf takes one
	// position whatever it holds.
	inner := pos
	if !leaf {
		inner++
	}
	if !leaf || w.intoLeaves {
		for _, child := range node.Children {
			next, err := w.node(child, inner)
			if err != nil {
				return 0, err
			}
			if w.stop {
				return next, nil
			}
			inner = next
		}
	}
	end := inner + 1
	if leaf {
		end = pos + 1
	}
	if err := w.leave(elementView{node: node}, pos, end); err != nil {
		return 0, err
	}
	return end, nil
}

// textNode reports one text node of a block the change holds, as liveWalk reports a run of a live
// text, and answers the position after it.
func (w *blockWalk) textNode(node *Node, pos int) (int, error) {
	end := pos + text.Units16(node.Text)
	if w.openTextNode != nil {
		if err := w.openText(pos, nodeInlineMarkup(node)); err != nil {
			return 0, err
		}
		if w.stop {
			return end, nil
		}
	}
	if node.Text != "" && w.textChunk != nil {
		if err := w.chunk(node.Text); err != nil {
			return 0, err
		}
		if w.stop {
			return end, nil
		}
	}
	if w.closeTextNode != nil {
		if err := w.closeText(pos, end); err != nil {
			return 0, err
		}
	}
	return end, nil
}

// The hooks below report one event each and leave the live walk stopped where the hook stopped the
// walk, so a pass that needs no more of the document ends it wherever it stands.

func (w *blockWalk) enter(e elementView, pos int) error {
	if w.enterElement == nil {
		return nil
	}
	if err := w.enterElement(e, pos); err != nil {
		return err
	}
	w.stopped()
	return nil
}

func (w *blockWalk) leave(e elementView, pos, end int) error {
	if w.leaveElement == nil {
		return nil
	}
	if err := w.leaveElement(e, pos, end); err != nil {
		return err
	}
	w.stopped()
	return nil
}

func (w *blockWalk) openText(pos int, markup inlineMarkup) error {
	if w.openTextNode == nil {
		return nil
	}
	if err := w.openTextNode(pos, markup); err != nil {
		return err
	}
	w.stopped()
	return nil
}

func (w *blockWalk) chunk(chunk string) error {
	if w.textChunk == nil {
		return nil
	}
	if err := w.textChunk(chunk); err != nil {
		return err
	}
	w.stopped()
	return nil
}

func (w *blockWalk) closeText(pos, end int) error {
	if w.closeTextNode == nil {
		return nil
	}
	if err := w.closeTextNode(pos, end); err != nil {
		return err
	}
	w.stopped()
	return nil
}

func (w *blockWalk) stopped() {
	if w.stop {
		w.live.stop = true
	}
}

// substitution reads a change block by block as a walk reaches the live document's top-level
// blocks: runs covers those blocks in order (BlockRun) and blocks holds, in order, the new block of
// every changed and inserted run.
type substitution struct {
	runs   []BlockRun
	blocks []*Node
	// run is the run the next old block falls in, left how many old blocks of it the change has
	// not taken yet, and next the first block of blocks no run has taken.
	run  int
	left int
	next int
}

// atBlock is the change at the next old block of the document: the blocks it inserts before that
// block, what it does to the block itself, and the block that stands in its place where it changes
// it.
func (s *substitution) atBlock() (inserted []*Node, edit BlockEdit, block *Node, err error) {
	if inserted, err = s.inserted(); err != nil {
		return nil, 0, nil, err
	}
	if s.left == 0 {
		return nil, 0, nil, fmt.Errorf("%w: the change's runs cover fewer blocks than the document holds", ErrSchema)
	}
	edit = s.runs[s.run].Edit
	s.left--
	if s.left == 0 {
		s.run++
	}
	if edit != BlockChanged {
		return inserted, edit, nil, nil
	}
	if s.next >= len(s.blocks) {
		return nil, 0, nil, fmt.Errorf("%w: the change's runs take more blocks than the %d it holds", ErrSchema, len(s.blocks))
	}
	block = s.blocks[s.next]
	s.next++
	return inserted, edit, block, nil
}

// atEnd is the blocks the change inserts after the document's last block, with the refusal a change
// that does not cover the document's blocks exactly once gives.
func (s *substitution) atEnd() ([]*Node, error) {
	inserted, err := s.inserted()
	if err != nil {
		return nil, err
	}
	if s.left > 0 || s.run < len(s.runs) {
		return nil, fmt.Errorf("%w: the change's runs cover more blocks than the document holds", ErrSchema)
	}
	if s.next != len(s.blocks) {
		return nil, fmt.Errorf("%w: the change holds %d blocks, its runs take %d", ErrSchema, len(s.blocks), s.next)
	}
	return inserted, nil
}

// inserted is the blocks the change inserts before the next old block, taken from blocks in order:
// a window of that slice, which costs nothing to take.
func (s *substitution) inserted() ([]*Node, error) {
	start := s.next
	for s.left == 0 && s.run < len(s.runs) {
		run := s.runs[s.run]
		if run.Blocks <= 0 {
			return nil, fmt.Errorf("%w: a change run of %d blocks", ErrSchema, run.Blocks)
		}
		switch run.Edit {
		case BlockInserted:
			if s.next+run.Blocks > len(s.blocks) {
				return nil, fmt.Errorf("%w: the change's runs take more blocks than the %d it holds", ErrSchema, len(s.blocks))
			}
			s.next += run.Blocks
			s.run++
		case BlockKept, BlockChanged, BlockDeleted:
			s.left = run.Blocks
		default:
			return nil, fmt.Errorf("%w: unknown block edit %d", ErrSchema, run.Edit)
		}
	}
	return s.blocks[start:s.next], nil
}

// substitutedTree is doc, a document read whole, with the change runs and blocks describe applied
// to its top-level blocks: the document a substituted finder answers over, which is the document
// its answers that read the whole tree read. Every block it keeps is doc's own, shared by pointer.
func substitutedTree(doc *Node, runs []BlockRun, blocks []*Node) (*Node, error) {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Text: doc.Text, Marks: doc.Marks}
	out.Children = make([]*Node, 0, len(doc.Children)+len(blocks))
	plan := substitution{runs: runs, blocks: blocks}
	for _, block := range doc.Children {
		inserted, edit, changed, err := plan.atBlock()
		if err != nil {
			return nil, err
		}
		out.Children = append(out.Children, inserted...)
		switch edit {
		case BlockKept:
			out.Children = append(out.Children, block)
		case BlockChanged:
			out.Children = append(out.Children, changed)
		}
	}
	inserted, err := plan.atEnd()
	if err != nil {
		return nil, err
	}
	out.Children = append(out.Children, inserted...)
	return out, nil
}
