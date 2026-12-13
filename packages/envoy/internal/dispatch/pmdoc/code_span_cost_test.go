package pmdoc

// The timed leaf uses Render only, so the identical file also builds at the comparison commit.
// Head-only work-count and readback assertions live in code_span_budget_test.go.

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
)

type codeSpanCostDocument struct {
	tree                     *Node
	lines, codeBytes, budget int
	name                     string
}

func codeSpanCostTemplate(place string) string {
	switch place {
	case "top":
		return "x `probe`\n"
	case "quote":
		return "> x `probe`\n"
	case "item":
		return "1. x `probe`\n"
	case "footnote":
		return "x[^1]\n\n[^1]: x `probe`\n"
	case "typed-quote":
		// A typed block in a quote: each later line Go writes with no prefix stands behind less
		// than the typed block's prefix, so it changes the paragraph with no read back.
		return "> :::callout{#block-1 kind=\"note\" title=\"T\"}\n> x `probe`\n> :::\n"
	case "typed-list-quote":
		return "> 1. :::callout{#block-1 kind=\"note\" title=\"T\"}\n>    x `probe`\n>    :::\n"
	default:
		panic("unknown code span cost place: " + place)
	}
}

// codeSpanCostValue builds the most complete lines in budget. The generated lines have at most
// one ASCII space of indentation, so neither a list item nor a footnote takes an indentation
// prefix on later lines. The first line's container syntax is charged by codeSpanCostInput.
//
// A shape ending in "+html50" is that shape with every fiftieth later line led by an HTML tag.
// Each such line is counted with 5 bytes more, the most prefix a typed place can write before a
// line, so the document stays within its budget. many-writings, built from fewer than 50 lines,
// has no such line.
func codeSpanCostValue(shape, ending string, budget int) (string, int) {
	shape, periodic := strings.CutSuffix(shape, "+html50")
	line := func(n int) string {
		switch shape {
		case "list":
			return "- a"
		case "distinct":
			return "- a" + strconv.Itoa(n)
		case "space-list":
			return " - a" + strconv.Itoa(n)
		case "ordered":
			return "1. a" + strconv.Itoa(n)
		case "quotes":
			return "> a" + strconv.Itoa(n)
		case "heading":
			return "# a" + strconv.Itoa(n)
		case "nbsp-directive":
			return "\u00a0::x" + strconv.Itoa(n)
		case "directive":
			return ":x{a" + strconv.Itoa(n) + "}"
		case "setext":
			if n%2 == 0 {
				return "x"
			}
			return "="
		case "table":
			if n%2 == 0 {
				return "| a | b |"
			}
			return "|-|-|"
		case "html":
			return "<b>a" + strconv.Itoa(n)
		case "thematic":
			return "---"
		case "pipe-rows":
			return "- " + strings.Repeat("|-", 150)
		default:
			panic("unknown code span cost shape: " + shape)
		}
	}
	var b strings.Builder
	count, tagPrefixes := 0, 0
	add := func(s string) bool {
		extra := 0
		if periodic && count > 0 && count%50 == 0 {
			s, extra = "<b>"+s, 5
		}
		width := len(s) + extra
		if count > 0 {
			width += len(ending)
		}
		if b.Len()+tagPrefixes+width > budget {
			return false
		}
		if count > 0 {
			b.WriteString(ending)
		}
		b.WriteString(s)
		count++
		tagPrefixes += extra
		return true
	}
	if shape == "many-writings" {
		parts := []string{"q", "a|b"}
		size, columns := len("q")+len(ending)+len("a|b")+len(ending)+len("z"), 2
		for {
			delim := strings.Repeat("-|", columns-1) + "-"
			if size+len(ending)+len(delim) > budget {
				break
			}
			parts = append(parts, delim)
			size += len(ending) + len(delim)
			columns = 2*columns - 1
		}
		parts[len(parts)-1] += strings.Repeat("-", budget-size)
		parts = append(parts, "z")
		return strings.Join(parts, ending), len(parts)
	}
	if strings.HasPrefix(shape, "long-") {
		parts := strings.Split(shape, "-")
		width, _ := strconv.Atoi(parts[2])
		lead := map[string]string{"hash": "# ", "quote": "> ", "list": "- "}[parts[1]]
		s := lead + strings.Repeat("a", width-len(lead))
		for add(s) {
		}
		return b.String(), count
	}
	if shape == "tags-then-joins" {
		// The first fiftieth of the budget is lines of one HTML tag, which Go writes behind the
		// containers' prefix and reads back, so the reads reach B; the rest is lines that change
		// the paragraph with no read back in a typed block. A pass decides from the last line
		// back, so it walks every one of those lines before the reads reach B. Each tag line is
		// counted with 5 bytes more, the most prefix the typed places write before it.
		for b.Len()+len(ending)+len("<b>") <= budget/50 {
			if !add("<b>") {
				break
			}
		}
		reserve := 5 * count
		for n := 0; b.Len()+len(ending)+1+reserve <= budget; n++ {
			if !add([]string{"=", "x"}[n%2]) {
				break
			}
		}
		return b.String(), count
	}
	if shape == "tag-then-joins" || shape == "tags-between-joins" {
		// A line Go reads back, one HTML tag, which it writes behind the containers' prefix, runs
		// on into lines that change the paragraph with no read back in a typed block: once, as the
		// first later line, before all the rest of the budget (tag-then-joins), or before each run
		// of 1,000 such lines (tags-between-joins). Each tag line is counted with 5 bytes more, the
		// most prefix the typed places write before it.
		reserve := 0
		for n := 0; ; n++ {
			s, extra := []string{"=", "x"}[n%2], 0
			if n == 1 || shape == "tags-between-joins" && n%1001 == 1 {
				s, extra = "<b>", 5
			}
			if b.Len()+len(ending)+len(s)+reserve+extra > budget {
				break
			}
			if !add(s) {
				break
			}
			reserve += extra
		}
		return b.String(), count
	}
	if shape == "mixed" {
		for n := 0; ; n++ {
			s := "# a" + strconv.Itoa(n)
			if n%30 == 0 {
				s = "> " + strings.Repeat("a", 4000)
			}
			if !add(s) {
				break
			}
		}
		return b.String(), count
	}
	if shape == "wide-header" {
		add(strings.Repeat("|", 300000*budget/(1<<20)))
		for add("- |-|-|") {
		}
		return b.String(), count
	}
	if shape == "punctuation" {
		alphabet := "-=*_|:#>+~"
		for length := 1; ; length++ {
			digits := make([]int, length)
			for {
				s := make([]byte, length)
				for i, d := range digits {
					s[i] = alphabet[d]
				}
				if !add(string(s)) {
					return b.String(), count
				}
				at := length - 1
				for at >= 0 && digits[at]+1 == len(alphabet) {
					digits[at] = 0
					at--
				}
				if at < 0 {
					break
				}
				digits[at]++
			}
		}
	}
	for n := 1; add(line(n)); n++ {
	}
	return b.String(), count
}

func codeSpanCostInput(t *testing.T, shape, place string, crlf bool, budget int) codeSpanCostDocument {
	t.Helper()
	if shape == "paragraphs" {
		// Many paragraphs, each written again once, so that the units of writings reach W before
		// the units of reads reach B: each code span opens its line after a hard break, which keeps
		// each probe's lines short, and the text before the break fills the byte budget. 6,000
		// paragraphs pass W one unit each and stay within the element cap.
		count := max(1, 6000*budget/(1<<20))
		extra := budget - (count*len("x \\\n`a\n- b`\n\n") - 1)
		doc := &Node{Type: "doc"}
		for n := range count {
			padding := extra / count
			if n < extra%count {
				padding++
			}
			doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "x " + strings.Repeat("p", padding)},
				{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				{Type: "text", Text: "a\n- b", Marks: []Mark{{Type: "inlineCode"}}},
			}})
		}
		return codeSpanCostDocument{doc, count * 3, count * len("a\n- b"), budget, shape + "/top"}
	}
	if form, ok := strings.CutPrefix(shape, "readback-"); ok {
		return codeSpanReadbackInput(t, form, budget)
	}
	template := codeSpanCostTemplate(place)
	ending := "\n"
	if crlf {
		ending = "\r\n"
	}
	value, lines := codeSpanCostValue(shape, ending, budget-(len(template)-len("probe")))
	if strings.HasPrefix(place, "typed-") {
		doc, err := Parse(template)
		if err != nil {
			t.Fatal(err)
		}
		spans := 0
		Walk(doc, func(n *Node) bool {
			if HasMark(n, "inlineCode") && n.Text == "probe" {
				n.Text = value
				spans++
			}
			return true
		})
		if spans != 1 {
			t.Fatalf("%s holds %d code spans", place, spans)
		}
		return codeSpanCostDocument{doc, lines, len(value), budget, fmt.Sprintf("%s/%s/crlf=%v", shape, place, crlf)}
	}
	p := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x "}, {Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}}}
	doc := &Node{Type: "doc"}
	switch place {
	case "top":
		doc.Children = []*Node{p}
	case "quote":
		doc.Children = []*Node{{Type: "blockquote", Children: []*Node{p}}}
	case "item":
		item := &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Null[bool](), Spread: Some(false)}}, Children: []*Node{p}}
		doc.Children = []*Node{{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{item}}}
	case "footnote":
		doc.Children = []*Node{
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}}}},
			{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}, Children: []*Node{p}},
		}
	}
	return codeSpanCostDocument{doc, lines, len(value), budget, fmt.Sprintf("%s/%s/crlf=%v", shape, place, crlf)}
}

// codeSpanReadbackInput is a document whose text Go reads back when it writes it, so that each
// writing of its run costs a search of the text's spellings: form is the text, `url` (`http://a.b
// @c ` repeated), `bold` (pairs of bold `!` and italic `😀`), `tilde` (`~a~ *b* _c_ ` repeated,
// only in a quote) or `plain` (`x pppppppppppp` repeated, which is read back for nothing, the
// control), a hyphen, and the arrangement:
//   - 200, 400 or 700 paragraphs, or the most that fit budget (budget), each of that text and a code
//     span whose later lines are led by `# `, so that the read bound is reached in an early
//     paragraph and the safe rule writes every later run again;
//   - writings: short paragraphs, each of that text, a hard break and a code span whose second
//     line opens a list item, so that each run is written again once and the writings reach W
//     before the reads reach B;
//   - paragraph: one paragraph of 560,000 bytes of that text and a code span of 60,000 line endings,
//     alternate lines `# a` and `c`, whose first decision pass reaches B, so that the run is written
//     once more by the safe rule (no bold form);
//   - rewrites: one paragraph of 560,000 bytes of that text, a hard break, which keeps its line out
//     of every read, and a code span of 60,000 line endings, 3,000 blocks of 19 lines `c`, led by a
//     letter, which needs no read, and one line `# a`, so that the first decision pass reads the
//     `#` lines alone and the run is written again whole, by the decision and the restore's
//     tries, until W is spent (no bold form);
//   - quote: the most paragraphs that fit budget in one quote, each of about 980 bytes of that text
//     and a code span of 8 later lines `> a`, which a reader of the run reads without their `> `
//     (codeLinesReadShort), so that no writing of the run as first written reads back (no bold
//     form).
//
// Each document's markdown is counted from what Go writes of it: its text as it is, `~a~ *b* _c_ `
// as `&#126;a&#126; \*b\* \_c\_ `, each code line ending, joined or not, in one byte, and two
// bytes between paragraphs, three in a quote.
func codeSpanReadbackInput(t *testing.T, form string, budget int) codeSpanCostDocument {
	t.Helper()
	kind, arrangement, ok := strings.Cut(form, "-")
	if !ok {
		t.Fatalf("readback shape %q has no arrangement", form)
	}
	text := func(bytes int) []*Node {
		switch kind {
		case "url":
			return []*Node{{Type: "text", Text: strings.Repeat("http://a.b @c ", bytes/14)}}
		case "bold":
			var nodes []*Node
			for range bytes / 11 {
				nodes = append(nodes, &Node{Type: "text", Text: "!", Marks: []Mark{{Type: "strong"}}}, &Node{Type: "text", Text: "😀", Marks: []Mark{{Type: "emphasis"}}})
			}
			return nodes
		case "tilde":
			return []*Node{{Type: "text", Text: strings.Repeat("~a~ *b* _c_ ", bytes/12)}}
		case "plain":
			return []*Node{{Type: "text", Text: strings.Repeat("x pppppppppppp", bytes/14)}}
		}
		t.Fatalf("readback shape %q has no text %q", form, kind)
		return nil
	}
	textBytes := func(units int) int {
		switch kind {
		case "bold":
			return units * 11
		case "tilde":
			return units * 12
		}
		return units * 14
	}
	code := func(repeats int) *Node {
		return &Node{Type: "text", Text: "b" + strings.Repeat("\n# a\nc", repeats), Marks: []Mark{{Type: "inlineCode"}}}
	}
	doc := &Node{Type: "doc"}
	switch arrangement {
	case "paragraph", "rewrites":
		if kind == "bold" {
			t.Fatalf("readback shape %q has no paragraph of bold text", form)
		}
		nodes, value := append(text(560000), &Node{Type: "text", Text: " "}), "b"+strings.Repeat("\n# a\nc", 30000)
		if arrangement == "rewrites" {
			nodes = append(text(560000), &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
			value = "b" + strings.Repeat(strings.Repeat("\nc", 19)+"\n# a", 3000)
		}
		doc.Children = []*Node{{Type: "paragraph", Children: append(nodes, &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}})}}
		return codeSpanCostDocument{doc, 60001, len(value), budget, "readback-" + form + "/top"}
	case "quote":
		if kind == "bold" {
			t.Fatalf("readback shape %q has no quote of bold text", form)
		}
		units, written := 70, 14
		if kind == "tilde" {
			units, written = 81, 26
		}
		value := "b" + strings.Repeat("\n> a", 8)
		each := len("> ") + units*written + len(" `") + len(value) + len("`") + len("\n>\n")
		quote := &Node{Type: "blockquote"}
		for range (budget + 1) / each {
			quote.Children = append(quote.Children, &Node{Type: "paragraph", Children: append(text(textBytes(units)),
				&Node{Type: "text", Text: " "}, &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}})})
		}
		doc.Children = []*Node{quote}
		count := len(quote.Children)
		return codeSpanCostDocument{doc, count * 9, count * len(value), budget, "readback-" + form + "/top"}
	case "writings":
		// 196 bytes of text a paragraph, as `paragraphs` pads its text, keep each run below one
		// writing unit's bytes, so that about 5,000 paragraphs pass W.
		units := 14
		if kind == "bold" {
			units = 18
		}
		each := textBytes(units) + len("\\\n`a\n- b`") + 2
		count := (budget + 1) / each
		for range count {
			doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: append(text(textBytes(units)),
				&Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				&Node{Type: "text", Text: "a\n- b", Marks: []Mark{{Type: "inlineCode"}}})})
		}
		return codeSpanCostDocument{doc, count * 3, count * len("a\n- b"), budget, "readback-" + form + "/top"}
	}
	// Each arrangement's paragraphs, repeats of the text and repeats of the code's two lines: 200,
	// 64 and 15; 400, 70 and 8; 700, 72 and 4; at the budget, the 400 paragraphs' paragraph.
	counts := map[string][3]int{"200": {200, 64, 15}, "400": {400, 70, 8}, "700": {700, 72, 4}, "budget": {0, 70, 8}}
	row, ok := counts[arrangement]
	if !ok {
		t.Fatalf("readback shape %q has no arrangement %q", form, arrangement)
	}
	units := row[1]
	if kind == "bold" {
		units += 10
	}
	each := textBytes(units) + len(" `b`") + 6*row[2] + 2
	count := (budget + 1) / each
	if row[0] > 0 {
		count = min(count, row[0])
	}
	for range count {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: append(text(textBytes(units)), &Node{Type: "text", Text: " "}, code(row[2]))})
	}
	return codeSpanCostDocument{doc, count * (2*row[2] + 1), count * (1 + 6*row[2]), budget, "readback-" + form + "/top"}
}

// TestCodeSpanCostSample is the fresh-process leaf used for both commits' measurements. The
// parent supplies one document per process; no preceding render warms this process's caches.
func TestCodeSpanCostSample(t *testing.T) {
	// Not parallel: measures process CPU time for the first Render in this process.
	shape := os.Getenv("PMDOC_COST_SHAPE")
	if shape == "" {
		t.Skip("measurement child; requires PMDOC_COST_SHAPE")
	}
	place := os.Getenv("PMDOC_COST_PLACE")
	if place == "" {
		place = "top"
	}
	budget := 1 << 20
	if os.Getenv("PMDOC_COST_HALF") == "1" {
		budget /= 2
	}
	input := codeSpanCostInput(t, shape, place, os.Getenv("PMDOC_COST_CRLF") == "1", budget)
	cpu := cputest.Process()
	start := time.Now()
	markdown, err := Render(input.tree)
	wall := time.Since(start)
	cpu = cputest.Process() - cpu
	if err != nil {
		t.Fatal(err)
	}
	if len(markdown) > budget {
		t.Fatalf("%s: %d bytes exceed budget %d", input.name, len(markdown), budget)
	}
	t.Logf("gVisor shape=%s budget=%d lines=%d code_bytes=%d markdown_bytes=%d wall_ns=%d cpu_ns=%d", input.name, budget, input.lines, input.codeBytes, len(markdown), wall.Nanoseconds(), cpu.Nanoseconds())
}
