package docupload_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func storedText(t testing.TB, markdown string) *pmdoc.RenderedDocument {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read the stored text: %v", err)
	}
	stored := laidOut(t, tree)
	if stored.Markdown != markdown {
		t.Fatalf("the stored text %q is written %q", markdown, stored.Markdown)
	}
	return stored
}

func laidOut(t testing.TB, tree *pmdoc.Node) *pmdoc.RenderedDocument {
	t.Helper()
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("write the text: %v", err)
	}
	readings, err := doctext.Go().Read(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		t.Fatalf("count the text: %v", err)
	}
	var starts []int
	for _, block := range layout.Blocks() {
		starts = append(starts, block.From)
	}
	document, ok := pmdoc.LayoutOf(pmdoc.ServedSchema(), markdown, tree.Children, starts, offsets, pmdoc.TextCounts(readings[0].Counts))
	if !ok {
		t.Fatalf("%q does not say where its blocks stand", markdown)
	}
	return document
}

func idsOf(blocks []*pmdoc.Node) (ids []string) {
	for _, block := range blocks {
		ids = append(ids, block.ID())
	}
	return ids
}

func made(t testing.TB, codec doctext.Codec, stored *pmdoc.RenderedDocument, reading docupload.Reading) (*pmdoc.RenderedDocument, error) {
	t.Helper()
	document, err := reading.Document(stored, stored.Tree)
	if err != nil {
		return nil, err
	}
	got, err := document.Rendered(t.Context(), codec, stored)
	if err != nil {
		for _, change := range document.Changes {
			t.Logf("change %d to %d, inside %v, block %q for %q", change.From, change.To, change.Inside, idsOf(change.Blocks), idsOf(stored.Tree.Children[change.From:change.To]))
		}
		t.Fatalf("the text of the document: %v", err)
	}
	if want := laidOut(t, got.Tree); want.Markdown == got.Markdown {
		if codec.Writer() != doctext.Go().Writer() {
			for index := range want.Offsets {
				want.Offsets[index].Attributes = nil
			}
			for index := range got.Offsets {
				got.Offsets[index].Attributes = nil
			}
		}
		if !reflect.DeepEqual(got.Offsets, want.Offsets) {
			t.Errorf("the blocks stand at\n%v\nwant\n%v\nin %q", got.Offsets, want.Offsets, got.Markdown)
		}
		if codec.Writer() == doctext.Go().Writer() && got.Layout.Reading() != want.Layout.Reading() {
			t.Errorf("the text is measured as %+v, want %+v: %q", got.Layout.Reading(), want.Layout.Reading(), got.Markdown)
		}
	}
	return got, nil
}

type counted struct {
	doctext.Codec
	pieces []doctext.Piece
}

func (c *counted) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	c.pieces = append(c.pieces, pieces...)
	return c.Codec.Read(ctx, pieces)
}

func (c *counted) bytes() int {
	bytes := 0
	for _, piece := range c.pieces {
		bytes += len(piece.Markdown)
	}
	return bytes
}

func refusalOf(reading docupload.Reading) string {
	if err, _ := reading.Refusal(); err != nil {
		return err.Error()
	}
	return ""
}

func TestAnUploadStoresTheDocumentOfItsWholeText(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			stored := storedText(t, upload.Stored)
			reading, err := docupload.Read(t.Context(), doctext.Go(), stored, upload.Uploaded, nil)
			if err != nil {
				t.Fatal(err)
			}
			if upload.Needs != uploadtest.More && reading.Why == "a changed part does not read as it does in the document" {
				t.Errorf("the whole text was read, since %s; the upload needs %s", reading.Why, upload.Needs)
			}
			document := upload.Document
			want, _, _, err := pmdoc.ParseWritten(upload.Uploaded, stored.Tree)
			if err == nil && pmdoc.UploadTakesOut(want) {
				pmdoc.StripServerOwnedAttrs(want)
				if document != "" {
					document, err = pmdoc.Render(want)
				}
			}
			if err != nil && upload.Refusal == "" {
				t.Fatal(err)
			}
			refusal := refusalOf(reading)
			got := &pmdoc.RenderedDocument{}
			if refusal == "" {
				if got, err = made(t, doctext.Go(), stored, reading); err != nil {
					got, refusal = &pmdoc.RenderedDocument{}, err.Error()
				}
			}
			if refusal != upload.Refusal || got.Markdown != document {
				t.Fatalf("stores %q and refuses with %q, want %q and %q", got.Markdown, refusal, document, upload.Refusal)
			}
			if refusal != "" {
				return
			}
			if !want.Equal(got.Tree) {
				t.Error("the blocks are not those of the whole text")
			}
		})
	}
}

type leftOpen struct{ stored, words, sent string }

// uploadsThatLeaveOpen puts a value that may stay open, such as code without its last fence, in each kind
// of block and before each kind of neighbour.
func uploadsThatLeaveOpen() []leftOpen {
	lines := func(first, rest string) func(string) string {
		return func(value string) string { return first + strings.ReplaceAll(value, "\n", "\n"+rest) }
	}
	var out []leftOpen
	for _, in := range []func(string) string{
		lines("", ""), lines("- ", "  "), lines("1. ", "   "), lines("- a\n  - ", "    "), lines("> ", "> "), lines("[^two]: ", "    "),
		func(value string) string {
			return ":::callout{#c1 kind=\"note\" title=\"T\"}\n" + value + "\n:::"
		},
	} {
		for _, neighbour := range []string{
			"Last.", "* z\n* y", "2) z", "> z", "[^one]: z", "```\ncode\n```", "| a |\n| --- |\n| b |", "***", "## Z",
			":::callout{#c3 kind=\"note\" title=\"T\"}\nz\n:::", "<div>z</div>",
		} {
			stored := "First[^one][^two].\n\n" + in("words") + "\n\n" + neighbour + "\n\nText.\n"
			for _, label := range []string{"[^one]: ", "[^two]: "} {
				if !strings.Contains(stored, label) {
					stored += "\n" + label + "note\n"
				}
			}
			for _, value := range []string{
				"```\none", "~~~\none", "```\none\n\n", "```\none\n```", "```\none\n\n```", "$$\none", "| a |\n| --- |\n| b",
				"<!-- one", "<!-- one -->", "<pre>\none", "<pre>\none\n\n", "<script>\none", "<style>\none", "<textarea>\none",
				"<?one", "<!ONE", "<![CDATA[one", "<div>\none", ":::callout{#c2 kind=\"note\" title=\"T\"}\none",
			} {
				out = append(out, leftOpen{stored, in("words"), in(value)})
			}
		}
	}
	return out
}

func TestAValueThatAnUploadLeavesOpenStoresTheDocumentOfItsWholeText(t *testing.T) {
	t.Parallel()
	inParts := 0
	for _, one := range uploadsThatLeaveOpen() {
		tree, err := pmdoc.Parse(one.stored)
		if err != nil {
			t.Fatal(err)
		}
		stored := laidOut(t, tree)
		text := strings.Replace(stored.Markdown, one.words, one.sent, 1)
		if text == stored.Markdown {
			continue
		}
		reading, err := docupload.Read(t.Context(), doctext.Go(), stored, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		if reading.Whole != nil {
			continue
		}
		inParts++
		want, _, _, err := pmdoc.ParseWritten(text, stored.Tree)
		if err != nil {
			t.Errorf("%q over %q is read in parts, and its whole text is refused: %v", one.sent, one.stored, err)
			continue
		}
		if got, err := made(t, doctext.Go(), stored, reading); err != nil || !want.Equal(got.Tree) {
			t.Errorf("%q over %q stores other blocks than its whole text: %v", one.sent, one.stored, err)
		}
	}
	if inParts < 200 {
		t.Errorf("%d of the uploads are read in parts, want 200 or more", inParts)
	}
}

func TestAnUploadReadsItsWholeTextWhereTheStoredOneIsUnsure(t *testing.T) {
	t.Parallel()
	const before, after = "red Q\n\nblue Q\n\nLast.\n", "red Q\n\nblue Q\n\nLast, changed.\n"
	for _, test := range []struct {
		name   string
		unsure func(stored *pmdoc.RenderedDocument) *pmdoc.RenderedDocument
		whole  bool
	}{
		{name: "nothing", unsure: func(stored *pmdoc.RenderedDocument) *pmdoc.RenderedDocument { return stored }},
		{name: "two blocks have one id", whole: true, unsure: func(stored *pmdoc.RenderedDocument) *pmdoc.RenderedDocument {
			stored.Tree.Children[1].Attrs.BlockID = stored.Tree.Children[0].Attrs.BlockID
			return laidOut(t, stored.Tree)
		}},
		{name: "nobody read the text back", whole: true, unsure: func(stored *pmdoc.RenderedDocument) *pmdoc.RenderedDocument {
			var err error
			if _, _, stored.Layout, err = pmdoc.RenderWithLayout(stored.Tree); err != nil {
				t.Fatal(err)
			}
			return stored
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			stored := test.unsure(storedText(t, before))
			reading, err := docupload.Read(t.Context(), doctext.Go(), stored, after, nil)
			if err != nil {
				t.Fatal(err)
			}
			if whole := reading.Whole != nil; whole != test.whole {
				t.Errorf("read the whole text: %t (%s), want %t", whole, reading.Why, test.whole)
			}
			if got, err := made(t, doctext.Go(), stored, reading); err != nil || got.Markdown != after || len(got.Tree.Children) != 3 {
				t.Errorf("stores %+v (%v), want %q", got, err, after)
			}
		})
	}
}

func TestAnUploadKeepsAnAnsweredQuestionThatCannotBeRead(t *testing.T) {
	t.Parallel()
	const opener = `:::ask{#a1 urgency="med" multiple="false" state=`
	tree := storedText(t, "Intro.\n\n"+opener+"\"open\"}\nShould we ship?\n:::\n\nLast.\n").Tree
	ask := tree.Children[1]
	ask.Attrs.Block["state"] = "answered"
	ask.Attrs.Block["answered_by"] = "alice"
	ask.Children = append(ask.Children, &pmdoc.Node{
		Type:     "code_block",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("c1"), Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}},
		Children: []*pmdoc.Node{{Type: "text", Text: "a line\nand one"}},
	})
	stored := laidOut(t, tree)
	stored.Layout = stored.Layout.WithReading(pmdoc.TextReading{})
	if !strings.Contains(stored.Markdown, "answered_by") {
		t.Fatalf("the stored text %q does not say who answered", stored.Markdown)
	}
	reading, err := docupload.Read(t.Context(), doctext.Go(), stored, strings.Replace(stored.Markdown, "Intro.", "Introduction.", 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := made(t, doctext.Go(), stored, reading)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Introduction.\n\n" + strings.TrimSuffix(opener, " state=") + "}\nShould we ship?\n\n```\na line\nand one\n```\n:::\n\nLast.\n"; got.Markdown != want {
		t.Errorf("stores %q, want %q", got.Markdown, want)
	}
}

func TestAChangeInsideATypedBlockReadsTheBlocksBesideItAlone(t *testing.T) {
	t.Parallel()
	var inside []string
	for index := range 400 {
		inside = append(inside, fmt.Sprintf("Paragraph %d of the callout has a few words in it.", index))
	}
	callout := func(first, last string) string {
		lines := append([]string(nil), inside...)
		lines[7], lines[300] = first, last
		return "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\n" + strings.Join(lines, "\n\n") + "\n:::\n\nAfter.\n"
	}
	stored := storedText(t, callout(inside[7], inside[300]))
	text := callout("Another seventh.", inside[300]+"\n\n- and a list")
	codec := &counted{Codec: doctext.Go()}
	reading, err := docupload.Read(t.Context(), codec, stored, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := codec.bytes(); len(codec.pieces) != 4 || got > 1200 {
		t.Errorf("read %d pieces with %d bytes for two changed places, each before and after (the whole text: %q)", len(codec.pieces), got, reading.Why)
	}
	if got, err := made(t, codec, stored, reading); err != nil || got.Markdown != text {
		t.Errorf("the text put together is not the uploaded text (%v)", err)
	}
}

func TestAnItemMoreOrLessOfAListIsReadWithTheItemsBesideItAlone(t *testing.T) {
	t.Parallel()
	list := func(sign, gap string, count int) string {
		items := make([]string, count)
		for index := range items {
			items[index] = fmt.Sprintf("%sItem %d says *some* words about the quokka.", sign, index+1)
			if sign == "1. " {
				items[index] = fmt.Sprintf("%d. Item %d says *some* words about the quokka.", index+1, index+1)
			}
		}
		return strings.Join(items, gap)
	}
	for _, test := range []struct {
		name, sign, gap, old, new string
		whole                     bool
	}{
		{name: "one between", sign: "- ", gap: "\n", old: "- Item 20 ", new: "- A new _item_.\n  - And one in it.\n- Item 20 "},
		{name: "the first", sign: "- ", gap: "\n", old: "- Item 1 ", new: "- New.\n- Item 1 "},
		{name: "one goes", sign: "- ", gap: "\n", old: "- Item 20 says *some* words about the quokka.\n", new: ""},
		{name: "one between tasks", sign: "- [ ] ", gap: "\n", old: "- [ ] Item 20 ", new: "- [x] New.\n- [ ] Item 20 "},
		{name: "one with two paragraphs", sign: "- ", gap: "\n\n", old: "- Item 20 ", new: "- New.\n\n  More.\n\n- Item 20 "},
		{name: "a typed block in one", sign: "- ", gap: "\n", old: "- Item 20 ", new: "- New:\n  :::callout{#c1 kind=\"note\" title=\"\"}\n  In it.\n  :::\n- Item 20 "},
		{name: "the last number", sign: "1. ", gap: "\n", old: "40. Item 40 says *some* words about the quokka.", new: "40. Item 40 says *some* words about the quokka.\n41. New."},
		{name: "the last number, written otherwise", sign: "1. ", gap: "\n", old: "40. Item 40 says *some* words about the quokka.", new: "40. Item 40 says *some* words about the quokka.\n1. New."},
		{name: "a number between", sign: "1. ", gap: "\n", old: "20. Item 20 ", new: "20. New.\n20. Item 20 ", whole: true},
		{name: "one with two paragraphs in a list without empty lines", sign: "- ", gap: "\n", old: "- Item 20 ", new: "- New.\n\n  More.\n- Item 20 ", whole: true},
		{name: "an item that says something else", sign: "- ", gap: "\n", old: "Item 20 ", new: "The item ", whole: true},
	} {
		for _, in := range []string{"First.\n\n%s\n\nLast.\n", "First.\n\n:::callout{#c2 kind=\"note\" title=\"\"}\n%s\n:::\n\nLast.\n", "First.\n\n%s\n"} {
			if strings.Contains(test.new, ":::") && strings.Contains(in, ":::") {
				continue
			}
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()
				text := fmt.Sprintf(in, list(test.sign, test.gap, 40))
				codec, stored := &counted{Codec: doctext.Go()}, storedText(t, text)
				next := strings.Replace(text, test.old, test.new, 1)
				if next == text {
					t.Fatal("the upload changes nothing")
				}
				reading, err := docupload.Read(t.Context(), codec, stored, next, nil)
				if err != nil {
					t.Fatal(err)
				}
				if whole := codec.bytes() > 500; whole != test.whole {
					t.Errorf("it reads %d bytes (%s), the whole list: want that %t", codec.bytes(), reading.Why, test.whole)
				}
				got, err := made(t, doctext.Go(), stored, reading)
				if err != nil {
					t.Fatal(err)
				}
				tree, err := pmdoc.Parse(next)
				if err != nil {
					t.Fatal(err)
				}
				if want := laidOut(t, tree).Markdown; got.Markdown != want {
					t.Errorf("it stores\n%s\nwant\n%s", got.Markdown, want)
				}
			})
		}
	}
}

func TestReachOfAnUploadIsWhatItsReaderReads(t *testing.T) {
	t.Parallel()
	const text = "First.\n\n- a\n- b\n- c\n- d\n\nMiddle.\n\nLast.\n"
	for _, test := range []struct{ name, stored, next, want string }{
		{"no change", text, text, "the parts that differ"},
		{"two parts", text, strings.NewReplacer("First", "The first", "Last", "The last").Replace(text), "the parts that differ"},
		{"an item that comes alone", text, strings.Replace(text, "- c\n", "- new\n- c\n", 1), "the parts that differ"},
		{"a list that an item makes loose", text, strings.Replace(text, "- c\n", "- new\n\n- c\n", 1), "a list with more or fewer items"},
		{"an item that says something else", text, strings.Replace(text, "- c\n", "- new\n", 1), "the parts that differ"},
		{"a rule at the top", text, "---\n\n" + text, "a text that opens with a horizontal rule"},
		{"another text", text, "Nothing of it.\n", "every block changed"},
		{"a new document", "", text, "no stored text"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			codec, stored := &counted{Codec: doctext.Go()}, &pmdoc.RenderedDocument{Tree: &pmdoc.Node{Type: "doc"}, Schema: pmdoc.ServedSchema()}
			if test.stored != "" {
				stored = storedText(t, test.stored)
			}
			reading, err := docupload.Read(t.Context(), codec, stored, test.next, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := docupload.Reach{Bytes: codec.bytes(), Why: test.want}
			if got := docupload.ReachOf(stored, test.next); got != want || reading.Reach != want {
				t.Errorf("ReachOf = %+v, and it reads %+v, want %+v", got, reading.Reach, want)
			}
		})
	}
}

func TestReachCountsTheWordsThatTheEditorsCodeReadsAlone(t *testing.T) {
	t.Parallel()
	items := make([]string, 40)
	for index := range items {
		items[index] = fmt.Sprintf("- Item %d says some words.", index+1)
	}
	stored := storedText(t, strings.Join(items, "\n")+"\n")
	next := strings.Replace(stored.Markdown, "Item 20 says", "Item 20 said", 1)
	want := docupload.Reach{Bytes: len("Item 20 says some words.Item 20 said some words."), Why: "the parts that differ"}
	if got := docupload.ReachOf(stored, next); got != want {
		t.Errorf("ReachOf = %+v, want %+v", got, want)
	}
}

func TestAPartThatNamesAFootnoteHasTheFootnotesOfTheDocument(t *testing.T) {
	t.Parallel()
	stored := storedText(t, "Before.\n\na_b see[^note] end\n\nBetween.\n\n[^note]: The note.\n\n[^other]: The other one.\n")
	for upload, want := range map[string][]string{"a_b see[^note] the end": {"note", "other"}, "a_b see the end": nil} {
		codec := &counted{Codec: doctext.Go()}
		reading, err := docupload.Read(t.Context(), codec, stored, strings.Replace(stored.Markdown, "a_b see[^note] end", upload, 1), nil)
		if err != nil {
			t.Fatal(err)
		}
		if reading.Whole != nil || len(codec.pieces) != 2 || !codec.pieces[0].WriteBack || !slices.Equal(codec.pieces[0].Footnotes, want) {
			t.Errorf("%q is read with %+v (the whole text: %q), want the footnotes %q", upload, codec.pieces, reading.Why, want)
		}
	}
}

func withBackslashes(t *testing.T, document *pmdoc.RenderedDocument, signs string) *pmdoc.RenderedDocument {
	t.Helper()
	moved := func(at int) int {
		before := document.Markdown[:at]
		for _, sign := range signs {
			at += strings.Count(before, string(sign))
		}
		return at
	}
	var text strings.Builder
	for _, char := range document.Markdown {
		if strings.ContainsRune(signs, char) {
			text.WriteByte('\\')
		}
		text.WriteRune(char)
	}
	var starts []int
	for _, block := range document.Layout.Blocks() {
		starts = append(starts, moved(block.From))
	}
	offsets := slices.Clone(document.Offsets)
	for index := range offsets {
		offsets[index].From, offsets[index].To = moved(offsets[index].From), moved(offsets[index].To)
	}
	readings, err := doctext.Go().Read(t.Context(), []doctext.Piece{{Markdown: text.String(), Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	spelled, ok := pmdoc.LayoutOf(document.Schema, text.String(), document.Tree.Children, starts, offsets, pmdoc.TextCounts(readings[0].Counts))
	if !ok {
		t.Fatalf("no layout of %q", text.String())
	}
	return spelled
}

func TestAnUploadWithOtherBackslashesKeepsTheStoredText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The word foo_bar and a box [x] stand in it. ", 400) + "End."
	for _, test := range []struct{ name, text, old, new string }{
		{"a short paragraph", "Before.\n\nThe word foo_bar and a box [x] stand in it.\n\nAfter.\n", "After", "Later"},
		{"a long paragraph", "Before.\n\n" + long + "\n\nAfter.\n", "After", "Later"},
		{"a list", "Before.\n\n- one foo_bar\n- two [x]\n\nAfter.\n", "After", "Later"},
		{"a child of a typed block", ":::callout{#c1 kind=\"note\" title=\"\"}\nA foo_bar stands here.\n\n" + long + "\n\nLast.\n:::\n\nAfter.\n", "Last", "Final"},
		{"a row", "| a | b |\n| --- | --- |\n| a foo_bar | a box [x] |\n| last | one |\n\n" + long + "\n", "last", "final"},
	} {
		for _, text := range []string{test.text, strings.Replace(test.text, test.old, test.new, 1)} {
			t.Run(fmt.Sprintf("%s, with a change beside it: %t", test.name, text != test.text), func(t *testing.T) {
				t.Parallel()
				bare := storedText(t, test.text)
				escaped := withBackslashes(t, bare, "_[]")
				stored, err := pmdoc.Parse(escaped.Markdown)
				if err != nil || !stored.Equal(bare.Tree) {
					t.Fatalf("the two texts read otherwise (%v)", err)
				}
				for _, way := range []struct {
					name          string
					stored        *pmdoc.RenderedDocument
					upload, wants string
				}{
					{"without backslashes", escaped, text, strings.Replace(escaped.Markdown, test.old, test.new, strings.Count(text, test.new))},
					{"with backslashes", bare, strings.Replace(escaped.Markdown, test.old, test.new, strings.Count(text, test.new)), text},
				} {
					reading, err := docupload.Read(t.Context(), doctext.Go(), way.stored, way.upload, nil)
					if err != nil {
						t.Fatal(err)
					}
					got, err := made(t, doctext.Go(), way.stored, reading)
					if err != nil || got.Markdown != way.wants {
						t.Errorf("an upload %s stores (%v, whole text: %q)\n%.1500s\nwant\n%.1500s", way.name, err, reading.Why, got.Markdown, way.wants)
					}
				}
			})
		}
	}
}

func wholeBlocksOf(document *pmdoc.RenderedDocument) func(block int) []pmdoc.Bytes {
	blocks := document.Layout.Blocks()
	return func(block int) []pmdoc.Bytes { return []pmdoc.Bytes{{To: blocks[block].To - blocks[block].From}} }
}

type wordsEditor struct {
	doctext.Codec
	t        *testing.T
	declines bool
}

func (e wordsEditor) Editor() (doctext.Editor, bool) { return e, true }

// Edit answers each stretch as it was sent.
func (e wordsEditor) Edit(ctx context.Context, encoded []byte) ([]byte, error) {
	type stretch struct {
		Markdown string `json:"markdown"`
		Sent     string `json:"sent"`
	}
	type written struct {
		Line     json.RawMessage `json:"line"`
		Markdown string          `json:"markdown"`
		Counts   struct {
			Before doctext.Counts `json:"before"`
			After  doctext.Counts `json:"after"`
		} `json:"counts"`
	}
	var request struct {
		Op         string      `json:"op"`
		Paragraphs [][]stretch `json:"paragraphs"`
	}
	if err := json.Unmarshal(encoded, &request); err != nil {
		return nil, err
	}
	if request.Op != "upload stretches" {
		e.t.Errorf("the request is %s", encoded)
	}
	paragraphs := make([][]written, len(request.Paragraphs))
	for index, stretches := range request.Paragraphs {
		if e.declines {
			continue
		}
		for _, one := range stretches {
			if len(one.Markdown) > 200 || len(one.Sent) > 200 {
				e.t.Errorf("the request hands over %+v", one)
			}
			read, err := e.Codec.Read(ctx, []doctext.Piece{
				{Markdown: "x" + one.Markdown + "x x", Source: doctext.Stored, Place: doctext.Inside},
				{Markdown: "x" + one.Sent + "x x", Source: doctext.Stored, Place: doctext.Inside},
				{Markdown: one.Sent, Source: doctext.Sent, Place: doctext.Inside, WriteBack: true},
			})
			if err != nil {
				return nil, err
			}
			words := read[2].Blocks[0].Children
			lead, tail := one.Sent[:len(one.Sent)-len(strings.TrimLeft(one.Sent, " "))], one.Sent[len(strings.TrimRight(one.Sent, " ")):]
			words[0].Text = lead + words[0].Text
			words[len(words)-1].Text += tail
			answer := written{Markdown: lead + strings.TrimSuffix(read[2].Written.Markdown, "\n") + tail}
			if answer.Line, err = (pmdoc.ValidDocument{}).BlockJSON(read[2].Blocks[0]); err != nil {
				return nil, err
			}
			answer.Counts.Before, answer.Counts.After = read[0].Counts, read[1].Counts
			paragraphs[index] = append(paragraphs[index], answer)
		}
	}
	return json.Marshal(map[string]any{"paragraphs": paragraphs})
}

func TestChangedWordsInALargeBlockAreReadWithTheWordsAroundThem(t *testing.T) {
	t.Parallel()
	var sentences []string
	for index := range 200 + blockcut.Large/40 {
		sentences = append(sentences, fmt.Sprintf("Sentence %d has a caf\u00e9 and a \U0001f600 in it.", index))
	}
	paragraph := strings.Join(sentences, " ")
	sentences[20], sentences[150] = "Sentence 20 is **another** one.", "Sentence 150 is a \U0001f600 alone."
	changed := strings.Join(sentences, " ")
	for _, test := range []struct {
		name, before, after string
		foreign, declines   bool
		pieces, changes     int
	}{
		{name: "a block of the document", before: "Before.\n\n", after: "\n\nAfter.\n", changes: 2},
		{name: "a block of a typed block", before: "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\n", after: "\n\nLast.\n:::\n", changes: 2},
		{name: "a block that something else wrote", before: "Before.\n\n", after: "\n\nAfter.\n", foreign: true, pieces: 2, changes: 1},
		{name: "words that the editor's code cannot cut out", before: "Before.\n\n", after: "\n\nAfter.\n", declines: true, pieces: 2, changes: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stored, text := storedText(t, test.before+paragraph+test.after), test.before+changed+test.after
			if !test.foreign {
				stored.Layout = stored.Layout.WithEditorBytes(wholeBlocksOf(stored))
			}
			codec := &counted{Codec: wordsEditor{Codec: doctext.Go(), t: t, declines: test.declines}}
			reading, err := docupload.Read(t.Context(), codec, stored, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(codec.pieces) != test.pieces || len(reading.Changes) != test.changes {
				t.Errorf("read %d pieces for %d changes, want %d for %d (the whole text: %q)", len(codec.pieces), len(reading.Changes), test.pieces, test.changes, reading.Why)
			}
			got, err := made(t, codec, stored, reading)
			if err != nil || got.Markdown != text {
				t.Fatalf("stores %+v (%v), want %q", got, err, text)
			}
			if want, err := pmdoc.Parse(text); err != nil || !want.Equal(got.Tree) {
				t.Errorf("the blocks are not those of the whole text (%v)", err)
			}
			if block := got.Layout.Blocks()[1]; len(block.ByEditor) != 1 || block.ByEditor[0].To-block.ByEditor[0].From < len(changed) {
				t.Errorf("the editor's code is known to have written %v of a block of %d bytes", block.ByEditor, block.To-block.From)
			}
			if !test.foreign {
				return
			}
			codec.pieces = nil
			again, err := docupload.Read(t.Context(), codec, got, strings.Replace(text, "Sentence 40 has", "Sentence 40 had", 1), nil)
			if err != nil || len(codec.pieces) > 0 || len(again.Changes) != 1 || again.Changes[0].Inside == nil {
				t.Errorf("the next change read %d pieces and made %+v (%v), want the words around it alone", len(codec.pieces), again.Changes, err)
			}
		})
	}
}

func TestAPartThatAnEarlierUploadHadIsNotReadAgain(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The word foo_bar and a box [x] stand in it. ", 400) + "End."
	text := "Before.\n\n" + long + "\n\nMiddle.\n\nAfter[^note].\n\n[^note]: The note.\n"
	stored := withBackslashes(t, storedText(t, text), "_")
	var kept [][]byte
	recalled := 0
	upload := func(old, next, wants string) (read int) {
		t.Helper()
		codec := &counted{Codec: doctext.Go()}
		reading, err := docupload.Read(t.Context(), codec, stored, strings.Replace(text, old, next, 1), func() ([][]byte, error) {
			recalled++
			return kept, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, piece := range codec.pieces {
			read += len(piece.Markdown)
		}
		kept = append(kept, reading.Alike...)
		got, err := made(t, doctext.Go(), stored, reading)
		if want := strings.Replace(wants, old, next, 1); err != nil || got.Markdown != want {
			t.Errorf("the upload stores (%v, whole text: %q)\n%.300s\nwant\n%.300s", err, reading.Why, got.Markdown, want)
		}
		return read
	}
	if read := upload("After", "Later", stored.Markdown); read < len(long) || len(kept) != 1 {
		t.Errorf("the first upload reads %d bytes and keeps %d sums, want the long paragraph and one sum", read, len(kept))
	}
	if read := upload("After", "Last", stored.Markdown); read >= len(long) || len(kept) != 1 {
		t.Errorf("the next upload reads %d bytes and keeps %d sums, want the change alone and the same sum", read, len(kept))
	}
	if read := upload("foo_bar", "foobar", text); read < len(long) {
		t.Errorf("an upload that changes the long paragraph reads %d bytes, want all of it", read)
	}
	if recalled != 3 {
		t.Errorf("the sums are read %d times for three uploads with a long part", recalled)
	}
	text, stored = "Before.\n\nAfter.\n", storedText(t, "Before.\n\nAfter.\n")
	if upload("After", "Later", text); recalled != 3 {
		t.Error("the sums are read for an upload of a few words")
	}
}

func TestTheUploadAfterTheCreationOfADocumentReadsItsChangeAlone(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The _quokka_ sleeps. ", 300) + "End."
	sent := "Before.\n\n" + long + "\n\n* one\n* two\n\nMiddle[^n].\n\n" + long + "\n\nLast.\n\n[^n]: A note.\n"
	nothing := &pmdoc.RenderedDocument{Tree: &pmdoc.Node{Type: "doc"}, Schema: pmdoc.ServedSchema()}
	creation, err := docupload.Read(t.Context(), doctext.Go(), nothing, sent, nil)
	if err != nil {
		t.Fatal(err)
	}
	created, err := made(t, doctext.Go(), nothing, creation)
	if err != nil {
		t.Fatal(err)
	}
	if created.Markdown == sent {
		t.Fatal("the document has the spelling of the upload")
	}
	for _, test := range []struct{ name, was string }{
		{"with nothing between them", created.Markdown},
		{"with an edit between them", strings.Replace(created.Markdown, "Middle", "The middle", 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			codec := &counted{Codec: doctext.Go()}
			stored := storedText(t, test.was)
			reading, err := docupload.Read(t.Context(), codec, stored, strings.Replace(sent, "Last.", "Last words.", 1), func() ([][]byte, error) { return creation.Alike, nil })
			if err != nil {
				t.Fatal(err)
			}
			got, err := made(t, doctext.Go(), stored, reading)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(created.Markdown, "Last.", "Last words.", 1); got.Markdown != want {
				t.Errorf("it stores (whole text: %q)\n%.300s\nwant\n%.300s", reading.Why, got.Markdown, want)
			}
			if read := codec.bytes(); read > 300 {
				t.Errorf("it reads %d bytes, want the change alone", read)
			}
		})
	}
}

func TestAChangeInADocumentWithFrontMatterReadsNothingElse(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The *quokka* sleeps. ", 300) + "End."
	front := "---\ntitle: x\n---\n\n"
	text := front + "First.\n\nSecond.\n\n" + long + "\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nIn it.\n\n" + long + "\n:::\n\nLast.\n"
	for _, test := range []struct {
		name, old, new string
		whole          bool
	}{
		{name: "a value", old: "title: x", new: "title: y"},
		{name: "a line more in it", old: "title: x", new: "title: x\n\nmore: 1"},
		{name: "the block behind it", old: "First", new: "The first"},
		{name: "a block between", old: "First", new: "Before.\n\nFirst"},
		{name: "no block behind it", old: "First.\n\n"},
		{name: "a block in a typed block", old: "In it", new: "In the block"},
		{name: "the last block", old: "Last", new: "The last"},
		{name: "a dividing line", old: "Last", new: "---\n\nLast"},
		{name: "its value and the last block", old: text, new: strings.NewReplacer("title: x", "title: y", "Last", "The last").Replace(text)},
		{name: "it goes", old: front, whole: true},
		{name: "its last line goes", old: "x\n---", new: "x", whole: true},
		{name: "a paragraph before it", old: front, new: "Words.\n\n" + front, whole: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			codec, stored := &counted{Codec: doctext.Go()}, storedText(t, text)
			next := strings.Replace(text, test.old, test.new, 1)
			reading, err := docupload.Read(t.Context(), codec, stored, next, nil)
			if err != nil {
				t.Fatal(err)
			}
			if whole := reading.Whole != nil; whole != test.whole || !whole && codec.bytes() > 300 {
				t.Errorf("it reads %d bytes, the whole text: %t (%s), want that %t", codec.bytes(), whole, reading.Why, test.whole)
			}
			got, err := made(t, doctext.Go(), stored, reading)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := pmdoc.Parse(next)
			if err != nil {
				t.Fatal(err)
			}
			if want := laidOut(t, tree).Markdown; got.Markdown != want {
				t.Errorf("it stores\n%.200s\nwant\n%.200s", got.Markdown, want)
			}
		})
	}
}

func TestWhatAnEarlierUploadHadIsReadWhereItNowSaysSomethingElse(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The *quokka* sleeps. ", 300) + "End."
	sent := strings.Replace(long, "*quokka*", "_quokka_", 1)
	for _, test := range []struct {
		name, stored, first, next string
		sums                      int
	}{
		{"a list in a fence", "Before.\n\n- one\n- two\n\nAfter.\n", "Before.\n\n* one\n* two\n\nAfter.\n", "Before.\n\n```\n* one\n* two\n```\n\nAfter.\n", 2},
		{"a list in a fence with empty lines", "Before.\n\n- one\n- two\n\nAfter.\n", "Before.\n\n* one\n* two\n\nAfter.\n", "Before.\n\n```\nx\n\n* one\n* two\n\n```\n\nAfter.\n", 2},
		{"a list after an item with its sign", "Before.\n\n- one\n- two\n\nAfter.\n", "Before.\n\n* one\n* two\n\nAfter.\n", "Before.\n\n* zero\n\n* one\n* two\n\nAfter.\n", 2},
		{"a list after an item with the stored sign", "Before.\n\n- one\n- two\n\nAfter.\n", "Before.\n\n* one\n* two\n\nAfter.\n", "Before.\n\n- zero\n\n* one\n* two\n\nAfter.\n", 2},
		{"a list before an indented line", "Before.\n\n- one\n- two\n\nAfter.\n", "Before.\n\n* one\n* two\n\nAfter.\n", "Before.\n\n* one\n* two\n\n  More.\n\nAfter.\n", 2},
		{"two lists that the upload makes one", "- one\n\n* two\n\nAfter.\n", "+ one\n\n* two\n\nAfter.\n", "+ one\n\n+ two\n\nAfter.\n", 2},
		{"words that a new link definition makes a link", "Before.\n\nSee **the** [place].\n\nAfter.\n", "Before.\n\nSee __the__ [place].\n\nAfter.\n", "Before.\n\nSee __the__ [place].\n\nAfter.\n\n[place]: https://example.com\n", 2},
		{"a definition whose label the upload spells otherwise", "See[^p\\|q].\n\n[^p\\|q]: Ten.\n\nAfter.\n", "See[^p\\|q].\n\n[^p|q]: Ten.\n\nAfter.\n", "See[^p\\|q].\n\n[^p|q]: Ten.\n\nLater.\n", 2},
		{"words that a new footnote makes its call", "Before.\n\nSee **the** place.\n\nAfter.\n", "Before.\n\nSee __the__ place.\n\nAfter.\n", "Before.\n\nSee __the__ place.\n\nAfter[^n].\n\n[^n]: A note.\n", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.Parse(long + "\n\n" + test.stored)
			if err != nil {
				t.Fatal(err)
			}
			stored := laidOut(t, tree)
			read := func(text string, sums [][]byte) docupload.Reading {
				reading, err := docupload.Read(t.Context(), doctext.Go(), stored, sent+"\n\n"+text, func() ([][]byte, error) { return sums, nil })
				if err != nil {
					t.Fatal(err)
				}
				return reading
			}
			sums := read(test.first, nil).Alike
			if len(sums) != test.sums {
				t.Fatalf("the first upload keeps %d sums, want %d with that of the long paragraph", len(sums), test.sums)
			}
			want, err := made(t, doctext.Go(), stored, read(test.next, nil))
			if err != nil {
				t.Fatal(err)
			}
			got, err := made(t, doctext.Go(), stored, read(test.next, sums))
			if err != nil {
				t.Fatal(err)
			}
			if got.Markdown != want.Markdown {
				t.Errorf("with the sums it stores\n%s\nand without them\n%s", got.Markdown[len(long):], want.Markdown[len(long):])
			}
		})
	}
}

func TestTwoBlocksOfWhichEachWasSentAsTheOtherIsStoredAreRecalledOnce(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The *quokka* sleeps. ", 300) + "End."
	sent := strings.ReplaceAll(long, "*", "_")
	stored := storedText(t, "First.\n\n- a\n- b\n\n* a\n* b\n\n"+long+"\n")
	first, err := docupload.Read(t.Context(), doctext.Go(), stored, "First.\n\n* a\n* b\n\n- a\n- b\n\n"+sent+"\n", func() ([][]byte, error) { return nil, nil })
	if err != nil || len(first.Alike) != 3 {
		t.Fatalf("the first upload keeps %d sums (%v), want one of each block", len(first.Alike), err)
	}
	next, err := docupload.Read(t.Context(), doctext.Go(), stored, "First.\n\n* a\n* b\n\n- a\n- b\n\n"+sent+"\n\nMore.\n", func() ([][]byte, error) { return first.Alike, nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := made(t, doctext.Go(), stored, next)
	if want := stored.Markdown + "\nMore.\n"; err != nil || got.Markdown != want {
		t.Errorf("the next one stores (%v)\n%s\nwant\n%s", err, got.Markdown, want)
	}
}

func TestAnUploadThatSpellsEveryBlockOtherwiseComesToReadItsChangeAlone(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The *quokka* sleeps. ", 300) + "End."
	stored := storedText(t, long+"\n\n:::callout{#c1 kind=\"note\" title=\"\"}\n"+long+"\n\nA **word**.\n:::\n\nThe *last*.\n")
	first := strings.NewReplacer("**", "__", "*", "_").Replace(stored.Markdown)
	var sums [][]byte
	for index, test := range []struct {
		old, new string
		most     int
	}{{"", "", 8 * len(long)}, {"A __word__", "Another __word__", 4 * len(long)}, {"A __word__", "Yet another __word__", 1000}} {
		codec := &counted{Codec: doctext.Go()}
		reading, err := docupload.Read(t.Context(), codec, stored, strings.Replace(first, test.old, test.new, 1), func() ([][]byte, error) { return sums, nil })
		if err != nil {
			t.Fatal(err)
		}
		sums = append(sums, reading.Alike...)
		got, err := made(t, doctext.Go(), stored, reading)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Replace(stored.Markdown, strings.ReplaceAll(test.old, "__", "**"), strings.ReplaceAll(test.new, "__", "**"), 1); got.Markdown != want || codec.bytes() > test.most {
			t.Errorf("upload %d reads %d bytes (whole text: %q), want at most %d, and stores the text it should: %t", index, codec.bytes(), reading.Why, test.most, got.Markdown == want)
		}
	}
}

func TestBlocksThatReadAsTheStoredOnesAreNotReadAgainBesideAChange(t *testing.T) {
	t.Parallel()
	list := strings.Repeat("- An item of the list has a few words in it.\n", 200)
	stored := storedText(t, list+"\nOne.\n\n"+strings.ReplaceAll(list, "- An", "- One")+"\nTwo.\n")
	first := strings.ReplaceAll(strings.ReplaceAll(stored.Markdown, "- An", "*   An"), "- One", "+ One")
	reading, err := docupload.Read(t.Context(), doctext.Go(), stored, first, func() ([][]byte, error) { return nil, nil })
	if err != nil || len(reading.Alike) != 2 || len(reading.Changes) != 0 {
		t.Fatalf("the first upload keeps %d sums and changes %d blocks (%v, whole text: %q), want two and none", len(reading.Alike), len(reading.Changes), err, reading.Why)
	}
	codec := &counted{Codec: doctext.Go()}
	again, err := docupload.Read(t.Context(), codec, stored, strings.Replace(first, "One.", "Other words.", 1), func() ([][]byte, error) { return reading.Alike, nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := made(t, doctext.Go(), stored, again)
	if err != nil {
		t.Fatal(err)
	}
	if got.Markdown != strings.Replace(stored.Markdown, "One.", "Other words.", 1) || codec.bytes() > 200 {
		t.Errorf("the next upload reads %d bytes (whole text: %q), want its change alone\n%.200s", codec.bytes(), again.Why, got.Markdown)
	}
}
