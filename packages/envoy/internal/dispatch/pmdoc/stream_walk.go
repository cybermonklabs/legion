package pmdoc

import (
	"fmt"
	"reflect"

	"github.com/reearth/ygo/crdt"
)

// liveWalk walks the nodes of a live Yjs tree in the order a read builds them, inside the
// transaction that holds the document, without building any of them: it calls the hooks it was
// given as it reaches each node and allocates nothing per node, so a pass over a document costs
// nothing in proportion to it. The per-block primitives of dispatch://INFRA-7453 share it - the
// streamed token, the anchor quotes and the locators - so a text's runs are segmented in one
// place.
//
// It takes no lock, as every read it makes takes none (EachChild, EachXMLAttribute and the item
// walk under yTextStart), which is what a caller inside a transaction needs: ygo's own reads take
// the document's lock, which that transaction already holds. It holds no transaction of its own
// for that reason: a hook that reads one, the token's attribute walk among them, is handed the
// caller's.
//
// A text's items are read by ReadUnshared's rules (readUnsharedText), the reader an edit reads
// its document with, so the nodes the walk reports are the nodes that reader builds: one node per
// run of identical marks, no node for a run with no text, a string embed its own node and any
// other embed the refusal deltaTextNode gives.
type liveWalk struct {
	// enterElement and leaveElement bracket each element, with its ProseMirror range: leaveElement
	// is called once the element's children are walked, and neither is called after a hook stopped
	// the walk.
	enterElement func(e *crdt.YXmlElement, pos int) error
	leaveElement func(e *crdt.YXmlElement, pos, end int) error
	// openTextNode, textChunk and closeTextNode bracket each text node. attrs is the node's live
	// attribute set, the snapshot a run was opened with or the set an embed carries; the walk
	// reuses it, so a hook that keeps it copies it. The node's text arrives in the chunks its
	// items hold, which a hook that needs the whole of it joins itself. None of them is called
	// after a hook stopped the walk, so a hook that stops the walk inside a text node is the last
	// one called and that node's close is not reported.
	openTextNode  func(pos int, attrs crdt.Attributes) error
	textChunk     func(chunk string) error
	closeTextNode func(pos, end int) error

	// intoLeaves says the walk descends into the children of a leaf element (an image, a rule, a
	// hard break), which a read keeps in the tree and a position walk never enters (walk): the
	// token encodes them, a pass that counts positions skips them. The positions the walk counts
	// are the position walk's either way - a leaf takes one position whatever it holds - and a
	// hook that must skip what a leaf holds reads inLeaf.
	intoLeaves bool

	// pos is the position the walk has reached, the ProseMirror position of the next node.
	pos int
	// inLeaf counts the leaf elements the walk is inside, nonzero only with intoLeaves.
	inLeaf int
	// stop ends the walk where a hook needs no more of the document.
	stop bool

	// current is the live attribute set of the text being walked and runAttrs the snapshot of the
	// run open in it, both reused by every text of the walk, as readUnsharedText keeps them.
	current  crdt.Attributes
	runAttrs crdt.Attributes
	// runOpen says a text node is open, runUnits how many UTF-16 units it has been given.
	runOpen  bool
	runUnits int

	// err is the first refusal a read or a hook gave, which ends the walk.
	err error
	// child is the one closure every fragment hands EachChild, made once for the whole walk: it
	// holds no state of its own, so the walk's recursion reuses it.
	child func(index int, node crdt.XMLNode) bool
}

// fragment walks frag's children, which are a document's top-level nodes, from position 0.
func (w *liveWalk) fragment(frag *crdt.YXmlFragment) error {
	w.prepare()
	w.children(frag)
	return w.err
}

// prepare readies the walk's reused state. A walk is run once.
func (w *liveWalk) prepare() {
	w.current = crdt.Attributes{}
	w.runAttrs = crdt.Attributes{}
	w.child = func(_ int, node crdt.XMLNode) bool {
		switch child := node.(type) {
		case *crdt.YXmlElement:
			w.err = w.element(child)
		case *crdt.YXmlText:
			w.err = w.text(child)
		default:
			w.err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, node)
		}
		return w.err == nil && !w.stop
	}
}

func (w *liveWalk) children(frag *crdt.YXmlFragment) {
	frag.EachChild(w.child)
}

// element walks one element and answers once the walk has left it.
func (w *liveWalk) element(e *crdt.YXmlElement) error {
	start := w.pos
	if w.enterElement != nil {
		if err := w.enterElement(e, start); err != nil {
			return err
		}
		if w.stop {
			return nil
		}
	}
	if isLeafNodeType(e.NodeName) {
		if w.intoLeaves {
			w.inLeaf++
			w.children(&e.YXmlFragment)
			w.inLeaf--
			if w.err != nil {
				return w.err
			}
		}
		// A leaf takes one position whatever it holds, as a position walk counts it.
		w.pos = start + 1
	} else {
		w.pos++
		w.children(&e.YXmlFragment)
		if w.err != nil {
			return w.err
		}
		w.pos++
	}
	if w.stop || w.leaveElement == nil {
		return nil
	}
	return w.leaveElement(e, start, w.pos)
}

// text walks one text's items, reporting the nodes a read makes of them. It is readUnsharedText's
// loop (read.go) with its state - the run open, its attribute snapshot, attrsDirty and the live
// attribute set - reporting each node rather than building it, so the first node it refuses is the
// node that reader refuses.
func (w *liveWalk) text(t *crdt.YXmlText) error {
	clear(w.current)
	w.runOpen, w.runUnits = false, 0
	attrsDirty := false
	for item := yTextStart(t); item != nil; item = item.Right {
		if w.stop {
			return nil
		}
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			switch {
			case !w.runOpen:
				copyYAttributes(w.runAttrs, w.current)
			case attrsDirty && !sameYAttributes(w.current, w.runAttrs):
				if err := w.closeRun(); err != nil {
					return err
				}
				if w.stop {
					return nil
				}
				copyYAttributes(w.runAttrs, w.current)
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if !w.runOpen {
				w.runOpen = true
				if w.openTextNode != nil {
					if err := w.openTextNode(w.pos, w.runAttrs); err != nil {
						return err
					}
					if w.stop {
						return nil
					}
				}
			}
			if w.textChunk != nil {
				if err := w.textChunk(content.Str); err != nil {
					return err
				}
				if w.stop {
					return nil
				}
			}
			w.runUnits += len16(content.Str)
		case *crdt.ContentEmbed:
			if err := w.closeRun(); err != nil {
				return err
			}
			if w.stop {
				return nil
			}
			embedded, ok := content.Val.(string)
			if !ok {
				return fmt.Errorf("%w: unsupported yjs text embed %T", ErrSchema, content.Val)
			}
			if err := w.embed(embedded); err != nil {
				return err
			}
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(w.current, content.Key)
			} else {
				w.current[content.Key] = content.Val
			}
			attrsDirty = true
		}
	}
	return w.closeRun()
}

// embed reports the node a string embed makes: its own node, never joined to a neighbour, carrying
// the live attribute set, and an empty node where the string is empty.
func (w *liveWalk) embed(embedded string) error {
	end := w.pos + len16(embedded)
	if w.openTextNode != nil {
		if err := w.openTextNode(w.pos, w.current); err != nil {
			return err
		}
		if w.stop {
			w.pos = end
			return nil
		}
	}
	if embedded != "" && w.textChunk != nil {
		if err := w.textChunk(embedded); err != nil {
			return err
		}
		if w.stop {
			w.pos = end
			return nil
		}
	}
	if w.closeTextNode != nil {
		if err := w.closeTextNode(w.pos, end); err != nil {
			return err
		}
	}
	w.pos = end
	return nil
}

// closeRun ends the text node open, if any: a run with no text makes no node, so nothing is
// reported for it.
func (w *liveWalk) closeRun() error {
	if !w.runOpen {
		return nil
	}
	start, end := w.pos, w.pos+w.runUnits
	w.runOpen, w.runUnits = false, 0
	w.pos = end
	if w.closeTextNode == nil {
		return nil
	}
	return w.closeTextNode(start, end)
}

// copyYAttributes leaves dst holding src's entries alone, reusing dst's own storage, where
// cloneYAttributes makes a map.
func copyYAttributes(dst, src crdt.Attributes) {
	clear(dst)
	for key, value := range src {
		dst[key] = value
	}
}

// sameYAttributes reports whether two live attribute sets hold the same values, as
// readUnsharedText compares a run's snapshot with the set a later string stands in: each value by
// reflect.DeepEqual, so a NaN never matches itself and never joins two runs.
func sameYAttributes(left, right crdt.Attributes) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if other, ok := right[key]; !ok || !reflect.DeepEqual(value, other) {
			return false
		}
	}
	return true
}

// markupOfYAttributes is the inline markup a text node carrying the live attribute set attrs has,
// the markup nodeInlineMarkup reads from the marks that set makes.
func markupOfYAttributes(attrs crdt.Attributes) inlineMarkup {
	var markup inlineMarkup
	for name := range attrs {
		switch yattrToMarkName(name) {
		case "inlineCode":
			markup |= inlineMarkupCode
		case "strong":
			markup |= inlineMarkupStrong
		case "emphasis":
			markup |= inlineMarkupEmphasis
		case "link":
			markup |= inlineMarkupLink
		}
	}
	return markup
}

// marksOfYAttributes appends to dst the marks a text node carrying the live attribute set attrs
// has, as deltaTextNode reads them: each attribute one mark of the type its key names, in the
// order sortMarks puts them. The marks' attributes are the document's own values, which a caller
// that keeps one copies (ownedValue).
func marksOfYAttributes(dst []Mark, attrs crdt.Attributes) ([]Mark, error) {
	for name, raw := range attrs {
		marked, err := attrsFromY(raw)
		if err != nil {
			return dst, fmt.Errorf("%w: mark %q attributes: %v", ErrSchema, name, err)
		}
		dst = append(dst, Mark{Type: yattrToMarkName(name), Attrs: marked})
	}
	sortMarks(dst)
	return dst, nil
}

// ownedAttrs is attrs with every map and slice in it copied (ownedValue), for a caller that keeps
// it past the transaction that read it.
func ownedAttrs(attrs Attrs) Attrs {
	if attrs == nil {
		return nil
	}
	owned, _ := attrsFromY(ownedValue(map[string]any(attrs)))
	return owned
}
