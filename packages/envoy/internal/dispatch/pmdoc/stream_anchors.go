package pmdoc

import "github.com/reearth/ygo/crdt"

type anchorQuotes struct {
	wanted     map[MarkRef]*markSearch
	types      map[string]struct{}
	open       []*markSearch
	unfinished int
	run        int
	block      int
}

func newAnchorQuotes(keys []MarkRef) *anchorQuotes {
	quotes := &anchorQuotes{wanted: make(map[MarkRef]*markSearch, len(keys)), types: make(map[string]struct{})}
	for _, key := range keys {
		if _, ok := quotes.wanted[key]; !ok {
			quotes.wanted[key] = &markSearch{}
		}
		quotes.types[key.Type] = struct{}{}
	}
	quotes.unfinished = len(quotes.wanted)
	return quotes
}

func (a *anchorQuotes) carriesWantedType(attrs crdt.Attributes) (bool, error) {
	carries := false
	for name, raw := range attrs {
		if _, ok := rawMarkAttrs(raw); !ok {
			return false, markAttrsRefusal(name, raw)
		}
		if _, ok := a.types[yattrToMarkName(name)]; ok {
			carries = true
		}
	}
	return carries, nil
}

func (a *anchorQuotes) wants(marks []Mark) bool {
	for _, mark := range marks {
		id, ok := mark.Attrs.ID().Get()
		if !ok {
			continue
		}
		if search := a.wanted[MarkRef{Type: mark.Type, ID: id}]; search != nil && search.state != markClosed {
			return true
		}
	}
	return false
}

func (a *anchorQuotes) node(value string, pos, end int, marks []Mark) {
	a.run++
	for _, mark := range marks {
		id, ok := mark.Attrs.ID().Get()
		if !ok {
			continue
		}
		search := a.wanted[MarkRef{Type: mark.Type, ID: id}]
		if search == nil || search.run == a.run || search.state == markClosed {
			continue
		}
		search.run = a.run
		if search.state == markOutside {
			search.state = markOpen
			search.last, search.block = -1, a.block
			search.found = MarkFound{Range: Range{From: pos, To: pos}, Attrs: cloneMarkAttrs(mark.Attrs)}
			a.open = append(a.open, search)
		}
		search.add(value, pos, end, a.block)
	}
	kept := a.open[:0]
	for _, search := range a.open {
		if search.run == a.run {
			kept = append(kept, search)
			continue
		}
		search.close()
		search.state = markClosed
		a.unfinished--
	}
	clear(a.open[len(kept):])
	a.open = kept
}

func (a *anchorQuotes) element(name string) {
	if isTextblock(name) {
		a.block++
	}
}

func (a *anchorQuotes) fromNode(block *Node, at int) {
	walk(block, func(node *Node, _ []int, pos, end int) bool {
		a.element(node.Type)
		if node.Type != "text" {
			return true
		}
		a.node(node.Text, pos+at, end+at, node.Marks)
		return !a.finished()
	})
}

func (a *anchorQuotes) finished() bool { return a.unfinished == 0 }

func (a *anchorQuotes) found() map[MarkRef]MarkFound {
	for _, search := range a.open {
		search.close()
	}
	a.open = nil
	found := make(map[MarkRef]MarkFound, len(a.wanted))
	for key, search := range a.wanted {
		if len(search.places) > 0 {
			found[key] = search.places[0]
		}
	}
	return found
}
