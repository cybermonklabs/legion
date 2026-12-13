package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// identityVariant is one writing of a qualification row's tree with other block IDs: the tree,
// what changed, and the typed block whose ID it changed, with that ID's text before and after, or
// nil where it changed none.
type identityVariant struct {
	name          string
	tree          *Node
	typed         *Node
	typedFrom, to string
}

// The renderer decides how a paragraph holding only HTML is written from the document's
// structure and the HTML's value, never from a block ID: each qualification row's tree writes the
// same markdown, layout ends and flags, and block ranges in every variant of its IDs - every block
// that writes no ID given a fresh one, none, all but one, or the HTML paragraph's ID given again to
// another block - and the native decision on every variant is the R1 predicate the browser
// editor's readings give that row. A typed block writes its ID in its opening fence and is never
// written without one, so its variants give it another ID, or the HTML paragraph's where it holds
// that paragraph, which changes that ID's text in the fence alone. Two variants that Node.Equal
// finds equal and EqualWithBlockIDs apart, with the same typed-block IDs, are a counted pair, and
// each holder kind has one.
func TestTheWriterDecidesNoHTMLByABlockID(t *testing.T) {
	t.Parallel()
	counted := map[string]int{}
	for _, row := range qualificationRows(t) {
		label := fmt.Sprintf("%q in %s", row.value, row.holder.name)
		variants := identityVariants(row.tree)
		base := identityWriting(t, label+", as built", variants[0])
		fresh := identityWriting(t, label+", fresh IDs", variants[1])
		for index, variant := range variants {
			if decision := nativeFlowDecision(t, variant.tree); decision != row.predicate {
				t.Errorf("%s, %s: the writer takes it as a whole block of HTML: %t, the browser editor's predicate is %t", label, variant.name, decision, row.predicate)
			}
			if index == 0 {
				continue
			}
			got := identityWriting(t, label+", "+variant.name, variant)
			if got.markdown != base.markdown || !reflect.DeepEqual(got.ends, base.ends) || !reflect.DeepEqual(got.flags, base.flags) {
				t.Errorf("%s, %s writes %q, ends %v, flags %v; as built it writes %q, ends %v, flags %v",
					label, variant.name, got.markdown, got.ends, got.flags, base.markdown, base.ends, base.flags)
			}
			if wantRanges := expectedRanges(fresh, variant); !reflect.DeepEqual(got.ranges, wantRanges) {
				t.Errorf("%s, %s records the ranges %v, want %v", label, variant.name, got.ranges, wantRanges)
			}
			if strings.HasPrefix(variant.name, "the HTML paragraph's ID on") && variants[1].tree.Equal(variant.tree) &&
				!variants[1].tree.EqualWithBlockIDs(variant.tree) && reflect.DeepEqual(typedIDs(variants[1].tree), typedIDs(variant.tree)) {
				counted[identityKind(row.holder.name)]++
			}
		}
	}
	for _, kind := range []string{"item", "quote", "footnote definition", "nested", "typed block in an item", "typed block in a quote", "typed block in a footnote definition"} {
		if counted[kind] == 0 {
			t.Errorf("no counted pair in a %s holder", kind)
		}
	}
}

// identityKind is the holder kind a qualification holder counts its pairs under.
func identityKind(holder string) string {
	switch {
	case strings.HasPrefix(holder, "a typed block in "):
		return strings.TrimPrefix(holder, "a ")
	case holder == "a nested item" || strings.Contains(holder, " in a ") || strings.Contains(holder, " in an "):
		return "nested"
	case strings.Contains(holder, "item"):
		return "item"
	case strings.Contains(holder, "quote"):
		return "quote"
	case strings.Contains(holder, "footnote definition"):
		return "footnote definition"
	}
	return holder
}

// identityVariants is tree as built, with every block that writes no ID of its own given a fresh
// one, and the variants each change from that: no such ID at all, each such ID removed in turn,
// the HTML paragraph's ID on each other such block in turn, and each typed block's ID replaced in
// turn by another, and by the HTML paragraph's where the typed block holds it. Each fresh ID, and
// each typed ID's replacement, is as long as the typed IDs the trees carry, so a variant moves no
// position.
func identityVariants(tree *Node) []identityVariant {
	fresh := cloneNode(tree)
	var plain []*Node
	var html *Node
	number := 0
	walkNodes(fresh, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		if _, typed := typedBlock(node.Type); typed {
			return true
		}
		number++
		node.Attrs.BlockID = Some(fmt.Sprintf("b%d", number))
		plain = append(plain, node)
		if len(node.Children) == 1 && node.Children[0].Type == "html" {
			html = node
		}
		return true
	})
	variants := []identityVariant{{name: "as built", tree: tree}, {name: "fresh IDs", tree: fresh}}
	change := func(name string, edit func(copy *Node, plain []*Node)) {
		copy := cloneNode(fresh)
		var copied []*Node
		walkNodes(copy, func(node *Node) bool {
			if _, typed := typedBlock(node.Type); !typed && node.Type != "doc" && !isInlineNodeType(node.Type) {
				copied = append(copied, node)
			}
			return true
		})
		edit(copy, copied)
		variants = append(variants, identityVariant{name: name, tree: copy})
	}
	change("no IDs", func(_ *Node, copied []*Node) {
		for _, node := range copied {
			node.Attrs.BlockID = Attr[string]{}
		}
	})
	for index, node := range plain {
		change(fmt.Sprintf("no ID on %s %s", node.Type, node.ID()), func(_ *Node, copied []*Node) {
			copied[index].Attrs.BlockID = Attr[string]{}
		})
		if node != html {
			change(fmt.Sprintf("the HTML paragraph's ID on %s %s", node.Type, node.ID()), func(_ *Node, copied []*Node) {
				copied[index].Attrs.BlockID = Some(html.ID())
			})
		}
	}
	var holderOfHTML *Node
	walkNodes(fresh, func(node *Node) bool {
		for _, child := range node.Children {
			if child == html {
				holderOfHTML = node
			}
		}
		return true
	})
	typedIndex := 0
	walkNodes(fresh, func(node *Node) bool {
		if _, typed := typedBlock(node.Type); !typed {
			return true
		}
		at, from := typedIndex, node.ID()
		typedIndex++
		replacements := []string{strings.Repeat("t", len(from))}
		if node == holderOfHTML {
			replacements = append(replacements, html.ID())
		}
		for _, to := range replacements {
			copy := cloneNode(fresh)
			seen := 0
			var changed *Node
			walkNodes(copy, func(node *Node) bool {
				if _, typed := typedBlock(node.Type); typed {
					if seen == at {
						node.Attrs.BlockID, changed = Some(to), node
					}
					seen++
				}
				return true
			})
			variants = append(variants, identityVariant{name: fmt.Sprintf("the typed block %s as %s", from, to), tree: copy, typed: changed, typedFrom: from, to: to})
		}
		return true
	})
	return variants
}

// identityRendering is what a variant writes: its markdown, with a typed block's changed ID
// written back as it was, its layout's ends and flags, and the type and range of each block range
// recorded, in order.
type identityRendering struct {
	markdown string
	ends     []uint32
	flags    []blockFlags
	ranges   []string
}

// identityWriting renders variant through both writers, which must agree, and answers what it
// writes.
func identityWriting(t *testing.T, label string, variant identityVariant) identityRendering {
	t.Helper()
	markdown, offsets, err := RenderWithBlockOffsets(variant.tree)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	laidOut, laidOffsets, layout, err := RenderWithLayout(variant.tree)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if laidOut != markdown || !reflect.DeepEqual(laidOffsets, offsets) {
		t.Fatalf("%s: RenderWithLayout answers %q %v, RenderWithBlockOffsets %q %v", label, laidOut, laidOffsets, markdown, offsets)
	}
	if variant.typed != nil {
		markdown = strings.Replace(markdown, "{#"+variant.to, "{#"+variant.typedFrom, 1)
	}
	writing := identityRendering{markdown: markdown, ends: layout.ends, flags: layout.flags}
	for _, offset := range offsets {
		writing.ranges = append(writing.ranges, fmt.Sprintf("%s %d..%d", offset.Type, offset.From, offset.To))
	}
	return writing
}

// expectedRanges is the block ranges variant records, from those of fresh, where every block
// carries an ID: a block without an ID records none, and every other range stays.
func expectedRanges(fresh identityRendering, variant identityVariant) []string {
	// fresh records one range for each block a list item does not write, in the tree's order, the
	// order the renderer writes them in: keep the ranges of the blocks that still carry an ID.
	var ranges []string
	index := 0
	walkNodes(variant.tree, func(node *Node) bool {
		if node.Type == "doc" || node.Type == "list_item" || isInlineNodeType(node.Type) {
			return true
		}
		if index < len(fresh.ranges) && node.ID() != "" {
			ranges = append(ranges, fresh.ranges[index])
		}
		index++
		return true
	})
	return ranges
}

// typedIDs is the ID of each typed block tree holds, in its order.
func typedIDs(tree *Node) []string {
	var ids []string
	walkNodes(tree, func(node *Node) bool {
		if _, typed := typedBlock(node.Type); typed {
			ids = append(ids, node.ID())
		}
		return true
	})
	return ids
}
