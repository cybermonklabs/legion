package editgen

import (
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Decision is what a person makes of the suggestion whose mark has the id Mark: Op is accept or reject,
// and With is the text that an accepted one writes.
type Decision struct {
	Op   string `json:"op"`
	Mark string `json:"mark"`
	With string `json:"with,omitempty"`
}

type writtenIn struct{ textblock, table, typed *pmdoc.Node }

const farthest = 40

// Suggestion is doc with one more suggestion, and a decision on it: to accept it, or to reject what it
// inserts. Its shape is the operation and where the text of the suggestion stands, such as
// reject:tables. It is nil where doc has no text for a suggestion.
func (g *Gen) Suggestion(doc *pmdoc.Node) (marked *pmdoc.Node, decision Decision, shape string) {
	decision = Decision{Op: g.one("accept", "reject"), Mark: "decided"}
	kind := "insert"
	if decision.Op == "accept" {
		if kind = g.one("replace", "replace", "delete"); kind == "replace" {
			decision.With = g.replacement(doc)
		}
	}
	mark := pmdoc.Mark{Type: "proofSuggestion", Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
		ID: pmdoc.Some(decision.Mark), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(kind), Content: pmdoc.Some(decision.With),
	}}}
	for range 20 {
		tree := doc.Clone()
		where := g.one("block", "block", "blocks", "blocks", "tables", "typed", "places")
		switch {
		case where == "places" && decision.Op == "accept":
			continue
		case where == "tables":
			g.add(tree, g.filled(g.one(tableBlocks...))+g.one("\n\n", "\n\none\n\n")+g.filled(g.one(tableBlocks...)))
		case where == "typed":
			g.add(tree, g.filled(g.one(typedBlocks...)))
		}
		if !g.suggested(tree, where, mark) {
			continue
		}
		if _, err := pmdoc.ValidateDocument(tree, "a document with a suggestion"); err == nil {
			return tree, decision, decision.Op + ":" + where
		}
	}
	return nil, Decision{}, ""
}

func (g *Gen) add(doc *pmdoc.Node, text string) {
	added, err := pmdoc.ParseWithBlockIDs(text, g.id)
	if err != nil {
		panic(err)
	}
	doc.Children = slices.Insert(doc.Children, g.IntN(len(doc.Children)+1), added.Children...)
}

func (g *Gen) suggested(doc *pmdoc.Node, where string, mark pmdoc.Mark) bool {
	holders := textblocksOf(doc, writtenIn{})
	places, apart := 1, func(one, other writtenIn) bool { return one.textblock == other.textblock }
	switch where {
	case "blocks":
		apart = func(one, other writtenIn) bool { return one.textblock != other.textblock }
	case "tables":
		apart = func(one, other writtenIn) bool {
			return one.table != nil && other.table != nil && one.table != other.table
		}
	case "typed":
		apart = func(one, other writtenIn) bool { return one.typed != other.typed }
	case "places":
		places = 2 + g.IntN(2)
	}
	var pairs [][2]int
	for first := range holders {
		for last := first; last < len(holders) && last-first <= farthest; last++ {
			if apart(holders[first], holders[last]) {
				pairs = append(pairs, [2]int{first, last})
			}
		}
	}
	if len(pairs) < places {
		return false
	}
	for range places {
		at := g.IntN(len(pairs))
		g.mark(holders[pairs[at][0]:pairs[at][1]+1], mark)
		pairs = slices.Delete(pairs, at, at+1)
	}
	return true
}

func (g *Gen) mark(holders []writtenIn, mark pmdoc.Mark) {
	last := len(holders) - 1
	from, to := 0, lengthOf(holders[last].textblock)
	if g.oneIn(2) {
		from = g.IntN(lengthOf(holders[0].textblock))
	}
	if g.oneIn(2) {
		to = 1 + g.IntN(to)
	}
	if last == 0 && from >= to {
		from = 0
	}
	for index, holder := range holders {
		starts, ends := 0, lengthOf(holder.textblock)
		if index == 0 {
			starts = from
		}
		if index == last {
			ends = to
		}
		markText(holder.textblock, starts, ends, mark)
	}
}

func markText(textblock *pmdoc.Node, from, to int, mark pmdoc.Mark) {
	var children []*pmdoc.Node
	for _, child := range textblock.Children {
		length := utf8.RuneCountInString(child.Text)
		starts, ends := min(max(from, 0), length), min(max(to, 0), length)
		if child.Type == "text" && starts < ends {
			children = append(children, markedPart(child, starts, ends, mark)...)
		} else {
			children = append(children, child)
		}
		from, to = from-length, to-length
	}
	textblock.Children = children
}

func lengthOf(textblock *pmdoc.Node) int {
	length := 0
	for _, child := range textblock.Children {
		length += utf8.RuneCountInString(child.Text)
	}
	return length
}

func textblocksOf(node *pmdoc.Node, in writtenIn) []writtenIn {
	switch {
	case node.Type == "table":
		in.table = node
	case pmdoc.IsTypedBlock(node.Type):
		in.typed = node
	case node.Type == "code_block":
		return nil
	}
	if lengthOf(node) > 0 {
		in.textblock = node
		return []writtenIn{in}
	}
	var found []writtenIn
	for _, child := range node.Children {
		found = append(found, textblocksOf(child, in)...)
	}
	return found
}
