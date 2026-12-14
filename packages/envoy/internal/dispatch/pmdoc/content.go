package pmdoc

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"slices"
	"strings"
	"unicode"
)

// ContentRevision is the (P, S) revision a ContentDigest is computed at: P is the projection's model
// rules, S its serialization for hashing.
type ContentRevision struct{ P, S int }

// FirstContentRevision is the revision ContentDigest and DecisionContentDigest compute at, and the
// one each digest they answer is recorded under.
var FirstContentRevision = ContentRevision{P: contentP, S: contentS}

// The serialization's header names the revision from these constants rather than from
// FirstContentRevision, which is a variable: no assignment to it can label one revision's bytes as
// another's.
const (
	contentP      = 1
	contentS      = 1
	contentHeader = "pmdoc content"
)

// ContentDigest is the SHA-256 of n's content at FirstContentRevision: the projection P of the tree,
// which keeps what its markdown writes of it and no more, serialized by S. Two trees whose markdown
// differs only in an id, mark or attribute that no markdown carries, in the spelling of text that
// reads back alike, or in a spread or alignment no line of the markdown holds, have one digest;
// every other difference, a typed block's id and the server state its markdown carries included,
// gives two. n is read and never changed, and its full source keeps every field P leaves out.
//
// P keeps, per node, its type and:
//   - text with U+0000 as U+FFFD, under the marks the rendering writes (renderedMarkTypes), a link
//     with its href and title and every other mark with its type alone, adjacent runs under the same
//     marks as one run; in inline code and other literals each lone carriage return as a line feed;
//   - in a paragraph or heading, each soft break as a space and each line feed of text outside code
//     that more than whitespace follows as a hard break (writtenLineBreaks), and the final run of
//     hard breaks dropped only where some other inline node stands before it, so a paragraph of
//     breaks alone is never empty;
//   - heading level, code language (its first line; the lines after it are the code's), image src,
//     alt and title, HTML value, ordered-list start, footnote labels, a list item's checkbox (absent,
//     false or true), a cell's colspan and rowspan, each as the writer reads it;
//   - a typed block's id and the attributes its markdown writes (typedAttributeValues);
//   - each list's and list item's effective spread, the spread the browser editor's parser reads
//     from the lines the writer writes the tree in (contentSpreads), and each table's column
//     alignments, as tableGrid lays the header out;
//   - a list item's children without the one empty paragraph that opens it before a paragraph
//     holding content (contentChildren).
//
// It leaves out an untyped block's id, every carried attribute, server attributes no markdown
// carries, a heading's id, a cell's colwidth and its own alignment, and a list item's label and
// listType.
func ContentDigest(n *Node) (digest [32]byte, err error) {
	defer recoverPanic(&digest, &err, "projecting content")
	if n == nil {
		return digest, fmt.Errorf("%w: nil node", ErrSchema)
	}
	w := contentWriter{hash: sha256.New(), spans: &renderer{spanBudget: maxSpanCells}}
	// The layout is read off a document, so a block standing alone is laid out as one; a list
	// item stands in a list there, whose spread comes first and which P does not write.
	switch {
	case !holdsList(n):
	case n.Type == "doc":
		w.spreads = contentSpreads(n)
	case n.Type == "list_item":
		w.spreads, w.spreadAt = contentSpreads(&Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Children: []*Node{n}}}}), 1
	default:
		w.spreads = contentSpreads(&Node{Type: "doc", Children: []*Node{n}})
	}
	w.string(contentHeader)
	w.uvarint(contentP)
	w.uvarint(contentS)
	if err := w.node(n); err != nil {
		return digest, err
	}
	w.flush()
	w.hash.Sum(digest[:0])
	return digest, nil
}

// DecisionContentDigest is the ContentDigest of a Keep's input, at FirstContentRevision. It takes two
// shapes:
//   - a typed block a node Keep keeps: its own words, as decisionread's ownWords reads them. An ask's
//     are the blocks of its content alone, with neither its id nor any attribute; every other type's
//     are the block alone, without the readings it closes with (TypedContent) and without the
//     server attributes its markdown carries.
//   - a doc node holding a heading Keep's section and the footnote definitions its blocks refer to:
//     a heading Keep keeps that section's markdown whole, so the doc is digested whole.
//
// Any other node is refused.
func DecisionContentDigest(decision *Node) ([32]byte, error) {
	if decision == nil {
		return [32]byte{}, fmt.Errorf("%w: nil decision", ErrSchema)
	}
	if decision.Type == "doc" {
		return ContentDigest(decision)
	}
	attributes, typed := BlockTypeAttributes(decision.Type)
	if !typed {
		return [32]byte{}, fmt.Errorf("%w: %q is neither a typed block nor a section", ErrSchema, decision.Type)
	}
	content, _ := TypedContent(decision)
	if TypeWaitsOnPerson(decision.Type) {
		return ContentDigest(&Node{Type: "doc", Children: content})
	}
	own := *decision
	own.Children = content
	own.Attrs.Block = make(BlockValues, len(decision.Attrs.Block))
	for name, value := range decision.Attrs.Block {
		if attribute := attributes.Get(name); !attribute.Server || !attribute.InMarkdown() {
			own.Attrs.Block[name] = value
		}
	}
	return ContentDigest(&Node{Type: "doc", Children: []*Node{&own}})
}

// S is a prefix-free grammar over bytes, so no two projections serialize alike:
//
//	node  := 'N' str(type) (field | attr | mark | node)* 'E'
//	field := 'F' str(name) value
//	attr  := 'A' str(name) str(value)
//	mark  := 'M' str(type) field* 'E'
//	value := 'z' | 's' str | 'b' (0|1) | 'i' varint | 'l' uvarint(count) str*
//	str   := uvarint(length) bytes
//
// The whole is str("pmdoc content") uvarint(P) uvarint(S) node.
const (
	contentNodeTag   = 'N'
	contentEndTag    = 'E'
	contentFieldTag  = 'F'
	contentAttrTag   = 'A'
	contentMarkTag   = 'M'
	contentNoneTag   = 'z'
	contentStringTag = 's'
	contentBoolTag   = 'b'
	contentIntTag    = 'i'
	contentListTag   = 'l'
)

// contentFlushSize is how many serialized bytes the writer holds before it hashes them.
const contentFlushSize = 4096

type contentWriter struct {
	hash hash.Hash
	buf  []byte
	// spans is the one span budget tableGrid charges across the tables of the projection, as one
	// render's tables share it (spansBefore).
	spans *renderer
	// inline and written are a textblock's inline nodes before and after their line breaks are
	// read, kept between textblocks so that their slices are reused; following marks whether only
	// whitespace follows each.
	inline, written []contentInline
	following       []bool
	// spreads is the effective spread of each list and list item, in the document order the
	// writer meets them in (contentSpreads), and spreadAt the next one's index.
	spreads  []bool
	spreadAt int
}

func (w *contentWriter) nextSpread() bool {
	spread := w.spreads[w.spreadAt]
	w.spreadAt++
	return spread
}

func holdsList(n *Node) bool {
	held := false
	Walk(n, func(node *Node) bool {
		held = isList(node) || node.Type == "list_item"
		return !held
	})
	return held
}

func (w *contentWriter) flush() {
	w.hash.Write(w.buf)
	w.buf = w.buf[:0]
}

func (w *contentWriter) uvarint(value uint64) { w.buf = binary.AppendUvarint(w.buf, value) }

func (w *contentWriter) string(value string) {
	w.uvarint(uint64(len(value)))
	w.buf = append(w.buf, value...)
}

// nulString is str(nulAsReplacement(value)), written without a copy of value.
func (w *contentWriter) nulString(value string) {
	w.uvarint(uint64(len(value) + 2*strings.Count(value, "\x00")))
	w.appendNul(value)
}

func (w *contentWriter) appendNul(value string) {
	for {
		at := strings.IndexByte(value, 0)
		if at < 0 {
			w.buf = append(w.buf, value...)
			return
		}
		w.buf = append(w.buf, value[:at]...)
		w.buf = append(w.buf, "\uFFFD"...)
		value = value[at+1:]
	}
}

func (w *contentWriter) open(nodeType string) {
	if len(w.buf) >= contentFlushSize {
		w.flush()
	}
	w.buf = append(w.buf, contentNodeTag)
	w.string(nodeType)
}

func (w *contentWriter) close() { w.buf = append(w.buf, contentEndTag) }

func (w *contentWriter) field(name string, tag byte) {
	w.buf = append(w.buf, contentFieldTag)
	w.string(name)
	w.buf = append(w.buf, tag)
}

func (w *contentWriter) stringField(name, value string) {
	w.field(name, contentStringTag)
	w.nulString(value)
}

func (w *contentWriter) noneField(name string) { w.field(name, contentNoneTag) }

func (w *contentWriter) boolField(name string, value bool) {
	w.field(name, contentBoolTag)
	if value {
		w.buf = append(w.buf, 1)
	} else {
		w.buf = append(w.buf, 0)
	}
}

func (w *contentWriter) intField(name string, value int) {
	w.field(name, contentIntTag)
	w.buf = binary.AppendVarint(w.buf, int64(value))
}

// textsField is a string field whose value is the text of nodes, one after another, as a code
// block's or front matter's text is written.
func (w *contentWriter) textsField(name string, nodes []*Node) {
	w.field(name, contentStringTag)
	length := 0
	for _, node := range nodes {
		length += len(node.Text) + 2*strings.Count(node.Text, "\x00")
	}
	w.uvarint(uint64(length))
	for _, node := range nodes {
		w.appendNul(node.Text)
	}
}

// children writes children and closes the node they are written under.
func (w *contentWriter) children(children []*Node) error {
	for _, child := range children {
		if err := w.node(child); err != nil {
			return err
		}
	}
	w.close()
	return nil
}

func (w *contentWriter) node(n *Node) error {
	switch n.Type {
	case "paragraph":
		w.open(n.Type)
		w.textblock(n.Children)
		w.close()
	case "heading":
		w.open(n.Type)
		w.intField("level", HeadingLevel(n))
		w.textblock(n.Children)
		w.close()
	case "code_block", "frontmatter":
		written := literalLineFeeds(n)
		w.open(n.Type)
		if n.Type == "code_block" {
			w.stringField("language", attrsOf[CodeBlockAttrs](written.Attrs.Core).Language.Value())
		}
		w.textsField("text", written.Children)
		w.close()
	case "text", "hardbreak", "image", "html", "footnote_reference":
		w.textblock([]*Node{n})
	case "bullet_list", "ordered_list":
		return w.list(n)
	case "list_item":
		return w.item(n)
	case "footnote_definition":
		w.open(n.Type)
		w.stringField("label", attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value())
		return w.children(n.Children)
	case "table":
		return w.table(n)
	case "table_header", "table_cell":
		spans := attrsOf[TableCellAttrs](n.Attrs.Core)
		w.open(n.Type)
		w.intField("colspan", max(1, IntOr(spans.Colspan, 1)))
		w.intField("rowspan", max(1, IntOr(spans.Rowspan, 1)))
		return w.children(n.Children)
	case "doc", "blockquote", "hr", "table_header_row", "table_row":
		w.open(n.Type)
		return w.children(n.Children)
	default:
		typ, typed := typedBlock(n.Type)
		if !typed {
			return fmt.Errorf("%w: cannot project node %q", ErrSchema, n.Type)
		}
		values, err := typedAttributeValues(n, typ)
		if err != nil {
			return err
		}
		w.open(n.Type)
		if id, held := n.Attrs.BlockID.Get(); held {
			w.stringField(BlockIDAttr, id)
		} else {
			w.noneField(BlockIDAttr)
		}
		for _, value := range values {
			w.buf = append(w.buf, contentAttrTag)
			w.string(value.Name)
			w.nulString(value.Value)
		}
		return w.children(n.Children)
	}
	return nil
}

func (w *contentWriter) list(list *Node) error {
	w.open(list.Type)
	if list.Type == "ordered_list" {
		w.intField("order", IntOr(attrsOf[OrderedListAttrs](list.Attrs.Core).Order, 1))
	}
	w.boolField("spread", w.nextSpread())
	return w.children(list.Children)
}

func (w *contentWriter) item(item *Node) error {
	w.open(item.Type)
	if checked, held := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); held {
		w.boolField("checked", checked)
	} else {
		w.noneField("checked")
	}
	w.boolField("spread", w.nextSpread())
	return w.children(contentChildren(item))
}

func (w *contentWriter) table(table *Node) error {
	grid, _ := w.spans.tableGrid(table)
	w.open(table.Type)
	w.field("alignments", contentListTag)
	w.uvarint(uint64(len(grid[0])))
	for _, header := range grid[0] {
		w.string(tableAlignment(attrsOf[TableCellAttrs](header.Attrs.Core).Alignment.Value()))
	}
	return w.children(table.Children)
}

// contentInline is one inline node of a textblock as P reads it: a text run under its written
// marks, a hard or soft break, or another inline node, whose own fields node holds.
type contentInline struct {
	kind  contentInlineKind
	text  string
	code  bool
	marks []contentMark
	node  *Node
}

type contentInlineKind uint8

const (
	contentText contentInlineKind = iota
	contentHardBreak
	contentSoftBreak
	contentOther
)

func (item contentInline) isBreak() bool {
	return item.kind == contentHardBreak || item.kind == contentSoftBreak
}

// contentMark is a mark the rendering writes, with the attributes it writes: a link's href and title,
// and nothing of any other type.
type contentMark struct {
	typ, href, title string
}

func compareContentMarks(left, right contentMark) int {
	return cmp.Or(strings.Compare(left.typ, right.typ), strings.Compare(left.href, right.href), strings.Compare(left.title, right.title))
}

// contentMarks is the marks of marks the rendering writes, in one order whatever order marks are in.
func contentMarks(marks []Mark) []contentMark {
	var out []contentMark
	for _, mark := range marks {
		if !renderedMarkTypes[mark.Type] {
			continue
		}
		written := contentMark{typ: mark.Type}
		if mark.Type == "link" {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			written.href, written.title = link.Href.Value(), link.Title.Value()
		}
		out = append(out, written)
	}
	slices.SortFunc(out, compareContentMarks)
	return out
}

// appendContentText appends text under marks to items, as one run with the run before it where that
// run's marks are the same, and not at all where text is empty and unmarked.
func appendContentText(items []contentInline, text string, marks []contentMark, code bool) []contentInline {
	if last := len(items) - 1; last >= 0 && items[last].kind == contentText && slices.Equal(items[last].marks, marks) {
		items[last].text += text
		return items
	}
	if text == "" && len(marks) == 0 {
		return items
	}
	return append(items, contentInline{kind: contentText, text: text, code: code, marks: marks})
}

// textblock writes the inline nodes of a paragraph or heading as P reads them. The non-content
// projection comes first - marks the rendering does not write go, and the runs they split join -
// then line feeds are read as the writer reads them, then the final run of breaks goes where some
// other inline node stands before it, and last each soft break reads as the space it is written as.
// Reading line feeds before the final run means a line feed that only breaks before that run goes
// with it, as the writer drops it; reading soft breaks after it means a paragraph that holds breaks
// alone keeps them.
func (w *contentWriter) textblock(children []*Node) {
	items := w.inline[:0]
	for _, child := range children {
		switch child.Type {
		case "text":
			code := containsMark(child.Marks, "inlineCode")
			value := child.Text
			if code {
				value = LoneCRLineFeeds(value)
			}
			items = appendContentText(items, value, contentMarks(child.Marks), code)
		case "hardbreak":
			kind := contentHardBreak
			if attrsOf[HardbreakAttrs](child.Attrs.Core).IsInline.Value() {
				kind = contentSoftBreak
			}
			items = append(items, contentInline{kind: kind})
		default:
			items = append(items, contentInline{kind: contentOther, node: child})
		}
	}
	w.inline = items
	items = w.lineFeeds(items)
	end := len(items)
	for end > 0 && items[end-1].isBreak() {
		end--
	}
	if end > 0 {
		items = items[:end]
	}
	// Merging only shortens the slice, so it is rewritten in place behind the item being read.
	written := items[:0]
	for _, item := range items {
		switch item.kind {
		case contentSoftBreak:
			written = appendContentText(written, " ", nil, false)
		case contentText:
			written = appendContentText(written, item.text, item.marks, item.code)
		default:
			written = append(written, item)
		}
	}
	for _, item := range written {
		switch item.kind {
		case contentText:
			w.open("text")
			w.stringField("text", item.text)
			for _, mark := range item.marks {
				w.buf = append(w.buf, contentMarkTag)
				w.string(mark.typ)
				if mark.typ == "link" {
					w.stringField("href", mark.href)
					w.stringField("title", mark.title)
				}
				w.close()
			}
			w.close()
		case contentHardBreak:
			w.open("hardbreak")
			w.close()
		default:
			w.inlineNode(item.node)
		}
	}
}

// lineFeeds is items with each line feed of text outside code read as writtenLineBreaks reads it: a
// hard break where more than whitespace follows it in the textblock, and the line feed itself
// where nothing but whitespace does. A soft break, a hard break and every other node count as more
// than whitespace.
func (w *contentWriter) lineFeeds(items []contentInline) []contentInline {
	split := false
	for _, item := range items {
		if item.kind == contentText && !item.code && strings.IndexByte(item.text, '\n') >= 0 {
			split = true
			break
		}
	}
	if !split {
		return items
	}
	following := slices.Grow(w.following[:0], len(items))[:len(items)]
	whitespace := true
	for index := len(items) - 1; index >= 0; index-- {
		following[index] = whitespace
		whitespace = whitespace && items[index].kind == contentText && strings.TrimSpace(items[index].text) == ""
	}
	w.following = following
	out := w.written[:0]
	for index, item := range items {
		if item.kind != contentText || item.code || strings.IndexByte(item.text, '\n') < 0 {
			if item.kind == contentText {
				out = appendContentText(out, item.text, item.marks, item.code)
			} else {
				out = append(out, item)
			}
			continue
		}
		value := item.text
		lastNonWhitespace := len(strings.TrimRightFunc(value, unicode.IsSpace))
		start := 0
		for {
			end := strings.IndexByte(value[start:], '\n')
			if end < 0 {
				out = appendContentText(out, value[start:], item.marks, false)
				break
			}
			end += start
			out = appendContentText(out, value[start:end], item.marks, false)
			if lastNonWhitespace <= end+1 && following[index] {
				out = appendContentText(out, "\n", item.marks, false)
			} else {
				out = append(out, contentInline{kind: contentHardBreak})
			}
			start = end + 1
		}
	}
	w.written = out
	return out
}

// inlineNode writes an inline node other than text and breaks with the fields its markdown writes.
func (w *contentWriter) inlineNode(n *Node) {
	w.open(n.Type)
	switch n.Type {
	case "image":
		image := attrsOf[ImageAttrs](n.Attrs.Core)
		w.stringField("src", image.Src.Value())
		w.stringField("alt", image.Alt.Value())
		w.stringField("title", image.Title.Value())
	case "html":
		w.stringField("value", attrsOf[HTMLAttrs](literalLineFeeds(n).Attrs.Core).Value.Value())
	case "footnote_reference":
		w.stringField("label", attrsOf[FootnoteAttrs](n.Attrs.Core).Label.Value())
	}
	w.close()
}
