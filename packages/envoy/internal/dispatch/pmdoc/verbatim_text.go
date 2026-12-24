package pmdoc

import "strings"

// verbatimTextCause is the cause a block holding text the renderer writes as it stands, which does
// not read back at its place (the narrowed rule, verbatim_contained.go), gives, and the cause an
// agent edit's splice declines with while one block gives it.
const verbatimTextCause = "verbatim text"

// VerbatimTextCause is "verbatim text" where block, one top-level block of a document and its
// first where first says so, holds text the renderer writes as it stands, and "" where it holds
// none. Text written as it stands is markdown the renderer did not write: it can open a construct
// across the blocks after it (`~~~` opens a code fence), join the neighbour after it (a bullet
// before a bullet list reads as one list with it), or define what a far block reads (`[x]: url`).
// It is the trigger of the verbatim-text decline: the layout reads each block it marks once more,
// at its place and together with the block after it, and flags the block only where that reading
// is refused, does not read back as the block as written, or changes how the block after it reads
// (the narrowed rule, verbatim_contained.go). An edit of a document whose layout flags any block
// renders whole instead of splicing. This one function answers the trigger to both the layout's
// record and the measurement's diagnostic.
//
// The answer is the writer's rule alone, never a reading of the value's own markdown:
//
//   - a front-matter node's text, which the renderer writes as it stands, except the document's
//     first block where the parser reads that text back as closed front matter covering the whole
//     of it (closedFrontMatter): `---` on its first line, a later `---` closing it, and nothing
//     after that line. Front matter opens on a document's first line alone, so the same node
//     after any other block writes markdown that reads as a rule and the lines after it;
//   - an html node's value, which the renderer writes as it stands wherever the node stands;
//   - an attribute the renderer writes as it stands, where its value holds a line break or starts
//     with a fence character: a code block's language, which the renderer writes right after the
//     fence it chose, and a link's and an image's title, which titleSuffix quotes without fencing;
//   - a code span's text, where it holds a line break: the renderer keeps a code span's line feeds
//     (writeInlineText, holdsLineBreakToWrite), so the line after one is written at the start of a
//     line inside the span's own paragraph.
//
// It walks block's subtree once and stops at the first such writer, allocating nothing in
// proportion to the block. TestEveryVerbatimWriterIsFlagged holds these rules to every node type,
// mark type, attribute and text field the schema declares, and VerbatimTextWriters answers the
// same rules as the writers' own names.
func VerbatimTextCause(block *Node, first bool) string {
	flagged := false
	Walk(block, func(node *Node) bool {
		if !writesTextAsItStands(node, first && node == block) {
			return true
		}
		flagged = true
		return false
	})
	if flagged {
		return verbatimTextCause
	}
	return ""
}

// VerbatimTextWriters names the writers of verbatim text that block, one top-level block of
// a document and its first where first says so, holds: the writers of the text the renderer
// writes as it stands, each named once and in the order the rules above name them:
//
//   - "first front matter": a first front-matter node whose text the parser does not read back
//     as closed front matter covering the whole of it;
//   - "later front matter": a front-matter node after any other block;
//   - "inline html": an html node, whose value the renderer writes wherever the node stands;
//   - "attribute written as it stands": a code block's language, or a link's or an image's
//     title, whose value holds a line break or starts with a fence character;
//   - "code span across lines": a code span whose text holds a line break.
//
// It is empty for a block holding none, which is exactly where VerbatimTextCause is "": the two
// read one rule (writersOfTextAsItStands). This one walks the whole subtree, where the cause
// stops at the first writer, and allocates the names alone, so the layout's record calls the
// cause and the measurement's diagnostic calls this (`envoy-dispatch agent-edit-share`).
func VerbatimTextWriters(block *Node, first bool) []string {
	var held verbatimWriters
	Walk(block, func(node *Node) bool {
		held |= writersOfTextAsItStands(node, first && node == block)
		return true
	})
	if held == 0 {
		return nil
	}
	names := make([]string, 0, len(verbatimWriterNames))
	for _, writer := range verbatimWriterNames {
		if held&writer.writer != 0 {
			names = append(names, writer.name)
		}
	}
	return names
}

// verbatimWriters is a set of the writers a node holds, one bit each: a node can hold two, a
// code span inside a link whose title opens a fence among them.
type verbatimWriters uint8

const (
	writesFirstFrontMatter verbatimWriters = 1 << iota
	writesLaterFrontMatter
	writesInlineHTML
	writesAttribute
	writesCodeSpan
)

// verbatimWriterNames name each writer, in the order VerbatimTextWriters answers them.
var verbatimWriterNames = []struct {
	writer verbatimWriters
	name   string
}{
	{writesFirstFrontMatter, "first front matter"},
	{writesLaterFrontMatter, "later front matter"},
	{writesInlineHTML, "inline html"},
	{writesAttribute, "attribute written as it stands"},
	{writesCodeSpan, "code span across lines"},
}

// writersOfTextAsItStands is the set of writers node itself holds, by VerbatimTextCause's rules.
// firstBlock is whether node is the document's first block, the one place a front-matter node
// writes front matter the parser reads back as the front matter it is. It allocates nothing.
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
		if language := attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value(); breaksOrOpensAFence(language) {
			held |= writesAttribute
		}
	case "image":
		if title := attrsOf[ImageAttrs](node.Attrs.Core).Title.Value(); breaksOrOpensAFence(title) {
			held |= writesAttribute
		}
	}
	for _, mark := range node.Marks {
		switch mark.Type {
		case "link":
			if title := attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value(); breaksOrOpensAFence(title) {
				held |= writesAttribute
			}
		case "inlineCode":
			if strings.IndexByte(node.Text, '\n') >= 0 {
				held |= writesCodeSpan
			}
		}
	}
	return held
}

// writesTextAsItStands reports whether node itself holds text the renderer writes as it stands,
// which is whether it holds a writer at all (writersOfTextAsItStands).
func writesTextAsItStands(node *Node, firstBlock bool) bool {
	return writersOfTextAsItStands(node, firstBlock) != 0
}

// breaksOrOpensAFence reports whether value, written as it stands, puts markdown the renderer did
// not write at the start of a line: a line break starts one, and a fence character at the value's
// own start runs into the fence the renderer wrote before it.
func breaksOrOpensAFence(value string) bool {
	return strings.IndexByte(value, '\n') >= 0 || value != "" && (value[0] == '~' || value[0] == '`')
}

// closedFrontMatter reports whether the text node, a front-matter node, writes is what
// parseFrontmatterBlock reads back as closed front matter covering the whole of it: `---` on its
// first line, a later `---` that closes it, and nothing after that line. The renderer writes the
// node's text children one after another as they stand, so this reads them where they are and
// joins nothing.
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

// frontMatterText reads the text children of a front-matter node as the one text the renderer
// writes of them, a line at a time.
type frontMatterText struct {
	children []*Node
	child    int
	offset   int
}

// line reads the next line of that text. fence is whether the line is `---` and any spaces or tabs
// after it, which is the line parseFrontmatterBlock opens and closes front matter on (it trims a
// line's trailing spaces and tabs and nothing else); last is whether nothing follows the line; read
// is false where the text is spent and there was no line left to read.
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

// next is the next byte of the text, and whether there was one.
func (t *frontMatterText) next() (char byte, there bool) {
	if !t.more() {
		return 0, false
	}
	char = t.children[t.child].Text[t.offset]
	t.offset++
	return char, true
}

// more reports whether a byte is left, passing over the children that hold none.
func (t *frontMatterText) more() bool {
	for t.child < len(t.children) {
		if t.offset < len(t.children[t.child].Text) {
			return true
		}
		t.child, t.offset = t.child+1, 0
	}
	return false
}
