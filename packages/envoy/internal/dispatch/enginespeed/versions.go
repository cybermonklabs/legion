package main

import (
	"bufio"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type version struct {
	Doc    int    `json:"doc"`
	Number int    `json:"number"`
	Text   string `json:"text"`
	// Spelling is given before the versions, in place of a version.
	Spelling *spelling `json:"spelling,omitempty"`
}

type blockChange struct {
	doc      int
	alone    bool
	was, is  *pmdoc.Node
	old, new string
	size     int
}

// choose prints the running numbers of the versions that a document is judged on: the newest that
// changed just one block, or else the newest of all.
func choose(from io.Reader, every bool) {
	next := versionsOf(from)
	byDoc := map[int]*history{}
	var order []*history
	for {
		v, ok := next()
		if !ok {
			break
		}
		h := byDoc[v.Doc]
		if h == nil {
			h = &history{doc: v.Doc}
			byDoc[v.Doc] = h
			order = append(order, h)
		}
		if len(h.picked) < chosen {
			h.add(v)
			h.changes = nil
		}
	}
	for _, h := range order {
		if every {
			h.picked = nil
		}
		alone := len(h.picked) > 0
		if !alone {
			for number := range min(chosen, h.versions-1) {
				h.picked = append(h.picked, number)
			}
		}
		for _, number := range h.picked {
			tell("CHOSEN", field{"doc", h.doc}, field{"version", number})
		}
		tell("CHOICE", field{"doc", h.doc}, field{"alone", alone}, field{"chosen", len(h.picked)}, field{"looked_at", h.versions}, field{"unread", h.unread}, field{"same", h.same}, field{"several_blocks", h.several})
	}
}

// realChange is one block that differs between two stored versions of a document, in the older one.
type realChange struct {
	blockChange
	stored *subject
	block  int
	// goSpelled says that the stored text of the block is the Go copy's, which the engine writes
	// otherwise.
	goSpelled bool
	// goWrote says that the stored text of the block is the Go copy's.
	goWrote bool
}

// counted answers the changes that a document is judged on: those of versions that changed just one
// block, or else each block that any version changed, by itself.
func (h *history) counted() (changes []realChange, alone bool) {
	for _, ch := range h.changes {
		if ch.alone {
			changes = append(changes, ch)
		}
	}
	if len(changes) > 0 {
		return changes, true
	}
	return h.changes, false
}

// chosen is how many versions of a document are judged.
const chosen = 50

type history struct {
	doc        int
	versions   int
	bytes      int
	same       int
	unread     int
	several    int
	sizes      []int
	sameText   int
	changes    []realChange
	last       *subject
	newest     *subject
	respelled  bool
	lastNumber int
	picked     []int
	every      bool
	pairs      []pair
}

// group is the numbers of blocks that the newer of two versions has in place of some of the older's.
type group struct{ newer, older []int }

// pair is two versions that follow one another, with all that differs between them.
type pair struct {
	older, newer *subject
	groups       []group
}

func subjectFrom(blocks []*pmdoc.Node, texts []string) *subject {
	s := &subject{tree: &pmdoc.Node{Type: "doc", Children: blocks}}
	var out strings.Builder
	for index, block := range texts {
		if index > 0 {
			out.WriteString("\n\n")
		}
		s.tops = append(s.tops, span{out.Len(), out.Len() + len(block)})
		out.WriteString(block)
	}
	out.WriteString("\n")
	s.rendered = &pmdoc.RenderedDocument{Tree: s.tree, Markdown: out.String()}
	s.index()
	return s
}

// add takes the next older version.
func (h *history) add(v version) {
	h.versions++
	h.bytes = max(h.bytes, len(v.Text))
	newer := h.lastNumber
	h.lastNumber = v.Number
	if h.last == nil {
		got := goReader{}.read(v.Text, newClock())
		if got.err != nil {
			h.unread++
			return
		}
		h.last = subjectFrom(got.blocks, got.texts)
		if h.newest == nil {
			h.newest = h.last
		}
		return
	}
	got := h.last.uploadParts(goReader{}, v.Text, largeNeighbour, "", newClock())
	if got.err != nil {
		h.unread++
		h.last = nil
		return
	}
	next := subjectFrom(got.blocks, got.texts)
	held := map[*pmdoc.Node]int{}
	for index, block := range h.last.tree.Children {
		held[block] = index
	}
	var groups []group
	at := 0
	open := group{}
	flush := func(until int) {
		for ; at < until; at++ {
			open.newer = append(open.newer, at)
		}
		if len(open.newer)+len(open.older) > 0 {
			groups = append(groups, open)
		}
		open = group{}
	}
	for index, block := range next.tree.Children {
		place, kept := held[block]
		if !kept && got.whole != "" && at < len(h.last.tree.Children) {
			for ahead := at; ahead < min(at+3, len(h.last.tree.Children)); ahead++ {
				if h.last.tree.Children[ahead].Equal(block) {
					place, kept = ahead, true
					next.tree.Children[index] = h.last.tree.Children[ahead]
					break
				}
			}
		}
		if kept && place >= at {
			flush(place)
			at = place + 1
			continue
		}
		open.older = append(open.older, index)
	}
	flush(len(h.last.tree.Children))
	change := func(newer, older int, alone bool) {
		if next.text(older) == h.last.text(newer) {
			h.sameText++
			return
		}
		h.changes = append(h.changes, realChange{blockChange: blockChange{
			doc: v.Doc, alone: alone, was: next.tree.Children[older], is: h.last.tree.Children[newer],
			old: next.text(older), new: h.last.text(newer), size: len(v.Text),
		}, stored: next, block: older})
	}
	if v.Number != newer+1 {
		h.last = next
		return
	}
	if h.every {
		h.pairs = append(h.pairs, pair{next, h.last, groups})
	}
	switch {
	case len(groups) == 0:
		h.same++
	case len(groups) == 1 && len(groups[0].newer) == 1 && len(groups[0].older) == 1:
		before := len(h.changes)
		change(groups[0].newer[0], groups[0].older[0], true)
		if len(h.changes) > before {
			h.picked = append(h.picked, newer)
		}
	default:
		h.several++
		for _, one := range groups {
			if len(one.newer) == len(one.older) {
				for index := range one.newer {
					change(one.newer[index], one.older[index], false)
				}
			}
		}
	}
	h.last = next
}

func readHistories(from io.Reader, every bool) ([]*history, map[string]spelling) {
	given := map[string]spelling{}
	byDoc := map[int]*history{}
	var out []*history
	next := versionsOf(from)
	for {
		v, ok := next()
		if !ok {
			return out, given
		}
		if v.Spelling != nil {
			given[v.Spelling.Key] = *v.Spelling
			continue
		}
		h := byDoc[v.Doc]
		if h == nil {
			h = &history{doc: v.Doc, every: every}
			byDoc[v.Doc] = h
			out = append(out, h)
		}
		h.add(v)
	}
}

// tellSize prints how many lines a text has, and how many elements Dispatch counts in it.
func tellSize(v version) {
	size := pmdoc.MeasureDocument(v.Text)
	lines := strings.Count(v.Text, "\n")
	tell("SIZE", field{"doc", v.Doc}, field{"bytes", size.Bytes}, field{"lines", lines}, field{"elements", size.Elements}, field{"both", lines + size.Elements}, field{"counted", size.Counted})
}

func versionsOf(from io.Reader) func() (version, bool) {
	in := bufio.NewReaderSize(from, 1<<20)
	return func() (version, bool) {
		for {
			line, err := in.ReadBytes('\n')
			if len(line) > 1 {
				return decodeVersion(line), true
			}
			if err == io.EOF {
				return version{}, false
			}
			check(err)
		}
	}
}
