package docs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func measuredReadbackDocument(t *testing.T, doc *pmdoc.Node) (string, *pmdoc.Layout) {
	t.Helper()
	markdown, _, layout, err := pmdoc.RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := measuredEditRendering(pmdoc.WholeDocument(doc), markdown, layout); err != nil {
		t.Fatal(err)
	}
	return markdown, layout
}

func TestEditedReadbackDispatchMatchesWholeOnCorpus(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "pmdoc", "testdata", "corpus", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: paths=%d error=%v", len(paths), err)
	}
	shapes := 0
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			before, err := pmdoc.Parse(string(source))
			if err != nil {
				t.Fatal(err)
			}
			previous, from := measuredReadbackDocument(t, before)
			appended, err := pmdoc.Parse("Read-back dispatch inserted this paragraph.\n")
			if err != nil {
				t.Fatal(err)
			}
			after := &pmdoc.Node{Type: "doc", Attrs: before.Attrs, Children: append(slices.Clone(before.Children), appended.Children...)}
			markdown, now := measuredReadbackDocument(t, after)
			runs := []pmdoc.BlockRun{{Edit: pmdoc.BlockKept, Blocks: len(before.Children)}, {Edit: pmdoc.BlockInserted, Blocks: len(appended.Children)}}
			for _, candidate := range []*pmdoc.Layout{now, nil} {
				got := refuseEditedReadback(from, candidate, pmdoc.WholeDocument(before), pmdoc.WholeDocument(after), runs)
				want := pmdoc.RefuseMisreadWrite(before, after)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("write verdict %v, whole %v", got, want)
				}
				stored, err := storedEditReadback(from, candidate, pmdoc.WholeDocument(before), pmdoc.WholeDocument(after), previous, markdown)
				whole, wholeErr := pmdoc.RefuseMisreadStored(before, previous, after, markdown)
				if fmt.Sprint(err) != fmt.Sprint(wholeErr) || fmt.Sprint(stored.Refusal) != fmt.Sprint(whole.Refusal) || stored.Block != whole.Block || !slices.Equal(stored.Excused, whole.Excused) {
					t.Fatalf("stored verdict %+v, %v; whole %+v, %v", stored, err, whole, wholeErr)
				}
			}
			shapes++
		})
	}
	t.Logf("corpus shapes=%d", shapes)
}

func TestEditedReadbackDispatchDoesNotReadUntouchedBlocks(t *testing.T) {
	t.Parallel()
	before, err := pmdoc.Parse("First.\n\nSecond.\n\nThird.\n")
	if err != nil {
		t.Fatal(err)
	}
	previous, from := measuredReadbackDocument(t, before)
	after, err := pmdoc.Parse("First.\n\nChanged.\n\nThird.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, now := measuredReadbackDocument(t, after)
	var bounds []pmdoc.Range
	position := 0
	for _, block := range before.Children {
		size := pmdoc.Size(block)
		bounds = append(bounds, pmdoc.Range{From: position, To: position + size})
		position += size
	}
	sparse, err := pmdoc.NewSparseDocument(bounds)
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Fill(1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	candidate := sparse.Replacing(map[int]*pmdoc.Node{1: after.Children[1]})
	runs, _ := candidate.Runs(len(before.Children))
	if err := refuseEditedReadback(from, now, sparse, candidate, runs); err != nil {
		t.Fatalf("touched write verdict wanted an untouched block: %v", err)
	}
	if verdict, err := storedEditReadback(from, now, sparse, candidate, previous, markdown); err != nil || verdict.Refusal != nil {
		t.Fatalf("touched stored verdict %+v, %v", verdict, err)
	}
	if _, read := sparse.Block(0); read {
		t.Fatal("the first block was read")
	}
	if _, read := sparse.Block(2); read {
		t.Fatal("the third block was read")
	}
}

func TestMeasuredEditRenderingRefusesAnUnreadOrDifferentBlock(t *testing.T) {
	t.Parallel()
	before, err := pmdoc.Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(before)
	if err != nil {
		t.Fatal(err)
	}
	sparse, err := pmdoc.NewSparseDocument([]pmdoc.Range{{From: 0, To: pmdoc.Size(before.Children[0])}, {From: pmdoc.Size(before.Children[0]), To: pmdoc.Size(before)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := measuredEditRendering(sparse, markdown, layout); !errors.Is(err, pmdoc.ErrStandIn) {
		t.Fatalf("unread measurement: %v", err)
	}
	other, err := pmdoc.Parse("Wrong.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := measuredEditRendering(pmdoc.WholeDocument(other), markdown, layout); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("wrong reader measurement: %v", err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("a failed measurement published records")
	}
}

func TestEditedReadbackDispatchUsesCarriedTotalsOnSparseDocument(t *testing.T) {
	t.Parallel()
	before, err := pmdoc.Parse("First.\n\nSecond.\n\nThird.\n")
	if err != nil {
		t.Fatal(err)
	}
	previous, measured := measuredReadbackDocument(t, before)
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("whole layout has no totals")
	}
	_, offsets, layout, err := pmdoc.RenderWithLayout(before)
	if err != nil {
		t.Fatal(err)
	}
	from := layout.WithDocumentTotals(totals)
	var bounds []pmdoc.Range
	position := 0
	for _, block := range before.Children {
		size := pmdoc.Size(block)
		bounds = append(bounds, pmdoc.Range{From: position, To: position + size})
		position += size
	}
	sparse, err := pmdoc.NewSparseDocument(bounds)
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Fill(1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	if err := from.MeasureBlock(previous, 1, before.Children[1]); err != nil {
		t.Fatal(err)
	}
	if err := measuredEditRendering(sparse, previous, from); err != nil {
		t.Fatalf("carried totals triggered a whole measurement: %v", err)
	}
	replacement, err := pmdoc.Parse("Changed.\n")
	if err != nil {
		t.Fatal(err)
	}
	after := sparse.Replacing(map[int]*pmdoc.Node{1: replacement.Children[0]})
	runs, _ := after.Runs(len(before.Children))
	markdown, _, now, ok, cause, _ := from.AgentSplice(previous, offsets, runs, func(index int) (*pmdoc.Node, error) {
		block, read := after.Block(index)
		if !read {
			return nil, pmdoc.ErrStandIn
		}
		return block, nil
	})
	if !ok || !now.HoldsDocumentTotals() {
		t.Fatalf("splice=%t cause=%q", ok, cause)
	}
	if err := measuredEditRendering(after, markdown, now); err != nil {
		t.Fatalf("candidate totals triggered a whole measurement: %v", err)
	}
	if err := refuseEditedReadback(from, now, sparse, after, runs); err != nil {
		t.Fatal(err)
	}
	if verdict, err := storedEditReadback(from, now, sparse, after, previous, markdown); err != nil || verdict.Refusal != nil {
		t.Fatalf("sparse stored verdict %+v, %v", verdict, err)
	}
	for _, index := range []int{0, 2} {
		if _, read := sparse.Block(index); read {
			t.Fatalf("read unchanged block %d", index)
		}
	}
}
