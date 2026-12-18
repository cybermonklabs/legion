package pmdoc

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TaskFormComment is the HTML comment a checked or unchecked task whose first paragraph is empty
// is written with: the box, this comment on the marker line, and the task's blocks on the lines
// after it (`- [x] <!-- -->`). GFM reads a task's box only where it opens a paragraph, so the
// comment holds the paragraph the box needs. A drawing of such a task shows that paragraph empty,
// while the tree, the stored markdown and every source output keep the comment.
const TaskFormComment = "<!-- -->"

// TaskFormReading is what DisplayGrammar.ReadTaskFormComments read of a text: each inline HTML atom
// of its display parse whose value is exactly TaskFormComment, and whether the parse left a tree to
// read them in at all.
type TaskFormReading struct {
	// Comments is each such atom, in the order of the text.
	Comments []TaskFormPlace
	// Stopped says the element guard stopped the parse part-way (parseCount.stopped), so the tree
	// reaches only part of the text. Such a reading holds no comment: what the part read holds says
	// nothing of how the whole text reads.
	Stopped bool
	// Unread says the parse left no tree at all: the reader refused the text, or panicked.
	Unread bool
}

// TaskFormPlace is one inline HTML atom whose value is exactly TaskFormComment.
type TaskFormPlace struct {
	// Start and Stop are the atom's bytes [Start, Stop) in the text as the display read in the
	// reading's grammar reads it, without the one U+FEFF it may start with, with its line endings
	// as that read writes them (DisplayGrammar.LineFeeds) and U+FFFD for each U+0000
	// (ReadForDisplay). A text and a prefix of it read in one grammar give each atom inside the
	// prefix the same Start.
	Start, Stop int
	// Source is the atom's first byte in the markdown the reading was given, its byte order mark
	// included: Start mapped back through the read's line endings and replacements (offsetsBack).
	// A text and a prefix of it give each atom inside the prefix the same Source in any two
	// grammars, where their Starts can differ by the carriage returns one keeps in a formula's
	// body and the other writes as line feeds, a cut grammar's reading of a formula the prefix
	// leaves open among them.
	Source int
	// Form says the atom is all that a task's first paragraph holds: the paragraph is the first
	// child of a list item whose box is read (`[ ]`, `[x]` or `[X]`), and the paragraph's content
	// converts to the one html node the atom is, as the tree the read draws would hold it. It is
	// the predicate the browser draws such a paragraph by (isTaskFormCommentParagraph in
	// proof-editor's task-form-comment.ts), read on goldmark's tree before its conversion.
	Form bool
	// Closed says, of a Form atom, that a line after the last line of its paragraph stands whole in
	// the text, its own line feed included. Goldmark ended the paragraph before that line, so the
	// line is blank or opens a block that interrupts the paragraph, and no text after the line can
	// add to the paragraph.
	Closed bool
}

// ReadTaskFormComments reads markdown as the display read in g parses it and answers each inline
// HTML atom its tree holds whose value is exactly TaskFormComment (TaskFormReading). The parse is
// the display read's own - g's reader, its front matter and its normalization
// (text.WithoutLeadingMark, DisplayGrammar.LineFeeds, nulAsReplacement) - so each atom's Start is
// where a display read in g finds it (DisplayGrammar.DisplayJSONWithout), and a block that only
// g's math opens or closes decides the comment as that read draws it. Its tree is read before any
// of the drawing's steps and before its conversion: a block that the display read then shows as
// literal text, as it shows a top-level block the schema refuses (an over-wide table row,
// displaySpanNodes), or a whole text whose complete parse the weighed element limit refuses
// (displayRoot), is read here as goldmark parsed it. A parse the element guard stopped part-way is
// Stopped, and nothing gets around the guard to read past it.
//
// It serves a reader that draws a cut of a text, a graph excerpt, and asks which comments of the
// cut are a task's empty first paragraph: the cut's own reading answers that for a comment whose
// paragraph a whole line of the cut closes (Closed), and the reading of the whole text the cut was
// made from answers it for the rest, by each atom's Source. A text that holds no TaskFormComment is
// not parsed at all.
func (g DisplayGrammar) ReadTaskFormComments(markdown string) (reading TaskFormReading) {
	if !strings.Contains(markdown, TaskFormComment) {
		return TaskFormReading{}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("pmdoc: the read of a text's task-form comments panicked", "panic", recovered, "stack", string(debug.Stack()))
			reading = TaskFormReading{Unread: true}
		}
	}()
	unmarked, _ := text.WithoutLeadingMark(markdown)
	lineFed, err := g.reader().lineFeeds(unmarked, true, keepLeadingMark)
	if err != nil {
		return TaskFormReading{Unread: true}
	}
	source := []byte(nulAsReplacement(lineFed))
	back, mark := offsetsBack(markdown, lineFed)
	_, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	body := source[rest:]
	root, count, _, err := g.reader().read(body, unclosedFrontmatter, NewWriteBudget(), 0)
	switch {
	case err != nil:
		return TaskFormReading{Unread: true}
	case count != nil && count.stopped:
		return TaskFormReading{Stopped: true}
	}
	// The atoms are found first and read after the walk: reading one converts its paragraph's
	// inline content (taskFormParagraph), which trims the segments of that paragraph's text.
	var atoms []*ast.RawHTML
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if html, ok := node.(*ast.RawHTML); ok && entering && segmentsText(html.Segments, body) == TaskFormComment {
			atoms = append(atoms, html)
		}
		return ast.WalkContinue, nil
	})
	for _, html := range atoms {
		place := TaskFormPlace{Start: rest + html.Segments.At(0).Start, Stop: rest + html.Segments.At(html.Segments.Len()-1).Stop}
		place.Source = place.Start + mark
		if back != nil {
			place.Source = back[place.Start]
		}
		if paragraph, form := taskFormParagraph(html, body); form {
			place.Form, place.Closed = true, closedWithin(paragraph, body)
		}
		reading.Comments = append(reading.Comments, place)
	}
	return reading
}

// taskFormParagraph is the paragraph html stands in, and whether that paragraph is a task's first
// paragraph whose whole content is html: the first child of a list item with a box
// (taskCheckbox), whose inline content converts (parseInline) to exactly one html node, of value
// TaskFormComment. The conversion is the one the drawing makes of the paragraph, so a mark around
// the atom, which the converted node does not carry, and an anchor's span, which converts to a
// mark and no node, leave it the paragraph's one node, as the tree the read draws holds it; any
// other content, text, a break, a second atom or a footnote's call among them, makes another node
// or refuses, and the paragraph is no task's empty one.
func taskFormParagraph(html *ast.RawHTML, source []byte) (ast.Node, bool) {
	paragraph := taskFormFirstParagraph(html)
	if paragraph == nil {
		return nil, false
	}
	content, err := parseInline(paragraph, source, nil, nil)
	if err != nil || len(content) != 1 || content[0].Type != "html" {
		return nil, false
	}
	return paragraph, attrsOf[HTMLAttrs](content[0].Attrs.Core).Value.Value() == TaskFormComment
}

// taskFormFirstParagraph is the original AST ownership half of taskFormParagraph. The search
// side collector uses it without converting or modifying a paragraph before the display read.
func taskFormFirstParagraph(html *ast.RawHTML) ast.Node {
	paragraph := ast.Node(html)
	for paragraph != nil && paragraph.Type() == ast.TypeInline {
		paragraph = paragraph.Parent()
	}
	if paragraph == nil || paragraph.Kind() != ast.KindParagraph && paragraph.Kind() != ast.KindTextBlock {
		return nil
	}
	item, ok := paragraph.Parent().(*ast.ListItem)
	if !ok || item.FirstChild() != paragraph || taskCheckbox(item) == nil {
		return nil
	}
	return paragraph
}

// closedWithin says whether a whole line, its line feed included, stands in source after the last
// line of paragraph: the line goldmark ended the paragraph before.
func closedWithin(paragraph ast.Node, source []byte) bool {
	lines := paragraph.Lines()
	if lines.Len() == 0 {
		return false
	}
	start := lines.At(lines.Len() - 1).Start
	end := bytes.IndexByte(source[start:], '\n')
	if end < 0 {
		return false
	}
	return bytes.IndexByte(source[start+end+1:], '\n') >= 0
}

// DisplayJSONWithout is DisplayJSON of markdown in mode with each inline HTML atom of value
// TaskFormComment whose Start is in hidden left out of the tree: each Start is one a
// TaskFormReading of the same markdown answered (DisplayGrammar.ReadTaskFormComments), or one of a
// text the markdown is a prefix of. The atom is taken out of goldmark's tree before the drawing
// converts it (hidingRead), in the read of the whole text and in each read of one top-level block
// the display read falls back to, so the paragraph that held it draws empty and every other node is
// the one DisplayJSON draws. A text the display read shows as literal text holds no atom to take
// out, and draws as DisplayJSON draws it. With no Start in hidden it is DisplayJSON. It reads text
// with no stamp in this build's grammar (DisplayGrammarNow); a cut of a stored version reads in its
// own through DisplayGrammar.DisplayJSONWithout.
//
// The tree is one reader's drawing of a cut and is kept in no cache: the display cache keys a tree
// by its text and mode alone, which would answer this tree to a reader of the text's own. It counts
// no build either (DisplayTreeBuilds), as a snippet does not.
func DisplayJSONWithout(markdown string, mode DisplayMode, hidden []int) json.RawMessage {
	return DisplayGrammarNow().DisplayJSONWithout(markdown, mode, hidden)
}

// DisplayJSONWithout is DisplayJSONWithout read in g.
func (g DisplayGrammar) DisplayJSONWithout(markdown string, mode DisplayMode, hidden []int) json.RawMessage {
	if len(hidden) == 0 {
		return g.DisplayJSON(markdown, mode)
	}
	if markdown == "" {
		return nil
	}
	read := hidingRead{hidden: hidden}
	doc, _ := readForDisplay(markdown, mode, g, &read)
	tree, err := json.Marshal(displayModeSteps(doc, mode).toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil
	}
	return tree
}

// hidingRead is DisplayJSONWithout's visitor of the display read (displayVisitor): it takes each
// inline HTML atom of value TaskFormComment that starts at one of hidden out of every tree the read
// parses, before the drawing converts that tree.
type hidingRead struct {
	hidden []int
	// body is where the body starts in the text, past the front matter.
	body int
}

func (read *hidingRead) spans(body int, _ []textRange) {
	read.body = body
}

func (read *hidingRead) parsed(root ast.Node, body []byte, offset int) {
	var taken []ast.Node
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		html, ok := node.(*ast.RawHTML)
		if ok && entering && slices.Contains(read.hidden, read.body+offset+html.Segments.At(0).Start) &&
			segmentsText(html.Segments, body) == TaskFormComment {
			taken = append(taken, html)
		}
		return ast.WalkContinue, nil
	})
	for _, node := range taken {
		node.Parent().RemoveChild(node.Parent(), node)
	}
}

func (*hidingRead) drawn(ast.Node, []byte, int) {}

func (*hidingRead) literal() {}
