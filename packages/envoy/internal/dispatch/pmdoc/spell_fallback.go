package pmdoc

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// A node's fallback (rungFallback) changes that node alone:
//
//   - a title's or a code span's line breaks are written as spaces, so the backslashes and
//     references that kept the lines go, and a setext heading its code span forced is ATX again;
//   - a language is the base's first line of it (languageLines) less each character that needs an
//     escape or a reference there (spelledLanguage), so no backtick on a later line forces a tilde
//     fence the base never wrote;
//   - front matter or an HTML value is written as its text in a paragraph, its line breaks as
//     spaces and each character that could need an escape dropped (plainText).

// replacements is the nodes a build replaces in a block, by their paths: apply copies each
// container on the way to one of them once, however many of them it holds. No replaced node holds
// another: a build replaces textblocks, code blocks and front matter, which hold no block.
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

// apply is node with each node t names replaced by its function of it.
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

// titleUpper is the most bytes a title's spelling writes past its fallback's: a reference for each
// line break, and the setext underline a heading holding it may take.
func titleUpper(title string) int {
	if !holdsLineBreak(title) {
		return 0
	}
	return 4*(strings.Count(title, "\n")+strings.Count(title, "\r")) + len("\n===")
}

func sameLinkTitle(node *Node, link Mark) bool {
	return node.Type == "text" && containsSameMark(node.Marks, link)
}

// lineBreaksAsSpaces is text with each line feed and carriage return a space.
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

// plainText is text as a paragraph's plain text no escape or reference is written for: each line
// break a space, each ASCII punctuation character, control character and U+FEFF (which a text
// opening the document writes as its reference) dropped, and no space at either end.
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
