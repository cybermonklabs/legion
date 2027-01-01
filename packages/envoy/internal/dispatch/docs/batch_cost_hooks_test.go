//go:build testhooks

package docs

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
			read := func(count int) int {
				ops := make([]model.EditOp, count)
				for index := range ops {
					ops[index] = test.op(5 + index*(sections/(more+3)))
				}
				var read atomic.Int64
				stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })
				defer stop()
				batch, err := applyBatch(newBatchTree(tree), ops, nil, notInTransaction)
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

//nolint:paralleltest // The count is of the whole process's work.
func TestTheChecksOfAnEditGoThroughNoWholeDocument(t *testing.T) {
	const sections = 430
	var markdown strings.Builder
	for section := range sections {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d says **what** it says.\n\n- item %[1]d one\n- item %[1]d two\n\n", section)
		if section%10 == 0 {
			fmt.Fprintf(&markdown, ":::ask{#ask-%[1]d urgency=\"med\" multiple=\"false\"}\nQuestion %[1]d?\n\n- one: First.\n- two: Second.\n:::\n\n", section)
		}
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown.String())
	nodes := 0
	tree := liveTree(t, service, artifactID)
	pmdoc.Walk(tree, func(*pmdoc.Node) bool {
		nodes++
		return true
	})
	t.Run("a version", func(t *testing.T) {
		var read atomic.Int64
		stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })
		defer stop()
		if kept, err := keptAskBlocks(t.Context(), nil, artifactID, tree); err != nil || kept != nil {
			t.Fatalf("a document without a kept answer holds %v, %v", kept, err)
		}
		times := float64(read.Load()) / float64(nodes)
		t.Logf("the search for a kept answer reaches %.2f times the %d nodes of its document", times, nodes)
		if times > 0.6 {
			t.Errorf("the search for a kept answer reaches %.2f times the nodes of its document, want at most 0.60", times)
		}
	})
	for _, test := range []struct {
		name string
		ops  []model.EditOp
		most float64
	}{
		{"a replace", []model.EditOp{{Op: "replace", Find: "Paragraph 200 says", With: "Paragraph 200 said"}}, 12.2},
		{"replaces far apart", []model.EditOp{
			{Op: "replace", Find: "Paragraph 20 says", With: "Paragraph 20 said"}, {Op: "replace", Find: "Paragraph 400 says", With: "Paragraph 400 said"},
		}, 13.3},
		{"a replace in a question", []model.EditOp{{Op: "replace", Find: "Question 210", With: "Another question 210"}}, 13},
		{"an insert", []model.EditOp{{Op: "insert", After: "end", Markdown: "More."}}, 14.2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var read atomic.Int64
			stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })
			defer stop()
			if _, err := joinedApplyOps(service, artifactID, test.ops, model.Actor{Kind: "session", ID: "writer"}, nil); err != nil {
				t.Fatal(err)
			}
			times := float64(read.Load()) / float64(nodes)
			t.Logf("the edit reaches %.2f times the %d nodes of its document", times, nodes)
			if times > test.most {
				t.Errorf("the edit reaches %.2f times the nodes of its document, want at most %.2f", times, test.most)
			}
		})
	}
}
