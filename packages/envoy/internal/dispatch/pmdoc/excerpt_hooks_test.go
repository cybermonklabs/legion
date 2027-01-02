//go:build testhooks

package pmdoc

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/excerpt"
)

func TestACheckOfASnippetFailsACodeTextItJoinsAcrossCodeItsSourceDraws(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	around := func(block string) string { return "Before" + words.String() + "\n\n" + block + "\n\nAfter." }
	plain, headline := "last zqai"+words.String(), "last "+marked+words.String()
	for _, test := range []struct{ name, source, opener string }{
		{"lines ending in line feeds", around("    ```\n    middle\n    " + plain), "    ```\n"},
		{"a lone carriage return before the match's line", around("    ```\n    middle\r    " + plain), "    ```\n"},
		{"a quote", around(">\t   ~~~\n>\t      middle\r>\t      " + plain + "\n>\t~~~"), ">\t   ~~~\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			at := strings.Index(test.source, plain)
			end := at + len(plain)
			from, to := excerpt.SnippetLineStartForTest(test.source, at), excerpt.SnippetLineEndForTest(test.source, end)
			setBack := excerpt.SetBackForTest{Headline: headline, Start: snippetStart, Stop: snippetStop, At: at, End: end}
			held := excerpt.PlacesInForTest(
				readDisplayPlaces(test.source[:at]+headline+test.source[end:], DisplayLatest, snippetStart, snippetStop),
				setBack.Pieces(nil, 0, 0, len(test.source)),
			)
			cut := test.source[from:at] + headline + test.source[end:to]
			joined := test.opener + cut
			pieces := setBack.Pieces(appendPiece(nil, 0, len(test.opener), strings.Index(test.source, test.opener)), len(test.opener), from, to)
			if !excerpt.DrawsOutsideForTest(held, readDisplayPlaces(joined, DisplayLatest, snippetStart, snippetStop), pieces, nil) {
				t.Errorf("the check passes %q, which draws %q as code where its source %q draws %q",
					joined, codeTextsDrawn(joined), test.source, codeTextsDrawn(test.source))
			}
			if excerpt.DrawsOutsideForTest(held, readDisplayPlaces(cut, DisplayLatest, snippetStart, snippetStop), setBack.Pieces(nil, 0, from, to), nil) {
				t.Errorf("the check fails %q, which draws %q as code where its source %q draws %q",
					cut, codeTextsDrawn(cut), test.source, codeTextsDrawn(test.source))
			}
		})
	}
}

func TestSearchTaskCommentOriginsRejectsBrokenProvenance(t *testing.T) {
	t.Parallel()
	input, err := os.ReadFile(filepath.Join(searchOriginBaselines, "short-unchecked-heading.md"))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(input)
	marked := strings.Replace(raw, "zqorigin", snippetStart+"zqorigin"+snippetStop, 1)
	headline := snippetStart + "zqorigin" + snippetStop + " follows this task"
	cut := SearchSnippet(headline, raw, snippetStart, snippetStop, DisplayLatest)
	if cut.Markdown != marked || len(cut.SourcePieces()) == 0 {
		t.Fatalf("the cut is not the whole source placed with its provenance: %q", cut.Markdown)
	}
	requireSearchCutPieces(t, cut, raw)
	valid := SearchSource{Text: raw, WindowStart: 1}
	got, eligible, err := DisplaySearchSnippetJSON(cut, raw, snippetStart, snippetStop, DisplayLatest, valid)
	if err != nil || !slices.Equal(eligible, []int{0}) {
		t.Fatalf("the placed comment was not traced to its task: eligible %v, error %v", eligible, err)
	}
	if count := exactSearchCommentNodes(t, got); count != 1 {
		t.Fatalf("the placed cut holds %d exact comment HTML nodes, want one", count)
	}
	for _, source := range []SearchSource{
		{Text: raw, WindowStart: 0},
		{Text: raw, WindowStart: 1000},
		{Text: "changed " + raw, WindowStart: 1},
		{Text: raw, WindowStart: 1, Pieces: []string{"different pieces"}},
	} {
		if _, _, err := DisplaySearchSnippetJSON(cut, raw, snippetStart, snippetStop, DisplayLatest, source); err == nil {
			t.Errorf("broken origin source %+v succeeded", source)
		}
	}
	for _, untraceable := range []SearchCut{
		{Markdown: cut.Markdown},
		excerpt.SearchCutForTest(cut.Markdown, []sourcePiece{{From: 0, To: 10, At: 0}, {From: 11, To: len(cut.Markdown), At: 11}}),
	} {
		got, eligible, err := DisplaySearchSnippetJSON(untraceable, raw, snippetStart, snippetStop, DisplayLatest, SearchSource{Text: raw, WindowStart: 1})
		if err != nil || len(eligible) != 0 || !bytes.Equal(got, DisplaySnippetJSON(untraceable.Markdown, snippetStart, snippetStop, DisplayLatest)) {
			t.Fatalf("untraceable occurrence: eligible %v, error %v", eligible, err)
		}
	}
}

func unclosedCommentCutShapes() []countedShape {
	const pair = "<!--*<!--*"
	var shapes []countedShape
	for _, reader := range []struct {
		name string
		read func(text string) bool
	}{
		{"balanceCutMarkdown", func(text string) bool {
			balanced, _ := excerpt.BalanceCutMarkdownForTest(text)
			return balanced == text
		}},
		{"headlineTags", func(text string) bool { return len(excerpt.HeadlineTagsForTest(text)) == 0 }},
	} {
		leaf := linearShape(pair, reader.name, "pair")
		leaf.sizes = [2]int{256, 256 * growthStep}
		leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
			text := strings.Repeat(pair, size)
			return size, len(text), func() countedResult {
				if !reader.read(text) {
					t.Fatalf("%s of %d pairs of %q read a tag or took a byte out", reader.name, size, pair)
				}
				return countedResult{text: strings.Clone("no tag, every byte kept")}
			}
		}
		shapes = append(shapes, leaf)
	}
	return withLinearReadings(shapes, unclosedCommentCutReadings)
}

var unclosedCommentCutReadings = map[string]linearReading{
	"<!--*<!--*/balanceCutMarkdown": {256, countedReading{past: 171, most: 171.3984375, scanMost: 9.998046875, pastMost: 684, bytesPastMost: 4339.714285714285, targetC: 5, bytesTargetC: 5}},
	"<!--*<!--*/headlineTags":       {256, countedReading{past: 32, most: 32.1171875, scanMost: 9.998046875, pastMost: 128, bytesPastMost: 1, targetC: 5, bytesTargetC: 5}},
}
