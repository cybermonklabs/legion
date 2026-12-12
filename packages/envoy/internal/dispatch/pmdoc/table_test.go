package pmdoc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The document service holds every table it stores to its header's width: the strict reader
// refuses a body row holding text in a cell past the header (wideRow), and Parse drops a row's
// empty cells past the header and pads a short row with empty cells. A table of a header alone
// reads as the header and exactly one body row of no cell, as testdata/fixtures.json's
// `table-header-only` pins. Each shape here - headers wider or narrower than their delimiter rows,
// escaped and doubly escaped pipes, code spans, tables after text, lazy and indented lines - every
// corpus document, and 21,174 seeded random tables of code spans, escaped pipes, backslashes and
// marks in a quote, a list or neither, each followed by a paragraph of the same, is read so or
// refused for a wide row alone.
func TestEveryTableReadsAsWideAsItsHeader(t *testing.T) {
	t.Parallel()
	shapes := []string{
		"| a | b |\n| - | - |\n| 1 | 2 |\n",
		"| a |\n| - | - |\n| 1 | 2 |\n",
		"| a |\n| - | - | - |\n| 1 |\n",
		"| a | b | c |\n| - | - |\n| 1 |\n",
		"x\n| a |\n| - |\n| 1 |\n",
		"x\ny\n| a | b |\n| - | - |\n",
		"| a | b |\n|:-|-:|\n| 1 |\n| 1 | 2 | 3 |\n",
		"| a \\| b | c |\n| - | - |\n| `x \\| y` |\n",
		"| a | b |\n| - | - |\n| x \\\\| y |\n| p \\\\| q \\\\| r |\n| `s \\\\| t` |\n| u \\\\\\| v |\n",
		"| a \\\\| b |\n| - | - |\n| 1 |\n",
		"| a \\\\| b |\n| - |\n| 1 |\n",
		"\\\\| a |\n| - | - |\n",
		"a\n:-\nb\n",
		"a | b\n--- | ---\nc\n",
		"| a |\n |  :---:  | \n| 1 |\n",
		"|\n| - |\n| 1 |\n",
		"| a |\n| - |\n",
		"| - |\n| a |\n| - |\n",
		"| a |\n| - |\n| - |\n",
		"| a |\n| -\v |\n| 1 |\n",
		"| a | b |\n| - | - |\n=\n==\n-\n",
		"| | |\n|-|-|\n||\n|\n",
		"| a | b |   \n| - | - |  \n| 1 |\n",
		"| a |\n  | - | - |\n| 1 |\n",
		"| a |\n    | - | - |\n| 1 |\n",
		"| a |\n \t| - | - |\n| 1 |\n",
		"| é | ü |\n| - | - |\n| ñ |\n",
		"| a |\n|---|---|---|\n",
		"| a |\n| --- |\n| b | c | d |\n| e |\n",
		"| a |\n| -- :|\n",
		"| a |\n| : |\n",
		"| a |\n| :-: | ::- |\n",
		"text only\nno table here\n",
		"q\n-|-\nx\n-|\n",
		"q\n-|-\nx\n-|\ny\n",
		"| a |\n| - | - |\n| b |\n| - |\n| 1 |\n",
	}
	inputs := map[string]string{}
	for index, shape := range shapes {
		inputs[fmt.Sprintf("shape %d", index)] = shape
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		source, err := os.ReadFile(filepath.Join("testdata", "corpus", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		inputs[entry.Name()] = string(source)
	}
	tokens := []string{"`", "``", "\\|", "\\\\|", "\\", "a", " ", "*", "**", "_", "~~", "[", "](u)", "<b>", "|", "`a\\|b`", "`\\\\|`", "` \\| `"}
	random := rand.New(rand.NewPCG(465, 2))
	cell := func() string {
		var text strings.Builder
		for range 1 + random.IntN(8) {
			text.WriteString(tokens[random.IntN(len(tokens))])
		}
		return text.String()
	}
	// The same seeded sequence goldmark's comparison drew: 21,174 tables, 5,000 of which it compared.
	for index := range 21174 {
		prefix := []string{"", "> ", "- "}[random.IntN(3)]
		var source strings.Builder
		source.WriteString(prefix + "| h | h |\n")
		indent := strings.Repeat(" ", len(prefix))
		if prefix == "> " {
			indent = prefix
		}
		source.WriteString(indent + "| - | - |\n")
		for range 1 + random.IntN(4) {
			source.WriteString(indent + "|")
			for range 1 + random.IntN(3) {
				source.WriteString(" " + cell() + " |")
			}
			source.WriteString("\n")
		}
		source.WriteString("\n" + cell() + "\n")
		inputs[fmt.Sprintf("random table %d", index)] = source.String()
	}
	tables, wide := 0, 0
	for name, markdown := range inputs {
		doc, err := Parse(markdown)
		if err != nil {
			if errors.Is(err, ErrSchema) && strings.Contains(err.Error(), "where its table has") {
				wide++
				continue
			}
			// A corpus document may be refused for a block other than a table.
			if !strings.HasPrefix(name, "random table") && !strings.HasPrefix(name, "shape") {
				continue
			}
			t.Errorf("%s, %q: %v, want it read or refused for a wide row", name, markdown, err)
			continue
		}
		Walk(doc, func(node *Node) bool {
			if node.Type != "table" {
				return true
			}
			tables++
			width := len(node.Children[0].Children)
			if len(node.Children) == 2 && len(node.Children[1].Children) == 0 {
				return true
			}
			for _, row := range node.Children {
				if len(row.Children) != width {
					t.Errorf("%s, %q: a row of %d cells in a table of %d", name, markdown, len(row.Children), width)
				}
			}
			return true
		})
	}
	if tables == 0 || wide == 0 {
		t.Fatalf("%d tables read and %d wide rows refused; want both", tables, wide)
	}
	t.Logf("%d inputs: %d tables read, %d refused for a wide row", len(inputs), tables, wide)
}

// Every table goldmark reads is paid for before its cells are built, however it is written: body
// rows narrower than the delimiter row, which goldmark pads with the rest; a setext underline
// under the table, which goldmark's setext parser asks the table transformer about first; and
// rows of `=`, each such a question.
func TestParseChargesEveryTableGoldmarkReads(t *testing.T) {
	const maximumAllocation = 8 << 20
	for _, shape := range []struct {
		name, markdown string
	}{
		{
			name:     "500 one-cell rows under a 500-column delimiter row",
			markdown: tablePaddingBomb(500),
		},
		{
			name:     "a setext underline under the table",
			markdown: tablePaddingBomb(500) + "===\n",
		},
		{
			name:     "400 rows of = under a 300-column header",
			markdown: strings.Repeat("| h ", 300) + "|\n" + strings.Repeat("| - ", 300) + "|\n" + strings.Repeat("=\n", 400),
		},
	} {
		for _, reader := range []struct {
			name string
			read func(string) (*Node, error)
		}{
			{name: "Parse", read: Parse},
			{name: "ParseForWrite", read: func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
		} {
			t.Run(shape.name+"/"+reader.name, func(t *testing.T) {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				_, err := reader.read(shape.markdown)
				runtime.ReadMemStats(&after)
				allocated := after.TotalAlloc - before.TotalAlloc
				t.Logf("allocated=%d", allocated)
				if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "limit 10000") {
					t.Errorf("error = %v, want the padding refused naming limit 10000", err)
				}
				if allocated > maximumAllocation {
					t.Errorf("allocated %d bytes, want at most %d", allocated, maximumAllocation)
				}
			})
		}
	}
}

// Goldmark's setext parser asks about every line opening with `=` or `-` under an open paragraph,
// and each asks whether the paragraph's lines make a table: read once each, a paragraph of such
// lines costs what its lines do, where reading them all for every question cost their square.
func TestSetextLookAheadReadsEachLineOnce(t *testing.T) {
	const maximumAllocation = 32 << 20
	for _, shape := range []struct {
		name, markdown string
	}{
		{name: "8,000 lines of =a under a paragraph", markdown: "a\n" + strings.Repeat("=a\n", 8000)},
		{name: "2,000 lines of =a under a table", markdown: "| a | b |\n| - | - |\n" + strings.Repeat("=a\n", 2000)},
	} {
		t.Run(shape.name, func(t *testing.T) {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := Parse(shape.markdown)
			runtime.ReadMemStats(&after)
			allocated := after.TotalAlloc - before.TotalAlloc
			t.Logf("allocated=%d", allocated)
			if err != nil {
				t.Fatalf("Parse = %v, want it read", err)
			}
			if allocated > maximumAllocation {
				t.Errorf("allocated %d bytes, want at most %d", allocated, maximumAllocation)
			}
		})
	}
}

// A cell ends at every `|` that no odd run of backslashes stands before, inside code and links too,
// and goldmark drops the cells a body row holds past its delimiter row's, which the browser editor's
// parser keeps: a row whose code span holds a bare `|` lost the rest of its text when it was stored.
// Such a row is refused, in a container and after text in its paragraph too, naming what it holds
// and both ways to write it, as is one a `|` after two backslashes widens; written `\|`, the same
// row is read whole.
func TestParseRefusesARowHoldingMoreCellsThanItsTable(t *testing.T) {
	t.Parallel()
	const row = "| `runtime.ts` | Hold `x: Promise<void> | undefined`; every caller waits. |\n"
	for _, markdown := range []string{
		"| File | Rule |\n| --- | --- |\n" + row,
		"> | File | Rule |\n> | --- | --- |\n> " + row,
		"- | File | Rule |\n  | --- | --- |\n  " + row,
		"text\n| File | Rule |\n| --- | --- |\n" + row,
	} {
		_, err := ParseForWrite(markdown, nil)
		if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "3 cells where its table has 2") || !strings.Contains(err.Error(), `as \|`) || !strings.Contains(err.Error(), "as many cells as the row") {
			t.Errorf("ParseForWrite(%q) = %v, want a schema refusal naming the row's 3 cells and both ways to write it", markdown, err)
		}
	}
	if _, err := ParseForWrite("| a | b |\n| - | - |\n| 1 | 2 | 3 |\n", nil); !errors.Is(err, ErrSchema) {
		t.Errorf("a row of three plain cells under two = %v, want a schema refusal", err)
	}
	if _, err := ParseForWrite("| a | b |\n| - | - |\n| x | y \\\\| z |\n", nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "3 cells where its table has 2") {
		t.Errorf("a row a | after two backslashes splits into three cells under two = %v, want a schema refusal naming its 3 cells", err)
	}
	// The refusal quotes the row as its author wrote it, so its backslashes are not doubled.
	if _, err := ParseForWrite("| a | b |\n| - | - |\n| p | q | z \\|\n", nil); err == nil || !strings.Contains(err.Error(), `written "| p | q | z \|"`) {
		t.Errorf("a row holding a backslash is refused with %v, want it quoted as written", err)
	}
	// Past the table's width goldmark drops only blank cells here, and the text is all kept.
	blank, err := ParseForWrite("| a | b |\n| - | - |\n| x | y | |\n", nil)
	if err != nil {
		t.Fatalf("a row whose third cell is blank = %v, want it read", err)
	}
	if cells := len(blank.Children[0].Children[1].Children); cells != 2 {
		t.Errorf("a row whose third cell is blank reads as %d cells, want the table's 2", cells)
	}
	doc, err := ParseForWrite("| File | Rule |\n| --- | --- |\n"+strings.Replace(row, "> | undefined", "> \\| undefined", 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := TextContent(doc.Children[0].Children[1].Children[1]); got != "Hold x: Promise<void> | undefined; every caller waits." {
		t.Errorf("the row written with \\| holds %q in its second cell, want the whole text", got)
	}
}

// Goldmark drops a row's closing pipe whatever stands before it, so `| x | y \|` read `y \`, where
// the browser editor's parser reads a closing pipe an odd run of backslashes escapes as the last
// cell's text. After an even run the pipe closes the row in both.
func TestParseKeepsAnEscapedClosingPipeInTheLastCell(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string][2]string{
		"| a | b |\n| - | - |\n| x | y \\|\n":     {"b", "y |"},
		"| a | b \\|\n| - | - |\n| x | y |\n":     {"b |", "y"},
		"| a | b |\n| - | - |\n| x | y \\\\\\|\n": {"b", "y \\|"},
		"| a | b |\n| - | - |\n| x | y \\\\|\n":   {"b", "y \\"},
	} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Errorf("Parse(%q) = %v", markdown, err)
			continue
		}
		table := doc.Children[0]
		if got := [2]string{TextContent(table.Children[0].Children[1]), TextContent(table.Children[1].Children[1])}; got != want {
			t.Errorf("Parse(%q) second cells = %q, want %q", markdown, got, want)
		}
	}
}

// A `|` after two backslashes splits a cell, and the row's escaped closing pipe then belongs to
// the last cell the split made. A split at the row's last cell once counted that cell twice, so
// keepEscapedClosingPipes walked past the row and Parse panicked on untrusted markdown: a row
// the split widens past its table is the wide-row refusal, and one that fits reads its cells.
func TestParseReadsASplitRowEndingInAnEscapedPipe(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"| h | i |\n| --- | --- |\n| a | b \\\\| \\|\n",
		"| h | i |\n| --- | --- |\n| a | b \\\\| c \\\\| \\|\n",
		"| h | i |\n| --- | --- |\n| a \\\\| b \\\\| \\|\n",
	} {
		_, err := Parse(markdown)
		if errors.Is(err, ErrPanic) || !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "where its table has 2") {
			t.Errorf("Parse(%q) = %v, want the wide-row refusal", markdown, err)
		}
	}
	for markdown, want := range map[string][]string{
		"| h | i |\n| --- | --- |\n| a \\\\| \\|\n":               {"a \\", "|"},
		"| h | i |\n| --- | --- |\n| a \\\\| b \\|\n":             {"a \\", "b |"},
		"| h | i |\n| --- | --- |\n| \\\\| \\|\n":                 {"\\", "|"},
		"| h | i | j |\n| --- | --- | --- |\n| a | b \\\\| \\|\n": {"a", "b \\", "|"},
	} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Errorf("Parse(%q) = %v, want the row read", markdown, err)
			continue
		}
		var got []string
		for _, cell := range doc.Children[0].Children[1].Children {
			got = append(got, TextContent(cell))
		}
		if !slices.Equal(got, want) {
			t.Errorf("Parse(%q) body cells = %q, want %q", markdown, got, want)
		}
	}
}

// The browser editor's parser pairs backslashes before a `|` in a table row, so a `|` after an even
// run of them, two or more, ends the cell and one after an odd run is the cell's text, where
// goldmark ends a cell only at a `|` with no backslash right before it. Parse reads each row's
// cells as that parser does: in a body row, in the header, where the row opens, and in a code
// span, which a `|` ends a cell in as it does anywhere. A header that reads wider than its
// delimiter row makes no table there, and the lines stay a paragraph. Each table renders as
// markdown that reads back the same.
func TestParseEndsACellAtAPipeAfterAnEvenRunOfBackslashes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		cells          [][]string
	}{
		{
			name:     "two backslashes mid-row",
			markdown: "| h | i |\n| --- | --- |\n| a \\\\| b |\n",
			cells:    [][]string{{"h", "i"}, {"a \\", "b"}},
		},
		{
			name:     "one backslash mid-row",
			markdown: "| h |\n| --- |\n| a \\| b |\n",
			cells:    [][]string{{"h"}, {"a | b"}},
		},
		{
			name:     "three backslashes mid-row",
			markdown: "| h | i |\n| --- | --- |\n| a \\\\\\| b |\n",
			cells:    [][]string{{"h", "i"}, {"a \\| b", ""}},
		},
		{
			name:     "two backslashes before the closing pipe",
			markdown: "| h | i |\n| --- | --- |\n| a | b \\\\|\n",
			cells:    [][]string{{"h", "i"}, {"a", "b \\"}},
		},
		{
			name:     "two backslashes in a code span",
			markdown: "| h | i |\n| --- | --- |\n| `a \\\\| b` |\n",
			cells:    [][]string{{"h", "i"}, {"`a \\", "b`"}},
		},
		{
			name:     "an escaped pipe in a code span in the cell a split opens",
			markdown: "| h | i |\n| --- | --- |\n| a \\\\| `x \\| y` |\n",
			cells:    [][]string{{"h", "i"}, {"a \\", "x | y"}},
		},
		{
			name:     "two backslashes then an escaped pipe",
			markdown: "| h | i |\n| --- | --- |\n| a \\\\| b \\| c |\n",
			cells:    [][]string{{"h", "i"}, {"a \\", "b | c"}},
		},
		{
			name:     "two backslashes then an escaped closing pipe",
			markdown: "| h | i |\n| --- | --- |\n| a \\\\| b \\|\n",
			cells:    [][]string{{"h", "i"}, {"a \\", "b |"}},
		},
		{
			name:     "two backslashes in a header filling its delimiter row",
			markdown: "| a \\\\| b |\n| --- | --- |\n| x | y |\n",
			cells:    [][]string{{"a \\", "b"}, {"x", "y"}},
		},
		{
			name:     "two backslashes opening a header without a pipe",
			markdown: "\\\\| a |\n| --- | --- |\n| x | y |\n",
			cells:    [][]string{{"\\", "a"}, {"x", "y"}},
		},
		{
			name:     "two backslashes in a header wider than its delimiter row",
			markdown: "| a \\\\| b |\n| --- |\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", test.markdown, err)
			}
			if test.cells == nil {
				if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
					written, _ := doc.JSON()
					t.Fatalf("Parse(%q) = %s, want one paragraph", test.markdown, written)
				}
				return
			}
			var got [][]string
			for _, row := range doc.Children[0].Children {
				var cells []string
				for _, cell := range row.Children {
					cells = append(cells, TextContent(cell))
				}
				got = append(got, cells)
			}
			if !slices.EqualFunc(got, test.cells, slices.Equal[[]string]) {
				t.Fatalf("Parse(%q) cells = %q, want %q", test.markdown, got, test.cells)
			}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(Render()) of %q = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Render() = %q, which reads back otherwise", markdown)
			}
		})
	}
}
