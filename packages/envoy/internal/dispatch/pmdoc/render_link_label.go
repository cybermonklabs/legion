package pmdoc

// labelBalance is what a label's brackets decide on (labelBrackets) of a stretch of its text: under
// each rule, the bracket depth the stretch ends at and the least depth it reaches. A label is the
// text of every node from its opener that keeps the same link, so a link opened again at each of
// many nodes would read the rest of the label at each; joining the nodes' balances (then) reads
// each node once.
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

// linkLabelSuffixes is, for each text node of nodes, the balance of the label a link opened at it
// holds: that node and every text node after it whose outermost visible mark is the same as its
// own, less their code spans, which bind tighter than the label's brackets and whose text is never
// escaped anyway.
func linkLabelSuffixes(nodes []*Node) []labelBalance {
	suffixes := make([]labelBalance, len(nodes))
	var after *Mark
	for index := len(nodes) - 1; index >= 0; index-- {
		node := nodes[index]
		var outermost *Mark
		if node.Type == "text" {
			if marks := visibleMarks(node.Marks); len(marks) > 0 {
				outermost = &marks[0]
			}
		}
		if outermost == nil {
			after = nil
			continue
		}
		if !HasMark(node, "inlineCode") {
			suffixes[index] = textLabelBalance(node.Text)
		}
		if after != nil && sameMark(*after, *outermost) {
			suffixes[index] = suffixes[index].then(suffixes[index+1])
		}
		after = outermost
	}
	return suffixes
}

// labelsNode reports whether link, opened before node, labels node: its outermost visible mark.
// A link that does not opens an empty label, which balances as written.
func labelsNode(node *Node, link Mark) bool {
	if node.Type != "text" {
		return false
	}
	marks := visibleMarks(node.Marks)
	return len(marks) > 0 && sameMark(marks[0], link)
}
