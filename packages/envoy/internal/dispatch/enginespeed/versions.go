package main

import (
	"bufio"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type version struct {
	Doc  int    `json:"doc"`
	Edit bool   `json:"edit"`
	Text string `json:"text"`
}

type blockChange struct {
	doc      int
	edit     bool
	alone    bool
	was, is  *pmdoc.Node
	old, new string
	size     int
}

// realChange is one block that differs between two stored versions of a document, in the older one.
type realChange struct {
	blockChange
	stored *subject
	block  int
}

// counted answers the changes that a document is judged on: those of just one block that its edits
// made, or else each block that any version changed, by itself.
func (h *history) counted() (changes []realChange, alone bool) {
	for _, ch := range h.changes {
		if ch.edit && ch.alone {
			changes = append(changes, ch)
		}
	}
	if len(changes) > 0 {
		return changes, true
	}
	return h.changes, false
}

type history struct {
	doc      int
	versions int
	bytes    int
	same     int
	unread   int
	several  int
	sizes    []int
	changes  []realChange
	last     *subject
	lastEdit bool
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
	edit := h.lastEdit
	h.lastEdit = v.Edit
	if h.last == nil {
		got := goReader{}.read(v.Text, newClock())
		if got.err != nil {
			h.unread++
			return
		}
		h.last = subjectFrom(got.blocks, got.texts)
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
	type group struct{ old, new []int }
	var groups []group
	at := 0
	open := group{}
	flush := func(until int) {
		for ; at < until; at++ {
			open.old = append(open.old, at)
		}
		if len(open.old)+len(open.new) > 0 {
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
		open.new = append(open.new, index)
	}
	flush(len(h.last.tree.Children))
	change := func(newer, older int, alone bool) {
		h.changes = append(h.changes, realChange{blockChange{
			doc: v.Doc, edit: edit, alone: alone, was: next.tree.Children[older], is: h.last.tree.Children[newer],
			old: next.text(older), new: h.last.text(newer), size: len(v.Text),
		}, next, older})
	}
	switch {
	case len(groups) == 0:
		h.same++
	case len(groups) == 1 && len(groups[0].old) == 1 && len(groups[0].new) == 1:
		change(groups[0].old[0], groups[0].new[0], true)
	default:
		h.several++
		for _, one := range groups {
			if len(one.old) == len(one.new) {
				for index := range one.old {
					change(one.old[index], one.new[index], false)
				}
			}
		}
	}
	h.last = next
}

func readHistories(from io.Reader) []*history {
	byDoc := map[int]*history{}
	var out []*history
	next := versionsOf(from)
	for {
		v, ok := next()
		if !ok {
			return out
		}
		h := byDoc[v.Doc]
		if h == nil {
			h = &history{doc: v.Doc}
			byDoc[v.Doc] = h
			out = append(out, h)
		}
		h.add(v)
	}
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
