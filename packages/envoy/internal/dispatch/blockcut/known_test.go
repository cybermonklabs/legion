package blockcut_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func longText(words string) string {
	return strings.Repeat(words+" ", blockcut.Large/len(words)) + "End."
}

func documentOf(t *testing.T, blocks ...string) *pmdoc.RenderedDocument {
	t.Helper()
	markdown := strings.Join(blocks, "\n\n") + "\n"
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	written, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil || written != markdown {
		t.Fatalf("the text is written otherwise (%v)", err)
	}
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: written, Offsets: offsets, Layout: layout, Schema: pmdoc.ServedSchema()}
}

func answering(sums ...[]byte) func() ([][]byte, error) {
	return func() ([][]byte, error) { return sums, nil }
}

func TestALongTextIsKnownByItsSum(t *testing.T) {
	t.Parallel()
	first, second := longText("A word."), longText("Another one.")
	lines := strings.Repeat("A line of words\\\n", blockcut.Large/16) + "End."
	stored := documentOf(t, "Small.", first, "- a small item\n- "+second, lines)
	if _, byEditor := blockcut.Sums(stored.Markdown, stored.Layout); len(byEditor) != 0 {
		t.Errorf("%d parts of a text from elsewhere are known, want none", len(byEditor))
	}
	known, err := blockcut.WithKnown(stored, answering(blockcut.Sum("- "+second), blockcut.Sum("Small."), blockcut.Sum(lines)))
	if err != nil {
		t.Fatal(err)
	}
	item := len("- a small item\n")
	byEditor := func(document *pmdoc.RenderedDocument) string {
		var out [][]pmdoc.Bytes
		for _, block := range document.Layout.Blocks() {
			out = append(out, block.ByEditor)
		}
		return fmt.Sprint(out)
	}
	if got, want := byEditor(known), fmt.Sprint([][]pmdoc.Bytes{nil, nil, {{From: item, To: item + len("- "+second)}}, {{To: len(lines)}}}); got != want {
		t.Errorf("the editor's code wrote %s, want %s", got, want)
	}
	if got, want := byEditor(stored), fmt.Sprint(make([][]pmdoc.Bytes, 4)); got != want {
		t.Errorf("the document that was given has changed to %s", got)
	}
	long, wrote := blockcut.Sums(known.Markdown, known.Layout)
	if got, want := fmt.Sprintf("%x %x", long, wrote), fmt.Sprintf("%x %x",
		[][]byte{blockcut.Sum(first), blockcut.Sum("- " + second), blockcut.Sum(lines)}, [][]byte{blockcut.Sum("- " + second), blockcut.Sum(lines)}); got != want {
		t.Errorf("the sums are %s, want %s", got, want)
	}
	if string(blockcut.Sum(first)) == string(blockcut.Sum(first+" ")) {
		t.Error("two texts have one sum")
	}
}

func TestTheSumsAreReadForALongTextThatIsNotKnown(t *testing.T) {
	t.Parallel()
	fails := errors.New("read")
	failing := func() ([][]byte, error) { return nil, fails }
	long := documentOf(t, "Small.", longText("A word."))
	if _, err := blockcut.WithKnown(long, failing); !errors.Is(err, fails) {
		t.Errorf("a long text that is not known asks for no sums (%v)", err)
	}
	known := *long
	known.Layout = long.Layout.WithEditorBytes(func(block int) []pmdoc.Bytes { return []pmdoc.Bytes{{To: 2 * blockcut.Large}} })
	for name, document := range map[string]*pmdoc.RenderedDocument{"small blocks": documentOf(t, "Small.", "- a\n- b"), "a known text": &known, "no layout": {}} {
		if _, err := blockcut.WithKnown(document, failing); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAParagraphHasEveryBackslashWhereTheEditorsCodeWroteItLong(t *testing.T) {
	t.Parallel()
	text := "| small | " + longText("A word.") + ` a \| b |`
	paragraph := textparts.Range{Start: strings.Index(text, "A word."), End: len(text) - 2}
	size := paragraph.End - paragraph.Start - 1
	row, cell, half := pmdoc.Bytes{To: len(text)}, pmdoc.Bytes{From: paragraph.Start, To: paragraph.End}, pmdoc.Bytes{To: len(text) / 2}
	for _, test := range []struct {
		name      string
		byEditor  []pmdoc.Bytes
		paragraph textparts.Range
		grew      int
		want      bool
	}{
		{"its row", []pmdoc.Bytes{row}, paragraph, 0, true},
		{"it alone", []pmdoc.Bytes{half, cell}, paragraph, 5, true},
		{"half of it", []pmdoc.Bytes{half}, paragraph, 0, false},
		{"nothing", nil, paragraph, 0, false},
		{"a small cell", []pmdoc.Bytes{row}, textparts.Range{Start: 2, End: 7}, 2 * blockcut.Large, false},
		{"it, and it stays long", []pmdoc.Bytes{row}, paragraph, blockcut.Large - size, true},
		{"it, and it gets short", []pmdoc.Bytes{row}, paragraph, blockcut.Large - size - 1, false},
	} {
		everyEscape := blockcut.EveryEscape(text, test.byEditor, func(textparts.Range) int { return test.grew })
		if got := everyEscape(test.paragraph); got != test.want {
			t.Errorf("the editor's code wrote %s: %t, want %t", test.name, got, test.want)
		}
	}
	cuts := []blockcut.Cut{
		{Paragraph: paragraph, Text: textparts.Range{Start: paragraph.Start + 10, End: paragraph.Start + 30}, Starts: true},
		{Paragraph: paragraph, Text: textparts.Range{Start: paragraph.Start + 50, End: paragraph.End - 11}},
		{Paragraph: textparts.Range{Start: 2, End: 7}, Text: textparts.Range{Start: 2, End: 7}, Starts: true, Ends: true},
	}
	for spare, want := range map[int]bool{0: true, -1: false} {
		written := []string{"abc", strings.Repeat("a", blockcut.Large-40-len("abc")+spare), ""}
		if got := blockcut.StayLong(text, cuts, written); got != want {
			t.Errorf("a paragraph with %d bytes more than it needs stays long: %t, want %t", spare, got, want)
		}
	}
}

func TestStandingAreTheLongTextsThatAreWrittenAsTheyStand(t *testing.T) {
	t.Parallel()
	first, bare, item := longText("A word."), longText("A word.")+" And a [ alone.", "- "+longText("Another one.")
	blocks := []string{"Small.", first, bare, "- a small item\n" + item}
	reading := func(written ...string) doctext.Reading {
		startsOf := func(blocks []string) (starts []int) {
			at := 0
			for _, block := range blocks {
				starts = append(starts, at)
				at += len(block) + 2
			}
			return starts
		}
		return doctext.Reading{Starts: startsOf(blocks), Written: &doctext.Writing{Markdown: strings.Join(written, "\n\n") + "\n", Starts: startsOf(written), Same: true}}
	}
	escaped := strings.Replace(bare, "[", "\\[", 1)
	other, refused := reading(blocks...), reading(blocks...)
	other.Written.Same, refused.Refused = false, errors.New("refused")
	for _, test := range []struct {
		name    string
		reading doctext.Reading
		want    []string
	}{
		{"all of it stands", reading(blocks...), []string{first, bare, item}},
		{"a sign without its backslash", reading("Small.", first, escaped, blocks[3]), []string{first, item}},
		{"a small item that is written otherwise", reading("Little.", first, bare, "- A small item.\n"+item), []string{first, bare, item}},
		{"another document", other, nil},
		{"a refusal", refused, nil},
		{"a reading without its text", doctext.Reading{Starts: []int{0}}, nil},
	} {
		var want [][]byte
		for _, text := range test.want {
			want = append(want, blockcut.Sum(text))
		}
		if got := blockcut.Standing(strings.Join(blocks, "\n\n")+"\n", test.reading); fmt.Sprintf("%x", got) != fmt.Sprintf("%x", want) {
			t.Errorf("%s: %d texts stand, want %d: %x", test.name, len(got), len(want), got)
		}
	}
}
