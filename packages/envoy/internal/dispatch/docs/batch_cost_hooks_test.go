//go:build testhooks

package docs

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // The count is of the whole process's work.
func TestAnotherOperationOfABatchReadsLittleOfALargeDocument(t *testing.T) {
	const sections, more = 430, 40
	var markdown strings.Builder
	for section := range sections {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d says **what** it says.\n\n- item %[1]d one\n- item %[1]d two\n\n", section)
		fmt.Fprintf(&markdown, "| table %[1]d | b | c |\n| --- | --- | --- |\n| row %[1]d | b | c |\n| last %[1]d | b | c |\n\n", section)
	}
	tree, err := pmdoc.Parse(markdown.String())
	if err != nil {
		t.Fatal(err)
	}
	nodes := 0
	var paragraphs, tables []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		nodes++
		switch {
		case node.Type == "table":
			tables = append(tables, node.ID())
		case node.Type == "paragraph" && strings.HasPrefix(pmdoc.TextContent(node), "Paragraph "):
			paragraphs = append(paragraphs, node.ID())
		}
		return true
	})
	for _, test := range []struct {
		name string
		op   func(section int) model.EditOp
	}{
		{"replace", func(section int) model.EditOp {
			return model.EditOp{Op: "replace", Find: fmt.Sprintf("Paragraph %d says", section), With: "The *passage* says"}
		}},
		{"replace of a list item by its marker", func(section int) model.EditOp {
			return model.EditOp{Op: "replace", Find: fmt.Sprintf("- item %d one", section), With: "- another item"}
		}},
		{"replace of a heading's level", func(section int) model.EditOp {
			return model.EditOp{Op: "replace", Find: fmt.Sprintf("## Section %d", section), With: "### Part"}
		}},
		{"delete of a text", func(section int) model.EditOp {
			return model.EditOp{Op: "delete", Find: fmt.Sprintf("Paragraph %d says ", section)}
		}},
		{"delete of a block", func(section int) model.EditOp { return model.EditOp{Op: "delete", Block: paragraphs[section]} }},
		{"delete_row", func(section int) model.EditOp {
			return model.EditOp{Op: "delete_row", Block: tables[section], Index: json.RawMessage("1")}
		}},
		{"delete_column", func(section int) model.EditOp {
			return model.EditOp{Op: "delete_column", Block: tables[section], Index: json.RawMessage("1")}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			each := nodesReadByAFurtherOperation(t, tree, more, func(at int) model.EditOp { return test.op(5 + at*(sections/(more+3))) })
			t.Logf("each further operation reads %d nodes, and the document holds %d", each, nodes)
			if each*10 > nodes {
				t.Fatalf("each further operation reads %d nodes of a document of %d, want no more than a tenth", each, nodes)
			}
		})
	}
}

func nodesReadByAFurtherOperation(t *testing.T, tree *pmdoc.Node, more int, op func(at int) model.EditOp) int {
	t.Helper()
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	rendered := renderingThatReadsBack(t, valid)
	read := func(count int) int {
		ops := make([]model.EditOp, count)
		for index := range ops {
			ops[index] = op(index)
		}
		var read atomic.Int64
		stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })
		defer stop()
		start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
		if err != nil {
			t.Fatal(err)
		}
		start.rendered = rendered
		batch, err := applyBatch(start, ops, nil, notInTransaction)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.unchanged) != 0 {
			t.Fatalf("operations %v changed nothing", batch.unchanged)
		}
		return int(read.Load())
	}
	return (read(3+more) - read(3)) / more
}

//nolint:paralleltest // The counts are of the whole process's work.
func TestALaterChangeOfABatchCostsNoMoreThanItsSecond(t *testing.T) {
	const tables, rows, most = 4, 600, 96
	document := func(rows int) *batchTree {
		var markdown strings.Builder
		for table := range tables {
			fmt.Fprintf(&markdown, "## Table %d\n\nWhat it holds.\n\n| Key | What it says | Why |\n| --- | --- | --- |\n", table)
			for row := range rows {
				fmt.Fprintf(&markdown, "| key %[2]d of %[1]d | Part %[2]d of table %[1]d says **what** it says. %[3]s | Since %[2]d. |\n", table, row, strings.Repeat("It goes on. ", 28))
			}
			markdown.WriteString("\n")
		}
		tree, err := pmdoc.Parse(markdown.String())
		if err != nil {
			t.Fatal(err)
		}
		valid, err := pmdoc.ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		start := newBatchTree(tree)
		start.rendered = renderingThatReadsBack(t, valid)
		return start
	}
	type work struct{ nodes, bytes int64 }
	type operation func(table, row int) model.EditOp
	of := func(op operation, document *pmdoc.RenderedDocument, rows, changes int) (done work, allocated int64) {
		ops := make([]model.EditOp, changes)
		for at := range ops {
			ops[at] = op(at%tables, (at*rows/most+3)%rows)
		}
		start := newBatchTree(document.Tree)
		start.rendered = document
		var nodes, read atomic.Int64
		for _, stop := range []func(){
			pmdoc.CountTreeWorkForTest(func(visited int) { nodes.Add(int64(visited)) }),
			pmdoc.CountBlockWorkForTest(func(bytes int) { read.Add(int64(bytes)) }),
			pmdoc.CountPartReadsForTest(func(bytes int) { read.Add(int64(bytes)) }),
			pmdoc.CountReadBacksForTest(func(bytes int) { read.Add(int64(bytes)) }),
		} {
			defer stop()
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		batch, err := runBatch(start, ops, nil, newBlockReadBacks(), notInTransaction)
		runtime.ReadMemStats(&after)
		if err != nil || len(batch.unchanged) != 0 {
			t.Fatalf("%d changes: %v, of which %v changed nothing", changes, err, batch.unchanged)
		}
		return work{nodes.Load(), read.Load()}, int64(after.TotalAlloc - before.TotalAlloc)
	}
	large, small := document(rows).rendered, document(rows/20).rendered
	for _, test := range []struct {
		name string
		op   operation
	}{
		{"words of a row", func(table, row int) model.EditOp {
			return model.EditOp{Op: "replace", Find: fmt.Sprintf("Part %d of table %d says", row, table), With: "The *passage* says"}
		}},
		{"a new row", func(table, row int) model.EditOp {
			return model.EditOp{Op: "insert", After: fmt.Sprintf("Part %d of table %d says", row, table), Markdown: "| new | The passage says | it |"}
		}},
	} {
		change := func(document *pmdoc.RenderedDocument, rows, at int) work {
			with, _ := of(test.op, document, rows, at)
			without, _ := of(test.op, document, rows, at-1)
			return work{with.nodes - without.nodes, with.bytes - without.bytes}
		}
		second := change(large, rows, 2)
		t.Logf("%s, change 2: %+v in a document of %d bytes", test.name, second, len(large.Markdown))
		for _, at := range []int{20, 60, most} {
			inLarge, inSmall := change(large, rows, at), change(small, rows/20, at)
			t.Logf("%s, change %d: %+v in a document of %d bytes, %+v in one of %d", test.name, at, inLarge, len(large.Markdown), inSmall, len(small.Markdown))
			if inLarge.nodes > second.nodes || inLarge.bytes > second.bytes+second.bytes/10 || inLarge.nodes > inSmall.nodes+inSmall.nodes/10 || inLarge.bytes > inSmall.bytes+inSmall.bytes/10 {
				t.Errorf("%s: change %d of a batch costs %+v, want no more than the second, %+v, or than in a small document, %+v", test.name, at, inLarge, second, inSmall)
			}
		}
		each := int64(math.MaxInt64)
		for range 3 {
			_, all := of(test.op, large, rows, most)
			_, first := of(test.op, large, rows, 2)
			each = min(each, (all-first)/(most-2))
		}
		t.Logf("%s: a later change allocates %d bytes on average", test.name, each)
		if each > int64(len(large.Markdown)) {
			t.Errorf("%s: a later change of a batch allocates %d bytes on average, more than its document of %d", test.name, each, len(large.Markdown))
		}
	}
}

//nolint:paralleltest // The count is of the whole process's work.
func TestAReplacementInAParagraphWithoutAnIDReadsLittleOfTheDocument(t *testing.T) {
	const rows, more = 900, 40
	var markdown strings.Builder
	for word := range more + 4 {
		fmt.Fprintf(&markdown, "word %d; ", word)
	}
	markdown.WriteString("end.\n\n| Key | What it says | Why |\n| --- | --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&markdown, "| key %[1]d | Part %[1]d says **what** it says, in `code`. | Since %[1]d. |\n", row)
	}
	tree, err := pmdoc.Parse(markdown.String())
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].SetID("held")
	nodes := 0
	pmdoc.Walk(tree, func(*pmdoc.Node) bool { nodes++; return true })
	each := nodesReadByAFurtherOperation(t, tree, more, func(at int) model.EditOp {
		switch {
		case at == 0:
			return model.EditOp{Op: "retype", Block: "held", Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}}
		case at%2 == 1:
			return model.EditOp{Op: "replace", Find: fmt.Sprintf("Part %d says", at), With: "The *passage* says"}
		}
		return model.EditOp{Op: "replace", Find: fmt.Sprintf("word %d;", at), With: "one\n\ntwo"}
	})
	t.Logf("each further operation reads %d nodes, and the document holds %d", each, nodes)
	if each*10 > nodes {
		t.Fatalf("each further operation reads %d nodes of a document of %d, want no more than a tenth", each, nodes)
	}
}

//nolint:paralleltest // The count is of the whole process's work.
func TestAReplacementByManyBlocksReadsEachOfThemAFewTimes(t *testing.T) {
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\n%s\n:::\n\n"
	for name, behind := range map[string]string{"a callout": "", "a callout whose id another one has too": fmt.Sprintf(callout, "Other.")} {
		t.Run(name, func(t *testing.T) {
			read := func(blocks int) int {
				tree, err := pmdoc.Parse(fmt.Sprintf(callout, "Before.\n\nalpha\n\nAfter.") + behind + "Last.\n")
				if err != nil {
					t.Fatal(err)
				}
				if behind != "" {
					tree.Children[1].SetID(tree.Children[0].ID())
				}
				var with strings.Builder
				for block := range blocks {
					fmt.Fprintf(&with, "New %d.\n\n", block)
				}
				start := newBatchTree(tree)
				var read atomic.Int64
				defer pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })()
				batch, err := applyBatch(start, []model.EditOp{{Op: "replace", Find: "alpha", With: strings.TrimSpace(with.String())}}, nil, notInTransaction)
				if err != nil {
					t.Fatal(err)
				}
				if held := len(batch.tree.Children[0].Children); held != blocks+2 {
					t.Fatalf("the callout holds %d blocks, want %d", held, blocks+2)
				}
				return int(read.Load())
			}
			few, many := read(100), read(400)
			t.Logf("a replacement by 100 blocks reads %d nodes, by 400 blocks %d", few, many)
			if many > 5*few {
				t.Errorf("a replacement by 400 blocks reads %d nodes, and one by 100 blocks %d, want four times as many", many, few)
			}
		})
	}
}

//nolint:paralleltest // The count is of the whole process's work.
func TestAnotherOperationOfABatchReadsLittleOfALargeBlock(t *testing.T) {
	const parts, more = 900, 40
	var table, container strings.Builder
	table.WriteString("| Key | What it says | Why |\n| --- | --- | --- |\n")
	container.WriteString(":::plan_task{#big}\n")
	for part := range parts {
		fmt.Fprintf(&table, "| key %[1]d | Part %[1]d says **what** it says, in `code`. | Since %[1]d. |\n", part)
		fmt.Fprintf(&container, "Part %[1]d says **what** it says, in `code` and in *other* words.\n\n", part)
	}
	container.WriteString(":::\n")
	says := func(at int) string { return fmt.Sprintf("Part %d says", at) }
	replace := func(_ []string, at int) model.EditOp {
		return model.EditOp{Op: "replace", Find: says(at), With: "The *passage* says"}
	}
	for _, test := range []struct {
		name, markdown, kind string
		op                   func(ids []string, at int) model.EditOp
	}{
		{"replace in a row", table.String(), "table", replace},
		{"insert of a row", table.String(), "table", func(_ []string, at int) model.EditOp {
			return model.EditOp{Op: "insert", After: says(at), Markdown: "| new | The passage says | it |"}
		}},
		{"delete_row", table.String(), "table", func(ids []string, at int) model.EditOp {
			return model.EditOp{Op: "delete_row", Block: ids[0], Index: json.RawMessage(strconv.Itoa(at))}
		}},
		{"replace in a child", container.String(), "paragraph", replace},
		{"insert of a child", container.String(), "paragraph", func(_ []string, at int) model.EditOp {
			return model.EditOp{Op: "insert", After: says(at), Markdown: "The passage says."}
		}},
		{"delete of a child", container.String(), "paragraph", func(ids []string, at int) model.EditOp {
			return model.EditOp{Op: "delete", Block: ids[at]}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := pmdoc.Parse("Before.\n\n" + test.markdown + "\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			nodes := 0
			var ids []string
			pmdoc.Walk(tree.Children[1], func(node *pmdoc.Node) bool {
				nodes++
				if node.Type == test.kind {
					ids = append(ids, node.ID())
				}
				if node.Type == "text" && strings.HasPrefix(node.Text, says(1)+" ") {
					attrs := pmdoc.RecordMarkAttrs{ID: pmdoc.Some("m1"), By: pmdoc.Some("user:alice")}
					node.Marks = append(node.Marks, pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: attrs}})
				}
				return true
			})
			each := nodesReadByAFurtherOperation(t, tree, more, func(at int) model.EditOp {
				return test.op(ids, 5+at*(parts/(more+3)))
			})
			t.Logf("each further operation reads %d nodes, and the block holds %d", each, nodes)
			if each*10 > nodes {
				t.Fatalf("each further operation reads %d nodes of a block of %d, want no more than a tenth", each, nodes)
			}
		})
	}
}
