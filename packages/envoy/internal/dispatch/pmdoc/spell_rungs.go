package pmdoc

import "strings"

// spellRungs is what a render writes otherwise than its first choice, for the nodes Spell stepped
// down their ladders (blockSpeller), each named by the index of the top-level block holding it
// among the blocks written and the text the renderer writes it with: a title with each line break
// as its reference (titles), a code span behind a delimiter of its own (codes), and the level-one
// or level-two heading holding a code span in its other form (headings). A render of a tree as
// given (LossyAsBaseBytes) also reads setext: the code spans holding a line feed that Spell wrote
// faithful, whose heading it writes setext.
type spellRungs struct {
	titles   map[rungKey]bool
	codes    map[rungKey]string
	headings map[rungKey]bool
	setext   map[rungKey]bool
}

type rungKey struct {
	block int
	text  string
}

func (s *spellRungs) titleReferences(block int, title string) bool {
	return s != nil && s.titles[rungKey{block, title}]
}

// codeFence is the delimiter of the code span holding value: its rung's where it took one, and
// otherwise one backtick more than its text's longest run.
func (s *spellRungs) codeFence(block int, value string) string {
	if s != nil {
		if fence, held := s.codes[rungKey{block, value}]; held {
			return fence
		}
	}
	fence := strings.Repeat("`", longestRun(value, '`')+1)
	if len(fence) > 1 {
		spellCopyWork.Add(uint64(len(fence)))
	}
	return fence
}

// otherHeadingForm reports whether heading n, written ATX as its first choice, is written setext
// because a code span in it took its heading's other form.
func (s *spellRungs) otherHeadingForm(block int, n *Node) bool {
	if s == nil || len(s.headings) == 0 {
		return false
	}
	for _, value := range codeRunTexts(n.Children) {
		if s.headings[rungKey{block, value}] {
			return true
		}
	}
	return false
}

// writesSetext reports whether heading n, of level one or two holding a code span's line feed, is
// written setext in a render of the tree as given: where Spell wrote every such code span of it
// faithful, and so setext.
func (s *spellRungs) writesSetext(block int, n *Node) bool {
	if s == nil {
		return false
	}
	for _, value := range codeRunTexts(n.Children) {
		if spellIndexByte(value, '\n') >= 0 && !s.setext[rungKey{block, value}] {
			return false
		}
	}
	return true
}

func (s *spellRungs) add(table *map[rungKey]bool, block int, text string) {
	if *table == nil {
		*table = make(map[rungKey]bool)
	}
	(*table)[rungKey{block, text}] = true
}

// codeRunTexts is the text of each code span of a textblock's inline nodes: each run of code text
// nodes, as the renderer writes one span of it (inlineCodeText).
func codeRunTexts(nodes []*Node) []string {
	var texts []string
	for index := range nodes {
		if !isCodeText(nodes[index]) || index > 0 && isCodeText(nodes[index-1]) {
			continue
		}
		texts = append(texts, inlineCodeText(nodes, index))
	}
	return texts
}
