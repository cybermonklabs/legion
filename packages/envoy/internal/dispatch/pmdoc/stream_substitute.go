package pmdoc

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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

type blockWalk struct {
	fragment *crdt.YXmlFragment
	runs     []BlockRun
	blocks   []*Node
	held     []*Node
	start    int

	enterElement  func(e elementView, pos int) error
	leaveElement  func(e elementView, pos, end int) error
	openTextNode  func(pos int, markup inlineMarkup) error
	liveText      func(attrs crdt.Attributes) error
	textChunk     func(chunk string) error
	closeTextNode func(pos, end int) error

	intoLeaves bool
	stop       bool
	live       *liveWalk
	inTopText  bool
	plan       substitution
}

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
	if w.openTextNode != nil || w.liveText != nil || len(w.runs) > 0 {
		w.live.openTextNode = func(pos int, attrs crdt.Attributes) error {
			if w.liveText != nil && w.live.inLeaf == 0 {
				if err := w.liveText(attrs); err != nil {
					return err
				}
			}
			if w.inTopText {
				if err := w.topTextRun(); err != nil {
					return err
				}
			}
			return w.openText(pos, markupOfYAttributes(attrs))
		}
	}
	if w.textChunk != nil {
		w.live.textChunk = w.chunk
	}
	if w.closeTextNode != nil {
		w.live.closeTextNode = w.closeText
	}
	if len(w.runs) == 0 {
		return w.live.fragment(w.fragment)
	}
	return w.substituted()
}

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
	if err != nil || w.stop {
		return err
	}
	inserted, err := w.plan.atEnd()
	if err != nil {
		return err
	}
	return w.insert(inserted)
}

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
		return nil
	}
}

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

func (w *blockWalk) substitute(block *Node) error {
	if block == nil {
		return fmt.Errorf("%w: the change holds no block where its runs name one", ErrSchema)
	}
	if block.unfilled() {
		return fmt.Errorf("%w: the change brings block %d, which this edit did not read", ErrStandIn, block.standInIndex())
	}
	end, err := w.node(block, w.live.pos)
	if err != nil {
		return err
	}
	w.live.pos = end
	return nil
}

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

func (w *blockWalk) textNode(node *Node, pos int) (int, error) {
	end := pos + text.Units16(node.Text)
	if err := w.openText(pos, nodeInlineMarkup(node)); err != nil {
		return 0, err
	}
	if w.stop {
		return end, nil
	}
	if node.Text != "" {
		if err := w.chunk(node.Text); err != nil {
			return 0, err
		}
		if w.stop {
			return end, nil
		}
	}
	if err := w.closeText(pos, end); err != nil {
		return 0, err
	}
	return end, nil
}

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

type substitution struct {
	runs   []BlockRun
	blocks []*Node
	run    int
	left   int
	next   int
}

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
