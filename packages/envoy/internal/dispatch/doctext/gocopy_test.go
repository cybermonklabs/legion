package doctext_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func readOne(t *testing.T, codec doctext.Codec, piece doctext.Piece) doctext.Reading {
	t.Helper()
	readings, err := codec.Read(t.Context(), []doctext.Piece{piece})
	if err != nil || len(readings) != 1 {
		t.Fatalf("Read: %d answers, %v; want one", len(readings), err)
	}
	return readings[0]
}

func writeOne(t *testing.T, codec doctext.Codec, run doctext.Run) doctext.Writing {
	t.Helper()
	writings, err := codec.Write(t.Context(), []doctext.Run{run})
	if err != nil || len(writings) != 1 {
		t.Fatalf("Write: %d answers, %v; want one", len(writings), err)
	}
	return writings[0]
}

func documentOf(blocks []*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: blocks}
}

func typesOf(blocks []*pmdoc.Node) string {
	types := make([]string, len(blocks))
	for index, block := range blocks {
		types[index] = block.Type
	}
	return strings.Join(types, " ")
}

func corpus(t *testing.T, name string) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("../pmdoc/testdata/" + name + "/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("%s: %d documents, %v", name, len(paths), err)
	}
	documents := make(map[string]string, len(paths))
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		documents[name+"/"+filepath.Base(path)] = string(markdown)
	}
	return documents
}

func counter() func() string {
	given := 0
	return func() string {
		given++
		return fmt.Sprintf("b-%08d", given)
	}
}

const refusedSpec = "| A | B |\n| --- | --- |\n| `a|b|c` | d |\n\n" +
	"- [x] done\n- [ ] open\n  - [x] inside\n\n" +
	"> - [x] quoted\n>\n> <div>\n\n" +
	"- [x] beside HTML\n\n  <div>\n"

func TestTheGoCopyReadsAsPmdoc(t *testing.T) {
	t.Parallel()
	codec := doctext.Go()
	if codec.Writer() != pmdoc.RendererVersion {
		t.Errorf("the Go copy is writer %d, want %d", codec.Writer(), pmdoc.RendererVersion)
	}
	if _, edits := codec.Editor(); edits {
		t.Error("the Go copy answers that it has the editor's rules")
	}
	documents := corpus(t, "corpus")
	refused := corpus(t, "corpus-errors")
	refused["a spec with a table wider than its header"] = refusedSpec
	refused["an old bare opener"] = "- [ ] task\n\n:::requirement\nOld.\n:::\n"
	refused["a link definition"] = "See [a].\n\n[a]: https://example.com\n"
	maps.Copy(documents, refused)

	for name, markdown := range documents {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for ending, text := range map[string]string{"LF": markdown, "CR LF": strings.ReplaceAll(markdown, "\n", "\r\n")} {
				checkStoredReading(t, ending, text, readOne(t, codec, doctext.Piece{Markdown: text, Source: doctext.Stored, Place: doctext.Whole}))
				checkSentReading(t, ending, text, readOne(t, codec, doctext.Piece{Markdown: text, Source: doctext.Sent, Place: doctext.Whole}))
			}
		})
	}
	for name, markdown := range refused {
		if read := readOne(t, codec, doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}); read.Refused == nil {
			t.Errorf("%s: read as %v, so it stands for no refused document", name, read.Blocks)
		}
	}
}

func checkStoredReading(t *testing.T, name, markdown string, read doctext.Reading) {
	t.Helper()
	want, wantErr := pmdoc.ParseRenderingWithBlockIDs(markdown, counter())
	if fmt.Sprint(read.Refused) != fmt.Sprint(wantErr) {
		t.Fatalf("%s: stored: refused with %v, want %v", name, read.Refused, wantErr)
	}
	source, err := pmdoc.VersionSource(markdown)
	if err != nil {
		source = nil
	}
	if !reflect.DeepEqual(read.Source, source) {
		t.Errorf("%s: stored: Source is %+v, want %+v", name, read.Source, source)
	}
	if read.Open {
		t.Errorf("%s: stored: a whole document is open", name)
	}
	if len(read.Starts) != len(read.Blocks) {
		t.Errorf("%s: stored: %d starts for %d blocks", name, len(read.Starts), len(read.Blocks))
	}
	last := -1
	for _, start := range read.Starts {
		if start >= 0 && start <= last {
			t.Errorf("%s: stored: the blocks start at %v, want each after the one before", name, read.Starts)
			break
		}
		last = max(last, start)
	}
	if got, err := doctext.CountTasks(t.Context(), doctext.Go(), markdown); err == nil {
		if held := pmdoc.CountTasks(documentOf(read.Blocks)); got != held {
			t.Errorf("%s: stored: the tasks %+v are counted, want the %+v that the blocks hold", name, got, held)
		}
	}
	if size := pmdoc.MeasureDocument(markdown); size.Counted && read.Counts.Elements != size.Elements {
		t.Errorf("%s: stored: %d elements, want %d", name, read.Counts.Elements, size.Elements)
	}
	if wantErr != nil {
		return
	}
	doc := documentOf(read.Blocks)
	if !doc.Equal(want) {
		t.Fatalf("%s: stored: reads otherwise than ParseRendering", name)
	}
	pmdoc.EnsureBlockIDsWith(doc, counter())
	if !doc.EqualWithBlockIDs(want) {
		t.Errorf("%s: stored: the ids differ once the caller gave the new ones", name)
	}
}

func checkSentReading(t *testing.T, name, markdown string, read doctext.Reading) {
	t.Helper()
	want, _, _, err := pmdoc.ParseWritten(markdown, nil)
	if errors.Is(err, pmdoc.ErrMisreadRendering) || errors.Is(err, pmdoc.ErrRenderingRefused) {
		if read.Refused != nil {
			t.Errorf("%s: sent: refused with %v, where only the text written back is refused (%v)", name, read.Refused, err)
		}
		return
	}
	if fmt.Sprint(read.Refused) != fmt.Sprint(err) {
		t.Fatalf("%s: sent: refused with %v, want %v", name, read.Refused, err)
	}
	if err == nil && !documentOf(read.Blocks).Equal(want) {
		t.Errorf("%s: sent: reads otherwise than ParseWritten", name)
	}
}

func TestTheGoCopyWritesAsPmdoc(t *testing.T) {
	t.Parallel()
	codec := doctext.Go()
	for name, markdown := range corpus(t, "corpus") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc, err := pmdoc.ParseRenderingWithBlockIDs(markdown, counter())
			if err != nil {
				t.Fatal(err)
			}
			want, offsets, err := pmdoc.RenderWithBlockOffsets(doc)
			if err != nil {
				t.Fatal(err)
			}
			writing := writeOne(t, codec, doctext.Run{Blocks: doc.Children, Place: doctext.Whole})
			placed := slices.DeleteFunc(writing.Offsets, func(offset pmdoc.BlockOffset) bool {
				return offset.From == offset.To && !slices.ContainsFunc(offsets, func(written pmdoc.BlockOffset) bool { return written.ID == offset.ID })
			})
			if writing.Refused != nil || !writing.Same || writing.Markdown != want || len(placed) != len(offsets) || len(placed) > 0 && !reflect.DeepEqual(placed, offsets) {
				t.Fatalf("written as %q, same %t, refused %v, offsets %+v; want %q, %+v", writing.Markdown, writing.Same, writing.Refused, writing.Offsets, want, offsets)
			}
			for index, start := range writing.Starts {
				id := doc.Children[index].ID()
				at := slices.IndexFunc(offsets, func(offset pmdoc.BlockOffset) bool { return offset.ID == id })
				if at >= 0 && offsets[at].From != start {
					t.Errorf("block %d starts at %d, want %d", index, start, offsets[at].From)
				}
			}
		})
	}
}

func TestABlockReadsAndWritesAloneAsInItsDocument(t *testing.T) {
	t.Parallel()
	codec := doctext.Go()
	checked := 0
	for name, markdown := range corpus(t, "corpus") {
		whole := readOne(t, codec, doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole})
		if len(whole.Blocks) < 2 {
			continue
		}
		pmdoc.EnsureBlockIDsWith(documentOf(whole.Blocks), counter())
		written := writeOne(t, codec, doctext.Run{Blocks: whole.Blocks, Place: doctext.Whole})
		labels := pmdoc.FootnoteDefinitionLabels(documentOf(whole.Blocks))
		var parts []string
		var offsets []pmdoc.BlockOffset
		var counts doctext.Counts
		for index, block := range whole.Blocks {
			run := doctext.Run{Blocks: []*pmdoc.Node{block}, Place: doctext.Inside, Footnotes: labels, Before: whole.Blocks[:index]}
			piece := doctext.Piece{Source: doctext.Stored, Place: doctext.Inside, Footnotes: labels}
			if index == 0 {
				run.Place, run.Before, piece.Place = doctext.Opening, nil, doctext.Opening
			}
			alone := writeOne(t, codec, run)
			if alone.Refused != nil || !alone.Same {
				t.Errorf("%s: block %d alone is written as %q, same %t, refused %v", name, index, alone.Markdown, alone.Same, alone.Refused)
				continue
			}
			parts = append(parts, alone.Markdown)
			for _, offset := range alone.Offsets {
				offset.From += written.Starts[index]
				offset.To += written.Starts[index]
				offsets = append(offsets, offset)
			}
			piece.Markdown = alone.Markdown
			read := readOne(t, codec, piece)
			if read.Refused != nil || read.Open {
				t.Errorf("%s: block %d alone, %q: refused %v, open %t", name, index, alone.Markdown, read.Refused, read.Open)
			}
			if alone.Counts != read.Counts {
				t.Errorf("%s: block %d alone, %q: written with the counts %+v, want %+v", name, index, alone.Markdown, alone.Counts, read.Counts)
			}
			counts.Elements += read.Counts.Elements
			checked++
		}
		if whole.Blocks[0].Type == "hr" {
			if !strings.HasPrefix(parts[0], "***") {
				t.Errorf("%s: the rule that opens the document is written alone as %q, want ***", name, parts[0])
			}
			parts[0] = written.Markdown[:len("***")] + parts[0][len("***"):]
		}
		if joined := strings.Join(parts, "\n"); joined != written.Markdown {
			t.Errorf("%s: the blocks written alone make %q, want %q", name, joined, written.Markdown)
		}
		if !reflect.DeepEqual(offsets, written.Offsets) {
			t.Errorf("%s: the offsets of the blocks written alone are %+v, want %+v", name, offsets, written.Offsets)
		}
		if again := readOne(t, codec, doctext.Piece{Markdown: written.Markdown, Source: doctext.Stored, Place: doctext.Whole}); counts.Elements != again.Counts.Elements || written.Counts != again.Counts {
			t.Errorf("%s: the blocks alone count %d elements, and the document is written with the counts %+v; want %+v", name, counts.Elements, written.Counts, again.Counts)
		}
	}
	if checked < 500 {
		t.Errorf("%d blocks were checked, want 500 or more", checked)
	}
}

func TestARuleThatOpensADocumentStaysARuleWhateverFollows(t *testing.T) {
	t.Parallel()
	codec := doctext.Go()
	blocks := []*pmdoc.Node{{Type: "hr"}, {Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "a: 1"}}}}
	opening := writeOne(t, codec, doctext.Run{Blocks: blocks, Place: doctext.Opening})
	if opening.Markdown != "***\n\na: 1\n" || !opening.Same || opening.Refused != nil {
		t.Fatalf("written as %q, same %t, refused %v", opening.Markdown, opening.Same, opening.Refused)
	}
	joined := readOne(t, codec, doctext.Piece{Markdown: opening.Markdown + "\n---\n\nLast\n", Source: doctext.Stored, Place: doctext.Whole})
	if types := typesOf(joined.Blocks); types != "hr paragraph hr paragraph" {
		t.Errorf("before another rule it reads as %s", types)
	}
	if whole := writeOne(t, codec, doctext.Run{Blocks: blocks, Place: doctext.Whole}); whole.Markdown != "---\n\na: 1\n" {
		t.Errorf("the whole document is written as %q", whole.Markdown)
	}
}

func TestOneRefusedPieceLeavesTheOthersGood(t *testing.T) {
	t.Parallel()
	readings, err := doctext.Go().Read(t.Context(), []doctext.Piece{
		{Markdown: "First\n", Source: doctext.Sent, Place: doctext.Whole},
		{Markdown: "<div>\n\nno\n", Source: doctext.Sent, Place: doctext.Whole},
		{Markdown: "Third\n", Source: doctext.Stored, Place: doctext.Whole},
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(readings) != 3 {
		t.Fatalf("Read answered %d pieces, want 3", len(readings))
	}
	if !errors.Is(readings[1].Refused, pmdoc.ErrBlockHTML) {
		t.Errorf("the second piece is refused with %v, want %v", readings[1].Refused, pmdoc.ErrBlockHTML)
	}
	for index, want := range map[int]string{0: "First", 2: "Third"} {
		reading := readings[index]
		if reading.Refused != nil || len(reading.Blocks) != 1 || pmdoc.TextContent(reading.Blocks[0]) != want {
			t.Errorf("piece %d reads as %v, refused %v; want the paragraph %q", index, reading.Blocks, reading.Refused, want)
		}
	}
}

func TestANewBlockComesBackWithoutAnID(t *testing.T) {
	t.Parallel()
	const held = ":::callout{#c1 kind=\"note\" title=\"T\"}\nHeld.\n:::\n"
	const fresh = ":::callout{kind=\"note\" title=\"T\"}\nNew.\n:::\n"
	for _, row := range []struct {
		name, markdown string
		ids            []string
		written        string
	}{
		{name: "prose", markdown: "One\n\nTwo\n", ids: []string{"", ""}, written: "One\n\nTwo\n"},
		{name: "a typed block with an id", markdown: "One\n\n" + held, ids: []string{"", "c1"}, written: "One\n\n" + held},
		{name: "a typed block without one", markdown: "One\n\n" + fresh, ids: []string{"", ""}},
	} {
		for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
			read := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.markdown, Source: source, Place: doctext.Whole, WriteBack: true})
			var ids []string
			for _, block := range read.Blocks {
				ids = append(ids, block.ID())
			}
			if read.Refused != nil || !reflect.DeepEqual(ids, row.ids) {
				t.Errorf("%s, source %d: ids %q, refused %v; want %q", row.name, source, ids, read.Refused, row.ids)
			}
			switch {
			case row.written == "" && read.Written != nil:
				t.Errorf("%s, source %d: written as %q before the caller gave the id", row.name, source, read.Written.Markdown)
			case row.written != "" && (read.Written == nil || read.Written.Markdown != row.written || !read.Written.Same):
				t.Errorf("%s, source %d: written as %+v, want %q", row.name, source, read.Written, row.written)
			}
		}
	}
}

func TestAnEmptyParagraphHasTheSamePlaceReadAndWritten(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"", "  - \tx", "- # a\n- \n", "- ***\n", "1. - x\n", "> - ```\n>   x\n>   ```\n", "- - # a\n", "> \n",
		":::ask{#a1 multiple=\"false\" state=\"open\" urgency=\"med\"}\n- x\n:::\n", "- :::callout{#c1 kind=\"note\" title=\"T\"}\n  :::\n- a\n\n  :::callout{#c2 kind=\"note\" title=\"T\"}\n  :::\n",
	} {
		written := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}).Written
		if written == nil || !written.Same {
			t.Errorf("%q: written back as %+v", markdown, written)
			continue
		}
		var placed, read []string
		for _, offset := range written.Offsets {
			if offset.Type == "paragraph" && offset.From == offset.To {
				placed = append(placed, fmt.Sprint(offset.ID, " at ", offset.From))
			}
		}
		for _, block := range readOne(t, doctext.Go(), doctext.Piece{Markdown: written.Markdown, Source: doctext.Stored, Place: doctext.Whole}).Source {
			if block.Type == "paragraph" && block.From == block.To {
				read = append(read, fmt.Sprint("/", block.Path, " at ", max(block.From, 0)))
			}
		}
		if len(read) == 0 || !slices.Equal(placed, read) {
			t.Errorf("%q is written as %q with empty paragraphs %q, and read with %q", markdown, written.Markdown, placed, read)
		}
	}
}

func TestAWriteBackNamesABlockWithoutAnIDByItsPath(t *testing.T) {
	t.Parallel()
	const markdown = "- a\n  - b\n\n  > c\n\n| x |\n| - |\n| y |\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nIn\n:::\n\nEnd\n"
	read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Sent, Place: doctext.Whole, WriteBack: true})
	if read.Refused != nil || read.Written == nil {
		t.Fatalf("read with the refusal %v, written as %+v", read.Refused, read.Written)
	}
	pmdoc.EnsureBlockIDsWith(documentOf(read.Blocks), counter())
	ids := map[string]string{}
	pathsOf(read.Blocks, "", ids)
	named := 0
	for index, offset := range read.Written.Offsets {
		if path, unnamed := strings.CutPrefix(offset.ID, "/"); unnamed {
			read.Written.Offsets[index].ID = ids[path]
			named++
		}
	}
	want := writeOne(t, doctext.Go(), doctext.Run{Blocks: read.Blocks, Place: doctext.Whole})
	if named != len(want.Offsets)-1 || !reflect.DeepEqual(*read.Written, want) {
		t.Errorf("with %d paths replaced: %+v, want %+v", named, *read.Written, want)
	}
}

func TestAPieceWithoutSourceOrPlaceIsRefused(t *testing.T) {
	t.Parallel()
	paragraph := []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}}
	pieces := []doctext.Piece{
		{Markdown: "x\n", Source: doctext.Sent, Place: doctext.Inside},
		{Markdown: "x\n", Place: doctext.Whole},
		{Markdown: "x\n", Source: doctext.Sent},
		{Markdown: "x\n", Source: doctext.Stored + 1, Place: doctext.Whole},
		{Markdown: "x\n", Source: doctext.Sent, Place: doctext.Inside + 1},
		{Markdown: "x\n", Source: doctext.Sent, Place: doctext.Opening, Parent: "callout"},
		{Markdown: "x\n", Source: doctext.Stored, Place: doctext.Whole, Footnotes: []string{"a"}},
	}
	readings, err := doctext.Go().Read(t.Context(), pieces)
	if err != nil {
		t.Fatal(err)
	}
	for index, reading := range readings {
		if refused := errors.Is(reading.Refused, doctext.ErrRequest); refused != (index > 0) {
			t.Errorf("piece %+v: refused %v", pieces[index], reading.Refused)
		}
	}
	runs := []doctext.Run{
		{Blocks: paragraph, Place: doctext.Inside, Before: paragraph},
		{Blocks: paragraph},
		{Blocks: paragraph, Place: doctext.Whole, Before: paragraph},
		{Blocks: paragraph, Place: doctext.Opening, Parent: "callout"},
		{Blocks: paragraph, Place: doctext.Inside, Before: []*pmdoc.Node{nil}},
	}
	writings, err := doctext.Go().Write(t.Context(), runs)
	if err != nil {
		t.Fatal(err)
	}
	for index, writing := range writings {
		if refused := errors.Is(writing.Refused, doctext.ErrRequest); refused != (index > 0) {
			t.Errorf("run %+v: refused %v", runs[index], writing.Refused)
		}
	}
}

func TestAPieceReadsInItsPlace(t *testing.T) {
	t.Parallel()
	const questionReading = ":::reading{#rd-one}\nText.\n:::\n"
	for _, row := range []struct {
		name   string
		piece  doctext.Piece
		types  string
		open   bool
		links  bool
		refuse error
	}{
		{name: "front matter opens the document", piece: doctext.Piece{Markdown: "---\na: 1\n---\n", Place: doctext.Opening}, types: "frontmatter"},
		{name: "and is a rule and a heading inside it", piece: doctext.Piece{Markdown: "---\na: 1\n---\n", Place: doctext.Inside}, types: "hr heading"},
		{name: "front matter that is not closed", piece: doctext.Piece{Markdown: "---\na: 1\n", Place: doctext.Opening}, types: "hr paragraph", open: true},
		{name: "a code block that is not closed", piece: doctext.Piece{Markdown: "a\n\n```\nb\n", Place: doctext.Inside}, types: "paragraph code_block", open: true},
		{name: "a code block that is", piece: doctext.Piece{Markdown: "a\n\n```\nb\n```\n", Place: doctext.Inside}, types: "paragraph code_block"},
		{name: "a code block in a list item", piece: doctext.Piece{Markdown: "- a\n\n  ```\n  b\n", Place: doctext.Inside}, types: "bullet_list", open: true},
		{name: "a typed block that is not closed", piece: doctext.Piece{Markdown: ":::callout{#c1 kind=\"note\" title=\"T\"}\na\n", Place: doctext.Inside}, open: true, refuse: pmdoc.ErrSchema},
		{name: "front matter that is not closed before a line that is nested too deep", piece: doctext.Piece{Markdown: "---\n" + strings.Repeat("**", 101) + "a" + strings.Repeat("**", 101) + "\n", Place: doctext.Opening}, open: true, refuse: pmdoc.ErrSchema},
		{name: "a whole document is never open", piece: doctext.Piece{Markdown: "```\nb\n", Place: doctext.Whole}, types: "code_block"},
		{name: "a link definition", piece: doctext.Piece{Markdown: "See [a].\n\n[a]: https://example.com\n", Place: doctext.Inside}, types: "paragraph", links: true},
		{name: "a reading of a question", piece: doctext.Piece{Markdown: questionReading, Place: doctext.Inside, Parent: "ask"}, types: "reading"},
		{name: "and outside one", piece: doctext.Piece{Markdown: questionReading, Place: doctext.Inside}, refuse: pmdoc.ErrSchema},
	} {
		row.piece.Source = doctext.Stored
		if read := readOne(t, doctext.Go(), row.piece); read.Links != row.links {
			t.Errorf("%s: links %t in a stored text, want %t", row.name, read.Links, row.links)
		}
		row.piece.Source = doctext.Sent
		read := readOne(t, doctext.Go(), row.piece)
		types := typesOf(read.Blocks)
		if !errors.Is(read.Refused, row.refuse) || types != row.types || read.Open != row.open || read.Links != row.links {
			t.Errorf("%s: %q, open %t, links %t, refused %v; want %q, %t, %t, %v", row.name, types, read.Open, read.Links, read.Refused, row.types, row.open, row.links, row.refuse)
		}
	}
}

func TestAPieceKeepsItsReferencesToFootnotesOutsideIt(t *testing.T) {
	t.Parallel()
	marks := strings.Repeat("**", 101)
	nearTheLimit := "x[^a]\n\n" + strings.Repeat("***\n", 21840)
	pastIt := pmdoc.WithStandInDefinitions(nearTheLimit, []string{"a", "b", "c", "d"})
	if read := readOne(t, doctext.Go(), doctext.Piece{Markdown: pastIt, Source: doctext.Sent, Place: doctext.Inside}); read.Refused == nil {
		t.Fatal("with a definition of each footnote, the text near the limit is still accepted, so its row shows nothing")
	}
	for _, row := range []struct {
		name, markdown string
		outside        []string
		source         doctext.Source
		want           []string
	}{
		{"sent", "Text[^a] and [^b].\n", []string{"a"}, doctext.Sent, []string{"a"}},
		{"stored", "Text[^a] and [^b].\n", []string{"a"}, doctext.Stored, []string{"a"}},
		{"beside footnotes that the piece does not name", nearTheLimit, []string{"a", "b", "c", "d"}, doctext.Sent, []string{"a"}},
		{"beside one that the piece defines", "Text[^a] and [^b].\n\n[^b]: own\n", []string{"a", "b"}, doctext.Stored, []string{"a", "b"}},
		{"with Markdown in its label", "See [^`x`].\n", []string{"`x`"}, doctext.Stored, []string{"`x`"}},
		{"with more marks in its label than a text can hold", "See [^" + marks + "x" + marks + "].\n\n- one\n", []string{marks + "x" + marks}, doctext.Stored, []string{marks + "x" + marks}},
	} {
		read := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.markdown, Source: row.source, Place: doctext.Inside, Footnotes: row.outside})
		if read.Refused != nil || len(read.Blocks) != len(read.Starts) {
			t.Errorf("%s: %d blocks, %d starts, refused %v", row.name, len(read.Blocks), len(read.Starts), read.Refused)
			continue
		}
		if alone := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.markdown, Source: row.source, Place: doctext.Inside}); alone.Refused == nil && !reflect.DeepEqual(read.Source, alone.Source) {
			t.Errorf("%s: Source is %+v, want that of the piece without footnotes outside it, %+v", row.name, read.Source, alone.Source)
		}
		var got []string
		for _, node := range read.Blocks[0].Children {
			if note, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok {
				got = append(got, note.Label.Value())
			}
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("%s: the references are %q, want %q", row.name, got, row.want)
		}
	}
}

func TestAPieceReadsItsReferencesAsItsDocumentDoes(t *testing.T) {
	t.Parallel()
	const note = "[^1]: note\n\n"
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}"
	for _, row := range []struct {
		name, before, piece, after string
		open                       bool
		footnotes                  []string
	}{
		{name: "before an open code block", before: note, piece: "See [^1].\n\n```\ncode\n", open: true},
		{name: "before one in a list", before: note, piece: "See [^1].\n\n- ```\n  code\n", open: true},
		{name: "before one in a quote", before: note, piece: "See [^1].\n\n> ```\n> code\n", open: true},
		{name: "before one in a footnote", before: note, piece: "See [^1].\n\n[^2]: x\n\n    ```\n    code\n", open: true},
		{name: "before one in a list of a text with carriage returns", before: note, piece: "See [^1].\r\n\r\n- ```\r\n  code\r\n", open: true},
		{name: "before a closed one in a list", before: note, piece: "See [^1].\n\n- ```\n  code\n  ```\n"},
		{name: "before an open typed block in a list", before: note, piece: "See [^1].\n\n- " + callout + "\n  text\n", open: true},
		{name: "before an open typed block in a quote", before: note, piece: "See [^1].\n\n> " + callout + "\n> text\n", open: true},
		{name: "behind front matter and before an open code block in a list", piece: "---\na: 1\n---\n\nSee [^1].\n\n- ```\n  code\n", after: "  ```\n\n" + note, open: true},
		{name: "behind front matter", piece: "---\na: 1\n---\n\nSee [^1].\n\n" + callout + "\ntext\n:::\n", after: "\n" + note},
		{name: "behind front matter with carriage returns and nothing else", piece: "---\r\na: 1\r\n---\r\n\r\nSee [^1].\r\n", after: "\r\n" + note},
		{name: "behind front matter with carriage returns", piece: "---\r\na: 1\r\n---\r\n\r\nSee [^1].\r\n\r\n" + callout + "\r\ntext\r\n:::\r\n", after: "\r\n" + note},
		{name: "before a closed typed block in a text with carriage returns", before: note, piece: "See [^1].\r\n\r\n" + callout + "\r\ntext\r\n:::\r\n"},
		{name: "behind a rule and a heading with carriage returns", piece: "---\r\n\r\n# H\r\n\r\n---\r\n\r\nSee [^1].\r\n", after: "\r\n" + note},
		{name: "before a typed block between lone carriage returns", before: note, piece: "See [^1].\r\r:::requirement\rOld.\r:::"},
		{name: "right before brackets", before: note, piece: "See [^1](https://example.com).\n"},
		{name: "in a refused text", before: note, piece: "See [^1].\n\n<div>\n"},
		{name: "with an escape that its label does not need", before: "[^a\\_b]: note\n\n", piece: "See [^a\\_b].\n", footnotes: []string{"a_b"}},
		{name: "with an entity in its label", before: "[^a&amp;b]: note\n\n", piece: "See [^a&amp;b].\n", footnotes: []string{"a&b"}},
		{name: "before an open code block of tildes", before: note, piece: "See [^1].\n\n~~~\ncode\n", open: true},
		{name: "in a list before a typed block of no known type", before: note, piece: "- [ ] See [^1].\n\n:::unknown{#b1}\nx\n:::\n"},
	} {
		form := doctext.Piece{Markdown: row.piece, Source: doctext.Stored, Place: doctext.Inside, Footnotes: []string{"1"}}
		if row.before == "" {
			form.Place = doctext.Opening
		}
		if row.footnotes != nil {
			form.Footnotes = row.footnotes
		}
		whole := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.before + row.piece + row.after, Source: doctext.Stored, Place: doctext.Whole})
		read := readOne(t, doctext.Go(), form)
		form.Footnotes = nil
		if bare := readOne(t, doctext.Go(), form); read.Open != bare.Open || read.Links != bare.Links || !slices.Equal(read.Starts, bare.Starts) || !reflect.DeepEqual(read.Source, bare.Source) {
			t.Errorf("%s: open %t, links %t, starts %v, places %s; without the labels %t, %t, %v, %s", row.name, read.Open, read.Links, read.Starts, asJSON(t, read.Source), bare.Open, bare.Links, bare.Starts, asJSON(t, bare.Source))
		}
		if read.Open != row.open || (read.Refused == nil) != (whole.Refused == nil) {
			t.Errorf("%s: open %t, want %t; refused %v, and the whole document %v", row.name, read.Open, row.open, read.Refused, whole.Refused)
		}
		skip := 0
		if row.before != "" {
			skip = 1
		}
		if len(read.Blocks) == 0 || len(whole.Blocks) < skip+len(read.Blocks) {
			t.Errorf("%s: %d blocks, and the whole document has %d", row.name, len(read.Blocks), len(whole.Blocks))
			continue
		}
		want := whole.Blocks[skip : skip+len(read.Blocks)]
		if !reflect.DeepEqual(read.Blocks, want) {
			t.Errorf("%s: the piece reads as\n%s\nand in its document as\n%s", row.name, asJSON(t, read.Blocks), asJSON(t, want))
		}
		var places []pmdoc.SourceBlock
		definition := ""
		if row.after != "" {
			definition, _, _ = strings.Cut(whole.Source[len(whole.Source)-1].Path, ".")
		}
		for _, block := range whole.Source {
			top, below, nested := strings.Cut(block.Path, ".")
			index, err := strconv.Atoi(top)
			if err != nil {
				t.Fatal(err)
			}
			if index -= skip; index < 0 || top == definition {
				continue
			}
			if block.Path = strconv.Itoa(index); nested {
				block.Path += "." + below
			}
			if block.From >= 0 {
				block.From -= len(row.before)
				block.To -= len(row.before)
			}
			if block.Typed != nil {
				typed := *block.Typed
				typed.From -= len(row.before)
				typed.To -= len(row.before)
				block.Typed = &typed
			}
			places = append(places, block)
		}
		if !row.open && !reflect.DeepEqual(read.Source, places) {
			t.Errorf("%s: the places are\n%s\nand in its document\n%s", row.name, asJSON(t, read.Source), asJSON(t, places))
		}
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestARefusedStoredPieceKeepsWhatCanBeRead(t *testing.T) {
	t.Parallel()
	long := "[a]: https://example.com/" + strings.Repeat("x", 64<<10) + "\n\nText [a].\n\n"
	for _, row := range []struct {
		name, markdown, types string
		starts                []int
		links                 bool
		tasks                 int
	}{
		{name: "the blocks of a typed block", markdown: ":::unknown{#b1}\nfirst\n\nsecond\n:::\n", types: "paragraph paragraph", starts: []int{16, 23}},
		{name: "a list with HTML in it", markdown: "Text\n\n- [x] a\n\n  <div>\n", types: "paragraph bullet_list", starts: []int{0, 6}, tasks: 1},
		{name: "a link definition in a quote", markdown: "> See [a].\n>\n> [a]: https://example.com\n", types: "blockquote", starts: []int{0}, links: true},
		{name: "a link definition that opens a quote", markdown: "> [a]: https://example.com\n>\n> See [a].\n", types: "blockquote", starts: []int{0}, links: true},
		{name: "HTML in a quote with a task", markdown: "> <div>\n>\n> - [x] a\n", types: "blockquote", starts: []int{0}, tasks: 1},
		{name: "a quote of HTML alone", markdown: "Text\n\n> <div>\n", types: "paragraph", starts: []int{0}},
		{name: "a link definition in a footnote", markdown: "[^1]: See [a].\n\n    [a]: https://example.com\n", types: "footnote_definition", starts: []int{0}, links: true},
		{name: "a few links with a long address", markdown: long + "- [ ] [a]\n", types: "paragraph bullet_list", starts: []int{len(long) - len("Text [a].\n\n"), len(long)}, links: true, tasks: 1},
		{name: "more of them than a document holds", markdown: long + strings.Repeat("- [ ] [a]\n", 200), types: "bullet_list", starts: []int{len(long)}, links: true, tasks: 200},
	} {
		read := readOne(t, doctext.Go(), doctext.Piece{Markdown: row.markdown, Source: doctext.Stored, Place: doctext.Inside})
		if read.Refused == nil {
			t.Errorf("%s: it is not refused", row.name)
		}
		if types := typesOf(read.Blocks); types != row.types || !slices.Equal(read.Starts, row.starts) || read.Links != row.links {
			t.Errorf("%s: %q at %v, links %t; want %q at %v, %t", row.name, types, read.Starts, read.Links, row.types, row.starts, row.links)
		}
		if tasks := pmdoc.CountTasks(documentOf(read.Blocks)); tasks.Total != row.tasks {
			t.Errorf("%s: %d tasks, want %d", row.name, tasks.Total, row.tasks)
		}
	}
}

// Not parallel: it reads how many bytes the process allocates.
func TestARefusedStoredPieceCountsItsAddressesWithoutCopies(t *testing.T) {
	const address, uses = 512 << 10, 1000
	markdown := ":::unknown\n:::\n\n" + strings.Repeat("[![](i)][r]\n", uses) + "\n[r]: https://example.com/" + strings.Repeat("x", address) + "\n"
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole})
	runtime.ReadMemStats(&after)
	if read.Refused == nil || !read.Links {
		t.Errorf("refused %v, links %t; want a refused text with a link definition", read.Refused, read.Links)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > uses*address/4 {
		t.Errorf("the reading allocates %d bytes, and %d links to one address of %d bytes hold %d", allocated, uses, address, uses*address)
	}
}

func TestARunOfAnEmptyParagraphHasNoText(t *testing.T) {
	t.Parallel()
	for name, children := range map[string][]*pmdoc.Node{"no text": nil, "a hard break": {{Type: "hardbreak"}}} {
		paragraph := &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("p1")}, Children: children}
		writing := writeOne(t, doctext.Go(), doctext.Run{Blocks: []*pmdoc.Node{paragraph}, Place: doctext.Inside})
		want := doctext.Writing{Starts: []int{0}, Offsets: []pmdoc.BlockOffset{{ID: "p1", Type: "paragraph"}}, Same: true}
		if !reflect.DeepEqual(writing, want) {
			t.Errorf("%s: written as %+v, want %+v", name, writing, want)
		}
		writing = writeOne(t, doctext.Go(), doctext.Run{
			Blocks: bulletList("b"), Before: append(bulletList("a"), paragraph), Place: doctext.Inside,
		})
		if writing.Markdown != "* b\n" {
			t.Errorf("%s: the list after a list and it is written as %q, want %q", name, writing.Markdown, "* b\n")
		}
	}
}

func bulletList(text string) []*pmdoc.Node {
	return []*pmdoc.Node{{Type: "bullet_list", Children: []*pmdoc.Node{{
		Type: "list_item", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}},
	}}}}
}

func TestAStartIsAByteOfTheGivenMarkdown(t *testing.T) {
	t.Parallel()
	const mark = "\ufeff"
	for _, markdown := range []string{
		"first\n\nsecond\n\n- third\n",
		"first\r\n\r\nsecond\r\n\r\n- third\r\n",
		mark + "first\r\n\r\nsecond\n\n- third\n",
		"first\x00\r\n\r\nsecond\x00\n\n- third\n",
		"first\nsecond | b\n--- | ---\n\n- third\n",
		"first\n  second | b\n--- | ---\n\n- third\n",
	} {
		for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
			read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: source, Place: doctext.Whole})
			if read.Refused != nil || len(read.Starts) != 3 {
				t.Errorf("%q, source %d: starts %v, refused %v; want three blocks", markdown, source, read.Starts, read.Refused)
				continue
			}
			for index, want := range []string{"first", "second", "- third"} {
				if start := read.Starts[index]; start < 0 || !strings.HasPrefix(markdown[start:], want) {
					t.Errorf("%q, source %d: block %d starts at %d, want the byte of %q", markdown, source, index, start, want)
				}
			}
		}
	}
}

func TestTheSourceHasThePlacesOfTheWriter(t *testing.T) {
	t.Parallel()
	codec := doctext.Go()
	checked := 0
	for name, markdown := range corpus(t, "corpus") {
		doc, err := pmdoc.ParseRenderingWithBlockIDs(markdown, counter())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		written := writeOne(t, codec, doctext.Run{Blocks: doc.Children, Place: doctext.Whole})
		places := map[string]pmdoc.BlockOffset{}
		for _, offset := range written.Offsets {
			places[offset.ID] = offset
		}
		ids := map[string]string{}
		pathsOf(doc.Children, "", ids)
		for _, text := range []string{written.Markdown, strings.ReplaceAll(written.Markdown, "\n", "\r\n")} {
			moved := func(offset int) int {
				if len(text) > len(written.Markdown) {
					return offset + strings.Count(written.Markdown[:offset], "\n")
				}
				return offset
			}
			read := readOne(t, codec, doctext.Piece{Markdown: text, Source: doctext.Stored, Place: doctext.Whole})
			if !strings.Contains(text, "\r") && (read.Refused != nil || len(read.Starts) != len(doc.Children)) {
				t.Errorf("%s: %d blocks start at %v, refused %v", name, len(doc.Children), read.Starts, read.Refused)
				continue
			}
			for _, block := range read.Source {
				want, placed := places[ids[block.Path]]
				if !placed || want.From == want.To && !strings.Contains(block.Path, ".") {
					continue
				}
				checked++
				if block.Type == "blockquote" && block.From >= 0 && block.From < moved(want.From) && strings.Trim(text[block.From:moved(want.From)], "> \r\n") == "" {
					block.From = moved(want.From)
				}
				if block.From != moved(want.From) || block.To != moved(want.To) {
					t.Errorf("%s: block %s, a %s, stands at %d to %d, want %d to %d, %q", name, block.Path, block.Type, block.From, block.To, moved(want.From), moved(want.To), written.Markdown[want.From:want.To])
				}
			}
		}
	}
	if checked < 2000 {
		t.Errorf("%d places were checked, want 2000 or more", checked)
	}
}

func pathsOf(blocks []*pmdoc.Node, within string, ids map[string]string) {
	for index, block := range blocks {
		path := within + strconv.Itoa(index)
		ids[path] = block.ID()
		pathsOf(block.Children, path+".", ids)
	}
}

func TestEachBlockOfASourceHasItsPlace(t *testing.T) {
	t.Parallel()
	const markdown = "---\ntitle: a\n---\n\n> - one\n>   two\n\n- [x] done\n- \n\nTitle\n===\n\n| a | b |\n| - | - |\n| c |  |\n\n```go\nx\n```\n\n:::callout{kind=\"note\"}\nInside\n:::\n\n[^n]: note\n\n    more\n"
	want := map[string]string{
		"0":     "---\ntitle: a\n---",
		"1":     "> - one\n>   two",
		"1.0":   "- one\n>   two",
		"1.0.0": "- one\n>   two", "1.0.0.0": "one\n>   two",
		"2":   "- [x] done\n- ",
		"2.0": "- [x] done", "2.0.0": "done", "2.1": "- ", "2.1.0": "",
		"3":   "Title\n===",
		"4":   "| a | b |\n| - | - |\n| c |  |",
		"4.0": "| a | b |", "4.0.0": "a", "4.0.0.0": "a", "4.0.1": "b", "4.0.1.0": "b",
		"4.1": "| c |  |", "4.1.0": "c", "4.1.0.0": "c",
		"5":   "```go\nx\n```",
		"6":   ":::callout{kind=\"note\"}\nInside\n:::",
		"6.0": "Inside",
		"7":   "[^n]: note\n\n    more", "7.0": "note", "7.1": "more",
	}
	absent := []string{"4.1.1", "4.1.1.0"}
	for _, text := range []string{markdown, "\ufeff" + strings.ReplaceAll(markdown, "\n", "\r\n")} {
		for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
			read := readOne(t, doctext.Go(), doctext.Piece{Markdown: text, Source: source, Place: doctext.Whole})
			if read.Refused != nil && (source == doctext.Sent || text == markdown) {
				t.Fatalf("source %d: %v", source, read.Refused)
			}
			got := map[string]string{}
			for _, block := range read.Source {
				if slices.Contains(absent, block.Path) {
					if block.From != -1 || block.To != -1 {
						t.Errorf("source %d: block %s stands at %d to %d, want none", source, block.Path, block.From, block.To)
					}
					continue
				}
				if block.From < 0 || block.To < block.From || block.To > len(text) {
					t.Errorf("source %d: block %s, a %s, stands at %d to %d of %d bytes", source, block.Path, block.Type, block.From, block.To, len(text))
					continue
				}
				got[block.Path] = strings.ReplaceAll(text[block.From:block.To], "\r\n", "\n")
			}
			if !maps.Equal(got, want) {
				t.Errorf("source %d: the blocks stand at\n%q, want\n%q", source, got, want)
			}
		}
	}
}

func TestABrokenTypedBlockIsListed(t *testing.T) {
	t.Parallel()
	const before = "First\n\n"
	for _, row := range []struct {
		name, markdown string
		want           []doctext.BrokenBlock
	}{
		{"text after a question's options", ":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\n- REST: a\n- gRPC: b\n\nmore\n:::\n", []doctext.BrokenBlock{{Type: "ask", ID: "a", Line: 3, Rule: "paragraph+ bullet_list?", Broke: "a paragraph after its options"}}},
		{"a second list of a question", ":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- REST: a\n\n* gRPC: b\n:::\n", []doctext.BrokenBlock{{Type: "ask", ID: "a", Line: 3, Rule: "paragraph+ bullet_list?", Broke: "a second bullet list"}}},
		{"a heading in a requirement in a quote", "> :::requirement{#r}\n> Words\n>\n> # Title\n> :::\n", []doctext.BrokenBlock{{Type: "requirement", ID: "r", Line: 3, Rule: "paragraph+", Broke: "a heading"}}},
		{"two requirements", ":::requirement{#r}\n- a\n:::\n\n:::requirement{#s}\n***\n:::\n", []doctext.BrokenBlock{{Type: "requirement", ID: "r", Line: 3, Rule: "paragraph+", Broke: "a bullet list"}, {Type: "requirement", ID: "s", Line: 7, Rule: "paragraph+", Broke: "a horizontal rule"}}},
		{"a question of a right shape", ":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- REST: a\n:::\n", nil},
	} {
		for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
			for _, lineEnd := range []string{"\n", "\r\n"} {
				read := readOne(t, doctext.Go(), doctext.Piece{Markdown: strings.ReplaceAll(before+row.markdown, "\n", lineEnd), Source: source, Place: doctext.Whole})
				if !reflect.DeepEqual(read.Broken, row.want) {
					t.Errorf("%s, source %d: broken %+v, want %+v; refused %v", row.name, source, read.Broken, row.want, read.Refused)
				}
			}
		}
	}
}

func TestEachTypeWithAContentRuleNamesItsBreak(t *testing.T) {
	t.Parallel()
	for name, rule := range map[string]string{
		"ask": "paragraph+ bullet_list?", "check": "paragraph+", "component": "paragraph+", "conclusion": "paragraph+",
		"plan_task": "paragraph+", "reading": "paragraph+", "requirement": "paragraph+",
	} {
		markdown := ":::" + name + "{#x}\nWords\n\n> no\n:::\n"
		for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
			read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: source, Place: doctext.Whole})
			want := []doctext.BrokenBlock{{Type: name, ID: "x", Line: 1, Rule: rule, Broke: "a blockquote"}}
			if !reflect.DeepEqual(read.Broken, want) {
				t.Errorf("%s, source %d: broken %+v, want %+v; refused %v", name, source, read.Broken, want, read.Refused)
			}
		}
	}
}

func TestAWritingThatReadsOtherwiseKeepsItsText(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string]error{
		"> [^n]: -\n> -\n":                    pmdoc.ErrMisreadRendering,
		"2. [^N]:\n       12. *\n       --\n": pmdoc.ErrRenderingRefused,
	} {
		for _, place := range []doctext.Place{doctext.Whole, doctext.Inside} {
			read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Sent, Place: place, WriteBack: true})
			if read.Refused != nil || read.Written == nil {
				t.Errorf("%q, place %d: refused %v, written %+v; want it read", markdown, place, read.Refused, read.Written)
				continue
			}
			if written := read.Written; written.Markdown == "" || written.Same || !errors.Is(written.Refused, want) {
				t.Errorf("%q, place %d: written as %q, same %t, refused %v; want the text beside %v", markdown, place, written.Markdown, written.Same, written.Refused, want)
			}
		}
	}
	broken := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{nil}}
	after, err := doctext.Go().Write(t.Context(), []doctext.Run{
		{Blocks: bulletList("b"), Before: []*pmdoc.Node{broken}, Place: doctext.Inside}, {Blocks: bulletList("b"), Place: doctext.Inside},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(after[0].Refused, pmdoc.ErrSchema) || after[0].Markdown != "" || after[1].Markdown != "- b\n" {
		t.Errorf("a run after a block with a nil child is written as %+v, and the run beside it as %+v; want the refusal %v, and a list", after[0], after[1], pmdoc.ErrSchema)
	}
	refused := writeOne(t, doctext.Go(), doctext.Run{Blocks: []*pmdoc.Node{{Type: "no_such_block"}}, Place: doctext.Whole})
	if !errors.Is(refused.Refused, pmdoc.ErrUnknownElement) || refused.Markdown != "" || refused.Same {
		t.Errorf("an unknown block is written as %+v, want the refusal %v and no text", refused, pmdoc.ErrUnknownElement)
	}
}

func TestAnEndedContextGivesNoAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	readings, err := doctext.Go().Read(ctx, []doctext.Piece{{Markdown: "x\n", Source: doctext.Sent, Place: doctext.Whole}})
	if readings != nil || !errors.Is(err, context.Canceled) || errors.Is(err, doctext.ErrNoAnswer) {
		t.Errorf("Read in an ended context: %v, %v; want no answer and %v", readings, err, context.Canceled)
	}
	for _, err := range []error{doctext.ErrLimit, doctext.ErrUnavailable} {
		if !errors.Is(err, doctext.ErrNoAnswer) {
			t.Errorf("%v is not %v", err, doctext.ErrNoAnswer)
		}
	}
}
