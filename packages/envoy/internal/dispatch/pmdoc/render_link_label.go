package pmdoc

import "slices"

// labelBalance is what a label's brackets decide on (labelBrackets) of a stretch of its text: under
// each rule, the bracket depth the stretch ends at and the least depth it reaches, so the balance of
// a label from any node on is that node's joined with the next node's (then).
type labelBalance struct {
	depth, least [2]int
}

// The two rules: a `[` the paragraph rule escapes (linkOpener) counts as written, or does not.
const (
	bracketsAsWritten = iota
	bracketsAsParagraph
)

func (b *labelBalance) step(written, paragraph int) {
	for rule, delta := range [2]int{written, paragraph} {
		b.depth[rule] += delta
		b.least[rule] = min(b.least[rule], b.depth[rule])
	}
}

func (b labelBalance) then(next labelBalance) labelBalance {
	for rule := range b.depth {
		b.least[rule] = min(b.least[rule], b.depth[rule]+next.least[rule])
		b.depth[rule] += next.depth[rule]
	}
	return b
}

// brackets is the label's brackets: written as they stand where they balance and nest so, else
// as the paragraph rule writes them where they balance so, else each escaped. That order keeps
// stored markdown stable: a label that balances as written, or as the paragraph rule writes it,
// reads back and is written with the same bytes again.
func (b labelBalance) brackets() labelBrackets {
	switch {
	case b.balances(bracketsAsWritten):
		return labelBracketsWritten
	case b.balances(bracketsAsParagraph):
		return labelBracketsParagraph
	default:
		return labelBracketsEscaped
	}
}

func (b labelBalance) balances(rule int) bool {
	return b.least[rule] >= 0 && b.depth[rule] == 0
}

// textLabelBalance is the balance of one text node's part of a label. Each `[` the paragraph rule
// would escape, judged inside the node as the writer judges it, counts only as written; a NUL
// counts the same, as it always has.
func textLabelBalance(text string) labelBalance {
	var balance labelBalance
	scan := newForwardScan(text)
	for offset := range len(text) {
		switch text[offset] {
		case '[':
			if linkOpener(text, offset, scan) {
				balance.step(1, 0)
			} else {
				balance.step(1, 1)
			}
		case 0:
			balance.step(1, 0)
		case ']':
			balance.step(-1, -1)
		}
	}
	return balance
}

// linkLabels holds the balances of the last label a run opened a link on (labelBrackets): for
// each node from the label's first, the balance of the label from that node on.
type linkLabels struct {
	from     int
	link     Mark
	balances []labelBalance
}

// labelBrackets is the brackets of the label link opens before nodes[index]: that node and every
// text node after it whose outermost visible mark is link, less their code spans, which bind
// tighter than the label's brackets and whose text is never escaped anyway. A link that does not
// label nodes[index] opens an empty label, which balances as written. A run opens marks in node
// order, so a link opened again at a later node of the same label reads the balances the label's
// first opener computed, and each label is read once.
func (l *linkLabels) labelBrackets(nodes []*Node, index int, link Mark) labelBrackets {
	if index < l.from || index >= l.from+len(l.balances) || !sameMark(l.link, link) {
		end := index
		for end < len(nodes) && labelsNode(nodes[end], link) {
			end++
		}
		if end == index {
			return labelBracketsWritten
		}
		l.from, l.link = index, link
		l.balances = slices.Grow(l.balances[:0], end-index)[:end-index]
		for at := end - 1; at >= index; at-- {
			balance := labelBalance{}
			if !HasMark(nodes[at], "inlineCode") {
				balance = textLabelBalance(nodes[at].Text)
			}
			if at+1 < end {
				balance = balance.then(l.balances[at+1-index])
			}
			l.balances[at-index] = balance
		}
	}
	return l.balances[index-l.from].brackets()
}

// labelsNode reports whether link, opened before node, labels node: its outermost visible mark.
func labelsNode(node *Node, link Mark) bool {
	if node.Type != "text" {
		return false
	}
	marks := visibleMarks(node.Marks)
	return len(marks) > 0 && sameMark(marks[0], link)
}
