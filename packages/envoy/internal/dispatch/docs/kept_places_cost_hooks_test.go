//go:build testhooks

package docs

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // The count is of the whole process's work.
func TestACommentInEachChangedItemOfAListAddsNoReadBackOfTheList(t *testing.T) {
	const items, changes = 60, 20
	var markdown strings.Builder
	for item := range items {
		fmt.Fprintf(&markdown, "- Item %d says what it says.\n", item)
	}
	plain, err := pmdoc.ParseWithBlockIDs(markdown.String(), pmdoc.MintBlockID)
	if err != nil {
		t.Fatal(err)
	}
	blocks := textblocksOf(plain)
	marked := plain
	ops := make([]model.EditOp, changes)
	for at := range ops {
		marked = withCommentOn(marked, fmt.Sprint("c", at), rangeOfWords(marked, blocks[at].ID(), 0, 3))
		ops[at] = model.EditOp{Op: "replace", Find: pmdoc.TextContent(blocks[at]), With: "Now: " + pmdoc.TextContent(blocks[at])}
	}
	count := countBlockReadBacks(t)
	read := func(tree *pmdoc.Node, kept int) int64 {
		valid, err := pmdoc.ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
		if err != nil {
			t.Fatal(err)
		}
		before := count.Load()
		batch, err := runBatch(start, ops, nil, newBlockReadBacks(), notInTransaction)
		if err != nil {
			t.Fatal(err)
		}
		if placed := len(pmdoc.ListMarks(batch.tree)); placed != kept {
			t.Fatalf("%d comments have a place after the edit, want %d", placed, kept)
		}
		return count.Load() - before
	}
	without, with := read(plain, 0), read(marked, changes)
	t.Logf("%d changes of one list read it back %d times without a comment, and %d times with one in each item", changes, without, with)
	if with != without {
		t.Errorf("%d changes of one list read it back %d times with a comment in each item, want %d as without one", changes, with, without)
	}
}

func startOfAnEdit(valid pmdoc.ValidDocument) (*batchTree, error) {
	return editTree(valid, func() (*pmdoc.Node, error) { return valid.Node(), nil })
}

func startOfTheCheckBeforeAnEdit(valid pmdoc.ValidDocument) (*batchTree, error) {
	return newBatchTree(valid.Node()), nil
}

//nolint:paralleltest // The count is of the whole process's work.
func TestALaterChangeOfACommentedRowReadsNoMoreOfItsTableThanTheSecond(t *testing.T) {
	const rows, most = 2000, 96
	var markdown strings.Builder
	markdown.WriteString("| Key | What it says | Why |\n| --- | --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&markdown, "| key %[1]d | Part %[1]d says **what** it says. %[2]s | Since %[1]d. |\n", row, strings.Repeat("It goes on. ", 28))
	}
	plain, err := pmdoc.ParseWithBlockIDs(markdown.String(), pmdoc.MintBlockID)
	if err != nil {
		t.Fatal(err)
	}
	row := func(at int) int { return (at*rows/most + 3) % rows }
	commented := map[int]bool{}
	for at := range most {
		commented[row(at)] = true
	}
	marked := plain.Clone()
	pmdoc.Walk(marked, func(node *pmdoc.Node) bool {
		var at int
		if _, err := fmt.Sscanf(node.Text, "Part %d says", &at); node.Type == "text" && err == nil && commented[at] {
			pmdoc.AddMarks(node, []pmdoc.Mark{MarkSpec{Kind: MarkComment, ID: fmt.Sprint("c", at), By: model.Actor{Kind: "user", ID: "alice"}}.pmMark()})
		}
		return true
	})
	besides := withCommentOn(plain, "c0", rangeOfWords(plain, textblocksOf(plain)[4].ID(), 0, 2))
	for _, test := range []struct {
		name string
		tree *pmdoc.Node
		kept int
		read func(valid pmdoc.ValidDocument) (*batchTree, error)
	}{
		{"no comment", plain, 0, startOfAnEdit}, {"a comment in another row", besides, 1, startOfAnEdit}, {"a comment in each changed row", marked, most, startOfAnEdit},
		{"a comment in each changed row, in the check before a guarded edit", marked, most, startOfTheCheckBeforeAnEdit},
	} {
		t.Run(test.name, func(t *testing.T) {
			valid, err := pmdoc.ValidateDocument(test.tree, "test")
			if err != nil {
				t.Fatal(err)
			}
			rendered, nodes := renderingThatReadsBack(t, valid), 0
			pmdoc.Walk(test.tree, func(*pmdoc.Node) bool { nodes++; return true })
			read := func(changes int) int {
				ops := make([]model.EditOp, changes)
				for at := range ops {
					ops[at] = model.EditOp{Op: "replace", Find: fmt.Sprintf("Part %d says **what** it says.", row(at)), With: fmt.Sprintf("Now: Part %d says **what** it says, again.", row(at))}
				}
				start, err := test.read(valid)
				if err != nil {
					t.Fatal(err)
				}
				start.rendered = rendered
				var visited atomic.Int64
				defer pmdoc.CountTreeWorkForTest(func(count int) { visited.Add(int64(count)) })()
				batch, err := runBatch(start, ops, nil, newBlockReadBacks(), notInTransaction)
				if err != nil {
					t.Fatal(err)
				}
				if kept := len(pmdoc.ListMarks(batch.tree)); kept != test.kept {
					t.Fatalf("%d comments have a place after %d changes, want %d", kept, changes, test.kept)
				}
				return int(visited.Load())
			}
			second := read(2) - read(1)
			for _, at := range []int{2, 60, most} {
				each := read(at) - read(at-1)
				t.Logf("change %d visits %d nodes of a document of %d nodes and %d bytes", at, each, nodes, markdown.Len())
				if at > 2 && (each > second || each*20 > nodes) {
					t.Errorf("change %d visits %d nodes, want no more than the second, %d, and than a twentieth of the document, %d", at, each, second, nodes)
				}
			}
		})
	}
}
