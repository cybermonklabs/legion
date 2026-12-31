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

type rowInsertHost struct {
	name  string
	write func(table []string) string
}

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

func cellAlignment(cell *pmdoc.Node) any {
	core, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
	if alignment, held := core.Alignment.Get(); held {
		return alignment
	}
	return nil
}

func TestARowInsertTakesItsColumnsAlignment(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		host  rowInsertHost
		table []string
		row   string
		want  []any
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestARowInsertIntoATableWithNoAlignmentStoresWhatMainStores(t *testing.T) {
	t.Parallel()
	const rows = "| **A11** | [new](https://e.test/a) |\n| A12 |"
	for _, test := range []struct {
		name, document string
		want           string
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

var generatedCellPieces = []string{
	"word", "two words", "x1", "Ünï", "1.", "#", "+", "!", ".", "(", ")", "a-b", "snake_case", "it's",
	"`c`", "`a b`", "``x`y``", "`a\\|b`", "`",
	"[t](https://e.test/p)", "[t](u \"title\")", "<https://e.test>", "www.e.test", "https://e.test/x", "a@b.test",
	`\*`, `\_`, `\|`, `\\`, `\[`, `\]`, "\\`", `\~`, "&amp;", "&#42;", `\<`, "<", ">", "[", "]", "*", "_", "**", "~",
}

var generatedMarks = []string{"*%s*", "_%s_", "**%s**", "__%s__", "***%s***", "~~%s~~", "~%s~", "[%s](https://e.test)"}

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

var generatedDelimiters = []string{"---", ":--", ":-:", "--:"}

// rowInsertTable is the table the generated inserts write into: a header row h1, h2, ... over
// delimiters, then bodyRows rows whose cells name their row and column (r1c1, r1c2, ...).
func rowInsertTable(delimiters []string, bodyRows int) []string {
	header := make([]string, len(delimiters))
	for column := range header {
		header[column] = fmt.Sprintf("h%d", column+1)
	}
	table := []string{"| " + strings.Join(header, " | ") + " |", "| " + strings.Join(delimiters, " | ") + " |"}
	for row := range bodyRows {
		cells := make([]string, len(delimiters))
		for column := range cells {
			cells[column] = fmt.Sprintf("r%dc%d", row+1, column+1)
		}
		table = append(table, "| "+strings.Join(cells, " | ")+" |")
	}
	return table
}

// rowInsertParses holds the parse of each document the generated inserts write into, by its text.
// The inserts draw many documents more than once, so each document is parsed once, and each insert
// writes into a copy of its own (fresh): applyAlone writes into the tree it is given.
type rowInsertParses map[string]*pmdoc.Node

// fresh is a copy of document's parse with block ids of its own, minted on the blocks a parse
// mints them on, as a parse of its own would give it.
func (parses rowInsertParses) fresh(document string) (*pmdoc.Node, error) {
	parsed, ok := parses[document]
	if !ok {
		var err error
		if parsed, err = parseInput(document); err != nil {
			return nil, err
		}
		parses[document] = parsed
	}
	tree := pmdoc.CloneTree(parsed)
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		node.Attrs.BlockID = pmdoc.Attr[string]{}
		return true
	})
	pmdoc.EnsureBlockIDs(tree)
	return tree, nil
}

func TestGeneratedRowInsertsReadBackAsTheLiveDocument(t *testing.T) {
	t.Parallel()
	seenBefore, comparedBefore, changedBefore := pmdoc.PlainTableCellAuditCounts()
	refusalsAudited := 0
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
	parses := rowInsertParses{}
	misread, refused, refusedOtherwise, storedAll, inserts := 0, 0, 0, 0, 0
	for _, host := range rowInsertHosts {
		stored := 0
		for range insertsPerHost {
			inserts++
			width, bodyRows := 1+random.IntN(4), 1+random.IntN(3)
			delimiters := make([]string, width)
			aligned := random.IntN(width)
			for column := range width {
				delimiters[column] = generatedDelimiters[random.IntN(len(generatedDelimiters))]
				if column == aligned {
					delimiters[column] = generatedDelimiters[1+random.IntN(3)]
				}
			}
			cells := make([]string, 1+random.IntN(width))
			for column := range cells {
				cells[column] = generatedCell(random, 0)
			}
			op := model.EditOp{Op: "insert", Markdown: "| " + strings.Join(cells, " | ") + " |"}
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
			document := host.write(rowInsertTable(delimiters, bodyRows))
			tree, err := parses.fresh(document)
			if _, _, changed := pmdoc.PlainTableCellAuditCounts(); changed != changedBefore {
				t.Fatal("table-cell audit found different emitted bytes while preparing a fixture")
			}
			if err != nil {
				t.Fatalf("seed %d: the document %q does not parse: %v", seed, document, err)
			}
			seenBeforeWrite, comparedBeforeWrite, _ := pmdoc.PlainTableCellAuditCounts()
			out, err := applyAlone(tree, op)
			seenAfterWrite, comparedAfterWrite, changed := pmdoc.PlainTableCellAuditCounts()
			if changed != changedBefore {
				t.Fatal("table-cell audit found different emitted bytes while applying an insert")
			}
			var invalid *ErrInvalidOp
			switch {
			case errors.As(err, &invalid) && invalid.Field == "markdown" && strings.Contains(invalid.Reason, pmdoc.ErrMisreadRendering.Error()):
				if seenAfterWrite <= seenBeforeWrite || comparedAfterWrite <= comparedBeforeWrite {
					t.Fatalf("a read-back refusal did not exercise both rendering arms for its plain cells")
				}
				refusalsAudited++
				refused++
				if refused <= 3 {
					t.Logf("refused by the read-back in %s: %q: %v", host.name, op.Markdown, err)
				}
				continue
			case errors.As(err, &invalid) && invalid.Field == "markdown":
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
	t.Logf("%d inserts into %d documents in %v: %d stored, %d of them reading back otherwise; %d refused by the read-back, %d by the rows' parse",
		inserts, len(parses), time.Since(started).Round(time.Millisecond), storedAll, misread, refused, refusedOtherwise)
	seen, compared, changed := pmdoc.PlainTableCellAuditCounts()
	if changed != changedBefore {
		t.Fatal("table-cell audit found different emitted bytes while independently reading an insert back")
	}
	if compared <= comparedBefore || seen-seenBefore <= compared-comparedBefore {
		t.Fatalf("table-cell audit saw %d cells and compared %d, want both paths", seen-seenBefore, compared-comparedBefore)
	}
	if refused == 0 || refusalsAudited != refused {
		t.Fatalf("audited %d of %d read-back refusals, want all of a nonempty population", refusalsAudited, refused)
	}
	t.Logf("table-cell audit saw %d cells, compared %d actual direct writes, and covered %d read-back refusals",
		seen-seenBefore, compared-comparedBefore, refusalsAudited)
	if misread > 0 {
		t.Errorf("seed %d: %d of %d stored inserts read back otherwise, want none", seed, misread, storedAll)
	}
}

// The generated inserts write into copies of one parse of each document (rowInsertParses). On each
// host, a table of every alignment with one to three body rows holds every node kind and attribute
// those documents hold. There a copy reads as a parse of its own: the same tree, with block ids of
// its own on the same blocks. An insert into the copy leaves the parse it came from as it was.
func TestARowInsertsCopyOfItsDocumentReadsAsItsOwnParse(t *testing.T) {
	t.Parallel()
	for _, host := range rowInsertHosts {
		for bodyRows := 1; bodyRows <= 3; bodyRows++ {
			document := host.write(rowInsertTable(generatedDelimiters, bodyRows))
			parses := rowInsertParses{}
			first, err := parses.fresh(document)
			if err != nil {
				t.Fatalf("the document %q does not parse: %v", document, err)
			}
			parsed := parses[document]
			parsedIDs := blockIDsOf(parsed)
			own, err := parseInput(document)
			if err != nil {
				t.Fatal(err)
			}
			copied, err := parses.fresh(document)
			if err != nil {
				t.Fatal(err)
			}
			if !copied.Equal(own) {
				t.Fatalf("in %s, a copy of the parse of %q reads otherwise than a parse of its own", host.name, document)
			}
			taken := make(map[string]bool)
			for _, id := range slices.Concat(parsedIDs, blockIDsOf(first)) {
				taken[id] = id != ""
			}
			ownIDs := blockIDsOf(own)
			for index, id := range blockIDsOf(copied) {
				if (id == "") != (ownIDs[index] == "") {
					t.Fatalf("in %s, node %d of a copy of the parse of %q holds block id %q, and %q in a parse of its own", host.name, index, document, id, ownIDs[index])
				}
				if taken[id] {
					t.Fatalf("in %s, node %d of a copy of the parse of %q holds block id %q, which the parse or another copy holds too", host.name, index, document, id)
				}
				taken[id] = id != ""
			}
			if _, err := applyAlone(copied, model.EditOp{Op: "insert", After: "h1", Markdown: "| new |"}); err != nil {
				t.Fatalf("in %s, insert a row into a copy of the parse of %q: %v", host.name, document, err)
			}
			if !parsed.Equal(own) || !slices.Equal(blockIDsOf(parsed), parsedIDs) {
				t.Fatalf("in %s, an insert into a copy of the parse of %q changed the parse", host.name, document)
			}
		}
	}
}

// blockIDsOf lists the block id of each node of tree in Walk's order, "" for a node without one.
func blockIDsOf(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		ids = append(ids, node.ID())
		return true
	})
	return ids
}
