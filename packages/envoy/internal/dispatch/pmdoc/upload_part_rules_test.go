//go:build testhooks

package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

const uploadProse = "A paragraph of prose that no upload changes, long enough to hold the larger half of the text."

func storedForUpload(t *testing.T, markdown string) *RenderedDocument {
	t.Helper()
	doc, _, _, err := ParseWritten(markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, rendered := readWhole(t, "the stored text", doc)
	if !rendered || !stored.Layout.Reading().Known() {
		t.Fatalf("the stored text does not read back as itself:\n%s", markdown)
	}
	return stored
}

func uploadTable(rows ...string) string {
	return "| Name | Value |\n| --- | --- |\n" + strings.Join(rows, "\n")
}

func TestWhichUploadsTheirPartsDecide(t *testing.T) {
	t.Parallel()
	prose := strings.Repeat(uploadProse+"\n\n", 12)
	rows := make([]string, 60)
	for index := range rows {
		rows[index] = fmt.Sprintf("| row %d | a value of some words |", index)
	}
	table := uploadTable(rows...)
	const after = "\n\nAfter."
	steps := make([]string, 40)
	for index := range steps {
		steps[index] = fmt.Sprintf("Step %d. %s", index, uploadProse)
	}
	task := ":::plan_task{#task}\n" + strings.Join(steps, "\n\n") + "\n:::"
	taskTable := ":::plan_task{#task}\nThe rows.\n\n" + table + "\n\nThe end.\n:::"
	noteTable := ":::callout{#note kind=\"note\" title=\"T\"}\nThe rows.\n\n" + table + "\n\nThe end.\n:::"
	noted := strings.NewReplacer("Step 20.", "Step 20[^n].", "Step 30.", "[^n]: Step 30.").Replace(task)
	const callout = ":::plan_task{#callout}\nThe first paragraph.\n\nThe second paragraph of it.\n\nThe third paragraph.\n:::"
	changedRows := func(change func(rows []string) []string) string { return uploadTable(change(slices.Clone(rows))...) }
	for _, test := range []struct {
		name, stored, upload string
		byParts              bool
	}{
		{"a rule that does not open the document", prose + "---\n\n---\n\nThe end.", prose + "---\n\n> ---\n\nThe end.", true},
		{"a call of a footnote that is defined elsewhere", "A call[^n] here.\n\n" + prose + "[^n]: The definition.", "A call[^n] there.\n\n" + prose + "[^n]: The definition.", true},
		{"a text that looks like a call of a footnote", "A word.\n\n" + prose + "A call[^n].\n\n[^n]: The definition.", "A \\[^n] word.\n\n" + prose + "A call[^n].\n\n[^n]: The definition.", true},
		{"an item after a list", "- one\n- two\n\n" + prose + "The end.", "- one\n- two\n\n\n- three\n\n" + prose + "The end.", true},
		{"blocks that change beside each other", "First.\n\nSecond.\n\nThird.\n\n" + prose + "The end.", "First!\n\nSecond.\n\nThird!\n\n" + prose + "The end.", true},
		{"a typed block that moves", ":::callout{#moves kind=\"note\" title=\"T\"}\nText.\n:::\n\n" + prose + "The end.", prose + ":::callout{#moves kind=\"note\" title=\"T\"}\nText.\n:::\n\nThe end.", true},
		{"some rows of a table", table + after, changedRows(func(rows []string) []string { rows[3], rows[40] = "| three | 3 |", "| forty |"; return rows }) + after, true},
		{"a row between two rows", table + after, changedRows(func(rows []string) []string { return slices.Insert(rows, 20, "| between | `a \\| b` |") }) + after, true},
		{"a row less", table + after, changedRows(func(rows []string) []string { return slices.Delete(rows, 20, 21) }) + after, true},
		{"the first and the last row", table + after, changedRows(func(rows []string) []string {
			rows[0], rows[59] = "| first | 1 |", "| last | 2 |"
			return rows
		}) + after, true},
		{"a document that is one table", table, changedRows(func(rows []string) []string { return slices.Delete(rows, 20, 21) }), true},
		{"a paragraph in a large block", task + after, strings.Replace(task, "Step 20.", "Another step.", 1) + after, true},
		{"the first and the last paragraph in a large block", task + after, strings.NewReplacer("Step 0.", "The first step.", "Step 39.", "The last step.").Replace(task) + after, true},
		{"a block that is one document", task, strings.Replace(task, "Step 20.", "Another step.", 1), true},
		{"a row of a table in a large block", taskTable + after, strings.Replace(taskTable, "| row 9 |", "| row nine |", 1) + after, true},
		{"a call of a footnote in a large block", task + after + "\n\nA call[^n].\n\n[^n]: The definition.", strings.Replace(task, "Step 20.", "Step 20[^n].", 1) + after + "\n\nA call[^n].\n\n[^n]: The definition.", true},
		{"a row of a table in a large callout", noteTable + after, strings.Replace(noteTable, "| row 9 |", "| row nine |", 1) + after, true},
		{"a call of a footnote that its own block defines", noted + after, strings.Replace(noted, "Step 20[^n].", "Another step[^n].", 1) + after, true},
		{"a large block and a paragraph further on", task + after + "\n\nBeside.\n\nThe end.", strings.Replace(task, "Step 20.", "Another step.", 1) + after + "\n\nBeside.\n\nThe last words.", true},
		{"an item beside a list before a block that gets shorter", prose + "Before.\n\n- an item\n\n" + callout, prose + "- one more\n\n- an item\n\n" + strings.Replace(callout, "The second paragraph of it.\n\n", "", 1), true},
		{"the first line of a large block", task + after, strings.Replace(task, "{#task", "{#other", 1) + after, false},
		{"a call of a footnote in a row", table + "\n\nA call[^n].\n\n[^n]: The definition.", changedRows(func(rows []string) []string { rows[9] = "| nine[^n] | 9 |"; return rows }) + "\n\nA call[^n].\n\n[^n]: The definition.", true},
		{"a paragraph before a large table", "Before.\n\n" + table, "Before it.\n\n" + table, true},
		{"a paragraph after a large table", table + "\n\nAfter.", table + "\n\nAfter it.", true},
		{"a large table and both paragraphs beside it", "Before.\n\n" + table + "\n\nBetween.\n\n" + table + "\n\nAfter.", "Before it.\n\n" + table + "\n\nBetween them.\n\n" + table + "\n\nAfter it.", true},
		{"a line in the place of a table's second line", "Before.\n\n" + table + "\n\n" + prose + prose + prose + prose, "Before.\n\n" + strings.Replace(table, "| --- | --- |", "| --- |", 1) + "\n\n" + prose + prose + prose + prose, true},
		{"half of the text", prose + "The end.", prose[:len(prose)/2] + strings.ToUpper(prose[len(prose)/2:]) + "The end.", false},
		{"a definition of a link", "A [word].\n\n" + prose + "The end.", "A [word].\n\n" + prose + "[word]: https://example.com/\n\nThe end.", false},
		{"another definition of a footnote", "A call[^n].\n\n" + prose + "[^n]: The definition.", "A call[^n].\n\n" + prose + "[^n]: Another definition.", true},
		{"a zero byte", "A word.\n\n" + prose, "A \x00 word.\n\n" + prose, false},
		{"an id that stands twice", ":::callout{#one kind=\"note\" title=\"T\"}\nText.\n:::\n\n" + prose + ":::callout{#two kind=\"note\" title=\"T\"}\nText.\n:::", ":::callout{#one kind=\"note\" title=\"T\"}\nText.\n:::\n\n" + prose + ":::callout{#one kind=\"note\" title=\"T\"}\nText.\n:::", false},
		{"an empty text", "A word.", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stored := storedForUpload(t, test.stored)
			check := uploadCheck{t: t}
			check.upload(test.name, stored, test.upload)
			if byParts := check.byParts == 1; byParts != test.byParts {
				t.Errorf("the parts decide the upload: %t, want %t", byParts, test.byParts)
			}
		})
	}
}

func TestPartsThatFitTheLimitsOnlyAloneLeaveTheUploadToTheWholeText(t *testing.T) {
	t.Parallel()
	wide := strings.Repeat("| a ", 200) + "|\n" + strings.Repeat("| --- ", 200) + "|\n"
	for name, part := range map[string]string{
		"elements":        strings.TrimSpace(strings.Repeat("*a* ", MaxDocumentElements/5)),
		"nodes":           strings.Repeat(")_", 3*MaxDocumentElements/5),
		"cells of tables": wide + strings.Repeat("| a |\n", 30),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prose := strings.Repeat(uploadProse+strings.Repeat(" "+uploadProse, 39)+"\n\n", 6*len(part)/(40*len(uploadProse))+1)
			text := func(first, second string) string {
				return first + "\n\nBeside.\n\n" + prose + "Beside.\n\n" + second + "\n\nThe end."
			}
			check := uploadCheck{t: t}
			stored := storedForUpload(t, text("First.", "Second."))
			check.upload("one part", stored, text(part, "Second."))
			if check.byParts != 1 || check.refused != 0 {
				t.Errorf("one part: read by parts %d, refused %d; want 1 and 0", check.byParts, check.refused)
			}
			check.upload("two parts", stored, text(part, part))
			if check.byParts != 1 || check.refused != 1 {
				t.Errorf("two parts: read by parts %d, refused %d; want neither more by parts, and one refused", check.byParts, check.refused)
			}
		})
	}
}

func TestOnlyACountedTextOfTheSameTreeDecidesAnUpload(t *testing.T) {
	t.Parallel()
	stored := storedForUpload(t, "A word.\n\n"+strings.Repeat(uploadProse+"\n\n", 4))
	upload := strings.Replace(stored.Markdown, "A word.", "Another word.", 1)
	other := cloneNode(stored.Tree)
	other.Children[0].Children[0].Text = "Words of an open page."
	uncounted, changed := *stored, *stored
	layout := *stored.Layout
	layout.reading = TextReading{}
	uncounted.Layout = &layout
	changed.Schema = Schema{}
	for _, test := range []struct {
		name    string
		stored  *RenderedDocument
		live    *Node
		byParts bool
	}{
		{"the stored tree", stored, stored.Tree, true},
		{"an equal tree", stored, cloneNode(stored.Tree), true},
		{"a page with other words", stored, other, false},
		{"no tree", stored, nil, false},
		{"a text that was not counted", &uncounted, stored.Tree, false},
		{"a text of another schema", &changed, stored.Tree, false},
	} {
		if _, _, _, byParts := test.stored.ParseWrittenParts(upload, test.live); byParts != test.byParts {
			t.Errorf("%s: the parts decide the upload: %t, want %t", test.name, byParts, test.byParts)
		}
	}
}

func TestAnUploadDropsTheEmptyParagraphsThatItsPartsPassOver(t *testing.T) {
	t.Parallel()
	doc := cloneNode(storedForUpload(t, "First.\n\nSecond.\n\n"+strings.Repeat(uploadProse+"\n\n", 6)).Tree)
	for _, at := range []int{6, 1, 1} {
		doc.Children = slices.Insert(doc.Children, at, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(MintBlockID())}})
	}
	stored, rendered := readWhole(t, "a document with empty paragraphs", doc)
	if !rendered {
		t.Fatal("the document does not render")
	}
	check := uploadCheck{t: t}
	check.upload("beside empty paragraphs", stored, strings.Replace(stored.Markdown, "Second.", "Another.", 1))
	check.upload("before empty paragraphs", stored, strings.Replace(stored.Markdown, "First.", "Another.", 1))
	if check.byParts != 2 {
		t.Errorf("%d of 2 uploads were read by their parts", check.byParts)
	}
}

func TestAPartGrowsOverTheBlocksThatReadOtherwiseBesideIt(t *testing.T) {
	t.Parallel()
	prose := strings.Repeat(uploadProse+"\n\n", 6)
	stored := storedForUpload(t, prose+"Before.\n\n- one\n\nBetween.\n\n- two\n\nAfter.\n\n"+prose)
	between := strings.Index(stored.Markdown, "Between.\n\n")
	markdown := strings.Replace(stored.Markdown, "Between.\n\n", "", 1)
	upload, ok := stored.uploadOf(markdown, stored.Tree)
	if !ok {
		t.Fatal("the parts cannot decide the upload")
	}
	block := upload.blockAt(between)
	upload.parts = upload.parts[:1]
	upload.parts[0].Stored.Start, upload.parts[0].Stored.End = between, between+len("Between.\n\n")
	upload.parts[0].New.Start, upload.parts[0].New.End = between, between
	upload.windows = []uploadWindow{{blocks: blockSpan{block, block + 1}}}
	if !upload.readWindows() {
		t.Fatal("the part was not read")
	}
	if got, want := upload.windows[0].blocks, (blockSpan{block - 1, block + 2}); got != want {
		t.Errorf("the part holds the blocks %+v, want %+v", got, want)
	}
	whole, _, _, err := ParseWritten(markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := treeText(withoutUntypedIDs(&Node{Type: "doc", Children: upload.written()})), treeText(withoutUntypedIDs(whole)); got != want {
		t.Errorf("the grown part makes\n%s\nand the whole text\n%s", got, want)
	}
}

func TestATableWhoseRowsReadOtherwiseIsReadWhole(t *testing.T) {
	t.Parallel()
	table := uploadTable("| one | 1 |", "| two | 2 |", "| three | 3 |", "| four | 4 |", "| five | 5 |")
	stored := storedForUpload(t, table+"\n\n"+strings.Repeat(uploadProse+"\n\n", 8))
	upload, ok := stored.uploadOf(strings.Replace(stored.Markdown, "| three | 3 |", "| drei | 3 |", 1), stored.Tree)
	if !ok {
		t.Fatal("the parts cannot decide the upload")
	}
	for _, test := range []struct {
		name, lines string
		byRows      bool
	}{
		{"the rows beside it are the stored ones", "| two | 2 |\n| drei | 3 |\n| four | 4 |\n", true},
		{"the row before it is another one", "| zwei | 2 |\n| drei | 3 |\n| four | 4 |\n", false},
		{"the row after it is another one", "| two | 2 |\n| drei | 3 |\n| vier | 4 |\n", false},
		{"its lines end the table", "| two | 2 |\n\nA paragraph.\n\n| four | 4 |\n", false},
		{"it holds no row", "", false},
	} {
		if _, byRows := upload.readRows(0, []changedRows{{blockSpan{2, 5}, test.lines}}); byRows != test.byRows {
			t.Errorf("%s: the table was read by its rows: %t, want %t", test.name, byRows, test.byRows)
		}
	}
}

func TestUploadsThatReachFurtherReadByParts(t *testing.T) {
	t.Parallel()
	check := uploadCheck{t: t}
	prose := strings.Repeat(uploadProse+"\n\n", 12)
	for _, upload := range uploadtest.Uploads(t) {
		for _, beside := range [][2]string{{"", ""}, {"", "\n\n" + prose}, {prose, ""}} {
			doc, _, _, err := ParseWritten(beside[0]+upload.Stored+beside[1], nil)
			if err != nil {
				continue
			}
			if stored, rendered := readWhole(t, upload.Name, doc); rendered {
				check.upload(upload.Name, stored, beside[0]+upload.Uploaded+beside[1])
			}
		}
	}
	t.Logf("%d uploads, %d refused, %d read by parts", check.uploads, check.refused, check.byParts)
	if 3*check.byParts < check.uploads {
		t.Errorf("%d of %d uploads were read by their parts, want a third", check.byParts, check.uploads)
	}
}
