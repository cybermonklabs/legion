package pmdoc

import (
	"cmp"
	"slices"
)

// markOrder is the order writeInlineNodes opens a text's marks in, after those written open before
// it that the text shares from the outermost.
type markOrder int

const (
	marksAsWritten markOrder = iota
	// marksKeptOpen: keepingOpen.
	marksKeptOpen
	// marksByReach: byReach.
	marksByReach
	// marksReopened: reopening.
	marksReopened
	// marksLinksInside: linksInside.
	marksLinksInside
)

// orderMarks orders next, the marks the text nodes[index] is written under, and returns it with
// following, the marks of the text after it (empty after the last), ordered as spelling.order
// orders a run's marks (markOrder). In a formula attention writing, marksAsWritten keeps the
// already-open marks in their order (continuingMarks); elsewhere it leaves the written order.
// marksKeptOpen keeps the marks written open before a text open around it, then opens the marks
// the next text still carries (keepingOpen). marksByReach also keeps them open, then opens
// outermost the mark the texts after it carry furthest (byReach). marksReopened closes the marks a
// text shares with the one before and opens them again inside its new ones (reopening).
// marksLinksInside, which only a formula attention writing takes, orders the marks as
// marksAsWritten does there, from base, the previous text's marks in that order, and then writes a
// link's mark inside the others (linksInside): the browser editor lifts each attention run out of
// a link label of its base writing, so which marks continue is decided before any link moves.
// nextBase is the text's marks in that base order, the next text's base. following is ordered with
// next as the marks written open before it, so next is ordered first, and each order moves a code
// span's mark innermost itself (codeInnermost), since the ordering after it reads its result that
// way.
func (r *renderer) orderMarks(active, base, next []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling, formulaAttention bool) ([]Mark, []Mark, []Mark) {
	var following []Mark
	if index+1 < len(nodes) {
		following = r.spelledMarks(nodes[index+1], escapePipes, wwwBare, spelling)
	}
	switch spelling.order {
	case marksAsWritten:
		if formulaAttention {
			next = continuingMarks(active, next)
			following = continuingMarks(next, following)
		}
	case marksKeptOpen:
		next = keepingOpen(active, next, following)
		if index+1 < len(nodes) {
			var after []Mark
			if index+2 < len(nodes) {
				after = r.spelledMarks(nodes[index+2], escapePipes, wwwBare, spelling)
			}
			following = keepingOpen(next, following, after)
		}
	case marksByReach:
		next = r.byReach(active, next, nodes, index, escapePipes, wwwBare, spelling)
		if index+1 < len(nodes) {
			following = r.byReach(next, following, nodes, index+1, escapePipes, wwwBare, spelling)
		}
	case marksReopened:
		next = reopening(active, next)
		following = reopening(next, following)
	case marksLinksInside:
		next = continuingMarks(base, next)
		following = continuingMarks(next, following)
		nextBase := slices.Clone(next)
		return linksInside(next), linksInside(following), nextBase
	}
	return next, following, next
}

// linksInside reorders marks in place, a list the caller owns (spelledMarks clones each node's),
// moving a link's mark inside every strong, emphasis and strikethrough mark, still outside a code
// span's: a run of those marks inside a link label is then written outside the label, the link
// split at the run's edges into links of the same destination and title (inlineWithEscapes).
func linksInside(marks []Mark) []Mark {
	at := slices.IndexFunc(marks, func(mark Mark) bool { return mark.Type == "link" })
	if at < 0 {
		return marks
	}
	end := len(marks)
	if marks[end-1].Type == "inlineCode" {
		end--
	}
	link := marks[at]
	copy(marks[at:end-1], marks[at+1:end])
	marks[end-1] = link
	return marks
}

// continuingMarks orders marks, the marks a text of a formula attention writing is written under,
// in place as the browser editor's serializer (Milkdown's SerializerState) orders them, since
// closing attention before a new link or mark can give another valid writing: the longest run of
// active, the marks written open before it, from the outermost, whose every mark the text carries
// stays open outside the rest, but for a code span's mark, which Milkdown carries across no node;
// the marks the text opens follow in editorMarkRank's order. An open mark the writer spells with
// `_` (withAttentionMarkers) is the text's mark as the node holds it.
func continuingMarks(active, marks []Mark) []Mark {
	kept := 0
	for _, open := range active {
		if written, ok := open.Attrs.Core.(underscoreMarker); ok {
			open.Attrs.Core = written.core
		}
		at := slices.IndexFunc(marks[kept:], func(next Mark) bool { return sameMark(open, next) })
		if open.Type == "inlineCode" || at < 0 {
			break
		}
		at += kept
		carried := marks[at]
		copy(marks[kept+1:at+1], marks[kept:at])
		marks[kept] = carried
		kept++
	}
	slices.SortStableFunc(marks[kept:], func(a, b Mark) int {
		return cmp.Compare(editorMarkRank(a.Type), editorMarkRank(b.Type))
	})
	return marks
}

// editorMarkRank is renderMarkRank with emphasis before strong: Milkdown opens marks of one
// priority in the order of the editor's schema, which registers emphasis first.
func editorMarkRank(markType string) int {
	switch markType {
	case "emphasis":
		return 1
	case "strong":
		return 2
	}
	return renderMarkRank(markType)
}

// keepingOpen orders marks, the marks a text is written under, so that no mark it or the text
// after it still carries is closed and opened again between them: the longest run of active, the
// marks written open before it, from the outermost, whose every mark it carries comes first, as
// active holds them; then its other marks that following, the next text's marks, carries; then
// the rest, each group in its written order, opened inside the one before; and a code span's
// mark, whose span holds no syntax, innermost (codeInnermost).
func keepingOpen(active, marks, following []Mark) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	for _, carried := range []bool{true, false} {
		for _, mark := range marks {
			if !containsSameMark(active[:kept], mark) && containsSameMark(following, mark) == carried {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

func sharedOpenMarks(active, marks []Mark) int {
	kept := 0
	for kept < len(active) && containsSameMark(marks, active[kept]) {
		kept++
	}
	return kept
}

// byReach orders marks, the marks nodes[index] is written under in spelling, so that a mark the
// texts after it carry further is opened outside one they carry less far, and is not closed and
// opened again where the nearer one ends (`***a**b*`, never `***a****b*`): the longest run of
// active, the marks written open before it, from the outermost, whose every mark it carries comes
// first, as active holds them; then its other marks, the one carried over the most texts in a row
// outermost, ties in their written order; and a code span's mark innermost (codeInnermost).
func (r *renderer) byReach(active, marks []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	type reach struct {
		mark  Mark
		texts int
	}
	rest := make([]reach, 0, len(marks))
	for _, mark := range marks {
		if !containsSameMark(active[:kept], mark) {
			rest = append(rest, reach{mark: mark, texts: 1})
		}
	}
	for texts, reaching := 1, len(rest); reaching > 0 && index+texts < len(nodes); texts++ {
		later := r.spelledMarks(nodes[index+texts], escapePipes, wwwBare, spelling)
		reaching = 0
		for at := range rest {
			if rest[at].texts == texts && containsSameMark(later, rest[at].mark) {
				rest[at].texts++
				reaching++
			}
		}
	}
	slices.SortStableFunc(rest, func(a, b reach) int { return cmp.Compare(b.texts, a.texts) })
	for _, carried := range rest {
		ordered = append(ordered, carried.mark)
	}
	return codeInnermost(ordered)
}

// reopening orders marks, the marks a text is written under, so that none of active, the marks
// written open before it, stays open around a mark the text opens: the marks active does not hold
// come first, then those it holds, each group in its written order, and a code span's mark
// innermost (codeInnermost). A mark both texts carry is then closed and opened again inside the
// new ones (`*a*~~*b*~~`), so that its delimiter run stands beside the new one's rather than a
// letter.
func reopening(active, marks []Mark) []Mark {
	ordered := make([]Mark, 0, len(marks))
	for _, held := range []bool{false, true} {
		for _, mark := range marks {
			if containsSameMark(active, mark) == held {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

// codeInnermost is marks with a code span's mark, if any, moved innermost: a code span holds no
// syntax, so a mark opened inside it would be written as its text.
func codeInnermost(marks []Mark) []Mark {
	for index, mark := range marks {
		if mark.Type == "inlineCode" && index < len(marks)-1 {
			return append(append(marks[:index:index], marks[index+1:]...), mark)
		}
	}
	return marks
}

// nestsMarks reports whether a text among nodes is under more than one mark. keepingOpen orders
// each text's marks, so where every text has one at most, a spelling that keeps marks open writes
// what the same spelling without it does.
func nestsMarks(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		rendered := 0
		for _, mark := range node.Marks {
			if renderedMarkTypes[mark.Type] {
				rendered++
			}
		}
		if rendered > 1 {
			return true
		}
	}
	return false
}
