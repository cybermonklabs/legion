package pmdoc

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The oracle compares the bounded probes with probes that read every continuation whole, over two
// generators: lines built to hit each class of long line, and lines of random pieces.
// PMDOC_CODE_ORACLE_CASES and PMDOC_CODE_ORACLE_SEED select larger deterministic chunks, and
// PMDOC_CODE_ORACLE_FAMILY (lines or pieces) one generator.
func TestCodeSpanLongLineOracle(t *testing.T) {
	// Not parallel: the oracle changes codeLineReach for each rendering.
	saved := codeLineReach
	defer func() { codeLineReach = saved }()
	seed, cases := int64(1), 96
	if value := os.Getenv("PMDOC_CODE_ORACLE_SEED"); value != "" {
		var err error
		seed, err = strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	if value := os.Getenv("PMDOC_CODE_ORACLE_CASES"); value != "" {
		var err error
		cases, err = strconv.Atoi(value)
		if err != nil || cases < 1 {
			t.Fatalf("invalid case count %q", value)
		}
	}
	templates := []string{
		"x `probe`\n\nnext\n",
		"> x `probe`\n\nnext\n",
		"1. x `probe`\n\nnext\n",
		"x[^1]\n\n[^1]: x `probe`\n\n    next\n",
		"- [ ] `probe`\n\nnext\n",
		":::callout{#c1 kind=\"note\" title=\"T\"}\nx `probe`\n:::\n\nnext\n",
		"1. > x `probe`\n\nnext\n",
		"`probe`\n\nnext\n",
		"x `probe` after the span\n\nnext\n",
	}
	trees, codes := make([]*Node, len(templates)), make([]*Node, len(templates))
	for index, template := range templates {
		tree, err := Parse(template)
		if err != nil {
			t.Fatal(err)
		}
		trees[index] = tree
		Walk(tree, func(node *Node) bool {
			if node.Type == "text" && node.Text == "probe" {
				codes[index] = node
			}
			return true
		})
		if codes[index] == nil {
			t.Fatalf("no code in %q", template)
		}
	}
	families := []struct {
		name  string
		value func(rng *rand.Rand, sample int) (string, bool)
	}{
		{"lines", func(rng *rand.Rand, sample int) (string, bool) { return codeSpanOracleValue(rng, sample), true }},
		{"pieces", func(rng *rand.Rand, _ int) (string, bool) { return codeSpanPiecesValue(rng) }},
	}
	only := os.Getenv("PMDOC_CODE_ORACLE_FAMILY")
	differences := 0
	for _, family := range families {
		if only != "" && only != family.name {
			continue
		}
		rng := rand.New(rand.NewSource(seed))
		renders, found := 0, 0
		classes := map[int]int{}
		for sample := range cases {
			value, ok := family.value(rng, sample)
			if !ok {
				continue
			}
			for index, tree := range trees {
				codes[index].Text = value
				codeLineReach = saved
				bounded, boundedTree, boundedErr := renderedTree(tree)
				codeLineReach = 1 << 30
				whole, wholeTree, wholeErr := renderedTree(tree)
				renders += 2
				if bounded == whole && fmt.Sprint(boundedErr) == fmt.Sprint(wholeErr) && (boundedTree == nil) == (wholeTree == nil) && (boundedTree == nil || boundedTree.Equal(wholeTree)) {
					continue
				}
				found++
				class := 0
				if family.name == "lines" {
					class = sample % 24
					if sample >= 48 && sample%3 == 2 {
						class = 24
					}
				}
				classes[class]++
				if classes[class] <= 2 {
					at := 0
					for at < len(bounded) && at < len(whole) && bounded[at] == whole[at] {
						at++
					}
					t.Logf("family=%s class=%d seed=%d sample=%d template=%q value=%q\nfirst difference at %d: bounded=%q (%v) whole=%q (%v)", family.name, class, seed, sample, templates[index], value, at, bounded[at:min(at+80, len(bounded))], boundedErr, whole[at:min(at+80, len(whole))], wholeErr)
				}
			}
		}
		t.Logf("family=%s seed=%d cases=%d renders=%d differences=%d classes=%v", family.name, seed, cases, renders, found, classes)
		differences += found
	}
	if differences != 0 {
		t.Fatalf("%d bounded/whole-line differences", differences)
	}
}

// codeSpanPiecesValue joins two to six lines, a third of them 260 to 339 bytes long, each of
// random pieces, of one of `-|: `, of one of `- *=`, or of one piece and then dashes, with a piece
// after one line in five. It reports false for a value holding a blank line, which is written as
// it is.
func codeSpanPiecesValue(rng *rand.Rand) (string, bool) {
	pieces := []string{"-", "--", "---", "|", "|-", "-|", ":", ":-", "-:", "=", "==", "*", "_", " ", "\t", "a", "b", "#", "`", "``", "{", "}", ">", "[^", "]", "]:", ":::", "x{", "\u00a0", "\u2028", "1.", "+", "~~~", "```"}
	lines := make([]string, 2+rng.Intn(5))
	for index := range lines {
		long := rng.Intn(3) == 0
		target := 1 + rng.Intn(6)
		if long {
			target = 260 + rng.Intn(80)
		}
		kind := rng.Intn(4)
		var line strings.Builder
		for line.Len() < target {
			switch kind {
			case 0:
				line.WriteString(pieces[rng.Intn(len(pieces))])
			case 1:
				line.WriteString([]string{"-", "|", " ", ":"}[rng.Intn(4)])
			case 2:
				line.WriteString([]string{"-", " ", "*", "="}[rng.Intn(4)])
			default:
				if line.Len() == 0 {
					line.WriteString(pieces[rng.Intn(len(pieces))])
				}
				line.WriteString("-")
			}
		}
		if rng.Intn(5) == 0 {
			line.WriteString(pieces[rng.Intn(len(pieces))])
		}
		lines[index] = line.String()
	}
	value := strings.Join(lines, "\n")
	return value, !strings.Contains(value, "\n\n")
}

func codeSpanOracleValue(rng *rand.Rand, sample int) string {
	n := 260 + rng.Intn(341)
	if sample >= 26 && sample < 38 {
		depth := []int{0, 1, 3}[(sample-26)/2%3]
		label := "[^" + strings.Repeat("a[", depth)
		tail := "]: text"
		if sample%2 != 0 {
			tail = "] text"
		}
		if sample >= 32 {
			tail = "\\][invalid" + tail
		}
		return "y\n" + label + "\n- " + strings.Repeat("a", n) + tail + "\nz\n``"
	}
	repeat := func(s string) string { return strings.Repeat(s, n/len(s)+1) }
	if sample == 24 {
		return "y\n[^\n- " + strings.Repeat("a", n) + "]: text\nz"
	}
	if sample == 25 {
		return "y\n[^\n- " + strings.Repeat("a", n) + "[bad\n]: text\nz"
	}
	if sample >= 38 && sample < 50 {
		// The thematic break joins the first line ending, so joinOnward reads the long line, run
		// on, as the header of the delimiter row after it.
		head := []string{"|b\\|", "|b\\\\|", "|b\\\\\\|c", "|b|", "|b\\|}", "|b|c"}[(sample-38)%6]
		delimiter := []string{"-|-", "-|-|-"}[(sample-38)/6]
		return strings.Repeat("a", n) + head + "\n---\n" + delimiter + "\nz"
	}
	pieces := []string{"-", "--", "---", "|", "|-", "-|", ":", ":-", "-:", "=", "==", "*", "_", " ", "\t", "a", "b", "#", "`", "``", "{", "}", ">", "[^", "]", "]:", ":::", "x{", "\u00a0", "\u3000", "\u2028", "1.", "+", "~~~", "```", "\\|", "\\", "\\\\|"}
	// Independent short/long lines reproduce the oracle's unconstrained joined chains.
	if sample >= 48 && sample%3 == 2 {
		lines := make([]string, 2+rng.Intn(5))
		for index := range lines {
			target := 1 + rng.Intn(6)
			if rng.Intn(3) == 0 {
				target = 260 + rng.Intn(341)
			}
			var line strings.Builder
			kind := rng.Intn(4)
			for line.Len() < target {
				switch kind {
				case 0:
					line.WriteString(pieces[rng.Intn(len(pieces))])
				case 1:
					line.WriteByte("-| :"[rng.Intn(4)])
				case 2:
					line.WriteByte("- *="[rng.Intn(4)])
				default:
					if line.Len() == 0 {
						line.WriteString(pieces[rng.Intn(len(pieces))])
					}
					line.WriteByte('-')
				}
			}
			if rng.Intn(5) == 0 {
				line.WriteString(pieces[rng.Intn(len(pieces))])
			}
			lines[index] = line.String()
		}
		return strings.Join(lines, "\n")
	}
	var long string
	switch sample % 24 {
	case 0:
		long = repeat("-") + "|-"
	case 1:
		long = repeat("=") + "*"
	case 2:
		long = repeat("*") + "-"
	case 3:
		long = repeat("_") + "="
	case 4:
		long = repeat("- ")
	case 5:
		long = repeat("= ")
	case 6:
		long = repeat("-|") + "-"
	case 7:
		long = repeat("-|") + "::"
	case 8:
		long = repeat("=|") + "="
	case 9:
		long = repeat(" \t") + "-"
	case 10:
		long = strings.Repeat("\u00a0 \u3000", n/4) + ":::callout{}"
	case 11:
		long = strings.Repeat("\u00a0\u2028 ", n/4) + ":::callout{}"
	case 12:
		long = repeat("`") + "word"
	case 13:
		long = repeat("~") + "word"
	case 14:
		long = repeat("#") + " x"
	case 15:
		long = "[^" + repeat("a") + "]: text"
	case 16:
		long = "[^" + repeat("a")
	case 17:
		long = "[^" + repeat("a|`{") + "]: text"
	case 18:
		long = ":::" + repeat("name") + "{title=\"T\"}"
	case 19:
		long = ":::" + repeat("name") + "{title=\"T\u2029\"}"
	default:
		var line strings.Builder
		kind := rng.Intn(4)
		for line.Len() < n {
			switch kind {
			case 0:
				line.WriteString(pieces[rng.Intn(len(pieces))])
			case 1:
				line.WriteByte("-| :"[rng.Intn(4)])
			case 2:
				line.WriteByte("- *="[rng.Intn(4)])
			default:
				if line.Len() == 0 {
					line.WriteString(pieces[rng.Intn(len(pieces))])
				}
				line.WriteByte('-')
			}
		}
		long = line.String()
	}
	prefixes := []string{"", " ", "  ", "\t", "   ", "    ", " \t  ", "\u3000"}
	if rng.Intn(3) == 0 {
		long = prefixes[rng.Intn(len(prefixes))] + long
	}
	lines := []string{"y", "a|b|c", "-|-|", long, "z"}
	if rng.Intn(2) == 0 {
		lines = []string{"y", long, []string{"---", "=", "* * *", "-|-|-", "x", "`", "``", "]:"}[rng.Intn(8)], "z"}
	}
	if sample%7 == 0 {
		lines = append(lines, "``")
	}
	ending := "\n"
	if sample%5 == 0 {
		ending = "\r\n"
	}
	return strings.Join(lines, ending)
}

// A held line can be prepended to another line and can then become a table header, with more of
// the paragraph after it where joinOnward runs it on. These probes exercise those embeddings as
// well as a stand-in summarized a second time.
func TestCodeSpanLongLineStandIns(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 300)
	lines := []string{
		strings.Repeat("=|", 150) + "=",
		strings.Repeat("-|", 150) + "-",
		strings.Repeat("-|", 150) + "::|",
		strings.Repeat("- ", 150) + "*",
		"[^" + long + "]: text",
		"[^" + long + "[bad",
		"- " + long + "]: text",
		"- " + long + "[bad",
		"[^" + strings.Repeat("a|`{\u2029", 50) + "]: text",
		strings.Repeat("`", 300) + "word",
		":::" + long + "{title=\"T\"}\r",
		strings.Repeat(" \t", 150) + "|-|-|",
		strings.Repeat("\u00a0 \u2028", 50) + ":::x{}",
		strings.Repeat("a", 63) + "\\|" + strings.Repeat("b|", 150),
		"- " + long + "\\][invalid]: text",
		"- " + long + "\\]]: text",
		"- " + strings.Repeat("a", 61) + "\\]" + long + "]: text",
		"- " + strings.Repeat("a", 61) + "]:" + long,
		"- " + strings.Repeat("a", 60) + "\\\\]" + long + "]: text",
		"- " + strings.Repeat("a", 59) + "\\\\]:" + long,
		// A table header's cells: one before its first pipe unless the line opens with one, one
		// after each pipe no odd run of backslashes escapes, but for a pipe that ends the line.
		"x `" + strings.Repeat("* =-", 75) + " ~~~]:|-",
		"x `" + strings.Repeat("* =-", 75) + " ~~~]:|}",
		"x `" + strings.Repeat("* =-", 75) + " ~~~]:||",
		"x `" + long + "|a\\|",
		"x `" + long + "|a\\\\|b",
		"x `" + long + "|a\\\\\\|b",
		"x `" + long + "|a\\\\|",
		strings.Repeat("-|", 150),
		strings.Repeat("=|", 150) + "\r",
		"[^" + strings.Repeat("a|", 150) + "]",
		"`" + long + "|b|" + long + "|c\r",
	}
	p := &codeLineProbe{head: []byte("|"), kinds: probeBlockKinds([]byte("|")), kindsRead: true, render: &renderer{}}
	for index, value := range lines {
		raw := []byte(value)
		standin, units := codeLineStandIn(nil, raw, 0, 0)
		if len(standin) > codeLineReach {
			t.Fatalf("line %d stand-in has %d bytes", index, len(standin))
		}
		for _, prefix := range []string{"", "--- ", "[^", "[^a[", "[^a[b[c[", ":::x{", "```y ", "a|"} {
			// Each comparison context has its own render budget; none may take the safe rule.
			p.render.codeWork = &codeLineWork{}
			full := append([]byte(prefix), raw...)
			short := append([]byte(prefix), standin...)
			short, count := codeLineStandIn(nil, short, 0, units)
			for _, above := range []string{"y", "a|b|c", "```y"} {
				a, b := p.materialize([]byte(above), 0, short, count)
				want := p.changes([]byte(above), 0, false, nil, full, false)
				if got := p.changes(a, 0, false, nil, b, false); got != want {
					t.Errorf("line=%d prefix=%q above=%q following: got %v want %v; stand-in %q count=%d", index, prefix, above, got, want, short, count)
				}
			}
			for _, after := range []string{"", " a", " |"} {
				// joinOnward takes a CRLF's CR off the merged line before it runs the line on.
				header, shortHeader := slices.Clone(full), slices.Clone(short)
				if after != "" {
					header = append(bytes.TrimSuffix(header, []byte{'\r'}), after...)
					shortHeader = append(bytes.TrimSuffix(shortHeader, []byte{'\r'}), after...)
				}
				for _, following := range []string{"---", " -:", "-|-", "-|-|-", "-|-|-|-", strings.Repeat("-|", 150) + "-"} {
					a, b := p.materialize(shortHeader, count, []byte(following), 0)
					want := p.changes(header, 0, false, nil, []byte(following), false)
					if got := p.changes(a, 0, false, nil, b, false); got != want {
						t.Errorf("line=%d prefix=%q after=%q header following=%q: got %v want %v; stand-in %q count=%d", index, prefix, after, following, got, want, shortHeader, count)
					}
				}
			}
			if p.render.codeWork.spent {
				t.Fatal("stand-in comparison exhausted its probe budget")
			}
		}
	}
}

// Each row fixes the writer's bytes independently of the whole-line oracle. Both readers must
// read those bytes as the tree the writer records, including every line feed it keeps.
func TestCodeSpanLongLineLiteralRows(t *testing.T) {
	t.Parallel()
	type row struct{ name, value, markdown string }
	var rows []row
	for _, width := range []int{300, 10} {
		dashes := strings.Repeat("-", width)
		rows = append(rows, row{
			fmt.Sprintf("delimiter-%d", width),
			"y\na|b|c\n-|-|\n" + dashes + "|-\nz",
			"x `y\na|b|c\n-|-| " + dashes + "|-\nz`\n",
		})
		for _, mark := range []string{"-", "*", "_", "="} {
			bar := strings.Repeat(mark, width)
			rows = append(rows, row{fmt.Sprintf("bar-%s-%d", mark, width), "y\n" + bar + "\nz", "x `y " + bar + "\nz`\n"})
		}
		label := "[^" + strings.Repeat("a", width) + "]: text"
		rows = append(rows, row{fmt.Sprintf("footnote-%d", width), "y\n" + label + "\nz", "x `y " + label + "\nz`\n"})
		spaced := "- " + strings.Repeat(" ", width) + "a"
		rows = append(rows, row{fmt.Sprintf("spaces-%d", width), "y\n" + spaced + "\nz", "x `y " + spaced + "\nz`\n"})
		run, fence := strings.Repeat("`", width), strings.Repeat("`", width+1)
		rows = append(rows, row{fmt.Sprintf("fence-%d", width), "y\n" + run + "word\nz", fence + "y " + run + "word\nz" + fence + "\n"})
	}
	markdowns := make([]string, len(rows))
	for index, row := range rows {
		markdowns[index] = row.markdown
	}
	browser := engineReadings(t, markdowns)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			children := []*Node{{Type: "text", Text: "x "}, {Type: "text", Text: row.value, Marks: []Mark{{Type: "inlineCode"}}}}
			if strings.HasPrefix(row.name, "fence-") {
				children = children[1:]
			}
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
			markdown, written, err := renderedTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != row.markdown {
				t.Fatalf("Render() = %q, want %q", markdown, row.markdown)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			if !back.Equal(written) {
				t.Fatalf("Go reads %q as a different tree", markdown)
			}
			if !browser[index].Equal(written) {
				t.Fatalf("browser reads %q as a different tree", markdown)
			}
		})
	}
}
