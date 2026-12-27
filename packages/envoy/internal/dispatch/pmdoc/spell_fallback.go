package pmdoc

import (
	"slices"
	"strings"
	"unicode/utf8"
)

type replacements struct {
	replace func(*Node) *Node
	under   map[int]*replacements
}

func (t *replacements) add(path []int, replace func(*Node) *Node) {
	for _, index := range path {
		if t.replace != nil {
			panic("pmdoc: a build replaces a node inside a node it replaces")
		}
		if t.under == nil {
			t.under = make(map[int]*replacements)
		}
		next := t.under[index]
		if next == nil {
			next = &replacements{}
			t.under[index] = next
		}
		t = next
	}
	if t.replace != nil || t.under != nil {
		panic("pmdoc: a build replaces a node twice, or one holding a node it replaces")
	}
	t.replace = replace
}

func (t *replacements) apply(node *Node) *Node {
	if t.replace != nil {
		return t.replace(node)
	}
	if t.under == nil {
		return node
	}
	children := slices.Clone(node.Children)
	spellCopyWork.Add(uint64(len(children)))
	for index, next := range t.under {
		children[index] = next.apply(children[index])
	}
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

func titleUpper(title string) int {
	if !holdsLineBreak(title) {
		return 0
	}
	return 4*(strings.Count(title, "\n")+strings.Count(title, "\r")) + len("\n===")
}

func sameLinkTitle(node *Node, link Mark) bool {
	return node.Type == "text" && containsSameMark(node.Marks, link)
}

func lineBreaksAsSpaces(text string) string {
	if !holdsLineBreak(text) {
		return text
	}
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(text)
}

func withChildren(block *Node, children []*Node) *Node {
	return &Node{Type: block.Type, Attrs: block.Attrs, Text: block.Text, Marks: block.Marks, Children: children}
}

func languageFallback(block *Node) *Node {
	language, _ := languageLines(attrsOf[CodeBlockAttrs](block.Attrs.Core).Language.Value())
	fence := codeFenceChar(language)
	for {
		var kept strings.Builder
		for index := range len(language) {
			if languageCharacterSpelling(language, index, fence) == "" {
				kept.WriteByte(language[index])
			}
		}
		if kept.Len() == len(language) {
			break
		}
		language = kept.String()
	}
	attrs := cloneAttrs(block.Attrs)
	value := Null[string]()
	if language != "" {
		value = Some(language)
	}
	attrs.Core = CodeBlockAttrs{Language: value}
	return &Node{Type: block.Type, Attrs: attrs, Text: block.Text, Marks: block.Marks, Children: block.Children}
}

func frontmatterFallback(block *Node) *Node {
	lines := strings.Split(LineFeeds(literalText(block)), "\n")
	fence := func(line string) bool { return strings.TrimRight(line, " \t") == "---" }
	start, end := 0, len(lines)
	if fence(lines[0]) {
		start = 1
	}
	if end > start && fence(lines[end-1]) {
		end--
	}
	var attrs Attrs
	if id := block.ID(); id != "" {
		attrs = Attrs{BlockID: Some(id)}
	}
	paragraph := &Node{Type: "paragraph", Attrs: attrs}
	if plain := plainText(strings.Join(lines[start:end], " ")); plain != "" {
		paragraph.Children = []*Node{{Type: "text", Text: plain}}
	}
	return paragraph
}

func plainText(text string) string {
	var kept strings.Builder
	for _, char := range lineBreaksAsSpaces(text) {
		if char < utf8.RuneSelf && (isASCIIPunctuation(byte(char)) || asciiControl(char)) || char == utf8.RuneError || char == '\ufeff' {
			continue
		}
		kept.WriteRune(char)
	}
	return strings.Trim(kept.String(), " ")
}
