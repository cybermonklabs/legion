package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type boundedPageSource struct{ text string }

func (source boundedPageSource) Children(_ context.Context, parents []Position, limit int) ([]Children, error) {
	result := make([]Children, len(parents))
	const childCount = 83
	for i, p := range parents {
		if p.ID != "root" {
			continue
		}
		after, _ := strconv.Atoi(p.After)
		result[i].Total = childCount
		result[i].Remaining = childCount - after
		for id := after + 1; id <= min(childCount, after+limit); id++ {
			position := strconv.Itoa(id)
			result[i].Rows = append(result[i].Rows, Child{Order: position, Node: displaymodel.IssueTreeNode{
				Kind: "block", ID: position, Text: source.text,
			}})
		}
	}
	return result, nil
}

func TestTreeProjectionBounds(t *testing.T) {
	t.Parallel()
	parent := Position{Kind: "issue", ID: "root"}
	cursor := func(p Position) *string { return &p.After }
	for _, size := range []int{20, 27000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			root := displaymodel.IssueTreeNode{Kind: parent.Kind, ID: parent.ID}
			source := boundedPageSource{text: strings.Repeat("x", size)}
			branch := parent
			id := 1
			for page := 0; ; page++ {
				if page >= 4 {
					t.Fatal("cursor did not finish within four pages")
				}
				var first *displaymodel.IssueTreeNode
				if page == 0 {
					first = &root
				}
				answer, err := Page(t.Context(), source, branch, first, displaymodel.IssueTreeRead{}, cursor, MaxChildren)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				if len(encoded)+1 > 1000000 {
					t.Fatalf("page has %d bytes, over the wire bound", len(encoded)+1)
				}
				nodes := answer.Nodes
				if first != nil {
					if nodes[0].ChildCount != 83 || nodes[0].ChildrenCursor == nil || *nodes[0].ChildrenCursor != *answer.Cursor {
						t.Fatalf("root does not name the full count and its own continuation: %+v", nodes[0])
					}
					nodes = nodes[1:]
				}
				if len(nodes) == 0 || len(nodes) > 50 {
					t.Fatalf("page holds %d children, want 1–50", len(nodes))
				}
				for _, n := range nodes {
					if n.ID != strconv.Itoa(id) {
						t.Fatalf("cursor skipped or duplicated a row: got %s want %d", n.ID, id)
					}
					id++
				}
				if answer.Cursor == nil {
					break
				}
				if answer.Remaining == nil || *answer.Remaining != 84-id {
					t.Fatalf("wrong count after row %d: %v", id-1, answer.Remaining)
				}
				branch.After = *answer.Cursor
			}
			if id != 84 {
				t.Fatalf("read %d of 83 children", id-1)
			}
		})
	}
}
