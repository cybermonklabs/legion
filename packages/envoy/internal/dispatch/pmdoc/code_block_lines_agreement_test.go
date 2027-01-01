package pmdoc

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// CodeBlockLines reads any text as a page shows it, and QuestionBlocks's scan a document as Parse
// reads it, so each is held to the blocks that its own parser opens.
func TestTheLineReadersReadEveryLineAsTheirParsersDo(t *testing.T) {
	t.Parallel()
	const texts = 20_000
	openers := []string{
		"", "", "", " ", "  ", "   ", "    ", "     ", "\t", " \t", "\t ", "\t\t",
		"-", "- ", "-\t", "- \t", "+ ", "* ", "1. ", "1)\t", "2. ", "10. ", ">", "> ", ">\t", "[^a]: ", "[^a]:", "[^a b]:\t ", `[^a\]]: `, "[^é]:",
	}
	for seed, kind := range []struct {
		name     string
		contents []string
	}{
		{"leaf blocks", []string{"~~~", "~~~~", "```", "``` go", "# word", "===", "---", "* * *"}},
		{"typed blocks", []string{":::note{#n}", "::::note{#m}", ":::", "::::", "::leaf{#x}", ":::note{a=b}", ":chip{#c}", "~~~"}},
		{"tables", []string{"| a | b |", "|---|---|", "a | b", "| a |", "| - |", ":-:", "a \\| b", "-|-", "-", "===", "~~~"}},
		{"a dash under a table", []string{"| a |", "| - |", "| - |", "-", "-"}},
		{"HTML blocks", []string{
			"<TAG x>", "</TAG>", "<TAG", "<details>", "</details>", "<summary>x</summary>", "<DIV class=x", "<meta>", "<!-- c", "c -->", "<!-- c -->", "<pre>", "</pre>",
			"<script>", "</script> x", "<?x", "?>", "<!x", ">", "<![CDATA[", "]]>", "<span>", "<a href=\"x\">", "</a >", "</a b>", "<br/>", "<b", "<1>", "~~~", "```",
		}},
		{"all of them", []string{
			"~~~", "```", "# word", "---", ":::note{#n}", ":::", "| a | b |", "|---|---|", "<div>", "</div>", "<!-- c", "-->", "<b>", "a | b", "-|-",
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(7366, uint64(seed)))
			pick := func(from []string) string { return from[random.IntN(len(from))] }
			var differing []string
			code, prose := 0, 0
			for range texts {
				var written strings.Builder
				if random.IntN(20) == 0 {
					written.WriteString(text.ByteOrderMark)
				}
				written.WriteString("word\n"[:5*random.IntN(2)])
				for line := range 2 + random.IntN(5) {
					if line > 0 {
						written.WriteString("\n")
					}
					for range random.IntN(4) {
						written.WriteString(pick(openers))
					}
					written.WriteString(pick([]string{"", "word", "word", pick(kind.contents), pick(kind.contents), pick(kind.contents)}))
				}
				markdown := strings.ReplaceAll(written.String(), "TAG", pick(goldmarkBlockTags))
				read, _ := text.CodeBlockLines(markdown)
				shown, scanned, stored := parsedCodeLines(t, displayReader, markdown), scannedCodeLines(markdown), parsedCodeLines(t, blockReader, markdown)
				if lines := []int{len(shown), len(scanned), len(stored)}; slices.Min(lines) != len(read) || slices.Max(lines) != len(read) {
					t.Fatalf("%q reads as %d lines, the display read %d, QuestionBlocks's scan %d, Parse %d", markdown, len(read), len(shown), len(scanned), len(stored))
				}
				for line, written := range strings.Split(markdown, "\n") {
					if strings.Trim(written, " \t>") == "" {
						continue
					}
					fence := strings.Contains(written, "~~~") || strings.Contains(written, "```")
					if shown[line] {
						code++
					} else if !fence {
						prose++
					}
					if read[line] != shown[line] && (shown[line] || !fence) {
						differing = append(differing, fmt.Sprintf("line %d of %q is code: CodeBlockLines %t, the display read %t", line, markdown, read[line], shown[line]))
						break
					}
					if scanned[line] != stored[line] && (stored[line] || !fence) {
						differing = append(differing, fmt.Sprintf("line %d of %q is code: QuestionBlocks's scan %t, Parse %t", line, markdown, scanned[line], stored[line]))
						break
					}
				}
			}
			if code < texts/10 || prose < texts {
				t.Errorf("the parser reads %d lines as code and %d as prose, too few to compare", code, prose)
			}
			slices.SortFunc(differing, func(a, b string) int { return len(a) - len(b) })
			for _, one := range differing[:min(len(differing), 12)] {
				t.Error(one)
			}
			if len(differing) > 0 {
				t.Errorf("the readers differ from their parsers on %d of %d texts", len(differing), texts)
			}
		})
	}
}

func TestCodeRangesReadEachWordAsThePageDoes(t *testing.T) {
	t.Parallel()
	const texts = 40_000
	lines := []string{
		"", "word", "word ` b", "`word`", "- a ` word", "> word ` b", "# h ` word", "1. ` word", "    word ` b", "\\`", "``", "```", "~~~", "---",
		":::note{#n}", ":::", ":::note{#n run=\"a ` b\"}", "::::note{#m run=\"`\"}",
	}
	random := rand.New(rand.NewPCG(7366, 9))
	var differing []string
	code, prose := 0, 0
	for range texts {
		written := make([]string, 2+random.IntN(5))
		for index := range written {
			written[index] = lines[random.IntN(len(lines))]
		}
		markdown := strings.Join(written, "\n")
		ranges, places := text.CodeRanges(markdown), parsedPlaces(t, displayReader, markdown)
		for at := range len(markdown) {
			if !strings.HasPrefix(markdown[at:], "word") || places[at] == nowhere {
				continue
			}
			if places[at] == inCode {
				code++
			} else {
				prose++
			}
			if read := text.InCode(ranges, at); read != (places[at] == inCode) {
				differing = append(differing, fmt.Sprintf("the word at byte %d of %q is code: CodeRanges %t, the page %t", at, markdown, read, !read))
				break
			}
		}
	}
	if code < texts/4 || prose < texts/2 {
		t.Errorf("the page shows %d words as code and %d as text, too few to compare", code, prose)
	}
	slices.SortFunc(differing, func(a, b string) int { return len(a) - len(b) })
	for _, one := range differing[:min(len(differing), 12)] {
		t.Error(one)
	}
	if len(differing) > 0 {
		t.Errorf("CodeRanges and the page differ on %d of %d texts", len(differing), texts)
	}
}

type place uint8

const (
	nowhere place = iota
	inText
	inCode
)

func parsedPlaces(t testing.TB, reader markdownReader, markdown string) []place {
	source := []byte(markdown)
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, _, _, err := reader.read(source[rest:], unclosed, NewWriteBudget(), 0)
	if err != nil {
		t.Fatalf("read the text of %q: %v", markdown, err)
	}
	places := make([]place, len(source))
	mark := func(segment gmtext.Segment, at place) {
		for index := segment.Start; index < segment.Stop; index++ {
			places[rest+index] = at
		}
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			for index := range node.Lines().Len() {
				mark(node.Lines().At(index), inCode)
			}
		case *ast.Text:
			at := inText
			if node.Parent().Kind() == ast.KindCodeSpan {
				at = inCode
			}
			mark(node.Segment, at)
		}
		return ast.WalkContinue, nil
	})
	return places
}

func parsedCodeLines(t testing.TB, reader markdownReader, markdown string) []bool {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(unmarked)
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, _, _, err := reader.read(source[rest:], unclosed, NewWriteBudget(), 0)
	if err != nil {
		t.Fatalf("read the blocks of %q: %v", markdown, err)
	}
	read := make([]bool, bytes.Count(source, []byte("\n"))+1)
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && (node.Kind() == ast.KindCodeBlock || node.Kind() == ast.KindFencedCodeBlock) {
			for index := range node.Lines().Len() {
				read[bytes.Count(source[:rest+node.Lines().At(index).Start], []byte("\n"))] = true
			}
		}
		return ast.WalkContinue, nil
	})
	return read
}

func TestCodeBlockLinesReadsNoContainerPastTheNestingThatParseRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		quotes  int
		refused bool
	}{{maxNesting - 1, false}, {maxNesting + 1, true}} {
		markdown := strings.Repeat("> ", row.quotes) + "    word"
		if _, err := Parse(markdown); (err != nil) != row.refused {
			t.Errorf("Parse of a code line inside %d quotes = %v, want it refused %t", row.quotes, err, row.refused)
		}
		if read, _ := text.CodeBlockLines(markdown); read[0] == row.refused {
			t.Errorf("CodeBlockLines reads the code line inside %d quotes as code %t, want %t", row.quotes, read[0], !row.refused)
		}
	}
}

func scannedCodeLines(markdown string) []bool {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	lines := strings.Split(unmarked, "\n")
	start, unclosed := frontMatterEnd(lines)
	scan := &blockScan{lines: lines[start:], unclosedFrontMatter: unclosed, seen: map[string]struct{}{}}
	document := &scanBlock{kind: scanDocument}
	read := make([]bool, len(lines))
	for index, written := range scan.lines {
		scan.index = index
		before := slices.Clone(scan.opened)
		line := scanLine{text: written}
		scan.readLine(document, &line)
		after := scan.lastOpened()
		closed := len(before) > 0 && before[len(before)-1].kind == scanFence && slices.Equal(scan.opened, before[:len(before)-1])
		read[start+index] = closed || after != nil &&
			(after.kind == scanFence || after.kind == scanCode && after.lastLine == index)
	}
	return read
}

func TestDrawRemovalKeepsThePageAndParserReadingOfRetainedSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer string
		prose, code  []string
	}{
		{
			"literal indented quote",
			"- ~~~draw\n  ~~~\n      >\n      x\n",
			nil, []string{">", "x"},
		},
		{
			"implicit quote close before SQL",
			"-   > ~~~draw\n    > {}\n      ~~~sql\n    SELECT 1;\n    ~~~\n    Keep\n",
			[]string{"Keep"}, []string{"SELECT 1;"},
		},
		{
			"nested ordered list after paragraph",
			"Intro\n- ~~~draw\n  ~~~\n  10. Item\n\n      Keep\n",
			[]string{"Intro", "Item", "Keep"}, nil,
		},
		{
			"partly consumed tab after new markers",
			"123. >\t~~~draw\n     > {}\n     > ~~~\n     > Keep\n",
			[]string{"Keep"}, nil,
		},
		{
			"unused tab after new quote marker",
			"> \t~~~draw\n> {}\n> ~~~\n> Keep\n",
			[]string{"Keep"}, nil,
		},
		{
			"unused tab after matched list",
			"- Before\n  \t~~~draw\n  {}\n  ~~~\n  Keep\n",
			[]string{"Before", "Keep"}, nil,
		},
		{
			"partly consumed tab in matched list",
			"- Before\n\t~~~draw\n  {}\n  ~~~\n  Keep\n",
			[]string{"Before", "Keep"}, nil,
		},
		{
			"leading thematic breaks",
			"~~~draw\n{}\n~~~\n---\nKept\n---\n",
			[]string{"Kept"}, nil,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := text.DropFences(row.answer, func(info, _ string) bool { return info == "draw" })
			for _, reader := range []struct {
				name string
				read markdownReader
			}{{"page", displayReader}, {"parser", blockReader}} {
				before, after := parsedPlaces(t, reader.read, row.answer), parsedPlaces(t, reader.read, got)
				for _, group := range []struct {
					words []string
					place place
				}{{row.prose, inText}, {row.code, inCode}} {
					for _, word := range group.words {
						first, last := strings.LastIndex(row.answer, word), strings.LastIndex(got, word)
						if first < 0 || last < 0 || before[first] != group.place || after[last] != group.place {
							t.Errorf("%s does not keep %q at place %d: %q -> %q", reader.name, word, group.place, row.answer, got)
						}
					}
				}
			}
		})
	}
}
