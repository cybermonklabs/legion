package pmdoc

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestDifferingBlocksAreWhatAnEditLeftAsNoNodeOfBoth(t *testing.T) {
	t.Parallel()
	paragraphs := func(names string) []*Node {
		blocks := make([]*Node, 0, len(names))
		for _, name := range names {
			blocks = append(blocks, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(string(name))}})
		}
		return blocks
	}
	typed := func(id Attr[string], inner ...*Node) *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: id}, Children: append(paragraphs("z"), inner...)}
	}
	before := paragraphs("abcdefgh")
	in := func(names string, blocks []*Node) []*Node {
		chosen := make([]*Node, 0, len(names))
		for _, name := range names {
			chosen = append(chosen, blocks[slices.IndexFunc(blocks, func(block *Node) bool { return block.ID() == string(name) })])
		}
		return chosen
	}
	made := paragraphs("abcdefghxyz")
	first, second, changed := typed(Some("q")), typed(Some("q")), typed(Some("r"))
	nested := &Node{Type: "blockquote", Attrs: Attrs{BlockID: Some("n")}, Children: []*Node{typed(Some("q"))}}
	unnamed := typed(Attr[string]{})
	for _, test := range []struct {
		name             string
		before, after    []*Node
		ids              []string
		wantWas, wantNow []*Node
	}{
		{"one changed", before, slices.Concat(before[:3], in("d", made), before[4:]), nil, in("d", before), in("d", made)},
		{"the first and the last changed", before, slices.Concat(in("a", made), before[1:7], in("h", made)), nil, in("ah", before), in("ah", made)},
		{"one added between others", before, slices.Concat(before[:3], in("x", made), before[3:]), nil, nil, in("x", made)},
		{"two added apart", before, slices.Concat(in("x", made), before[:7], in("y", made), before[7:]), nil, nil, in("xy", made)},
		{"two deleted apart", before, slices.Concat(before[1:6], before[7:]), nil, in("ag", before), nil},
		{"one split and one deleted", before, slices.Concat(before[:1], in("xy", made), before[2:5], before[6:]), nil, in("bf", before), in("xy", made)},
		{"the first moved to the end", before, slices.Concat(before[1:], before[:1]), nil, in("a", before), in("a", before)},
		{"the last moved to the front", before, slices.Concat(before[7:], before[:7]), nil, in("h", before), in("h", before)},
		{"two swapped, and one changed between them", before, slices.Concat(before[7:], before[1:3], in("d", made), before[4:7], before[:1]), nil, in("adh", before), in("hda", slices.Concat(before[:3], in("d", made), before[4:]))},
		{"nothing", before, slices.Clone(before), nil, nil, nil},
		{"all of them", before, made, nil, before, made},
		{"a typed block whose id another holds", slices.Concat([]*Node{first}, before, []*Node{second}), slices.Concat([]*Node{first}, before, []*Node{changed}), nil, []*Node{first, second}, []*Node{first, changed}},
		{"a typed block whose id one in a quote holds", slices.Concat(before, []*Node{nested, second}), slices.Concat(before, []*Node{nested}), nil, []*Node{nested, second}, []*Node{nested}},
		{"a paragraph beside typed blocks", slices.Concat([]*Node{first}, before), slices.Concat([]*Node{first}, before[1:]), nil, in("a", before), nil},
		{"a paragraph, where a typed block without an id is asked for", slices.Concat([]*Node{first, unnamed}, before), slices.Concat([]*Node{first, unnamed}, before[1:]), []string{""}, slices.Concat([]*Node{unnamed}, in("a", before)), []*Node{unnamed}},
	} {
		was, now := DifferingBlocks(&Node{Type: "doc", Children: test.before}, &Node{Type: "doc", Children: test.after}, test.ids...)
		if !slices.Equal(was.Children, test.wantWas) || !slices.Equal(now.Children, test.wantNow) {
			names := func(blocks []*Node) (names []string) {
				for _, block := range blocks {
					names = append(names, fmt.Sprintf("%s %q %p", block.Type, block.ID(), block))
				}
				return names
			}
			t.Errorf("%s: the blocks that differ are\n%v before and\n%v after, want\n%v and\n%v", test.name, names(was.Children), names(now.Children), names(test.wantWas), names(test.wantNow))
		}
	}
	only := &Node{Type: "doc", Children: before}
	if was, now := DifferingBlocks(nil, only); was != nil || now != only {
		t.Error("a document beside none is not answered as it is")
	}
}

type editGen struct {
	operationGen
	extra []string
}

func (g *editGen) typedBlock() *Node {
	markdown := g.one(append([]string{
		":::plan_task{#%s size=\"90m\"}\nalpha\n:::", ":::plan_task{#%s size=\"0m\"}\nbeta\n:::", ":::plan_task{#%s size=\"12000m\"}\ngamma\n:::",
		":::plan_task{#%s}\none\n:::", ":::callout{#%s kind=\"note\" title=\"T\"}\ntwo\n:::",
	}, g.extra...)...)
	doc, err := ParseWithBlockIDs(fmt.Sprintf(markdown, g.one("t1", "t2", "t3", g.mint()))+"\n", g.mint)
	if err != nil {
		panic(err)
	}
	block := doc.Children[0]
	if g.IntN(12) == 0 {
		block.Attrs = block.Attrs.withoutID()
	}
	if g.IntN(4) == 0 {
		block = &Node{Type: "blockquote", Attrs: Attrs{BlockID: Some(g.mint())}, Children: []*Node{block}}
	}
	return block
}

func (g *editGen) started() *Node {
	doc := g.document()
	for range 1 + g.IntN(5) {
		doc.Children = slices.Insert(doc.Children, g.IntN(len(doc.Children)+1), g.typedBlock())
	}
	return doc
}

func (g *editGen) edited(doc *Node) *Node {
	blocks := slices.Clone(doc.Children)
	for range 1 + g.IntN(4) {
		at := g.IntN(len(blocks))
		block := blocks[at]
		switch g.one("change", "change", "change", "size", "insert", "delete", "move", "swap ids", "misplace") {
		case "change":
			block = cloneNode(block)
			block.Children = append(block.Children, g.more(block))
			blocks[at] = block
		case "size":
			block = cloneNode(block)
			Walk(block, func(node *Node) bool {
				if node.Type == "plan_task" {
					if node.Attrs.Block == nil {
						node.Attrs.Block = BlockValues{}
					}
					node.Attrs.Block["size"] = []any{float64(0), float64(90), float64(12000), float64(12001)}[g.IntN(4)]
				}
				return true
			})
			blocks[at] = block
		case "insert":
			blocks = slices.Insert(blocks, at, g.typedBlock())
		case "delete":
			if len(blocks) > 1 {
				blocks = slices.Delete(blocks, at, at+1)
			}
		case "move":
			blocks = slices.Insert(slices.Delete(blocks, at, at+1), g.IntN(len(blocks)), block)
		case "swap ids":
			block = cloneNode(block)
			block.Attrs.BlockID = blocks[g.IntN(len(blocks))].Attrs.BlockID
			blocks[at] = block
		case "misplace":
			if g.IntN(4) == 0 {
				blocks[at] = &Node{Type: g.one("list_item", "text", "unheard_of"), Children: block.Children}
			}
		}
	}
	return &Node{Type: "doc", Children: blocks}
}

func (g *editGen) more(block *Node) *Node {
	if isTextblock(block.Type) {
		return &Node{Type: "text", Text: " more"}
	}
	return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(g.mint())}, Children: []*Node{{Type: "text", Text: "more"}}}
}

func requireEditsJudgedAsWholeDocuments(t *testing.T, seed uint64, extra ...string) {
	t.Helper()
	answers := map[string]int{}
	for draw := range uint64(4000) {
		g := &editGen{operationGen: operationGen{Rand: rand.New(rand.NewPCG(seed, draw))}, extra: extra}
		valid, err := ValidateDocument(g.started(), "test")
		if err != nil {
			t.Fatalf("draw %d: the document is not valid: %v", draw, err)
		}
		edited := g.edited(valid.Node())
		next, err := valid.ValidateEdit(edited, "test")
		whole, wantErr := ValidateDocument(edited, "test")
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || next.Node() != whole.Node() || next.schema != whole.schema {
			t.Fatalf("draw %d: the edit is judged %v, and the whole document %v", draw, err, wantErr)
		}
		if err != nil {
			answers["not valid"]++
			continue
		}
		got := refuseUncreatableEdit(valid.Node(), edited)
		want := refuseUncreatable(edited.Children, func() *Node { return valid.Node() })
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("draw %d: the edit is refused for %v, and the whole document for %v\nbefore: %s\nafter: %s", draw, got, want, described(valid.Node()), described(edited))
		}
		switch {
		case want == nil:
			answers["taken"]++
		case strings.Contains(want.Error(), "minutes"):
			answers["refused for its minutes"]++
		default:
			answers["refused for what it makes"]++
		}
	}
	t.Logf("the edits: %v", answers)
	for _, answer := range []string{"not valid", "taken", "refused for its minutes", "refused for what it makes"} {
		if answers[answer] < 40 && (answer != "refused for what it makes" || len(extra) > 0) {
			t.Errorf("%s: %d, too few to compare", answer, answers[answer])
		}
	}
}

func TestTheBlocksOfAnEditAreJudgedAsTheWholeDocument(t *testing.T) {
	t.Parallel()
	requireEditsJudgedAsWholeDocuments(t, 20270101)
}

func TestTheBlocksOfAnEditAreJudgedAsTheWholeDocumentWhereABlockIsStaged(t *testing.T) {
	built := BuiltSchemaVersion()
	var staged BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &staged); err != nil {
		t.Fatalf("decode the embedded manifest: %v", err)
	}
	staged.Types = append(slices.Clone(staged.Types), BlockTypeSchema{
		Name: "staged", Content: BlockContentParagraphs, Render: "host", Since: built, CreatableSince: built + 1,
	})
	shipped := active.Load()
	if err := installStoreManifest(t, staged); err != nil {
		t.Fatalf("install the manifest that stages the typed block staged: %v", err)
	}
	requireEditsJudgedAsWholeDocuments(t, 20270102, ":::staged{#%s}\nalpha\n:::", ":::staged{#%s}\nbeta\n:::")

	g := &editGen{operationGen: operationGen{Rand: rand.New(rand.NewPCG(20270103, 1))}}
	doc := g.document()
	doc.Children = append(doc.Children, &Node{Type: "staged", Attrs: Attrs{BlockID: Some("s")}, Children: []*Node{paragraph("alpha")}})
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatalf("a document with the staged block: %v", err)
	}
	shipped.install()
	_, err = valid.ValidateEdit(doc, "test")
	if _, want := ValidateDocument(doc, "test"); want == nil || fmt.Sprint(err) != want.Error() {
		t.Errorf("after an install of a manifest without the block the edit is judged %v, want %v", err, want)
	}
}
