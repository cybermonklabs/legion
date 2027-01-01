package issuetree

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
				answer, err := Page(t.Context(), unprepared{source}, branch, first, displaymodel.IssueTreeRead{}, cursor, MaxChildren)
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

type orderedPageSource map[Position][]Child

func (source orderedPageSource) Children(_ context.Context, parents []Position, limit int) ([]Children, error) {
	result := make([]Children, len(parents))
	for i, parent := range parents {
		rows := source[Position{Kind: parent.Kind, ID: parent.ID}]
		result[i].Total = len(rows)
		for _, row := range rows {
			if row.Order <= parent.After {
				continue
			}
			result[i].Remaining++
			if len(result[i].Rows) < limit {
				result[i].Rows = append(result[i].Rows, row)
			}
		}
	}
	return result, nil
}

func TestTreeProjectionLongCursorWireBoundary(t *testing.T) {
	t.Parallel()
	const issue = "TREE-1"
	for _, rooted := range []bool{true, false} {
		branchName := "branch"
		if rooted {
			branchName = "root"
		}
		t.Run(branchName, func(t *testing.T) {
			for _, trees := range []bool{false, true} {
				mode := "text"
				if trees {
					mode = "trees"
				}
				t.Run(mode, func(t *testing.T) {
					for _, overflow := range []int{0, 1} {
						t.Run(fmt.Sprintf("overflow_%d", overflow), func(t *testing.T) {
							parent := Position{Kind: "block", ID: issue + "/spec#parent"}
							var root *displaymodel.IssueTreeNode
							if rooted {
								parent = Position{Kind: "issue", ID: issue}
								root = &displaymodel.IssueTreeNode{Kind: parent.Kind, ID: parent.ID, Text: "The issue"}
							}
							cursor := func(p Position) *string {
								wire := struct {
									Issue, Branch, Kind, Reader, Source, Before string
									Window                                      *CommentWindow `json:",omitempty"`
								}{
									Issue: issue, Branch: p.ID, Reader: strings.Repeat("a", 64), Source: p.After,
								}
								if p.Kind == "issue" && p.ID == issue {
									wire.Window = &CommentWindow{}
								}
								raw, err := json.Marshal(wire)
								if err != nil {
									t.Fatal(err)
								}
								value := base64.RawURLEncoding.EncodeToString(raw)
								return &value
							}
							rows := make([]Child, 3)
							for i := range rows {
								blockID := strings.Repeat("b", 255) + strconv.Itoa(i+1)
								node := displaymodel.IssueTreeNode{
									Kind: "block", ID: issue + "/spec#" + blockID, BlockID: blockID,
									Supertag: "requirement", Role: "tree", State: "live", Visibility: "project",
									Parent:     &displaymodel.IssueTreeParent{Kind: parent.Kind, ID: parent.ID, Supertag: parent.Kind},
									Author:     []model.Actor{},
									Attributes: map[string]string{},
									Document:   &displaymodel.IssueTreeDocument{ArtifactID: "c7b90b67-4092-4dfc-8362-58f17d5652e3", Slug: "spec", Position: i + 1},
									Text:       "x",
								}
								if trees {
									node.TextTree = displaymodel.DisplayTree(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"}]}]}`)
								}
								order := fmt.Sprintf("2/%010d/%s", i+1, node.ID)
								if rooted {
									order = fmt.Sprintf("2/0/c7b90b67-4092-4dfc-8362-58f17d5652e3/%010d/%s", i+1, node.ID)
								}
								rows[i] = Child{Node: node, Order: order}
							}
							envelope := displaymodel.IssueTreeRead{
								Issue: issue, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{},
							}
							checkpoint := parent
							checkpoint.After = rows[0].Order
							next := cursor(checkpoint)
							if len(*next) <= 2*len(*cursor(parent)) {
								t.Fatal("the long block address does not exercise cursor growth")
							}
							remaining := 2
							boundary := envelope
							boundary.Nodes = []displaymodel.IssueTreeNode{}
							if root != nil {
								node := *root
								node.ChildCount, node.ChildrenCursor = len(rows), next
								boundary.Nodes = append(boundary.Nodes, node)
							}
							boundary.Nodes = append(boundary.Nodes, rows[0].Node)
							boundary.Cursor, boundary.Remaining = next, &remaining
							encoded, err := json.Marshal(boundary)
							if err != nil {
								t.Fatal(err)
							}
							padding := MaxBytes - len(encoded) - 1 + overflow
							if trees {
								rows[0].Node.Text += strings.Repeat("x", (padding+1)/2)
								rows[0].Node.TextTree = displaymodel.DisplayTree(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"` +
									strings.Repeat("x", 1+padding/2) + `"}]}]}`)
							} else {
								rows[0].Node.Text += strings.Repeat("x", padding)
							}
							boundary.Nodes[len(boundary.Nodes)-1] = rows[0].Node
							encoded, err = json.Marshal(boundary)
							if err != nil {
								t.Fatal(err)
							}
							if len(encoded)+1 != MaxBytes+overflow {
								t.Fatalf("boundary fixture has %d bytes, want %d", len(encoded)+1, MaxBytes+overflow)
							}
							source := orderedPageSource{parent: rows}
							branch := parent
							read := 0
							for page := 0; ; page++ {
								if page >= len(rows) {
									t.Fatal("the long-cursor continuation did not finish")
								}
								var first *displaymodel.IssueTreeNode
								if page == 0 {
									first = root
								}
								answer, err := Page(t.Context(), unprepared{source}, branch, first, envelope, cursor, MaxChildren)
								if overflow > 0 {
									if !errors.Is(err, ErrNodeTooLarge) {
										if err != nil {
											t.Fatal(err)
										}
										encoded, err := json.Marshal(answer)
										if err != nil {
											t.Fatal(err)
										}
										t.Fatalf("Page admitted an oversized first child: %d wire bytes, want ErrNodeTooLarge", len(encoded)+1)
									}
									return
								}
								if err != nil {
									t.Fatal(err)
								}
								encoded, err := json.Marshal(answer)
								if err != nil {
									t.Fatal(err)
								}
								if len(encoded)+1 > MaxBytes {
									t.Fatalf("page has %d wire bytes, above %d", len(encoded)+1, MaxBytes)
								}
								if len(answer.Nodes) > MaxNodes {
									t.Fatalf("page has %d nodes, above %d", len(answer.Nodes), MaxNodes)
								}
								if page == 0 && len(encoded)+1 != MaxBytes {
									t.Fatalf("the boundary page has %d wire bytes, want %d", len(encoded)+1, MaxBytes)
								}
								nodes := answer.Nodes
								if first != nil {
									if len(nodes) == 0 || nodes[0].ID != parent.ID || nodes[0].ChildCount != len(rows) ||
										nodes[0].ChildrenCursor == nil || answer.Cursor == nil || *nodes[0].ChildrenCursor != *answer.Cursor {
										t.Fatalf("root does not retain its count and continuation: %+v", answer)
									}
									nodes = nodes[1:]
								}
								if len(nodes) == 0 || len(nodes) > MaxChildren {
									t.Fatalf("page holds %d children, want 1–%d", len(nodes), MaxChildren)
								}
								for _, node := range nodes {
									if read >= len(rows) || node.ID != rows[read].Node.ID {
										t.Fatalf("cursor skipped or duplicated row %d: got %s", read+1, node.ID)
									}
									if node.Text != rows[read].Node.Text || string(node.TextTree) != string(rows[read].Node.TextTree) {
										t.Fatalf("row %d lost text or its display tree", read+1)
									}
									read++
								}
								if answer.Cursor == nil {
									if answer.Remaining != nil || read != len(rows) {
										t.Fatalf("continuation ended after %d of %d rows: remaining %v", read, len(rows), answer.Remaining)
									}
									break
								}
								if answer.Remaining == nil || *answer.Remaining != len(rows)-read {
									t.Fatalf("wrong remaining count after %d rows: %v", read, answer.Remaining)
								}
								raw, err := base64.RawURLEncoding.DecodeString(*answer.Cursor)
								if err != nil {
									t.Fatal(err)
								}
								var resumed struct{ Issue, Branch, Source string }
								if err := json.Unmarshal(raw, &resumed); err != nil {
									t.Fatal(err)
								}
								if resumed.Issue != issue || resumed.Branch != parent.ID || resumed.Source != rows[read-1].Order {
									t.Fatalf("cursor does not resume after the last admitted row: %+v", resumed)
								}
								branch.After = resumed.Source
							}
						})
					}
				})
			}
		})
	}
}
