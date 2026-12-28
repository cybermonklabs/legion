package pmdoc

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type TaskProgress struct {
	Done  int
	Total int
}

func CountTasksMarkdown(markdown string) (TaskProgress, error) {
	return CurrentSchemaContext().CountTasksMarkdown(markdown)
}

// CountTasksMarkdown counts the task items of markdown under this context.
func (c SchemaContext) CountTasksMarkdown(markdown string) (progress TaskProgress, err error) {
	defer recoverPanic(&progress, &err, "counting task items")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(LineFeeds(unmarked))
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, _, _, err := blockReader.readWithManifest(c.manifest, source[rest:], unclosed, readBackBudget(), 0)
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
	return taskItemPathAt(doc, position) != nil
}

// SetTaskChecked returns a copy of doc with the box of the task item whose text begins at position
// set to checked. It copies the path to that item and shares every node off it with doc, as an
// operation on a document does (pathCopy): doc is left as it was, and a block of a sparse document
// no edit read stays the stand-in it is.
func (c SchemaContext) SetTaskChecked(sparse *SparseDocument, position int, checked bool) (*SparseDocument, error) {
	doc := sparse.node()
	path := taskItemPathAt(doc, position)
	if path == nil {
		return nil, fmt.Errorf("%w: task item at position %d", ErrTargetNotFound, position)
	}
	out, item := pathCopy(doc, path)
	core := attrsOf[ListItemAttrs](item.Attrs.Core)
	core.Checked = Some(checked)
	item.Attrs.Core = core
	item.Attrs = item.Attrs.withoutCarried("checked")
	if err := c.manifest.validateChanged(out, path[0]); err != nil {
		return nil, err
	}
	return sparse.derived(out), nil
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
