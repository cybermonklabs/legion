package pmdoc

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
)

// A heading weighs four elements, its block and its text, so a document of 16,384 headings weighs
// the limit exactly and is read, and one heading more is refused, naming the line that passes it.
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

// A line ending in a hard break weighs four elements, its text and the break, written as two
// spaces or a backslash, and the paragraph's last line, which ends in no break, weighs one with the
// paragraph's three: 16,384 lines weigh the limit exactly and are read, and one line more is
// refused, naming the line that passes it.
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

// A caller's mebibyte of any shape that makes elements by the byte is refused before a document is
// built of it: the engine weighs the syntax tree it parsed and refuses there, for every reader of
// caller markdown, so the refusal allocates little here, where goldmark's reading of `)_` whole
// took 2.6 GB. Each refusal logs the CPU time it took.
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
		// Escaped syntax, which weighed four elements before an escape weighed one, while the
		// parse that read it whole allocated 330 to 720 MiB (escapeWeight).
		{`\~a`, fill(`\~a`), ErrTooManyElements},
		{`)\_`, fill(`)\_`), ErrTooManyElements},
		{`\)\_`, fill(`\)\_`), ErrTooManyElements},
		{`\[a`, fill(`\[a`), ErrTooManyElements},
		{"&#95;a", fill("&#95;a"), ErrTooManyElements},
		// Nested past the inline bound too, which refuses it first (nestingRefusal).
		{"262,140 nested marks", run + "x" + run, ErrSchema},
	} {
		for _, reader := range []struct {
			name  string
			parse func(string, *WriteBudget) error
		}{
			{"document", func(markdown string, budget *WriteBudget) error {
				_, err := parseForWrite(markdown, nil, budget)
				return err
			}},
			{"fragment", func(markdown string, budget *WriteBudget) error {
				_, err := ParseFragment(markdown, false, budget)
				return err
			}},
		} {
			t.Run(shape.name+"/"+reader.name, func(t *testing.T) {
				budget := NewWriteBudget()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				var err error
				cpu := cputest.OnThread(func() { err = reader.parse(shape.markdown, budget) })
				runtime.ReadMemStats(&after)
				t.Logf("refusing a mebibyte of %s took %v of CPU", shape.name, cpu.Round(time.Millisecond))
				if !errors.Is(err, shape.want) {
					t.Fatalf("a mebibyte of %s: %v, want %v", shape.name, err, shape.want)
				}
				// The engine refuses on the syntax tree, before it builds the document, so this
				// package builds no tree of the markdown: the refusal allocates the request and
				// little else here.
				if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 160<<20 {
					t.Errorf("refusing a mebibyte of %s allocated %d MiB, want at most 160 MiB", shape.name, allocated>>20)
				}
				// A refused write is charged past its limit, so nothing after it in the same write
				// is read.
				if shape.want == ErrTooManyElements && budget.elements.made <= budget.elements.limit {
					t.Errorf("refusing a mebibyte of %s left the write %d elements, within its limit of %d", shape.name, budget.elements.made, budget.elements.limit)
				}
			})
		}
	}
	if _, err := ParseInline(fill(")_"), NewWriteBudget()); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("inline markdown of a mebibyte of )_: %v, want ErrTooManyElements", err)
	}
}

// One write's markdown spends one budget, however many operations carry it: two fragments and an
// inline replacement that each fit the limit alone are refused together once they pass it.
func TestAWritesFragmentsShareOneElementBudget(t *testing.T) {
	t.Parallel()
	half := strings.Repeat("# a\n", MaxDocumentElements/4/2)
	budget := NewWriteBudget()
	if _, err := ParseFragment(half, false, budget); err != nil {
		t.Fatalf("the first half: %v", err)
	}
	if _, err := ParseInline(strings.Repeat("a ", 100), budget); err != nil {
		t.Fatalf("an inline replacement beside it: %v", err)
	}
	if _, err := ParseFragment(half, false, budget); !errors.Is(err, ErrTooManyElements) {
		t.Fatalf("the second half: %v, want ErrTooManyElements", err)
	}
}

// A read-back parses a rendering the server wrote of a document it already holds, so it counts no
// elements: a mebibyte of `a_`, which a caller's write may not make, reads back whole.
func TestAReadBackCountsNoElements(t *testing.T) {
	t.Parallel()
	if _, err := ParseRendering(strings.Repeat("a_", 1<<19)); err != nil {
		t.Fatalf("read back a mebibyte of a_: %v", err)
	}
}

// MeasureDocument counts a document as an upload's parse does: for each shape, the most units an
// upload takes measure within the element limit, and one unit more measures past it. Front matter
// is counted by neither, so it and 16,384 headings fit, as the headings alone do.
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
			// Measure a few units to estimate the fixed cost and the cost per
			// repeat. Only upload refusals decide the bracket and the boundary.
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

// A refusal at the guard names the line goldmark stopped reading at as that, never as where the
// weight passed the limit, which a tree the guard left unbuilt cannot tell. A mebibyte of lines of
// one character each passes the limit on its 65,534th line, a paragraph weighing three and each line
// one, and the guard stops reading its blocks on line 131,073; 70,000 such lines it stops reading in
// their inline syntax, on line 61,074, ahead of the 65,534th, where their weight passes the limit.
func TestARefusalAtTheGuardSaysWhereReadingStopped(t *testing.T) {
	t.Parallel()
	for lines, stopped := range map[int]int{1 << 19: 131_073, 70_000: 61_074} {
		_, err := ParseForWrite(strings.Repeat("a\n", lines), nil)
		if want := fmt.Sprintf("more than 65536 elements, too many to read past line %d;", stopped); !errors.Is(err, ErrTooManyElements) || !strings.Contains(err.Error(), want) {
			t.Errorf("%d one-character lines: %v, want a refusal saying %q", lines, err, want)
		}
	}
}

// A write's elements are weighed before the schema holds its markdown. A block or typed block
// nested past its bound ahead of a long list keeps its nesting refusal. Otherwise the parse stops
// in the list once what it has made passes twice the limit, whatever nesting stands before or after
// the list, and the refusal names the line it stopped reading at. Past the limit without a list, a
// typed block the schema does not know is refused for the elements, naming the line that passes the
// limit; within the limit it keeps its schema refusal.
func TestAWritesElementsAreWeighedBeforeTheSchemaHoldsIt(t *testing.T) {
	t.Parallel()
	inline := strings.Repeat("**", 101) + "x" + strings.Repeat("**", 101)
	lists := strings.Repeat("- a\n", 70_000)
	headings := strings.Repeat("# a\n", 22_000)
	blocks := strings.Repeat("> ", 101) + "x\n"
	typed := strings.Repeat(":::callout{}\n", 33) + "x\n" + strings.Repeat(":::\n", 33)
	unknown := ":::nothing{}\nx\n:::\n"
	for _, write := range []struct {
		name, markdown string
		want           error
		says           string
	}{
		// The list's first item makes three nodes, the list among them, and each later item two,
		// so the parse stops on the list's 65,536th item.
		{"inline nesting before a list", inline + "\n\n" + lists, ErrTooManyElements, "too many to read past line 65538;"},
		{"inline nesting after a list", lists + "\n\n" + inline, ErrTooManyElements, "too many to read past line 65536;"},
		{"block nesting before a list", blocks + "\n" + lists, ErrSchema, "line 1 opens a block inside 100 blocks"},
		{"block nesting after a list", lists + "\n" + blocks, ErrTooManyElements, "too many to read past line 65536;"},
		{"typed nesting before a list", typed + "\n" + lists, ErrSchema, "line 33 opens a typed block inside 32 typed blocks"},
		{"typed nesting after a list", lists + "\n" + typed, ErrTooManyElements, "too many to read past line 65536;"},
		// The typed block weighs seven elements and each heading four.
		{"an unknown typed block before headings", unknown + "\n" + headings, ErrTooManyElements, "passing that at line 16387;"},
		{"an unknown typed block after headings", headings + "\n" + unknown, ErrTooManyElements, "passing that at line 16385;"},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseForWrite(write.markdown, nil)
			if !errors.Is(err, write.want) || !strings.Contains(err.Error(), write.says) {
				t.Fatalf("%v, want %v saying %q", err, write.want, write.says)
			}
		})
	}
	if _, err := ParseForWrite(unknown+"\n"+strings.Repeat("# a\n", 100), nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `unknown typed block "nothing"`) {
		t.Fatalf("an unknown typed block within the limit: %v, want its schema refusal", err)
	}
}

// A bare-row insert is parsed under a header the server writes at the table's width, which is not
// the caller's markdown: it charges the write nothing, so a row costs its own weight - the row, its
// cells and their text - and a refusal names a line of the caller's markdown, never the header's.
func TestATableRowInsertIsChargedItsRowsAlone(t *testing.T) {
	t.Parallel()
	width := 100
	table := strings.Repeat("| h ", width) + "|\n" + strings.Repeat("| - ", width) + "|\n| A10 " + strings.Repeat("| x ", width-1) + "|\n"
	doc, err := Parse(table)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := FindQuote(doc, "A10", nil, nil)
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

// An escape weighs an element as the syntax it spells does: the document and its paragraph weigh
// four, so 32,766 units of `\)\_`, two escapes each, weigh the limit exactly and are read, one unit
// more is refused, and MeasureDocument counts the same. A backslash inside a code span is no
// escape, and the text a plain-text write sends is weighed before it is made into markdown: an
// element for each character its markdown escapes or reads as syntax, two for each line feed.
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

// A piece of inline HTML weighs two elements: the paragraph weighs three, and each `<b>a</b>` five,
// its two tags and its text, so 13,106 spans weigh 65,533 and are read, 13,107 weigh 65,538 and are
// refused, and MeasureDocument counts the same.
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

// Markdown an upload's parse refuses for its tables' padding measures past the limit rather than as
// the paragraph the refused table is left as: a 101-column header over 200 one-cell rows, which
// would pad 20,000 cells, measured 407 elements, where it weighs 82,111 written whole.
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

// A document that starts with a byte order mark measures the elements of the document without
// it, as the upload's parse reads it past the mark: front matter behind the mark weighs nothing,
// and the blocks behind it weigh what they weigh at the start. Its bytes are its own, the mark's
// three among them. A second mark is text, so the front matter behind two marks is a heading and
// its text, which weigh more.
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

// Every node the Proof tree makes is an element of the live document or a text in one, and costs
// the server memory in each stage of a write and in every load of the document it stores. An
// element costs about what two inline nodes do: a hard line break, a piece of inline HTML, an
// image and a footnote reference each once weighed one, and the heaviest document of each the
// limit admitted held 257 to 383 MiB above idle to store, past the 256 MiB one request may hold.
// So the markdown that makes each node type of the schema weighs at least two elements for each
// element it makes and one for each text, in the cheapest spellings of it below, an empty
// container's included, and a node type the schema gains fails this test until it is given a
// spelling and a weight. The document and its front matter, one a document, are not spelled.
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
			// measure is what units of the spelling weigh, the elements and texts their tree
			// holds, and how many of its nodes are of the type spelled.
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
