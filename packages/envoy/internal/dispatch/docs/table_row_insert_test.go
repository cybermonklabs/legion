package docs

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// rowInsertHost is a block that holds a table, written around the table's lines.
type rowInsertHost struct {
	name  string
	write func(table []string) string
}

// rowInsertHosts are the places a table stands: the document's top level, a quote, a list item
// and a callout, each with a paragraph or an item beside the table so the table is not the whole
// document.
var rowInsertHosts = []rowInsertHost{
	{"the top level", func(table []string) string {
		return "Intro.\n\n" + strings.Join(table, "\n") + "\n"
	}},
	{"a quote", func(table []string) string {
		return "Intro.\n\n> " + strings.Join(table, "\n> ") + "\n"
	}},
	{"a list item", func(table []string) string {
		return "- item\n\n  " + strings.Join(table, "\n  ") + "\n"
	}},
	{"a callout", func(table []string) string {
		return ":::callout{kind=\"note\" title=\"T\"}\n" + strings.Join(table, "\n") + "\n:::\n"
	}},
}

// onlyTable is the one table tree holds.
func onlyTable(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	var tables []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "table" {
			tables = append(tables, node)
		}
		return true
	})
	if len(tables) != 1 {
		t.Fatalf("the document holds %d tables, want one", len(tables))
	}
	return tables[0]
}

// readsBackAsWritten is "" where tree's stored markdown reads back as tree, block ids aside
// (pmdoc.Node.Equal), and otherwise the markdown and how it reads.
func readsBackAsWritten(tree *pmdoc.Node) (string, error) {
	markdown, err := renderTree(tree)
	if err != nil {
		return "", err
	}
	back, err := parseInput(markdown)
	if err != nil {
		return fmt.Sprintf("%q does not read back: %v", markdown, err), nil
	}
	if !back.Equal(tree) {
		return fmt.Sprintf("%q reads back as another document", markdown), nil
	}
	return "", nil
}

// cellAlignment is the alignment a table cell holds, or nil where it holds none or null.
func cellAlignment(cell *pmdoc.Node) any {
	core, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
	if alignment, held := core.Alignment.Get(); held {
		return alignment
	}
	return nil
}

// A row a `doc-edit` insert adds to a table whose columns are aligned takes each column's
// alignment in every cell it writes, as the stored markdown reads it back: a centred column at
// the top level, a right-aligned one in a quote, and aligned tables in a list item and a callout.
// The insert anchors on a cell's text, as `dispatch doc-edit` sends it. Main parsed the rows under
// a header of its own with no alignment and stored them so, which the browser drew unaligned and
// the markdown read back aligned (INFRA-4345 R20, from INFRA-185).
func TestARowInsertTakesItsColumnsAlignment(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		host  rowInsertHost
		table []string
		row   string
		// want is each column's alignment, which the table's delimiter row writes.
		want []any
	}{
		{"a centred column at the top level", rowInsertHosts[0], []string{"| a | b |", "| :-: | --- |", "| x | y |"}, "| new | row |", []any{"center", nil}},
		{"a right-aligned column in a quote", rowInsertHosts[1], []string{"| a | b |", "| --- | --: |", "| x | y |"}, "| new | row |", []any{nil, "right"}},
		{"an aligned table in a list item", rowInsertHosts[2], []string{"| a | b | c |", "| :-- | :-: | --: |", "| x | y | z |"}, "| new | row | here |", []any{"left", "center", "right"}},
		{"an aligned table in a callout", rowInsertHosts[3], []string{"| a | b |", "| :-: | --: |", "| x | y |"}, "| new | row |", []any{"center", "right"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.host.write(test.table))
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAlone(tree, model.EditOp{Op: "insert", After: "x", Markdown: test.row})
			if err != nil {
				t.Fatalf("insert %q after x: %v", test.row, err)
			}
			table := onlyTable(t, out)
			if len(table.Children) != 3 {
				t.Fatalf("the table holds %d rows, want the header, x's row and the new row", len(table.Children))
			}
			header, row := table.Children[0], table.Children[2]
			if got := pmdoc.TextContent(row.Children[0]); got != "new" {
				t.Fatalf("the row after x's opens with %q, want the new row", got)
			}
			for column, cell := range row.Children {
				if got := cellAlignment(header.Children[column]); got != test.want[column] {
					t.Fatalf("column %d's header cell is aligned %v, want %v", column, got, test.want[column])
				}
				if got := cellAlignment(cell); got != test.want[column] {
					t.Errorf("the new cell of column %d is aligned %v, want its column's %v", column, got, test.want[column])
				}
			}
			misread, err := readsBackAsWritten(out)
			if err != nil {
				t.Fatal(err)
			}
			if misread != "" {
				t.Errorf("the live tree is stored as %s", misread)
			}
		})
	}
}

// A row whose cell holds a fused emphasis run, `**Done!**_soon_` (strong `Done!` and then emphasis
// `soon`), is stored, and the stored markdown reads back as the live tree: the writer spells the run
// so that it reads back, and the read-back every insert goes through (pmdoc.RefuseMisreadWrite)
// refuses only a row that would read back otherwise. The test reads the stored reading, not the
// spelling: the new row's first cell holds `Done!` strong and `soon` emphasized, its second holds
// `z`, and neither holds an alignment, as no column of the table has one (INFRA-4345 R20).
func TestARowInsertHoldingAFusedEmphasisRunReadsBackAsWritten(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("| a | b |\n| --- | --- |\n| x | y |\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := applyAlone(tree, model.EditOp{Op: "insert", After: "x", Markdown: "| **Done!**_soon_ | z |"})
	if err != nil {
		t.Fatalf("the insert answered %v, want the row stored", err)
	}
	table := onlyTable(t, out)
	if got := len(table.Children); got != 3 {
		t.Fatalf("the table holds %d rows, want the header, x's and the new one", got)
	}
	row := table.Children[2]
	if len(row.Children) != 2 {
		t.Fatalf("the new row holds %d cells, want 2", len(row.Children))
	}
	want := []struct {
		text  string
		marks []string
	}{{"Done!", []string{"strong"}}, {"soon", []string{"emphasis"}}}
	cell := row.Children[0]
	if len(cell.Children) != 1 || len(cell.Children[0].Children) != len(want) {
		t.Fatalf("the new row's first cell holds %d blocks, want one paragraph of %d texts", len(cell.Children), len(want))
	}
	for index, text := range cell.Children[0].Children {
		marks := make([]string, len(text.Marks))
		for at, mark := range text.Marks {
			marks[at] = mark.Type
		}
		if text.Text != want[index].text || !slices.Equal(marks, want[index].marks) {
			t.Fatalf("the first cell's text %d is %q marked %v, want %q marked %v", index, text.Text, marks, want[index].text, want[index].marks)
		}
	}
	if got := pmdoc.TextContent(row.Children[1]); got != "z" {
		t.Fatalf("the new row's second cell holds %q, want z", got)
	}
	for index, cell := range row.Children {
		if got := cellAlignment(cell); got != nil {
			t.Fatalf("the new row's cell %d holds alignment %v, want none", index, got)
		}
	}
	if found, err := readsBackAsWritten(out); err != nil || found != "" {
		t.Fatalf("the stored row does not read back as the live tree: %s (%v)", found, err)
	}
}

// A row whose stored markdown would read back otherwise is refused on markdown, as every other
// insert is (pmdoc.RefuseMisreadWrite), and the document is left as it was. The row is draw 3185
// of TestGeneratedRowInsertsReadBackAsTheLiveDocument at its seed, 4345: code `c`, then an
// emphasis holding strong `>` and code `a|b`, inserted after the header of a table in a list item.
// The writer stores the cell as
//
//	`c`***>****`a\|b`*
//
// which reads back holding the text `**` beside `a|b`. A build that skips the row's read-back
// stores that row (INFRA-4345 R20).
func TestARowInsertThatReadsBackOtherwiseIsRefused(t *testing.T) {
	t.Parallel()
	const document = "- item\n\n  | h1 | h2 | h3 |\n  | --: | --: | --- |\n  | r1c1 | r1c2 | r1c3 |\n  | r2c1 | r2c2 | r2c3 |\n"
	tree, err := parseInput(document)
	if err != nil {
		t.Fatal(err)
	}
	before, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, err = applyAlone(tree, model.EditOp{Op: "insert", After: "h3", Markdown: "| `c`*__>__`a\\|b`* |"})
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != "markdown" || !strings.Contains(invalid.Reason, pmdoc.ErrMisreadRendering.Error()) {
		t.Fatalf("the insert answered %v, want markdown refused as reading back otherwise", err)
	}
	t.Logf("the insert was refused: %v", err)
	if stored, err := renderTree(tree); err != nil || stored != before {
		t.Fatalf("the document reads %q (%v) after the refusal, want %q", stored, err, before)
	}
}

// A row insert into a table with no alignment stores the bytes main stored, written rows and a
// short row padded alike, at the top level and in a quote: what the change gives a new cell is
// the alignment its column already had, and a column with none gives none.
func TestARowInsertIntoATableWithNoAlignmentStoresWhatMainStores(t *testing.T) {
	t.Parallel()
	const rows = "| **A11** | [new](https://e.test/a) |\n| A12 |"
	for _, test := range []struct {
		name, document string
		// want is what main 36267ca7 stored for the same insert.
		want string
	}{
		{"at the top level", "| Key | Value |\n| --- | --- |\n| A10 | old |\n",
			"| Key | Value |\n| --- | --- |\n| A10 | old |\n| **A11** | [new](https://e.test/a) |\n| A12 |  |\n"},
		{"in a quote", "> | Key | Value |\n> | --- | --- |\n> | A10 | old |\n",
			"> | Key | Value |\n> | --- | --- |\n> | A10 | old |\n> | **A11** | [new](https://e.test/a) |\n> | A12 |  |\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.document)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAlone(tree, model.EditOp{Op: "insert", After: "A10", Markdown: rows})
			if err != nil {
				t.Fatalf("insert the rows: %v", err)
			}
			if got := len(onlyTable(t, out).Children); got != 4 {
				t.Fatalf("the table holds %d rows, want the header, A10's and the two new ones", got)
			}
			stored, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			if stored != test.want {
				t.Fatalf("the insert stored\n%q\nwant main's\n%q", stored, test.want)
			}
		})
	}
}

// generatedCellPieces are what a generated cell is made of: plain text, code, links and escapes,
// and the lone delimiters that fuse with a mark beside them. Marks and links also wrap a cell of
// their own (generatedCell). No piece is a `|` (a cell past the table's width, refused before any
// read-back) or a cell of hyphens alone (a delimiter row, which is no row insert).
var generatedCellPieces = []string{
	"word", "two words", "x1", "Ünï", "1.", "#", "+", "!", ".", "(", ")", "a-b", "snake_case", "it's",
	"`c`", "`a b`", "``x`y``", "`a\\|b`", "`",
	"[t](https://e.test/p)", "[t](u \"title\")", "<https://e.test>", "www.e.test", "https://e.test/x", "a@b.test",
	`\*`, `\_`, `\|`, `\\`, `\[`, `\]`, "\\`", `\~`, "&amp;", "&#42;", `\<`, "<", ">", "[", "]", "*", "_", "**", "~",
}

// generatedMarks are the spellings a generated cell wraps a cell of its own in.
var generatedMarks = []string{"*%s*", "_%s_", "**%s**", "__%s__", "***%s***", "~~%s~~", "~%s~", "[%s](https://e.test)"}

// generatedCell is a cell's markdown of one to four parts, next to each other or a space apart,
// each a piece or, under depth two, a mark around a generated cell of its own.
func generatedCell(random *rand.Rand, depth int) string {
	var cell strings.Builder
	for range 1 + random.IntN(4) {
		if cell.Len() > 0 && random.IntN(2) == 0 {
			cell.WriteString(" ")
		}
		if depth < 2 && random.IntN(3) == 0 {
			fmt.Fprintf(&cell, generatedMarks[random.IntN(len(generatedMarks))], generatedCell(random, depth+1))
			continue
		}
		cell.WriteString(generatedCellPieces[random.IntN(len(generatedCellPieces))])
	}
	return cell.String()
}

// generatedDelimiters are a column's delimiter cells: no alignment, left, centre and right.
var generatedDelimiters = []string{"---", ":--", ":-:", "--:"}

// Random rows inserted into random aligned tables of each host (rowInsertHosts) read back as the
// live tree the insert leaves, or are refused: none is stored reading back otherwise. Each table
// is one to four columns wide, at least one of them aligned, with one to three body rows; each
// insert writes one row of one to as many cells as the table is wide, before or after a body row
// or after the header row, anchored on a cell's text, and at least 1,000 of each host's 1,200 are
// stored. The refusals of the read-back (pmdoc.RefuseMisreadWrite), and any of the rows' own parse,
// are counted apart and logged. The test prints its seed, and DOCS_ROW_INSERT_SEED draws the same
// inserts again.
func TestGeneratedRowInsertsReadBackAsTheLiveDocument(t *testing.T) {
	t.Parallel()
	const insertsPerHost, storedPerHost = 1200, 1000
	seed := uint64(4345)
	if given := os.Getenv("DOCS_ROW_INSERT_SEED"); given != "" {
		parsed, err := strconv.ParseUint(given, 10, 64)
		if err != nil {
			t.Fatalf("DOCS_ROW_INSERT_SEED=%q is no seed: %v", given, err)
		}
		seed = parsed
	}
	t.Logf("the inserts' seed is %d: DOCS_ROW_INSERT_SEED=%d draws them again", seed, seed)
	random := rand.New(rand.NewPCG(seed, 0))
	started := time.Now()
	misread, refused, refusedOtherwise, storedAll, inserts := 0, 0, 0, 0, 0
	for _, host := range rowInsertHosts {
		stored := 0
		for range insertsPerHost {
			inserts++
			width, bodyRows := 1+random.IntN(4), 1+random.IntN(3)
			header, delimiters := make([]string, width), make([]string, width)
			aligned := random.IntN(width)
			for column := range width {
				header[column] = fmt.Sprintf("h%d", column+1)
				delimiters[column] = generatedDelimiters[random.IntN(len(generatedDelimiters))]
				if column == aligned {
					delimiters[column] = generatedDelimiters[1+random.IntN(3)]
				}
			}
			table := []string{"| " + strings.Join(header, " | ") + " |", "| " + strings.Join(delimiters, " | ") + " |"}
			for row := range bodyRows {
				cells := make([]string, width)
				for column := range width {
					cells[column] = fmt.Sprintf("r%dc%d", row+1, column+1)
				}
				table = append(table, "| "+strings.Join(cells, " | ")+" |")
			}
			cells := make([]string, 1+random.IntN(width))
			for column := range cells {
				cells[column] = generatedCell(random, 0)
			}
			op := model.EditOp{Op: "insert", Markdown: "| " + strings.Join(cells, " | ") + " |"}
			// Row 0 is the header, which no row may stand before.
			anchor := random.IntN(bodyRows + 1)
			quote, side := fmt.Sprintf("h%d", 1+random.IntN(width)), "after"
			if anchor > 0 {
				quote = fmt.Sprintf("r%dc%d", anchor, 1+random.IntN(width))
			}
			if anchor > 0 && random.IntN(2) == 0 {
				op.Before, side = quote, "before"
			} else {
				op.After = quote
			}
			document := host.write(table)
			tree, err := parseInput(document)
			if err != nil {
				t.Fatalf("seed %d: the document %q does not parse: %v", seed, document, err)
			}
			out, err := applyAlone(tree, op)
			var invalid *ErrInvalidOp
			switch {
			case errors.As(err, &invalid) && invalid.Field == "markdown" && strings.Contains(invalid.Reason, pmdoc.ErrMisreadRendering.Error()):
				refused++
				if refused <= 3 {
					t.Logf("refused by the read-back in %s: %q: %v", host.name, op.Markdown, err)
				}
				continue
			case errors.As(err, &invalid) && invalid.Field == "markdown":
				// The rows' own parse refuses a shape it knows the two parsers read apart before
				// any read-back: nothing is stored, so nothing reads back otherwise.
				refusedOtherwise++
				if refusedOtherwise <= 3 {
					t.Logf("refused by the rows' parse in %s: %q: %v", host.name, op.Markdown, err)
				}
				continue
			case err != nil:
				t.Fatalf("seed %d: the row %q inserted %s %q into %q: %v, want it stored or refused on markdown", seed, op.Markdown, side, quote, document, err)
			}
			stored++
			if got := len(onlyTable(t, out).Children); got != bodyRows+2 {
				t.Fatalf("seed %d: the row %q inserted %s %q into %q left the table %d rows, want %d: it wrote no row", seed, op.Markdown, side, quote, document, got, bodyRows+2)
			}
			found, err := readsBackAsWritten(out)
			if err != nil {
				t.Fatal(err)
			}
			if found != "" {
				misread++
				if misread <= 5 {
					t.Errorf("seed %d: the row %q inserted %s %q into %q is stored as %s", seed, op.Markdown, side, quote, document, found)
				}
			}
		}
		if stored < storedPerHost {
			t.Fatalf("seed %d: %d of %d inserts into a table in %s were stored, want at least %d", seed, stored, insertsPerHost, host.name, storedPerHost)
		}
		storedAll += stored
	}
	t.Logf("%d inserts in %v: %d stored, %d of them reading back otherwise; %d refused by the read-back, %d by the rows' parse",
		inserts, time.Since(started).Round(time.Millisecond), storedAll, misread, refused, refusedOtherwise)
	if misread > 0 {
		t.Errorf("seed %d: %d of %d stored inserts read back otherwise, want none", seed, misread, storedAll)
	}
}
