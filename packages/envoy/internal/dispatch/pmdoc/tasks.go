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

func CountTasksMarkdown(markdown string) (progress TaskProgress, err error) {
	defer recoverPanic(&progress, &err, "counting task items")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(lineending.ToLF(unmarked))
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

func TaskItemAt(doc *Node, position int) bool {
	path, _ := taskItemPathAt(doc, position)
	return path != nil
}

func SetTaskChecked(doc *Node, position int, checked bool) (*Node, error) {
	return setTaskChecked(doc, position, checked, (*Node).Validate)
}

// SetTaskChecked is SetTaskChecked over d's validated tree: it validates only the top-level block
// the change copied, and takes d's unread blocks from d's layout. A position inside a block no
// edit read is refused with ErrStandIn.
func (d ValidDocument) SetTaskChecked(position int, checked bool) (*Node, error) {
	if d.doc == nil {
		return nil, wantsDocument("SetTaskChecked")
	}
	return setTaskChecked(d.doc, position, checked, d.validateChanged)
}

func setTaskChecked(doc *Node, position int, checked bool, validate func(*Node) error) (*Node, error) {
	path, err := taskItemPathAt(doc, position)
	if err != nil {
		return nil, err
	}
	if path == nil {
		return nil, fmt.Errorf("%w: task item at position %d", ErrTargetNotFound, position)
	}
	out, item := pathCopy(doc, path)
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Checked = Some(checked)
	item.Attrs.Core = core
	item.Attrs = item.Attrs.withoutCarried("checked")
	if err := validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

func taskItemPathAt(doc *Node, position int) ([]int, error) {
	var item []int
	index, err := walkBlockAt(doc, position, func(block, node *Node, path []int, pos int) bool {
		if node.Type != "paragraph" || pos+1 != position {
			return true
		}
		if len(path) == 0 || path[len(path)-1] != 0 {
			return false
		}
		parent := nodeAtPath(block, path[:len(path)-1])
		if _, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get(); parent.Type == "list_item" && task {
			item = slices.Clone(path[:len(path)-1])
		}
		return false
	})
	if err != nil || item == nil {
		return nil, err
	}
	return append([]int{index}, item...), nil
}
