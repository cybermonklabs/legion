package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// listedParents is, for each of offsets, the index of the nearest earlier block whose range holds
// it, -1 for none: a writer lists a block ahead of the blocks it holds, and a block of the same
// range as the one before it (a list of one item and that item's paragraph never share a type) is
// held by it.
func listedParents(blocks []ReadBlock) []int {
	parents := make([]int, len(blocks))
	for index, block := range blocks {
		parents[index] = -1
		for above := index - 1; above >= 0; above-- {
			if blocks[above].From <= block.From && block.To <= blocks[above].To {
				parents[index] = above
				break
			}
		}
	}
	return parents
}

// sameListing reports where read lists other blocks than want, a writer's: each block's type and
// range, and where read places it under another block than want's ranges nest it in.
func sameListing(t *testing.T, name, markdown string, read *VersionRead, want []ReadBlock) bool {
	t.Helper()
	parents := listedParents(want)
	if len(read.Blocks) != len(want) {
		t.Errorf("%s: %q reads %d blocks %+v, the writer lists %d %+v", name, markdown, len(read.Blocks), read.Blocks, len(want), want)
		return false
	}
	same := true
	for index, block := range read.Blocks {
		if block.Type != want[index].Type || block.From != want[index].From || block.To != want[index].To || block.Parent != parents[index] {
			t.Errorf("%s: block %d of %q reads as a %s at [%d,%d) under %d; the writer lists a %s at [%d,%d) (%q) under %d",
				name, index, markdown, block.Type, block.From, block.To, block.Parent, want[index].Type, want[index].From, want[index].To,
				markdown[max(0, want[index].From):max(0, want[index].To)], parents[index])
			same = false
		}
	}
	return same
}

// A version read places every block where the writer that wrote the version placed it: for this
// build's rendering of every corpus text, the blocks ReadVersion lists are the writer's block
// offsets (RenderWithBlockOffsets), each with its type, its range and the block holding it.
func TestAVersionReadPlacesEveryBlockWhereThisWriterDoes(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no corpus: %v", err)
	}
	texts, blocks := 0, 0
	for _, path := range paths {
		bytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := ParseRendering(string(bytes))
		if err != nil {
			continue
		}
		markdown, offsets, err := RenderWithBlockOffsets(tree)
		if err != nil {
			continue
		}
		read, err := ReadVersion(markdown)
		if err != nil || read == nil {
			t.Errorf("%s: this build's rendering %q does not read: %v", path, markdown, err)
			continue
		}
		want := make([]ReadBlock, len(offsets))
		for index, offset := range offsets {
			want[index] = ReadBlock{Type: offset.Type, From: offset.From, To: offset.To}
		}
		texts++
		blocks += len(want)
		sameListing(t, filepath.Base(path), markdown, read, want)
	}
	t.Logf("texts=%d blocks=%d", texts, blocks)
	if blocks == 0 {
		t.Fatal("no block was compared")
	}
}

// The engine writer's TestWriteEngineSpellings (version_read_test.go at
// ee75970a9b78406d95aeed99caac7bc55cf3a2b4, until the one-engine switch carries it) generates this
// fixture from this package's spelling inputs and testdata/corpus, run at the switch's head
// 70c915409e6b6536bade077e9ec086a5caddefc7. Counter-minted ids make the corpus comparison
// independent of randomly assigned identities.
func engineSpelledVersions(t *testing.T) []struct {
	Name     string      `json:"name"`
	Markdown string      `json:"markdown"`
	Blocks   []ReadBlock `json:"blocks"`
} {
	t.Helper()
	bytes, err := os.ReadFile("testdata/engine-spelled-versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Versions []struct {
			Name     string      `json:"name"`
			Markdown string      `json:"markdown"`
			Blocks   []ReadBlock `json:"blocks"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(bytes, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Versions) == 0 {
		t.Fatal("the fixture holds no version")
	}
	return fixture.Versions
}

// engineVersionsThisParserMayRefuse are the engine's renderings this build's parser may refuse
// (ErrSchema), each a reading difference between the two parsers: the block index reads no block
// of such a version, and answers each block it moved Unknown (refs.PlanBlocks).
var engineVersionsThisParserMayRefuse = map[string]bool{
	// The engine can write an empty list item on the line after a table, which this parser reads
	// as a row of the table and refuses.
	"corpus tables-then-empty-items.md": true,
}

// A version another build wrote in its own spelling is read with this build's parser, and every
// block is placed where that build's writer placed it, so an index row that build wrote names the
// slice this build cuts (refs.PlanBlocks). Only a rendering named as one this parser may refuse
// is refused.
func TestAVersionReadPlacesEveryBlockWhereTheEngineWriterDoes(t *testing.T) {
	t.Parallel()
	read, placed, refused := 0, 0, 0
	for _, version := range engineSpelledVersions(t) {
		got, err := ReadVersion(version.Markdown)
		if err != nil || got == nil {
			if !engineVersionsThisParserMayRefuse[version.Name] {
				t.Errorf("%s: this parser refuses the engine's rendering %q: %v", version.Name, version.Markdown, err)
			}
			refused++
			continue
		}
		read++
		if sameListing(t, version.Name, version.Markdown, got, version.Blocks) {
			placed++
		}
	}
	t.Logf("versions=%d placed whole=%d refused=%d", read, placed, refused)
}

// readPair reads two spellings and answers whether their blocks are listed alike - the same types
// under the same parents - and, block by block, whether each reads the same.
func readPair(t *testing.T, a, b string) []bool {
	t.Helper()
	same, why := pairedReadings(a, b)
	if why != "" {
		t.Fatal(why)
	}
	return same
}

// engineSpellingInputs is the text each version of engine-spelled-versions.json was rendered
// from, by its name: each two-build spelling class in both its spellings, alone and in a quote, a
// list item and two typed blocks, three versions of one document of every container, and each
// corpus text.
func engineSpellingInputs(t *testing.T) map[string]string {
	t.Helper()
	pairs := [][2]string{
		{"See [**RFC** [7231]](https://x.test) for details.\n", "See [**RFC** \\[7231\\]](https://x.test) for details.\n"},
		{"Plain &#126;a&#126;&#126; text.\n", "Plain \\~a\\~\\~ text.\n"},
		{"| header |\n| --- |\n| cell |\n", "| header |\n| ------ |\n| cell   |\n"},
		{"- a\n- b\n", "* a\n* b\n"},
		{"first\n\n---\n", "first\n\n***\n"},
		{"x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n", "x[^f1]\n\n[^f1]: > ```\n    > ```\n"},
		{":::callout{#c kind=\"note\" title=\"\"}\ntext\n:::\n", ":::callout{#c kind=\"note\" title}\ntext\n:::\n"},
		{"Write to [a@b.test](mailto:a@b.test).\n", "Write to <a@b.test>.\n"},
		{"see https://example.com/docs\n", "see <https://example.com/docs>\n"},
		{"> ```\n> a\n> \n> b\n> ```\n", "> ```\n> a\n>\n> b\n> ```\n"},
		{"* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n", "* [x] P\n\n  more\n\n  * [x] C\n  * [ ] D\n* [ ] S\n"},
		{"see [https://x.y/a\\<b](https://x.y/a<b)\n", "see [https://x.y/a\\<b](https://x.y/a\\<b)\n"},
		{"Intro *Sami&#32;****X****&#32;bold* end.\n", "Intro *Sami&#32;****X****&#32;bold* end.\n"},
	}
	const mixed = "See [**RFC** [7231]](https://x.test) for details.\n\n| header |\n| --- |\n| cell |\n\n- a\n- b\n\nfirst\n\n---\n\n" +
		"> - quoted\n> - list\n\n- outer\n  - inner one\n  - inner two\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- in\n- callout\n:::\n\nClosing paragraph.\n"
	inputs := map[string]string{
		"mixed v1": mixed,
		"mixed v2": strings.Replace(mixed, "Closing paragraph.", "Closing paragraph, reworded.", 1),
		"mixed v3": strings.Replace(strings.Replace(mixed, "Closing paragraph.", "Closing paragraph, reworded.", 1), "\nfirst\n", "\nfirst, again\n", 1),
	}
	for index, pair := range pairs {
		for spelling, text := range pair {
			body := strings.TrimSuffix(text, "\n")
			name := "compat " + string(rune('a'+index)) + " " + []string{"earlier", "this"}[spelling]
			inputs[name] = text + "\nZz qq.\n"
			inputs[name+" quoted"] = "> " + strings.ReplaceAll(body, "\n", "\n> ") + "\n"
			inputs[name+" listed"] = "- " + strings.ReplaceAll(body, "\n", "\n  ") + "\n"
			inputs[name+" checked"] = "::::check{#compat-check surface=\"api\" run=\"compatibility\"}\n" + text +
				"::::\n\n:::check{#sibling surface=\"api\" run=\"compatibility\"}\nSibling before change.\n:::\n"
			inputs[name+" decided"] = "::::::::decision{#compat-decision}\n" + text +
				"\nKept content before change.[^keep]\n::::::::\n\n[^keep]: Note.\n\nAn unrelated paragraph.\n"
		}
	}
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		bytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		inputs["corpus "+filepath.Base(path)] = string(bytes)
	}
	return inputs
}

// Two spellings of one tree read the same, block by block: this build's rendering and the engine
// writer's of each text, read with this build's parser. Each two-build spelling class (escapes,
// character references, table padding, bullet markers, rules, empty attributes, autolinks, blank
// quote lines, a blank line before a sublist), alone and in containers, and the document of every
// container, must read the same, and so must every corpus text but a rendering this parser may
// refuse and does. A strong mark's two delimiters read the same too.
func TestTwoSpellingsOfOneTreeReadTheSame(t *testing.T) {
	t.Parallel()
	inputs := engineSpellingInputs(t)
	required, corpus, refused := 0, 0, 0
	for _, version := range engineSpelledVersions(t) {
		input, known := inputs[version.Name]
		if !known {
			t.Fatalf("the fixture's %s has no input", version.Name)
		}
		if _, err := ReadVersion(version.Markdown); err != nil && engineVersionsThisParserMayRefuse[version.Name] {
			refused++
			continue
		}
		counter := 0
		tree, err := ParseRenderingWithBlockIDs(input, func() string {
			counter++
			return fmt.Sprintf("spelling-%d", counter)
		})
		if err != nil {
			t.Errorf("%s: %q does not read: %v", version.Name, input, err)
			continue
		}
		markdown, _, err := RenderWithBlockOffsets(tree)
		if err != nil {
			t.Fatal(err)
		}
		apart, why := readApart(markdown, version.Markdown)
		if apart {
			t.Errorf("%s: this build's %q and the engine's %q read apart: %s", version.Name, markdown, version.Markdown, why)
		} else if strings.HasPrefix(version.Name, "corpus ") {
			corpus++
		} else {
			required++
		}
	}
	t.Logf("required spellings read the same=%d corpus pairs read the same=%d refused=%d", required, corpus, refused)
	if apart, why := readApart("A **strong** word.\n", "A __strong__ word.\n"); apart {
		t.Errorf("a strong mark's two delimiters read apart: %s", why)
	}
}

func readApart(a, b string) (bool, string) {
	same, why := pairedReadings(a, b)
	if why != "" {
		return true, why
	}
	for index, equal := range same {
		if !equal {
			return true, fmt.Sprintf("block %d reads otherwise", index)
		}
	}
	return false, ""
}

func pairedReadings(a, b string) ([]bool, string) {
	left, err := ReadVersion(a)
	if err != nil || left == nil {
		return nil, fmt.Sprintf("the first does not read: %v", err)
	}
	right, err := ReadVersion(b)
	if err != nil || right == nil {
		return nil, fmt.Sprintf("the second does not read: %v", err)
	}
	if len(left.Blocks) != len(right.Blocks) {
		return nil, fmt.Sprintf("%d blocks against %d", len(left.Blocks), len(right.Blocks))
	}
	same := make([]bool, len(left.Blocks))
	for index := range left.Blocks {
		if left.Blocks[index].Type != right.Blocks[index].Type || left.Blocks[index].Parent != right.Blocks[index].Parent {
			return nil, fmt.Sprintf("block %d is a %s under %d against a %s under %d", index, left.Blocks[index].Type, left.Blocks[index].Parent, right.Blocks[index].Type, right.Blocks[index].Parent)
		}
		same[index] = left.SameReading(index, right, index)
	}
	return same, ""
}

// A change of the tree reads as a change of each block holding it, and of no block the change is
// outside: a word, a mark's range, a link's address, a heading's level, a code block's language, a
// list's start, a typed block's id, an item's nesting, a table column's alignment and an ask's
// written state, an attribute the server owns.
func TestAChangeOfTheTreeReadsAsAChangeOfTheBlocksHoldingIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, before, after string
		changed             []bool
	}{
		{name: "a word", before: "One.\n\nTwo.\n", after: "One.\n\nTwo, again.\n", changed: []bool{false, true}},
		{name: "a mark's range", before: "a **bc** d\n", after: "a **b**c d\n", changed: []bool{true}},
		{name: "a link's address", before: "[a](https://x.test/1)\n", after: "[a](https://x.test/2)\n", changed: []bool{true}},
		{name: "a heading's level", before: "# A\n\nb\n", after: "## A\n\nb\n", changed: []bool{true, false}},
		{name: "a code block's language", before: "```go\nx\n```\n", after: "```sh\nx\n```\n", changed: []bool{true}},
		{name: "a list's start", before: "1. a\n2. b\n", after: "3. a\n4. b\n", changed: []bool{true, false, false}},
		{name: "a typed block's id", before: ":::callout{#a kind=\"note\" title=\"T\"}\nx\n:::\n", after: ":::callout{#b kind=\"note\" title=\"T\"}\nx\n:::\n", changed: []bool{true, false}},
		{name: "a typed block's id in a quote", before: "> :::callout{#a kind=\"note\" title=\"T\"}\n> x\n> :::\n", after: "> :::callout{#b kind=\"note\" title=\"T\"}\n> x\n> :::\n", changed: []bool{true, true, false}},
		{name: "a table column's alignment", before: "| a |\n| --- |\n| b |\n", after: "| a |\n| :-- |\n| b |\n", changed: []bool{true}},
	} {
		same := readPair(t, row.before, row.after)
		if len(same) != len(row.changed) {
			t.Errorf("%s: %q lists %d blocks, want %d", row.name, row.before, len(same), len(row.changed))
			continue
		}
		for index := range same {
			if same[index] == row.changed[index] {
				t.Errorf("%s: block %d of %q read in %q: same %t, want %t", row.name, index, row.before, row.after, same[index], !row.changed[index])
			}
		}
	}
	nested, err := ReadVersion("- a\n  - b\n")
	if err != nil || nested == nil {
		t.Fatal(err)
	}
	flat, err := ReadVersion("- a\n- b\n")
	if err != nil || flat == nil {
		t.Fatal(err)
	}
	if nested.SameReading(0, flat, 0) {
		t.Errorf("a list nesting b under a reads as the list holding both side by side")
	}
	const ask = ":::ask{#d urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
	open, err := ReadVersion(ask)
	if err != nil || open == nil {
		t.Fatal(err)
	}
	answered, err := ReadVersion(strings.Replace(ask, `state="open"`, `state="answered"`, 1))
	if err != nil || answered == nil {
		t.Fatal(err)
	}
	if open.SameReading(0, answered, 0) {
		t.Errorf("an ask whose opening line says it is answered reads as the open ask")
	}
}

// A listing of this writer's rendering is placed in another writer's spelling of the same tree:
// each block keeps its id and type and takes its range there. A spelling of another tree - a
// word or a nesting changed - and a listing that is not the rendering's are placed nowhere.
func TestAListingIsPlacedInAnotherSpellingOfItsTree(t *testing.T) {
	t.Parallel()
	tree, err := ParseRendering("- a\n- b\n\n---\n\nClosing.\n")
	if err != nil {
		t.Fatal(err)
	}
	rendering, offsets, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	const respelled = "* a\n* b\n\n***\n\nClosing.\n"
	want := []struct{ nodeType, text string }{{"bullet_list", "* a\n* b"}, {"paragraph", "a"}, {"paragraph", "b"}, {"hr", "***"}, {"paragraph", "Closing."}}
	placed, ok := PlacedIn(respelled, rendering, blocks)
	if !ok || len(placed) != len(want) {
		t.Fatalf("this writer's %q with blocks %+v is placed in %q as %+v (%t), want %d blocks", rendering, blocks, respelled, placed, ok, len(want))
	}
	for index, block := range placed {
		if block.ID != blocks[index].ID || block.Type != want[index].nodeType || respelled[block.From:block.To] != want[index].text {
			t.Errorf("block %d is %s, a %s at %q; want %s, a %s at %q", index, block.ID, block.Type, respelled[block.From:block.To],
				blocks[index].ID, want[index].nodeType, want[index].text)
		}
	}
	for _, other := range []string{"* a\n* c\n\n***\n\nClosing.\n", "* a\n  * b\n\n***\n\nClosing.\n"} {
		if placed, ok := PlacedIn(other, rendering, blocks); ok {
			t.Errorf("%q, another tree, is placed as %q: %+v", other, rendering, placed)
		}
	}
	shifted := append([]model.ArtifactBlock(nil), blocks...)
	shifted[1].From++
	if placed, ok := PlacedIn(respelled, rendering, shifted); ok {
		t.Errorf("a listing that is not the rendering's is placed: %+v", placed)
	}
}

// A whole-document write's read-back carries the positioned read of the exact bytes it stores, the
// read the block plan shares (refs.VersionBlocks.Read) rather than parsing them again.
func TestAWrittenReadBackKeepsItsPositionedRead(t *testing.T) {
	t.Parallel()
	_, back, err := ParseWritten("- a\n- b\n\nA **marked** paragraph.\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ReadVersion(back.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	if back.Read == nil || back.Read.Markdown != back.Markdown || len(back.Read.Blocks) != len(want.Blocks) {
		t.Fatalf("the write's read-back of %q has no matching positioned read: %+v", back.Markdown, back.Read)
	}
	for index, block := range want.Blocks {
		if back.Read.Blocks[index] != block || !back.Read.SameReading(index, want, index) {
			t.Errorf("the write's read-back gives block %d as %+v, want %+v with the same reading", index, back.Read.Blocks[index], block)
		}
	}
}

// A stored version whose lines end in CR LF is read at the bytes it stores: the parse reads the
// line feeds alone (LineFeeds), and every range is mapped back over each CR LF the parse joined
// (storedOffsets). No corpus text holds a CR LF, so only this row reads one.
func TestAVersionReadPlacesEveryBlockInTheBytesACarriageReturnStores(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"One.\r\n\r\nTwo.\r\n", "# H\r\n\r\nOne.\r\n", "> Q\r\n\r\nOne.\r\n"} {
		read, err := ReadVersion(markdown)
		if err != nil {
			t.Fatalf("%q does not read: %v", markdown, err)
		}
		for index, block := range read.Blocks {
			if block.From < 0 || block.To < block.From || block.To > len(markdown) {
				t.Errorf("%q block %d is placed at [%d,%d)", markdown, index, block.From, block.To)
				continue
			}
			if held := markdown[block.From:block.To]; strings.Contains(held, "\r") {
				t.Errorf("%q block %d holds a carriage return: %q at [%d,%d)", markdown, index, held, block.From, block.To)
			}
		}
	}
}

// Each of these reads as this writer writes it, as every corpus text does. They are the shapes the
// corpus holds none of: a table that opens a list item's later line and holds no body row, whose
// delimiter row stands past the line g.Pos() names, and a typed block another typed block holds
// through a quote, a list item and a footnote, whose end is its own and not the outer block's.
func TestAVersionReadPlacesTheShapesTheCorpusHoldsNoneOf(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]string{
		"header-only table in a tight task item":  "- [x] Task\n  | a |\n  | --- |\n",
		"header-only table in a list item":        "- Item\n\n  | a |\n  | --- |\n",
		"header-only table in a quote":            "> | a |\n> | --- |\n",
		"unclosed typed block in a quoted outer":  "::::callout{#outer}\n> :::callout{#inner}\n> Body.\n::::\n",
		"unclosed typed block in an item's outer": "::::callout{#outer}\n- :::callout{#inner}\n  Body.\n::::\n",
	} {
		tree, err := ParseRendering(stored)
		if err != nil {
			t.Errorf("%s: %q does not parse: %v", name, stored, err)
			continue
		}
		markdown, offsets, err := RenderWithBlockOffsets(tree)
		if err != nil {
			t.Errorf("%s: %q does not render: %v", name, stored, err)
			continue
		}
		read, err := ReadVersion(markdown)
		if err != nil || read == nil {
			t.Errorf("%s: %q does not read: %v", name, markdown, err)
			continue
		}
		want := make([]ReadBlock, len(offsets))
		for index, offset := range offsets {
			want[index] = ReadBlock{Type: offset.Type, From: offset.From, To: offset.To}
		}
		sameListing(t, name, markdown, read, want)
	}
}
