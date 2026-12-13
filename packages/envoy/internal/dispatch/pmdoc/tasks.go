package pmdoc

import (
	"errors"
	"fmt"
	"slices"
)

type TaskProgress struct {
	Done  int
	Total int
}

// CountTasksMarkdown is CountTasks of a stored rendering read as markdown alone: the task items of
// the engine's strict read, spending a read-back's budget, which counts no elements. A document
// the strict reader refuses still has its checkboxes read, from the tree of what the browser draws
// (drawnRead), whose lists are the strict read's. Front matter is read as Parse reads it, and so is
// a byte order mark the markdown starts with, dropped before the first line, so the two agree on
// every document both can read; a task item emptied of its text is skipped as CountTasks skips it.
// What is still an error is a read that fails for another reason than a refusal of the markdown.
func CountTasksMarkdown(markdown string) (progress TaskProgress, err error) {
	reading, err := readOrDrawn(LineFeeds(markdown), readOptions{frontmatter: true, budget: readBackBudget(), at: fromStart})
	if err != nil {
		return TaskProgress{}, err
	}
	return CountTasks(reading.doc), nil
}

// readOrDrawn is readMarkdown under options, or, where the strict reader refuses the markdown for
// its schema (ErrSchema), its read of what the browser draws (drawnRead). Markdown nested past the
// reader's bounds (nestingError) stays refused, as the reader itself refuses it.
func readOrDrawn(markdown string, options readOptions) (engineReading, error) {
	reading, err := readMarkdown(markdown, options)
	var nesting nestingError
	if !errors.Is(err, ErrSchema) || errors.As(err, &nesting) {
		return reading, err
	}
	options.policy = drawnRead
	options.budget = nil
	return readMarkdown(markdown, options)
}

// CountTasks counts the document's task items as its rendering carries them, nested lists and
// lists inside callouts and quotes included. A task item is a list item whose `checked` attribute
// is set (Parse sets it from `- [ ]` and `- [x]`, and leaves it nil for a plain item) and whose
// first paragraph holds text: the renderer writes an item whose first paragraph is empty as a
// plain item (render.go, opensWithEmptyParagraph), so a blank checkbox a browser has just added is
// not a task until it has words, nor is a task emptied of its words above blocks of its own, and
// the count of a live tree equals the count of the markdown its version stores. Code is never a
// list, so nothing inside a code block counts.
func CountTasks(doc *Node) TaskProgress {
	var progress TaskProgress
	Walk(doc, func(node *Node) bool {
		if node.Type != "list_item" {
			return true
		}
		checked, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get()
		if !task || opensWithEmptyParagraph(node) {
			return true
		}
		progress.Total++
		if checked {
			progress.Done++
		}
		return true
	})
	return progress
}

// LeadingTaskCheckbox reports the task checkbox markdown, the text of a list item after its
// marker, opens with, as the parser reads a task item's checkbox: whether it is checked, and how
// many bytes of markdown it spans with the spaces and tabs after it.
func LeadingTaskCheckbox(markdown string) (checked, found bool, width int) {
	const marker = "- "
	reading, err := readMarkdown(marker+markdown, readOptions{policy: drawnRead, syntax: true})
	if err != nil || reading.syntax == nil || len(reading.syntax.Children) == 0 {
		return false, false, 0
	}
	list := reading.syntax.Children[0]
	if list.Type != "list" || len(list.Children) == 0 {
		return false, false, 0
	}
	item := list.Children[0]
	if item.Checked == nil || len(item.Children) == 0 || item.Children[0].Type != "paragraph" {
		return false, false, 0
	}
	text := item.Children[0].Children
	if len(text) == 0 || text[0].From < len(marker) {
		return false, false, 0
	}
	return *item.Checked, true, text[0].From - len(marker)
}

func TaskItemAt(doc *Node, position int) bool {
	return taskItemPathAt(doc, position) != nil
}

func SetTaskChecked(doc *Node, position int, checked bool) (*Node, error) {
	path := taskItemPathAt(doc, position)
	if path == nil {
		return nil, fmt.Errorf("%w: task item at position %d", ErrTargetNotFound, position)
	}
	out := cloneNode(doc)
	item := nodeAtPath(out, path)
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Checked = Some(checked)
	item.Attrs.Core = core
	item.Attrs = item.Attrs.withoutCarried("checked")
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func taskItemPathAt(doc *Node, position int) []int {
	var item []int
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "paragraph" || pos+1 != position {
			return true
		}
		if path[len(path)-1] != 0 {
			return false
		}
		parent := nodeAtPath(doc, path[:len(path)-1])
		if _, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get(); parent.Type == "list_item" && task {
			item = slices.Clone(path[:len(path)-1])
		}
		return false
	})
	return item
}
