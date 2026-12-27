package pmdoc

import "strings"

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

func (s *spellRungs) codeFence(block int, value string) string {
	if s != nil {
		if fence, held := s.codes[rungKey{block, value}]; held {
			return fence
		}
	}
	fence := strings.Repeat("`", longestRun(value, '`')+1)
	spellCopyWork.Add(uint64(len(fence)))
	return fence
}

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
