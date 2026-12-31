//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestIssueTreePreparationChargesEveryRepeatedTree(t *testing.T) {
	t.Parallel()
	const text = "A **shared** title & value."
	newNode := func() displaymodel.IssueTreeNode {
		return displaymodel.IssueTreeNode{
			Kind: "risk", ID: "repeated", Text: text,
			Attributes: map[string]string{"heading": text, "early_warning": text, "prevention": text},
			Parent:     &displaymodel.IssueTreeParent{Kind: "issue", ID: "TREE-1", FirstLine: text},
			Child:      &model.IssueChild{Key: "TREE-2", Title: text, Blockers: []model.IssueBlocker{{Key: "TREE-3", Title: text}}},
		}
	}
	plain := newNode()
	plainJSON, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	tree := pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil)
	want := newNode()
	want.TextTree = displaymodel.DisplayTree(tree)
	want.AttributeTrees = map[string]displaymodel.DisplayTree{}
	for _, field := range []string{"heading", "early_warning", "prevention"} {
		want.AttributeTrees[field] = displaymodel.DisplayTree(tree)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	exact := len(plainJSON) + 4*len(tree) + len(`,"text_tree":`) +
		len(`,"attribute_trees":{"heading":,"early_warning":,"prevention":}`)
	if len(encoded) != exact {
		t.Fatalf("wire accounting: got %d, want independently framed %d", len(encoded), exact)
	}
	source := *issues.NewIssueTreeTextSourceForTest(issues.IssueTreeTextSourceFieldsForTest{Trees: true})
	got := newNode()
	if err := source.Prepare(t.Context(), &got, exact); err != nil {
		t.Fatalf("exact fit: %v", err)
	}
	actual, err := json.Marshal(got)
	if err != nil || !bytes.Equal(actual, encoded) {
		t.Fatalf("prepared tree = %s, err %v; want %s", actual, err, encoded)
	}
	short := newNode()
	if err := source.Prepare(t.Context(), &short, exact-1); !errors.Is(err, issuetree.ErrNodeTooLarge) {
		t.Fatalf("one byte short: %v, want ErrNodeTooLarge", err)
	}
}

func TestBoundedBlockTreeKeepsFootnotesAtTheFinalTreeBudget(t *testing.T) {
	t.Parallel()
	const block = ":::requirement{#r}\nRead the note[^a\\]b].\n:::"
	labels := make([]string, 32)
	var definitions strings.Builder
	for index := range labels {
		var label strings.Builder
		for bit := range 5 {
			if index&(1<<bit) == 0 {
				label.WriteByte('a')
			} else {
				label.WriteByte('A')
			}
		}
		labels[index] = label.String()
		fmt.Fprintf(&definitions, "\n\n[^%s]: Definition %d.", labels[index], index)
	}
	for _, test := range []struct {
		name, document, markdown, blockID string
		wantLabels                        []string
	}{
		{name: "called", document: block + "\n\n[^a\\]b]: The indexed definition.", markdown: block, blockID: "r", wantLabels: []string{"a]b"}},
		{name: "written", document: "Read the note[^aaaaa]." + definitions.String(), markdown: "Read the note[^aaaaa].", blockID: "absent", wantLabels: labels},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := core.ReadFootnoteParseForTest(t.Context(), test.document, true, true)
			if err != nil {
				t.Fatal(err)
			}
			sources := core.FootnotesCalledInForTest(parsed, map[int]core.DrawnTextForTest{
				0: *core.NewDrawnTextForTest(core.DrawnTextFieldsForTest{Block: refs.DocumentBlock{BlockID: test.blockID}, Text: test.markdown}),
			})
			source := sources[0]
			if !slices.Equal(core.BlockTreeSourceLabelsForTest(&source), test.wantLabels) {
				t.Fatalf("source labels = %q, want %q", core.BlockTreeSourceLabelsForTest(&source), test.wantLabels)
			}
			(*core.BlockTreeSourcePieceForTest(&source)) = true
			markdown := pmdoc.PieceMarkdown(test.markdown)
			augmented := pmdoc.WithStandInDefinitions(markdown, core.BlockTreeSourceLabelsForTest(&source))
			want, stripped := core.WithoutStandInDefinitionsForTest(pmdoc.DisplayJSONWithout(augmented, pmdoc.DisplayLatest, nil), len(core.BlockTreeSourceLabelsForTest(&source)))
			if !stripped {
				t.Fatal("the existing reading did not remove its trailing stand-ins")
			}
			if test.name == "written" && len(augmented) <= len(want) {
				t.Fatalf("temporary source = %d bytes, final tree = %d; want source larger than final allowance", len(augmented), len(want))
			}
			got, fits := issues.BoundedBlockTreeUnderForTest(t.Context(), pmdoc.DisplayLatest, test.markdown, source, len(want))
			if !fits || !bytes.Equal(got, want) {
				t.Fatalf("exact final fit = %s, fits %v; want unchanged %s", got, fits, want)
			}
			if got, fits := issues.BoundedBlockTreeUnderForTest(t.Context(), pmdoc.DisplayLatest, test.markdown, source, len(want)-1); fits || got != nil {
				t.Fatalf("one byte short = %s, fits %v; want refusal", got, fits)
			}
			apitest.RequireFootnotedTree(t, test.name, want, &apitest.FootnotedReference{Label: test.wantLabels[0], Follows: "Read the note"}, "Read the note", ".")
		})
	}
	t.Run("fallback", func(t *testing.T) {
		const markdown = "An open fence keeps the synthetic definitions inside its code.\n\n```"
		source := *core.NewBlockTreeSourceForTest(core.BlockTreeSourceFieldsForTest{Labels: []string{"a]b"}, Piece: true})
		piece := pmdoc.PieceMarkdown(markdown)
		augmented := pmdoc.DisplayJSONWithout(pmdoc.WithStandInDefinitions(piece, core.BlockTreeSourceLabelsForTest(&source)), pmdoc.DisplayLatest, nil)
		if _, stripped := core.WithoutStandInDefinitionsForTest(augmented, len(core.BlockTreeSourceLabelsForTest(&source))); stripped {
			t.Fatal("the open fence unexpectedly exposed trailing synthetic definition nodes")
		}
		want := pmdoc.DisplayJSONWithout(piece, pmdoc.DisplayLatest, nil)
		got, fits := issues.BoundedBlockTreeUnderForTest(t.Context(), pmdoc.DisplayLatest, markdown, source, len(want))
		if !fits || !bytes.Equal(got, want) {
			t.Fatalf("fallback exact fit = %s, fits %v; want unchanged %s", got, fits, want)
		}
		if got, fits := issues.BoundedBlockTreeUnderForTest(t.Context(), pmdoc.DisplayLatest, markdown, source, len(want)-1); fits || got != nil {
			t.Fatalf("fallback one byte short = %s, fits %v; want refusal", got, fits)
		}
	})
}
