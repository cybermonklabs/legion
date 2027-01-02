package doctext_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	if tasks, err := pmdoc.CountTasksMarkdown(markdown); err == nil && !strings.Contains(markdown, "\r") {
		if got := pmdoc.CountTasks(documentOf(read.Blocks)); got != tasks {
			t.Errorf("%s: stored: the blocks hold the tasks %+v, want %+v", name, got, tasks)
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
			if writing.Refused != nil || !writing.Same || writing.Markdown != want || !reflect.DeepEqual(writing.Offsets, offsets) {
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
		if again := readOne(t, codec, doctext.Piece{Markdown: written.Markdown, Source: doctext.Stored, Place: doctext.Whole}); counts.Elements != again.Counts.Elements {
			t.Errorf("%s: the blocks alone count %d elements, want the document's %d", name, counts.Elements, again.Counts.Elements)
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
	for index, piece := range pieces {
		if _, err := doctext.Go().Places(t.Context(), []doctext.Piece{piece}); errors.Is(err, doctext.ErrRequest) != (index > 0) {
			t.Errorf("the places of piece %+v: %v", piece, err)
		}
	}
	runs := []doctext.Run{
		{Blocks: paragraph, Place: doctext.Inside, Before: paragraph},
		{Blocks: paragraph},
		{Blocks: paragraph, Place: doctext.Whole, Before: paragraph},
		{Blocks: paragraph, Place: doctext.Opening, Parent: "callout"},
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
		{name: "a whole document is never open", piece: doctext.Piece{Markdown: "```\nb\n", Place: doctext.Whole}, types: "code_block"},
		{name: "a link definition", piece: doctext.Piece{Markdown: "See [a].\n\n[a]: https://example.com\n", Place: doctext.Inside}, types: "paragraph", links: true},
		{name: "options of a question", piece: doctext.Piece{Markdown: "Text.\n", Place: doctext.Inside, Parent: "callout"}, types: "paragraph"},
	} {
		row.piece.Source = doctext.Sent
		read := readOne(t, doctext.Go(), row.piece)
		types := typesOf(read.Blocks)
		if !errors.Is(read.Refused, row.refuse) || types != row.types || read.Open != row.open || read.Links != row.links {
			t.Errorf("%s: %q, open %t, links %t, refused %v; want %q, %t, %t, %v", row.name, types, read.Open, read.Links, read.Refused, row.types, row.open, row.links, row.refuse)
		}
	}
	const reference = "Text[^a] and [^b].\n"
	for _, source := range []doctext.Source{doctext.Sent, doctext.Stored} {
		read := readOne(t, doctext.Go(), doctext.Piece{Markdown: reference, Source: source, Place: doctext.Inside, Footnotes: []string{"a"}})
		if read.Refused != nil || len(read.Blocks) != 1 || len(read.Blocks[0].Children) != 3 || read.Blocks[0].Children[1].Type != "footnote_reference" {
			t.Errorf("source %d: %q with the footnote a outside reads as %+v, refused %v", source, reference, read.Blocks, read.Refused)
		}
	}
}

func TestAStartIsAByteOfTheGivenMarkdown(t *testing.T) {
	t.Parallel()
	const mark = "\ufeff"
	for _, markdown := range []string{
		"first\n\nsecond\n\n- third\n",
		"first\r\n\r\nsecond\r\n\r\n- third\r\n",
		mark + "first\r\n\r\nsecond\n\n- third\n",
		"first\x00\r\n\r\nsecond\x00\n\n- third\n",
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
