package pmdoc

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/encoding"
)

// theWholeSearchAgrees answers, where the search reading every reading decides the upload within
// the budget, the first pair got does not give as it does, or "" where they all agree: the
// search's pools and bounds leave out only readings that change none of its answers.
func theWholeSearchAgrees(live, next *Node, written map[string]string, got *alignedUpload) string {
	whole := alignWholeForTest(live, next, written, alignBudget, true)
	if whole.fellBack || whole.degraded > 0 || got.fellBack || got.degraded > 0 {
		return ""
	}
	describe := func(pair alignedPair, known bool) string {
		if !known {
			return "no pair"
		}
		return fmt.Sprintf("%s %q, stands in %t, carries %t", pair.next.Type, TextContent(pair.next), pair.standsIn, pair.carry != nil)
	}
	for _, held := range slices.Collect(maps.Keys(whole.pairs)) {
		want := whole.pairs[held]
		have, known := got.pairs[held]
		if !known || have.next != want.next || have.standsIn != want.standsIn || have.carry != want.carry {
			return fmt.Sprintf("live %s %q pairs as %s, the whole search as %s", held.Type, TextContent(held), describe(have, known), describe(want, true))
		}
	}
	for held := range got.pairs {
		if _, known := whole.pairs[held]; !known {
			return fmt.Sprintf("live %s %q pairs where the whole search pairs it with nothing", held.Type, TextContent(held))
		}
	}
	return ""
}

// alignGenSeeds is how many documents the generated test draws, each uploaded twice - once as it
// renders and once after one or two edits - and each upload checked at three budgets.
const alignGenSeeds = 1_500

// alignedUpload is alignUpload's alignment with what its aligner and readings did, which the
// tests read: each node's content class, the work the readings were charged, whether a part of
// them fell back, the free live blocks of such parts, which pair with nothing, how many parts the
// moves path decided within caps and the most contents it capped in one, and how many parts it
// left degraded.
type alignedUpload struct {
	pairs                         map[*Node]alignedPair
	classes                       map[*Node]int
	charged                       int
	fellBack                      bool
	undecided                     map[*Node]bool
	capped, capContents, degraded int
}

// alignForTest aligns as alignUpload does and answers what the tests read of it.
func alignForTest(live, next *Node, written map[string]string, budget int) *alignedUpload {
	return alignWholeForTest(live, next, written, budget, false)
}

// alignWholeForTest is alignForTest, and with exhaustive the search reads every reading its pools
// and bounds leave out.
func alignWholeForTest(live, next *Node, written map[string]string, budget int, exhaustive bool) *alignedUpload {
	a := newAligner(live, next, written, budget)
	a.exhaustive = exhaustive
	r := a.align(live, next)
	got := &alignedUpload{pairs: a.pairs, classes: a.classes, charged: a.charged, fellBack: a.fellBack, undecided: map[*Node]bool{},
		capped: r.capped, capContents: r.capContents, degraded: r.degraded}
	for i, past := range r.undecided {
		if past {
			got.undecided[r.live.blocks[i]] = true
		}
	}
	return got
}

// The upload's alignment (alignUpload) on drawn documents: each live document is drawn as
// markdown, written as a room holds it (writeLiveDocument) with the marks and attributes no
// markdown writes, rendered, edited, and uploaded over itself. The code's classes must be the
// reference's (alignRef), and the parse that carries ids over its pairs and answers their
// stand-ins (ParseWritten) must hold the alignment's invariants and, where the oracle reads the
// two texts, the readings (oracleStands, oracleIDs).
func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDraws(t, alignGenCapped{places: 3, rows: 2})
}

// alignGenCapped is how large the capped draws are: at most places count tables and count lists,
// each of at most rows rows or items.
type alignGenCapped struct {
	places, rows int
}

// alignGenDraws draws alignGenSeeds documents, every fourth a capped one of capped's size, and
// checks each upload of them (alignGenCheck).
func alignGenDraws(t *testing.T, capped alignGenCapped) {
	failed := 0
	// tally counts what the drawn uploads exercised, so a log shows each rule and edit was reached.
	tally := map[string]int{}
	for seed := range uint64(alignGenSeeds) {
		passed := t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439)), budget: 4 + int(seed%37), capped: capped}
			cappedDraw := seed%4 == 3
			drawn := g.document()
			if cappedDraw {
				drawn = g.cappedDocument()
			}
			tree, err := Parse(drawn)
			if err != nil {
				t.Fatalf("seed %d: parse the drawn document: %v\n%s", seed, err, drawn)
			}
			g.decorate(tree)
			g.objects(tree)
			_, _, live := writeLiveDocument(t, tree)
			for _, spot := range alignGenSpots(live) {
				tally["drawn "+spot.block().Type]++
			}
			alignRefWalk(live, func(node *Node) {
				if _, drawn := node.Attrs.carried[alignGenObjectAttr]; drawn {
					tally[fmt.Sprintf("drawn %T values of an attribute no markdown writes", node.Attrs.carried[alignGenObjectAttr])]++
				}
				for _, mark := range node.Marks {
					if _, drawn := mark.Attrs.carried[alignGenObjectAttr]; drawn {
						tally["marks drawn holding an attribute no markdown writes"]++
					}
				}
			})
			rendered, err := Render(live)
			if err != nil {
				t.Fatalf("seed %d: render the live document: %v", seed, err)
			}
			check := alignGenCheck{t: t, seed: seed, live: live, liveMarkdown: rendered, tally: tally}
			check.upload(rendered, nil, live, alignGenOrigins(live, live))
			edited := cloneNode(live)
			origins := alignGenOrigins(live, edited)
			var edits []alignGenEdit
			if cappedDraw {
				edits = g.cappedEdit(edited)
			} else {
				edits = g.edit(edited)
			}
			for _, edit := range edits {
				tally["edit: "+edit.kind]++
			}
			rendered, err = Render(edited)
			if err != nil {
				t.Fatalf("seed %d: render the edited document (%v): %v", seed, edits, err)
			}
			check.upload(alignGenUnnamed.ReplaceAllString(rendered, ""), edits, edited, origins)
		})
		if !passed {
			if failed++; failed == 5 {
				t.Fatalf("stopped after %d failing seeds", failed)
			}
		}
	}
	t.Logf("drawn uploads exercised %v", tally)
	// Every fourth draw is a capped shape (cappedDocument), so the caps are read often enough to be
	// judged; the moves path reads them at the code's budget alone, since below it the parts
	// that need them pass their share.
	for reached, floor := range map[string]int{
		"uploads the moves path decided within caps at the code's budget":                          20,
		"uploads the moves path decided within caps of more than one content at the code's budget": 5,
	} {
		if tally[reached] < floor {
			t.Errorf("%d drawn uploads reached what the tally names %q, want at least %d", tally[reached], reached, floor)
		}
	}
}

// Two blocks share a content class (referenceKeysEqual) exactly where unchangedNode holds them
// equal, but for one case: a live typed block whose id the upload names on another block has that
// id in its class, where unchangedNode lets an uploaded block naming no id equal it. The marks no
// markdown writes and a typed block's server state are in neither. The code's classes are the
// reference's over every two blocks of both trees, the attributes no markdown writes - objects,
// lists, numbers of two types, a nil value - read as the comparison reads them.
func TestTheReferenceClassesAgreeWithUnchangedNode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live string
		// upload edits the live document's rendering into the upload.
		upload func(rendered string) string
		// exception says whether the row holds the one case where the two differ.
		exception bool
		// objects is the value of alignGenObjectAttr each top-level block of the live document
		// holds, in order, alignGenNoObject for none, and classes one name for each class those
		// blocks fall in.
		objects []any
		classes []string
	}{
		{
			name:   "a document with marks no markdown writes, uploaded again",
			live:   "Plain words stand here.\n\n- item one here\n- item two here\n\n:::plan_task{#t1}\nStatus: open.\n\nDo the thing now.\n:::\n",
			upload: func(rendered string) string { return rendered },
		},
		{
			name: "an answered ask uploaded with its server state reset",
			live: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option now?\n\n- Opt A: first\n- Opt B: second\n:::\n",
			upload: func(string) string {
				return ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option now?\n\n- Opt A: first\n- Opt B: second\n:::\n"
			},
		},
		{
			name: "a callout whose id the upload names on another callout",
			live: ":::callout{#k}\nBody words.\n:::\n\n:::callout{#m}\nOther words.\n:::\n",
			upload: func(string) string {
				return ":::callout{}\nBody words.\n:::\n\n:::callout{#k}\nOther words.\n:::\n"
			},
			exception: true,
		},
		{
			name:   "paragraphs of one text holding object- and list-valued attributes, equal and not",
			live:   strings.Repeat("Same.\n\n", 16),
			upload: func(rendered string) string { return rendered },
			objects: []any{
				map[string]any{"n": float64(1)}, map[string]any{"n": float64(1)},
				map[string]any{"n": int64(1)},
				map[string]any{"n": float64(1), "o": nil},
				map[string]any{"n": math.Copysign(0, -1)}, map[string]any{"n": float64(0)},
				[]any{"a", float64(1)}, []any{"a", int64(1)},
				float64(2), int64(2),
				math.NaN(), math.NaN(),
				nil, alignGenNoObject{},
				[]any{map[string]any{"k": "v"}, []any{}}, []any{map[string]any{"k": "v"}, []any{}},
			},
			classes: []string{"one", "one", "an int64 inside", "a nil inside", "zero", "zero", "a list", "a list", "two", "two", "NaN", "NaN", "none", "none", "nested", "nested"},
		},
		{
			name:   "paragraphs of one text holding the integers and bytes a read from Yjs makes, equal and not",
			live:   strings.Repeat("Same.\n\n", 12),
			upload: func(rendered string) string { return rendered },
			objects: []any{
				map[string]any{"n": int64(1)}, map[string]any{"n": int64(1)},
				map[string]any{"n": int64(2)},
				map[string]any{"n": encoding.BigInt(1)}, map[string]any{"n": encoding.BigInt(1)},
				map[string]any{"n": []byte{1}}, map[string]any{"n": []byte{1}},
				map[string]any{"n": []byte{2}},
				[]byte{1}, []byte{1},
				encoding.BigInt(2), encoding.BigInt(2),
			},
			classes: []string{"int64 one", "int64 one", "int64 two", "bigint one", "bigint one", "bytes one", "bytes one", "bytes two",
				"bytes", "bytes", "bigint", "bigint"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse(row.live)
			if err != nil {
				t.Fatal(err)
			}
			(&alignGen{rng: rand.New(rand.NewPCG(1, 2))}).decorate(tree)
			for index, value := range row.objects {
				tree.Children[index].Attrs.carried = nil
				if _, none := value.(alignGenNoObject); !none {
					tree.Children[index].Attrs.carried = carriedAttrs{alignGenObjectAttr: value}
				}
			}
			_, _, live := writeLiveDocument(t, tree)
			rendered, err := Render(live)
			if err != nil {
				t.Fatal(err)
			}
			next, err := parseUnstamped(row.upload(rendered), NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			compared, written := StripAnchorMarks(live), writtenBlockIDs(next)
			ref := newAlignRef(compared, next, written)
			exceptions := 0
			for _, held := range ref.liveBlocks {
				for _, uploaded := range ref.nextBlocks {
					same, unchanged := referenceKeysEqual(compared, next, written, held, uploaded), unchangedNode(uploaded, held)
					switch {
					case same == unchanged:
					case unchanged && alignGenOnlyLiveIDTerms(ref, held, uploaded):
						exceptions++
					default:
						t.Errorf("live %s %s and uploaded %s %s: one class %t, unchangedNode %t", ref.path[held], held.Type, ref.path[uploaded], uploaded.Type, same, unchanged)
					}
				}
			}
			if row.exception != (exceptions > 0) {
				t.Errorf("the row holds %d blocks of the one case where a class and unchangedNode differ, want some: %t", exceptions, row.exception)
			}
			got := alignForTest(compared, next, written, alignBudget)
			blocks := slices.Concat(ref.liveBlocks, ref.nextBlocks)
			side := func(index int) string {
				if index < len(ref.liveBlocks) {
					return "live " + ref.path[blocks[index]]
				}
				return "uploaded " + ref.path[blocks[index]]
			}
			for i, a := range blocks {
				for j := i + 1; j < len(blocks); j++ {
					if code, want := got.classes[a] == got.classes[blocks[j]], ref.sameClass(a, blocks[j]); code != want {
						t.Errorf("%s and %s: the code's classes say one class %t, the reference's %t", side(i), side(j), code, want)
					}
				}
			}
			for i := range row.classes {
				for j := i + 1; j < len(row.classes); j++ {
					a, b := ref.liveBlocks[i], ref.liveBlocks[j]
					want := row.classes[i] == row.classes[j]
					if ref.sameClass(a, b) != want || (got.classes[a] == got.classes[b]) != want {
						t.Errorf("live blocks %d (%s) and %d (%s): the reference says one class %t, the code %t, want %t",
							i, row.classes[i], j, row.classes[j], ref.sameClass(a, b), got.classes[a] == got.classes[b], want)
					}
				}
			}
		})
	}
}

// alignGenNoObject stands for no value of alignGenObjectAttr in a row's objects.
type alignGenNoObject struct{}

// alignGen draws one live document and its edits.
type alignGen struct {
	rng    *rand.Rand
	serial int
	// budget is how many more blocks the document may hold.
	budget int
	// capped is the size of the capped draws (cappedDocument).
	capped alignGenCapped
}

func (g *alignGen) unique() int {
	g.serial++
	return g.serial
}

// document draws a live document's markdown: top-level paragraphs, headings, bullet and ordered
// lists, code blocks, tables, rules, callouts, plan_tasks, asks and blockquotes, some of one
// repeated content and some unique, nested up to three containers deep, of at most 40 blocks. A
// blockquote or a bullet item may hold two paragraphs, so two containers that name no id can
// share one child and differ in another. A rule never opens it, where two of them would read as
// front matter.
func (g *alignGen) document() string {
	g.budget = min(g.budget, 40)
	var blocks []string
	for g.budget > 0 {
		if block := g.block(0); block != "---" || len(blocks) > 0 {
			blocks = append(blocks, block)
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func (g *alignGen) block(depth int) string {
	switch roll := g.rng.IntN(26); {
	case roll < 7:
		return g.paragraph()
	case roll < 10:
		g.budget--
		if g.rng.IntN(3) == 0 {
			return "## Notes"
		}
		return fmt.Sprintf("%s Section %d", strings.Repeat("#", 2+g.rng.IntN(2)), g.unique())
	case roll < 12:
		return g.list(depth, false)
	case roll < 13:
		return g.list(depth, true)
	case roll < 15:
		return g.code()
	case roll < 16:
		g.budget--
		return "---"
	case roll < 17 && depth == 0:
		return g.table()
	case roll < 19:
		return g.callout(depth)
	case roll < 21:
		return g.planTask()
	case roll < 22:
		return g.ask()
	default:
		if g.rng.IntN(2) == 0 {
			g.budget -= 3
			return "> " + g.line() + "\n>\n> " + g.line()
		}
		g.budget -= 2
		return "> " + g.line()
	}
}

// line is one paragraph's text: a repeated one, or a unique one, some with a link whose title the
// markdown writes.
func (g *alignGen) line() string {
	switch roll := g.rng.IntN(10); {
	case roll < 2:
		return "TBD."
	case roll < 3:
		return "Status: open."
	case roll < 4:
		return "Same words here."
	case roll < 6:
		n := g.unique()
		return fmt.Sprintf("See [note %d](https://notes.example/%d \"Note %d\") before the change.", n, n, n)
	default:
		return fmt.Sprintf("Unique words %d stand here.", g.unique())
	}
}

func (g *alignGen) paragraph() string {
	g.budget--
	return g.line()
}

// list draws a bullet or an ordered list of two to four items, where a bullet item may hold a
// second paragraph, or a list of its own while the depth allows; a third of the bullet lists are
// the one repeated list.
func (g *alignGen) list(depth int, ordered bool) string {
	if !ordered && g.rng.IntN(3) == 0 {
		g.budget -= 5
		return "- TBD\n- Same words here."
	}
	if !ordered && g.rng.IntN(4) == 0 {
		// A count list: items holding two paragraphs of counts (alignGenCounts).
		g.budget--
		var items []string
		for range 2 + g.rng.IntN(2) {
			g.budget -= 3
			items = append(items, "- "+alignGenCounts[g.rng.IntN(len(alignGenCounts))]+"\n\n  "+alignGenCounts[g.rng.IntN(len(alignGenCounts))])
		}
		return strings.Join(items, "\n")
	}
	g.budget--
	var lines []string
	for item := range 2 + g.rng.IntN(3) {
		g.budget -= 2
		if ordered {
			lines = append(lines, fmt.Sprintf("%d. %s", item+1, g.line()))
			continue
		}
		line := g.line()
		lines = append(lines, "- "+line)
		switch roll := g.rng.IntN(5); {
		case roll == 0 && depth < 2:
			g.budget -= 5
			// A sub-list item of the item's own words puts one content at two depths of one item.
			sub, serial := "TBD", g.unique()
			if serial%2 == 0 {
				sub = line
			}
			lines = append(lines, fmt.Sprintf("  - Sub item %d\n  - %s", serial, sub))
		case roll == 1:
			g.budget--
			lines = append(lines, "\n  "+g.line())
		}
	}
	return strings.Join(lines, "\n")
}

// alignGenLanguages are the languages code blocks are drawn in: blocks of one text in two of them
// differ in that attribute alone.
var alignGenLanguages = []string{"go", "py", "sh", "ts", "rb"}

// code draws a code block with a language, most of one repeated text.
func (g *alignGen) code() string {
	g.budget--
	body := "same()"
	if g.rng.IntN(3) == 0 {
		body = fmt.Sprintf("call(%d)", g.unique())
	}
	return "```" + alignGenLanguages[g.rng.IntN(len(alignGenLanguages))] + "\n" + body + "\n```"
}

// alignGenCounts is the small alphabet of a count table's cells and of a count list's paragraphs,
// whose values repeat across rows, tables and items, as the counts of a status table do.
var alignGenCounts = []string{"0", "1", "2"}

// table draws a table of two columns and one or two rows, some of them the one repeated row, or a
// count table (countTable).
func (g *alignGen) table() string {
	if g.rng.IntN(2) == 0 {
		return g.countTable(3)
	}
	rows := []string{"| Name | Value |", "| --- | --- |"}
	g.budget -= 6
	for range 1 + g.rng.IntN(2) {
		g.budget -= 5
		if g.rng.IntN(2) == 0 {
			rows = append(rows, "| TBD | TBD |")
			continue
		}
		n := g.unique()
		rows = append(rows, fmt.Sprintf("| row %d | value %d |", n, n))
	}
	return strings.Join(rows, "\n")
}

// countTable draws a table of two or three columns, named A, B and C, and one to rows rows of
// counts (alignGenCounts).
func (g *alignGen) countTable(rows int) string {
	columns := 2 + g.rng.IntN(2)
	header := []string{"A", "B", "C"}[:columns]
	lines := []string{"| " + strings.Join(header, " | ") + " |", "|" + strings.Repeat(" --- |", columns)}
	g.budget -= 2 * (columns + 1)
	for range 1 + g.rng.IntN(rows) {
		g.budget -= 2*columns + 1
		cells := make([]string, columns)
		for at := range cells {
			cells[at] = alignGenCounts[g.rng.IntN(len(alignGenCounts))]
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
	}
	return strings.Join(lines, "\n")
}

// countList draws a bullet list of one to items items, each a count (alignGenCounts) and a unique
// paragraph.
func (g *alignGen) countList(items int) string {
	var drawn []string
	for range 1 + g.rng.IntN(items) {
		g.budget -= 3
		drawn = append(drawn, fmt.Sprintf("- %s\n\n  Unique words %d stand here.", alignGenCounts[g.rng.IntN(len(alignGenCounts))], g.unique()))
	}
	return strings.Join(drawn, "\n")
}

// cappedDocument draws a document whose counts lie in two to the capped size's count tables and
// count lists between two unique paragraphs, so an upload that edits several counts and adds a
// copy of one elsewhere (cappedEdit) can edit, place by place, more copies of a count than its
// surplus.
func (g *alignGen) cappedDocument() string {
	blocks := []string{fmt.Sprintf("Unique words %d stand here.", g.unique())}
	for range 2 + g.rng.IntN(g.capped.places-1) {
		if g.rng.IntN(2) == 0 {
			blocks = append(blocks, g.countTable(g.capped.rows))
		} else {
			blocks = append(blocks, g.countList(g.capped.rows))
		}
	}
	blocks = append(blocks, fmt.Sprintf("Unique words %d stand here.", g.unique()))
	return strings.Join(blocks, "\n\n") + "\n"
}

// cappedEdit edits two to five counts of a capped document and pastes one or two copies of a
// count paragraph among the top-level blocks.
func (g *alignGen) cappedEdit(tree *Node) []alignGenEdit {
	var made []alignGenEdit
	for range 2 + g.rng.IntN(4) {
		for range 20 {
			if what, done := g.editCount(tree); done {
				made = append(made, alignGenEdit{kind: "editCount", what: what})
				break
			}
		}
	}
	for range 1 + g.rng.IntN(2) {
		var counts []*Node
		for _, spot := range alignGenSpots(tree) {
			if block := spot.block(); block.Type == "paragraph" && slices.Contains(alignGenCounts, alignGenText(block)) {
				counts = append(counts, block)
			}
		}
		if len(counts) == 0 {
			break
		}
		block := g.copied(counts[g.rng.IntN(len(counts))])
		if at, ok := g.insertSomewhere(tree, block); ok {
			made = append(made, alignGenEdit{kind: "copyCountToTop", what: fmt.Sprintf("a copy of the count %q at %d", alignGenText(block), at)})
		}
	}
	return made
}

// callout draws a callout, named or not (the parse mints an id for one that is not), holding one
// to three paragraphs, lists and code blocks.
func (g *alignGen) callout(depth int) string {
	g.budget--
	open := ":::callout{}"
	if g.rng.IntN(2) == 0 {
		open = fmt.Sprintf(":::callout{#c%d}", g.unique())
	}
	var body []string
	for range 1 + g.rng.IntN(3) {
		switch roll := g.rng.IntN(6); {
		case roll < 2 && depth < 2:
			body = append(body, g.list(depth+1, false))
		case roll < 3:
			body = append(body, g.code())
		default:
			body = append(body, g.paragraph())
		}
	}
	return open + "\n" + strings.Join(body, "\n\n") + "\n:::"
}

// planTask draws a named plan_task whose lines repeat those of the others.
func (g *alignGen) planTask() string {
	n := g.unique()
	lines := []string{"Status: open.", fmt.Sprintf("Do thing %d.", n)}
	if g.rng.IntN(2) == 0 {
		lines = append(lines, "Verify: run the tests.")
	}
	g.budget -= 1 + len(lines)
	return fmt.Sprintf(":::plan_task{#t%d}\n%s\n:::", n, strings.Join(lines, "\n\n"))
}

// ask draws an ask, whose answer decorate sets as the server does.
func (g *alignGen) ask() string {
	n := g.unique()
	g.budget -= 7
	return fmt.Sprintf(":::ask{#a%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option %d?\n\n- Opt A: first\n- Opt B: second\n:::", n, n)
}

// decorate gives the parsed tree what a room holds and no markdown writes: authorship over part
// of a word, a comment mark that splits a text run, and an ask's answer in its server state.
func (g *alignGen) decorate(tree *Node) {
	var texts []*Node
	alignRefWalk(tree, func(node *Node) {
		if node.Type == "paragraph" || node.Type == "heading" {
			texts = append(texts, node)
		}
		if node.Type == "ask" {
			node.Attrs.Block = maps.Clone(node.Attrs.Block)
			node.Attrs.Block["state"] = "answered"
			node.Attrs.Block["answer"] = "Opt A"
		}
	})
	authored := Mark{Type: "proofAuthored", Attrs: MarkAttrs{Core: RecordMarkAttrs{By: Some("human:alice")}}}
	for count := range 2 {
		mark := authored
		if count == 1 {
			mark = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(fmt.Sprintf("cm%d", g.unique())), By: Some("user:zoe")}}}
		}
		for range 4 {
			if len(texts) > 0 && alignGenMarkPart(texts[g.rng.IntN(len(texts))], mark, g.rng, count == 0) {
				break
			}
		}
	}
}

// objects gives a quarter of the decorated trees object- and list-valued attributes, which a
// browser's edit can write and no markdown does: on one to four blocks, and in half of them on
// the authorship mark.
func (g *alignGen) objects(tree *Node) {
	if g.rng.IntN(4) != 0 {
		return
	}
	var blocks []*Node
	alignRefWalk(tree, func(node *Node) {
		switch node.Type {
		case "paragraph", "heading", "list_item", "code_block":
			blocks = append(blocks, node)
		}
	})
	for range 1 + g.rng.IntN(4) {
		if len(blocks) > 0 {
			blocks[g.rng.IntN(len(blocks))].Attrs.carried = carriedAttrs{alignGenObjectAttr: alignGenObjectValue(g.rng)}
		}
	}
	if g.rng.IntN(2) == 0 {
		value := alignGenObjectValue(g.rng)
		alignRefWalk(tree, func(node *Node) {
			for index, mark := range node.Marks {
				if mark.Type == "proofAuthored" {
					node.Marks[index].Attrs.carried = carriedAttrs{alignGenObjectAttr: value}
				}
			}
		})
	}
}

// alignGenObjectAttr is the name of the attribute objects draws, which no markdown writes.
const alignGenObjectAttr = "zz"

// alignGenObjectValue draws a value for alignGenObjectAttr, as the store reads one, from values
// that come in twins the comparison holds equal (sameCarriedValue at the top, sameRawAttrValue
// inside an object) and in near twins it holds unequal.
func alignGenObjectValue(rng *rand.Rand) any {
	values := []any{
		map[string]any{"n": float64(1)},
		map[string]any{"n": float64(1), "o": nil},
		map[string]any{"n": int64(1)},
		map[string]any{"n": math.Copysign(0, -1)},
		map[string]any{"n": float64(0)},
		map[string]any{"n": []any{"a", map[string]any{"k": "v"}}},
		[]any{"a", float64(1)},
		[]any{"a", int64(1)},
		[]any{map[string]any{"k": "v"}, []any{}},
		float64(2),
		int64(2),
		math.NaN(),
		nil,
	}
	return values[rng.IntN(len(values))]
}

// alignGenUnwritten reports whether block or a node or mark under it holds a value of
// alignGenObjectAttr, which no markdown writes: every upload changes such a block.
func alignGenUnwritten(block *Node) bool {
	unwritten := false
	alignRefWalk(block, func(node *Node) {
		unwritten = unwritten || node.Attrs.carried[alignGenObjectAttr] != nil || slices.ContainsFunc(node.Marks, func(mark Mark) bool {
			return mark.Attrs.carried[alignGenObjectAttr] != nil
		})
	})
	return unwritten
}

// alignGenMarkPart splits one text node of block in three and adds mark to the middle one: part
// of one word where inWord says so, and otherwise any stretch inside the run.
func alignGenMarkPart(block *Node, mark Mark, rng *rand.Rand, inWord bool) bool {
	for at, child := range block.Children {
		if child.Type != "text" || len(child.Text) < 6 {
			continue
		}
		from := 1 + rng.IntN(len(child.Text)-4)
		to := from + 1 + rng.IntN(len(child.Text)-from-2)
		if inWord {
			word := strings.IndexFunc(child.Text, func(r rune) bool { return r >= 'a' && r <= 'z' })
			if word < 0 {
				continue
			}
			end := word
			for end < len(child.Text) && child.Text[end] >= 'a' && child.Text[end] <= 'z' {
				end++
			}
			if end-word < 4 {
				continue
			}
			from, to = word+1, end-1
		}
		parts := make([]*Node, 3)
		for index, text := range []string{child.Text[:from], child.Text[from:to], child.Text[to:]} {
			parts[index] = &Node{Type: "text", Text: text, Attrs: child.Attrs, Marks: slices.Clone(child.Marks)}
		}
		parts[1].Marks = append(parts[1].Marks, mark)
		sortMarks(parts[1].Marks)
		block.Children = slices.Insert(slices.Delete(block.Children, at, at+1), at, parts...)
		return true
	}
	return false
}

// alignGenEdit is one edit made to the live tree's copy before the upload renders it: kind is
// the name of the edit function that made it.
type alignGenEdit struct{ kind, what string }

func (e alignGenEdit) String() string { return e.kind + ": " + e.what }

// alignGenUnnamed is the id an edit gives a typed block whose markdown is to name none: the
// renderer refuses a typed block without an id, so the upload's markdown is written with this
// one and then has it struck out, as a writer composing the block would leave it.
var alignGenUnnamed = regexp.MustCompile(`#unnamed-[0-9]+ ?`)

// edit makes one or two edits to tree, a copy of the live document, each drawn until one applies.
// It answers the edits made, none where no draw applied, which leaves the live document's own
// rendering.
func (g *alignGen) edit(tree *Node) []alignGenEdit {
	edits := []struct {
		name string
		make func(*Node) (string, bool)
	}{
		{"moveWithin", g.moveWithin}, {"moveSection", g.moveSection}, {"moveAcross", g.moveAcross},
		{"moveAcrossCopies", g.moveAcrossCopies}, {"moveNextToEditedContainer", g.moveNextToEditedContainer},
		{"insertCopy", g.insertCopy}, {"deleteCopy", g.deleteCopy}, {"editTyped", g.editTyped},
		{"reorderTyped", g.reorderTyped}, {"renameTyped", g.renameTyped},
		{"changeAttribute", g.changeAttribute}, {"editParagraph", g.editParagraph},
		{"swapEditedContainers", g.swapEditedContainers}, {"deleteHolderOfCopy", g.deleteHolderOfCopy},
		{"insertCopyBeside", g.insertCopyBeside}, {"insertCopyElsewhere", g.insertCopyElsewhere},
		{"replaceWithCopy", g.replaceWithCopy}, {"addColumn", g.addColumn}, {"dropColumn", g.dropColumn},
		{"editCount", g.editCount},
	}
	var made []alignGenEdit
	for range 1 + g.rng.IntN(2) {
		for range 20 {
			edit := edits[g.rng.IntN(len(edits))]
			if what, done := edit.make(tree); done {
				made = append(made, alignGenEdit{kind: edit.name, what: what})
				break
			}
		}
	}
	return made
}

// alignGenSpot is one block of a tree by its parent and its index among the parent's children.
type alignGenSpot struct {
	parent *Node
	at     int
}

func (s alignGenSpot) block() *Node { return s.parent.Children[s.at] }

// alignGenSpots is every block under root, in document order.
func alignGenSpots(root *Node) []alignGenSpot {
	var spots []alignGenSpot
	var read func(node *Node)
	read = func(node *Node) {
		for at, child := range node.Children {
			if isInlineNodeType(child.Type) {
				continue
			}
			spots = append(spots, alignGenSpot{parent: node, at: at})
			read(child)
		}
	}
	read(root)
	return spots
}

// alignGenFirstStays reports whether parent's first child must stay first: a list item's
// paragraph and a table's header row.
func alignGenFirstStays(parent *Node) bool {
	return parent.Type == "list_item" || parent.Type == "table"
}

// alignGenRemovable reports whether the block at at can leave parent with the parent still
// valid: a parent keeps one child, a list item its first paragraph, a table its header row and a
// body row, a row its cells, a cell its paragraph, and an ask its shape.
func alignGenRemovable(parent *Node, at int) bool {
	switch parent.Type {
	case "doc":
		return true
	case "ask", "table_row", "table_header_row", "table_cell", "table_header":
		return false
	case "table":
		return at > 0 && len(parent.Children) > 2
	case "list_item":
		return at > 0 && len(parent.Children) > 1
	}
	return len(parent.Children) > 1
}

// alignGenHolds reports whether parent can hold child at index at.
func alignGenHolds(parent, child *Node, at int) bool {
	typed := IsTypedBlock(child.Type)
	switch parent.Type {
	case "doc":
		return child.Type != "list_item" && !strings.HasPrefix(child.Type, "table_")
	case "callout", "blockquote":
		return !typed && child.Type != "list_item" && child.Type != "table" && !strings.HasPrefix(child.Type, "table_")
	case "plan_task":
		return child.Type == "paragraph"
	case "bullet_list", "ordered_list":
		return child.Type == "list_item"
	case "list_item":
		return at > 0 && (child.Type == "paragraph" || child.Type == "bullet_list")
	case "table":
		return at > 0 && child.Type == "table_row"
	}
	return false
}

func (g *alignGen) pick(spots []alignGenSpot) alignGenSpot { return spots[g.rng.IntN(len(spots))] }

// alignGenMove moves the block at from to index at of parent, at counted once it has left.
func alignGenMove(from alignGenSpot, parent *Node, at int) *Node {
	block := from.block()
	from.parent.Children = slices.Delete(from.parent.Children, from.at, from.at+1)
	parent.Children = slices.Insert(parent.Children, at, block)
	return block
}

// moveWithin moves one block to another place among its siblings: cells within a row included,
// since the row keeps its count of them.
func (g *alignGen) moveWithin(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if parent := spot.parent; len(parent.Children) > 1 && parent.Type != "ask" && (!alignGenFirstStays(parent) || spot.at != 0) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	// The block leaves its parent first, so the places it can take are 0 to len-1 but its own.
	at := g.rng.IntN(len(spot.parent.Children) - 1)
	if at >= spot.at {
		at++
	}
	if alignGenFirstStays(spot.parent) && at == 0 {
		return "", false
	}
	block := alignGenMove(spot, spot.parent, at)
	return fmt.Sprintf("%s %q within its %s, from %d to %d", block.Type, alignGenText(block), spot.parent.Type, spot.at, at), true
}

// moveSection moves a heading and the blocks under it to another place among the document's
// blocks, or into a callout.
func (g *alignGen) moveSection(tree *Node) (string, bool) {
	var headings []int
	for at, child := range tree.Children {
		if child.Type == "heading" {
			headings = append(headings, at)
		}
	}
	if len(headings) == 0 {
		return "", false
	}
	from := headings[g.rng.IntN(len(headings))]
	level := IntOr(tree.Children[from].Attrs.Core.(HeadingAttrs).Level, 2)
	to := from + 1
	for to < len(tree.Children) {
		if next := tree.Children[to]; next.Type == "heading" && IntOr(next.Attrs.Core.(HeadingAttrs).Level, 2) <= level {
			break
		}
		to++
	}
	section := slices.Clone(tree.Children[from:to])
	rest := slices.Concat(tree.Children[:from], tree.Children[to:])
	fits := !slices.ContainsFunc(section, func(block *Node) bool { return IsTypedBlock(block.Type) || block.Type == "table" })
	var callouts []*Node
	for _, block := range rest {
		if block.Type == "callout" {
			callouts = append(callouts, block)
		}
	}
	if fits && len(callouts) > 0 && g.rng.IntN(3) == 0 {
		callout := callouts[g.rng.IntN(len(callouts))]
		at := g.rng.IntN(len(callout.Children) + 1)
		callout.Children = slices.Insert(callout.Children, at, section...)
		tree.Children = rest
		return fmt.Sprintf("the section under %q into a callout", alignGenText(section[0])), true
	}
	if len(rest) == 0 {
		return "", false
	}
	at := g.rng.IntN(len(rest) + 1)
	if at == from {
		return "", false
	}
	tree.Children = slices.Insert(rest, at, section...)
	return fmt.Sprintf("the section under %q from block %d to block %d", alignGenText(section[0]), from, at), true
}

// moveAcross moves one block under another parent.
func (g *alignGen) moveAcross(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	parents := []*Node{tree}
	for _, spot := range spots {
		switch spot.block().Type {
		case "callout", "blockquote", "plan_task", "list_item":
			parents = append(parents, spot.block())
		}
	}
	var movable []alignGenSpot
	for _, spot := range spots {
		if alignGenRemovable(spot.parent, spot.at) {
			movable = append(movable, spot)
		}
	}
	if len(movable) == 0 {
		return "", false
	}
	spot := g.pick(movable)
	block := spot.block()
	var into []*Node
	for _, parent := range parents {
		if parent != spot.parent && !alignGenContains(block, parent) && alignGenHolds(parent, block, len(parent.Children)) {
			into = append(into, parent)
		}
	}
	if len(into) == 0 {
		return "", false
	}
	parent := into[g.rng.IntN(len(into))]
	at := g.rng.IntN(len(parent.Children) + 1)
	if alignGenFirstStays(parent) {
		at = 1 + g.rng.IntN(len(parent.Children))
	}
	alignGenMove(spot, parent, at)
	return fmt.Sprintf("%s %q from its %s into a %s at %d", block.Type, alignGenText(block), spot.parent.Type, parent.Type, at), true
}

// alignGenContains reports whether node is root or stands under it.
func alignGenContains(root, node *Node) bool {
	found := false
	alignRefWalk(root, func(visited *Node) { found = found || visited == node })
	return found
}

// insertCopy inserts a copy of one block among its siblings: an equal copy of an untyped block,
// and of a typed block a copy naming no id, since two blocks naming one id are refused.
func (g *alignGen) insertCopy(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.parent.Type != "ask" {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := g.copied(spot.block())
	at, ok := g.insertSomewhere(spot.parent, block)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("a copy of %s %q at %d of its %s", block.Type, alignGenText(block), at, spot.parent.Type), true
}

// insertSomewhere inserts block among parent's children at a drawn place, after the first child
// where that one stays first, and reports where, or false where parent cannot hold it there.
func (g *alignGen) insertSomewhere(parent, block *Node) (int, bool) {
	at := g.rng.IntN(len(parent.Children) + 1)
	if alignGenFirstStays(parent) {
		at = 1 + g.rng.IntN(len(parent.Children))
	}
	if !alignGenHolds(parent, block, at) {
		return 0, false
	}
	parent.Children = slices.Insert(parent.Children, at, block)
	return at, true
}

// deleteCopy deletes one of two blocks of one content.
func (g *alignGen) deleteCopy(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	var copies []alignGenSpot
	for index, spot := range spots {
		if !alignGenRemovable(spot.parent, spot.at) {
			continue
		}
		for other, twin := range spots {
			if other != index && twin.block().Equal(spot.block()) {
				copies = append(copies, spot)
				break
			}
		}
	}
	if len(copies) == 0 {
		return "", false
	}
	spot := g.pick(copies)
	block := spot.block()
	spot.parent.Children = slices.Delete(spot.parent.Children, spot.at, spot.at+1)
	return fmt.Sprintf("one of the copies of %s %q", block.Type, alignGenText(block)), true
}

// editTyped changes the text of one paragraph inside a typed block.
func (g *alignGen) editTyped(tree *Node) (string, bool) {
	var paragraphs []*Node
	for _, spot := range alignGenSpots(tree) {
		if IsTypedBlock(spot.parent.Type) && spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot.block())
		}
	}
	if len(paragraphs) == 0 {
		return "", false
	}
	paragraph := paragraphs[g.rng.IntN(len(paragraphs))]
	before := alignGenText(paragraph)
	alignGenAppend(paragraph, " Edited.")
	return fmt.Sprintf("the paragraph %q inside a typed block", before), true
}

// alignGenAppend adds text to the end of a textblock.
func alignGenAppend(block *Node, text string) {
	if last := len(block.Children) - 1; last >= 0 && block.Children[last].Type == "text" {
		block.Children[last].Text += text
		return
	}
	block.Children = append(block.Children, &Node{Type: "text", Text: text})
}

// reorderTyped swaps two typed blocks of one parent.
func (g *alignGen) reorderTyped(tree *Node) (string, bool) {
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		var typed []int
		for at, child := range parent.Children {
			if IsTypedBlock(child.Type) {
				typed = append(typed, at)
			}
		}
		if len(typed) < 2 || g.rng.IntN(2) == 0 && parent != tree {
			continue
		}
		first := g.rng.IntN(len(typed))
		second := (first + 1 + g.rng.IntN(len(typed)-1)) % len(typed)
		a, b := typed[first], typed[second]
		parent.Children[a], parent.Children[b] = parent.Children[b], parent.Children[a]
		return fmt.Sprintf("the typed blocks %d and %d of the %s", a, b, parent.Type), true
	}
	return "", false
}

// alignGenParents is every block under root that holds blocks.
func alignGenParents(root *Node) []*Node {
	var parents []*Node
	for _, spot := range alignGenSpots(root) {
		if block := spot.block(); len(blockChildren(block)) > 0 {
			parents = append(parents, block)
		}
	}
	return parents
}

// alignGenReordered reports whether parent's children may change places: a document, a callout,
// a blockquote, a plan_task or a list, whose children are of one kind or free.
func alignGenReordered(parent *Node) bool {
	switch parent.Type {
	case "doc", "callout", "blockquote", "plan_task", "bullet_list", "ordered_list":
		return true
	}
	return false
}

// renameTyped gives a typed block a new id, or none, and moves it in half the cases.
func (g *alignGen) renameTyped(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if IsTypedBlock(spot.block().Type) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := spot.block()
	what := fmt.Sprintf("the %s %q", block.Type, block.ID())
	if g.rng.IntN(3) == 0 {
		block.SetID(fmt.Sprintf("unnamed-%d", g.unique()))
		what += " to no id"
	} else {
		block.SetID(fmt.Sprintf("renamed-%d", g.unique()))
		what += " to " + block.ID()
	}
	if g.rng.IntN(2) == 0 && len(spot.parent.Children) > 1 && alignGenRemovable(spot.parent, spot.at) {
		at := g.rng.IntN(len(spot.parent.Children))
		alignGenMove(spot, spot.parent, at)
		what += fmt.Sprintf(", moved from %d to %d", spot.at, at)
	}
	return what, true
}

// changeAttribute changes one attribute and nothing else: a heading's level, a callout's kind or
// title, or a code block's language.
func (g *alignGen) changeAttribute(tree *Node) (string, bool) {
	var blocks []*Node
	for _, spot := range alignGenSpots(tree) {
		if block := spot.block(); block.Type == "heading" || block.Type == "callout" || block.Type == "code_block" {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		return "", false
	}
	block := blocks[g.rng.IntN(len(blocks))]
	switch block.Type {
	case "heading":
		core := block.Attrs.Core.(HeadingAttrs)
		level := IntOr(core.Level, 2)
		core.Level = Some(float64(5 - level))
		block.Attrs.Core = core
		return fmt.Sprintf("the level of heading %q from %d to %d", alignGenText(block), level, 5-level), true
	case "code_block":
		core, _ := block.Attrs.Core.(CodeBlockAttrs)
		language := alignGenLanguages[g.rng.IntN(len(alignGenLanguages))]
		if language == core.Language.Value() {
			language = "rust"
		}
		was := core.Language.Value()
		core.Language = Some(language)
		block.Attrs.Core = core
		return fmt.Sprintf("the language of code block %q from %s to %s", alignGenText(block), was, language), true
	}
	block.Attrs.Block = maps.Clone(block.Attrs.Block)
	if g.rng.IntN(2) == 0 {
		block.Attrs.Block["kind"] = "warning"
		return fmt.Sprintf("the kind of callout %q", block.ID()), true
	}
	block.Attrs.Block["title"] = "Noted"
	return fmt.Sprintf("the title of callout %q", block.ID()), true
}

// moveNextToEditedContainer edits one list item's text and moves a paragraph beside that list to
// its other side.
func (g *alignGen) moveNextToEditedContainer(tree *Node) (string, bool) {
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		for at, child := range parent.Children {
			if child.Type != "bullet_list" && child.Type != "ordered_list" {
				continue
			}
			for _, side := range []int{at - 1, at + 1} {
				if side < 0 || side >= len(parent.Children) || parent.Children[side].Type != "paragraph" || g.rng.IntN(2) == 0 {
					continue
				}
				item := child.Children[g.rng.IntN(len(child.Children))]
				alignGenAppend(item.Children[0], " Edited.")
				mover := parent.Children[side]
				parent.Children[side], parent.Children[at] = child, mover
				return fmt.Sprintf("paragraph %q moved past a list with an edited item", alignGenText(mover)), true
			}
		}
	}
	return "", false
}

// moveAcrossCopies moves a block of unique content past a block of a content its parent holds
// twice.
func (g *alignGen) moveAcrossCopies(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	equals := func(block *Node) int {
		count := 0
		for _, spot := range spots {
			if spot.block().Equal(block) {
				count++
			}
		}
		return count
	}
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		var copies, uniques []int
		for at, child := range parent.Children {
			twins := 0
			for _, other := range parent.Children {
				if other.Equal(child) {
					twins++
				}
			}
			switch {
			case twins > 1:
				copies = append(copies, at)
			case equals(child) == 1:
				uniques = append(uniques, at)
			}
		}
		if len(copies) < 2 || len(uniques) == 0 {
			continue
		}
		from := uniques[g.rng.IntN(len(uniques))]
		// Once the block has left, index past is the place after the copy where the copy stood
		// before it, and the place before the copy where it stood after: either way, across it.
		past := copies[g.rng.IntN(len(copies))]
		block := parent.Children[from]
		parent.Children = slices.Insert(slices.Delete(parent.Children, from, from+1), past, block)
		return fmt.Sprintf("%s %q from %d to %d, across a copy", block.Type, alignGenText(block), from, past), true
	}
	return "", false
}

// editParagraph changes one paragraph's text, a table cell's included.
func (g *alignGen) editParagraph(tree *Node) (string, bool) {
	var paragraphs []*Node
	for _, spot := range alignGenSpots(tree) {
		if spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot.block())
		}
	}
	if len(paragraphs) == 0 {
		return "", false
	}
	paragraph := paragraphs[g.rng.IntN(len(paragraphs))]
	before := alignGenText(paragraph)
	alignGenAppend(paragraph, " Changed.")
	return fmt.Sprintf("the paragraph %q", before), true
}

// alignGenCountTables is every table of tree whose cells all hold one count (alignGenCounts) but
// for its header row's.
func alignGenCountTables(tree *Node) []*Node {
	var tables []*Node
	for _, spot := range alignGenSpots(tree) {
		table := spot.block()
		if table.Type != "table" || len(table.Children) < 2 {
			continue
		}
		counts := true
		for _, row := range table.Children[1:] {
			for _, cell := range row.Children {
				counts = counts && slices.Contains(alignGenCounts, alignGenText(cell))
			}
		}
		if counts {
			tables = append(tables, table)
		}
	}
	return tables
}

// addColumn adds a column to a count table: a header named D and a count in each row, so the
// table holds more cells than it did and a count's copies may be fewer than the edits that would
// take them.
func (g *alignGen) addColumn(tree *Node) (string, bool) {
	tables := alignGenCountTables(tree)
	if len(tables) == 0 {
		return "", false
	}
	table := tables[g.rng.IntN(len(tables))]
	if len(table.Children[0].Children) > 3 {
		return "", false
	}
	at := g.rng.IntN(len(table.Children[0].Children) + 1)
	for index, row := range table.Children {
		cell := cloneNode(row.Children[0])
		value := "D"
		if index > 0 {
			value = alignGenCounts[g.rng.IntN(len(alignGenCounts))]
		}
		cell.Children[0].Children = []*Node{textNode(value, nil)}
		row.Children = slices.Insert(row.Children, at, cell)
	}
	return fmt.Sprintf("a column at %d of a count table", at), true
}

// dropColumn drops a column of a count table that has three.
func (g *alignGen) dropColumn(tree *Node) (string, bool) {
	var wide []*Node
	for _, table := range alignGenCountTables(tree) {
		if len(table.Children[0].Children) > 2 {
			wide = append(wide, table)
		}
	}
	if len(wide) == 0 {
		return "", false
	}
	table := wide[g.rng.IntN(len(wide))]
	at := g.rng.IntN(len(table.Children[0].Children))
	for _, row := range table.Children {
		row.Children = slices.Delete(row.Children, at, at+1)
	}
	return fmt.Sprintf("the column at %d of a count table", at), true
}

// editCount sets one count of a count table or a count list to another count.
func (g *alignGen) editCount(tree *Node) (string, bool) {
	var counts []*Node
	for _, spot := range alignGenSpots(tree) {
		if block := spot.block(); block.Type == "paragraph" && slices.Contains(alignGenCounts, alignGenText(block)) {
			counts = append(counts, block)
		}
	}
	if len(counts) == 0 {
		return "", false
	}
	paragraph := counts[g.rng.IntN(len(counts))]
	before := alignGenText(paragraph)
	value := alignGenCounts[g.rng.IntN(len(alignGenCounts))]
	if value == before {
		return "", false
	}
	paragraph.Children = []*Node{textNode(value, nil)}
	return fmt.Sprintf("the count %q to %q", before, value), true
}

// swapEditedContainers swaps two sibling containers that each hold a child of one content and
// edits another paragraph of each, so the equal children stand under two other parents.
func (g *alignGen) swapEditedContainers(tree *Node) (string, bool) {
	type swap struct {
		parent *Node
		a, b   int
	}
	var swaps []swap
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		for a := range parent.Children {
			for b := a + 1; b < len(parent.Children); b++ {
				if alignGenShared(parent.Children[a], parent.Children[b]) != nil {
					swaps = append(swaps, swap{parent, a, b})
				}
			}
		}
	}
	if len(swaps) == 0 {
		return "", false
	}
	picked := swaps[g.rng.IntN(len(swaps))]
	first, second := picked.parent.Children[picked.a], picked.parent.Children[picked.b]
	shared := alignGenShared(first, second)
	alignGenEditOther(first, shared)
	alignGenEditOther(second, shared)
	picked.parent.Children[picked.a], picked.parent.Children[picked.b] = second, first
	return fmt.Sprintf("the %s %d and the %s %d of the %s, which hold %q each, swapped and edited",
		first.Type, picked.a, second.Type, picked.b, picked.parent.Type, alignGenText(shared)), true
}

// alignGenShared is a child of a whose content a child of b holds, nil where none is.
func alignGenShared(a, b *Node) *Node {
	for _, child := range blockChildren(a) {
		for _, other := range blockChildren(b) {
			if child.Equal(other) {
				return child
			}
		}
	}
	return nil
}

// alignGenEditOther changes the last paragraph of container that does not hold shared's content.
func alignGenEditOther(container, shared *Node) {
	kids := blockChildren(container)
	for index := len(kids) - 1; index >= 0; index-- {
		if kids[index].Type == "paragraph" && !kids[index].Equal(shared) {
			alignGenAppend(kids[index], " Changed.")
			return
		}
	}
}

// deleteHolderOfCopy deletes a container or a typed block one of whose children holds the content
// of a block outside it.
func (g *alignGen) deleteHolderOfCopy(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	var holders []alignGenSpot
	for _, spot := range spots {
		holder := spot.block()
		if !alignGenRemovable(spot.parent, spot.at) {
			continue
		}
		if slices.ContainsFunc(blockChildren(holder), func(child *Node) bool {
			return slices.ContainsFunc(spots, func(other alignGenSpot) bool {
				return !alignGenContains(holder, other.block()) && other.block().Equal(child)
			})
		}) {
			holders = append(holders, spot)
		}
	}
	if len(holders) == 0 {
		return "", false
	}
	spot := g.pick(holders)
	holder := spot.block()
	spot.parent.Children = slices.Delete(spot.parent.Children, spot.at, spot.at+1)
	return fmt.Sprintf("the %s %q, which holds the content of a block outside it", holder.Type, alignGenText(holder)), true
}

// copied is a copy of block that a writer could paste: a typed block in it names no id, since two
// blocks naming one id are refused.
func (g *alignGen) copied(block *Node) *Node {
	pasted := cloneNode(block)
	alignRefWalk(pasted, func(node *Node) {
		if IsTypedBlock(node.Type) {
			node.SetID(fmt.Sprintf("unnamed-%d", g.unique()))
		}
	})
	return pasted
}

// insertCopyBeside pastes a copy of one block right after it, into the same place.
func (g *alignGen) insertCopyBeside(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.parent.Type != "ask" && alignGenHolds(spot.parent, spot.block(), spot.at+1) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := g.copied(spot.block())
	spot.parent.Children = slices.Insert(spot.parent.Children, spot.at+1, block)
	return fmt.Sprintf("a copy of %s %q right after it in its %s", block.Type, alignGenText(block), spot.parent.Type), true
}

// insertCopyElsewhere pastes a copy of one block under another parent.
func (g *alignGen) insertCopyElsewhere(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	parents := []*Node{tree}
	var sources []alignGenSpot
	for _, spot := range spots {
		switch spot.block().Type {
		case "callout", "blockquote", "plan_task", "list_item":
			parents = append(parents, spot.block())
		}
		if spot.parent.Type != "ask" {
			sources = append(sources, spot)
		}
	}
	if len(sources) == 0 {
		return "", false
	}
	spot := g.pick(sources)
	block := g.copied(spot.block())
	var into []*Node
	for _, parent := range parents {
		if parent != spot.parent && !alignGenContains(spot.block(), parent) && alignGenHolds(parent, block, len(parent.Children)) {
			into = append(into, parent)
		}
	}
	if len(into) == 0 {
		return "", false
	}
	parent := into[g.rng.IntN(len(into))]
	at, ok := g.insertSomewhere(parent, block)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("a copy of %s %q from its %s into a %s at %d", block.Type, alignGenText(block), spot.parent.Type, parent.Type, at), true
}

// replaceWithCopy replaces one paragraph with a copy of a paragraph of another parent.
func (g *alignGen) replaceWithCopy(tree *Node) (string, bool) {
	var paragraphs []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot)
		}
	}
	if len(paragraphs) < 2 {
		return "", false
	}
	target := g.pick(paragraphs)
	var sources []*Node
	for _, spot := range paragraphs {
		if spot.parent != target.parent && !spot.block().Equal(target.block()) {
			sources = append(sources, spot.block())
		}
	}
	if len(sources) == 0 {
		return "", false
	}
	source := sources[g.rng.IntN(len(sources))]
	before := alignGenText(target.block())
	target.parent.Children[target.at] = cloneNode(source)
	return fmt.Sprintf("the paragraph %q replaced by a copy of %q from another parent", before, alignGenText(source)), true
}

func alignGenText(block *Node) string {
	text := TextContent(block)
	if len(text) > 32 {
		return text[:32] + "…"
	}
	return text
}

// alignGenCheck checks the uploads of one drawn live document, and counts what they exercised in
// tally.
type alignGenCheck struct {
	t            *testing.T
	seed         uint64
	live         *Node
	liveMarkdown string
	tally        map[string]int
}

// upload checks one upload of the live document at three budgets: the code's own (alignBudget),
// at which no drawn tree may fall back; zero, at which every part of the readings falls back; and
// half of what the code charged at its own, at which the first parts fit and a later one can fall
// back, so the order the parts are charged in is held too. edits is nil for the live document's
// own rendering. tree is the tree the upload was rendered from and origins the live block each of
// its blocks comes from (alignGenOrigins), the edits' ground truth.
func (c alignGenCheck) upload(upload string, edits []alignGenEdit, tree *Node, origins map[*Node]*Node) {
	t := c.t
	t.Helper()
	compared := StripAnchorMarks(c.live)
	next, err := parseUnstamped(upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("seed %d: parse the upload: %v\n%s", c.seed, err, upload)
	}
	written := writtenBlockIDs(next)
	ref := newAlignRef(compared, next, written)
	full := alignForTest(compared, next, written, alignBudget)
	inOrder := ref.inOrder()
	sources, known := alignGenSources(ref, c.live, tree, origins)
	if !known {
		t.Errorf("seed %d: the upload parses to other blocks than the tree it was rendered from, so its stand-ins cannot be held to the edits (%v)", c.seed, edits)
	}
	logged := false
	for _, budget := range []struct {
		name   string
		amount int
	}{{"the code's budget", alignBudget}, {"budget zero", 0}, {"half the code's charge", full.charged / 2}} {
		reported := map[string]bool{}
		fail := func(check, format string, args ...any) {
			t.Helper()
			if reported[check] {
				return
			}
			if !logged {
				t.Logf("seed %d, edits %v\nlive markdown:\n%s\nuploaded markdown:\n%s", c.seed, edits, c.liveMarkdown, upload)
				logged = true
			}
			reported[check] = true
			t.Errorf("seed %d, at %s (%d): %s: %s", c.seed, budget.name, budget.amount, check, fmt.Sprintf(format, args...))
		}
		got := full
		if budget.amount == alignBudget {
			if failure := theWholeSearchAgrees(compared, next, written, got); failure != "" {
				fail("shortcuts", "%s", failure)
			}
			c.classes(ref, got, fail)
			if got.fellBack {
				fail("budget", "the code fell back at its own budget, having charged %d", got.charged)
			}
		} else {
			got = alignForTest(compared, next, written, budget.amount)
		}
		if got.capped > 0 {
			c.tally["uploads the moves path decided within caps at "+budget.name]++
			if got.capContents > 1 {
				c.tally["uploads the moves path decided within caps of more than one content at "+budget.name]++
			}
		}
		if got.degraded > 0 {
			c.tally["uploads whose moves path left a part's free orders unread past its share at "+budget.name]++
			c.tally["parts whose free orders the moves path left unread past their share at "+budget.name] += got.degraded
		}
		if got.fellBack {
			c.tally["uploads whose readings fell back at "+budget.name]++
			if got.charged > 0 {
				c.tally["uploads whose readings fell back at "+budget.name+" after parts within it"]++
			}
		}
		c.atBudget(ref, got, inOrder, budget.amount, upload, edits, written, fail)
		if known {
			c.heldToTheEdits(ref, got, sources, fail)
		}
	}
}

// alignGenDescribe names a block of ref's trees for a failure: its path, type and text.
func alignGenDescribe(ref *alignRef, block *Node) string {
	return fmt.Sprintf("%s %s %q", ref.path[block], block.Type, alignGenText(block))
}

// alignGenDescribePair names the uploaded block a live block pairs with for a failure, and how.
func alignGenDescribePair(ref *alignRef, paired alignedPair, held bool) string {
	if !held {
		return "no pair"
	}
	carry := "nothing"
	if paired.carry != nil {
		carry = ref.path[paired.carry]
	}
	return fmt.Sprintf("uploaded %s, standsIn %t, carrying its id to %s", alignGenDescribe(ref, paired.next), paired.standsIn, carry)
}

// atBudget checks one upload at one budget: got, the alignment within it, and the ids the parse
// carries over it and the stand-ins it answers, against the alignment's invariants, the in-order
// alignment's floor (inOrder) and, where the oracle reads the two texts, the readings. At the
// code's own budget the parse is the upload's own (ParseWritten), the stand-ins read in a copy of
// its tree as docs' asUploaded takes it; at another it takes the same steps within that budget.
func (c alignGenCheck) atBudget(ref *alignRef, got *alignedUpload, inOrder map[*Node]*Node, budget int, upload string, edits []alignGenEdit, written map[string]string, fail func(check, format string, args ...any)) {
	if budget == alignBudget {
		for _, paired := range got.pairs {
			c.tally[fmt.Sprintf("pairs that stand in %t and carry %t", paired.standsIn, paired.carry != nil)]++
		}
	}
	describe := func(block *Node) string { return alignGenDescribe(ref, block) }
	describePair := func(paired alignedPair, held bool) string { return alignGenDescribePair(ref, paired, held) }

	// The parse that carries ids over the alignment, and the stand-ins it answers.
	var result *Node
	var stands map[*Node]*Node
	if budget == alignBudget {
		parsed, aligned, _, err := ParseWritten(upload, c.live)
		if err != nil {
			fail("parse", "ParseWritten refused the upload: %v", err)
			return
		}
		result = asUploadedCopy(parsed)
		if stands, err = aligned.In(c.live, result); err != nil {
			fail("parse", "the parse's stand-ins in a copy of its tree: %v", err)
			return
		}
	} else {
		parsed, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			fail("parse", "parse the upload: %v", err)
			return
		}
		aligned, err := carryBlockIDsWithin(parsed, c.live, writtenBlockIDs(parsed), budget)
		if err == nil {
			EnsureBlockIDs(parsed)
			stands, err = aligned.In(c.live, parsed)
		}
		if err != nil {
			fail("parse", "the carry within the budget: %v", err)
			return
		}
		result = parsed
	}
	resultPaths := blockPaths(result)
	resultAt := make(map[string]*Node, len(resultPaths))
	for node, path := range resultPaths {
		resultAt[path] = node
	}
	if len(resultAt) != len(ref.nextBlocks) {
		fail("shape", "the parse holds %d blocks, parseUnstamped %d", len(resultAt), len(ref.nextBlocks))
		return
	}
	for _, uploaded := range ref.nextBlocks {
		if block := resultAt[ref.path[uploaded]]; block == nil || block.Type != uploaded.Type {
			fail("shape", "the parse and parseUnstamped disagree at %s", describe(uploaded))
			return
		}
	}
	idAt := func(uploaded *Node) string { return resultAt[ref.path[uploaded]].ID() }
	liveByID := map[string]*Node{}
	for _, held := range ref.liveBlocks {
		if _, twice := liveByID[held.ID()]; !twice {
			liveByID[held.ID()] = held
		}
	}
	carryable := func(held, uploaded *Node) bool {
		id, storable := storedBlockID(held)
		_, names := written[ref.path[uploaded]]
		return storable && !names && !ref.namedIDs[id]
	}
	// carries reports whether a pair may carry an id: one whole content, the values outside the
	// schema included, or an untyped container of one type and own attributes but its spread.
	carries := func(held, uploaded *Node) bool {
		if !carryable(held, uploaded) {
			return false
		}
		if ref.sameClass(held, uploaded) {
			return true
		}
		own, other := &Node{Type: held.Type, Attrs: held.Attrs}, &Node{Type: uploaded.Type, Attrs: uploaded.Attrs}
		own.ClearListSpread()
		other.ClearListSpread()
		return isUntypedContainer(held.Type) && held.Type == uploaded.Type && attrsEqualButBlockID(own.Attrs, other.Attrs)
	}

	// A block whose markdown names an id ends with that id.
	for _, uploaded := range ref.nextBlocks {
		if id, names := written[ref.path[uploaded]]; names && idAt(uploaded) != id {
			fail("written ids", "uploaded %s names %q and ends with %q", describe(uploaded), id, idAt(uploaded))
		}
	}

	// The ids carried are exactly those the settled pairs carry, so their counts agree.
	expected := ref.expectedIDs(got.pairs)
	carriedGot, carriedWant := 0, 0
	for _, uploaded := range ref.nextBlocks {
		path, id := ref.path[uploaded], idAt(uploaded)
		if _, names := written[path]; names {
			continue
		}
		if liveByID[id] != nil {
			carriedGot++
		}
		if expected[path] != "" {
			carriedWant++
		}
		switch {
		case expected[path] != "" && id != expected[path]:
			fail("carried ids", "uploaded %s holds %q, the settled pairs carry live %s's %q to it", describe(uploaded), id, ref.path[liveByID[expected[path]]], expected[path])
		case expected[path] == "" && liveByID[id] != nil:
			fail("carried ids", "uploaded %s holds live %s's id %q, the settled pairs give it a fresh one", describe(uploaded), describe(liveByID[id]), id)
		}
	}
	if carriedGot != carriedWant {
		fail("carried count", "the parse carries %d live ids, the settled pairs %d", carriedGot, carriedWant)
	}

	// A carried id lands only on a block of the live block's whole content, or on an untyped
	// container of its type and own attributes that the alignment pairs with it, and no live
	// block gives its id to two blocks.
	carriedTo := map[string]string{}
	for _, uploaded := range ref.nextBlocks {
		id := idAt(uploaded)
		held := liveByID[id]
		if held == nil || written[ref.path[uploaded]] == id {
			continue
		}
		if other, twice := carriedTo[ref.path[held]]; twice {
			fail("id twice", "live %s gave its id %q to uploaded %s and %s", describe(held), id, other, ref.path[uploaded])
		}
		carriedTo[ref.path[held]] = ref.path[uploaded]
		if !carries(held, uploaded) {
			fail("id onto other content", "uploaded %s took live %s's id %q", describe(uploaded), describe(held), id)
		}
	}

	// Each id:X block keeps X, and where its children hold the live block's keys in order, each
	// keeps its live child's id, but a child of a part of the readings past the budget.
	for _, uploaded := range ref.nextBlocks {
		x, keyed := ref.idKey[uploaded]
		if !keyed {
			continue
		}
		if idAt(uploaded) != x {
			fail("id keys", "uploaded %s, keyed by id %q, ends with %q", describe(uploaded), x, idAt(uploaded))
		}
		held := ref.partner[uploaded]
		liveKids, nextKids := blockChildren(held), blockChildren(uploaded)
		if len(liveKids) != len(nextKids) || slices.ContainsFunc(liveKids, func(kid *Node) bool {
			return !ref.sameKey(kid, nextKids[ref.index[kid]])
		}) {
			continue
		}
		for index, kid := range liveKids {
			if carryable(kid, nextKids[index]) && !got.undecided[kid] && idAt(nextKids[index]) != kid.ID() {
				fail("id keys", "unchanged child %s of id %q holds %q, want live %s's %q", describe(nextKids[index]), x, idAt(nextKids[index]), ref.path[kid], kid.ID())
			}
		}
	}

	// Every live block of a unique key keeps its id on the block it pairs with, wherever it went.
	for _, held := range ref.liveBlocks {
		if uploaded := ref.partner[held]; uploaded != nil && carryable(held, uploaded) && idAt(uploaded) != held.ID() {
			fail("unique keys", "live %s, unique, gave uploaded %s the id %q, want %q", describe(held), describe(uploaded), idAt(uploaded), held.ID())
		}
	}

	// The Design's floor: within the bound, the uploaded blocks of each content that keep a live
	// id of it are at least as many as the pairs of it an alignment in order by written key keeps
	// unchanged, whole content included.
	if !got.fellBack {
		floor, kept := map[int]int{}, map[int]int{}
		for held, uploaded := range inOrder {
			if ref.sameClass(held, uploaded) && carryable(held, uploaded) {
				floor[got.classes[held]]++
			}
		}
		for livePath, nextPath := range carriedTo {
			if held, uploaded := ref.liveAt[livePath], ref.nextAt[nextPath]; ref.sameClass(held, uploaded) {
				kept[got.classes[held]]++
			}
		}
		for _, class := range slices.Sorted(maps.Keys(floor)) {
			if kept[class] < floor[class] {
				fail("in-order floor", "%d uploaded blocks of class %d keep a live id of it, where an alignment in order keeps %d of its pairs unchanged", kept[class], class, floor[class])
			}
		}
	}

	// Where the live document holds an attribute no markdown writes, its rendering is another
	// document: the upload drops the attribute, and the block that held it takes a fresh id.
	whole := !alignGenUnwritten(c.live)
	if edits == nil && whole {
		// The same document uploaded again keeps every id.
		for _, held := range ref.liveBlocks {
			if block := resultAt[ref.path[held]]; !got.undecided[held] && (block == nil || block.ID() != held.ID()) {
				fail("same document", "live %s does not keep its id %q", describe(held), held.ID())
			}
		}
	}
	if len(edits) == 1 && edits[0].kind == "insertCopy" && whole {
		// An insert keeps every live id.
		if budget == alignBudget {
			c.tally["uploads held to the insert rule"]++
		}
		kept := map[string]bool{}
		for _, block := range resultAt {
			kept[block.ID()] = true
		}
		for _, held := range ref.liveBlocks {
			if !kept[held.ID()] && !got.undecided[held] {
				fail("insert", "live %s lost its id %q", describe(held), held.ID())
			}
		}
	}

	// The stand-ins are the settled pairs that stand in. Where the oracle reads the two texts,
	// each stand-in is where every best reading keeps its block, and at the code's own budget each
	// block that keeps its id where every reading keeps it stands in (oracleStands); each id lands
	// where a best reading keeps its block, and within the budget as many land as the best reading
	// that carries the most carries (oracleIDs). Elsewhere the floor holds them (heldToTheEdits).
	livePaths := blockPaths(c.live)
	liveAt := make(map[string]*Node, len(livePaths))
	gotStands, pairStands := map[string]string{}, map[string]string{}
	for held, path := range livePaths {
		liveAt[path] = held
	}
	for held, stand := range stands {
		gotStands[livePaths[held]] = resultPaths[stand]
	}
	for held, paired := range got.pairs {
		if paired.standsIn {
			pairStands[ref.path[held]] = ref.path[paired.next]
		}
	}
	if !maps.Equal(gotStands, pairStands) {
		fail("stand-ins", "the parse's stand-ins %s are not the settled pairs' %s", standInPaths(gotStands), standInPaths(pairStands))
	}
	pairCarries := func(livePath, nextPath string) bool { return carries(ref.liveAt[livePath], ref.nextAt[nextPath]) }
	// R5 asks a stand-in of an unchanged block that keeps its id, or that takes a fresh one only
	// because its pair does not carry: the upload drops a value the live block holds.
	asked := func(livePath, nextPath string) bool {
		held, uploaded := liveAt[livePath], resultAt[nextPath]
		if held == nil || uploaded == nil || held.ID() == "" {
			return false
		}
		return uploaded.ID() == held.ID() || !pairCarries(livePath, nextPath)
	}
	if failure, fits := oracleStands(c.liveMarkdown, upload, gotStands, asked, budget == alignBudget); fits {
		c.tally["uploads whose stand-ins the oracle read at "+fmt.Sprint(budget == alignBudget)]++
		if failure != "" {
			fail("readings", "%s", failure)
		}
	}
	unique := map[string]string{}
	for _, held := range ref.liveBlocks {
		if uploaded := ref.partner[held]; uploaded != nil {
			unique[ref.path[held]] = ref.path[uploaded]
		}
	}
	if failure, fits := oracleIDs(c.liveMarkdown, upload, carriedTo, unique, pairCarries, !got.fellBack); fits && failure != "" {
		fail("ids of the readings", "%s", failure)
	}
	for held, paired := range got.pairs {
		if paired.carry != nil && carryable(held, paired.carry) && idAt(paired.carry) != held.ID() {
			fail("pair ids", "live %s pairs as %s, which holds %q, want %q", describe(held), describePair(paired, true), idAt(paired.carry), held.ID())
		}
	}
}

// classes holds the code's content classes to the reference's deep equality over every two
// blocks of both trees and every live and uploaded inline node, and the reference's to
// unchangedNode: two blocks of one class are blocks unchangedNode holds equal, but for the one
// case of a live typed block whose id the upload names on another block, which unchangedNode holds
// equal to an uploaded block naming no id.
func (c alignGenCheck) classes(ref *alignRef, got *alignedUpload, fail func(check, format string, args ...any)) {
	sameCode := func(a, b *Node) bool { return got.classes[a] != 0 && got.classes[a] == got.classes[b] }
	blocks := slices.Concat(ref.liveBlocks, ref.nextBlocks)
	for index, a := range blocks {
		for _, b := range blocks[index+1:] {
			if want := ref.sameClass(a, b); sameCode(a, b) != want {
				fail("classes", "blocks %s and %s: the code's classes say %t, the reference's %t", ref.path[a], ref.path[b], !want, want)
				return
			}
		}
	}
	var liveInline, nextInline []*Node
	for _, side := range []struct {
		blocks []*Node
		into   *[]*Node
	}{{ref.liveBlocks, &liveInline}, {ref.nextBlocks, &nextInline}} {
		for _, block := range side.blocks {
			for _, child := range block.Children {
				if isInlineNodeType(child.Type) {
					*side.into = append(*side.into, child)
				}
			}
		}
	}
	for _, held := range liveInline {
		for _, uploaded := range nextInline {
			if want := ref.sameClass(held, uploaded); sameCode(held, uploaded) != want {
				fail("classes", "inline %s %q and %s %q: the code's classes say %t, the reference's %t", held.Type, held.Text, uploaded.Type, uploaded.Text, !want, want)
				return
			}
		}
	}
	for _, held := range ref.liveBlocks {
		for _, uploaded := range ref.nextBlocks {
			same, unchanged := ref.sameClass(held, uploaded), unchangedNode(uploaded, held)
			if same == unchanged || unchanged && alignGenOnlyLiveIDTerms(ref, held, uploaded) {
				continue
			}
			fail("classes and unchangedNode", "live %s and uploaded %s: one class %t, unchangedNode %t", ref.path[held], ref.path[uploaded], same, unchanged)
			return
		}
	}
}

// alignGenOnlyLiveIDTerms reports whether live and next differ only where a typed node of live
// has an id term, its id named elsewhere in the upload, and next's names none.
func alignGenOnlyLiveIDTerms(ref *alignRef, live, next *Node) bool {
	if !equalNode(next, live, unchangedContentAttrs) {
		return false
	}
	differs := false
	var walk func(held, uploaded *Node) bool
	walk = func(held, uploaded *Node) bool {
		if ref.term[held] != ref.term[uploaded] {
			if ref.term[held] == "" || ref.term[uploaded] != "" {
				return false
			}
			differs = true
		}
		for index := range held.Children {
			if !walk(held.Children[index], uploaded.Children[index]) {
				return false
			}
		}
		return true
	}
	return walk(live, next) && differs
}
