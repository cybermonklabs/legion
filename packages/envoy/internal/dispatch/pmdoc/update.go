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

func Update(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error {
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := want.Validate(); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, heldInFragment(frag), nil, nil)
}

func UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error {
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := want.Validate(); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, func() *Node { return held }, nil, nil)
}

func UpdateDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want ValidDocument, held *Node) error {
	if err := updateShape(txn, frag, want.doc); err != nil {
		return err
	}
	return writeDocument(txn, frag, want.doc, func() *Node { return held }, nil, nil)
}

// UpdateEditedDocument writes what UpdateDocument writes, for an edit that made want of before, and
// does not compare the top-level blocks and the table rows that the edit left alone. before is what
// ReadUnshared read from frag, and neither may have changed since. runs is what
// RenderedDocument.RunsTo answered for this edit: of other runs only a wrong number of blocks is
// noticed. Then, and where before was made another way, the whole document is compared.
//
// It answers what ReadUnshared reads from frag after the write. Each node that the write left alone
// is the node of before itself, so nothing may change either document. The answer is empty where
// before was made another way or under another schema, and where the written document breaks a rule.
func UpdateEditedDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, before ValidDocument, runs []BlockRun, want ValidDocument, held *Node) (ValidDocument, error) {
	if err := updateShape(txn, frag, want.doc); err != nil {
		return ValidDocument{}, err
	}
	edited := &editedElements{}
	if err := writeDocument(txn, frag, want.doc, func() *Node { return held }, unchangedElements(frag, before, runs, want.doc), edited); err != nil {
		return ValidDocument{}, err
	}
	return edited.read(txn, frag, before), nil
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

func writeDocument(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node, held func() *Node, unchanged map[*Node]*crdt.YXmlElement, edited *editedElements) error {
	if err := refuseUncreatable(want.Children, held); err != nil {
		return err
	}
	buffers := writeBuffers{unchanged: unchanged, edited: edited}
	return updateChildren(txn, frag, want.Children, &buffers)
}

func unchangedElements(frag *crdt.YXmlFragment, before ValidDocument, runs []BlockRun, want *Node) map[*Node]*crdt.YXmlElement {
	if before.inexact == nil {
		return nil
	}
	old, next := before.doc.Children, want.Children
	if blocks, ok := newBlocks(runs, len(old)); !ok || blocks != len(next) {
		return nil
	}
	elements, ok := elementsOf(frag, old)
	if !ok {
		return nil
	}
	unchanged := make(map[*Node]*crdt.YXmlElement, len(next))
	was, now := 0, 0
	for _, run := range runs {
		for range run.Blocks {
			switch run.Edit {
			case BlockKept:
				if !before.inexact.nodes[old[was]] {
					unchanged[next[now]] = elements[was]
				}
			case BlockChanged:
				addUnchangedRows(unchanged, elements[was], old[was], next[now], before.inexact.nodes)
			}
			if run.Edit != BlockInserted {
				was++
			}
			if run.Edit != BlockDeleted {
				now++
			}
		}
	}
	return unchanged
}

func addUnchangedRows(unchanged map[*Node]*crdt.YXmlElement, table *crdt.YXmlElement, before, after *Node, inexact map[*Node]bool) {
	was, now, ok := unchangedRows(before, after, nil)
	if !ok {
		return
	}
	rows, ok := elementsOf(&table.YXmlFragment, before.Children)
	if !ok {
		return
	}
	for old, next := range rowPairs(was, now) {
		if !inexact[before.Children[old]] {
			unchanged[after.Children[next]] = rows[old]
		}
	}
}

func elementsOf(frag *crdt.YXmlFragment, nodes []*Node) ([]*crdt.YXmlElement, bool) {
	children := frag.Children()
	countUpdateWork(len(children))
	if len(children) != len(nodes) {
		return nil, false
	}
	elements := make([]*crdt.YXmlElement, len(nodes))
	for index, child := range children {
		element, ok := child.(*crdt.YXmlElement)
		if !ok || element.NodeName != nodes[index].Type {
			return nil, false
		}
		elements[index] = element
	}
	return elements, true
}

func heldInFragment(frag *crdt.YXmlFragment) func() *Node {
	return sync.OnceValue(func() *Node {
		held, _ := readDocument(frag, readTextInTransaction, false)
		return held
	})
}

type writeBuffers struct {
	attrs     []attrEntry
	unchanged map[*Node]*crdt.YXmlElement
	edited    *editedElements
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
	buffers.edited.hold(frag, ychildren)
	countUpdateWork(len(ychildren))
	y, p, yEnd, pEnd := unequalMiddle(ychildren, pchildren, buffers.unchanged)
	if len(pchildren) == 0 {
		if text := onlyText(ychildren); text != nil {
			length := text.Len()
			countUpdateWork(length)
			beforeChange(txn)
			text.Delete(txn, 0, length)
			return nil
		}
	}
	lists := childLists{frag: frag, held: ychildren, want: pchildren, blank: firstHeld(ychildren, 0, len(ychildren)) == len(ychildren)}
	start, top := y, p
	for index, partner := range partnersIn(ychildren[y:yEnd], pchildren[p:pEnd]) {
		if partner < 0 {
			continue
		}
		held, want := start+index, top+partner
		if err := lists.updateBetween(txn, y, p, held, want, buffers); err != nil {
			return err
		}
		element, block := ychildren[held].(*crdt.YXmlElement), pchildren[want].element
		if buffers.unchanged[block] != element {
			if err := updateElement(txn, element, block, buffers); err != nil {
				return err
			}
		}
		y, p = held+1, want+1
	}
	return lists.updateBetween(txn, y, p, yEnd, pEnd, buffers)
}

func partnersIn(held []crdt.XMLNode, want []normalizedChild) []int {
	if min(len(held), len(want)) == 0 || max(len(held), len(want)) == 1 {
		return nil
	}
	if !slices.ContainsFunc(want, func(child normalizedChild) bool { return !child.isText() && child.element.ID() != "" }) {
		return nil
	}
	countUpdateWork(len(held))
	before, after := make([]string, len(held)), make([]string, len(want))
	for index, child := range held {
		if element, ok := child.(*crdt.YXmlElement); ok {
			id, _ := element.GetAttributeValue(BlockIDAttr)
			before[index], _ = id.(string)
		}
	}
	for index, child := range want {
		if !child.isText() {
			after[index] = child.element.ID()
		}
	}
	partners := partnersByID(before, after)
	for index, partner := range partners {
		if partner >= 0 && !sameKind(held[index], want[partner]) {
			partners[index] = -1
		}
	}
	return partners
}

func partnersByID(before, after []string) []int {
	partners := slices.Repeat([]int{-1}, len(before))
	pair := func(old, next int) bool {
		same := before[old] != "" && before[old] == after[next]
		if same {
			partners[old] = next
		}
		return same
	}
	first, end, nextEnd := 0, len(before), len(after)
	for first < min(end, nextEnd) && pair(first, first) {
		first++
	}
	for first < min(end, nextEnd) && pair(end-1, nextEnd-1) {
		end, nextEnd = end-1, nextEnd-1
	}
	if first < min(end, nextEnd) {
		for index, partner := range partnersOf(heldOnce(before[first:end]), heldOnce(after[first:nextEnd])) {
			if partner >= 0 {
				partners[first+index] = first + partner
			}
		}
	}
	return partners
}

func heldOnce(ids []string) []string {
	places := make(map[string]int, len(ids))
	for index, id := range ids {
		if place, repeated := places[id]; repeated {
			ids[place], ids[index] = "", ""
			continue
		}
		places[id] = index
	}
	return ids
}

type childLists struct {
	frag  *crdt.YXmlFragment
	held  []crdt.XMLNode
	want  []normalizedChild
	blank bool
	shift int
}

func (c *childLists) updateBetween(txn *crdt.Transaction, y, p, yEnd, pEnd int, buffers *writeBuffers) error {
	if y == yEnd && p == pEnd {
		return nil
	}
	frag, ychildren, pchildren := c.frag, c.held, c.want
	leftFactor, comparedLeft := 0, -1
	rightFactor, comparedRight := 0, -1

	for y < yEnd && p < pEnd {
		leftY := ychildren[y]
		leftP := pchildren[p]
		rightY := ychildren[yEnd-1]
		rightP := pchildren[pEnd-1]

		if isEmptyText(leftY) && !(c.blank && leftP.isText()) {
			held := firstHeld(ychildren, y, yEnd)
			if leftP.isText() && (held == yEnd || !isText(ychildren[held])) {
				if err := insertPChildren(txn, frag, y+c.shift, pchildren[p:p+1], buffers); err != nil {
					return err
				}
				c.shift++
				p++
			}
			y = held
			continue
		}
		if ytext, ok := leftY.(*crdt.YXmlText); ok && leftP.isText() {
			if err := updateYText(txn, ytext, leftP.text); err != nil {
				return err
			}
			y++
			p++
			continue
		}

		leftElement, leftMatches := leftY.(*crdt.YXmlElement)
		leftMatches = leftMatches && sameKind(leftY, leftP)
		rightElement, rightMatches := rightY.(*crdt.YXmlElement)
		rightMatches = rightMatches && sameKind(rightY, rightP)

		if leftMatches && rightMatches {
			if comparedLeft != y {
				leftFactor, comparedLeft = computeChildEqualityFactor(leftElement, leftP.element, buffers.unchanged), y
			}
			leftWins := buffers.unchanged[leftP.element] == leftElement && len(rightP.element.Children) <= leftFactor
			if !leftWins {
				if comparedRight != yEnd {
					rightFactor, comparedRight = computeChildEqualityFactor(rightElement, rightP.element, buffers.unchanged), yEnd
				}
				leftWins = rightFactor <= leftFactor
			}
			leftMatches, rightMatches = leftWins, !leftWins
		}

		switch {
		case leftMatches:
			if err := updateElement(txn, leftElement, leftP.element, buffers); err != nil {
				return err
			}
			y++
			p++
		case rightMatches:
			if err := updateElement(txn, rightElement, rightP.element, buffers); err != nil {
				return err
			}
			yEnd--
			pEnd--
		default:
			run := 1
			for y+run < yEnd && p+run < pEnd && !sameKind(ychildren[y+run], pchildren[p+run]) && !isEmptyText(ychildren[y+run]) {
				run++
			}
			beforeChange(txn)
			frag.Delete(txn, y+c.shift, run)
			countUpdateWork(run)
			if err := insertPChildren(txn, frag, y+c.shift, pchildren[p:p+run], buffers); err != nil {
				return err
			}
			y += run
			p += run
		}
	}

	deleted := deleteUnwanted(txn, frag, ychildren, y, yEnd, c.shift)
	if err := insertPChildren(txn, frag, y+c.shift, pchildren[p:pEnd], buffers); err != nil {
		return err
	}
	c.shift += pEnd - p - deleted
	return nil
}

// deleteUnwanted deletes ychildren[y:yEnd], which frag holds shift places further on, and keeps the
// empty texts among them but those that the deletion joins to words behind it (isEmptyText). It
// answers how many it deleted.
func deleteUnwanted(txn *crdt.Transaction, frag *crdt.YXmlFragment, ychildren []crdt.XMLNode, y, yEnd, shift int) (deleted int) {
	deleteBetween := func(from, to int) {
		beforeChange(txn)
		frag.Delete(txn, from+shift, to-from)
		countUpdateWork(to - from)
		deleted += to - from
	}
	wordsBehind := yEnd < len(ychildren) && isText(ychildren[yEnd])
	joined, end := false, yEnd
	for at := yEnd - 1; at >= y; at-- {
		switch {
		case !isEmptyText(ychildren[at]):
			joined = wordsBehind && !isText(ychildren[at])
		case !joined:
			deleteBetween(at+1, end)
			end = at
		}
	}
	deleteBetween(y, end)
	return deleted
}

// isEmptyText reports whether child is a text that holds nothing. A document's tree holds no node
// for one, so the writer counts it nowhere, and keeps it, since a page can be typing into it: it is
// the text of an empty place. Where a write joins it to words that follow, those are the text of the
// place and the empty one goes, or two pages that type there at once store the words twice. The
// writer puts words into it only where the line holds nothing else, and otherwise in front of it: a
// page can delete it from beside other parts of the line, and the words that it holds with it.
func isEmptyText(child any) bool {
	text, ok := child.(*crdt.YXmlText)
	return ok && text.Len() == 0
}

func isText(child any) bool {
	_, ok := child.(*crdt.YXmlText)
	return ok
}

// onlyText is the text that alone of children is not an empty text, or nil.
func onlyText(children []crdt.XMLNode) *crdt.YXmlText {
	only := firstHeld(children, 0, len(children))
	if only == len(children) || firstHeld(children, only+1, len(children)) < len(children) {
		return nil
	}
	text, _ := children[only].(*crdt.YXmlText)
	return text
}

// firstHeld is the index of the first child of children[from:to] that is not an empty text, or to.
func firstHeld(children []crdt.XMLNode, from, to int) int {
	for from < to && isEmptyText(children[from]) {
		from++
	}
	return from
}

// unequalMiddle is what is left of both lists, ychildren[y:yEnd] and pchildren[p:pEnd], without the
// children that are equal from their start and from their end.
func unequalMiddle(ychildren []crdt.XMLNode, pchildren []normalizedChild, unchanged map[*Node]*crdt.YXmlElement) (y, p, yEnd, pEnd int) {
	yEnd, pEnd = len(ychildren), len(pchildren)
	for p < pEnd {
		next := firstHeld(ychildren, y, yEnd)
		if next == yEnd || !equalYChildPChild(ychildren[next], pchildren[p], unchanged) {
			break
		}
		y, p = next+1, p+1
	}
	for p < pEnd {
		last := yEnd - 1
		for last >= y && isEmptyText(ychildren[last]) {
			last--
		}
		if last < y || !equalYChildPChild(ychildren[last], pchildren[pEnd-1], unchanged) {
			break
		}
		yEnd, pEnd = last, pEnd-1
	}
	return y, p, yEnd, pEnd
}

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
				beforeChange(txn)
				element.DeleteAttribute(txn, attr.name)
			}
		} else if !sameYjsAttribute(attr.value, value) {
			beforeChange(txn)
			element.SetAttributeValue(txn, attr.name, yjsAttributeValue(attr))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(current)) {
		beforeChange(txn)
		element.DeleteAttribute(txn, key)
	}
	if buffers.unchanged[want] == element {
		return nil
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

var emptyChildren = crdt.NewYXmlElement("paragraph").Children()

func insertPChildren(txn *crdt.Transaction, frag *crdt.YXmlFragment, index int, children []normalizedChild, buffers *writeBuffers) error {
	if len(children) == 0 {
		return nil
	}
	single := len(children) == 1
	nodes := emptyChildren
	if !single {
		nodes = slices.Grow(slices.Clip(nodes), len(children))
	}
	countUpdateWork(len(children))
	for _, child := range children {
		if child.isText() {
			text, err := createTypeFromTextNodes(txn, child.text)
			if err != nil {
				return err
			}
			if single {
				beforeChange(txn)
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
			beforeChange(txn)
			frag.InsertElement(txn, index, element)
		} else {
			nodes = append(nodes, element)
		}
	}
	if !single {
		beforeChange(txn)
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
	buffers.edited.create(element)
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

func equalYChildPChild(ychild any, pchild normalizedChild, unchanged map[*Node]*crdt.YXmlElement) bool {
	switch y := ychild.(type) {
	case *crdt.YXmlText:
		return pchild.isText() && equalYTextPText(y, pchild.text)
	case *crdt.YXmlElement:
		return !pchild.isText() && equalYElementPNode(y, pchild.element, unchanged)
	default:
		return false
	}
}

func equalYElementPNode(element *crdt.YXmlElement, node *Node, unchanged map[*Node]*crdt.YXmlElement) bool {
	if unchanged[node] == element {
		return true
	}
	if element.NodeName != node.Type || !equalYElementAttrs(element.GetAttributeValues(), node) {
		return false
	}
	ychildren := element.Children()
	countUpdateWork(len(ychildren))
	child := 0
	for index := 0; index < len(node.Children); child++ {
		child = firstHeld(ychildren, child, len(ychildren))
		if child >= len(ychildren) {
			return false
		}
		if node.Children[index].Type != "text" {
			inner, ok := ychildren[child].(*crdt.YXmlElement)
			if !ok || !equalYElementPNode(inner, node.Children[index], unchanged) {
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
	return firstHeld(ychildren, child, len(ychildren)) == len(ychildren)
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
					return sameBlockValue(raw, want)
				}
				equal = equal && strings[i] == item
			}
			return equal
		}
	}
	return sameBlockValue(raw, want)
}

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

func computeChildEqualityFactor(element *crdt.YXmlElement, node *Node, unchanged map[*Node]*crdt.YXmlElement) int {
	var childBuffer [8]normalizedChild
	normalized := appendPNodeContent(childBuffer[:0], node.Children)
	if unchanged[node] == element {
		return len(normalized)
	}
	children := element.Children()
	countUpdateWork(len(children))
	_, left, _, end := unequalMiddle(children, normalized, unchanged)
	return left + len(normalized) - end
}

func updateYText(txn *crdt.Transaction, ytext *crdt.YXmlText, want []*Node) error {
	if _, err := yTextDeltaInTransaction(ytext); err != nil {
		return err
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
	index, remove, insert := simpleDiff(TextInTransaction(ytext), desired.String())
	if remove > 0 || insert != "" {
		beforeChange(txn)
		ytext.ApplyDelta(txn, replacement(ytext, want, index, remove, insert))
		countUpdateWork(remove + len(insert))
	}

	actual, err := yTextDeltaInTransaction(ytext)
	if err != nil {
		return err
	}
	walk, err := newTextRunMarks(actual)
	if err != nil {
		return err
	}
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
		beforeChange(txn)
		ytext.ApplyDelta(txn, format)
	}
	return nil
}

func replacement(ytext *crdt.YXmlText, want []*Node, index, remove int, insert string) []crdt.Delta {
	var delta []crdt.Delta
	if index > 0 {
		delta = append(delta, crdt.Delta{Op: crdt.DeltaOpRetain, Retain: index})
	}
	if insert != "" {
		delta = append(delta, pastMarksAt(ytext, index)...)
		delta = append(delta, runsWithin(want, index, index+text.Units16(insert))...)
	}
	if remove > 0 {
		delta = append(delta, crdt.Delta{Op: crdt.DeltaOpDelete, Delete: remove})
	}
	return delta
}

func pastMarksAt(ytext *crdt.YXmlText, index int) []crdt.Delta {
	var delta []crdt.Delta
	current := make(crdt.Attributes)
	at := 0
	for item := yTextStart(ytext); item != nil && at <= index; item = item.Right {
		if item.Deleted {
			continue
		}
		format, ok := item.Content.(*crdt.ContentFormat)
		if !ok {
			at += int(item.Content.Len())
			continue
		}
		if format.Val == nil {
			delete(current, format.Key)
		} else {
			current[format.Key] = format.Val
		}
		if at == index {
			delta = append(delta, crdt.Delta{Op: crdt.DeltaOpRetain, Attributes: cloneYAttributes(current)})
		}
	}
	return delta
}

func runsWithin(nodes []*Node, from, to int) []crdt.Delta {
	var delta []crdt.Delta
	at := 0
	for _, node := range nodes {
		start, _ := text.DisplayByte16(node.Text, max(from-at, 0))
		end, _ := text.DisplayByte16(node.Text, max(to-at, 0))
		if start < end {
			delta = append(delta, crdt.Delta{
				Op:         crdt.DeltaOpInsert,
				Insert:     node.Text[start:end],
				Attributes: marksToAttributes(node.Marks),
			})
		}
		at += text.Units16(node.Text)
	}
	return delta
}

type textRunMarks struct {
	operations []crdt.Delta
	index      int
	offset     int
	end        int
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

func TextInTransaction(text *crdt.YXmlText) string {
	var plain strings.Builder
	for item := yTextStart(text); item != nil; item = item.Right {
		if content, ok := item.Content.(*crdt.ContentString); ok && !item.Deleted {
			plain.WriteString(content.Str)
		}
	}
	return plain.String()
}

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

func yTextStart(text *crdt.YXmlText) *crdt.Item {
	return *yTextStartField(text)
}

func yTextStartField(text *crdt.YXmlText) **crdt.Item {
	return (**crdt.Item)(unsafe.Add(unsafe.Pointer(text), yTextStartOffset()))
}

var yTextStartOffset = sync.OnceValue(func() uintptr {
	textType := reflect.TypeFor[crdt.YXmlText]()
	field, ok := textType.FieldByName("start")
	if !ok || field.Type != reflect.TypeFor[*crdt.Item]() {
		panic("pmdoc: ygo's crdt.YXmlText has no field start of type *crdt.Item, the head of a text's item list")
	}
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

func yjsAttributeValue(attr attrEntry) any {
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
