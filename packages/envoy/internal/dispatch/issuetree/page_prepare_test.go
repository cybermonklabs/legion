package issuetree

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type preparedPageSource struct {
	orderedPageSource
	attempts []string
	refuse   string
}

func (s *preparedPageSource) Prepare(_ context.Context, node *displaymodel.IssueTreeNode, _ int) error {
	s.attempts = append(s.attempts, node.ID)
	if node.ID == s.refuse {
		return ErrNodeTooLarge
	}
	node.TextTree = displaymodel.DisplayTree(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"kept"}]}]}`)
	return nil
}

func TestTreeProjectionStopsPreparationAtTheFirstUnadmittedCandidate(t *testing.T) {
	t.Parallel()
	root := Position{Kind: "issue", ID: "TREE-1"}
	cursor := func(position Position) *string { return &position.After }
	rows := []Child{
		{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "one", Text: "kept"}},
		{Order: "2", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "two", Text: "kept"}},
		{Order: "3", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "three", Text: "kept"}},
	}
	for _, first := range []bool{true, false} {
		t.Run(map[bool]string{true: "first", false: "prefix"}[first], func(t *testing.T) {
			refused := "two"
			if first {
				refused = "one"
			}
			source := &preparedPageSource{orderedPageSource: orderedPageSource{root: rows}, refuse: refused}
			answer, err := Page(t.Context(), source, root, nil, displaymodel.IssueTreeRead{}, cursor, MaxChildren)
			if first {
				if !errors.Is(err, ErrNodeTooLarge) || !slices.Equal(source.attempts, []string{"one"}) {
					t.Fatalf("first nonfit: error %v, preparations %v; want one attempt and ErrNodeTooLarge", err, source.attempts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(source.attempts, []string{"one", "two"}) || len(answer.Nodes) != 1 || answer.Nodes[0].ID != "one" || answer.Cursor == nil || *answer.Cursor != "1" || answer.Remaining == nil || *answer.Remaining != 2 {
				t.Fatalf("prefix admission = %+v, preparations %v; want only one, checkpoint 1 and no third preparation", answer, source.attempts)
			}
			source.refuse, source.attempts = "", nil
			root.After = *answer.Cursor
			rest, err := Page(t.Context(), source, root, nil, displaymodel.IssueTreeRead{}, cursor, MaxChildren)
			if err != nil {
				t.Fatal(err)
			}
			if len(rest.Nodes) != 2 || rest.Nodes[0].ID != "two" || rest.Nodes[1].ID != "three" || rest.Cursor != nil || !slices.Equal(source.attempts, []string{"two", "three"}) {
				t.Fatalf("continuation = %+v, preparations %v; want each remaining row exactly once", rest, source.attempts)
			}
			encoded, err := json.Marshal(rest)
			if err != nil || len(encoded)+1 > MaxBytes {
				t.Fatalf("continuation bytes %d, error %v", len(encoded)+1, err)
			}
		})
	}
}

func TestTreeProjectionStopsLaterBranchesAndOversizedRootPreparation(t *testing.T) {
	t.Parallel()
	root := Position{Kind: "issue", ID: "TREE-1"}
	cursor := func(position Position) *string { return &position.After }
	oversizedRoot := &displaymodel.IssueTreeNode{Kind: "issue", ID: "TREE-1", Text: "root"}
	rootSource := &preparedPageSource{
		orderedPageSource: orderedPageSource{root: {{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "comment", ID: "c1", Text: "kept"}}}},
		refuse:            "TREE-1",
	}
	if _, err := Page(t.Context(), rootSource, root, oversizedRoot, displaymodel.IssueTreeRead{}, cursor, MaxChildren); !errors.Is(err, ErrNodeTooLarge) || !slices.Equal(rootSource.attempts, []string{"TREE-1"}) {
		t.Fatalf("oversized root: err=%v attempts=%v; want ErrNodeTooLarge with root prepared alone", err, rootSource.attempts)
	}

	parentA := Position{Kind: "block", ID: "A"}
	parentB := Position{Kind: "block", ID: "B"}
	multi := &preparedPageSource{
		orderedPageSource: orderedPageSource{
			root: {
				{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "block", ID: "A", ChildCount: 2, Text: "kept"}},
				{Order: "2", Node: displaymodel.IssueTreeNode{Kind: "block", ID: "B", ChildCount: 1, Text: "kept"}},
			},
			parentA: {
				{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "comment", ID: "a1", Text: "kept"}},
				{Order: "2", Node: displaymodel.IssueTreeNode{Kind: "comment", ID: "a2", Text: "kept"}},
			},
			parentB: {
				{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "comment", ID: "b1", Text: "kept"}},
			},
		},
		refuse: "a2",
	}
	page, err := Page(t.Context(), multi, root, nil, displaymodel.IssueTreeRead{}, cursor, MaxChildren)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(multi.attempts, []string{"A", "B", "a1", "a2"}) {
		t.Fatalf("multi-branch preparations = %v, want stop at a2 before branch B's children", multi.attempts)
	}
	if len(page.Nodes) != 3 || page.Nodes[0].ChildrenCursor == nil || *page.Nodes[0].ChildrenCursor != "1" || page.Nodes[1].ChildrenCursor == nil || *page.Nodes[1].ChildrenCursor != "" {
		t.Fatalf("multi-branch cursors = %+v, want A at 1 and B untouched at start", page.Nodes)
	}
}

type renderedPageSource struct {
	orderedPageSource
	attempts []string
}

func (s *renderedPageSource) Prepare(_ context.Context, node *displaymodel.IssueTreeNode, allowance int) error {
	s.attempts = append(s.attempts, node.ID)
	plain, err := EncodeWithin(node, allowance)
	if err != nil {
		return err
	}
	tree, fits := pmdoc.DisplayJSONBoundedUnder(pmdoc.ServedSchema(), pmdoc.TextSum(node.Text), node.Text, pmdoc.DisplayLatest, allowance-len(plain)-len(`,"text_tree":`))
	if !fits {
		return ErrNodeTooLarge
	}
	node.TextTree = displaymodel.DisplayTree(tree)
	return nil
}

func TestTreeProjectionStopsColdRenderingAtItsRemainingAllowance(t *testing.T) {
	t.Parallel()
	root := Position{Kind: "issue", ID: "TREE-1"}
	cursor := func(position Position) *string { return &position.After }
	rows := []Child{
		{Order: "1", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "one", Text: "First **cold** candidate."}},
		{Order: "2", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "two", Text: "Second **cold** candidate."}},
		{Order: "3", Node: displaymodel.IssueTreeNode{Kind: "issue", ID: "three", Text: "Third **cold** candidate."}},
	}
	for _, row := range rows {
		if _, held := pmdoc.HeldDisplayTreeUnder(pmdoc.ServedSchema(), pmdoc.TextSum(row.Node.Text), pmdoc.DisplayLatest); held {
			t.Fatalf("candidate %s started warm", row.Node.ID)
		}
	}
	first := rows[0].Node
	tree, fits := pmdoc.ReadForDisplay(first.Text, pmdoc.DisplayLatest).DisplayJSONBounded(MaxBytes)
	if !fits {
		t.Fatal("the first fixture exceeds a page")
	}
	first.TextTree = displaymodel.DisplayTree(tree)
	checkpoint, remaining := "1", 2
	prefix := displaymodel.IssueTreeRead{Nodes: []displaymodel.IssueTreeNode{first}, Cursor: &checkpoint, Remaining: &remaining}
	framed, err := json.Marshal(prefix)
	if err != nil {
		t.Fatal(err)
	}
	plainSecond, err := json.Marshal(rows[1].Node)
	if err != nil {
		t.Fatal(err)
	}
	maxBytes := len(framed) + 1 + len(plainSecond) + len(`,"text_tree":`) + 32
	source := &renderedPageSource{orderedPageSource: orderedPageSource{root: rows}}
	got, err := page(t.Context(), source, root, nil, displaymodel.IssueTreeRead{}, cursor, MaxChildren, maxBytes)
	if err != nil || len(got.Nodes) != 1 || got.Nodes[0].ID != "one" || got.Cursor == nil || *got.Cursor != checkpoint ||
		got.Remaining == nil || *got.Remaining != remaining || !slices.Equal(source.attempts, []string{"one", "two"}) {
		t.Fatalf("prefix %+v, error %v, preparations %v; want one complete row and stop on two", got, err, source.attempts)
	}
	if _, held := pmdoc.HeldDisplayTreeUnder(pmdoc.ServedSchema(), pmdoc.TextSum(rows[2].Node.Text), pmdoc.DisplayLatest); held {
		t.Fatal("the third candidate was rendered after the stop")
	}
	encoded, err := json.Marshal(got)
	if err != nil || len(encoded)+1 != len(framed)+1 || len(encoded)+1 > maxBytes {
		t.Fatalf("prefix length = %d, error %v; want %d within %d", len(encoded)+1, err, len(framed)+1, maxBytes)
	}
	seen := []string{"one"}
	for root.After = checkpoint; ; {
		source.attempts = nil
		tail, err := page(t.Context(), source, root, nil, displaymodel.IssueTreeRead{}, cursor, MaxChildren, maxBytes)
		if err != nil || len(tail.Nodes) != 1 {
			t.Fatalf("continued page %+v, error %v", tail, err)
		}
		seen = append(seen, tail.Nodes[0].ID)
		if tail.Cursor == nil {
			break
		}
		root.After = *tail.Cursor
	}
	if !slices.Equal(seen, []string{"one", "two", "three"}) {
		t.Fatalf("continued IDs %v; want each fitting row once", seen)
	}
}
