package pmdoc

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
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

// goSpelledVersions is testdata/go-spelled-versions.json: each text of spellingInputs as the Go
// writer of the release before the editor's engine wrote it, read with that build's ParseRendering
// and written with its RenderWithBlockOffsets, with the type and range of each block that writer
// listed. rendererVersion is that build's RendererVersion.
func goSpelledVersions(t *testing.T) []struct {
	Name     string      `json:"name"`
	Markdown string      `json:"markdown"`
	Blocks   []ReadBlock `json:"blocks"`
} {
	t.Helper()
	bytes, err := os.ReadFile("testdata/go-spelled-versions.json")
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

// goVersionsThisParserRefuses are the Go writer's renderings this build's parser refuses
// (ErrSchema), each a reading difference between the two parsers: the block index reads no block
// of such a version, and answers each block it moved Unknown (refs.PlanBlocks).
var goVersionsThisParserRefuses = map[string]bool{}

// A version another build wrote in its own spelling is read with this build's parser, and every
// block is placed where that build's writer placed it, so an index row that build wrote names the
// slice this build cuts (refs.PlanBlocks). The renderings this parser refuses are exactly the
// known ones.
func TestAVersionReadPlacesEveryBlockWhereTheGoWriterDoes(t *testing.T) {
	t.Parallel()
	read, placed := 0, 0
	for _, version := range goSpelledVersions(t) {
		got, err := ReadVersion(version.Markdown)
		refused := err != nil || got == nil
		if refused != goVersionsThisParserRefuses[version.Name] {
			t.Errorf("%s: the Go writer's rendering %q is refused %t (%v), the known refusals say %t",
				version.Name, version.Markdown, refused, err, goVersionsThisParserRefuses[version.Name])
		}
		if refused {
			continue
		}
		read++
		if sameListing(t, version.Name, version.Markdown, got, version.Blocks) {
			placed++
		}
	}
	t.Logf("versions=%d placed whole=%d", read, placed)
}

// A list, a list item or a footnote definition ends where its last block ends, though the parser
// runs it on over the marker lines after that block; a quote starts on its first line holding more
// than its marker. The ranges are those the Go writer listed for a quote holding a list and a
// callout holding a list, each list's items spread by a marker line.
func TestAContainerIsPlacedAtTheBlocksItHolds(t *testing.T) {
	t.Parallel()
	const quote = "> - alpha\n> \n>\n> - bravo\n>\n> :::callout{#t4 kind=\"note\" title=\"T\"}\n> - charlie\n> \n>\n> - delta\n> :::\n"
	read, err := ReadVersion(quote)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ nodeType, text string }{
		{"blockquote", strings.TrimSuffix(quote, "\n")},
		{"bullet_list", "- alpha\n> \n>\n> - bravo"}, {"paragraph", "alpha"}, {"paragraph", "bravo"},
		{"callout", ":::callout{#t4 kind=\"note\" title=\"T\"}\n> - charlie\n> \n>\n> - delta\n> :::"},
		{"bullet_list", "- charlie\n> \n>\n> - delta"}, {"paragraph", "charlie"}, {"paragraph", "delta"},
	}
	if len(read.Blocks) != len(want) {
		t.Fatalf("%q reads %d blocks %+v, want %d", quote, len(read.Blocks), read.Blocks, len(want))
	}
	for index, block := range read.Blocks {
		if block.Type != want[index].nodeType || block.From < 0 || quote[block.From:block.To] != want[index].text {
			t.Errorf("block %d is a %s at [%d,%d), want a %s at %q", index, block.Type, block.From, block.To, want[index].nodeType, want[index].text)
		}
	}
	const opened = "- item\n  >\n  > 2. Quoted.\n"
	read, err = ReadVersion(opened)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Blocks) < 3 || read.Blocks[2].Type != "blockquote" || opened[read.Blocks[2].From:read.Blocks[2].To] != "> 2. Quoted." {
		t.Errorf("%q reads %+v, want the quote at %q", opened, read.Blocks, "> 2. Quoted.")
	}
}

// readPair reads two spellings and answers whether their blocks are listed alike - the same types
// under the same parents - and, block by block, whether each reads the same.
func readPair(t *testing.T, a, b string) []bool {
	t.Helper()
	left, err := ReadVersion(a)
	if err != nil || left == nil {
		t.Fatalf("%q does not read: %v", a, err)
	}
	right, err := ReadVersion(b)
	if err != nil || right == nil {
		t.Fatalf("%q does not read: %v", b, err)
	}
	if len(left.Blocks) != len(right.Blocks) {
		t.Fatalf("%q lists %d blocks, %q %d", a, len(left.Blocks), b, len(right.Blocks))
	}
	same := make([]bool, len(left.Blocks))
	for index := range left.Blocks {
		if left.Blocks[index].Type != right.Blocks[index].Type || left.Blocks[index].Parent != right.Blocks[index].Parent {
			t.Fatalf("block %d of %q is a %s under %d, of %q a %s under %d", index, a, left.Blocks[index].Type, left.Blocks[index].Parent,
				b, right.Blocks[index].Type, right.Blocks[index].Parent)
		}
		same[index] = left.SameReading(index, right, index)
	}
	return same
}

// spellingInputs is the text each version of go-spelled-versions.json was rendered from, and each
// version TestWriteEngineSpellings writes, by its name: each two-build spelling class in both its
// spellings, alone and in a quote, a list item and two typed blocks, three versions of one document
// of every container, and each text of the directory corpus.
func spellingInputs(t *testing.T, corpus string) map[string]string {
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
	paths, err := filepath.Glob(filepath.Join(corpus, "*.md"))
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

// writeEngineSpellings and engineSpellingsCorpus make TestWriteEngineSpellings write the fixture
// the comparator of block readings on main reads as the engine writer's spellings (its pmdoc
// testdata/engine-spelled-versions.json), from that branch's corpus, so both builds render the
// same texts:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestWriteEngineSpellings$' -args -write-engine-spellings=<file> -engine-spellings-corpus=<main's pmdoc testdata/corpus>
var (
	writeEngineSpellings  = flag.String("write-engine-spellings", "", "write this build's rendering of each spelling input to this file")
	engineSpellingsCorpus = flag.String("engine-spellings-corpus", filepath.Join("testdata", "corpus"), "the directory of corpus texts TestWriteEngineSpellings renders")
)

// spellingIDs mints the block ids of one text from a counter, spelling-1 first. A reader that
// mints them the same way gives each block of the same tree the same id, so a typed block whose
// text names no id is written with the same id by both builds and two spellings of one tree read
// the same.
func spellingIDs() func() string {
	minted := 0
	return func() string {
		minted++
		return fmt.Sprintf("spelling-%d", minted)
	}
}

// TestWriteEngineSpellings writes, only with -write-engine-spellings, each spelling input as this
// build's writer, the editor's engine, writes it: read with ParseRenderingWithBlockIDs and the
// text's own spellingIDs, written with RenderWithBlockOffsets, with the type and range of each
// block the writer listed, in the order of the inputs' names, beside RendererVersion. A text the
// engine refuses to read or write is left out.
func TestWriteEngineSpellings(t *testing.T) {
	if *writeEngineSpellings == "" {
		t.Skip("writes its fixture only with -write-engine-spellings")
	}
	type spelledBlock struct {
		Type string `json:"type"`
		From int    `json:"from"`
		To   int    `json:"to"`
	}
	type spelledVersion struct {
		Name     string         `json:"name"`
		Markdown string         `json:"markdown"`
		Blocks   []spelledBlock `json:"blocks"`
	}
	inputs := spellingInputs(t, *engineSpellingsCorpus)
	if !slices.ContainsFunc(slices.Collect(maps.Keys(inputs)), func(name string) bool { return strings.HasPrefix(name, "corpus ") }) {
		t.Fatalf("the corpus %s holds no .md text: the fixture would leave out every corpus version", *engineSpellingsCorpus)
	}
	var versions []spelledVersion
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		tree, err := ParseRenderingWithBlockIDs(inputs[name], spellingIDs())
		if err != nil {
			t.Logf("%s: the engine refuses to read it: %v", name, err)
			continue
		}
		markdown, offsets, err := RenderWithBlockOffsets(tree)
		if err != nil {
			t.Logf("%s: the engine refuses to write it: %v", name, err)
			continue
		}
		version := spelledVersion{Name: name, Markdown: markdown}
		for _, offset := range offsets {
			version.Blocks = append(version.Blocks, spelledBlock{Type: offset.Type, From: offset.From, To: offset.To})
		}
		versions = append(versions, version)
	}
	bytes, err := json.Marshal(struct {
		RendererVersion int              `json:"rendererVersion"`
		Versions        []spelledVersion `json:"versions"`
	}{RendererVersion, versions})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(*writeEngineSpellings, bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("inputs=%d written=%d refused=%d bytes=%d", len(inputs), len(versions), len(inputs)-len(versions), len(bytes))
}

// Two spellings of one tree read the same, block by block: this build's rendering and the Go
// writer's of each text, read with this build's parser. Each two-build spelling class (escapes,
// character references, table padding, bullet markers, rules, empty attributes, autolinks, blank
// quote lines, a blank line before a sublist), alone and in containers, and the document of every
// container, must read the same; a corpus text the two writers spell as two trees this build reads
// apart is counted. A strong mark's two delimiters read the same too.
func TestTwoSpellingsOfOneTreeReadTheSame(t *testing.T) {
	t.Parallel()
	inputs := spellingInputs(t, filepath.Join("testdata", "corpus"))
	required, corpus, corpusApart := 0, 0, 0
	for _, version := range goSpelledVersions(t) {
		input, known := inputs[version.Name]
		if !known {
			t.Fatalf("the fixture's %s has no input", version.Name)
		}
		tree, err := ParseRendering(input)
		if err != nil {
			t.Errorf("%s: %q does not read: %v", version.Name, input, err)
			continue
		}
		markdown, _, err := RenderWithBlockOffsets(tree)
		if err != nil {
			t.Fatal(err)
		}
		apart, why := readApart(markdown, version.Markdown)
		switch {
		case strings.HasPrefix(version.Name, "corpus "):
			corpus++
			if apart {
				corpusApart++
				t.Logf("%s: this build's %q and the Go writer's %q read apart: %s", version.Name, markdown, version.Markdown, why)
			}
		case apart:
			t.Errorf("%s: this build's %q and the Go writer's %q read apart: %s", version.Name, markdown, version.Markdown, why)
		default:
			required++
		}
	}
	t.Logf("required spellings read the same=%d corpus texts=%d read apart=%d", required, corpus, corpusApart)
	if apart, why := readApart("A **strong** word.\n", "A __strong__ word.\n"); apart {
		t.Errorf("a strong mark's two delimiters read apart: %s", why)
	}
}

// readApart reports whether a and b, two spellings, read apart: in their blocks' listing, or in
// the reading of a block, which why names.
func readApart(a, b string) (bool, string) {
	left, err := ReadVersion(a)
	if err != nil || left == nil {
		return true, fmt.Sprintf("the first does not read: %v", err)
	}
	right, err := ReadVersion(b)
	if err != nil || right == nil {
		return true, fmt.Sprintf("the second does not read: %v", err)
	}
	if len(left.Blocks) != len(right.Blocks) {
		return true, fmt.Sprintf("%d blocks against %d", len(left.Blocks), len(right.Blocks))
	}
	for index := range left.Blocks {
		if left.Blocks[index].Type != right.Blocks[index].Type || left.Blocks[index].Parent != right.Blocks[index].Parent {
			return true, fmt.Sprintf("block %d is a %s under %d against a %s under %d", index, left.Blocks[index].Type, left.Blocks[index].Parent, right.Blocks[index].Type, right.Blocks[index].Parent)
		}
		if !left.SameReading(index, right, index) {
			return true, fmt.Sprintf("block %d, a %s, reads otherwise", index, left.Blocks[index].Type)
		}
	}
	return false, ""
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
	const respelled = "- a\n- b\n\n---\n\nClosing.\n"
	if rendering == respelled {
		t.Fatalf("this build writes %q, the test needs another spelling", rendering)
	}
	want := []struct{ nodeType, text string }{{"bullet_list", "- a\n- b"}, {"paragraph", "a"}, {"paragraph", "b"}, {"hr", "---"}, {"paragraph", "Closing."}}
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
	for _, other := range []string{"- a\n- c\n\n---\n\nClosing.\n", "- a\n  - b\n\n---\n\nClosing.\n"} {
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
