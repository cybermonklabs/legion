//go:build testhooks

package docs

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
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
			read := func(count int) int {
				ops := make([]model.EditOp, count)
				for index := range ops {
					ops[index] = test.op(5 + index*(sections/(more+3)))
				}
				var read atomic.Int64
				stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })
				defer stop()
				batch, err := applyBatch(newBatchTree(tree), ops, nil, "", notInTransaction)
				if err != nil {
					t.Fatal(err)
				}
				if len(batch.unchanged) != 0 {
					t.Fatalf("operations %v changed nothing", batch.unchanged)
				}
				return int(read.Load())
			}
			each := (read(2+more) - read(2)) / more
			t.Logf("each further operation reads %d nodes, and the document holds %d", each, nodes)
			if each*10 > nodes {
				t.Fatalf("each further operation reads %d nodes of a document of %d, want no more than a tenth", each, nodes)
			}
		})
	}
}
