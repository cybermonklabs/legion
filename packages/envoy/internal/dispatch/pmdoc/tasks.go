package pmdoc

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type TaskProgress struct {
	Done  int
	Total int
}

var taskBox = regexp.MustCompile(`\[[ \txX]\]`)

func CountTasksMarkdown(markdown string) (progress TaskProgress, err error) {
	defer recoverPanic(&progress, &err, "counting task items")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(lineending.ToLF(unmarked))
	if !taskBox.Match(source) {
		return TaskProgress{}, nil
	}
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, _, _, err := blockReader.read(source[rest:], unclosed, readBackBudget(), 0)
	if err != nil {
		return TaskProgress{}, err
	}
	err = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		item, ok := node.(*ast.ListItem)
		if !ok {
			return ast.WalkContinue, nil
		}
		checkbox := taskCheckbox(item)
		if checkbox == nil {
			return ast.WalkContinue, nil
		}
		if checkbox.NextSibling() == nil && item.FirstChild().NextSibling() == nil {
			return ast.WalkContinue, nil
		}
		progress.Total++
		if checkbox.IsChecked {
			progress.Done++
		}
		return ast.WalkContinue, nil
	})
	return progress, err
}

func taskCheckbox(item *ast.ListItem) *extensionast.TaskCheckBox {
	first := item.FirstChild()
	if first == nil {
		return nil
	}
	checkbox, _ := first.FirstChild().(*extensionast.TaskCheckBox)
	return checkbox
}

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

var leadingTaskCheckbox = regexp.MustCompile(`^\[([ xX])\][ \t]+`)

func LeadingTaskCheckbox(markdown string) (checked, found bool, width int) {
	match := leadingTaskCheckbox.FindStringSubmatch(markdown)
	if match == nil {
		return false, false, 0
	}
	return match[1] != " ", true, len(match[0])
}

func (d ValidDocument) TaskItemAt(position int) bool {
	return d.taskItemPathAt(position) != nil
}

// TaskCheckedAt says whether the box of the task item whose text starts at position is ticked. task is false
// where no task item's text starts there.
func (d ValidDocument) TaskCheckedAt(position int) (checked, task bool) {
	path := d.taskItemPathAt(position)
	if path == nil {
		return false, false
	}
	return attrsOf[ListItemAttrs](nodeAtPath(d.doc, path).Attrs.Core).Checked.Get()
}

func (d ValidDocument) SetTaskChecked(position int, checked bool) (*Node, error) {
	path := d.taskItemPathAt(position)
	if path == nil {
		return nil, fmt.Errorf("%w: task item at position %d", ErrTargetNotFound, position)
	}
	out, item := pathCopy(d.doc, path)
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Checked = Some(checked)
	item.Attrs.Core = core
	item.Attrs = item.Attrs.withoutCarried("checked")
	if err := d.validateChanged(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (d ValidDocument) taskItemPathAt(position int) []int {
	var item []int
	d.near(Range{From: position, To: position})(func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "paragraph" || pos+1 != position {
			return true
		}
		if path[len(path)-1] != 0 {
			return false
		}
		parent := nodeAtPath(d.doc, path[:len(path)-1])
		if _, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get(); parent.Type == "list_item" && task {
			item = slices.Clone(path[:len(path)-1])
		}
		return false
	})
	return item
}
