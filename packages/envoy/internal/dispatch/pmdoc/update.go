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
)

// Update writes want into frag with the same element and rich-text layout that
// y-prosemirror's updateYFragment produces. Unchanged Yjs types are retained. It validates want
// first, and refuses a want holding an element this build may not create yet that frag does not
// hold already (refuseUncreatable).
//
// Its match of an element with a node leaves out what y-prosemirror's patched diff leaves out: the
// attributes the browser editor derives on a node (derivedAttrs), which mirrors derivedAttrs on the
// list item's spec in packages/proof-editor/src/empty-list-paragraph.ts. A tree parsed from
// markdown holds "•" and "bullet" for every list item, while a page has written "1." and
// "ordered" into an ordered list's items, so a match that compared them would keep no element of
// that list and would rewrite another paragraph's element in place of the one the write drops.
// Unlike the page, whose patched diff still writes each derived attribute that differs inside a
// child it matched, Update writes no derived attribute on an element it matches. An element it
// updates (updateElement) still takes every attribute of want's node.
//
// The same match leaves out, on both sides, every mark outside renderedMarkTypes and
// anchorMarkTypes (matchedMark): today the editor's proofAuthored, proofFlagged and proofApproved,
// which no markdown write carries and no write anchors again, while the text a person types, flags
// or approves in the browser carries them. A tree parsed from markdown holds none of them, so a
// match that compared them would keep no element whose text a person typed into, and a write that
// drops the paragraph before one would rewrite another paragraph's element in its place. An element
// the match keeps keeps its live text and those marks, wherever the write reaches it. A block the
// write changes takes want's marks: the text of a block whose attributes or inline content the
// match finds changed compares every mark (updateChildren), so a text that differs in those marks
// alone reaches updateYText, which writes want's marks, every mark compared, and a block whose
// attributes alone change, a heading's level or a code block's language, holds none of them after
// the write.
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
// element that version holds is not created by the seed, so refuseUncreatable refuses only an
// element want holds and held does not.
func UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error {
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := want.Validate(); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, func() *Node { return held })
}

// UpdateDocument is Update of want, a tree its holder has already validated, without validating
// it again. It is a write like any other, so it refuses an element this build may not create yet
// as Update does. The zero ValidDocument is Update's error for a nil document.
func UpdateDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want ValidDocument) error {
	if err := updateShape(txn, frag, want.doc); err != nil {
		return err
	}
	return writeDocument(txn, frag, want.doc, heldInFragment(frag))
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

// writeDocument refuses a write that makes an element this build may not create yet and held, the
// document the write starts from, does not hold already (refuseUncreatable), and then writes
// want's children into frag. It is what every writer here does once the tree it writes is
// validated.
func writeDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node, held func() *Node) error {
	if err := refuseUncreatable(want.Children, held); err != nil {
		return err
	}
	return updateChildren(txn, frag, want.Children, false)
}

// heldInFragment is the document frag holds, read inside the write's transaction: what a write
// into frag starts from. refuseUncreatable calls it only where the write makes an element this
// build may not create yet, so the read costs nothing on every other write.
func heldInFragment(frag *crdt.YXmlFragment) func() *Node {
	return func() *Node {
		held, _ := readDocument(frag, readTextInTransaction, false)
		return held
	}
}

type normalizedChild struct {
	element *Node
	text    []*Node
}

func normalizePNodeContent(nodes []*Node) []normalizedChild {
	out := make([]normalizedChild, 0, len(nodes))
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

// updateChildren writes want, the children of a fragment or of an element updateElement updates,
// into frag. attrsChanged says whether the match found that element's attributes changed, where
// want holds text; updateElement leaves it false for every other element.
//
// A textblock's own text is where the match and the write part: the match leaves the editor's
// marks out, and a block the write changes takes want's marks. So a textblock whose attributes and
// inline content the match finds unchanged, which the loop can reach after a neighbour it updated,
// is kept whole, its live text and marks with it; and the text of one it finds changed compares
// every mark (keptYChild), so it reaches updateYText, which writes want's marks.
func updateChildren(txn *crdt.Transaction, frag *crdt.YXmlFragment, want []*Node, attrsChanged bool) error {
	pchildren := normalizePNodeContent(want)
	ychildren := frag.Children()
	updateWork.Add(uint64(len(ychildren)))
	everyMark := false
	if holdsText(want) {
		if !attrsChanged && equalYChildren(ychildren, pchildren) {
			return nil
		}
		everyMark = true
	}
	left, right := 0, 0
	limit := len(ychildren)
	if len(pchildren) < limit {
		limit = len(pchildren)
	}

	for left < limit && keptYChild(ychildren[left], pchildren[left], everyMark) {
		left++
	}
	for right+left < limit && keptYChild(ychildren[len(ychildren)-right-1], pchildren[len(pchildren)-right-1], everyMark) {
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
			if err := updateElement(txn, leftElement, leftP.element); err != nil {
				return err
			}
			left++
		case rightMatches:
			if err := updateElement(txn, rightElement, rightP.element); err != nil {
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
			if err := insertPChildren(txn, frag, left, pchildren[left:left+run]); err != nil {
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
	return insertPChildren(txn, frag, left, pchildren[left:len(pchildren)-right])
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

func updateElement(txn *crdt.Transaction, element *crdt.YXmlElement, want *Node) error {
	if element.NodeName != want.Type {
		return fmt.Errorf("%w: Yjs element %q does not match %q", ErrSchema, element.NodeName, want.Type)
	}
	current := element.GetAttributeValues()
	attrsChanged := holdsText(want.Children) && !equalYElementAttrs(current, want)
	for _, attr := range want.Attrs.entries(want.Type, true) {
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
	return updateChildren(txn, &element.YXmlFragment, want.Children, attrsChanged)
}

// holdsText reports whether nodes, a node's children, hold a text, as a textblock with words in it
// does.
func holdsText(nodes []*Node) bool {
	return slices.ContainsFunc(nodes, func(node *Node) bool { return node.Type == "text" })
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
// is never read. It is built once, so a batch allocates only its own nodes.
var emptyChildren = crdt.NewYXmlElement("paragraph").Children()

// insertPChildren creates the Yjs type of each of children and inserts them into frag at index in
// one call. createTypeFromElementNode passes it an element no document holds yet, and such an
// element copies the children it buffers on every insert, so an insert per child would copy them
// again for each child. One call finds index once, and writes what one insert per child at
// consecutive indexes would write: each child's origin is the child before it, and its right origin
// the child that stood at index. It is how y-prosemirror writes a fragment's new children
// (updateYFragment's tail insert, and createTypeFromElementNode's). The pinned fork's leftChildAt
// finds index from the fragment's nearest search marker (crdt/yxml.go findXMLChildMarker), so a
// call costs its distance from that marker as well as its children.
func insertPChildren(txn *crdt.Transaction, frag *crdt.YXmlFragment, index int, children []normalizedChild) error {
	if len(children) == 0 {
		return nil
	}
	nodes := slices.Grow(slices.Clip(emptyChildren), len(children))
	updateWork.Add(uint64(len(children)))
	for _, child := range children {
		if child.isText() {
			text, err := createTypeFromTextNodes(txn, child.text)
			if err != nil {
				return err
			}
			nodes = append(nodes, text)
			continue
		}
		element, err := createTypeFromElementNode(txn, child.element)
		if err != nil {
			return err
		}
		nodes = append(nodes, element)
	}
	frag.Insert(txn, index, nodes...)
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

func createTypeFromElementNode(txn *crdt.Transaction, node *Node) (*crdt.YXmlElement, error) {
	if node.Type == "text" {
		return nil, fmt.Errorf("%w: text is not an element", ErrSchema)
	}
	element := crdt.NewYXmlElement(node.Type)
	for _, attr := range node.Attrs.entries(node.Type, true) {
		if attr.value != nil && attr.name != "ychange" {
			element.SetAttributeValue(txn, attr.name, yjsAttributeValue(attr))
		}
	}
	if err := insertPChildren(txn, &element.YXmlFragment, 0, normalizePNodeContent(node.Children)); err != nil {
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

// equalYChildren reports whether ychildren hold pchildren one for one as the match reads them
// (equalYChildPChild).
func equalYChildren(ychildren []crdt.XMLNode, pchildren []normalizedChild) bool {
	return slices.EqualFunc(ychildren, pchildren, func(ychild crdt.XMLNode, pchild normalizedChild) bool {
		return equalYChildPChild(ychild, pchild)
	})
}

// keptYChild reports whether updateChildren keeps ychild as it stands for pchild: as the match
// reads them (equalYChildPChild), but for a text with everyMark, which holds pchild's text only
// where it holds every one of its marks too (equalYTextPTextEveryMark).
func keptYChild(ychild any, pchild normalizedChild, everyMark bool) bool {
	if text, ok := ychild.(*crdt.YXmlText); ok && everyMark {
		return pchild.isText() && equalYTextPTextEveryMark(text, pchild.text)
	}
	return equalYChildPChild(ychild, pchild)
}

// equalYElementPNode reports whether element already holds what node says, attributes and whole
// subtree. It is the predicate that decides what every write rewrites, so it runs over every block
// a write leaves alone: it groups node's children into the runs normalizePNodeContent would make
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

// derivedAttrs is, by node type, the attributes the browser editor derives from the document
// rather than holds: a list item's label and list type, which Milkdown's syncListOrderPlugin sets
// to its number and "ordered" on every item of an ordered list at a page's first caret move or
// edit. A tree parsed from markdown holds "•" and "bullet" for every list item
// (tightListItemCore), so the matches that decide which element a write keeps for a node
// (equalYElementAttrs) and which block's id an upload carries (unchangedAttrs) leave them out. It
// is the list derivedAttrs on the list item's spec names in
// packages/proof-editor/src/empty-list-paragraph.ts, which y-prosemirror's patched diff leaves out
// of its own match. A list item's checked and spread, a heading's id and a footnote's label stay
// in.
var derivedAttrs = map[string]map[string]struct{}{
	"list_item": {"label": {}, "listType": {}},
}

// equalYElementAttrs reports whether raw, an element's attributes, hold what node's attributes
// say, but for the ones the browser editor derives on a node of its type (derivedAttrs), whose
// values on either side decide nothing.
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
		return c.matches(raw, a.Core, a.carried, true, skipID, derivedAttrs[node.Type])
	}
	return matchCarried(raw, a.carried, nil, nil, skipID, 0)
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

// equalYTextPText reports whether text holds what nodes say as Update's match reads a text, the
// marks outside renderedMarkTypes and anchorMarkTypes and the run boundaries they alone make left
// out (yTextHolds).
func equalYTextPText(text *crdt.YXmlText, nodes []*Node) bool {
	return yTextHolds(text, nodes, true)
}

// equalYTextPTextEveryMark reports whether text holds nodes' text, runs and every one of their
// marks, as the delta's own comparison reads them (yTextHolds).
func equalYTextPTextEveryMark(text *crdt.YXmlText, nodes []*Node) bool {
	return yTextHolds(text, nodes, false)
}

// yTextHolds reports whether the delta text would hand back is nodes: it is
// yTextDeltaInTransaction's loop with the same merge rule, comparing each run against the nodes it
// must equal as the run grows, so it builds no delta and joins no run's text. A run that ends short
// of its nodes' text, a run with no node left to match, an embed and any other content are each a
// difference, as the delta's own comparison makes them.
//
// With leaveOut, as Update's match reads a text, it reads neither side's marks outside
// renderedMarkTypes and anchorMarkTypes (matchedMark), nor the run boundaries those marks alone
// make: a person's typing splits a run where the tree parsed from markdown holds one, under the
// editor's proofAuthored. A run goes on while its formats change in those marks alone
// (sameMatchedYTextRunAttrs), and it goes on into the next node where that node's marks differ from
// the one before it in those marks alone (continuesYTextRun). A text and nodes that hold none of
// those marks compare as the delta does, with leaveOut or without it.
func yTextHolds(text *crdt.YXmlText, nodes []*Node, leaveOut bool) bool {
	sameRun, sameMarks := sameYTextRunAttrs, equalYMarks
	if leaveOut {
		sameRun, sameMarks = sameMatchedYTextRunAttrs, equalMatchedYMarks
	}
	current := make(crdt.Attributes)
	var runAttrs crdt.Attributes
	node := -1
	matched := 0
	runOpen, attrsDirty := false, false
	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			if runOpen && attrsDirty && !sameRun(runAttrs, current) {
				if matched != len(nodes[node].Text) {
					return false
				}
				runOpen = false
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if !runOpen {
				node++
				if node >= len(nodes) || !sameMarks(current, nodes[node].Marks) {
					return false
				}
				runAttrs = cloneYAttributes(current)
				matched = 0
				runOpen = true
			}
			for rest := content.Str; rest != ""; {
				if matched == len(nodes[node].Text) {
					if !leaveOut || node+1 >= len(nodes) || !continuesYTextRun(current, nodes[node], nodes[node+1]) {
						return false
					}
					node++
					matched = 0
				}
				want := nodes[node].Text[matched:]
				length := min(len(rest), len(want))
				if rest[:length] != want[:length] {
					return false
				}
				matched += length
				rest = rest[length:]
			}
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
	if node < 0 {
		return len(nodes) == 0
	}
	return node == len(nodes)-1 && matched == len(nodes[node].Text)
}

// matchedMark reports whether Update's match compares a mark of markType: a mark canonical
// markdown writes (renderedMarkTypes), or one an ask or comment row anchors to (anchorMarkTypes),
// which an upload marks again where its row's quote stands. Every other mark is one no markdown
// write carries, so the match leaves it out on both sides.
func matchedMark(markType string) bool {
	return renderedMarkTypes[markType] || anchorMarkTypes[markType]
}

// sameMatchedYTextRunAttrs is sameYTextRunAttrs as Update's match reads formats: whether a and b,
// the formats in effect at two places of a text, are one run's, the marks the match leaves out
// (matchedMark) aside.
func sameMatchedYTextRunAttrs(a, b crdt.Attributes) bool {
	count := 0
	for key, value := range a {
		if !matchedMark(yattrToMarkName(key)) {
			continue
		}
		count++
		other, held := b[key]
		if !held || !reflect.DeepEqual(value, other) {
			return false
		}
	}
	for key := range b {
		if matchedMark(yattrToMarkName(key)) {
			count--
		}
	}
	return count == 0
}

// equalMatchedYMarks is equalYMarks as Update's match reads marks: whether attributes, a run's
// formats, are marks, the marks the match leaves out (matchedMark) aside on both sides. The write
// keeps equalYMarks, which compares every mark.
func equalMatchedYMarks(attributes crdt.Attributes, marks []Mark) bool {
	count := 0
	for _, mark := range marks {
		if matchedMark(mark.Type) {
			count++
		}
	}
	for name, value := range attributes {
		markName := yattrToMarkName(name)
		if !matchedMark(markName) {
			continue
		}
		count--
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
	return count == 0
}

// continuesYTextRun reports whether next, the node after node, carries on the run of a text that
// node's text ends inside, whose formats are current: next's marks are current's but for the marks
// the match leaves out (matchedMark), and they differ from node's in those marks alone, so the
// boundary between the two nodes is one only those marks make. node's marks are current's too as
// the match reads them, since the run reached node's text.
func continuesYTextRun(current crdt.Attributes, node, next *Node) bool {
	return equalMatchedYMarks(current, next.Marks) && !sameUnmatchedMarks(node.Marks, next.Marks)
}

// sameUnmatchedMarks reports whether a and b carry the same marks the match leaves out
// (matchedMark).
func sameUnmatchedMarks(a, b []Mark) bool {
	count := 0
	for _, mark := range a {
		if matchedMark(mark.Type) {
			continue
		}
		count++
		if !slices.ContainsFunc(b, func(other Mark) bool { return sameMark(mark, other) }) {
			return false
		}
	}
	for _, mark := range b {
		if !matchedMark(mark.Type) {
			count--
		}
	}
	return count == 0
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
		return c.matches(raw, mark.Attrs.Core, mark.Attrs.carried, false, false, nil)
	}
	return sameAttrMap(carriedAttrs(raw), mark.Attrs.carried, nil, sameCarriedValue)
}

func computeChildEqualityFactor(element *crdt.YXmlElement, node *Node) int {
	children := element.Children()
	updateWork.Add(uint64(len(children)))
	normalized := normalizePNodeContent(node.Children)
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

// updateYText writes want's text and marks into text: the characters by one diff of what the Y
// text holds against what want says, and the marks of every run that differs by one delta of
// retains, as y-prosemirror's own updateYText writes them.
//
// The write reads the delta twice, once before the text edit for the characters it holds and once
// after for the marks, and walks the second reading once across the runs (textRunMarks). Building
// the two texts by += copied each of them once per operation, reading the delta once per run
// walked it from its first operation every time, and a format per run resolved its position in
// the Y text from an index every time: a write of 20,000 one-character runs, each wanting a mark
// the text does not hold, cost 72 seconds of that (A7).
func updateYText(txn *crdt.Transaction, text *crdt.YXmlText, want []*Node) error {
	operations, err := yTextDeltaInTransaction(text)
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
		text.Delete(txn, index, remove)
		updateWork.Add(uint64(remove))
	}
	if insert != "" {
		text.Insert(txn, index, insert, nil)
		updateWork.Add(uint64(len(insert)))
	}

	actual, err := yTextDeltaInTransaction(text)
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
		length := len16(node.Text)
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
		text.ApplyDelta(txn, format)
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
	w.end = w.offset + len16(value)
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
	return units16(left[:start]), units16(left[start:currentEnd]), string(right[start:wantEnd])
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
