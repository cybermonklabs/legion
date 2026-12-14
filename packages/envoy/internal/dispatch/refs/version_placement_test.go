package refs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Stored spellings must keep their readings in each containing block. These inputs exercise
// the compatibility pairs, including quoted and bare empty attributes, alone and inside a
// quote, list item, check or decision, plus the other-writer documents used by this package.
func twoBuildTexts() map[string]string {
	pairs := [][2]string{
		{"See [**RFC** [7231]](https://x.test) for details.\n", "See [**RFC** \\[7231\\]](https://x.test) for details.\n"},
		{"Plain &#126;a&#126;&#126; text.\n", "Plain \\~a\\~\\~ text.\n"},
		{"| header |\n| --- |\n| cell |\n", "| header |\n| ------ |\n| cell   |\n"},
		{"first\n\n---\n", "first\n\n***\n"},
		{"x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n", "x[^f1]\n\n[^f1]: > ```\n    > ```\n"},
		{":::callout{#c kind=\"note\" title=\"\"}\ntext\n:::\n", ":::callout{#c kind=\"note\" title}\ntext\n:::\n"},
		{"Write to [a@b.test](mailto:a@b.test).\n", "Write to <a@b.test>.\n"},
		{"see https://example.com/docs\n", "see <https://example.com/docs>\n"},
		{"> ```\n> a\n> \n> b\n> ```\n", "> ```\n> a\n>\n> b\n> ```\n"},
		{"* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n", "- [x] P\n\n  more\n\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"see [https://x.y/a\\<b](https://x.y/a<b)\n", "see [https://x.y/a\\<b](https://x.y/a\\<b)\n"},
	}
	texts := map[string]string{
		"other marker":           otherMarkerDocument,
		"respelled, one way":     "See [**RFC** \\[7231\\]](https://x.test) for details.\n\n| header |\n| ------ |\n| cell   |\n\n* a\n* b\n\nfirst\n\n***\n\nClosing paragraph.\n",
		"respelled, another way": "See [**RFC** [7231]](https://x.test) for details.\n\n| header |\n| --- |\n| cell |\n\n- a\n- b\n\nfirst\n\n---\n\nClosing paragraph, reworded.\n",
		"repeated in containers": "- a\n * b\n * c\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n* b\n * c\n:::\n",
	}
	for index, pair := range pairs {
		for spelling, text := range pair {
			body := strings.TrimSuffix(text, "\n")
			name := strings.Join([]string{"compat", string(rune('a' + index)), []string{"earlier", "this"}[spelling]}, " ")
			texts[name] = text + "\nZz qq.\n"
			texts[name+" quoted"] = "> " + strings.ReplaceAll(body, "\n", "\n> ") + "\n"
			texts[name+" listed"] = "- " + strings.ReplaceAll(body, "\n", "\n  ") + "\n"
			texts[name+" checked"] = "::::check{#compat-check surface=\"api\" run=\"compatibility\"}\n" + text +
				"::::\n\n:::check{#sibling surface=\"api\" run=\"compatibility\"}\nSibling before change.\n:::\n"
			texts[name+" decided"] = "::::::::decision{#compat-decision}\n" + text +
				"\nKept content before change.[^keep]\n::::::::\n\n[^keep]: Note.\n\nAn unrelated paragraph.\n"
		}
	}
	return texts
}

// placementInputs is every corpus text of pmdoc beside every two-build text, by name, and the
// texts whose top-level blocks read otherwise cut out of their document: an indented list, a list
// from 2 after indented code and a blank line, a document opening a front-matter fence, and a
// paragraph calling a footnote.
func placementInputs(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no corpus under ../pmdoc/testdata/corpus")
	}
	inputs := twoBuildTexts()
	for _, path := range paths {
		bytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		inputs[filepath.Base(path)] = string(bytes)
	}
	inputs["an indented list"] = "  - a\n  - b\n\nAfter.\n"
	inputs["a list from 2 after indented code and a blank line"] = "Text.\n\n    code\n\n2. b\n\nText.\n"
	inputs["a document opening a front-matter fence"] = "---\n- a\n- b\n"
	inputs["a footnote call"] = "Calls[^1].\n\n[^1]: The note.\n"
	return inputs
}

// A plan places each block of a version the way the write path hands them to it: this build's
// rendering of each corpus text, each two-build text and each text whose blocks read otherwise cut
// out of their document, with its writer's block offsets. The version's whole read
// (pmdoc.ReadVersion) lists every block at the writer's type and range, and the row of each block,
// placed down its parents in that read (placeEarlier), lands on a block that reads as it does, or
// is ambiguous; it never lands on a block that reads otherwise, and no block goes unplaced.
func TestEachBlockIsPlacedWhereItsVersionsWholeReadListsIt(t *testing.T) {
	t.Parallel()
	var texts, blocks, ambiguous int
	for name, input := range placementInputs(t) {
		tree, err := pmdoc.ParseRendering(input)
		if err != nil {
			if pmdoc.EngineFailed(err) {
				t.Fatal(err)
			}
			continue
		}
		pmdoc.EnsureBlockIDs(tree)
		markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
		if err != nil {
			continue
		}
		read, err := pmdoc.ReadVersion(markdown)
		if err != nil {
			t.Fatalf("%s: this build's rendering %q does not read back: %v", name, markdown, err)
		}
		if len(read.Blocks) != len(offsets) {
			t.Errorf("%s: the read of %q lists %d blocks %+v, the writer %d", name, markdown, len(read.Blocks), read.Blocks, len(offsets))
			continue
		}
		texts++
		nodes := make([]model.ArtifactBlock, len(offsets))
		for at, offset := range offsets {
			nodes[at] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
			if block := read.Blocks[at]; block.Type != offset.Type || block.From != offset.From || block.To != offset.To {
				t.Errorf("%s: block %d, a %s the writer placed at [%d,%d) of %q, is read as a %s at [%d,%d)",
					name, at, offset.Type, offset.From, offset.To, markdown, block.Type, block.From, block.To)
			}
		}
		parents := blockParents(nodes)
		rows := make(map[string]storedBlock, len(nodes))
		for at, block := range nodes {
			parent := ""
			if parents[at] >= 0 {
				parent = nodes[parents[at]].ID
			}
			rows[block.ID] = storedBlock{sum: BlockTextSum(markdown[block.From:block.To]), node: "node", parent: parent}
		}
		source := newIndexedSource(1, markdown, read)
		claims := rowClaims(rows)
		for at, block := range nodes {
			blocks++
			chain, ok := rowChain(rows, block.ID)
			if !ok {
				t.Fatalf("%s: block %d has no chain of parents", name, at)
			}
			placed, isAmbiguous := placeEarlier(source, rows, claims, chain)
			switch {
			case isAmbiguous:
				ambiguous++
			case placed < 0:
				t.Errorf("%s: block %d, a %s written %q, is placed nowhere", name, at, block.Type, markdown[block.From:block.To])
			case !read.SameReading(placed, read, at):
				t.Errorf("%s: block %d, a %s written %q, is placed at block %d, which reads otherwise",
					name, at, block.Type, markdown[block.From:block.To], placed)
			}
		}
	}
	t.Logf("texts=%d blocks=%d ambiguous=%d", texts, blocks, ambiguous)
	if texts == 0 {
		t.Fatal("no text was read, so nothing was placed")
	}
}
