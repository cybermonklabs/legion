package pmdoc

// anchorQuotes collects, while a streaming pass walks a document's text nodes, what FindMarks
// answers for a set of mark identities: each key's range, the text it covers and the attributes of
// its first run, with a key no run carries absent. It is FindMarks' walk with the pass's text
// nodes in place of a tree's, so the two answer alike, and it reads no block: a write that
// refreshes its open anchors pays only for the text they cover.
type anchorQuotes struct {
	wanted map[MarkRef]*markSearch
	// open are the searches a run carried and the next has not ended yet.
	open []*markSearch
	// unfinished counts the keys no run has ended, which is how a pass knows it needs no more of
	// the document.
	unfinished int
	// run numbers the text nodes, so a run's sweep tells the identities it carries from the open
	// ones it ends.
	run int
}

func newAnchorQuotes(keys []MarkRef) *anchorQuotes {
	quotes := &anchorQuotes{wanted: make(map[MarkRef]*markSearch, len(keys))}
	for _, key := range keys {
		if _, ok := quotes.wanted[key]; !ok {
			quotes.wanted[key] = &markSearch{last: -1}
		}
	}
	quotes.unfinished = len(quotes.wanted)
	return quotes
}

// wants reports whether any of a text node's marks is a key the collector is looking for, which is
// whether the node's text belongs to a quote.
func (a *anchorQuotes) wants(marks []Mark) bool {
	for _, mark := range marks {
		id, ok := mark.Attrs["id"].(string)
		if !ok {
			continue
		}
		if search := a.wanted[MarkRef{Type: mark.Type, ID: id}]; search != nil && search.state != markClosed {
			return true
		}
	}
	return false
}

// node takes one text node of the document, in document order: its text as the node holds it (an
// unwanted node's may be empty, since no quote takes it), its ProseMirror range and its marks.
func (a *anchorQuotes) node(text string, pos, end int, marks []Mark) {
	a.run++
	for _, mark := range marks {
		id, ok := mark.Attrs["id"].(string)
		if !ok {
			continue
		}
		search := a.wanted[MarkRef{Type: mark.Type, ID: id}]
		// A run carrying one identity twice counts once, and its attributes are the first of them.
		if search == nil || search.run == a.run || search.state == markClosed {
			continue
		}
		search.run = a.run
		if search.state == markUnseen {
			search.state = markOpen
			search.found = MarkFound{Range: Range{From: pos, To: pos}, Attrs: ownedAttrs(mark.Attrs)}
			a.open = append(a.open, search)
		}
		search.add(text, pos, end)
	}
	kept := a.open[:0]
	for _, search := range a.open {
		if search.run == a.run {
			kept = append(kept, search)
			continue
		}
		search.close()
		a.unfinished--
	}
	clear(a.open[len(kept):])
	a.open = kept
}

// fromNode takes a block the pass holds as a node rather than as its elements, a touched block,
// whose text nodes stand at at in the document.
func (a *anchorQuotes) fromNode(block *Node, at int) {
	walk(block, func(node *Node, _ []int, pos, end int) bool {
		if node.Type != "text" {
			return true
		}
		a.node(node.Text, pos+at, end+at, node.Marks)
		return !a.finished()
	})
}

// finished reports whether every key the collector was given has been found and ended, so a pass
// that collects nothing else needs no more of the document.
func (a *anchorQuotes) finished() bool {
	return a.unfinished == 0
}

// found is what the collector answers: each key it found with its range, quote and attributes, and
// a key it did not find absent, as FindMarks answers them.
func (a *anchorQuotes) found() map[MarkRef]MarkFound {
	for _, search := range a.open {
		search.close()
	}
	a.open = nil
	found := make(map[MarkRef]MarkFound, len(a.wanted))
	for key, search := range a.wanted {
		if search.state != markUnseen {
			found[key] = search.found
		}
	}
	return found
}
