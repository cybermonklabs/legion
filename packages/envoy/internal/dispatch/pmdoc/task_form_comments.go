package pmdoc

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const TaskFormComment = "<!-- -->"

type TaskFormReading struct {
	Comments []TaskFormPlace
	Stopped  bool
	Unread   bool
}

type TaskFormPlace struct {
	Start, Stop int
	Form        bool
	Closed      bool
}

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
	source := []byte(nulAsReplacement(lineending.ToLF(unmarked)))
	_, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	body := source[rest:]
	budget := NewWriteBudget()
	root, count, _, err := displayReader.read(body, unclosedFrontmatter, budget, 0)
	switch {
	case err != nil:
		return TaskFormReading{Unread: true}
	case count != nil && count.stopped:
		return TaskFormReading{Stopped: true}
	case !budget.spendDisplayLinks(root):
		return TaskFormReading{Unread: true}
	}
	var atoms []*ast.RawHTML
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if html, ok := node.(*ast.RawHTML); ok && entering && segmentsText(html.Segments, body) == TaskFormComment {
			atoms = append(atoms, html)
		}
		return ast.WalkContinue, nil
	})
	forms := map[ast.Node]bool{}
	for _, html := range atoms {
		place := TaskFormPlace{Start: rest + html.Segments.At(0).Start, Stop: rest + html.Segments.At(html.Segments.Len()-1).Stop}
		if paragraph := taskFormFirstParagraph(html); paragraph != nil {
			form, read := forms[paragraph]
			if !read {
				form = holdsOnlyTheTaskForm(paragraph, body)
				forms[paragraph] = form
			}
			if form {
				place.Form, place.Closed = true, closedWithin(paragraph, body)
			}
		}
		reading.Comments = append(reading.Comments, place)
	}
	return reading
}

func holdsOnlyTheTaskForm(paragraph ast.Node, source []byte) bool {
	if opensPastMarkBound(paragraph, source, 0, 0) {
		return false
	}
	content, err := parseInline(paragraph, source, nil, nil)
	return err == nil && len(content) == 1 && content[0].Type == "html" &&
		attrsOf[HTMLAttrs](content[0].Attrs.Core).Value.Value() == TaskFormComment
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

func DisplayJSONWithout(markdown string, mode DisplayMode, hidden []int) json.RawMessage {
	if markdown == "" {
		return nil
	}
	if len(hidden) == 0 {
		return DisplayJSONOf(TextSum(markdown), markdown, mode)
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
