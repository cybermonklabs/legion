//go:build testhooks

package docs

import (
	"encoding/json"
	"fmt"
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
	rendered, err := renderingThatReadsBack(t, valid)
	if err != nil {
		t.Fatal(err)
	}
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
		start.rendered = func() (*pmdoc.RenderedDocument, error) { return rendered, nil }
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
			if each*20 > nodes {
				t.Fatalf("each further operation reads %d nodes of a block of %d, want no more than a twentieth", each, nodes)
			}
		})
	}
}
