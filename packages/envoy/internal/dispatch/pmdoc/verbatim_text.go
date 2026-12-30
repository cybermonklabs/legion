package pmdoc

import (
	"slices"
	"strings"
)

const (
	verbatimTextCause = "verbatim text"
	markTwiceCause    = "a mark type carried twice"
)

// VerbatimTextCause identifies a writer whose bytes need the contextual read-back check.
func VerbatimTextCause(block *Node, first bool) string {
	var held verbatimWriters
	Walk(block, func(node *Node) bool {
		held |= writersOfTextAsItStands(node, first && node == block)
		return held&^writesMarkTwice == 0
	})
	switch held {
	case 0:
		return ""
	case writesMarkTwice:
		return markTwiceCause
	}
	return verbatimTextCause
}

func flagOfCause(cause string) blockFlags {
	if cause == markTwiceCause {
		return blockMarkTwice
	}
	return blockVerbatimText
}

// VerbatimTextWriters names the verbatim writers a top-level block holds, in diagnostic order.
func VerbatimTextWriters(block *Node, first bool) []string {
	var held verbatimWriters
	Walk(block, func(node *Node) bool {
		held |= writersOfTextAsItStands(node, first && node == block)
		return true
	})
	var names []string
	for _, writer := range verbatimWriterNames {
		if held&writer.writer != 0 {
			names = append(names, writer.name)
		}
	}
	return names
}

type verbatimWriters uint8

const (
	writesFirstFrontMatter verbatimWriters = 1 << iota
	writesLaterFrontMatter
	writesInlineHTML
	writesAttribute
	writesCodeSpan
	writesMarkTwice
)

var verbatimWriterNames = []struct {
	writer verbatimWriters
	name   string
}{
	{writesFirstFrontMatter, "first front matter"},
	{writesLaterFrontMatter, "later front matter"},
	{writesInlineHTML, "inline html"},
	{writesAttribute, "attribute written as it stands"},
	{writesCodeSpan, "code span across lines"},
	{writesMarkTwice, markTwiceCause},
}

func writersOfTextAsItStands(node *Node, firstBlock bool) verbatimWriters {
	var held verbatimWriters
	switch node.Type {
	case "frontmatter":
		switch {
		case !firstBlock:
			held |= writesLaterFrontMatter
		case !closedFrontMatter(node):
			held |= writesFirstFrontMatter
		}
	case "html":
		held |= writesInlineHTML
	case "code_block":
		if breaksOrOpensAFence(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()) {
			held |= writesAttribute
		}
	case "image":
		if breaksOrOpensAFence(attrsOf[ImageAttrs](node.Attrs.Core).Title.Value()) {
			held |= writesAttribute
		}
	}
	for index, mark := range node.Marks {
		if renderedMarkTypes[mark.Type] && slices.ContainsFunc(node.Marks[:index], func(other Mark) bool { return other.Type == mark.Type }) {
			held |= writesMarkTwice
		}
		switch mark.Type {
		case "link":
			if breaksOrOpensAFence(attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()) {
				held |= writesAttribute
			}
		case "inlineCode":
			if strings.Contains(node.Text, "\n") {
				held |= writesCodeSpan
			}
		}
	}
	return held
}

func breaksOrOpensAFence(value string) bool {
	return strings.Contains(value, "\n") || value != "" && (value[0] == '~' || value[0] == '`')
}

func closedFrontMatter(node *Node) bool {
	text := frontMatterText{children: node.Children}
	for index := 0; ; index++ {
		fence, last, read := text.line()
		switch {
		case !read:
			return false
		case index == 0 && !fence:
			return false
		case index > 0 && fence:
			return last
		}
	}
}

type frontMatterText struct {
	children      []*Node
	child, offset int
}

func (t *frontMatterText) line() (fence, last, read bool) {
	dashes, spaces, other := 0, 0, false
	for {
		char, there := t.next()
		switch {
		case !there:
			return dashes == 3 && !other, true, other || dashes+spaces > 0
		case char == '\n':
			return dashes == 3 && !other, !t.more(), true
		case char == ' ' || char == '\t':
			spaces++
		case char == '-' && spaces == 0 && !other:
			dashes++
		default:
			other = true
		}
	}
}

func (t *frontMatterText) next() (byte, bool) {
	if !t.more() {
		return 0, false
	}
	char := t.children[t.child].Text[t.offset]
	t.offset++
	return char, true
}

func (t *frontMatterText) more() bool {
	for t.child < len(t.children) {
		if t.offset < len(t.children[t.child].Text) {
			return true
		}
		t.child, t.offset = t.child+1, 0
	}
	return false
}
