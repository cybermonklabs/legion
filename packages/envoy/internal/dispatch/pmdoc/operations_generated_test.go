package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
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
	Walk(doc, func(node *Node) bool {
		if last := len(node.Children) - 1; (node.Type == "paragraph" || node.Type == "heading") && last >= 0 && node.Children[last].Type == "text" && g.IntN(6) == 0 {
			node.Children = append(node.Children, []*Node{
				{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png")}}},
				{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}},
			}[g.IntN(3)])
		}
		switch {
		case node.Type == "text":
			if id := g.one("", "", "", "m1", "m2"); id != "" {
				node.Marks = append(node.Marks, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}})
			}
		case node.Type == "doc" || isInlineNodeType(node.Type) || IsTypedBlock(node.Type):
		case g.IntN(20) == 0:
			node.Attrs = node.Attrs.withoutID()
		case g.IntN(12) == 0, node.Type == "table_row" && g.IntN(4) == 0:
			node.SetID("repeated")
		case g.IntN(12) == 0 && node.Type == "paragraph":
			node.Children = nil
		}
		return node.Type != "code_block"
	})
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
	if end := slices.Index(text[from:], '\n'); end > 4 && g.IntN(4) == 0 {
		from += end - 4
	}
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
	from := g.IntN(Size(doc)+7) - 3
	args := operationArgs{id: "absent", opening: from, over: Range{From: from, To: from + g.IntN(60)}, after: g.IntN(2) == 0, index: g.IntN(4) - 1, with: g.fragment()}
	texts, blocks, anywhere := 0, 0, g.IntN(6) == 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			if texts++; !anywhere && g.IntN(texts) == 0 {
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
	{"SetHeadingLevel", "heading", func(d ValidDocument, a operationArgs) []any { return all(d.SetHeadingLevel(a.opening, a.index+2)) }},
	{"SetTaskChecked", "list_item", func(d ValidDocument, a operationArgs) []any { return all(d.SetTaskChecked(a.opening, a.after)) }},
}

func placesOf(d ValidDocument, quote string, occurrence *int, a operationArgs) map[string][]any {
	finder := d.EditQuoteFinder()
	found, _, _ := finder.FindSpelling(quote, occurrence)
	item, _, _ := finder.FindListItem(quote, occurrence)
	_, spans := d.MarksCovering(a.over)
	return map[string][]any{
		"FindSpelling":                     all(finder.FindSpelling(quote, occurrence)),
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

func stepsRead(quote string, search func(quoteStep, matchFilter) ([]quoteMatch, bool), finder *QuoteFinder) map[string][]any {
	steps := map[string][]any{}
	for _, of := range quotesIn(quote) {
		for index, read := range quoteCascade {
			step, ok := read(of.text)
			if !ok {
				continue
			}
			name := fmt.Sprintf("step %d of a %s", index, of.kind)
			matches, across := search(step, of.kept)
			steps[name] = []any{across}
			for _, match := range matches {
				from, to := finder.unitsOf(match)
				steps[name] = append(steps[name], match.Range, from, to, finder.spelling(match))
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
			out.WriteString(described(value.Position, value.Index, value.path, value.Holder, value.Parent))
		case TextblockAt:
			out.WriteString(described(value.Content, value.Node))
			for _, ancestor := range value.Ancestors {
				out.WriteString(described(ancestor))
			}
		default:
			fmt.Fprintf(&out, "%+v\n", value)
		}
	}
	return out.String()
}

func withFreshIDsNumbered(answer string) string {
	fresh := map[string]string{}
	return freshBlockID.ReplaceAllStringFunc(answer, func(id string) string {
		if fresh[id] == "" {
			fresh[id] = fmt.Sprintf("fresh%d", len(fresh)+1)
		}
		return fresh[id]
	})
}

func TestEveryOperationAnswersAsOverADocumentOfItsOwn(t *testing.T) {
	t.Parallel()
	done, refused := map[string]int{}, map[string]int{}
	for seed := range uint64(160) {
		requireOperationsLikeOnesOfTheirOwn(t, seed, done, refused)
	}
	for _, operation := range generatedOperations {
		done, refused := done[operation.name], refused[operation.name]
		t.Logf("%s was done %d times and refused %d times", operation.name, done, refused)
		if min(done, refused) < 3 {
			t.Errorf("%s was done %d times and refused %d times, too few to compare", operation.name, done, refused)
		}
	}
}

func blocksSize(blocks []*Node) (size int) {
	for _, block := range blocks {
		size += nodeSize(block)
	}
	return size
}

func requireOperationsLikeOnesOfTheirOwn(t *testing.T, seed uint64, done, refused map[string]int) {
	t.Helper()
	g := &operationGen{Rand: rand.New(rand.NewPCG(20261230, seed))}
	first := g.document()
	firstBefore := cloneNode(first)
	valid := validOf(t, first).ForEdits()
	texts, priorTexts := NewBlockTexts(first), BlockText(first)
	splits := valid.MarkSplits()
	for step := range 10 {
		doc := valid.doc
		own := validOf(t, cloneNode(doc))
		same := func(what string, got, want []any) {
			t.Helper()
			if reflect.DeepEqual(got, want) {
				return
			}
			if got, want := described(got...), described(want...); got != want && withFreshIDsNumbered(got) != withFreshIDsNumbered(want) {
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
		finder, whole := valid.EditQuoteFinder(), newWholeSearch(own)
		for range 4 {
			quote, args := g.quote(doc), g.args(doc, g.one("", "table"))
			var occurrence *int
			if g.IntN(2) == 0 {
				occurrence = new(g.IntN(5) - 1)
			}
			want := placesOf(own, quote, occurrence, args)
			maps.Copy(want, placesWalked(own.doc, args))
			sameEach(fmt.Sprintf("of %q and %+v", quote, args), placesOf(valid, quote, occurrence, args), want)
			sameEach(fmt.Sprintf("%q", quote), stepsRead(quote, finder.stepMatches, finder), stepsRead(quote, whole.step, whole.finder))
			sameEach(fmt.Sprintf("of %q at %v", quote, occurrence), editAnswers(finder, quote, occurrence), whole.answers(quote, occurrence))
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
		same("Growth after "+what, all(valid.Growth(tree)), all(nodeSize(tree)-nodeSize(doc)))
		changed, kept := ChangedBlocks(doc.Children, tree.Children)
		from, to := blocksSize(tree.Children[:changed]), blocksSize(tree.Children[:kept])
		for range 4 {
			position := g.IntN(nodeSize(tree) + 1)
			want := all(ContainingTextblock(tree, position))
			if position < from || to < position {
				want = all(TextblockAt{}, false)
			}
			same(fmt.Sprintf("ChangedTextblock at %d after %s", position, what), all(valid.ChangedTextblock(tree, position)), want)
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
