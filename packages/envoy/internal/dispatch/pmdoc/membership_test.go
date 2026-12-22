package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

func TestEveryContentAlphabetIsListed(t *testing.T) {
	t.Parallel()
	// List the expected groups here rather than deriving them from the helpers
	// under test: a schema change must account for its membership rules too.
	blocks := []string{
		"paragraph", "heading", "blockquote", "bullet_list", "ordered_list",
		"code_block", "hr", "table", "footnote_definition", "frontmatter",
		"callout", "ask", "requirement", "plan_task", "check", "decision", "plan_role",
	}
	inlines := []string{"text", "hardbreak", "image", "html", "footnote_reference"}
	withReadings := append(slices.Clone(blocks), "reading")
	alphabets := map[string][]string{
		"":                    blocks,
		"doc":                 blocks,
		"blockquote":          blocks,
		"footnote_definition": blocks,
		"list_item":           blocks,
		"paragraph":           inlines,
		"heading":             inlines,
		"bullet_list":         {"list_item"},
		"ordered_list":        {"list_item"},
		"table":               {"table_header_row", "table_row"},
		"table_header_row":    {"table_header"},
		"table_row":           {"table_cell"},
		"table_header":        {"paragraph"},
		"table_cell":          {"paragraph"},
		"code_block":          {"text"},
		"frontmatter":         {"text"},
		"text":                nil,
		"hr":                  nil,
		"hardbreak":           nil,
		"image":               nil,
		"html":                nil,
		"footnote_reference":  nil,
		"callout":             blocks,
		"ask":                 withReadings,
		"requirement":         {"paragraph"},
		"plan_task":           {"paragraph"},
		"check":               {"paragraph"},
		"decision":            withReadings,
		"reading":             {"paragraph"},
		"plan_role":           blocks,
		"unknown_node":        nil,
	}
	manifest := active.Load()
	var types []string
	for name := range manifest.nodes {
		types = append(types, name)
	}
	for name := range manifest.types {
		types = append(types, name)
	}
	for _, name := range types {
		if _, listed := alphabets[name]; !listed {
			t.Errorf("manifest type %q has no content alphabet row", name)
		}
	}
	for name, children := range alphabets {
		if name != "" && name != "unknown_node" {
			if _, typed := manifest.types[name]; !typed && !manifest.nodes[name] {
				t.Errorf("alphabet row %q is not a manifest type", name)
			}
		}
		for _, child := range children {
			if _, typed := manifest.types[child]; !typed && !manifest.nodes[child] {
				t.Errorf("alphabet row %q lists non-manifest child %q", name, child)
			}
		}
	}
	types = append(types, "", "unknown_node")
	slices.Sort(types)
	// A node type whose manifest declares a wider content rule admits that rule's children too,
	// once the room holds the shape (AdmitsChildHolding): its held alphabet.
	held := map[string][]string{
		"requirement": blocks,
		"plan_task":   blocks,
		"check":       blocks,
		"reading":     blocks,
	}
	always := func(Element) bool { return true }
	for _, parent := range types {
		name := parent
		if name == "" {
			name = "document fragment"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, child := range types {
				want := slices.Contains(alphabets[parent], child)
				if got := AdmitsChild(parent, child); got != want {
					t.Errorf("AdmitsChild(%q, %q) = %t, want %t", parent, child, got, want)
				}
				want = want || slices.Contains(held[parent], child)
				if got := AdmitsChildHolding(parent, child, always); got.Admitted != want {
					t.Errorf("AdmitsChildHolding(%q, %q) holding every shape = %+v, want admitted %t", parent, child, got, want)
				}
			}
		})
	}
}

// A wider rule admits, under each node type that declares it, a child the type's own rule does
// not, where the document already holds that shape or this build creates it, and never otherwise.
// The manifest is the shipped one with the four entries' creatable_since null (widenedEntries), so
// whether this build creates the shape is the subtest's to decide. The answer names that shape for
// each such child, admitted or refused, and says the child brings it (Created) only where this
// build's creating it admits the child and the document does not hold it. A child the type's own
// rule admits is admitted as AdmitsChild admits it, by no shape and without asking holds.
//
//nolint:paralleltest // it installs a manifest of its own, and a subtest makes this process create what its manifest stages (CreateStagedForTest), each the whole process's.
func TestAdmitsChildHolding(t *testing.T) {
	manifestWithEntries(t, widenedEntries())
	blocks := []string{
		"paragraph", "heading", "blockquote", "bullet_list", "ordered_list",
		"code_block", "hr", "table", "footnote_definition", "frontmatter",
		"callout", "ask", "requirement", "plan_task", "check", "decision", "plan_role",
	}
	for _, typ := range widenedTypes {
		t.Run(typ, func(t *testing.T) {
			shape := widenedElement(typ)
			for _, child := range append(slices.Clone(blocks), "list_item", "reading", "text") {
				var asked []Element
				holds := func(held bool) func(Element) bool {
					return func(e Element) bool {
						asked = append(asked, e)
						return held
					}
				}
				base := child == "paragraph"
				wider := slices.Contains(blocks, child)
				// by is the shape that decides a child only the wider rule admits.
				var by Element
				if wider && !base {
					by = shape
				}
				if got, want := AdmitsChildHolding(typ, child, holds(false)), (ChildAdmission{Admitted: base, Shape: by}); got != want {
					t.Errorf("AdmitsChildHolding(%q, %q) holding no shape = %+v, want %+v", typ, child, got, want)
				}
				asked = nil
				if got, want := AdmitsChildHolding(typ, child, holds(true)), (ChildAdmission{Admitted: wider, Shape: by}); got != want {
					t.Errorf("AdmitsChildHolding(%q, %q) holding its shape = %+v, want %+v", typ, child, got, want)
				}
				if want := by != (Element{}); (len(asked) > 0) != want || (want && !slices.Equal(asked, []Element{shape})) {
					t.Errorf("AdmitsChildHolding(%q, %q) asked about %v, want %v alone where only the wider rule admits the child", typ, child, asked, shape)
				}
				other := Element{Kind: ContentElement, Block: "callout", Name: string(BlockContentBlocks)}
				if got, want := AdmitsChildHolding(typ, child, func(e Element) bool { return e == other }), (ChildAdmission{Admitted: base, Shape: by}); got != want {
					t.Errorf("AdmitsChildHolding(%q, %q) holding another type's shape = %+v, want %+v", typ, child, got, want)
				}
			}
			t.Run("created", func(t *testing.T) {
				restore := CreateStagedForTest()
				defer restore()
				if got, want := AdmitsChildHolding(typ, "bullet_list", func(Element) bool { return false }), (ChildAdmission{Admitted: true, Shape: shape, Created: true}); got != want {
					t.Errorf("AdmitsChildHolding(%q, \"bullet_list\") where this process creates the shape and the document holds none = %+v, want %+v", typ, got, want)
				}
				if got, want := AdmitsChildHolding(typ, "bullet_list", func(e Element) bool { return e == shape }), (ChildAdmission{Admitted: true, Shape: shape}); got != want {
					t.Errorf("AdmitsChildHolding(%q, \"bullet_list\") where this process creates the shape and the document holds it = %+v, want %+v", typ, got, want)
				}
				if got := AdmitsChildHolding(typ, "list_item", func(Element) bool { return false }); got != (ChildAdmission{}) {
					t.Errorf("AdmitsChildHolding(%q, \"list_item\") where this process creates the shape = %+v, want refused by no shape; a bare list item stands in no block+", typ, got)
				}
			})
		})
	}
	t.Run("a type with no wider rule", func(t *testing.T) {
		for _, parent := range []string{"", "callout", "ask", "decision", "list_item", "paragraph"} {
			for _, child := range append(slices.Clone(blocks), "list_item", "reading", "text") {
				if got, want := AdmitsChildHolding(parent, child, func(Element) bool { return true }), (ChildAdmission{Admitted: AdmitsChild(parent, child)}); got != want {
					t.Errorf("AdmitsChildHolding(%q, %q) = %+v, want %+v, as AdmitsChild admits it", parent, child, got, want)
				}
			}
		}
	})
}

func TestTheBoundaryRowsOfTheSpec(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		parent, child string
		admits        bool
	}{
		{"a list item starts with a heading", "list_item", "heading", true},
		{"a paragraph inside an ask is retyped to a callout", "ask", "callout", true},
		{"a list in a requirement", "requirement", "bullet_list", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := AdmitsChild(row.parent, row.child); got != row.admits {
				t.Fatalf("AdmitsChild(%q, %q) = %t, want %t", row.parent, row.child, got, row.admits)
			}
		})
	}
	for _, row := range []struct {
		name    string
		check   func() error
		refusal []string
		unknown bool
	}{
		{"a forbidden mark in a code block", func() error {
			return CheckMark("code_block", "link", map[string]any{"href": "https://example.com"})
		}, []string{"code_block", "link", "cannot contain"}, false},
		{"a null format removes a forbidden mark", func() error {
			return CheckMark("code_block", "link", nil)
		}, nil, false},
		{"a mark payload is not an object", func() error {
			return CheckMark("paragraph", "strong", true)
		}, []string{"paragraph", "strong", "want object", "bool"}, false},
		{"a core attribute has a typed-block attribute name", func() error {
			return CheckAttribute("paragraph", "urgency", false)
		}, nil, false},
		{"an unknown entry in a mark payload", func() error {
			return CheckMark("paragraph", "link", map[string]any{"href": "https://example.com", "future": true})
		}, nil, false},
		{"a malformed entry in a mark payload", func() error {
			return CheckMark("paragraph", "link", map[string]any{"href": false})
		}, nil, false},
		{"an undeclared typed-block attribute", func() error {
			return CheckAttribute("requirement", "future", true)
		}, []string{"requirement", "future", "does not declare"}, true},
		{"a refused typed-block value", func() error {
			return CheckAttribute("ask", "urgency", "urgent")
		}, []string{"ask", "urgency", "must be one of", "urgent"}, true},
		{"a node at the depth bound", func() error { return DepthError(MaxTreeDepth) }, nil, false},
		{"a node past the depth bound", func() error { return DepthError(MaxTreeDepth + 1) }, []string{"node", fmt.Sprint(MaxTreeDepth + 1), fmt.Sprintf("at most %d levels", MaxTreeDepth)}, false},
		{"a node attribute at the nesting bound", func() error {
			return CheckAttribute("paragraph", "nested", crafted.NestedValue(maxNodeAttrNesting))
		}, nil, false},
		{"a node attribute past the nesting bound", func() error {
			return CheckAttribute("paragraph", "nested", crafted.NestedValue(maxNodeAttrNesting+1))
		}, []string{"paragraph", "nested", fmt.Sprintf("more than %d arrays and objects", maxNodeAttrNesting)}, false},
		{"a mark attribute at the nesting bound", func() error {
			return CheckMark("paragraph", "link", map[string]any{"nested": crafted.NestedValue(maxMarkAttrNesting)})
		}, nil, false},
		{"a mark attribute past the nesting bound", func() error {
			return CheckMark("paragraph", "link", map[string]any{"nested": crafted.NestedValue(maxMarkAttrNesting + 1)})
		}, []string{"paragraph", "link", "nested", fmt.Sprintf("more than %d arrays and objects", maxMarkAttrNesting)}, false},
		{"a pasted ask has null server-owned attributes", func() error {
			doc, err := Parse(":::ask{#pasted-ask}\nWhich option?\n:::\n")
			if err != nil {
				return err
			}
			ask := doc.Children[0]
			raw := ask.Attrs.asMap(ask.Type, false)
			server := ServerAttributes(ask.Type)
			if len(server) == 0 {
				return errors.New("the ask manifest names no server-owned attributes")
			}
			for _, key := range server {
				raw[key] = nil
			}
			ask.Attrs = decodeNodeAttrs(ask.Type, raw, false, false)
			if err := doc.Validate(); err != nil {
				return fmt.Errorf("the read refuses the pasted ask: %w", err)
			}
			var refused []error
			for _, key := range server {
				if err := CheckAttribute(ask.Type, key, raw[key]); err != nil {
					refused = append(refused, err)
				}
			}
			return errors.Join(refused...)
		}, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := row.check()
			if len(row.refusal) == 0 {
				if err != nil {
					t.Fatalf("membership check = %v, want admission", err)
				}
				return
			}
			if !errors.Is(err, ErrSchema) || errors.Is(err, ErrUnknownElement) != row.unknown {
				t.Fatalf("membership check = %v, want ErrSchema and ErrUnknownElement %t", err, row.unknown)
			}
			for _, part := range row.refusal {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("membership check = %v, want cause containing %q", err, part)
				}
			}
		})
	}
}

func TestCountAndOrderRulesAreNotJudged(t *testing.T) {
	t.Parallel()
	const table = "| Header |\n| --- |\n| Cell |\n"
	for _, row := range []struct {
		name     string
		markdown string
		change   func(*Node)
		refusal  string
	}{
		{"an empty bullet list", "- Item.\n", func(list *Node) {
			list.Children = nil
		}, "bullet_list requires list items"},
		{"a table cell with two paragraphs", table, func(table *Node) {
			cell := table.Children[1].Children[0]
			cell.Children = append(cell.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Second."}}})
		}, "table_cell requires one paragraph"},
		{"a table with no header row", table, func(table *Node) {
			table.Children = table.Children[1:]
		}, "table requires a header row followed by rows"},
		{"a table with no body row", table, func(table *Node) {
			table.Children = table.Children[:1]
		}, "table requires a header row followed by rows"},
		{"a list item starts with a list", "- Item.\n\n  - Nested.\n", func(list *Node) {
			item := list.Children[0]
			item.Children = []*Node{item.Children[1]}
		}, "list item requires a paragraph followed by blocks"},
		{"an empty requirement", ":::requirement{#r1}\nRequired.\n:::\n", func(requirement *Node) {
			requirement.Children = nil
		}, `typed block "requirement" content "paragraph+" requires one or more paragraphs`},
		{"an ask with no children", ":::ask{#ask1}\nWhich option?\n:::\n", func(ask *Node) {
			ask.Children = nil
		}, `typed block "ask" requires block children`},
		{"an ask holds admitted children in any order", ":::ask{#ask1}\nWhich option?\n\n- One.\n:::\n", func(ask *Node) {
			reading := &Node{Type: "reading", Attrs: Attrs{BlockID: Some("reading")}, Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Read."}}}}}
			ask.Children = []*Node{reading, ask.Children[1], ask.Children[0]}
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// A marked sibling also exercises CheckMark when the changed block has
			// no children. Every row visits all four membership functions.
			doc, err := Parse(row.markdown + "\nUnchanged [link](https://example.com).\n")
			if err != nil {
				t.Fatal(err)
			}
			row.change(doc.Children[0])
			err = doc.Validate()
			if row.refusal == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want the any-order ask admitted", err)
				}
			} else if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("Validate() = %v, want ErrSchema containing %q", err, row.refusal)
			}
			var visit func(*Node, string, int)
			visit = func(node *Node, parent string, depth int) {
				if depth != 0 && !AdmitsChild(parent, node.Type) {
					t.Errorf("AdmitsChild(%q, %q) = false, want admission", parent, node.Type)
				}
				if err := DepthError(depth); err != nil {
					t.Errorf("DepthError(%d) = %v", depth, err)
				}
				for key, value := range node.Attrs.asMap(node.Type, false) {
					if err := CheckAttribute(node.Type, key, value); err != nil {
						t.Errorf("CheckAttribute(%q, %q) = %v", node.Type, key, err)
					}
				}
				for _, mark := range node.Marks {
					if err := CheckMark(parent, mark.Type, mark.Attrs.asMap(mark.Type, false)); err != nil {
						t.Errorf("CheckMark(%q, %q) = %v", parent, mark.Type, err)
					}
				}
				for _, child := range node.Children {
					visit(child, node.Type, depth+1)
				}
			}
			visit(doc, "", 0)
		})
	}
}
