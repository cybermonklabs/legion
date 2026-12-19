package pmdoc

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// fallbackCandidate is one node holding one of the five writers' shapes that Spell may write in its
// fallback spelling where the document byte bound needs it: the block holding it,
// by its path from the document, and for an inline node its textblock's children from and to. Its
// fallback changes that node alone and is no longer than the base's bytes for it:
//
//   - a title's or a code span's line breaks are written as spaces, so the backslashes and
//     references that kept the lines go, and a setext heading its code span forced is ATX again;
//   - a language is the base's first line of it (languageLines) less each character that needs an
//     escape or a reference there (spelledLanguage), so no backtick on a later line forces a tilde
//     fence the base never wrote;
//   - front matter or an HTML value written in its nearest spelling is written as its text in a
//     paragraph, its line breaks as spaces and each character that could need an escape dropped
//     (plainText).
//
// upper is the most bytes the fallback can save, so Spell takes no node a fit before it would have
// left alone.
type fallbackCandidate struct {
	path                   []int
	from, to               int
	writer, shape, blockID string
	upper                  int
	fallback               func(block *Node, from, to int) *Node
}

func (c fallbackCandidate) apply(tree *Node) *Node {
	return replacedAt(tree, c.path, func(block *Node) *Node { return c.fallback(block, c.from, c.to) })
}

// replacedAt is node with the node at path replaced by replace of it, copying the nodes on the way.
func replacedAt(node *Node, path []int, replace func(*Node) *Node) *Node {
	if len(path) == 0 {
		return replace(node)
	}
	children := slices.Clone(node.Children)
	children[path[0]] = replacedAt(children[path[0]], path[1:], replace)
	return &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

// fallbackCandidates is every node of tree holding one of the five writers' shapes, in document
// order: front matter and an HTML value the nearest spelling changes (spelledTree), a language its
// fence writes escaped, a title holding a line break (a link's runs once, an image's both titles),
// and a code span holding one.
func fallbackCandidates(tree *Node) []fallbackCandidate {
	spelled := spellWalk{lossy: make(map[*Node]bool)}
	spelled.blocks(tree.Children, blockContext{topLevel: true})
	var candidates []fallbackCandidate
	var visit func(node *Node, path []int, blockID string, prefix int)
	visit = func(node *Node, path []int, blockID string, prefix int) {
		if id := node.ID(); id != "" {
			blockID = id
		}
		at := slices.Clone(path)
		switch node.Type {
		case "frontmatter":
			if spelled.lossy[node] {
				var text strings.Builder
				for _, child := range node.Children {
					text.WriteString(child.Text)
				}
				candidates = append(candidates, fallbackCandidate{path: at, writer: WriterFrontmatter, shape: "paragraph-text", blockID: blockID,
					upper: text.Len() + len("```\n\n```"), fallback: frontmatterFallback})
			}
			return
		case "code_block":
			language := attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()
			if language != "" && spelledLanguage(language, codeBlockFence(node)[0]) != language {
				candidates = append(candidates, fallbackCandidate{path: at, writer: WriterLanguage, shape: "escaped-character", blockID: blockID,
					upper: 5*len(language) + 2*len(codeBlockFence(node)), fallback: languageFallback})
			}
			return
		case "paragraph", "heading":
			candidates = append(candidates, inlineCandidates(node, at, blockID, prefix, spelled.lossy)...)
			return
		}
		switch node.Type {
		case "blockquote":
			prefix += len("> ")
		case "list_item":
			prefix += len("999999999. ")
		case "footnote_definition":
			prefix += len(definitionIndent)
		}
		for index, child := range node.Children {
			visit(child, append(path, index), blockID, prefix)
		}
	}
	for index, child := range tree.Children {
		visit(child, []int{index}, "", 0)
	}
	return candidates
}

// inlineCandidates is the candidates among a textblock's inline nodes, by where each starts. prefix
// is the most bytes its containers write ahead of a line, which a code span's line written behind
// it adds (takesCodeLineIndent).
func inlineCandidates(block *Node, path []int, blockID string, prefix int, lossy map[*Node]bool) []fallbackCandidate {
	children := block.Children
	var candidates []fallbackCandidate
	add := func(from, to int, writer, shape string, upper int, fallback func(*Node, int, int) *Node) {
		candidates = append(candidates, fallbackCandidate{path: path, from: from, to: to, writer: writer, shape: shape, blockID: blockID, upper: upper, fallback: fallback})
	}
	for index, node := range children {
		switch node.Type {
		case "image":
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			title, linkTitle := image.Title.Value(), image.LinkTitle.Value()
			if holdsLineFeed(title) || holdsLineFeed(linkTitle) {
				add(index, index+1, WriterTitle, "line-break", titleUpper(title)+titleUpper(linkTitle), imageTitleFallback)
			}
		case "html":
			if lossy[node] {
				value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
				add(index, index+1, WriterHTML, "paragraph-text", 5*len(value)+(prefix+2)*strings.Count(value, "\n"), htmlFallback)
			}
		}
		if node.Type != "text" {
			continue
		}
		if link, titled := titledLink(node); titled {
			if index == 0 || !sameLinkTitle(children[index-1], link) {
				end := index + 1
				for end < len(children) && sameLinkTitle(children[end], link) {
					end++
				}
				title := attrsOf[LinkAttrs](link.Attrs.Core).Title.Value()
				add(index, end, WriterTitle, "line-break", titleUpper(title), linkTitleFallback)
			}
		}
		if isCodeText(node) && (index == 0 || !isCodeText(children[index-1])) {
			end, breaks := index, 0
			for end < len(children) && isCodeText(children[end]) {
				breaks += strings.Count(children[end].Text, "\n") + strings.Count(children[end].Text, "\r")
				end++
			}
			if breaks > 0 {
				add(index, end, WriterCode, "line-break", (prefix+1)*breaks+len("\n==="), codeFallback)
			}
		}
	}
	slices.SortStableFunc(candidates, func(left, right fallbackCandidate) int { return left.from - right.from })
	return candidates
}

// titleUpper is the most bytes a title's spelling writes past its fallback's: a reference for each
// line break, and the setext underline a heading holding it may take.
func titleUpper(title string) int {
	if !holdsLineFeed(title) {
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

func linkTitleFallback(block *Node, from, to int) *Node {
	children := slices.Clone(block.Children)
	for index := from; index < to; index++ {
		copied := *children[index]
		copied.Marks = cloneMarks(copied.Marks)
		for at, mark := range copied.Marks {
			if link := attrsOf[LinkAttrs](mark.Attrs.Core); mark.Type == "link" && holdsLineFeed(link.Title.Value()) {
				link.Title = Some(lineBreaksAsSpaces(link.Title.Value()))
				copied.Marks[at].Attrs.Core = link
			}
		}
		children[index] = &copied
	}
	return withChildren(block, children)
}

func imageTitleFallback(block *Node, from, _ int) *Node {
	children := slices.Clone(block.Children)
	attrs := cloneAttrs(children[from].Attrs)
	core := attrsOf[ImageAttrs](attrs.Core)
	if title, held := core.Title.Get(); held {
		core.Title = Some(lineBreaksAsSpaces(title))
	}
	if title, held := core.LinkTitle.Get(); held {
		core.LinkTitle = Some(lineBreaksAsSpaces(title))
	}
	attrs.Core = core
	image := &Node{Type: "image", Attrs: attrs}
	children[from] = image
	return withChildren(block, children)
}

func codeFallback(block *Node, from, to int) *Node {
	children := slices.Clone(block.Children)
	for index := from; index < to; index++ {
		copied := *children[index]
		copied.Text = lineBreaksAsSpaces(copied.Text)
		children[index] = &copied
	}
	return withChildren(block, children)
}

func htmlFallback(block *Node, from, _ int) *Node {
	value := attrsOf[HTMLAttrs](block.Children[from].Attrs.Core).Value.Value()
	text := plainText(value)
	if text == "" {
		return withChildren(block, slices.Delete(slices.Clone(block.Children), from, from+1))
	}
	children := slices.Clone(block.Children)
	children[from] = &Node{Type: "text", Text: text}
	return withChildren(block, children)
}

func languageFallback(block *Node, _, _ int) *Node {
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

func frontmatterFallback(block *Node, _, _ int) *Node {
	var text strings.Builder
	for _, child := range block.Children {
		text.WriteString(child.Text)
	}
	lines := strings.Split(LineFeeds(text.String()), "\n")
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
