package pmdoc

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestAWriteAtTheElementLimitIsReadAndOneElementMoreIsRefused(t *testing.T) {
	t.Parallel()
	headings := MaxDocumentElements / 4
	if _, err := ParseForWrite(strings.Repeat("# a\n", headings), nil); err != nil {
		t.Fatalf("%d headings, %d elements: %v, want them read", headings, MaxDocumentElements, err)
	}
	_, err := ParseForWrite(strings.Repeat("# a\n", headings+1), nil)
	if !errors.Is(err, ErrTooManyElements) || errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "more than 65536 elements, passing that at line 16385") {
		t.Fatalf("%d headings: %v, want ErrTooManyElements naming the limit and line %d", headings+1, err, headings+1)
	}
}

func TestHardBreaksWeighAsTheirTextAndABlock(t *testing.T) {
	t.Parallel()
	lines := MaxDocumentElements / 4
	for _, line := range []string{"a  \n", "a\\\n"} {
		if _, err := ParseForWrite(strings.Repeat(line, lines), nil); err != nil {
			t.Fatalf("%d lines of %q, %d elements: %v, want them read", lines, line, MaxDocumentElements, err)
		}
		_, err := ParseForWrite(strings.Repeat(line, lines+1), nil)
		if !errors.Is(err, ErrTooManyElements) || !strings.Contains(err.Error(), fmt.Sprintf("passing that at line %d", lines)) {
			t.Fatalf("%d lines of %q: %v, want ErrTooManyElements naming line %d", lines+1, line, err, lines)
		}
	}
}

func TestMarkdownPastTheElementLimitIsRefusedBeforeItIsBuilt(t *testing.T) {
	const mebibyte = 1 << 20
	fill := func(unit string) string { return strings.Repeat(unit, mebibyte/len(unit)+1)[:mebibyte] }
	table := "| a | b |\n| - | - |\n" + strings.Repeat("| x | y |\n", mebibyte/10)
	run := strings.Repeat("*", 2*262_140)
	for _, shape := range []struct {
		name, markdown string
		want           error
	}{
		{")_", fill(")_"), ErrTooManyElements},
		{"a_", fill("a_"), ErrTooManyElements},
		{"a_b*", fill("a_b*"), ErrTooManyElements},
		{"[a", fill("[a"), ErrTooManyElements},
		{"a line feed per character", fill("a\n"), ErrTooManyElements},
		{"list items", fill("- a\n"), ErrTooManyElements},
		{"empty list items", fill("-\n"), ErrTooManyElements},
		{"hard breaks", fill("a  \n"), ErrTooManyElements},
		{"headings", fill("# a\n"), ErrTooManyElements},
		{"a two-column table", table, ErrTooManyElements},
		{`\~a`, fill(`\~a`), ErrTooManyElements},
		{`)\_`, fill(`)\_`), ErrTooManyElements},
		{`\)\_`, fill(`\)\_`), ErrTooManyElements},
		{`\[a`, fill(`\[a`), ErrTooManyElements},
		{"&#95;a", fill("&#95;a"), ErrTooManyElements},
		{"262,140 nested marks", run + "x" + run, ErrSchema},
	} {
		for _, reader := range []struct {
			name  string
			parse func(string, *WriteBudget) error
		}{
			{"document", func(markdown string, budget *WriteBudget) error {
				_, _, _, err := parseForWriteHolding(markdown, nil, nil, true, "", dropLeadingMark, budget)
				return err
			}},
			{"fragment", func(markdown string, budget *WriteBudget) error {
				_, err := ParseFragment(markdown, budget)
				return err
			}},
		} {
			t.Run(shape.name+"/"+reader.name, func(t *testing.T) {
				budget := NewWriteBudget()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				err := reader.parse(shape.markdown, budget)
				runtime.ReadMemStats(&after)
				if !errors.Is(err, shape.want) {
					t.Fatalf("a mebibyte of %s: %v, want %v", shape.name, err, shape.want)
				}
				if shape.want != ErrTooManyElements {
					if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 160<<20 {
						t.Errorf("refusing a mebibyte of %s allocated %d MiB, want at most 160 MiB", shape.name, allocated>>20)
					}
					return
				}
				if nodes := budget.elements.nodes; nodes == 0 || nodes > 4*MaxDocumentElements {
					t.Errorf("refusing a mebibyte of %s counted %d nodes, want >0 and at most %d (2x nodeGuard's cap of %d, for slack)", shape.name, nodes, 4*MaxDocumentElements, nodeGuard*MaxDocumentElements)
				}
			})
		}
	}
	if _, err := ParseInline(fill(")_"), NewWriteBudget()); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("inline markdown of a mebibyte of )_: %v, want ErrTooManyElements", err)
	}
}

func TestAWritesFragmentsShareOneElementBudget(t *testing.T) {
	t.Parallel()
	half := strings.Repeat("# a\n", MaxDocumentElements/4/2)
	budget := NewWriteBudget()
	if _, err := ParseFragment(half, budget); err != nil {
		t.Fatalf("the first half: %v", err)
	}
	if _, err := ParseInline(strings.Repeat("a ", 100), budget); err != nil {
		t.Fatalf("an inline replacement beside it: %v", err)
	}
	if _, err := ParseFragment(half, budget); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("the second half: %v, want ErrTooManyElements", err)
	}
}

func TestAReadBackCountsNoElements(t *testing.T) {
	t.Parallel()
	if _, err := ParseRendering(strings.Repeat("a_", 1<<19)); err != nil {
		t.Fatalf("read back a mebibyte of a_: %v", err)
	}
}

func TestMeasureDocumentCountsWhatAnUploadCounts(t *testing.T) {
	t.Parallel()
	repeated := func(unit string) func(int) string {
		return func(units int) string { return strings.Repeat(unit, units) }
	}
	for _, shape := range []struct {
		name  string
		build func(int) string
	}{
		{"headings", repeated("# a\n")},
		{"front matter and headings", func(units int) string { return "---\ntitle: x\n---\n\n" + strings.Repeat("# a\n", units) }},
		{")_", repeated(")_")},
		{"list items", repeated("- a\n")},
		{"hard breaks", repeated("a  \n")},
		{"table rows", func(units int) string { return "| a | b |\n| - | - |\n" + strings.Repeat("| x | y |\n", units) }},
		{"links", repeated("[a](b) ")},
		{"autolinks", repeated("<https://a.example> ")},
		{"images", repeated("![](u)")},
		{"footnote references", func(units int) string { return strings.Repeat("[^a]", units) + "\n\n[^a]: b\n" }},
		{"empty list items", repeated("-\n")},
		{"empty quotes", repeated(">\n\n")},
		{"tables with no body row", repeated("| a |\n| - |\n\n")},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			uploads := func(units int) bool {
				_, err := ParseForWrite(shape.build(units), nil)
				return !errors.Is(err, ErrTooManyElements)
			}
			const sample = 4
			a, b := MeasureDocument(shape.build(sample)), MeasureDocument(shape.build(2*sample))
			if !a.Counted || !b.Counted || b.Elements <= a.Elements {
				t.Fatalf("cannot estimate a repeat's weight from %d and %d units: %+v, %+v", sample, 2*sample, a, b)
			}
			const last = MaxDocumentElements + 1
			guess := max(1, min(last-1, sample+(MaxDocumentElements-a.Elements)*sample/(b.Elements-a.Elements)))
			var low, high int
			if uploads(guess) {
				low = guess
				for step := 1; ; step *= 2 {
					high = min(last, guess+step)
					if !uploads(high) {
						break
					}
					if high == last {
						t.Fatalf("an upload of %d units still fits the element limit", high)
					}
					low = high
				}
			} else {
				high = guess
				for step := 1; ; step *= 2 {
					low = max(1, guess-step)
					if uploads(low) {
						break
					}
					if low == 1 {
						t.Fatal("an upload of one unit exceeds the element limit")
					}
					high = low
				}
			}
			for high-low > 1 {
				if middle := (low + high) / 2; uploads(middle) {
					low = middle
				} else {
					high = middle
				}
			}
			if size := MeasureDocument(shape.build(low)); size.TooHeavy() {
				t.Errorf("%d units, which an upload takes, measure %+v, past the limit", low, size)
			}
			if size := MeasureDocument(shape.build(high)); !size.TooHeavy() {
				t.Errorf("%d units, which an upload refuses, measure %+v, within the limit", high, size)
			}
		})
	}
	if size := MeasureDocument("---\ntitle: x\n---\n\n" + strings.Repeat("# a\n", MaxDocumentElements/4)); !size.Counted || size.Elements != MaxDocumentElements {
		t.Fatalf("front matter and %d headings measure %+v, want the %d elements of the headings alone", MaxDocumentElements/4, size, MaxDocumentElements)
	}
}

func TestARefusalAtTheGuardSaysWhereReadingStopped(t *testing.T) {
	t.Parallel()
	for lines, stopped := range map[int]int{1 << 19: 131_073, 70_000: 61_074} {
		_, err := ParseForWrite(strings.Repeat("a\n", lines), nil)
		if want := fmt.Sprintf("more than 65536 elements, too many to read past line %d;", stopped); !errors.Is(err, ErrTooManyElements) || !strings.Contains(err.Error(), want) {
			t.Errorf("%d one-character lines: %v, want a refusal saying %q", lines, err, want)
		}
	}
}

func TestATableRowInsertIsChargedItsRowsAlone(t *testing.T) {
	t.Parallel()
	width := 100
	table := strings.Repeat("| h ", width) + "|\n" + strings.Repeat("| - ", width) + "|\n| A10 " + strings.Repeat("| x ", width-1) + "|\n"
	doc, err := Parse(table)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := FindQuote(doc, "A10", nil)
	if err != nil {
		t.Fatal(err)
	}
	budget := NewWriteBudget()
	if _, inserted, err := insertTableRows(doc, anchor, "| y |\n", true, budget); err != nil || !inserted {
		t.Fatalf("insert one row: inserted=%v, %v", inserted, err)
	}
	if want := 3 + width*4 + 1; budget.elements.made != want {
		t.Fatalf("one row of %d cells charged %d elements, want %d: the row, its cells and its one text", width, budget.elements.made, want)
	}
	budget = NewWriteBudget()
	budget.elements.made = MaxDocumentElements - 10
	_, _, err = insertTableRows(doc, anchor, "\n| y |\n", true, budget)
	if !errors.Is(err, ErrTooManyElements) || !strings.Contains(err.Error(), "passing that at line 2;") {
		t.Fatalf("a row past what the batch has left: %v, want a refusal at line 2, the row's", err)
	}
}

func TestAnEscapeWeighsAnElement(t *testing.T) {
	t.Parallel()
	units := (MaxDocumentElements - 4) / 2
	if _, err := ParseForWrite(strings.Repeat(`\)\_`, units), nil); err != nil {
		t.Fatalf("%d units of \\)\\_: %v, want them read", units, err)
	}
	if _, err := ParseForWrite(strings.Repeat(`\)\_`, units+1), nil); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("%d units of \\)\\_: %v, want ErrTooManyElements", units+1, err)
	}
	if size := MeasureDocument(strings.Repeat(`\)\_`, units)); !size.Counted || size.Elements != MaxDocumentElements {
		t.Fatalf("%d units of \\)\\_ measure %+v, want %d elements", units, size, MaxDocumentElements)
	}
	if size := MeasureDocument("`" + strings.Repeat(`\_`, 2*MaxDocumentElements) + "`"); !size.Counted || size.Elements > 10 {
		t.Fatalf("a code span of backslashes measures %+v, want a few elements", size)
	}
	if err := NewWriteBudget().RefusePlainText(strings.Repeat(")_", MaxDocumentElements)); err != nil {
		t.Fatalf("plain text of %d underscores: %v, want it taken", MaxDocumentElements, err)
	}
	if err := NewWriteBudget().RefusePlainText(strings.Repeat(")_", MaxDocumentElements/2), strings.Repeat("~a", MaxDocumentElements/2+1)); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("plain text of %d syntax characters: %v, want ErrTooManyElements", MaxDocumentElements+1, err)
	}
	if err := NewWriteBudget().RefusePlainText(strings.Repeat("a\n", MaxDocumentElements/2+1)); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("plain text of %d line feeds: %v, want ErrTooManyElements", MaxDocumentElements/2+1, err)
	}
}

func crowdedPieces(marks, units int) string {
	return "a " + openAnchors(marks) + strings.Repeat("x*y*", units)
}

// mostCrowdedUnits is the most units of crowdedPieces that fit in the limit: the paragraph and its
// first text weigh 4, a tag 2, and a unit its two texts, its emphasis and the marks past the
// eighth on each text, where the emphasis is one mark more.
func mostCrowdedUnits(marks int) int {
	return (MaxDocumentElements - 4 - 2*marks) / (3 + max(0, marks-8) + max(0, marks+1-8))
}

func TestEachMarkPastTheEighthOnAPieceOfAWriteWeighsAnElement(t *testing.T) {
	t.Parallel()
	for _, marks := range []int{0, 7, 8, 9, 99} {
		units := mostCrowdedUnits(marks)
		for _, reader := range openMarkReaders() {
			if reader.name == "table row" || reader.name == "bounded rendering" {
				continue
			}
			if _, err := reader.parse(crowdedPieces(marks, units)); err != nil {
				t.Errorf("%s: %d units under %d marks: %v, want them read", reader.name, units, marks, err)
			}
			if _, err := reader.parse(crowdedPieces(marks, units+1)); !errors.Is(err, ErrTooManyElements) {
				t.Errorf("%s: %d units under %d marks: %v, want ErrTooManyElements", reader.name, units+1, marks, err)
			}
		}
	}
	past := crowdedPieces(99, mostCrowdedUnits(99)+1)
	if _, _, err := parseTableRows("| "+past+" |", 1, nil, NewWriteBudget()); !errors.Is(err, ErrTooManyElements) {
		t.Errorf("a table row under 99 marks: %v, want ErrTooManyElements", err)
	}
	_, err := ParseForWrite("a\n\n"+past, nil)
	if want := "passing that at line 3; "; !errors.Is(err, ErrTooManyElements) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "each mark past 8 on one piece of text 1") {
		t.Errorf("crowded pieces in the second paragraph: %v, want ErrTooManyElements saying %q and the weight", err, want)
	}
}

func TestTheMarksThatAStoredDocumentHoldsWeighNothing(t *testing.T) {
	t.Parallel()
	stored, err := ParseRendering(crowdedPieces(99, 2*mostCrowdedUnits(99)))
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if last := stored.Children[0].Children[len(stored.Children[0].Children)-1]; len(last.Marks) != 100 {
		t.Fatalf("the stored document's last text is under %d marks, want 100", len(last.Marks))
	}
	markdown, err := Render(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseForWrite(markdown, stored); err != nil {
		t.Errorf("the document sent back as it was read: %v, want it taken", err)
	}
	if size := MeasureDocument(markdown); size.TooHeavy() {
		t.Errorf("the document measures %+v, want it under the limit, so an edit can grow it", size)
	}
}

func TestInlineHTMLWeighsTwoElements(t *testing.T) {
	t.Parallel()
	spans := (MaxDocumentElements - 3) / 5
	if _, err := ParseForWrite(strings.Repeat("<b>a</b>", spans), nil); err != nil {
		t.Fatalf("%d spans: %v, want them read", spans, err)
	}
	if _, err := ParseForWrite(strings.Repeat("<b>a</b>", spans+1), nil); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("%d spans: %v, want ErrTooManyElements", spans+1, err)
	}
	if size := MeasureDocument(strings.Repeat("<b>a</b>", spans)); !size.Counted || size.Elements != 3+5*spans {
		t.Fatalf("%d spans measure %+v, want %d elements", spans, size, 3+5*spans)
	}
}

func TestATableThePaddingRefusesMeasuresPastTheLimit(t *testing.T) {
	t.Parallel()
	table := strings.Repeat("| h ", 101) + "|\n" + strings.Repeat("| - ", 101) + "|\n" + strings.Repeat("| x |\n", 200)
	if _, err := ParseForWrite(table, nil); !errors.Is(err, ErrTablePadding) {
		t.Fatalf("the table's upload: %v, want ErrTablePadding", err)
	}
	if size := MeasureDocument(table); !size.TooHeavy() {
		t.Fatalf("the table measures %+v, want it past the limit", size)
	}
}

func TestMeasureDocumentDropsOneLeadingByteOrderMark(t *testing.T) {
	t.Parallel()
	const frontMatter = "---\ntitle: x\n---\n\n# a\n"
	for _, text := range []string{frontMatter, "# a\n\n- [x] b\n\n| h |\n| - |\n| c |\n"} {
		plain := MeasureDocument(text)
		markdown := "\ufeff" + text
		want := DocumentSize{Bytes: len(text) + 3, Elements: plain.Elements, Counted: true}
		if size := MeasureDocument(markdown); !plain.Counted || size != want {
			t.Errorf("MeasureDocument(%q) = %+v, want %+v, the elements of %q (%+v) and the mark's bytes", markdown, size, want, text, plain)
		}
	}
	plain := MeasureDocument(frontMatter)
	twice := "\ufeff\ufeff" + frontMatter
	if size := MeasureDocument(twice); !size.Counted || size.Elements <= plain.Elements || size.Bytes != len(twice) {
		t.Errorf("MeasureDocument(%q) = %+v, want more elements than the %d of %q, the second mark's line no front matter", twice, size, plain.Elements, frontMatter)
	}
}

func TestADocumentWeighsItsBlocksAndTextAndNoMore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		weight         int
	}{
		{"an empty quote", ">\n", 2 * blockWeight},
		{"an empty list item", "-\n", 3 * blockWeight},
		{"a callout holding an empty paragraph", ":::callout{#k}\n:::\n", 2 * blockWeight},
		{"code alone", "```\n" + strings.Repeat("a line of code\n", 200) + "```\n", blockWeight},
		{"a paragraph of text", "a\n", blockWeight + inlineWeight},
		{"a heading of text", "# Title\n", blockWeight + inlineWeight},
		{"a table of text", "| h |\n| --- |\n| c |\n", 3*blockWeight + 2*(tableCellWeight+inlineWeight)},
	} {
		if size := MeasureDocument(row.markdown); !size.Counted || size.Elements != row.weight {
			t.Errorf("%s: the Markdown %q weighs %+v, want %d elements", row.name, row.markdown, size, row.weight)
		}
	}
}

func TestEveryNodeOfTheSchemaWeighsWhatItMakes(t *testing.T) {
	t.Parallel()
	repeated := func(unit string) func(int) string {
		return func(units int) string { return strings.Repeat(unit, units) }
	}
	under := func(head, unit string) func(int) string {
		return func(units int) string { return head + strings.Repeat(unit, units) }
	}
	numbered := func(format string) func(int) string {
		return func(units int) string {
			var markdown strings.Builder
			for index := range units {
				fmt.Fprintf(&markdown, format, index)
			}
			return markdown.String()
		}
	}
	headerOnlyTable := repeated("| a |\n| - |\n\n")
	spellings := map[string][]func(units int) string{
		"paragraph":           {repeated("a\n\n")},
		"heading":             {repeated("#\n"), repeated("# a\n")},
		"blockquote":          {repeated(">\n\n"), repeated("> a\n\n")},
		"bullet_list":         {repeated("-\n*\n")},
		"ordered_list":        {repeated("1.\n1)\n")},
		"list_item":           {repeated("-\n"), repeated("- a\n"), repeated("- # a\n")},
		"code_block":          {repeated("```\n```\n"), repeated("```\na\n```\n")},
		"hr":                  {repeated("***\n")},
		"hardbreak":           {repeated("a  \n"), repeated("a\\\n")},
		"image":               {repeated("![](u)"), repeated("![a](u)"), repeated("[![](u)](v)")},
		"html":                {repeated("<b>"), under("a", "<!---->")},
		"table":               {headerOnlyTable},
		"table_header_row":    {headerOnlyTable},
		"table_header":        {headerOnlyTable, repeated("| | | |\n| - | - | - |\n\n")},
		"table_row":           {under("| a |\n| - |\n", "| |\n")},
		"table_cell":          {under("| a | b | c | d |\n| - | - | - | - |\n", "| | | | |\n"), under("| a | b |\n| - | - |\n", "| x | y |\n")},
		"footnote_definition": {numbered("[^%d]:\n"), numbered("[^%d]: a\n")},
		"footnote_reference":  {func(units int) string { return strings.Repeat("[^a]", units) + "\n\n[^a]: b\n" }},
		"text":                {repeated("a*b*"), repeated(")_")},
		"callout":             {repeated(":::callout{}\n:::\n\n"), repeated(":::callout{}\na\n:::\n\n")},
		"ask":                 {numbered(":::ask{#ask-%d}\n:::\n\n"), numbered(":::ask{#ask-%d}\nq\n:::\n\n")},
		"requirement":         {repeated(":::requirement{}\n:::\n\n"), repeated(":::requirement{}\nr\n:::\n\n")},
		"plan_task":           {repeated(":::plan_task{}\n:::\n\n"), repeated(":::plan_task{}\nt\n:::\n\n")},
		"plan_role":           {repeated(":::plan_role{}\n:::\n\n"), repeated(":::plan_role{}\np\n:::\n\n")},
		"check":               {repeated(":::check{}\n:::\n\n"), repeated(":::check{}\nc\n:::\n\n")},
		"decision":            {repeated(":::decision{}\n:::\n\n"), repeated(":::decision{}\nd\n:::\n\n")},
		"reading":             {repeated("::::decision{}\nd\n\n:::reading{}\nr\n:::\n::::\n\n")},
		"component":           {repeated(":::component{}\n:::\n\n"), repeated(":::component{}\nc\n:::\n\n")},
		"conclusion":          {repeated(":::conclusion{}\n:::\n\n"), repeated(":::conclusion{}\nc\n:::\n\n")},
	}
	oneADocument := map[string]bool{"doc": true, "frontmatter": true}
	types := typedBlockNames()
	for typeName := range active.Load().nodes {
		types = append(types, typeName)
	}
	for typeName := range oneADocument {
		if !active.Load().nodes[typeName] {
			t.Errorf("%s is no node type of the schema", typeName)
		}
	}
	for _, typeName := range types {
		if oneADocument[typeName] {
			continue
		}
		if len(spellings[typeName]) == 0 {
			t.Errorf("the schema's node type %s has no spelling here: give it its cheapest markdown, and weigh the elements it makes", typeName)
		}
		for index, spelling := range spellings[typeName] {
			measure := func(units int) (weight, elements, texts, spelled int) {
				markdown := spelling(units)
				size := MeasureDocument(markdown)
				if !size.Counted {
					t.Fatalf("%s spelling %d: %d units measure %+v, want them counted", typeName, index, units, size)
				}
				tree, err := Parse(markdown)
				if err != nil {
					t.Fatalf("%s spelling %d: parse %d units: %v", typeName, index, units, err)
				}
				Walk(tree, func(node *Node) bool {
					if node.Type == "text" {
						texts++
					} else {
						elements++
					}
					if node.Type == typeName {
						spelled++
					}
					return true
				})
				return size.Elements, elements, texts, spelled
			}
			weight, elements, texts, spelled := measure(64)
			moreWeight, moreElements, moreTexts, moreSpelled := measure(128)
			weight, elements, texts, spelled = moreWeight-weight, moreElements-elements, moreTexts-texts, moreSpelled-spelled
			if spelled < 64 {
				t.Errorf("%s spelling %d: 64 units more make %d more %s nodes, want one a unit at least", typeName, index, spelled, typeName)
			}
			if cost := 2*elements + texts; weight < cost {
				t.Errorf("%s spelling %d: 64 units weigh %d elements, and make %d elements and %d texts, which weigh %d", typeName, index, weight, elements, texts, cost)
			}
		}
	}
}

func BenchmarkWalk(b *testing.B) {
	const nodes = 1 + 2*1024
	tree := &Node{Type: "doc"}
	for range 1024 {
		tree.Children = append(tree.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}}})
	}
	visited := 0
	b.ResetTimer()
	for range b.N {
		Walk(tree, func(*Node) bool {
			visited++
			return true
		})
	}
	b.ReportMetric(float64(visited)/float64(b.N*nodes), "visits/node")
}
