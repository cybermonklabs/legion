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

// TaskFormReading is what ReadTaskFormComments read of a text: each inline HTML atom of its
// display parse whose value is exactly TaskFormComment, and whether the parse left a tree to read
// them in at all.
type TaskFormReading struct {
	Comments []TaskFormPlace
	Stopped  bool
	Unread   bool
}

// TaskFormPlace is one inline HTML atom whose value is exactly TaskFormComment.
type TaskFormPlace struct {
	Start, Stop int
	Form        bool
	Closed      bool
}

// ReadTaskFormComments reads markdown as the display read parses it and answers each inline HTML
// atom its tree holds whose value is exactly TaskFormComment (TaskFormReading). The parse is the
// display read's own - its reader (displayReader), its front matter and its normalization
// (text.WithoutLeadingMark, LineFeeds, nulAsReplacement) - and its tree is read before any of the
// drawing's steps and before its conversion: a block that the display read then shows as literal
// text, as it shows a top-level block the schema refuses (an over-wide table row,
// displaySpanNodes), or a whole text whose complete parse the weighed element limit refuses
// (displayRoot), is read here as goldmark parsed it. A parse the element guard stopped part-way is
// Stopped, and nothing gets around the guard to read past it.
//
// It serves a reader that draws a cut of a text, a graph excerpt, and asks which comments of the
// cut are a task's empty first paragraph: the cut's own reading answers that for a comment whose
// paragraph a whole line of the cut closes (Closed), and the reading of the whole text the cut was
// made from answers it for the rest, by each atom's Start. A text that holds no TaskFormComment is
// not parsed at all.
func ReadTaskFormComments(markdown string) (reading TaskFormReading) {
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
	source := []byte(nulAsReplacement(LineFeeds(unmarked)))
	_, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	body := source[rest:]
	root, count, _, err := displayReader.read(body, unclosedFrontmatter, NewWriteBudget(), 0)
	switch {
	case err != nil:
		return TaskFormReading{Unread: true}
	case count != nil && count.stopped:
		return TaskFormReading{Stopped: true}
	}
	var atoms []*ast.RawHTML
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if html, ok := node.(*ast.RawHTML); ok && entering && segmentsText(html.Segments, body) == TaskFormComment {
			atoms = append(atoms, html)
		}
		return ast.WalkContinue, nil
	})
	for _, html := range atoms {
		place := TaskFormPlace{Start: rest + html.Segments.At(0).Start, Stop: rest + html.Segments.At(html.Segments.Len()-1).Stop}
		if paragraph, form := taskFormParagraph(html, body); form {
			place.Form, place.Closed = true, closedWithin(paragraph, body)
		}
		reading.Comments = append(reading.Comments, place)
	}
	return reading
}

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
// TaskFormComment whose Start is in hidden left out of the tree: each Start is one a TaskFormReading
// of the same markdown answered (ReadTaskFormComments), or one of a text the markdown is a prefix
// of. The atom is taken out of goldmark's tree before the drawing converts it (hidingRead), in the
// read of the whole text and in each read of one top-level block the display read falls back to, so
// the paragraph that held it draws empty and every other node is the one DisplayJSON draws. A text
// the display read shows as literal text holds no atom to take out, and draws as DisplayJSON draws
// it. With no Start in hidden it is DisplayJSON.
//
// The tree is one reader's drawing of a cut and is kept in no cache: the display cache keys a tree
// by its text and mode alone, which would answer this tree to a reader of the text's own. It counts
// no build either (DisplayTreeBuilds), as a snippet does not.
func DisplayJSONWithout(markdown string, mode DisplayMode, hidden []int) json.RawMessage {
	if len(hidden) == 0 {
		return DisplayJSON(markdown, mode)
	}
	if markdown == "" {
		return nil
	}
	read := hidingRead{hidden: hidden}
	tree, err := json.Marshal(displayModeSteps(readForDisplay(markdown, mode, &read), mode).toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil
	}
	return tree
}

type hidingRead struct {
	hidden []int
	body   int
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
