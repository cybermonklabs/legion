package pmdoc

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Update writes want into frag with the same element and rich-text layout that
// y-prosemirror's updateYFragment produces. Unchanged Yjs types are retained. It validates want
// first, and judges it against what frag holds already (refuseUncreatable): it refuses an element
// this build may not create yet that frag does not hold, and a `minutes` value set or changed to
// one this build may not write (refuseSetMinutes).
func Update(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error {
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := want.Validate(); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, heldInFragment(frag))
}

// UpdateHolding is Update for a write whose content the document holds already as held, not as
// frag does: a rebuild seeds an empty fragment with its latest saved version's own tree, and an
// element or a `minutes` value that version holds is not written by the seed, so refuseUncreatable
// judges want against held: it keeps what held holds, and refuses what want adds or changes as
// it refuses any write's.
func UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error {
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := want.Validate(); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, func() *Node { return held })
}

// UpdateDocument is UpdateHolding of want, a tree its holder has already validated, without
// validating it again: it writes want into frag, judged against held, the document the write
// starts from (refuseUncreatable). The zero ValidDocument is Update's error for a nil document.
func UpdateDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want ValidDocument, held *Node) error {
	if err := updateShape(txn, frag, want.doc); err != nil {
		return err
	}
	return writeDocument(txn, frag, want.doc, func() *Node { return held })
}

// UpdateDocumentBlocks is UpdateDocument of want, a tree its holder has already validated, that
// writes only the top-level children runs says the change touched: each changed block is
// written into the element frag holds in its place, each inserted block is created there and
// each deleted one is removed, so a write costs the blocks it changed and not the document's.
// It reads the fragment's children through the child iterator, which builds no slice of them,
// and compares none of the blocks runs keeps: the caller guarantees that each of them is what
// want holds in its place, as it guarantees it to Layout.Splice.
//
// runs is the change from the document frag holds to want, in document order (BlockRun). A
// change the runs do not describe - runs of another document's blocks, or a want holding other
// blocks than they count - is refused, rather than written as a document no caller asked for.
// It refuses an element this build may not create yet, over the blocks it writes, as Update
// does, and judges a `minutes` value by its block's place in the whole document it stores
// (heldMinutes): where a written block holds such an element or such a value, it reads the held
// document once (heldInFragment), and otherwise reads no block it does not write.
func UpdateDocumentBlocks(txn *crdt.Transaction, frag *crdt.YXmlFragment, want ValidDocument, runs []BlockRun) error {
	if err := updateShape(txn, frag, want.doc); err != nil {
		return err
	}
	children := want.doc.Children
	held := 0
	frag.EachChild(func(int, crdt.XMLNode) bool {
		held++
		return true
	})
	blocks, ok := newBlocks(runs, held)
	if !ok || blocks != len(children) {
		return fmt.Errorf("%w: the change describes %d blocks of %d, and the document holds %d", ErrSchema, blocks, held, len(children))
	}
	written := writtenBlocks(children, runs)
	// A block the change writes holds the content it writes: a stand-in holds none, so writing one
	// would empty the block it stands for.
	if err := standInAmong(written, "a block write"); err != nil {
		return err
	}
	// A `minutes` value is paired by its block's place in the whole document the write stores
	// (heldMinutes), which is held's blocks where the runs keep them and want's elsewhere.
	document := heldInFragment(frag)
	if err := refuseUncreatableIn(written, document, func() []*Node { return blocksAfter(document(), children, runs) }, nil); err != nil {
		return err
	}
	elements := changedElements(frag, runs)
	var buffers writeBuffers
	at, next, old := 0, 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			at, next, old = at+run.Blocks, next+run.Blocks, old+run.Blocks
		case BlockDeleted:
			frag.Delete(txn, at, run.Blocks)
			old += run.Blocks
		case BlockChanged:
			for range run.Blocks {
				if err := writeBlock(txn, frag, at, elements[old], children[next], &buffers); err != nil {
					return err
				}
				at, next, old = at+1, next+1, old+1
			}
		case BlockInserted:
			if err := insertPChildren(txn, frag, at, appendPNodeContent(nil, children[next:next+run.Blocks]), &buffers); err != nil {
				return err
			}
			at, next = at+run.Blocks, next+run.Blocks
		}
	}
	return nil
}

// blocksAfter is the top-level blocks of the document a block write stores (UpdateDocumentBlocks):
// the blocks of held, the document the write starts from, where runs keep them, the blocks of
// children, the written document's, where runs change or insert them, and none where runs delete
// them. A held document holding fewer blocks than runs keep gives the blocks it holds, so a block
// past its end is paired with none (heldMinutes).
func blocksAfter(held *Node, children []*Node, runs []BlockRun) []*Node {
	var kept []*Node
	if held != nil {
		kept = held.Children
	}
	blocks := make([]*Node, 0, len(children))
	old, next := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			blocks = append(blocks, kept[min(old, len(kept)):min(old+run.Blocks, len(kept))]...)
			old, next = old+run.Blocks, next+run.Blocks
		case BlockDeleted:
			old += run.Blocks
		case BlockChanged:
			blocks = append(blocks, children[next:next+run.Blocks]...)
			old, next = old+run.Blocks, next+run.Blocks
		case BlockInserted:
			blocks = append(blocks, children[next:next+run.Blocks]...)
			next += run.Blocks
		}
	}
	return blocks
}

// writtenBlocks is the blocks of children, want's, that runs changed or inserted: the blocks a
// block write writes, and so the ones it is refused for where they hold an element this build
// cannot create (refuseUncreatable). A block it keeps is in the document already.
func writtenBlocks(children []*Node, runs []BlockRun) []*Node {
	var written []*Node
	next := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockDeleted:
		case BlockKept:
			next += run.Blocks
		default:
			written = append(written, children[next:next+run.Blocks]...)
			next += run.Blocks
		}
	}
	return written
}

// changedElements is the child frag holds at each old index runs changes, read in one pass of
// the child iterator, which walks the fragment's items once and builds nothing for the children
// the change keeps. A child of another kind is left out, and the write replaces it.
func changedElements(frag *crdt.YXmlFragment, runs []BlockRun) map[int]*crdt.YXmlElement {
	changing := map[int]bool{}
	old := 0
	for _, run := range runs {
		if run.Edit == BlockChanged {
			for index := old; index < old+run.Blocks; index++ {
				changing[index] = true
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	if len(changing) == 0 {
		return nil
	}
	elements := make(map[int]*crdt.YXmlElement, len(changing))
	frag.EachChild(func(index int, child crdt.XMLNode) bool {
		if changing[index] {
			if element, ok := child.(*crdt.YXmlElement); ok {
				elements[index] = element
			}
		}
		return true
	})
	return elements
}

// writeBlock writes want, a block the change changed, where the element frag holds at index
// stands: into that element where it is one of the block's kind, as updateChildren writes a
// child that matches, and in its place otherwise, deleted and written again, as updateChildren
// writes one that does not.
func writeBlock(txn *crdt.Transaction, frag *crdt.YXmlFragment, index int, element *crdt.YXmlElement, want *Node, buffers *writeBuffers) error {
	if element != nil && element.NodeName == want.Type {
		return updateElement(txn, element, want, buffers)
	}
	frag.Delete(txn, index, 1)
	return insertPChildren(txn, frag, index, appendPNodeContent(nil, []*Node{want}), buffers)
}

func updateShape(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error {
	if txn == nil || frag == nil || want == nil {
		return fmt.Errorf("%w: Update requires transaction, fragment, and document", ErrSchema)
	}
	if want.Type != "doc" {
		return fmt.Errorf("%w: Update wants a doc, got %q", ErrSchema, want.Type)
	}
	return nil
}

// writeDocument refuses a write that makes an element this build may not create yet, or sets or
// changes a `minutes` value to one this build may not write, judged against held, the document the
// write starts from (refuseUncreatable), and then writes want's children into frag. It is what
// every writer here does once the tree it writes is validated.
func writeDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node, held func() *Node) error {
	// A whole-document write writes every block, and a sparse document holds blocks whose content
	// no edit read: writing one would empty them. A write of the blocks an edit changed is
	// UpdateDocumentBlocks'.
	if err := wholeDocumentStandIn(want, "a whole-document write"); err != nil {
		return err
	}
	if err := refuseUncreatable(want.Children, held); err != nil {
		return err
	}
	var buffers writeBuffers
	return updateChildren(txn, frag, want.Children, &buffers)
}

// heldInFragment is the document frag holds, read inside the write's transaction: what a write
// into frag starts from. refuseUncreatable calls it only where the write makes an element this
// build may not create yet, or holds a `minutes` value of an attribute this build creates outside
// the bound, and the document is read once at most (sync.OnceValue), so the read costs
// nothing on every other write.
func heldInFragment(frag *crdt.YXmlFragment) func() *Node {
	return sync.OnceValue(func() *Node {
		held, _ := readDocument(frag, readTextInTransaction, false)
		return held
	})
}

// writeBuffers holds the attribute entries a write reads for each element it writes. A write
// consumes an element's entries before it writes the element's children, so one buffer serves the
// whole write.
type writeBuffers struct {
	attrs []attrEntry
}

func (b *writeBuffers) attributes(node *Node) []attrEntry {
	b.attrs = node.Attrs.appendEntries(b.attrs[:0], node.Type, true)
	slices.SortFunc(b.attrs, compareAttrEntries)
	return b.attrs
}

type normalizedChild struct {
	element *Node
	text    []*Node
}

// appendPNodeContent appends nodes to out as updateChildren reads them: each element alone, and
// each run of text nodes as one child.
func appendPNodeContent(out []normalizedChild, nodes []*Node) []normalizedChild {
	out = slices.Grow(out, len(nodes))
	for index := 0; index < len(nodes); {
		node := nodes[index]
		if node.Type != "text" {
			out = append(out, normalizedChild{element: node})
			index++
			continue
		}

		start := index
		for index < len(nodes) && nodes[index].Type == "text" {
			index++
		}
		out = append(out, normalizedChild{text: nodes[start:index]})
	}
	return out
}

func (child normalizedChild) isText() bool {
	return len(child.text) > 0
}

func updateChildren(txn *crdt.Transaction, frag *crdt.YXmlFragment, want []*Node, buffers *writeBuffers) error {
	var childBuffer [8]normalizedChild
	pchildren := appendPNodeContent(childBuffer[:0], want)
	ychildren := frag.Children()
	updateWork.Add(uint64(len(ychildren)))
	left, right := 0, 0
	limit := len(ychildren)
	if len(pchildren) < limit {
		limit = len(pchildren)
	}

	for left < limit && equalYChildPChild(ychildren[left], pchildren[left]) {
		left++
	}
	for right+left < limit && equalYChildPChild(ychildren[len(ychildren)-right-1], pchildren[len(pchildren)-right-1]) {
		right++
	}

	for len(ychildren)-left-right > 0 && len(pchildren)-left-right > 0 {
		leftY := ychildren[left]
		leftP := pchildren[left]
		rightY := ychildren[len(ychildren)-right-1]
		rightP := pchildren[len(pchildren)-right-1]

		if ytext, ok := leftY.(*crdt.YXmlText); ok && leftP.isText() {
			if err := updateYText(txn, ytext, leftP.text); err != nil {
				return err
			}
			left++
			continue
		}

		leftElement, leftMatches := leftY.(*crdt.YXmlElement)
		leftMatches = leftMatches && sameKind(leftY, leftP)
		rightElement, rightMatches := rightY.(*crdt.YXmlElement)
		rightMatches = rightMatches && sameKind(rightY, rightP)

		if leftMatches && rightMatches {
			leftFactor := computeChildEqualityFactor(leftElement, leftP.element)
			rightFactor := computeChildEqualityFactor(rightElement, rightP.element)
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}

		switch {
		case leftMatches:
			if err := updateElement(txn, leftElement, leftP.element, buffers); err != nil {
				return err
			}
			left++
		case rightMatches:
			if err := updateElement(txn, rightElement, rightP.element, buffers); err != nil {
				return err
			}
			right++
		default:
			// Neither end matches, so the left child is replaced, and so is every child after it
			// that could not match either: the right end, which decided nothing here, is the same
			// for each. The run is deleted and its replacements inserted in one call each, which
			// writes what replacing them one at a time wrote - each replacement lands before the
			// run's first deleted child. ygo's Delete and Insert find the child at the index they
			// are given from the fragment's nearest search marker (crdt/yxml.go leftChildAt and
			// deleteChildRange, in the pinned fork), which the calls for the run before this one
			// left there, so each run costs its distance from that run: a document whose replaced
			// children stand apart, every other block changing type, costs work in proportion to
			// its blocks.
			run := 1
			for left+run < len(ychildren)-right && left+run < len(pchildren)-right && !sameKind(ychildren[left+run], pchildren[left+run]) {
				run++
			}
			frag.Delete(txn, left, run)
			updateWork.Add(uint64(run))
			if err := insertPChildren(txn, frag, left, pchildren[left:left+run], buffers); err != nil {
				return err
			}
			left += run
		}
	}

	deleteCount := len(ychildren) - left - right
	if len(ychildren) == 1 && len(pchildren) == 0 {
		if text, ok := ychildren[0].(*crdt.YXmlText); ok {
			length := text.Len()
			updateWork.Add(uint64(length))
			text.Delete(txn, 0, length)
			return nil
		}
	}
	if deleteCount > 0 {
		frag.Delete(txn, left, deleteCount)
		updateWork.Add(uint64(deleteCount))
	}
	return insertPChildren(txn, frag, left, pchildren[left:len(pchildren)-right], buffers)
}

// sameKind reports whether updateChildren can keep ychild for pchild: a text for a text, or an
// element of the node's type.
func sameKind(ychild any, pchild normalizedChild) bool {
	switch y := ychild.(type) {
	case *crdt.YXmlText:
		return pchild.isText()
	case *crdt.YXmlElement:
		return !pchild.isText() && y.NodeName == pchild.element.Type
	default:
		return false
	}
}

func updateElement(txn *crdt.Transaction, element *crdt.YXmlElement, want *Node, buffers *writeBuffers) error {
	if element.NodeName != want.Type {
		return fmt.Errorf("%w: Yjs element %q does not match %q", ErrSchema, element.NodeName, want.Type)
	}
	current := element.GetAttributeValues()
	for _, attr := range buffers.attributes(want) {
		value, exists := current[attr.name]
		delete(current, attr.name)
		if attr.value == nil {
			if exists {
				element.DeleteAttribute(txn, attr.name)
			}
		} else if !sameYjsAttribute(attr.value, value) {
			element.SetAttributeValue(txn, attr.name, yjsAttributeValue(attr))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(current)) {
		element.DeleteAttribute(txn, key)
	}
	return updateChildren(txn, &element.YXmlFragment, want.Children, buffers)
}

func sameYjsAttribute(value, current any) bool {
	if widths, ok := value.([]float64); ok {
		switch items := current.(type) {
		case []any:
			return slices.EqualFunc(widths, items, func(a float64, b any) bool {
				n, ok := coreNumber(b)
				return ok && sameAttrNumber(a, n)
			})
		case []float64:
			return slices.EqualFunc(widths, items, sameAttrNumber)
		}
		return false
	}
	return sameCarriedValue(value, current)
}

// emptyChildren is an empty slice of ygo's unexported node type, which insertPChildren's batch must
// be to pass to YXmlFragment.Insert. It comes from Children of a detached element, which returns
// its buffered children, none, without walking any document; Children of the fragment being
// written would walk every item it holds. The element is never inserted anywhere, so its type name
// is never read. It is built once, so a batch allocates only its own nodes, and a single child
// none.
var emptyChildren = crdt.NewYXmlElement("paragraph").Children()

// insertPChildren creates the Yjs type of each of children and inserts them into frag at index in
// one call. createTypeFromElementNode passes it an element no document holds yet, and such an
// element copies the children it buffers on every insert, so an insert per child would copy them
// again for each child. One call finds index once, and writes what one insert per child at
// consecutive indexes would write: each child's origin is the child before it, and its right origin
// the child that stood at index. It is how y-prosemirror writes a fragment's new children
// (updateYFragment's tail insert, and createTypeFromElementNode's). The pinned fork's leftChildAt
// finds index from the fragment's nearest search marker (crdt/yxml.go findXMLChildMarker), so a
// call costs its distance from that marker as well as its children. A single child is inserted
// alone, without a batch.
func insertPChildren(txn *crdt.Transaction, frag *crdt.YXmlFragment, index int, children []normalizedChild, buffers *writeBuffers) error {
	if len(children) == 0 {
		return nil
	}
	single := len(children) == 1
	nodes := emptyChildren
	if !single {
		nodes = slices.Grow(slices.Clip(nodes), len(children))
	}
	updateWork.Add(uint64(len(children)))
	for _, child := range children {
		if child.isText() {
			text, err := createTypeFromTextNodes(txn, child.text)
			if err != nil {
				return err
			}
			if single {
				frag.InsertText(txn, index, text)
			} else {
				nodes = append(nodes, text)
			}
			continue
		}
		element, err := createTypeFromElementNode(txn, child.element, buffers)
		if err != nil {
			return err
		}
		if single {
			frag.InsertElement(txn, index, element)
		} else {
			nodes = append(nodes, element)
		}
	}
	if !single {
		frag.Insert(txn, index, nodes...)
	}
	return nil
}

func createTypeFromTextNodes(txn *crdt.Transaction, nodes []*Node) (*crdt.YXmlText, error) {
	text := crdt.NewYXmlText()
	delta := make([]crdt.Delta, 0, len(nodes))
	for _, node := range nodes {
		if node.Type != "text" {
			return nil, fmt.Errorf("%w: Yjs text contains %q", ErrSchema, node.Type)
		}
		delta = append(delta, crdt.Delta{
			Op:         crdt.DeltaOpInsert,
			Insert:     node.Text,
			Attributes: marksToAttributes(node.Marks),
		})
	}
	text.ApplyDelta(txn, delta)
	return text, nil
}

func createTypeFromElementNode(txn *crdt.Transaction, node *Node, buffers *writeBuffers) (*crdt.YXmlElement, error) {
	if node.Type == "text" {
		return nil, fmt.Errorf("%w: text is not an element", ErrSchema)
	}
	element := crdt.NewYXmlElement(node.Type)
	for _, attr := range buffers.attributes(node) {
		if attr.value != nil && attr.name != "ychange" {
			element.SetAttributeValue(txn, attr.name, yjsAttributeValue(attr))
		}
	}
	var childBuffer [8]normalizedChild
	if err := insertPChildren(txn, &element.YXmlFragment, 0, appendPNodeContent(childBuffer[:0], node.Children), buffers); err != nil {
		return nil, err
	}
	return element, nil
}

func equalYChildPChild(ychild any, pchild normalizedChild) bool {
	switch y := ychild.(type) {
	case *crdt.YXmlText:
		return pchild.isText() && equalYTextPText(y, pchild.text)
	case *crdt.YXmlElement:
		return !pchild.isText() && equalYElementPNode(y, pchild.element)
	default:
		return false
	}
}

// equalYElementPNode reports whether element already holds what node says, attributes and whole
// subtree. It is the predicate that decides what every write rewrites, so it runs over every block
// a write leaves alone: it groups node's children into the runs appendPNodeContent would make
// as it walks them, rather than building that slice at each level of the tree. It compares
// raw attributes without building a temporary tree's typed fields or carried maps.
func equalYElementPNode(element *crdt.YXmlElement, node *Node) bool {
	if element.NodeName != node.Type || !equalYElementAttrs(element.GetAttributeValues(), node) {
		return false
	}
	ychildren := element.Children()
	updateWork.Add(uint64(len(ychildren)))
	child := 0
	for index := 0; index < len(node.Children); child++ {
		if child >= len(ychildren) {
			return false
		}
		if node.Children[index].Type != "text" {
			inner, ok := ychildren[child].(*crdt.YXmlElement)
			if !ok || !equalYElementPNode(inner, node.Children[index]) {
				return false
			}
			index++
			continue
		}
		run := index
		for run < len(node.Children) && node.Children[run].Type == "text" {
			run++
		}
		text, ok := ychildren[child].(*crdt.YXmlText)
		if !ok || !equalYTextPText(text, node.Children[index:run]) {
			return false
		}
		index = run
	}
	return child == len(ychildren)
}

func equalYElementAttrs(raw map[string]any, node *Node) bool {
	a := node.Attrs
	wantID, wantIDHeld := a.BlockID.Get()
	rawIDValue := raw[BlockIDAttr]
	rawID, idHeld := rawIDValue.(string)
	if wantIDHeld != idHeld || wantID != rawID {
		return false
	}
	skipID := idHeld || rawIDValue == nil
	if typ, typed := typedBlock(node.Type); typed {
		if skipID {
			rawIDValue = nil
		}
		if !sameCarriedValue(rawIDValue, a.carried[BlockIDAttr]) {
			return false
		}
		for name, value := range raw {
			if name == BlockIDAttr {
				continue
			}
			if !equalYBlockValue(typ.Attributes.Get(name), value, a.Block[name]) {
				return false
			}
		}
		for name, value := range a.Block {
			if value != nil && raw[name] == nil {
				return false
			}
		}
		for name := range a.carried {
			if name != BlockIDAttr {
				return false
			}
		}
		return true
	}
	if c, ok := nodeAttrCodecs[node.Type]; ok {
		return c.matches(raw, a.Core, a.carried, true, skipID)
	}
	return matchCarried(raw, a.carried, nil, skipID, 0)
}

func equalYBlockValue(decl BlockAttributeSchema, raw, want any) bool {
	if decl.Kind == BlockAttributeStringList || decl.Kind == BlockAttributeBlockList {
		if list, ok := raw.([]any); ok {
			strings, held := want.([]string)
			equal := held && len(strings) == len(list)
			for i, value := range list {
				item, ok := value.(string)
				if !ok {
					// A malformed list stays in its original form.
					return sameBlockValue(raw, want)
				}
				equal = equal && strings[i] == item
			}
			return equal
		}
	}
	return sameBlockValue(raw, want)
}

// equalYTextPText reports whether the delta text would hand back is nodes: it is
// yTextDeltaInTransaction's loop with the same merge rule, comparing each run against the node it
// must equal as the run grows, so it builds no delta and joins no run's text. A run that ends
// short of its node's text, a run with no node left to match, an embed and any other content are
// each a difference, as the delta's own comparison makes them.
func equalYTextPText(text *crdt.YXmlText, nodes []*Node) bool {
	current := make(crdt.Attributes)
	var runAttrs crdt.Attributes
	run := -1
	matched := 0
	runOpen, attrsDirty := false, false
	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			if runOpen && attrsDirty && !sameYTextRunAttrs(runAttrs, current) {
				if matched != len(nodes[run].Text) {
					return false
				}
				runOpen = false
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if !runOpen {
				run++
				if run >= len(nodes) || !equalYMarks(current, nodes[run].Marks) {
					return false
				}
				runAttrs = cloneYAttributes(current)
				matched = 0
				runOpen = true
			}
			want := nodes[run].Text
			if matched+len(content.Str) > len(want) || want[matched:matched+len(content.Str)] != content.Str {
				return false
			}
			matched += len(content.Str)
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(current, content.Key)
			} else {
				current[content.Key] = content.Val
			}
			attrsDirty = true
		default:
			return false
		}
	}
	if run < 0 {
		return len(nodes) == 0
	}
	return run == len(nodes)-1 && matched == len(nodes[run].Text)
}

func equalYMarks(attributes crdt.Attributes, marks []Mark) bool {
	if len(attributes) != len(marks) {
		return false
	}
	for name, value := range attributes {
		markName := yattrToMarkName(name)
		raw, ok := rawMarkAttrs(value)
		if !ok {
			return false
		}
		found := false
		for _, mark := range marks {
			if mark.Type == markName && equalYMarkAttrs(raw, mark) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func equalYMarkAttrs(raw map[string]any, mark Mark) bool {
	if c, ok := markAttrCodecs[mark.Type]; ok {
		return c.matches(raw, mark.Attrs.Core, mark.Attrs.carried, false, false)
	}
	return sameAttrMap(carriedAttrs(raw), mark.Attrs.carried, nil, sameCarriedValue)
}

func computeChildEqualityFactor(element *crdt.YXmlElement, node *Node) int {
	children := element.Children()
	updateWork.Add(uint64(len(children)))
	var childBuffer [8]normalizedChild
	normalized := appendPNodeContent(childBuffer[:0], node.Children)
	limit := len(children)
	if len(normalized) < limit {
		limit = len(normalized)
	}
	left, right := 0, 0
	for left < limit && equalYChildPChild(children[left], normalized[left]) {
		left++
	}
	for left+right < limit && equalYChildPChild(children[len(children)-right-1], normalized[len(normalized)-right-1]) {
		right++
	}
	return left + right
}

// updateYText writes want's text and marks into ytext: the characters by one diff of what the Y
// text holds against what want says, and the marks of every run that differs by one delta of
// retains, as y-prosemirror's own updateYText writes them.
//
// The write reads the delta twice, once before the text edit for the characters it holds and once
// after for the marks, and walks the second reading once across the runs (textRunMarks). Building
// the two texts by += copied each of them once per operation, reading the delta once per run
// walked it from its first operation every time, and a format per run resolved its position in
// the Y text from an index every time: a write of 20,000 one-character runs, each wanting a mark
// the text does not hold, cost 72 seconds of that (A7).
func updateYText(txn *crdt.Transaction, ytext *crdt.YXmlText, want []*Node) error {
	operations, err := yTextDeltaInTransaction(ytext)
	if err != nil {
		return err
	}
	var current strings.Builder
	for _, operation := range operations {
		value, ok := operation.Insert.(string)
		if !ok {
			return fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, operation.Insert)
		}
		current.WriteString(value)
	}

	size := 0
	for _, node := range want {
		if node.Type != "text" {
			return fmt.Errorf("%w: Yjs text wants %q", ErrSchema, node.Type)
		}
		size += len(node.Text)
	}
	var desired strings.Builder
	desired.Grow(size)
	for _, node := range want {
		desired.WriteString(node.Text)
	}
	index, remove, insert := simpleDiff(current.String(), desired.String())
	if remove > 0 {
		ytext.Delete(txn, index, remove)
		updateWork.Add(uint64(remove))
	}
	if insert != "" {
		ytext.Insert(txn, index, insert, nil)
		updateWork.Add(uint64(len(insert)))
	}

	actual, err := yTextDeltaInTransaction(ytext)
	if err != nil {
		return err
	}
	walk, err := newTextRunMarks(actual)
	if err != nil {
		return err
	}
	// The runs needing no format are retained together, each run needing one with the attributes
	// a format of that run alone would have carried, so the delta says what the formats said.
	var format []crdt.Delta
	retain, offset := 0, 0
	for _, node := range want {
		length := text.Units16(node.Text)
		attributes, matches, err := walk.run(offset, length, node.Marks)
		if err != nil {
			return err
		}
		if matches || length == 0 {
			retain += length
		} else {
			if retain > 0 {
				format = append(format, crdt.Delta{Op: crdt.DeltaOpRetain, Retain: retain})
				retain = 0
			}
			format = append(format, crdt.Delta{
				Op:         crdt.DeltaOpRetain,
				Retain:     length,
				Attributes: formatAttributes(attributes, node.Marks),
			})
		}
		offset += length
	}
	if len(format) > 0 {
		ytext.ApplyDelta(txn, format)
	}
	return nil
}

// textRunMarks is one walk over a Y text's delta, across the runs a write wants in the order it
// writes them. For each run it answers the attributes to clear over the run, whether the marks
// the text already holds over it are the run's own, and the "Yjs text is shorter than target"
// error where the delta ends before the run does - but it reads each operation once over all the
// runs rather than, as the walk it replaced did, once per run from the delta's first operation.
//
// The runs are written in ascending order and each one begins where the one before ended, so an
// operation ending inside one run's span is reached by no later run: the walk stops on the first
// operation reaching past the run just read, which is the first operation the next run can touch.
type textRunMarks struct {
	operations []crdt.Delta
	index      int // the operation the walk stands on
	offset     int // the UTF-16 position at which that operation begins
	end        int // the UTF-16 position at which it ends, counted once as the walk reaches it
}

func newTextRunMarks(operations []crdt.Delta) (*textRunMarks, error) {
	walk := &textRunMarks{operations: operations}
	return walk, walk.measure()
}

func (w *textRunMarks) measure() error {
	if w.index >= len(w.operations) {
		w.end = w.offset
		return nil
	}
	value, ok := w.operations[w.index].Insert.(string)
	if !ok {
		return fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, w.operations[w.index].Insert)
	}
	w.end = w.offset + text.Units16(value)
	return nil
}

func (w *textRunMarks) next() error {
	w.offset, w.index = w.end, w.index+1
	return w.measure()
}

// run is the attributes to clear over the UTF-16 span from to from+length, which are the keys
// every operation touching the span carries, and whether the marks those operations carry are
// already marks. It reads the operations the span touches, leaves the walk on the first one
// reaching past the span, and reports a text ending before the span does as an error, since a
// write of a run the Y text has no room for is this package's own bug.
func (w *textRunMarks) run(from, length int, marks []Mark) (crdt.Attributes, bool, error) {
	to := from + length
	matches := true
	var attributes crdt.Attributes
	for w.index < len(w.operations) && w.offset < to {
		if w.end > from {
			operation := w.operations[w.index]
			if !equalYMarks(operation.Attributes, marks) {
				matches = false
			}
			for key := range operation.Attributes {
				if attributes == nil {
					attributes = make(crdt.Attributes, len(operation.Attributes))
				}
				attributes[key] = nil
			}
		}
		if w.end > to {
			return attributes, matches, nil
		}
		if err := w.next(); err != nil {
			return nil, false, err
		}
	}
	if w.index >= len(w.operations) && w.offset < to {
		return nil, false, fmt.Errorf("%w: Yjs text is shorter than target", ErrSchema)
	}
	return attributes, matches, nil
}

func formatAttributes(existing crdt.Attributes, marks []Mark) crdt.Attributes {
	attributes := make(crdt.Attributes, len(existing)+len(marks))
	for key := range existing {
		attributes[key] = nil
	}
	for key, value := range marksToAttributes(marks) {
		attributes[key] = value
	}
	return attributes
}

func marksToAttributes(marks []Mark) crdt.Attributes {
	if len(marks) == 0 {
		return nil
	}
	attributes := make(crdt.Attributes, len(marks))
	for _, mark := range marks {
		attributes[markAttributeKey(mark)] = markAttributeValue(mark)
	}
	return attributes
}

// TextInTransaction is text's plain characters, format markers left out, read inside the caller's
// Yjs transaction: the lock-free form of YText.ToString, which takes the document's lock and so
// cannot run inside Transact.
func TextInTransaction(text *crdt.YXmlText) string {
	var plain strings.Builder
	for item := yTextStart(text); item != nil; item = item.Right {
		if content, ok := item.Content.(*crdt.ContentString); ok && !item.Deleted {
			plain.WriteString(content.Str)
		}
	}
	return plain.String()
}

// yTextDeltaInTransaction is ToDelta's lock-free body. ygo deliberately
// exposes ToDelta only outside Transact, while Update's API owns a transaction.
// The upstream type keeps the item-list head private, so obtain that one field
// reflectively and otherwise use its exported Item and Content APIs.
func yTextDeltaInTransaction(text *crdt.YXmlText) ([]crdt.Delta, error) {
	current := make(crdt.Attributes)
	var delta []crdt.Delta
	runOpen, attrsDirty := false, false
	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			if runOpen && attrsDirty && !sameYTextRunAttrs(delta[len(delta)-1].Attributes, current) {
				runOpen = false
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if runOpen {
				delta[len(delta)-1].Insert = delta[len(delta)-1].Insert.(string) + content.Str
				continue
			}
			delta = append(delta, crdt.Delta{
				Op:         crdt.DeltaOpInsert,
				Insert:     content.Str,
				Attributes: cloneYAttributes(current),
			})
			runOpen = true
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(current, content.Key)
			} else {
				current[content.Key] = content.Val
			}
			attrsDirty = true
		case *crdt.ContentEmbed:
			return nil, fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, content.Val)
		default:
			return nil, fmt.Errorf("%w: unsupported Yjs text content %T", ErrSchema, item.Content)
		}
	}
	return delta, nil
}

func cloneYAttributes(attrs crdt.Attributes) crdt.Attributes {
	if len(attrs) == 0 {
		return nil
	}
	copy := make(crdt.Attributes, len(attrs))
	for key, value := range attrs {
		copy[key] = value
	}
	return copy
}

// yTextStart is the head of text's item list, ygo's private YText.abstractType.start, which every
// walk of a text's items (yTextDeltaInTransaction, readUnsharedText, AuthoredTextRuns) starts
// from. ygo exports the items but not their head.
func yTextStart(text *crdt.YXmlText) *crdt.Item {
	return *yTextStartField(text)
}

func yTextStartField(text *crdt.YXmlText) **crdt.Item {
	return (**crdt.Item)(unsafe.Add(unsafe.Pointer(text), yTextStartOffset()))
}

// yTextStartOffset is the offset of the item-list head in a crdt.YXmlText, found by name once. A
// ygo whose YXmlText holds no field start of type *crdt.Item, or holds it behind a pointer, panics
// at the first read of a text, naming the field, rather than read a wrong pointer.
var yTextStartOffset = sync.OnceValue(func() uintptr {
	textType := reflect.TypeFor[crdt.YXmlText]()
	field, ok := textType.FieldByName("start")
	if !ok || field.Type != reflect.TypeFor[*crdt.Item]() {
		panic("pmdoc: ygo's crdt.YXmlText has no field start of type *crdt.Item, the head of a text's item list")
	}
	// A field's Offset is within the struct declaring it, here an embedded one: the field's
	// offset in YXmlText adds the offsets of the structs embedded along its index path.
	var offset uintptr
	holder := textType
	for _, index := range field.Index {
		if holder.Kind() != reflect.Struct {
			panic("pmdoc: ygo's crdt.YXmlText reaches its field start through a pointer, not an embedded struct")
		}
		step := holder.Field(index)
		offset += step.Offset
		holder = step.Type
	}
	return offset
})

// simpleDiff is the characters current and want do not share, between their common prefix and
// suffix: current's from index, remove long, are replaced by insert. index and remove are in UTF-16
// units, because Yjs counts them.
func simpleDiff(current, want string) (index, remove int, insert string) {
	left, right := []rune(current), []rune(want)
	start := 0
	for start < len(left) && start < len(right) && left[start] == right[start] {
		start++
	}
	currentEnd, wantEnd := len(left), len(right)
	for currentEnd > start && wantEnd > start && left[currentEnd-1] == right[wantEnd-1] {
		currentEnd--
		wantEnd--
	}
	return text.RunesUnits16(left[:start]), text.RunesUnits16(left[start:currentEnd]), string(right[start:wantEnd])
}

// yjsAttributeValue returns the Yjs "Any" encoding of a tree attribute value. The tree keeps
// a typed block's `string[]` attribute as a Go []string; Yjs encodes arrays only as []any, and
// ygo panics on any other slice type from inside the transaction (leaving the document mutex
// held, so the failure surfaced as a hang rather than an error). Every element attribute
// write goes through here so the two paths (create and update) agree with the reader, which
// already accepts either shape.
func yjsAttributeValue(attr attrEntry) any {
	// lib0 writes small integers as tag 125, but keeps the sign of negative zero.
	lib0Number := func(n float64) any {
		if math.Abs(n) <= math.MaxInt32 && n == math.Trunc(n) && !(n == 0 && math.Signbit(n)) {
			return int(n)
		}
		return n
	}
	switch value := attr.value.(type) {
	case []string:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = item
		}
		return out
	case float64:
		if attr.core {
			return lib0Number(value)
		}
	case []float64:
		if attr.core {
			out := make([]any, len(value))
			for i, n := range value {
				out[i] = lib0Number(n)
			}
			return out
		}
	}
	return attr.value
}
