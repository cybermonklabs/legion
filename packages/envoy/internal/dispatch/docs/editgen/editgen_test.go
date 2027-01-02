package editgen_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/editgen"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type made struct {
	doc    *pmdoc.Node
	change model.EditOp
	shape  string
	guard  model.EditPrecondition
}

func (m made) new() string { return m.change.Markdown + m.change.With }

func (m made) block() *pmdoc.Node { return blockOf(m.doc, m.change.Block) }

func blockOf(doc *pmdoc.Node, id string) (found *pmdoc.Node) {
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if id != "" && node.ID() == id {
			found = node
		}
		return found == nil
	})
	return found
}

func (m made) any(holds func(*pmdoc.Node) bool) (found bool) {
	pmdoc.Walk(m.doc, func(node *pmdoc.Node) bool {
		found = holds(node)
		return !found
	})
	return found
}

func marked(node *pmdoc.Node, mark string) bool {
	return slices.ContainsFunc(node.Marks, func(held pmdoc.Mark) bool { return held.Type == mark })
}

func alignment(cell *pmdoc.Node) string {
	return cell.Attrs.Core.(pmdoc.TableCellAttrs).Alignment.Value()
}

func textOf(t *testing.T, node *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{node}})
	if err != nil {
		return ""
	}
	return markdown
}

// If this test fails because it is brittle, delete it.
func TestEachCaseIsMade(t *testing.T) {
	t.Parallel()
	const editorText = "the editor's own text\n"
	gen := editgen.New(7, []string{editorText})
	wanted := map[string]func(made) bool{
		"a text of the editor": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return strings.HasPrefix(n.Text, "the editor") })
		},
		"an emoji in a quote": func(m made) bool { return strings.Contains(m.change.Find, "🎉") },
		"a combining mark":    func(m made) bool { return strings.Contains(m.change.Find, "\u0301") },
		"an empty paragraph": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return n.Type == "paragraph" && len(n.Children) == 0 })
		},
		"a footnote deleted": func(m made) bool {
			return m.change.Op == "delete" && m.block() != nil && m.block().Type == "footnote_definition"
		},
		"a rule at the start": func(m made) bool {
			return m.doc.Children[0].Type == "hr" && m.change.Op == "delete" && m.change.Block == m.doc.Children[0].ID()
		},
		"a rule inserted": func(m made) bool { return strings.HasPrefix(m.change.Markdown, "---") },
		"a long table": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return n.Type == "table" && len(textOf(t, n)) > 1024 })
		},
		"a long typed block": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return pmdoc.IsTypedBlock(n.Type) && len(textOf(t, n)) > 1024 })
		},
		"a long paragraph": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return n.Type == "paragraph" && len(textOf(t, n)) > 1024 })
		},
		"broken content": func(m made) bool {
			return strings.Contains(m.change.Markdown, ":::requirement") && strings.Contains(m.change.Markdown, "- ")
		},
		"a broken attribute":       func(m made) bool { return strings.Contains(m.new(), `kind="loud"`) },
		"a forged answer":          func(m made) bool { return strings.Contains(m.new(), `state="answered"`) },
		"an unused definition":     func(m made) bool { return strings.Contains(m.new(), "[unused]: ") },
		"a footnote of the change": func(m made) bool { return strings.Contains(m.new(), "[^new]: ") },
		"a note beside a link": func(m made) bool {
			return strings.Contains(m.new(), "[^new]: ") && strings.Contains(m.new(), "[used]: ")
		},
		"a row":            func(m made) bool { return strings.HasPrefix(m.new(), "| x |") },
		"code with a pipe": func(m made) bool { return strings.Contains(m.new(), `\|b`) },
		"a body aligned otherwise": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool {
				return n.Type == "table" && alignment(n.Children[0].Children[0]) != alignment(n.Children[1].Children[0])
			})
		},
		"a table with alignment": func(m made) bool { return strings.Contains(m.new(), ":-:") },
		"an id of the document": func(m made) bool {
			_, id, found := strings.Cut(m.new(), "{#")
			id, _, _ = strings.Cut(id, " ")
			return found && blockOf(m.doc, strings.TrimSuffix(id, "}")) != nil
		},
		"an answered question": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool { return n.Attrs.Block["state"] == "answered" })
		},
		"a repeated id": func(m made) bool { return pmdoc.BlockIDRepairCount(m.doc) > 0 },
		"a comment":     func(m made) bool { return m.any(func(n *pmdoc.Node) bool { return marked(n, "proofComment") }) },
		"a suggestion":  func(m made) bool { return m.any(func(n *pmdoc.Node) bool { return marked(n, "proofSuggestion") }) },
		"HTML at a line's start": func(m made) bool {
			return m.any(func(n *pmdoc.Node) bool {
				return n.Type == "paragraph" && len(n.Children) > 0 && n.Children[0].Type == "html"
			})
		},
		"a small change in a large block": func(m made) bool {
			return m.shape == "replace:words" && m.any(func(n *pmdoc.Node) bool {
				return pmdoc.IsTypedBlock(n.Type) && len(textOf(t, n)) > 1024 && strings.Contains(pmdoc.TextContent(n), m.change.Find)
			})
		},
		"a guard by the document": func(m made) bool { return m.guard.Document != "" },
		"a guard by blocks":       func(m made) bool { return len(m.guard.Blocks) > 1 },
		"a guard by a gone block": func(m made) bool {
			return slices.ContainsFunc(m.guard.Blocks, func(b model.EditBlockPrecondition) bool { return b.ID == "gone" })
		},
		"no guard":                          func(m made) bool { return !m.guard.ChecksContent() && m.guard.Removal == model.RemovalNeedsNoToken },
		"no guard, and a removal needs one": func(m made) bool { return !m.guard.ChecksContent() && m.guard.Removal == model.RemovalNeedsToken },
	}
	for _, block := range []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "plan_role", "component", "conclusion", "reading"} {
		wanted["into a "+block] = func(m made) bool {
			into := blockOf(m.doc, strings.TrimPrefix(m.change.Into, "block:"))
			return m.change.Into != "" && into != nil && into.Type == block
		}
		wanted["a new "+block] = func(m made) bool { return strings.Contains(m.new(), ":::"+block+"{#b") }
		wanted["a "+block+" retyped"] = func(m made) bool { return m.change.Op == "retype" && m.block() != nil && m.block().Type == block }
	}
	for _, shape := range []string{
		"replace:crossing", "replace:marked", "replace:spanning", "replace:item", "replace:heading", "replace:whole", "replace:words", "replace:absent",
		"insert:into", "insert:start", "insert:end", "insert:block", "insert:heading", "insert:quote", "delete:block", "delete:words", "delete:crossing",
		"move:start", "move:end", "move:block", "move:heading", "move:quote", "retype:paragraph", "retype:typed",
		"delete_row:first", "delete_row:inner", "delete_row:malformed", "delete_column:first", "delete_column:inner", "delete_column:malformed",
	} {
		wanted[shape] = func(m made) bool { return m.shape == shape }
	}
	const most = 20_000
	for count := 0; len(wanted) > 0 && count < most; count++ {
		doc, err := gen.Document()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pmdoc.ValidateDocument(doc, "a generated document"); err != nil {
			t.Fatal(err)
		}
		for range 5 {
			change, shape := gen.Change(doc)
			if _, err := json.Marshal(change); err != nil {
				t.Fatalf("a change that JSON cannot say: %v", err)
			}
			one := made{doc: doc, change: change, shape: shape, guard: gen.Guard(doc)}
			for name, holds := range wanted {
				if holds(one) {
					delete(wanted, name)
				}
			}
		}
	}
	for name := range wanted {
		t.Errorf("%d documents held no case of %q", most, name)
	}
}
