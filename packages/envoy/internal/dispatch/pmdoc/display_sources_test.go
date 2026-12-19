package pmdoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

type displaySourceTextCase struct {
	text string
	// A character's bytes are its UTF-8 spelling unless overridden by its UTF-16 offset here.
	spellings map[int]string
}

type displaySourceBlockCase struct {
	kind, markdown string
	frontmatter    string
	textblocks     []displaySourceTextCase
}

func TestReadForDisplayWithSourcesNamesTheBytesOfEachServedCharacter(t *testing.T) {
	t.Parallel()
	textblock := func(kind, markdown, text string, spellings map[int]string) displaySourceBlockCase {
		return displaySourceBlockCase{kind: kind, markdown: markdown, textblocks: []displaySourceTextCase{{text, spellings}}}
	}
	paragraph := func(markdown, text string, spellings map[int]string) displaySourceBlockCase {
		return textblock("paragraph", markdown, text, spellings)
	}
	const bare = "https://x.com/a"
	const angle = "https://x.com/a`b"
	const refusedFence = "```go&amp;x\nx := 1\n```"
	for _, row := range []struct {
		name   string
		blocks []displaySourceBlockCase
		link   bool
	}{
		{"plain_text", []displaySourceBlockCase{paragraph("aé😀z", "aé😀z", nil)}, false},
		{"escaped_underscore", []displaySourceBlockCase{paragraph(`\_a\_`, "_a_", map[int]string{0: `\_`, 2: `\_`})}, false},
		{"escaped_asterisk", []displaySourceBlockCase{paragraph(`\***`, "***", map[int]string{0: `\*`})}, false},
		{"escaped_ampersand", []displaySourceBlockCase{paragraph(`\&amp;`, "&amp;", map[int]string{0: `\&`})}, false},
		{"escaped_less_than", []displaySourceBlockCase{paragraph(`\<div`, "<div", map[int]string{0: `\<`})}, false},
		{"escaped_leading_ordered_list_marker", []displaySourceBlockCase{paragraph(`1\. a`, "1. a", map[int]string{1: `\.`})}, false},
		{"hard_break", []displaySourceBlockCase{paragraph("a\\\nb", "a\nb", map[int]string{1: "\\\n"})}, false},
		{"fenced_code_CRLF", []displaySourceBlockCase{textblock("code_block", "```\r\na\r\nb\r\n```", "a\nb", map[int]string{1: "\r\n"})}, false},
		{"indented_code_CRLF", []displaySourceBlockCase{textblock("code_block", "    a\r\n    b\r\n", "a\nb", map[int]string{1: "\r\n"})}, false},
		{"table_cell_pipe", []displaySourceBlockCase{{kind: "table", markdown: "| h |\n| --- |\n| a\\|b |", textblocks: []displaySourceTextCase{{text: "h"}, {"a|b", map[int]string{1: `\|`}}}}}, false},
		{"heading", []displaySourceBlockCase{textblock("heading", "## Heading", "Heading", nil)}, false},
		{"soft_break", []displaySourceBlockCase{paragraph("a\nb", "a b", map[int]string{1: "\n"})}, false},
		{"character_reference", []displaySourceBlockCase{paragraph("a&amp;&#x1F600;z", "a&😀z", map[int]string{1: "&amp;", 2: "&#x1F600;"})}, false},
		{"CRLF_NUL_and_lone_CR", []displaySourceBlockCase{paragraph("a\r\nb\x00c\rd", "a b�c d", map[int]string{1: "\r\n", 3: "\x00", 5: "\r"})}, false},
		{"front_matter", []displaySourceBlockCase{
			{kind: "frontmatter", markdown: "---\r\ntitle: A\r\n---", frontmatter: "---\ntitle: A\n---"},
			paragraph("body", "body", nil),
		}, false},
		{"block_by_block", []displaySourceBlockCase{
			textblock("heading", "# A heading", "A heading", nil),
			paragraph(refusedFence, refusedFence, nil),
			paragraph("*emphasis* after", "emphasis after", nil),
		}, false},
		{"bare_autolink", []displaySourceBlockCase{paragraph(bare+" b", bare+" b", nil)}, true},
		{"angle_autolink", []displaySourceBlockCase{paragraph("<"+angle+"> b", angle+" b", nil)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var parts []string
			for _, block := range row.blocks {
				parts = append(parts, block.markdown)
			}
			markdown := strings.Join(parts, "\n\n")
			doc, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
			if row.link && (len(doc.Children) == 0 || len(doc.Children[0].Children) == 0 || !containsMark(doc.Children[0].Children[0].Marks, "link")) {
				t.Fatalf("autolink fixture did not serve %q as a link", markdown)
			}
			assertDisplaySourceBlocks(t, markdown, doc, sources, row.blocks)
		})
	}
	t.Run("leading_byte_order_mark", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			blocks []displaySourceBlockCase
		}{
			{"CRLF_NUL_and_lone_CR", []displaySourceBlockCase{paragraph("a\r\nb\x00c\rd", "a b�c d", map[int]string{1: "\r\n", 3: "\x00", 5: "\r"})}},
			{"front_matter", []displaySourceBlockCase{
				{kind: "frontmatter", markdown: "---\r\ntitle: A\r\n---", frontmatter: "---\ntitle: A\n---"},
				paragraph("body", "body", nil),
			}},
			{"second_mark", []displaySourceBlockCase{paragraph("\ufeffa", "\ufeffa", nil)}},
			{"interior_mark", []displaySourceBlockCase{paragraph("a\ufeffb", "a\ufeffb", nil)}},
			{"block_by_block", []displaySourceBlockCase{
				textblock("heading", "# A heading", "A heading", nil),
				paragraph(refusedFence, refusedFence, nil),
				paragraph("*emphasis* after", "emphasis after", nil),
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				var parts []string
				for _, block := range row.blocks {
					parts = append(parts, block.markdown)
				}
				markdown := "\ufeff" + strings.Join(parts, "\n\n")
				doc, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
				assertDisplaySourceBlocks(t, markdown, doc, sources, row.blocks)
			})
		}
	})
	t.Run("literal_document_keeps_no_sources", func(t *testing.T) {
		first := strings.Repeat(")_", MaxDocumentElements)
		const second = "# Still literal"
		doc, sources := ReadForDisplayWithSources(first+"\n\n"+second, DisplayLatest)
		if len(doc.Children) != 2 {
			t.Fatalf("literal fallback served %s, want two paragraphs", BlockNames(doc.Children))
		}
		for i, want := range []string{first, second} {
			if block := doc.Children[i]; block.Type != "paragraph" || TextContent(block) != want {
				t.Fatalf("block %d did not serve its literal Markdown as a paragraph", i)
			}
		}
		if len(sources.Blocks) != 0 || len(sources.Textblocks) != 0 {
			t.Fatal("literalDocument returned sources, want none")
		}
		// A reader that never records sources must still fail this case.
		control, mapped := ReadForDisplayWithSources(second, DisplayLatest)
		assertDisplaySourceBlocks(t, second, control, mapped, []displaySourceBlockCase{textblock("heading", second, "Still literal", nil)})
	})
}

func assertDisplaySourceBlocks(t *testing.T, markdown string, doc *Node, sources DisplaySources, wants []displaySourceBlockCase) {
	t.Helper()
	if len(doc.Children) != len(wants) {
		t.Fatalf("served %s, want %d top-level blocks", BlockNames(doc.Children), len(wants))
	}
	var textblocks []*Node
	for i, block := range doc.Children {
		want := wants[i]
		if block.Type != want.kind {
			t.Fatalf("block %d type = %q, want %q", i, block.Type, want.kind)
		}
		if want.kind == "frontmatter" && TextContent(block) != want.frontmatter {
			t.Fatalf("front matter = %q, want %q", TextContent(block), want.frontmatter)
		}
		before := len(textblocks)
		Walk(block, func(n *Node) bool {
			if IsTextblock(n.Type) {
				textblocks = append(textblocks, n)
			}
			return true
		})
		if got := textblocks[before:]; len(got) != len(want.textblocks) {
			t.Fatalf("block %d served %d textblocks, want %d", i, len(got), len(want.textblocks))
		} else {
			for j, node := range got {
				if text := TextContent(node); text != want.textblocks[j].text {
					t.Fatalf("block %d textblock %d served %q, want %q", i, j, text, want.textblocks[j].text)
				}
			}
		}
	}
	if len(sources.Blocks) != len(wants) || len(sources.Textblocks) != len(textblocks) {
		t.Fatalf("recorded %d block ranges and %d textblock maps, want %d and %d", len(sources.Blocks), len(sources.Textblocks), len(wants), len(textblocks))
	}
	previousEnd, textblock := 0, 0
	for i, want := range wants {
		span := sources.Blocks[i]
		if span.From < previousEnd || span.From >= span.To || span.To > len(markdown) {
			t.Fatalf("block %d range = [%d, %d), want it within [%d, %d)", i, span.From, span.To, previousEnd, len(markdown))
		}
		if got := markdown[span.From:span.To]; strings.TrimSpace(got) != strings.TrimSpace(want.markdown) {
			t.Errorf("block %d Markdown[%d:%d] = %q, want %q apart from outer whitespace", i, span.From, span.To, got, want.markdown)
		}
		next := span.From
		for _, text := range want.textblocks {
			next = assertDisplaySourceText(t, markdown, span, next, textblock, TextContent(textblocks[textblock]), text.spellings, sources.Textblocks[textblock])
			textblock++
		}
		previousEnd = span.To
	}
}

func assertDisplaySourceText(t *testing.T, markdown string, block DisplaySourceRange, next, ordinal int, text string, spellings map[int]string, runs []DisplaySourceRun) int {
	t.Helper()
	byOffset := make(map[int]DisplaySourceRange)
	for _, run := range runs {
		if run.Offset < 0 || run.ByteFrom < block.From || run.ByteFrom >= block.To || run.ByteLen <= 0 || run.ByteLen > block.To-run.ByteFrom {
			t.Fatalf("textblock %d run %+v has bytes outside block %+v or an invalid offset or length", ordinal, run, block)
		}
		length := 1
		if !run.Single {
			length = run.ByteLen
		}
		for i := range length {
			offset, from := run.Offset+i, run.ByteFrom+i
			if _, duplicate := byOffset[offset]; duplicate {
				t.Fatalf("textblock %d UTF-16 offset %d has two source ranges", ordinal, offset)
			}
			to := from + 1
			if run.Single {
				to = from + run.ByteLen
			}
			byOffset[offset] = DisplaySourceRange{From: from, To: to}
		}
	}
	var offset int
	for _, char := range text {
		spelling := spellings[offset]
		if spelling == "" {
			spelling = string(char)
		}
		from := strings.Index(markdown[next:block.To], spelling)
		if from < 0 {
			t.Fatalf("textblock %d fixture: no spelling %q for %q after byte %d within the block", ordinal, spelling, char, next)
		}
		from += next
		want := DisplaySourceRange{From: from, To: from + len(spelling)}
		got, ok := byOffset[offset]
		if !ok {
			t.Errorf("textblock %d UTF-16 offset %d %q has no bytes, want Markdown[%d:%d] = %q", ordinal, offset, char, want.From, want.To, spelling)
		} else if drawn := markdown[got.From:got.To]; drawn != spelling || got != want {
			t.Errorf("textblock %d UTF-16 offset %d %q: Markdown[%d:%d] = %q, want Markdown[%d:%d] = %q", ordinal, offset, char, got.From, got.To, drawn, want.From, want.To, spelling)
		}
		delete(byOffset, offset)
		offset += utf16.RuneLen(char)
		next = want.To
	}
	if len(byOffset) != 0 {
		t.Errorf("textblock %d has source ranges for offsets with no served character: %v", ordinal, byOffset)
	}
	return next
}

func TestReadForDisplayWithSourcesKeepsTheTreesBytes(t *testing.T) {
	// Not parallel: DisplayTreeBuilds counts reads across the process.
	for _, dir := range []string{"corpus", "corpus-display"} {
		t.Run(dir, func(t *testing.T) {
			paths, err := filepath.Glob(filepath.Join("testdata", dir, "*.md"))
			if err != nil || len(paths) == 0 {
				t.Fatalf("%s: %d documents, %v", dir, len(paths), err)
			}
			var plainBuilds, sourceBuilds uint64
			for _, path := range paths {
				markdown, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
					before := DisplayTreeBuilds()
					plain := ReadForDisplay(string(markdown), mode)
					afterPlain := DisplayTreeBuilds()
					plainBuilds += afterPlain - before
					withSources, _ := ReadForDisplayWithSources(string(markdown), mode)
					sourceBuilds += DisplayTreeBuilds() - afterPlain
					want, err := json.Marshal(plain.toDisplayJSON())
					if err != nil {
						t.Fatal(err)
					}
					got, err := json.Marshal(withSources.toDisplayJSON())
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got, want) {
						t.Errorf("%s mode %d: tree with sources = %s, plain tree = %s", path, mode, got, want)
					}
				}
			}
			if plainBuilds != 0 || sourceBuilds != 0 {
				t.Errorf("direct reads counted %d builds without sources and %d with sources, want 0 for both", plainBuilds, sourceBuilds)
			}
		})
	}
	t.Run("serving_and_storing", func(t *testing.T) {
		useEmptyDisplayCache(t, DisplayCacheBytes)
		const markdown = "# Display sources build-count fixture"
		const mode = DisplayLatest
		sum := TextSum(markdown)
		wantTree := DisplayTreeToStore(markdown, mode)
		_, wantSources := ReadForDisplayWithSources(markdown, mode)
		wantEncoded := AppendDisplaySources(nil, wantSources)
		check := func(name string, wantBuilds uint64, read func() (json.RawMessage, DisplaySources, []byte)) {
			t.Helper()
			before := DisplayTreeBuilds()
			tree, sources, encoded := read()
			if builds := DisplayTreeBuilds() - before; builds != wantBuilds {
				t.Errorf("%s counted %d display builds, want %d", name, builds, wantBuilds)
			}
			if !bytes.Equal(tree, wantTree) {
				t.Errorf("%s tree = %s, want %s", name, tree, wantTree)
			}
			if !reflect.DeepEqual(sources, wantSources) {
				t.Errorf("%s sources = %+v, want %+v", name, sources, wantSources)
			}
			if !bytes.Equal(encoded, wantEncoded) {
				t.Errorf("%s sources row = %x, want %x", name, encoded, wantEncoded)
			}
		}
		check("DisplayTreeWithSourcesToStore", 0, func() (json.RawMessage, DisplaySources, []byte) {
			return DisplayTreeWithSourcesToStore(sum, markdown, mode)
		})
		if _, held := HeldDisplayTree(sum, mode); held {
			t.Error("DisplayTreeWithSourcesToStore filled the display tree cache")
		}
		serve := func() (json.RawMessage, DisplaySources, []byte) {
			return DisplayJSONWithSourcesOf(sum, markdown, mode)
		}
		check("first DisplayJSONWithSourcesOf", 1, serve)
		check("second DisplayJSONWithSourcesOf", 0, serve)
		check("DisplayTreeWithSourcesToStore of the held reading", 0, func() (json.RawMessage, DisplaySources, []byte) {
			return DisplayTreeWithSourcesToStore(sum, markdown, mode)
		})
		before := DisplayTreeBuilds()
		if got := DisplayJSONOf(sum, markdown, mode); !bytes.Equal(got, wantTree) {
			t.Errorf("DisplayJSONOf tree = %s, want the bytes DisplayJSONWithSourcesOf serves: %s", got, wantTree)
		}
		if builds := DisplayTreeBuilds() - before; builds != 0 {
			t.Errorf("DisplayJSONOf counted %d display builds after DisplayJSONWithSourcesOf, want 0", builds)
		}
	})
}

func TestDisplaySourcesRoundTripTheirEncoding(t *testing.T) {
	t.Parallel()
	want := DisplaySources{
		Blocks: []DisplaySourceRange{{From: 0, To: 6}, {From: 10, To: 303}},
		Textblocks: [][]DisplaySourceRun{
			{{Offset: 0, ByteFrom: 0, ByteLen: 3}, {Offset: 3, ByteFrom: 3, ByteLen: 2, Single: true}, {Offset: 4, ByteFrom: 5, ByteLen: 1}},
			nil,
			{{Offset: 0, ByteFrom: 12, ByteLen: 280}, {Offset: 280, ByteFrom: 298, ByteLen: 4, Single: true}},
		},
	}
	prefix := []byte("prefix")
	encoded := AppendDisplaySources(bytes.Clone(prefix), want)
	if !bytes.HasPrefix(encoded, prefix) {
		t.Fatalf("AppendDisplaySources changed the destination prefix: %q", encoded)
	}
	row := encoded[len(prefix):]
	if got, ok := ReadDisplaySources(row); !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("ReadDisplaySources of appended row = (%+v, %t), want (%+v, true)", got, ok, want)
	}
	for stop := range len(row) {
		if got, ok := ReadDisplaySources(row[:stop]); ok || len(got.Blocks) != 0 || len(got.Textblocks) != 0 {
			t.Errorf("truncated row at byte %d read as (%+v, %t), want no sources and false", stop, got, ok)
		}
	}
	for _, bad := range [][]byte{bytes.Repeat([]byte{0xff}, 11), append(bytes.Clone(row), 0xff)} {
		if got, ok := ReadDisplaySources(bad); ok || len(got.Blocks) != 0 || len(got.Textblocks) != 0 {
			t.Errorf("corrupt row %x read as (%+v, %t), want no sources and false", bad, got, ok)
		}
	}
}
