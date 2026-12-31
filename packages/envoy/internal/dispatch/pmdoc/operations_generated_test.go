package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type operationGen struct {
	*rand.Rand
	named int
}

func (g *operationGen) mint() string {
	g.named++
	return fmt.Sprintf("b%d", g.named)
}

func (g *operationGen) one(from ...string) string { return from[g.IntN(len(from))] }

var generatedBlocks = []string{
	"# alpha beta", "### gamma", "alpha **beta** gamma `one`", "beta [one two](https://example.com/a) alpha\\\n*gamma* two",
	"https://example.com/b alpha ~~beta~~ é😀 up", "one", "---", "![alpha](https://example.com/i.png)", "```\nalpha\nbeta\n```",
	"- alpha\n- **beta** one\n  - alpha\n    - gamma", "- [ ] one two\n- [x] alpha\n\n  beta", "1. alpha\n2. two\n\n   > gamma",
	"- two\n\n  | alpha |\n  | --- |\n  | beta |", "| alpha | one |\n| --- | --- |\n| **beta** two | gamma |\n| one | alpha |",
	"| two |\n| --- |\n| gamma |", "> alpha\n>\n> - beta\n> - one", "> > gamma two", ":::callout{#c1 kind=\"note\" title=\"T\"}\nalpha one\n:::",
	":::callout{#c2 kind=\"note\" title=\"T\"}\nbeta\n\n- gamma\n- alpha\n:::",
}

func (g *operationGen) markdown(count int) string {
	blocks := slices.Clone(generatedBlocks)
	g.Shuffle(len(blocks), func(i, j int) { blocks[i], blocks[j] = blocks[j], blocks[i] })
	return strings.ReplaceAll(strings.Join(blocks[:count], "\n\n")+"\n", "{#c", "{#"+g.mint()+"c")
}

func (g *operationGen) document() *Node {
	doc, err := ParseWithBlockIDs(g.markdown(3+g.IntN(8)), g.mint)
	if err != nil {
		panic(err)
	}
	var blocks, texts []*Node
	Walk(doc, func(node *Node) bool {
		if node.Type == "text" {
			texts = append(texts, node)
		} else if node.Type != "doc" && !isInlineNodeType(node.Type) {
			blocks = append(blocks, node)
		}
		return node.Type != "code_block"
	})
	for range g.IntN(6) {
		block := blocks[g.IntN(len(blocks))]
		switch kind := g.IntN(6); {
		case kind == 0 && !IsTypedBlock(block.Type):
			block.Attrs = block.Attrs.withoutID()
		case kind == 1 && !IsTypedBlock(block.Type):
			block.SetID(blocks[g.IntN(len(blocks))].ID())
		case kind == 2 && block.Type == "paragraph":
			block.Children = nil
		case len(texts) > 0:
			id, first := fmt.Sprintf("m%d", g.IntN(4)), g.IntN(len(texts))
			for _, node := range texts[first:min(len(texts), first+1+g.IntN(3))] {
				if !nodeHasMarkID(node, "proofComment", id) {
					node.Marks = append(node.Marks, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}})
				}
			}
		}
	}
	return doc
}

func (g *operationGen) fragment() *Node {
	fragment, err := parseStampedAt(g.one("", "two\n", "gamma alpha\n", g.markdown(1), g.markdown(2)), fromStart, keepLeadingMark, NewWriteBudget(), g.mint)
	if err != nil {
		panic(err)
	}
	return fragment
}

func (g *operationGen) quote(doc *Node) string {
	text := []rune(buildFlattenedText(doc, false).value + " absent")
	from := g.IntN(len(text))
	quote := string(text[from : from+1+g.IntN(min(len(text)-from, 24))])
	return g.one(quote, quote, quote, quote, quote, quote, quote+" ", "\n"+quote, "**"+quote+"**", "`"+quote+"`", "["+quote+"](https://example.com/a)",
		strings.ReplaceAll(quote, " ", "  "), "# "+quote, "- "+strings.TrimSpace(quote), "1. "+strings.TrimSpace(quote), g.one("", " ", "#", "- ", "\x00", "\xff"+quote))
}

type operationArgs struct {
	id      string
	opening int
	over    Range
	after   bool
	index   int
	with    *Node
}

func (g *operationGen) args(doc *Node, on string) operationArgs {
	from := g.IntN(Size(doc)+3) - 1
	args := operationArgs{id: "absent", opening: from, over: Range{From: from, To: from + g.IntN(60)}, after: g.IntN(2) == 0, index: g.IntN(5) - 1, with: g.fragment()}
	texts, blocks := g.IntN(6)-4, 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			if texts++; g.IntN(max(1, texts)) == 0 {
				args.over = Range{From: pos + 1, To: end - 1}
			}
		}
		if on == "" || node.Type == on {
			if blocks++; g.IntN(blocks) == 0 {
				args.id, args.opening = node.ID(), pos+1
				if node.Type == "list_item" {
					args.opening++
				}
			}
		}
		return true
	})
	if g.IntN(3) > 0 {
		args.over.From += g.IntN(max(1, args.over.To-args.over.From+1))
		args.over.To = args.over.From + g.IntN(max(1, args.over.To-args.over.From+1))
	}
	return args
}

func all(answers ...any) []any { return answers }

var generatedOperations = []struct {
	name, on string
	run      func(d ValidDocument, a operationArgs) []any
}{
	{"SpliceCut", "", func(d ValidDocument, a operationArgs) []any {
		tree, cut, err := d.SpliceCut(a.over, a.with)
		held := func(row *Node) bool { return tree != nil && holdsNode(tree, row) }
		return all(tree, cut.start, held(cut.start), cut.end, held(cut.end), cut.header, held(cut.header), err)
	}},
	{"Splice", "", func(d ValidDocument, a operationArgs) []any {
		return all(d.Splice(Range{From: a.over.From, To: a.over.From}, a.with))
	}},
	{"InsertAt", "", func(d ValidDocument, a operationArgs) []any {
		boundary := d.BlockBoundary
		if ListContent(a.with) {
			boundary = d.ListBoundary
		}
		at, err := boundary(a.over, a.after)
		if err != nil {
			return all((*Node)(nil), err)
		}
		return all(d.InsertAt(at, a.with))
	}},
	{"InsertTableRows", "", func(d ValidDocument, a operationArgs) []any {
		return all(d.InsertTableRows(a.over, strings.Repeat("| x ", 1+a.index&1)+"|\n", a.after, nil, NewWriteBudget()))
	}},
	{"DeleteBlockKeeping", "", func(d ValidDocument, a operationArgs) []any {
		held := map[string]struct{}{}
		ids, _ := d.BlockDescendantIDs(a.id)
		for index, id := range ids {
			if index%4 != a.index {
				held[id] = struct{}{}
			}
		}
		return all(d.DeleteBlockKeeping(a.id, held))
	}},
	{"DeleteTableRow", "table", func(d ValidDocument, a operationArgs) []any { return all(d.DeleteTableRow(a.id, a.index)) }},
	{"DeleteTableColumn", "table", func(d ValidDocument, a operationArgs) []any { return all(d.DeleteTableColumn(a.id, a.index)) }},
	{"DeleteTextblock", "", func(d ValidDocument, a operationArgs) []any { return all(d.DeleteTextblock(a.over)) }},
	{"MoveBlock", "", func(d ValidDocument, a operationArgs) []any { return all(d.MoveBlock(a.id, a.over, a.after, nil)) }},
	{"MoveBlock", "list_item", func(d ValidDocument, a operationArgs) []any { return all(d.MoveBlock(a.id, a.over, a.after, nil)) }},
	{"InsertInto", "callout", func(d ValidDocument, a operationArgs) []any {
		return all(d.InsertInto(a.id, func(string) (*Node, error) { return a.with, nil }))
	}},
	{"SetHeadingLevel", "heading", func(d ValidDocument, a operationArgs) []any { return all(d.SetHeadingLevel(a.opening, a.index)) }},
	{"SetTaskChecked", "list_item", func(d ValidDocument, a operationArgs) []any { return all(d.SetTaskChecked(a.opening, a.after)) }},
}

func placesOf(d ValidDocument, quote string, occurrence *int, a operationArgs) map[string][]any {
	finder := d.EditQuoteFinder()
	found, _, _ := finder.FindSpelling(quote, occurrence, nil)
	item, _, _ := finder.FindListItem(quote, occurrence)
	_, spans := d.MarksCovering(a.over)
	return map[string][]any{
		"FindSpelling":                     all(finder.FindSpelling(quote, occurrence, nil)),
		"OccurrenceOf":                     all(finder.OccurrenceOf(quote, found)),
		"FindWritten":                      all(finder.FindWritten(quote, occurrence)),
		"FindListItem":                     all(finder.FindListItem(quote, occurrence)),
		"ListItemOccurrenceOf":             all(finder.ListItemOccurrenceOf(quote, item)),
		"FindHeading":                      all(d.FindHeading(strings.TrimPrefix(quote, "# "), occurrence)),
		"BlockIndexes":                     all(d.BlockIndexes(a.over)),
		"BlockBoundary":                    all(d.BlockBoundary(a.over, a.after)),
		"ListBoundary":                     all(d.ListBoundary(a.over, a.after)),
		"TextblockRemoval":                 all(d.TextblockRemoval(a.over)),
		"BlockIDForRange":                  all(d.BlockIDForRange(a.over), nil),
		"ContainingTextblock":              all(d.ContainingTextblock(a.over.From)),
		"MarkerAt":                         all(d.MarkerAt(a.over.From)),
		"TaskItemAt":                       all(d.TaskItemAt(a.over.From)),
		"MarksCovering":                    all(d.MarksCovering(a.over)),
		"WithoutWholeLinkWrittenAsItsText": all(d.WithoutWholeLinkWrittenAsItsText(spans, a.over)),
		"findBlock":                        all(d.findBlock(a.id)),
		"BlockDescendantIDs":               all(d.BlockDescendantIDs(a.id)),
		"BlockRemoval":                     all(d.BlockRemoval(a.id, nil)),
		"TableRowMarks":                    all(d.TableRowMarks(a.id, a.index)),
		"TableColumnMarks":                 all(d.TableColumnMarks(a.id, a.index)),
	}
}

func placesWalked(doc *Node, a operationArgs) map[string][]any {
	_, spans := MarksCovering(doc, a.over)
	return map[string][]any{
		"BlockIDForRange":                  all(BlockIDForRange(doc, a.over)),
		"ContainingTextblock":              all(ContainingTextblock(doc, a.over.From)),
		"MarksCovering":                    all(MarksCovering(doc, a.over)),
		"WithoutWholeLinkWrittenAsItsText": all(WithoutWholeLinkWrittenAsItsText(doc, spans, a.over)),
		"findBlock":                        all(findBlock(doc, a.id)),
	}
}

func stepsRead(finder *QuoteFinder, quote string, inOneTextblock func(Range) bool) map[string][]any {
	item := ParseListItemQuote(quote)
	steps := map[string][]any{}
	for _, of := range []struct {
		kind, quote string
		kept        matchFilter
	}{
		{"quote", quote, nil},
		{"heading", strings.TrimPrefix(quote, "# "), wholeHeadings},
		{"item", item.Text, func(doc *Node, _ flattenedText, matches []quoteMatch) []quoteMatch {
			return listItemMatches(doc, matches, item)
		}},
	} {
		for index, read := range quoteCascade {
			step, ok := read(of.quote)
			if !ok {
				continue
			}
			name := fmt.Sprintf("step %d of a %s", index, of.kind)
			steps[name] = nil
			for _, match := range finder.stepMatches(step, of.kept) {
				steps[name] = append(steps[name], match.Range, match.textFrom, match.textTo, finder.spelling(match), inOneTextblock(match.Range))
			}
		}
	}
	return steps
}

var freshBlockID = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func described(values ...any) string {
	var out strings.Builder
	for _, value := range values {
		switch value := value.(type) {
		case error:
			fmt.Fprintf(&out, "%T: %v\n", value, value)
		case *Node:
			if value == nil {
				out.WriteString("no node\n")
				continue
			}
			Walk(value, func(node *Node) bool {
				fmt.Fprintf(&out, "%s %+v %q %+v holds %d\n", node.Type, node.Attrs, node.Text, node.Marks, len(node.Children))
				return true
			})
		case Boundary:
			fmt.Fprintf(&out, "%d %d %v %s%s", value.Position, value.Index, value.path, described(value.Holder), described(value.Parent))
		case TextblockAt:
			fmt.Fprintf(&out, "%v %s", value.Content, described(value.Node))
			for _, ancestor := range value.Ancestors {
				fmt.Fprintln(&out, ancestor.Type, ancestor.ID())
			}
		default:
			fmt.Fprintf(&out, "%+v\n", value)
		}
	}
	fresh := map[string]string{}
	return freshBlockID.ReplaceAllStringFunc(out.String(), func(id string) string {
		if fresh[id] == "" {
			fresh[id] = fmt.Sprintf("fresh%d", len(fresh)+1)
		}
		return fresh[id]
	})
}

func TestEveryOperationAnswersAsOverADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	done, refused := map[string]int{}, map[string]int{}
	for seed := range uint64(300) {
		requireOperationsLikeOnesOfTheirOwn(t, seed, done, refused)
	}
	for _, operation := range generatedOperations {
		done, refused := done[operation.name], refused[operation.name]
		t.Logf("%s was done %d times and refused %d times", operation.name, done, refused)
		if min(done, refused) < 10 {
			t.Errorf("%s was done %d times and refused %d times, too few to compare", operation.name, done, refused)
		}
	}
}

func requireOperationsLikeOnesOfTheirOwn(t *testing.T, seed uint64, done, refused map[string]int) {
	t.Helper()
	g := &operationGen{Rand: rand.New(rand.NewPCG(20261230, seed))}
	first := g.document()
	firstBefore := cloneNode(first)
	valid := validOf(t, first).ForEdits()
	texts, priorTexts := NewBlockTexts(first), BlockText(first)
	var splits MarkSplits
	for step := range 10 {
		doc := valid.doc
		own := validOf(t, cloneNode(doc))
		same := func(what string, got, want []any) {
			t.Helper()
			if got, want := described(got...), described(want...); got != want {
				t.Fatalf("seed %d step %d: %s answers\n%s\nwant\n%s\nover %s", seed, step, what, got, want, described(own.doc))
			}
		}
		sameEach := func(what string, got, want map[string][]any) {
			t.Helper()
			for name := range want {
				same(name+" "+what, got[name], want[name])
			}
		}
		wantSplits := map[MarkRef]bool{}
		for _, mark := range ListMarks(own.doc) {
			wantSplits[mark.MarkRef] = mark.Split
		}
		same("MarkSplits", all(splits.Of(doc)), all(wantSplits))
		finder, whole := valid.EditQuoteFinder(), own.QuoteFinder()
		for range 6 {
			quote, args := g.quote(doc), g.args(doc, g.one("", "table"))
			var occurrence *int
			if g.IntN(2) == 0 {
				occurrence = new(g.IntN(5) - 1)
			}
			want := placesOf(own, quote, occurrence, args)
			maps.Copy(want, placesWalked(own.doc, args))
			sameEach(fmt.Sprintf("of %q and %+v", quote, args), placesOf(valid, quote, occurrence, args), want)
			sameEach(fmt.Sprintf("%q", quote), stepsRead(finder, quote, finder.parts.inOneTextblock), stepsRead(whole, quote, func(r Range) bool {
				at, held := ContainingTextblock(own.doc, r.From)
				return held && r.To <= at.Content.To
			}))
		}
		index, inside := g.IntN(len(doc.Children)), []*Node{paragraph("x")}
		for _, added := range []*Node{nil, {Type: "text", Text: "x"}, {Type: "list_item", Children: inside}, {Type: "paragraph", Children: inside}} {
			bad := &Node{Type: "doc", Children: slices.Concat(doc.Children[:index], []*Node{added}, doc.Children[index:])}
			_, err := valid.Edited(bad, "test")
			_, want := ValidateDocument(bad, "test")
			same(fmt.Sprintf("Edited with %+v", added), all(err), all(want))
		}

		operation := generatedOperations[max(0, g.IntN(len(generatedOperations)+3)-3)]
		args := g.args(doc, operation.on)
		ownArgs := args
		ownArgs.with = cloneNode(args.with)
		what := fmt.Sprintf("%s of %+v with %s", operation.name, args, described(args.with))
		got := operation.run(valid, args)
		same("the document given to "+what, all(doc), all(own.doc))
		same(what, got, operation.run(own, ownArgs))
		tree := got[0].(*Node)
		if tree == nil {
			refused[operation.name]++
			continue
		}
		done[operation.name]++
		next, err := valid.Edited(tree, "test")
		_, wantErr := ValidateDocument(tree, "test")
		if same("Edited after "+what, all(err), all(wantErr)); err != nil {
			t.Fatalf("seed %d step %d: %s made a document that is not valid: %v", seed, step, what, err)
		}
		gained, added := texts.Next(tree)
		wantGained, wantTexts := BlocksGainingText(priorTexts, tree)
		wantAdded := slices.DeleteFunc(slices.Sorted(maps.Keys(wantTexts)), func(id string) bool {
			_, held := priorTexts[id]
			return held
		})
		same("BlockTexts after "+what, all(gained, slices.Sorted(slices.Values(added))), all(wantGained, wantAdded))
		valid, priorTexts = next, wantTexts
	}
	if !first.EqualWithBlockIDs(firstBefore) {
		t.Fatalf("seed %d: the operations changed the first document to %s, which was %s", seed, described(first), described(firstBefore))
	}
}
