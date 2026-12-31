package pmdoc

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	generatedOperationDocuments = 480
	generatedOperationSteps     = 10
)

type operationGen struct {
	*rand.Rand
	minted int
	typed  int
	marked int
}

func (g *operationGen) mint() string {
	g.minted++
	return fmt.Sprintf("b%d", g.minted)
}

func (g *operationGen) one(from ...string) string { return from[g.IntN(len(from))] }

func (g *operationGen) words() string {
	words := make([]string, 1+g.IntN(3))
	for index := range words {
		words[index] = g.one("alpha", "beta", "gamma", "delta", "one", "two", "é", "😀 up", "a1")
	}
	return strings.Join(words, " ")
}

func (g *operationGen) inline() string {
	runs := make([]string, 1+g.IntN(4))
	for index := range runs {
		words := g.words()
		switch g.IntN(12) {
		case 0:
			words = "**" + words + "**"
		case 1:
			words = "*" + words + "*"
		case 2:
			words = "`" + words + "`"
		case 3:
			words = "[" + words + "](https://example.com/a)"
		case 4:
			words = "https://example.com/" + g.one("a", "b")
		case 5:
			words = "~~" + words + "~~"
		}
		runs[index] = words
	}
	return strings.Join(runs, g.one(" ", " ", ", "))
}

func (g *operationGen) blocks(count, depth int) string {
	blocks := make([]string, count)
	for index := range blocks {
		blocks[index] = g.block(depth)
	}
	return strings.Join(blocks, "\n\n")
}

func (g *operationGen) block(depth int) string {
	kind := g.IntN(13)
	if depth == 0 {
		kind = g.IntN(5)
	}
	switch kind {
	case 0:
		return strings.Repeat("#", 1+g.IntN(3)) + " " + g.words()
	case 1:
		return g.inline() + "\\\n" + g.inline()
	case 5, 6:
		return g.list(depth)
	case 7, 8:
		return g.table()
	case 9:
		return "> " + strings.ReplaceAll(g.blocks(1+g.IntN(2), depth-1), "\n", "\n> ")
	case 10:
		g.typed++
		return fmt.Sprintf(":::callout{#c%d kind=\"note\" title=\"T\"}\n%s\n:::", g.typed, g.blocks(1+g.IntN(2), 0))
	case 11:
		return "```\n" + g.words() + "\n" + g.words() + "\n```"
	case 12:
		return g.one("---", "![alpha](https://example.com/i.png)")
	}
	return g.inline()
}

func (g *operationGen) list(depth int) string {
	marker := g.one("- ", "- ", "- [ ] ", "- [x] ", "1. ")
	indent := strings.Repeat(" ", len(strings.TrimRight(marker, "[]x "))+1)
	items := make([]string, 1+g.IntN(3))
	for index := range items {
		items[index] = marker + g.inline()
		if g.IntN(3) == 0 {
			items[index] += "\n" + indent + strings.ReplaceAll(g.block(depth-1), "\n", "\n"+indent)
			if g.IntN(2) == 0 {
				items[index] = strings.Replace(items[index], "\n", "\n\n", 1)
			}
		}
	}
	return strings.Join(items, "\n")
}

func (g *operationGen) table() string {
	columns := 1 + g.IntN(3)
	row := func(cell func() string) string {
		cells := make([]string, columns)
		for index := range cells {
			cells[index] = cell()
		}
		return "| " + strings.Join(cells, " | ") + " |"
	}
	rows := []string{row(g.words), row(func() string { return "---" })}
	for range 1 + g.IntN(3) {
		rows = append(rows, row(g.inline))
	}
	return strings.Join(rows, "\n")
}

func (g *operationGen) document() *Node {
	doc, err := ParseWithBlockIDs(g.blocks(3+g.IntN(8), 2)+"\n", g.mint)
	for err != nil {
		doc, err = ParseWithBlockIDs(g.blocks(3+g.IntN(8), 2)+"\n", g.mint)
	}
	for range g.IntN(6) {
		g.decorate(doc)
	}
	return doc
}

func (g *operationGen) decorate(doc *Node) {
	var blocks, holders []*Node
	Walk(doc, func(node *Node) bool {
		if node.Type != "doc" && !isInlineNodeType(node.Type) {
			blocks = append(blocks, node)
		}
		if isTextblock(node.Type) && node.Type != "code_block" && len(node.Children) > 0 {
			holders = append(holders, node)
		}
		return true
	})
	block := blocks[g.IntN(len(blocks))]
	switch kind := g.IntN(8); {
	case kind == 0 && !IsTypedBlock(block.Type):
		block.Attrs = block.Attrs.withoutID()
	case kind == 1 && !IsTypedBlock(block.Type):
		block.SetID(blocks[g.IntN(len(blocks))].ID())
	case len(holders) == 0:
	case kind == 2:
		if holder := holders[g.IntN(len(holders))]; holder.Type == "paragraph" {
			holder.Children = nil
		}
	default:
		if g.IntN(4) > 0 {
			g.marked++
		}
		mark := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(fmt.Sprintf("m%d", g.marked)), By: Some("user:alice")}}}
		first := g.IntN(len(holders))
		for _, holder := range holders[first:min(len(holders), first+1+g.IntN(3))] {
			g.markRun(holder, mark)
		}
	}
}

func (g *operationGen) markRun(holder *Node, mark Mark) {
	at := g.IntN(len(holder.Children))
	run := holder.Children[at]
	if run.Type != "text" || nodeHasMarkID(run, mark.Type, mark.Attrs.ID().Value()) {
		return
	}
	chars := []rune(run.Text)
	from := g.IntN(len(chars))
	to := from + 1 + g.IntN(len(chars)-from)
	pieces := []*Node{
		{Type: "text", Text: string(chars[:from]), Marks: run.Marks},
		{Type: "text", Text: string(chars[from:to]), Marks: append(slices.Clone(run.Marks), mark)},
		{Type: "text", Text: string(chars[to:]), Marks: run.Marks},
	}
	holder.Children = slices.Replace(holder.Children, at, at+1, slices.DeleteFunc(pieces, func(piece *Node) bool { return piece.Text == "" })...)
}

func (g *operationGen) rangeIn(doc *Node) Range {
	var textblocks []Range
	var within *Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			textblocks = append(textblocks, Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	size := Size(doc)
	if len(textblocks) > 0 && g.IntN(6) > 0 {
		within = &textblocks[g.IntN(len(textblocks))]
	}
	switch {
	case within == nil:
		from := g.IntN(size+3) - 1
		return Range{From: from, To: from + g.IntN(max(1, min(size, 60)))}
	case g.IntN(3) == 0:
		return *within
	default:
		from := within.From + g.IntN(within.To-within.From+1)
		return Range{From: from, To: from + g.IntN(within.To-from+1)}
	}
}

func (g *operationGen) quoteIn(doc *Node) string {
	text := []rune(buildFlattenedText(doc, false).value)
	quote := g.words()
	if len(text) > 0 && g.IntN(8) > 0 {
		from := g.IntN(len(text))
		quote = string(text[from : from+1+g.IntN(min(len(text)-from, 24))])
	}
	switch g.IntN(16) {
	case 0:
		return "**" + quote + "**"
	case 1:
		return "[" + quote + "](https://example.com/a)"
	case 2:
		return strings.ReplaceAll(quote, " ", "  ")
	case 3:
		return quote + " "
	case 4:
		return "# " + quote
	case 5:
		return "- " + strings.TrimSpace(quote)
	case 6:
		return "1. " + strings.TrimSpace(quote)
	case 7:
		return "\n" + quote
	case 8:
		return "`" + quote + "`"
	case 9:
		return g.one("", " ", "#", "- ", "\x00", quote+"\x00", "\xff"+quote)
	}
	return quote
}

func (g *operationGen) idIn(doc *Node) string {
	var ids []string
	Walk(doc, func(node *Node) bool {
		ids = append(ids, node.ID())
		return true
	})
	if g.IntN(12) == 0 {
		return "absent"
	}
	return ids[g.IntN(len(ids))]
}

func (g *operationGen) fragment() *Node {
	markdown := ""
	switch g.IntN(5) {
	case 0:
	case 1, 2:
		return &Node{Type: "doc", Children: []*Node{paragraph(g.words())}}
	default:
		markdown = g.blocks(1+g.IntN(2), 1)
	}
	fragment, err := parseStampedAt(markdown, fromStart, keepLeadingMark, NewWriteBudget(), g.mint)
	if err != nil {
		return g.fragment()
	}
	return fragment
}

type operationAnswer struct {
	tree  *Node
	other any
	err   error
}

type generatedOperation struct {
	name        string
	run, frozen func() operationAnswer
}

func (g *operationGen) operation(doc *Node, valid ValidDocument, frozen frozenDocument) generatedOperation {
	r, id, after, index := g.rangeIn(doc), g.idIn(doc), g.IntN(2) == 0, g.IntN(5)-1
	with := g.fragment()
	withFrozen := cloneNode(with)
	of := func(tree *Node, err error) operationAnswer { return operationAnswer{tree: tree, err: err} }
	switch g.IntN(14) {
	case 0, 1, 2:
		cutOf := func(tree *Node, cut CutRows, err error) operationAnswer {
			return operationAnswer{tree: tree, err: err, other: [][]int{pathOf(tree, cut.start), pathOf(tree, cut.end), pathOf(tree, cut.header)}}
		}
		return generatedOperation{
			name:   fmt.Sprintf("SpliceCut(%v, %s)", r, describedTree(with)),
			run:    func() operationAnswer { return cutOf(valid.SpliceCut(r, with)) },
			frozen: func() operationAnswer { return cutOf(frozen.SpliceCut(r, withFrozen)) },
		}
	case 3:
		return generatedOperation{
			name:   fmt.Sprintf("Splice(%v, %s) at a place", r.From, describedTree(with)),
			run:    func() operationAnswer { return of(valid.Splice(Range{From: r.From, To: r.From}, with)) },
			frozen: func() operationAnswer { return of(frozen.Splice(Range{From: r.From, To: r.From}, withFrozen)) },
		}
	case 4, 5:
		name, boundary, frozenBoundary := "BlockBoundary", valid.BlockBoundary, frozen.BlockBoundary
		if ListContent(with) {
			name, boundary, frozenBoundary = "ListBoundary", valid.ListBoundary, frozen.ListBoundary
		}
		return generatedOperation{
			name: fmt.Sprintf("InsertAt(%s(%v, %t), %s)", name, r, after, describedTree(with)),
			run: func() operationAnswer {
				at, err := boundary(r, after)
				if err != nil {
					return operationAnswer{err: err}
				}
				return of(valid.InsertAt(at, with))
			},
			frozen: func() operationAnswer {
				at, err := frozenBoundary(r, after)
				if err != nil {
					return operationAnswer{err: err}
				}
				return of(frozen.InsertAt(at, withFrozen))
			},
		}
	case 6:
		markdown := "| " + strings.Join([]string{g.words(), g.words()}[:1+g.IntN(2)], " | ") + " |\n"
		rows := func(tree *Node, inserted bool, err error) operationAnswer {
			return operationAnswer{tree: tree, other: inserted, err: err}
		}
		return generatedOperation{
			name:   fmt.Sprintf("InsertTableRows(%v, %q, %t)", r, markdown, after),
			run:    func() operationAnswer { return rows(valid.InsertTableRows(r, markdown, after, nil, NewWriteBudget())) },
			frozen: func() operationAnswer { return rows(frozen.InsertTableRows(r, markdown, after, nil, NewWriteBudget())) },
		}
	case 7:
		held := map[string]struct{}{}
		if ids, err := frozen.BlockDescendantIDs(id); err == nil {
			for _, id := range ids {
				if g.IntN(5) > 0 {
					held[id] = struct{}{}
				}
			}
		}
		return generatedOperation{
			name:   fmt.Sprintf("DeleteBlockKeeping(%q, %v)", id, slices.Sorted(maps.Keys(held))),
			run:    func() operationAnswer { return of(valid.DeleteBlockKeeping(id, held)) },
			frozen: func() operationAnswer { return of(frozen.DeleteBlockKeeping(id, held)) },
		}
	case 8, 9:
		id = g.idOf(doc, "table", id)
		if after {
			return generatedOperation{
				name:   fmt.Sprintf("DeleteTableRow(%q, %d)", id, index),
				run:    func() operationAnswer { return of(valid.DeleteTableRow(id, index)) },
				frozen: func() operationAnswer { return of(frozen.DeleteTableRow(id, index)) },
			}
		}
		return generatedOperation{
			name:   fmt.Sprintf("DeleteTableColumn(%q, %d)", id, index),
			run:    func() operationAnswer { return of(valid.DeleteTableColumn(id, index)) },
			frozen: func() operationAnswer { return of(frozen.DeleteTableColumn(id, index)) },
		}
	case 10:
		removed := func(tree *Node, removed bool, err error) operationAnswer {
			return operationAnswer{tree: tree, other: removed, err: err}
		}
		return generatedOperation{
			name:   fmt.Sprintf("DeleteTextblock(%v)", r),
			run:    func() operationAnswer { return removed(valid.DeleteTextblock(r)) },
			frozen: func() operationAnswer { return removed(frozen.DeleteTextblock(r)) },
		}
	case 11:
		if g.IntN(4) > 0 {
			id = g.idOf(doc, []string{"paragraph", "heading", "list_item", "callout"}[g.IntN(4)], id)
		}
		return generatedOperation{
			name:   fmt.Sprintf("MoveBlock(%q, %v, %t)", id, r, after),
			run:    func() operationAnswer { return of(valid.MoveBlock(id, r, after, nil)) },
			frozen: func() operationAnswer { return of(frozen.MoveBlock(id, r, after, nil)) },
		}
	case 12:
		if after {
			id = g.idOf(doc, "callout", id)
			into := func(tree, fragment *Node, err error) operationAnswer {
				return operationAnswer{tree: tree, other: describedTree(fragment), err: err}
			}
			return generatedOperation{
				name: fmt.Sprintf("InsertInto(%q, %s)", id, describedTree(with)),
				run: func() operationAnswer {
					return into(valid.InsertInto(id, func(string) (*Node, error) { return with, nil }))
				},
				frozen: func() operationAnswer {
					return into(frozen.InsertInto(id, func(string) (*Node, error) { return withFrozen, nil }))
				},
			}
		}
		if g.IntN(3) > 0 {
			id = g.idOf(doc, "paragraph", id)
		}
		typeName, attributes := "callout", map[string]any{"kind": "note"}
		if g.IntN(3) == 0 {
			typeName, attributes = "requirement", nil
		}
		return generatedOperation{
			name:   fmt.Sprintf("RetypeBlock(%q, %s)", id, typeName),
			run:    func() operationAnswer { return of(RetypeBlock(doc, id, typeName, attributes)) },
			frozen: func() operationAnswer { return of(frozenRetypeBlock(frozen.doc, id, typeName, attributes)) },
		}
	default:
		if after {
			at := g.openingOf(doc, r.From, func(node, _ *Node) bool { return node.Type == "heading" })
			return generatedOperation{
				name:   fmt.Sprintf("SetHeadingLevel(%d, %d)", at, index),
				run:    func() operationAnswer { return of(valid.SetHeadingLevel(at, index)) },
				frozen: func() operationAnswer { return of(frozenSetHeadingLevel(frozen.doc, at, index)) },
			}
		}
		at := g.openingOf(doc, r.From, func(_, parent *Node) bool {
			_, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get()
			return task
		})
		return generatedOperation{
			name:   fmt.Sprintf("SetTaskChecked(%d, %t)", at, index > 1),
			run:    func() operationAnswer { return of(valid.SetTaskChecked(at, index > 1)) },
			frozen: func() operationAnswer { return of(frozenSetTaskChecked(frozen.doc, at, index > 1)) },
		}
	}
}

func (g *operationGen) openingOf(doc *Node, otherwise int, wanted func(node, parent *Node) bool) int {
	var openings []int
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if isTextblock(node.Type) && wanted(node, nodeAtPath(doc, path[:len(path)-1])) {
			openings = append(openings, pos+1)
		}
		return true
	})
	if len(openings) == 0 || g.IntN(6) == 0 {
		return otherwise
	}
	return openings[g.IntN(len(openings))]
}

func (g *operationGen) idOf(doc *Node, nodeType, otherwise string) string {
	var ids []string
	Walk(doc, func(node *Node) bool {
		if node.Type == nodeType {
			ids = append(ids, node.ID())
		}
		return true
	})
	if len(ids) == 0 || g.IntN(10) == 0 {
		return otherwise
	}
	return ids[g.IntN(len(ids))]
}

func pathOf(tree, wanted *Node) []int {
	var found []int
	walk(tree, func(node *Node, path []int, _, _ int) bool {
		if wanted != nil && node == wanted {
			found = append([]int{}, path...)
		}
		return found == nil
	})
	return found
}

func describedTree(tree *Node) string {
	if tree == nil {
		return "no tree"
	}
	var out strings.Builder
	var describe func(node *Node)
	describe = func(node *Node) {
		fmt.Fprintf(&out, "(%s#%s", node.Type, node.ID())
		if node.Text != "" {
			fmt.Fprintf(&out, " %q", node.Text)
		}
		for _, mark := range node.Marks {
			fmt.Fprintf(&out, " @%s", mark.Type)
		}
		for _, child := range node.Children {
			describe(child)
		}
		out.WriteByte(')')
	}
	describe(tree)
	return out.String()
}

func sameButFreshIDs(got, want *Node, known map[string]bool) bool {
	if got == nil || want == nil {
		return got == want
	}
	if !got.Equal(want) {
		return false
	}
	var wantIDs []string
	Walk(want, func(node *Node) bool {
		wantIDs = append(wantIDs, node.ID())
		return true
	})
	fresh, taken := map[string]string{}, map[string]string{}
	same, index := true, 0
	Walk(got, func(node *Node) bool {
		id, want := node.ID(), wantIDs[index]
		index++
		if id == "" || want == "" || known[id] || known[want] {
			same = id == want
			return same
		}
		if fresh[id] == "" && taken[want] == "" {
			fresh[id], taken[want] = want, id
		}
		same = fresh[id] == want
		return same
	})
	return same
}

func sameRefusal(got, want error) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return reflect.TypeOf(got) == reflect.TypeOf(want) && got.Error() == want.Error()
}

func knownIDs(trees ...*Node) map[string]bool {
	known := map[string]bool{}
	for _, tree := range trees {
		Walk(tree, func(node *Node) bool {
			known[node.ID()] = true
			return true
		})
	}
	return known
}

func TestEveryOperationAnswersAsOverADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	const shards = 8
	var counts [shards]struct{ done, refused map[string]int }
	t.Run("documents", func(t *testing.T) {
		for shard := range counts {
			t.Run(strconv.Itoa(shard), func(t *testing.T) {
				t.Parallel()
				done, refused := map[string]int{}, map[string]int{}
				counts[shard].done, counts[shard].refused = done, refused
				for seed := shard; seed < generatedOperationDocuments; seed += shards {
					requireOperationsLikeFrozen(t, uint64(seed), done, refused)
				}
			})
		}
	})
	for _, name := range []string{
		"SpliceCut", "Splice", "InsertAt", "InsertTableRows", "DeleteBlockKeeping", "DeleteTableRow", "DeleteTableColumn",
		"DeleteTextblock", "MoveBlock", "InsertInto", "RetypeBlock", "SetHeadingLevel", "SetTaskChecked",
	} {
		done, refused := 0, 0
		for _, count := range counts {
			done, refused = done+count.done[name], refused+count.refused[name]
		}
		t.Logf("%s was done %d times and refused %d times", name, done, refused)
		if min(done, refused) < 20 {
			t.Errorf("%s was done %d times and refused %d times, too few to compare", name, done, refused)
		}
	}
}

func requireOperationsLikeFrozen(t *testing.T, seed uint64, done, refused map[string]int) {
	t.Helper()
	g := &operationGen{Rand: rand.New(rand.NewPCG(20261230, seed))}
	first := g.document()
	valid, err := ValidateDocument(first, "test")
	if err != nil {
		t.Fatalf("seed %d: the generated document is not valid: %v", seed, err)
	}
	valid = valid.ForEdits()
	doc, frozen := first, frozenDocument{doc: cloneNode(first)}
	firstBefore := cloneNode(first)
	texts, priorTexts := NewBlockTexts(doc), BlockText(doc)
	var splits MarkSplits
	for step := range generatedOperationSteps {
		at := fmt.Sprintf("seed %d step %d over %s", seed, step, describedTree(doc))
		if got, want := splits.Of(doc), frozenMarkSplits(doc); !maps.Equal(got, want) {
			t.Fatalf("%s: the marks' splits are %v, want %v", at, got, want)
		}
		requireSamePlaces(t, g, at, valid, frozen)
		requireSameRefusalOfAnEdit(t, g, at, valid)
		operation := g.operation(doc, valid, frozen)
		got := operation.run()
		if !doc.EqualWithBlockIDs(frozen.doc) {
			t.Fatalf("%s: %s changed the document it was given to %s", at, operation.name, describedTree(doc))
		}
		known := knownIDs(doc)
		want := operation.frozen()
		if !sameRefusal(got.err, want.err) {
			t.Fatalf("%s: %s is refused with %v, want %v", at, operation.name, got.err, want.err)
		}
		if !reflect.DeepEqual(got.other, want.other) || !sameButFreshIDs(got.tree, want.tree, known) {
			t.Fatalf("%s: %s answers %v and\n%s\nwant %v and\n%s", at, operation.name, got.other, describedTree(got.tree), want.other, describedTree(want.tree))
		}
		name, _, _ := strings.Cut(operation.name, "(")
		if got.err != nil || got.tree == nil {
			refused[name]++
			continue
		}
		done[name]++
		next, err := valid.Edited(got.tree, "test")
		_, wantErr := ValidateDocument(got.tree, "test")
		if !sameRefusal(err, wantErr) || err != nil {
			t.Fatalf("%s: %s made a document that Edited refuses with %v and ValidateDocument with %v", at, operation.name, err, wantErr)
		}
		gained, added := texts.Next(got.tree)
		wantGained, wantTexts := BlocksGainingText(priorTexts, got.tree)
		if !slices.Equal(gained, wantGained) {
			t.Fatalf("%s: after %s the blocks that gained text are %v, want %v", at, operation.name, gained, wantGained)
		}
		wantAdded := slices.DeleteFunc(slices.Sorted(maps.Keys(wantTexts)), func(id string) bool {
			_, held := priorTexts[id]
			return held
		})
		if slices.Sort(added); !slices.Equal(added, wantAdded) {
			t.Fatalf("%s: after %s the blocks added are %v, want %v", at, operation.name, added, wantAdded)
		}
		doc, valid, priorTexts = got.tree, next, wantTexts
		frozen = frozenDocument{doc: cloneNode(doc)}
	}
	if !first.EqualWithBlockIDs(firstBefore) {
		t.Fatalf("seed %d: the operations changed the first document to %s, which was %s", seed, describedTree(first), describedTree(firstBefore))
	}
}

func frozenMarkSplits(doc *Node) map[MarkRef]bool {
	splits := map[MarkRef]bool{}
	for _, mark := range frozenListMarks(doc) {
		splits[mark.MarkRef] = mark.Split
	}
	return splits
}

func requireSameRefusalOfAnEdit(t *testing.T, g *operationGen, at string, valid ValidDocument) {
	t.Helper()
	out := shallowCopy(valid.doc)
	index := g.IntN(len(out.Children))
	switch g.IntN(6) {
	case 0:
		out.Children[index] = &Node{Type: "list_item", Children: []*Node{paragraph("x")}}
	case 1:
		out.Children[index] = &Node{Type: "paragraph", Children: []*Node{paragraph("x")}}
	case 2:
		out.Children[index] = nil
	case 3:
		out.Children = nil
	case 4:
		out.Children = append(out.Children, &Node{Type: "text", Text: "x"})
	default:
		out.Children = slices.Delete(out.Children, index, index+1)
	}
	_, err := valid.Edited(out, "test")
	if _, want := ValidateDocument(out, "test"); !sameRefusal(err, want) {
		t.Fatalf("%s: Edited refuses %s with %v, want %v", at, describedShape(out), err, want)
	}
}

func describedShape(doc *Node) string {
	types := make([]string, len(doc.Children))
	for index, child := range doc.Children {
		if types[index] = "nil"; child != nil {
			types[index] = child.Type
		}
	}
	return strings.Join(types, ", ")
}

func requireSamePlaces(t *testing.T, g *operationGen, at string, valid ValidDocument, frozen frozenDocument) {
	t.Helper()
	same := func(what string, got, want any, gotErr, wantErr error) {
		t.Helper()
		if !sameRefusal(gotErr, wantErr) || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %s answers %+v, %v; want %+v, %v", at, what, got, gotErr, want, wantErr)
		}
	}
	finder, frozenFinder := valid.EditQuoteFinder(), frozen.EditQuoteFinder()
	for range 6 {
		quote := g.quoteIn(valid.doc)
		var occurrence *int
		if g.IntN(2) == 0 {
			occurrence = new(g.IntN(5) - 1)
		}
		what := fmt.Sprintf("the quote %q at %s", quote, describedOccurrence(occurrence))
		found, spelled, err := finder.FindSpelling(quote, occurrence, nil)
		wantFound, wantSpelled, wantErr := frozenFinder.FindSpelling(quote, occurrence, nil)
		same(what, []any{found, spelled}, []any{wantFound, wantSpelled}, err, wantErr)
		if wantErr == nil {
			same(what+" spans", finder.SpansBlocks(found), frozenFinder.SpansBlocks(found), nil, nil)
			index, matches, held := finder.OccurrenceOf(quote, found)
			wantIndex, wantMatches, wantHeld := frozenFinder.OccurrenceOf(quote, found)
			same(what+" counted", []any{index, matches, held}, []any{wantIndex, wantMatches, wantHeld}, nil, nil)
		}
		found, err = finder.FindWritten(quote, occurrence)
		wantFound, wantErr = frozenFinder.FindWritten(quote, occurrence)
		same(what+" as written", found, wantFound, withoutNearest(err), withoutNearest(wantErr))
		found, spelled, err = finder.FindListItem(quote, occurrence)
		wantFound, wantSpelled, wantErr = frozenFinder.FindListItem(quote, occurrence)
		same(what+" as a list item", []any{found, spelled}, []any{wantFound, wantSpelled}, withoutNearest(err), withoutNearest(wantErr))
		if wantErr == nil {
			index, matches, held := finder.ListItemOccurrenceOf(quote, found)
			wantIndex, wantMatches, wantHeld := frozenFinder.ListItemOccurrenceOf(quote, found)
			same(what+" counted as a list item", []any{index, matches, held}, []any{wantIndex, wantMatches, wantHeld}, nil, nil)
		}
		title := strings.TrimPrefix(quote, "# ")
		if headings := topHeadings(valid.doc); len(headings) > 0 && g.IntN(3) > 0 {
			title = headings[g.IntN(len(headings))]
		}
		heading, err := valid.FindHeading(title, occurrence)
		wantHeading, wantErr := frozen.FindHeading(title, occurrence)
		same(fmt.Sprintf("the heading %q at %s", title, describedOccurrence(occurrence)), heading, wantHeading, err, wantErr)
	}
	for range 6 {
		r, after := g.rangeIn(valid.doc), g.IntN(2) == 0
		what := func(name string) string { return fmt.Sprintf("%s(%v)", name, r) }
		first, last, err := valid.BlockIndexes(r)
		wantFirst, wantLast, wantErr := frozen.BlockIndexes(r)
		same(what("BlockIndexes"), []int{first, last}, []int{wantFirst, wantLast}, err, wantErr)
		boundary, err := valid.BlockBoundary(r, after)
		wantBoundary, wantErr := frozen.BlockBoundary(r, after)
		same(what("BlockBoundary"), describedBoundary(boundary), describedBoundary(wantBoundary), err, wantErr)
		boundary, err = valid.ListBoundary(r, after)
		wantBoundary, wantErr = frozen.ListBoundary(r, after)
		same(what("ListBoundary"), describedBoundary(boundary), describedBoundary(wantBoundary), err, wantErr)
		removed, err := valid.TextblockRemoval(r)
		wantRemoved, wantErr := frozen.TextblockRemoval(r)
		same(what("TextblockRemoval"), removed, wantRemoved, err, wantErr)
		wantID, err := frozenBlockIDForRange(frozen.doc, r)
		same(what("BlockIDForRange"), valid.BlockIDForRange(r), wantID, nil, err)
		block, held := valid.ContainingTextblock(r.From)
		wantBlock, wantHeld := frozenContainingTextblock(frozen.doc, r.From)
		same(what("ContainingTextblock"), []any{describedTextblock(block), held}, []any{describedTextblock(wantBlock), wantHeld}, nil, nil)
		marker, held := valid.MarkerAt(r.From)
		wantMarker, wantHeld := frozenMarkerAt(frozen.doc, r.From)
		same(what("MarkerAt"), []any{marker, held}, []any{wantMarker, wantHeld}, nil, nil)
		same(what("TaskItemAt"), valid.TaskItemAt(r.From), frozenTaskItemAt(frozen.doc, r.From), nil, nil)
		anchors, spans := valid.MarksCovering(r)
		wantAnchors, wantSpans := frozenMarksCovering(frozen.doc, r)
		same(what("MarksCovering"), []any{anchors, spans}, []any{wantAnchors, wantSpans}, nil, nil)
		same(what("WithoutWholeLinkWrittenAsItsText"), valid.WithoutWholeLinkWrittenAsItsText(spans, r),
			frozenWithoutWholeLinkWrittenAsItsText(frozen.doc, wantSpans, r), nil, nil)
	}
	for range 3 {
		id, index := g.idIn(valid.doc), g.IntN(4)
		what := func(name string) string { return fmt.Sprintf("%s(%q)", name, id) }
		r, err := valid.BlockRange(id)
		wantRange, wantErr := frozen.BlockRange(id)
		same(what("BlockRange"), r, wantRange, err, wantErr)
		ids, err := valid.BlockDescendantIDs(id)
		wantIDs, wantErr := frozen.BlockDescendantIDs(id)
		same(what("BlockDescendantIDs"), ids, wantIDs, err, wantErr)
		removed, err := valid.BlockRemoval(id, nil)
		wantRemoved, wantErr := frozen.BlockRemoval(id, nil)
		same(what("BlockRemoval"), removed, wantRemoved, err, wantErr)
		id = g.idOf(valid.doc, "table", id)
		marks, err := valid.TableRowMarks(id, index)
		wantMarks, wantErr := frozen.TableRowMarks(id, index)
		same(what("TableRowMarks"), marks, wantMarks, err, wantErr)
		marks, err = valid.TableColumnMarks(id, index)
		wantMarks, wantErr = frozen.TableColumnMarks(id, index)
		same(what("TableColumnMarks"), marks, wantMarks, err, wantErr)
	}
}

func withoutNearest(err error) error {
	var missing *ErrQuoteNotFound
	if errors.As(err, &missing) && missing.Matches == 0 {
		return ErrTargetNotFound
	}
	return err
}

func topHeadings(doc *Node) []string {
	var titles []string
	for _, block := range doc.Children {
		if block.Type == "heading" {
			titles = append(titles, TextContent(block))
		}
	}
	return titles
}

func describedOccurrence(occurrence *int) string {
	if occurrence == nil {
		return "no occurrence"
	}
	return fmt.Sprintf("occurrence %d", *occurrence)
}

func describedBoundary(boundary Boundary) string {
	return fmt.Sprintf("%d %d %v %s %s", boundary.Position, boundary.Index, boundary.path, describedTree(boundary.Holder), describedTree(boundary.Parent))
}

func describedTextblock(at TextblockAt) string {
	ancestors := make([]string, len(at.Ancestors))
	for index, ancestor := range at.Ancestors {
		ancestors[index] = describedTree(ancestor)
	}
	return fmt.Sprintf("%v %s in %s", at.Content, describedTree(at.Node), strings.Join(ancestors, " in "))
}
