package itemblocks

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// typed is a block's type and text, what most cases compare.
type typed struct{ Type, Text string }

func typesAndTexts(t *testing.T, body string, blocks []Block) []typed {
	t.Helper()
	out := make([]typed, len(blocks))
	for index, block := range blocks {
		if block.Text != body[block.From:block.To] {
			t.Errorf("block %d text %q, want body[%d:%d] %q", index, block.Text, block.From, block.To, body[block.From:block.To])
		}
		out[index] = typed{block.Type, block.Text}
	}
	return out
}

func assertSplit(t *testing.T, body string, want []typed) {
	t.Helper()
	if got := typesAndTexts(t, body, Split(body)); !reflect.DeepEqual(got, want) {
		t.Errorf("Split(%q)\n got: %q\nwant: %q", body, got, want)
	}
}

// The types are the Proof schema's node names, which pmdoc uses.
func TestSplitReadsTopLevelBlocks(t *testing.T) {
	assertSplit(t, "# Plan\n\nFirst.\n\n- a\n- b\n\n```\ncode\n```", []typed{
		{"heading", "# Plan"}, {"paragraph", "First."}, {"bullet_list", "- a\n- b"}, {"code_block", "```\ncode\n```"},
	})
	// A block the parser places inside its line, after a tab, starts at its line's start.
	assertSplit(t, "First.\n\n\tcode\n\nLast.\n", []typed{
		{"paragraph", "First."}, {"code_block", "\tcode"}, {"paragraph", "Last."},
	})
}

func TestSplitFallsBackToBlankLines(t *testing.T) {
	body := "<div>\nx\n</div>\n\nNext."
	if _, err := pmdoc.Parse(body); err == nil {
		t.Fatalf("pmdoc.Parse(%q) accepted the body this test needs refused", body)
	}
	assertSplit(t, body, []typed{{"text", "<div>\nx\n</div>"}, {"text", "Next."}})
	assertSplit(t, "\n\n<div>x</div>\n \t\n\n  indented\nline  \n\n", []typed{{"text", "<div>x</div>"}, {"text", "  indented\nline  "}})
}

func TestSplitReadsCRLFBodies(t *testing.T) {
	assertSplit(t, "First.\r\n\r\n- a\r\n- b\r\n\r\nLast.", []typed{
		{"paragraph", "First."}, {"bullet_list", "- a\r\n- b"}, {"paragraph", "Last."},
	})
	assertSplit(t, "<div>\r\nx\r\n</div>\r\n\r\nNext.", []typed{{"text", "<div>\r\nx\r\n</div>"}, {"text", "Next."}})
}

// pmdoc.Parse answers each of these with one empty paragraph, so Split checks for whitespace
// before it parses.
func TestSplitOfAnEmptyBodyIsNoBlocks(t *testing.T) {
	for _, body := range []string{"", " \n\n\t", "\r\n\r\n"} {
		if blocks := Split(body); blocks != nil {
			t.Errorf("Split(%q) = %+v, want no blocks", body, blocks)
		}
	}
}

// A U+FEFF the body starts with is the first character of its first block, which starts at byte 0
// on the mark, though a read of the whole body drops the mark: the parse reads the line behind it
// as that line reads behind any other character, so `\ufeff# Heading` is a paragraph, `\ufeff- a`
// a paragraph that the list after it interrupts, `\ufeff---` opens no front matter, a second mark
// is text too, and the mark before a space is a paragraph of the mark. A body the parse refuses is
// cut at blank lines from byte 0 as well. Every other U+FEFF is the body's content and stays in the
// block it opens: a later block, and the first block of a body whose first lines are blank. Each
// row is the cut a parse that reads the mark as text makes, so two builds serving one database
// write the same blocks for the body: the same count and, for each, the same position, type, text
// and so text hash.
func TestSplitCutsTheBodysByteOrderMarkIntoItsFirstBlock(t *testing.T) {
	refused := "\ufeff<div>\nx\n</div>\n\nNext."
	if _, _, err := pmdoc.ParseWithSourceStarts(refused); err == nil {
		t.Fatalf("pmdoc.ParseWithSourceStarts(%q) accepted the body this test needs refused", refused)
	}
	for _, test := range []struct {
		body string
		want []Block
	}{
		{"\ufeff# Heading\ntext", []Block{{Type: "paragraph", Text: "\ufeff# Heading\ntext", From: 0, To: 17}}},
		{"\ufeff# Heading\n\nWords.\n", []Block{
			{Type: "paragraph", Text: "\ufeff# Heading", From: 0, To: 12},
			{Type: "paragraph", Text: "Words.", From: 14, To: 20},
		}},
		{"\ufeff- a\n- b", []Block{
			{Type: "paragraph", Text: "\ufeff- a", From: 0, To: 6},
			{Type: "bullet_list", Text: "- b", From: 7, To: 10},
		}},
		{"\ufeff---\ntitle: x\n---\nBody.", []Block{
			{Type: "heading", Text: "\ufeff---\ntitle: x\n---", From: 0, To: 19},
			{Type: "paragraph", Text: "Body.", From: 20, To: 25},
		}},
		{"\ufeff\ufeff# H", []Block{{Type: "paragraph", Text: "\ufeff\ufeff# H", From: 0, To: 9}}},
		{"\ufeff \n\n", []Block{{Type: "paragraph", Text: "\ufeff", From: 0, To: 3}}},
		{refused, []Block{
			{Type: "text", Text: "\ufeff<div>\nx\n</div>", From: 0, To: 17},
			{Type: "text", Text: "Next.", From: 19, To: 24},
		}},
		{"Intro\n\n\ufeff# x\n", []Block{
			{Type: "paragraph", Text: "Intro", From: 0, To: 5},
			{Type: "paragraph", Text: "\ufeff# x", From: 7, To: 13},
		}},
		{"\n\n\ufeffx", []Block{{Type: "paragraph", Text: "\ufeffx", From: 2, To: 6}}},
	} {
		for index := range test.want {
			test.want[index].Hash = Hash(test.want[index].Text)
		}
		if got := Split(test.body); !reflect.DeepEqual(got, test.want) {
			t.Errorf("Split(%q)\n got: %+v\nwant: %+v", test.body, got, test.want)
		}
	}
}

// pmdoc.Render pads the short row to two cells and writes the item's `2.` as `2\.`; a block keeps
// the body's own bytes.
func TestSplitKeepsTheTextAsWritten(t *testing.T) {
	table := "| a | b |\n|---|---|\n| 1 |"
	list := "- x\n  2. y"
	body := table + "\n\n" + list
	doc, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := pmdoc.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, table) || strings.Contains(rendered, list) {
		t.Fatalf("pmdoc.Render(%q) = %q, which no longer rewrites the table and the list this test needs", body, rendered)
	}
	assertSplit(t, body, []typed{{"table", table}, {"bullet_list", list}})
}

// A body whose parse holds a content element (a typed block whose children keep a wider rule that
// its type reads and no build creates yet, here a requirement holding a list) is cut as a body the
// parser refuses: at blank lines, into blocks of type "text", byte for byte the rows a build that
// reads no such shape writes for it, and split answers no document for it, so Check reads it as that
// build does. A build of the release before and this build, serving one database during the roll,
// so write the same rows of the block index for one body (Split). A body holding a paragraph-only
// requirement is still cut at its blocks.
//
//nolint:paralleltest // it installs the manifest of the build before the shape's since.
func TestSplitCutsABodyHoldingAContentShapeAsABodyTheParserRefuses(t *testing.T) {
	element := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}
	entry, declared := element.ContentVersions()
	if !declared {
		t.Fatalf("the shipped manifest declares no %s, which this test needs", element)
	}
	const widened = "Before.\n\n:::requirement{#r1}\nThe rule.\n\n- late one\n- late two\n:::\n\nAfter."
	const asked = widened + "\n\n:::ask{#a1}\nWhich one?\n:::\n"
	const plain = "Before.\n\n:::requirement{#r1}\nThe rule.\n:::\n\nAfter."
	if doc, err := pmdoc.Parse(widened); err != nil || pmdoc.ContentSince(doc) == 0 {
		t.Fatalf("pmdoc.Parse(%q) = %v; want a document holding %s, which this test needs", widened, err, element)
	}
	want := []Block{
		{Type: "text", Text: "Before.", From: 0, To: 7},
		{Type: "text", Text: ":::requirement{#r1}\nThe rule.", From: 9, To: 38},
		{Type: "text", Text: "- late one\n- late two\n:::", From: 40, To: 65},
		{Type: "text", Text: "After.", From: 67, To: 73},
	}
	for index := range want {
		want[index].Hash = Hash(want[index].Text)
	}
	if got := Split(widened); !reflect.DeepEqual(got, want) {
		t.Errorf("Split(%q)\n got: %+v\nwant: %+v", widened, got, want)
	}
	if _, doc := split(widened); doc != nil {
		t.Errorf("split(%q) answers the parser's document, want none, as for a body the parser refuses", widened)
	}
	assertSplit(t, plain, []typed{{"paragraph", "Before."}, {"requirement", ":::requirement{#r1}\nThe rule.\n:::"}, {"paragraph", "After."}})
	checked := []error{Check("body", widened), Check("body", asked)}

	before, err := pmdoc.ManifestAsOfForTest(entry.Since - 1)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(before)
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", entry.Since-1, err)
	}
	t.Cleanup(restore)
	if _, err := pmdoc.Parse(widened); err == nil {
		t.Fatalf("a build at version %d reads %q, which this test needs it to refuse", entry.Since-1, widened)
	}
	if got := Split(widened); !reflect.DeepEqual(got, want) {
		t.Errorf("a build at version %d splits %q\n got: %+v\nwant: %+v", entry.Since-1, widened, got, want)
	}
	for index, body := range []string{widened, asked} {
		if got := Check("body", body); !reflect.DeepEqual(got, checked[index]) {
			t.Errorf("Check(%q) = %v at version %d and %v at this build's", body, got, entry.Since-1, checked[index])
		}
	}
}

func TestHashReadsCRLFAsLF(t *testing.T) {
	if Hash("- a\r\n- b") != Hash("- a\n- b") {
		t.Error("a CR LF block hashes apart from its LF twin")
	}
	if Hash("a\rb") == Hash("a\nb") {
		t.Error("a lone carriage return hashes as a line feed")
	}
	if got, want := Hash(""), "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"; got != want {
		t.Errorf("Hash(\"\") = %s, want the SHA-256 of nothing, %s", got, want)
	}
}

// FuzzSplit runs its seeds, the parser's corpus, as a unit test: Split accepts every body, and its
// blocks are in order, each the body's own bytes, and none empty.
func FuzzSplit(f *testing.F) {
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil {
		f.Fatal(err)
	}
	if len(paths) == 0 {
		f.Fatal("no corpus under ../pmdoc/testdata/corpus")
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(body))
		f.Add(strings.ReplaceAll(string(body), "\n", "\r\n"))
	}
	f.Add("")
	f.Add("<div>\n\n</div>\r\n \t\r\n x")
	f.Fuzz(func(t *testing.T, body string) {
		to := 0
		for index, block := range Split(body) {
			if block.From < to || block.To <= block.From || block.To > len(body) {
				t.Fatalf("block %d spans [%d, %d) after %d in a body of %d bytes", index, block.From, block.To, to, len(body))
			}
			if block.Text != body[block.From:block.To] {
				t.Fatalf("block %d text %q, want body[%d:%d] %q", index, block.Text, block.From, block.To, body[block.From:block.To])
			}
			to = block.To
		}
	})
}
