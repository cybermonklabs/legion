package pmdoc

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var placeMark = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}}

func placeLayout(layout string) *Node {
	doc := &Node{Type: "doc"}
	for _, line := range strings.Split(layout, "|") {
		name, text, _ := strings.Cut(line, ":")
		parent := doc
		if outer, inner, nested := strings.Cut(name, ">"); nested {
			name = inner
			if last := len(doc.Children) - 1; last < 0 || doc.Children[last].ID() != outer {
				quote := &Node{Type: "blockquote"}
				quote.Attrs.BlockID = Some(outer)
				doc.Children = append(doc.Children, quote)
			}
			parent = doc.Children[len(doc.Children)-1]
		}
		block := &Node{Type: "paragraph"}
		if name != "" {
			block.Attrs.BlockID = Some(name)
		}
		for marked := false; text != ""; marked = !marked {
			part, rest, _ := strings.Cut(text, map[bool]string{false: "[", true: "]"}[marked])
			if part != "" {
				run := &Node{Type: "text", Text: part}
				if marked {
					run.Marks = []Mark{placeMark}
				}
				block.Children = append(block.Children, run)
			}
			text = rest
		}
		parent.Children = append(parent.Children, block)
	}
	return doc
}

func layoutOf(doc *Node, shown func(position int, marked bool) bool) string {
	var lines []string
	walk(doc, func(node *Node, path []int, pos, _ int) bool {
		if node.Type != "paragraph" {
			return true
		}
		var line strings.Builder
		if len(path) > 1 {
			line.WriteString(doc.Children[path[0]].ID() + ">")
		}
		line.WriteString(node.ID() + ":")
		open := false
		position := pos + 1
		for _, run := range node.Children {
			for _, char := range run.Text {
				if in := shown(position, len(run.Marks) > 0); in != open {
					line.WriteString(map[bool]string{true: "[", false: "]"}[in])
					open = in
				}
				line.WriteRune(char)
				position++
			}
		}
		if open {
			line.WriteByte(']')
		}
		lines = append(lines, line.String())
		return true
	})
	return strings.Join(lines, "|")
}

func findPlace(t *testing.T, doc *Node, quote, block string) (OwnPlace, bool) {
	t.Helper()
	row := PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: quote, BlockID: block}
	place, found, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{row}).Find(row)
	if err != nil {
		t.Fatalf("find the place of %q in %q: %v", quote, block, err)
	}
	return place, found
}

func quotesOf(parts []PlacePart) []string {
	var quotes []string
	for _, part := range parts {
		quotes = append(quotes, part.Quote)
	}
	return quotes
}

func TestAPlaceTakesNothingOutOfTheFrontMatter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ text, quote, want string }{
		{"own:[beta] remains.", "--- beta", "beta"},
		{"own:[beta] remains.", "Demo --- beta", "beta"},
		{"own:--- [beta] remains.", "--- beta", "--- beta"},
	} {
		front := &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\ntitle: Demo\n---"}}}
		doc := placeLayout(row.text)
		doc.Children = append([]*Node{front}, doc.Children...)
		if place, found := findPlace(t, doc, row.quote, "own"); !found || place.Quote != row.want {
			t.Errorf("%q in %q takes %q (%t), want %q", row.quote, row.text, place.Quote, found, row.want)
		}
	}
}

func TestARowTakesNoPlaceOfAnotherRowOfItsMark(t *testing.T) {
	t.Parallel()
	mark := MarkRef{Type: "proofComment", ID: "c1"}
	for _, row := range []struct {
		name, text, quote string
		others            []PlaceRow
		want              string
		beside            []string
	}{
		{"its words gone, the other row's words left", "own:the|red:a [green]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "", nil},
		{"its words gone, the other row's words changed", "own:the|red:a [azure]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "", nil},
		{"its words gone, the other row's words left, and its block gone", "own:the|red:a [green]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "gone"}}, "", nil},
		{"its words a part of those of the other row, whose block is gone", "own:the|red:a [blue sky]", "blue", []PlaceRow{{Mark: mark, Quote: "blue sky", BlockID: "gone"}}, "", nil},
		{"words of neither row, and the other row's block gone", "own:the|red:a [azure]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "gone"}}, "azure", nil},
		{"its words, and the other row's in its block", "own:the [blue]|red:a [azure]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "blue", nil},
		{"its words, and the other row's without its block", "x:the [blue]|red:a [green]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "gone"}}, "blue", nil},
		{"its words, and words of neither row", "own:the [blue]|red:a [azure]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "gone"}}, "blue", []string{"azure"}},
		{"other words in a block that no row names", "own:the|red:a [green]|x:[azure]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "green azure", nil},
		{"its words in the other row's block", "own:the|red:a [blue]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "blue", nil},
		{"a part of its words in the other row's block", "own:the|red:a [blue]", "deep blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "", nil},
		{"its words a part of the other row's words", "own:the|red:a [blue sky]", "blue", []PlaceRow{{Mark: mark, Quote: "blue sky", BlockID: "red"}}, "", nil},
		{"the same words in the other row's block", "own:the|red:a [blue]", "blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "", nil},
		{"the same words in the other row's block, no block of its own named", "x:the|red:a [blue]", "blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "", nil},
		{"its words moved beside the same words of the other row", "x:the|red:a [blue] and [blue]", "blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "blue", nil},
		{"its words moved below the same words of the other row", "red:a [blue]|x:the [blue!]", "blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "blue!", nil},
		{"its words moved around those of the other row", "x:the|red:a [deep blue]", "deep blue", []PlaceRow{{Mark: mark, Quote: "blue", BlockID: "red"}}, "deep blue", nil},
		{"its words on two paragraphs, one of them the other row's", "x:the [blue]|red:[sky] now", "blue sky", []PlaceRow{{Mark: mark, Quote: "sky", BlockID: "red"}}, "blue sky", nil},
		{"other words in its own block", "own:the [green]|red:a [green]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "red"}}, "green", nil},
		{"the other row names its block too", "own:the|red:a [green]", "blue", []PlaceRow{{Mark: mark, Quote: "green", BlockID: "own"}}, "green", nil},
	} {
		own := PlaceRow{Mark: mark, Quote: row.quote, BlockID: "own"}
		place, found, err := NewPlaceFinder(NewQuoteFinder(placeLayout(row.text)), append([]PlaceRow{own}, row.others...)).Find(own)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if found != (row.want != "") || place.Quote != row.want {
			t.Errorf("%s: %q in %q takes %q (%t), want %q", row.name, row.quote, row.text, place.Quote, found, row.want)
		}
		if beside := quotesOf(place.Beside); !slices.Equal(beside, row.beside) {
			t.Errorf("%s: %q in %q has %q beside it, want %q", row.name, row.quote, row.text, beside, row.beside)
		}
	}
}

func TestAPlaceFinderNamesTheOnePlaceOrNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text, quote, block string
		want, reads              string
		torn                     bool
		parts                    []string
		beside                   []string
		stays                    bool
	}{
		{name: "no mark", text: "own:the blue", quote: "blue", block: "own"},
		{name: "its quote in its block", text: "own:the [blue]", quote: "blue", block: "own", want: "own:the [blue]", reads: "blue"},
		{name: "other words in another block", text: "own:the|red:a [red]", quote: "blue", block: "own", want: "own:the|red:a [red]", reads: "red"},
		{name: "other words in another block, the quote left in its block", text: "own:the blue|red:a [red]", quote: "blue", block: "own"},
		{name: "other words in another block, the quote left in a second block of the named id", text: "own:the|own:the blue|red:a [red]", quote: "blue", block: "own"},
		{name: "its words in two other blocks, its own block reads them together", text: "own:the red fox|a:[red]|b:[fox]", quote: "redfox", block: "own"},
		{name: "its words in two other blocks, its own block reads other words", text: "own:the blue fox|a:[red]|b:[fox]", quote: "redfox", block: "own",
			want: "own:the blue fox|a:[red]|b:[fox]", reads: "red fox"},
		{name: "other words in another block, the quote in a block that is not named", text: "own:the|x:x blue|red:a [red]", quote: "blue", block: "own",
			want: "own:the|x:x blue|red:a [red]", reads: "red"},
		{name: "the quote in another block and in its own", text: "own:the blue|red:a [blue]", quote: "blue", block: "own", want: "own:the blue|red:a [blue]", reads: "blue"},
		{name: "a wider run in another block, the quote left in its block", text: "own:the blue|red:a [blue!]", quote: "blue", block: "own",
			want: "own:the blue|red:a [blue!]", reads: "blue!"},
		{name: "other words in its block beside the quote", text: "own:the [red] and blue", quote: "blue", block: "own", want: "own:the [red] and blue", reads: "red"},
		{name: "a run that ends in its block, the quote left there", text: "red:a [red]|own:[the] blue", quote: "blue", block: "own",
			want: "red:a [red]|own:[the] blue", reads: "red the"},
		{name: "two edited words of another block, the quote left in its block", text: "own:the blue|red:the [azure] and [green]", quote: "blue", block: "own"},
		{name: "a wider run", text: "own:the [blue!]", quote: "blue", block: "own", want: "own:the [blue!]", reads: "blue!"},
		{name: "no quote", text: "own:the [blue]", block: "own", want: "own:the [blue]", reads: "blue"},
		{name: "no quote, two places in its block", text: "own:the [blue] and [red]", block: "own", want: "own:the [blue and red]", reads: "blue red", torn: true, parts: []string{"blue and red"}},
		{name: "one run over two blocks", text: "own:the [bl]|:[ue] and", quote: "bl ue", block: "own", want: "own:the [bl]|:[ue] and", reads: "bl ue"},
		{name: "one run over two blocks that does not hold the quote", text: "own:the [bl]|:[ue] and", quote: "blue", block: "own", want: "own:the [bl]|:[ue] and", reads: "bl ue"},

		{name: "a copy above", text: "red:a [blue]|x:x|own:the [blue]", quote: "blue", block: "own", want: "red:a blue|x:x|own:the [blue]", reads: "blue"},
		{name: "a copy directly above, a paragraph border between the two", text: "red:two [beta]|own:[beta] own", quote: "beta", block: "own",
			want: "red:two beta|own:[beta] own", reads: "beta"},
		{name: "a copy above, and the row names no block", text: "red:a [blue]|x:x|own:the [blue]", quote: "blue",
			want: "red:a [blue]|x:x|own:the blue", reads: "blue", beside: []string{"blue"}, stays: true},
		{name: "a copy above, and the named block is gone", text: "red:a [blue]|x:x|own:the [blue]", quote: "blue", block: "gone",
			want: "red:a [blue]|x:x|own:the blue", reads: "blue", beside: []string{"blue"}, stays: true},
		{name: "a copy above, other words in its block", text: "red:a [blue]|x:x|own:the [azure]", quote: "blue", block: "own",
			want: "red:a [blue]|x:x|own:the azure", reads: "blue", beside: []string{"azure"}, stays: true},
		{name: "a copy above with the same block id", text: "own:the [blue]|x:x|own:the [blue]", quote: "blue", block: "own",
			want: "own:the [blue]|x:x|own:the blue", reads: "blue", beside: []string{"blue"}, stays: true},
		{name: "a copy with other words before it, two wider texts in its block", text: "red:a [blue]|x:x|own:[blue!] or [blue?]", quote: "blue", block: "own",
			want: "red:a blue|x:x|own:[blue!] or blue?", reads: "blue!", beside: []string{"blue", "blue?"}, stays: true},
		{name: "other words in a second block of the same id", text: "own:the [red]|x:x|own:the [blue]", quote: "blue", block: "own",
			want: "own:the red|x:x|own:the [blue]", reads: "blue", beside: []string{"red"}, stays: true},
		{name: "a second block of the same id without the mark", text: "own:the blue|x:x|own:the [blue]|red:[blue]", quote: "blue", block: "own",
			want: "own:the blue|x:x|own:the [blue]|red:blue", reads: "blue"},
		{name: "one place, and two blocks of the named id", text: "own:the blue|x:x|own:the [blue]", quote: "blue", block: "own",
			want: "own:the blue|x:x|own:the [blue]", reads: "blue"},
		{name: "two times in its block", text: "own:[Q] then [Q]", quote: "Q", block: "own", want: "own:[Q] then Q", reads: "Q", beside: []string{"Q"}, stays: true},
		{name: "in its block beside other words", text: "own:the [red] and [blue]", quote: "blue", block: "own", want: "own:the red and [blue]", reads: "blue", beside: []string{"red"}, stays: true},
		{name: "a copy inside its block, the original edited", text: "own:the [blu] and [blue]", quote: "blue", block: "own", want: "own:the blu and [blue]", reads: "blue", beside: []string{"blu"}, stays: true},
		{name: "both halves, copies of both directly above", text: ":the [bl]|:[ue] and|own:the [bl]|:[ue] and", quote: "bl ue", block: "own",
			want: ":the bl|:ue and|own:the [bl]|:[ue] and", reads: "bl ue"},
		{name: "the named block in the middle of a longer run", text: ":x [y]|own:[blue]|:[z] x", quote: "blue", block: "own", want: ":x y|own:[blue]|:z x", reads: "blue", beside: []string{"y", "z"}, stays: true},
		{name: "a block that holds the quote alone, before a longer group", text: "own:[b b]|:[b]", quote: "b b", block: "own", want: "own:[b b]|:b", reads: "b b", beside: []string{"b"}, stays: true},
		{name: "a block that holds the quote alone, inside a longer group", text: ":[b]|own:[b b]", quote: "b b", block: "own", want: ":b|own:[b b]", reads: "b b", beside: []string{"b"}, stays: true},
		{name: "the last block, wider than the quote", text: ":[red]|own:[the blue!]", quote: "blue", block: "own", want: ":red|own:[the blue!]", reads: "the blue!", beside: []string{"red"}, stays: true},
		{name: "two blocks together", text: "own:[blue]|:[sky]", quote: "blue sky", block: "own", want: "own:[blue]|:[sky]", reads: "blue sky"},
		{name: "two blocks of four, two times", text: ":[blue]|:[sky]|own:[blue]|:[sky]", quote: "blue sky", block: "own",
			want: ":blue|:sky|own:[blue]|:[sky]", reads: "blue sky"},
		{name: "each of three blocks", text: ":[blue]|own:[blue]|:[blue]", quote: "blue", block: "own", want: ":blue|own:[blue]|:blue", reads: "blue"},
		{name: "an empty block inside the run", text: "red:[red]|:|own:[blue]", quote: "blue", block: "own", want: "red:red|:|own:[blue]", reads: "blue", beside: []string{"red"}, stays: true},
		{name: "behind a NUL", text: "red:[\x00]|own:[blue]", quote: "blue", block: "own", want: "red:\x00|own:[blue]", reads: "blue", beside: []string{"\ufffd"}, stays: true},
		{name: "a carriage return in the marked text", text: "red:[red]|own:[a\r\nb]", quote: "a\nb", block: "own", want: "red:red|own:[a\r\nb]", reads: "a\nb", beside: []string{"red"}, stays: true},

		{name: "the first word keeps the mark", text: "own:x [beta] gamma x", quote: "beta gamma", block: "own", want: "own:x [beta gamma] x", reads: "beta gamma"},
		{name: "the last word keeps the mark", text: "own:x beta [gamma] x", quote: "beta gamma", block: "own", want: "own:x [beta gamma] x", reads: "beta gamma"},
		{name: "the middle word lost the mark", text: "own:[ba] be [bi]", quote: "ba be bi", block: "own", want: "own:[ba be bi]", reads: "ba be bi"},
		{name: "the middle word lost the mark, a copy above", text: "red:[ba be bi]|x:x|own:[ba] be [bi]", quote: "ba be bi", block: "own",
			want: "red:ba be bi|x:x|own:[ba be bi]", reads: "ba be bi"},
		{name: "the middle word lost the mark, a copy above lost it too", text: "red:[ba] be [bi]|x:x|own:[ba] be [bi]", quote: "ba be bi", block: "own",
			want: "red:ba be bi|x:x|own:[ba be bi]", reads: "ba be bi", beside: []string{"ba", "bi"}, stays: true},
		{name: "the middle word lost the mark, Enter before the phrase", text: "own:x|:[ba] be [bi]", quote: "ba be bi", block: "own", want: "own:x|:[ba be bi]", reads: "ba be bi"},
		{name: "both words marked, the space between not", text: "own:x [beta] [gamma] x", quote: "beta gamma", block: "own", want: "own:x [beta gamma] x", reads: "beta gamma"},
		{name: "a piece that passes the end of the quote", text: "own:x beta [gamma x]", quote: "beta gamma", block: "own", want: "own:x beta [gamma x]", reads: "gamma x"},
		{name: "a piece beside the quote", text: "own:[x] beta gamma", quote: "beta gamma", block: "own", want: "own:[x] beta gamma", reads: "x"},
		{name: "pieces of two stretches far apart", text: "own:[go] on, and then at last go [on]", quote: "go on", block: "own",
			want: "own:[go on], and then at last go on", reads: "go on", beside: []string{"on"}, stays: true},
		{name: "the phrase, and a word of another stretch of it", text: "own:[go on], and then at last go [on]", quote: "go on", block: "own",
			want: "own:[go on], and then at last go on", reads: "go on", beside: []string{"on"}, stays: true},
		{name: "a changed word between the marked ones", text: "own:the [b]LU[e]", quote: "blue", block: "own", want: "own:the [bLUe]", reads: "be", torn: true, parts: []string{"bLUe"}},
		{name: "a word typed between the words of the quote", text: "own:the [blue] red [sky]", quote: "blue sky", block: "own",
			want: "own:the [blue red sky]", reads: "blue sky", torn: true, parts: []string{"blue red sky"}},
		{name: "a word pasted inside a marked word", text: "own:the [fo]BIG[x]", quote: "fox", block: "own", want: "own:the [foBIGx]", reads: "fox", torn: true, parts: []string{"foBIGx"}},
		{name: "a word pasted inside a marked word, and a copy of it", text: "own:the [fo]BIG[x]|x:x|red:a [fox]", quote: "fox", block: "own",
			want: "own:the [foBIGx]|x:x|red:a fox", reads: "fox", torn: true, parts: []string{"foBIGx"}},
		{name: "white space alone between the marked words", text: "own:the [b] [e]", quote: "blue", block: "own", want: "own:the [b e]", reads: "b e"},

		{name: "the last of three words, two of them the quote", text: "own:ha ha [ha]", quote: "ha ha", block: "own", want: "own:ha [ha ha]", reads: "ha ha"},
		{name: "the middle of three words, in two stretches", text: "own:ha [ha] ha", quote: "ha ha", block: "own", want: "own:ha [ha] ha", reads: "ha"},
		{name: "the middle and the last of three words", text: "own:ha [ha] [ha]", quote: "ha ha", block: "own", want: "own:ha [ha ha]", reads: "ha ha"},
		{name: "the first and the third of four words", text: "own:[ha] ha [ha] ha", quote: "ha ha ha", block: "own", want: "own:[ha ha ha] ha", reads: "ha ha ha"},
		{name: "the first and the last of four words", text: "own:[ha] ha ha [ha]", quote: "ha ha ha", block: "own", want: "own:[ha ha ha] ha", reads: "ha ha ha", beside: []string{"ha"}, stays: true},
		{name: "the second and the third of five words", text: "own:ha [ha] [ha] ha ha", quote: "ha ha ha", block: "own", want: "own:ha [ha ha] ha ha", reads: "ha ha"},

		{name: "two edited words in its block", text: "red:a [red]|x:x|own:the [azure] and [green]", quote: "blue", block: "own",
			want: "red:a red|x:x|own:the [azure and green]", reads: "azure green", torn: true, parts: []string{"azure and green"}, beside: []string{"red"}},
		{name: "two edited words of another block, the named block stands", text: "own:the|red:the [azure] and [green]", quote: "blue", block: "own",
			want: "own:the|red:the [azure and green]", reads: "azure green", torn: true, parts: []string{"azure and green"}},
		{name: "edited words in two other blocks, the named block stands", text: "own:the|red:a [red]|x:x|:a [green]", quote: "blue", block: "own",
			want: "own:the|red:a [red]|x:[x]|:[a green]", reads: "red green", torn: true, parts: []string{"red", "green"}},
		{name: "edited words in two blocks, the named block is gone", text: "red:a [red]|x:x|:a [green]", quote: "blue", block: "gone",
			want: "red:a [red]|x:[x]|:[a green]", reads: "red green", torn: true, parts: []string{"red", "green"}},
		{name: "edited words in two blocks, the row names none", text: "red:a [red] [x]|x:x|:a [green]", quote: "blue",
			want: "red:a [red x]|x:[x]|:[a green]", reads: "red x green", torn: true, parts: []string{"red x", "green"}},
		{name: "edited words in two paragraphs of the named quote", text: "red:[red]|x:x|own>a:the [azure]|own>b:the [green]", quote: "blue", block: "own",
			want: "red:red|x:x|own>a:the [azure]|own>b:[the green]", reads: "azure green", torn: true, parts: []string{"azure", "green"}, beside: []string{"red"}},
		{name: "edited words in two paragraphs of a quote that is not named", text: "own:the|red>a:the [azure]|red>b:the [green]", quote: "blue", block: "own",
			want: "own:the|red>a:the [azure]|red>b:[the green]", reads: "azure green", torn: true, parts: []string{"azure", "green"}},
		{name: "a copy of the second paragraph between the two", text: "a:[blue sky]|b:green sea|c:[green sea]", quote: "blue sky green sea",
			want: "a:[blue sky]|b:[green sea]|c:[green sea]", reads: "blue sky green sea", torn: true, parts: []string{"blue sky", "green sea"}},
		{name: "a copy of the first paragraph between the two", text: "a:[blue sky]|b:blue sky|c:[green sea]", quote: "blue sky green sea",
			want: "a:[blue sky]|b:[blue sky]|c:[green sea]", reads: "blue sky green sea", torn: true, parts: []string{"blue sky", "green sea"}},
		{name: "a copy of the second paragraph between the two, the second one edited", text: "a:[blue sky]|b:green sea|c:[green seal]", quote: "blue sky green sea",
			want: "a:[blue sky]|b:[green sea]|c:[green seal]", reads: "blue sky green seal", torn: true, parts: []string{"blue sky", "green seal"}},
		{name: "a copy of the second paragraph between the two of the named quote", text: "own>a:[blue sky]|own>b:green sea|own>c:[green sea]", quote: "blue sky green sea", block: "own",
			want: "own>a:[blue sky]|own>b:[green sea]|own>c:[green sea]", reads: "blue sky green sea", torn: true, parts: []string{"blue sky", "green sea"}},
		{name: "the second paragraph lost the mark", text: "a:[blue sky]|b:green sea", quote: "blue sky green sea", want: "a:[blue sky]|b:green sea", reads: "blue sky"},
		{name: "the middle paragraph lost the mark", text: "a:[blue]|b:sky|c:[green]", quote: "blue sky green", want: "a:[blue]|b:[sky]|c:[green]", reads: "blue sky green"},
		{name: "the second paragraph lost the mark, a copy of the two lost it too", text: "a:[blue]|b:sky|x:x|c:[blue]|d:sky", quote: "blue sky",
			want: "a:[blue]|b:[sky]|x:[x]|c:[blue]|d:sky", reads: "blue blue", torn: true, parts: []string{"blue", "blue"}},
		{name: "the second paragraph of the named quote lost the mark, other words marked above", text: "red:[red]|x:x|own>a:[blue]|own>b:sky", quote: "blue sky", block: "own",
			want: "red:red|x:x|own>a:[blue]|own>b:sky", reads: "blue", beside: []string{"red"}},
		{name: "the last word deleted, the next paragraph begins with its letters", text: "own:A [blue]|:skyline report.", quote: "blue sky", block: "own",
			want: "own:A [blue]|:skyline report.", reads: "blue"},
		{name: "the last word deleted, the next paragraph begins with its letters, the row names no block", text: "own:A [blue]|:skyline report.", quote: "blue sky",
			want: "own:A [blue]|:skyline report.", reads: "blue"},
		{name: "the first word deleted, the paragraph before ends with its letters", text: ":risky blue|own:[sky] A", quote: "blue sky", block: "own",
			want: ":risky blue|own:[sky] A", reads: "sky"},
		{name: "two paragraphs, the last word deleted, the next paragraph begins with its letters", text: "a:A [blue]|b:[green]|c:sea side.", quote: "blue green sea",
			want: "a:A [blue]|b:[green]|c:sea side.", reads: "blue green"},
		{name: "the last word lost the mark, another paragraph below", text: "own:A [blue] sky|:other", quote: "blue sky", block: "own",
			want: "own:A [blue sky]|:other", reads: "blue sky"},
		{name: "the middle paragraph lost the mark, words around the outer two", text: "a:A [blue]|b:green|c:[sea] side.", quote: "blue green sea",
			want: "a:A [blue]|b:[green]|c:[sea] side.", reads: "blue green sea"},
		{name: "a copy of the second half of a split paragraph between the two", text: "own:A [blue]|:sky end|:[sky] end", quote: "blue sky", block: "own",
			want: "own:A [blue]|:sky end|:sky end", reads: "blue", beside: []string{"sky"}},
		{name: "a copy of the first half of a split paragraph between the two", text: "own:A [blue]|:A blue|:[sky] end", quote: "blue sky", block: "own",
			want: "own:A [blue]|:A blue|:sky end", reads: "blue", beside: []string{"sky"}},
		{name: "the last word deleted, the next word begins with its letters", text: "own:A [blue] skyline.", quote: "blue sky", block: "own",
			want: "own:A [blue] skyline.", reads: "blue"},
		{name: "the first word deleted, the word before ends with its letters", text: "own:trueblue [sky] end", quote: "blue sky", block: "own",
			want: "own:trueblue [sky] end", reads: "sky"},
		{name: "the last letter lost the mark, a letter of two units after it", text: "own:A [blue s]k\U00010400", quote: "blue sk", block: "own",
			want: "own:A [blue s]k\U00010400", reads: "blue s"},
		{name: "the last word deleted, a compound with a hyphen after it", text: "own:A [blue] sky-high tower.", quote: "blue sky", block: "own", want: "own:A [blue] sky-high tower.", reads: "blue"},
		{name: "the last word deleted, a short form after it", text: "own:Please [fix] it's broken.", quote: "fix it", block: "own", want: "own:Please [fix] it's broken.", reads: "fix"},
		{name: "the last word deleted, a short form with a typographic apostrophe after it", text: "own:Please [fix] it\u2019s broken.", quote: "fix it", block: "own", want: "own:Please [fix] it\u2019s broken.", reads: "fix"},
		{name: "the last word deleted, a name with an underscore after it", text: "own:See [the] build_id here.", quote: "the build", block: "own", want: "own:See [the] build_id here.", reads: "the"},
		{name: "the last word deleted, a path after it", text: "own:See [the] docs/site here.", quote: "the docs", block: "own", want: "own:See [the] docs/site here.", reads: "the"},
		{name: "the last word deleted, a file name after it", text: "own:See [the] plan.md here.", quote: "the plan", block: "own", want: "own:See [the] plan.md here.", reads: "the"},
		{name: "the last word deleted, its letters with an accent of their own after it", text: "own:See [the] cafe\u0301 here.", quote: "the cafe", block: "own", want: "own:See [the] cafe\u0301 here.", reads: "the"},
		{name: "the first word deleted, a compound with a hyphen before it", text: "own:A sky-blue [sea] here.", quote: "blue sea", block: "own", want: "own:A sky-blue [sea] here.", reads: "sea"},
		{name: "the last word lost the mark, a full stop after it", text: "own:A [blue] sky.", quote: "blue sky", block: "own", want: "own:A [blue sky].", reads: "blue sky"},
		{name: "both words in brackets, the last one lost the mark", text: "own:(A [blue] sky) here", quote: "blue sky", block: "own", want: "own:(A [blue sky]) here", reads: "blue sky"},
		{name: "the first word lost the mark, a quotation mark before it", text: "own:\"blue [sky]\" here", quote: "blue sky", block: "own", want: "own:\"[blue sky]\" here", reads: "blue sky"},
		{name: "the last word deleted, its letters with signs after them", text: "own:We [use ]C++ here.", quote: "use C", block: "own", want: "own:We [use ]C++ here.", reads: "use "},
		{name: "the last word deleted, its digits with a percent sign after them", text: "own:Cut it [by ]10% now.", quote: "by 10", block: "own", want: "own:Cut it [by ]10% now.", reads: "by "},
		{name: "the first word deleted, a minus before its digits", text: "own:It costs -5[ points] now.", quote: "5 points", block: "own", want: "own:It costs -5[ points] now.", reads: " points"},
		{name: "the last word deleted, its letter with a raised digit after it", text: "own:Take [5 ]m\u00b2 here.", quote: "5 m", block: "own", want: "own:Take [5 ]m\u00b2 here.", reads: "5 "},
		{name: "the last word deleted, a picture sign of two units after its letters", text: "own:A [blue] sky\U0001f600 here.", quote: "blue sky", block: "own", want: "own:A [blue] sky\U0001f600 here.", reads: "blue"},
		{name: "the quote ends in a space, the last word lost the mark", text: "own:A [blue] sky is wide", quote: "blue sky ", block: "own", want: "own:A [blue sky ]is wide", reads: "blue sky "},
		{name: "the quote begins with a space, the first word lost the mark", text: "own:A blue [sky] is wide", quote: " blue sky", block: "own", want: "own:A[ blue sky] is wide", reads: " blue sky"},
		{name: "the same word right behind the deleted one", text: "own:Please [log] in the morning.", quote: "log in", block: "own", want: "own:Please [log in] the morning.", reads: "log in"},
		{name: "in brackets and quotation marks, the last word lost the mark", text: "own:(\"[blue] sky\"), then", quote: "blue sky", block: "own", want: "own:(\"[blue sky]\"), then", reads: "blue sky"},
		{name: "in typographic quotation marks, the first word lost the mark", text: "own:He said \u201cblue [sky]\u201d\u2026 then", quote: "blue sky", block: "own", want: "own:He said \u201c[blue sky]\u201d\u2026 then", reads: "blue sky"},
		{name: "a closing bracket before the first word", text: "own:A (red)blue [sky] here.", quote: "blue sky", block: "own", want: "own:A (red)blue [sky] here.", reads: "sky"},
		{name: "a mark that begins and ends inside a word", text: "own:sky[blue s]k[y]line", quote: "blue sky", block: "own",
			want: "own:sky[blue sky]line", reads: "blue sky"},
		{name: "the named quote holds the place in one of its paragraphs, and a paragraph outside it is the quote", text: "red:[blue]|x:x|own>a:the [blue]|own>b:the", quote: "blue", block: "own",
			want: "red:[blue]|x:x|own>a:the blue|own>b:the", reads: "blue", beside: []string{"blue"}, stays: true},
		{name: "a paragraph of the named quote contains the words that left it", text: "red:[blue]|x:x|own>a:[blue sky]|own>b:the", quote: "blue", block: "own",
			want: "red:[blue]|x:x|own>a:blue sky|own>b:the", reads: "blue", beside: []string{"blue sky"}, stays: true},
		{name: "a paragraph of the named quote holds the words with one pasted between them, and the words that left it", text: "red:[blue sky]|x:x|own>a:[blue] big[ sky]|own>b:the", quote: "blue sky", block: "own",
			want: "red:[blue sky]|x:x|own>a:blue big sky|own>b:the", reads: "blue sky", beside: []string{"blue", " sky"}, stays: true},
		{name: "a paragraph of the named quote is the words, and one outside contains them", text: "red:[blue sky]|x:x|own>a:[blue]|own>b:the", quote: "blue", block: "own",
			want: "red:blue sky|x:x|own>a:[blue]|own>b:the", reads: "blue", beside: []string{"blue sky"}, stays: true},
		{name: "two paragraphs of the named quote are the words, and two outside it are a copy", text: "red:[blue]|gap:[sky]|x:x|own>a:[blue]|own>b:[sky]", quote: "blue sky", block: "own",
			want: "red:blue|gap:sky|x:x|own>a:[blue]|own>b:[sky]", reads: "blue sky"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := placeLayout(row.text)
			place, found := findPlace(t, doc, row.quote, row.block)
			if !found {
				if row.want != "" {
					t.Fatalf("%q has no place, want %q", row.text, row.want)
				}
				return
			}
			at := layoutOf(doc, func(position int, _ bool) bool { return place.Range.From <= position && position < place.Range.To })
			parts, beside := quotesOf(place.Parts), quotesOf(place.Beside)
			torn := row.torn || len(row.beside) > 0
			if at != row.want || place.Quote != row.reads || place.Torn != torn || !slices.Equal(parts, row.parts) || !slices.Equal(beside, row.beside) || place.Stays != row.stays {
				t.Errorf("the place is %q, reads %q, torn %t, parts %q, beside it %q, stays %t; want %q, %q, %t, %q, %q, %t",
					at, place.Quote, place.Torn, parts, beside, place.Stays, row.want, row.reads, torn, row.parts, row.beside, row.stays)
			}
			if id, _ := place.Attrs.ID().Get(); id != "c1" {
				t.Errorf("the place has the attributes of the mark %q", id)
			}
		})
	}
}

func TestAPlaceDoesNotEndBehindAHardLineBreak(t *testing.T) {
	t.Parallel()
	plain := func(text string) *Node { return &Node{Type: "text", Text: text} }
	marked := func(text string) *Node { return &Node{Type: "text", Text: text, Marks: []Mark{placeMark}} }
	hard := &Node{Type: "hardbreak"}
	soft := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	for _, row := range []struct {
		name  string
		line  []*Node
		reads string
		place Range
	}{
		{"the last word lost the mark, the break after it", []*Node{marked("blue"), plain(" sky"), hard, plain("high")}, "blue sky", Range{From: 1, To: 9}},
		{"the first word lost the mark, the break before it", []*Node{plain("high"), hard, plain("blue "), marked("sky")}, "blue sky", Range{From: 6, To: 14}},
		{"the last word deleted, the next line begins with it", []*Node{plain("A "), marked("blue"), hard, plain("sky is grey.")}, "blue", Range{From: 3, To: 7}},
		{"the first word deleted, the line before ends with it", []*Node{plain("It is blue"), hard, marked("sky"), plain(" is grey.")}, "sky", Range{From: 12, To: 15}},
		{"the break between two marked words", []*Node{plain("A "), marked("blue"), hard, marked("sky"), plain(" is grey.")}, "blue sky", Range{From: 3, To: 11}},
		{"the last word lost the mark, a soft line break before it", []*Node{plain("A "), marked("blue"), soft, plain("sky is grey.")}, "blue sky", Range{From: 3, To: 11}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.line}}}
			if place, found := findPlace(t, doc, "blue sky", ""); !found || place.Quote != row.reads || place.Range != row.place {
				t.Errorf("the place is %+v, found %t, want %q at %v", place, found, row.reads, row.place)
			}
		})
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestThePlaceOfAQuoteInManyEqualParagraphsBuildsOneText(t *testing.T) {
	allocated := func(paragraphs int) uint64 {
		t.Helper()
		doc := placeLayout(strings.TrimSuffix(strings.Repeat(":[blue sky]|", paragraphs), "|"))
		quote := strings.TrimSuffix(strings.Repeat("blue sky ", paragraphs/2), " ")
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		place, found := findPlace(t, doc, quote, "")
		runtime.ReadMemStats(&after)
		if beside := paragraphs - paragraphs/2; !found || place.Quote != quote || !place.Undecided || len(place.Beside) != beside {
			t.Fatalf("%d paragraphs: found %t, undecided %t, %d beside it, want an undecided place on the quote with %d beside it",
				paragraphs, found, place.Undecided, len(place.Beside), beside)
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	few, many := allocated(1_500), allocated(12_000)
	t.Logf("1,500 equal paragraphs: %d bytes; 12,000: %d bytes", few, many)
	if many > 16*few {
		t.Errorf("a quote of half of 12,000 equal paragraphs allocated %d bytes, more than 16 times the %d of 1,500", many, few)
	}
}

func TestAPlaceOfOnePartTakesTheMarkedTextThatTouchesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text, quote string
		part              bool
		want, reads       string
		beside            []string
		isPart            bool
	}{
		{"parted", "own:A [blue]|x:x|y:[ sky].", "blue sky", false, "own:A [blue]|x:x|y: sky.", "blue", []string{" sky"}, true},
		{"parted and changed", "own:A [azure]|x:x|y:[ sky].", "blue sky", false, "own:A [azure]|x:x|y: sky.", "azure", []string{" sky"}, true},
		{"parted, the other part changed", "own:A [blue]|x:x|y:[ sea].", "blue sky", false, "own:A [blue]|x:x|y: sea.", "blue", []string{" sea"}, true},
		{"a changed copy beside the changed original", "own:[azure sky]|x:x|y:[grey sky]", "blue sky", false, "own:[azure sky]|x:x|y:grey sky", "azure sky", []string{"grey sky"}, false},
		{"together again", "own:A [azure]|y:[ sky].", "azure", true, "own:A [azure]|y:[ sky].", "azure  sky", nil, false},
		{"together with no part recorded", "own:A [azure]|y:[ sky].", "azure", false, "own:A [azure]|y: sky.", "azure", []string{" sky"}, false},
		{"still apart", "own:A [blue]|x:x|y:[ sky].", "blue", true, "own:A [blue]|x:x|y: sky.", "blue", []string{" sky"}, true},
		{"the other part deleted", "own:A [blue]|x:x", "blue", true, "own:A [blue]|x:x", "blue", nil, true},
		{"the other part deleted and this one changed", "own:A [azure]|x:x", "blue", true, "own:A [azure]|x:x", "azure", nil, true},
		{"the quote deleted and the other part left", "x:x|y:[ sky].", "blue", true, "x:x|y:[ sky].", " sky", nil, true},
		{"together in one paragraph", "own:A [blue sky].", "blue", true, "own:A [blue sky].", "blue sky", nil, false},
		{"together and changed in one step", "own:A [azure]|y:[ sky].", "blue", true, "own:A [azure]|y:[ sky].", "azure  sky", nil, false},
		{"a copy between the parts", "own:[blue]|y:[blue]|z:[sky]", "blue", true, "own:[blue]|y:blue|z:sky", "blue", []string{"sky"}, true},
		{"the quote moved out while the other part came back", "own:[blue sky]|x:x|y:[blue]", "blue", true, "own:[blue sky]|x:x|y:blue", "blue sky", []string{"blue"}, true},
		{"the same with no part recorded", "own:[blue sky]|x:x|y:[blue]", "blue", false, "own:[blue sky]|x:x|y:blue", "blue sky", nil, false},
		{"together, and both parts hold the quote", "x:x|y:[pump]|z:[pump twice]", "pump", true, "x:x|y:[pump]|z:[pump twice]", "pump pump twice", nil, false},
		{"together in the other order", "x:x|y:[pump twice]|z:[pump]", "pump", true, "x:x|y:[pump twice]|z:[pump]", "pump twice pump", nil, false},
		{"together and changed, and both parts hold the quote", "x:x|y:[pumps]|z:[pump twice]", "pump", true, "x:x|y:[pumps]|z:[pump twice]", "pumps pump twice", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, find := placeLayout(row.text), PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: row.quote, BlockID: "own", QuoteIsPart: row.part}
			place, found, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{find}).Find(find)
			if err != nil || !found {
				t.Fatalf("find the place: %t, %v", found, err)
			}
			at := layoutOf(doc, func(position int, _ bool) bool { return place.Range.From <= position && position < place.Range.To })
			if beside := quotesOf(place.Beside); at != row.want || place.Quote != row.reads || !slices.Equal(beside, row.beside) || place.IsPart != row.isPart {
				t.Errorf("the place is %q, reads %q, beside it %q, one part %t; want %q, %q, %q, %t",
					at, place.Quote, beside, place.IsPart, row.want, row.reads, row.beside, row.isPart)
			}
		})
	}
}

func TestAPlaceStaysWhenTheMarkIsOffEachCopy(t *testing.T) {
	t.Parallel()
	var texts []string
	for words := 1; words <= 3; words++ {
		for letters := range 1 << (2 * words) {
			var text strings.Builder
			for word := range words {
				if word > 0 {
					text.WriteString(" ")
				}
				letter := "ab"[letters>>(2*word)&1 : letters>>(2*word)&1+1]
				if letters>>(2*word+1)&1 == 1 {
					letter = "[" + letter + "]"
				}
				text.WriteString(letter)
			}
			texts = append(texts, text.String(), strings.ReplaceAll(text.String(), "] [", " "))
		}
	}
	slices.Sort(texts)
	texts = slices.Compact(texts)
	decided := 0
	for _, above := range texts {
		for _, own := range texts {
			if len(strings.Fields(above))+len(strings.Fields(own)) > 5 {
				continue
			}
			before := fmt.Sprintf("red:%s|own:%s", above, own)
			doc := placeLayout(before)
			for _, quote := range []string{"a", "a a", "a b", "a b a"} {
				for _, block := range []string{"own", "gone"} {
					place, found := findPlace(t, doc, quote, block)
					if !found || place.Parts != nil {
						continue
					}
					next, named := place.Quote, ""
					if place.Stays {
						next = quote
					}
					beside := quotesOf(place.Beside)
					if !place.Stays && slices.Contains(beside, next) {
						continue
					}
					decided++
					stripped, _ := KeepMarksWithin(doc, map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: place.Marked()})
					after := layoutOf(stripped, func(_ int, marked bool) bool { return marked })
					if red, own := strings.Contains(strings.Split(after, "|")[0], "["), strings.Contains(strings.Split(after, "|")[1], "["); !red {
						named = "own"
					} else if !own {
						named = "red"
					}
					if len(beside) > 0 && block == "own" {
						named = block
					}
					again, found := findPlace(t, stripped, next, named)
					if !found || !again.Stays && again.Quote != next || len(beside) == 0 && (again.Range != place.Range || again.Torn) {
						t.Fatalf("%q with the quote %q and the block %q gives %q and %q; then %+v, %t, want the same place", before, quote, block, after, next, again, found)
					}
					if _, unmarked := KeepMarksWithin(stripped, map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: again.Marked()}); unmarked {
						t.Fatalf("%q with the quote %q and the block %q gives %q; then %+v takes off more marks", before, quote, block, after, again)
					}
				}
			}
		}
	}
	if decided == 0 {
		t.Fatal("no text gave a place")
	}
}

func TestKeepMarksWithinTakesAMarkOffAllOtherText(t *testing.T) {
	t.Parallel()
	const text = "red:a [red]|own:the [blue one] x"
	other := Mark{Type: "strong"}
	for _, row := range []struct {
		name  string
		kept  map[MarkRef][]Range
		want  string
		taken bool
	}{
		{name: "no mark named", want: text},
		{name: "another mark named", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c2"}: nil}, want: text},
		{name: "no range", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: nil}, want: "red:a red|own:the blue one x", taken: true},
		{name: "one of its places", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: {{From: 12, To: 20}}}, want: "red:a red|own:the [blue one] x", taken: true},
		{name: "both its places", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: {{From: 3, To: 6}, {From: 8, To: 20}}}, want: text},
		{name: "ranges out of order, one in another, one at the end of another", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: {{From: 16, To: 20}, {From: 12, To: 16}, {From: 13, To: 14}}}, want: "red:a red|own:the [blue one] x", taken: true},
		{name: "a part of its text", kept: map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: {{From: 17, To: 30}}}, want: "red:a red|own:the blue [one] x", taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := placeLayout(text)
			for _, block := range doc.Children {
				for _, run := range block.Children {
					run.Marks = append(run.Marks, other)
				}
			}
			before := layoutOf(doc, func(_ int, marked bool) bool { return marked })
			kept, taken := KeepMarksWithin(doc, row.kept)
			if after := layoutOf(doc, func(_ int, marked bool) bool { return marked }); after != before {
				t.Errorf("the document it was called on is %q, was %q", after, before)
			}
			for _, block := range kept.Children {
				for index, run := range block.Children {
					if index > 0 && marksEqual(run.Marks, block.Children[index-1].Marks) {
						t.Errorf("%q and %q stand apart with equal marks", block.Children[index-1].Text, run.Text)
					}
					run.Marks = slices.DeleteFunc(run.Marks, func(mark Mark) bool { return mark.Type == other.Type })
				}
			}
			if got := layoutOf(kept, func(_ int, marked bool) bool { return marked }); got != row.want || taken != row.taken {
				t.Errorf("the marks left are %q, taken %t; want %q, %t", got, taken, row.want, row.taken)
			}
		})
	}
}

func TestSameWordsLeavesOutAMarkedPieceWithoutText(t *testing.T) {
	t.Parallel()
	marked := func(text string) *Node { return &Node{Type: "text", Text: text, Marks: []Mark{placeMark}} }
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{marked(""), {Type: "text", Text: "a "}, marked("blue")}}}}
	pieces, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{{Mark: MarkRef{Type: "proofComment", ID: "c1"}}}).Pieces(MarkRef{Type: "proofComment", ID: "c1"})
	if err != nil || len(pieces) != 1 || len(pieces[0].Marked) != 2 {
		t.Fatalf("the marked pieces are %+v, %v, want one paragraph with two", pieces, err)
	}
	other := placeLayout("x:Now a blue sky")
	ranges, err := NewQuoteFinder(doc).SameWords(pieces[0].Range, pieces[0].Marked, NewQuoteFinder(other), Range{From: 5, To: 11})
	if err != nil {
		t.Fatalf("find the same words: %v", err)
	}
	if want := []Range{{From: 7, To: 11}}; !slices.Equal(ranges, want) {
		t.Errorf("the pieces have the ranges %v in the other text, want %v", ranges, want)
	}
}

func placeTable(id string, rows ...string) *Node {
	table := &Node{Type: "table"}
	table.Attrs.BlockID = Some(id)
	for r, cells := range rows {
		kind, cell := "table_row", "table_cell"
		if r == 0 {
			kind, cell = "table_header_row", "table_header"
		}
		row := &Node{Type: kind}
		row.Attrs.BlockID = Some(fmt.Sprintf("%s-r%d", id, r))
		for c, text := range strings.Split(cells, "|") {
			held := &Node{Type: cell, Children: placeLayout(fmt.Sprintf("%s-r%dc%dp:%s", id, r, c, text)).Children}
			held.Attrs.BlockID = Some(fmt.Sprintf("%s-r%dc%d", id, r, c))
			row.Children = append(row.Children, held)
		}
		table.Children = append(table.Children, row)
	}
	return table
}

func tableLayoutOf(doc *Node) string {
	var lines []string
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		switch node.Type {
		case "table_header_row", "table_row":
			lines = append(lines, "/")
		case "paragraph":
			var line strings.Builder
			for _, run := range node.Children {
				if len(run.Marks) > 0 {
					line.WriteString("[" + run.Text + "]")
				} else {
					line.WriteString(run.Text)
				}
			}
			lines = append(lines, line.String())
		}
		return true
	})
	return strings.Join(lines, " ")
}

func TestAPlaceOverTableCellsIsTheMarkedCells(t *testing.T) {
	t.Parallel()
	column := func(id string) *Node { return placeTable(id, "h1|h2", "a1|[b1]", "a2|[b2]", "a3|[b3]") }
	paragraph := func(text string) *Node { return placeLayout("P:" + text).Children[0] }
	const marked, bare = "/ h1 h2 / a1 [b1] / a2 [b2] / a3 [b3]", "/ h1 h2 / a1 b1 / a2 b2 / a3 b3"
	for _, row := range []struct {
		name, quote, block string
		nodes              []*Node
		after, reads       string
	}{
		{"a column", "b1 b2 b3", "T", []*Node{column("T")}, marked, "b1 b2 b3"},
		{"a column, the row names no block", "b1 b2 b3", "", []*Node{column("T")}, marked, "b1 b2 b3"},
		{"a column, the row names its first cell alone", "b1", "T-r1c1p", []*Node{column("T")}, marked, "b1"},
		{"one cell edited", "b1 b2 b3", "T", []*Node{placeTable("T", "h1|h2", "a1|[b1]", "a2|[changed]", "a3|[b3]")},
			"/ h1 h2 / a1 [b1] / a2 [changed] / a3 [b3]", "b1 changed b3"},
		{"one cell emptied", "b1 b2 b3", "T", []*Node{placeTable("T", "h1|h2", "a1|[b1]", "a2|", "a3|[b3]")}, "/ h1 h2 / a1 [b1] / a2  / a3 [b3]", "b1 b3"},
		{"all cells but one emptied", "b1 b2 b3", "T", []*Node{placeTable("T", "h1|h2", "a1|", "a2|[b2]", "a3|")}, "/ h1 h2 / a1  / a2 [b2] / a3 ", "b2"},
		{"a cell copied to a paragraph", "b1 b2 b3", "T", []*Node{column("T"), paragraph("x [b2]")}, marked + " x [b2]", "b1 b2 b3"},
		{"a cell copied to a paragraph, the row names no block", "b1 b2 b3", "", []*Node{column("T"), paragraph("x [b2]")}, marked + " x [b2]", "b1 b2 b3"},
		{"a cell copied inside the table", "b1 b2 b3", "T", []*Node{placeTable("T", "h1|h2", "a1|[b1]", "[b2]|[b2]", "a3|[b3]")},
			"/ h1 h2 / a1 [b1] / [b2] [b2] / a3 [b3]", "b1 b2 b2 b3"},
		{"the table copied", "b1 b2 b3", "T", []*Node{column("T"), paragraph("x"), column("U")}, marked + " x " + bare, "b1 b2 b3"},
		{"the table copied with its id", "b1 b2 b3", "T", []*Node{column("T"), paragraph("x"), column("T")}, marked + " x " + marked, "b1 b2 b3"},
		{"copied to one line that reads as the quote", "b1 b2 b3", "T", []*Node{column("T"), paragraph("x [b1 b2 b3]")}, marked + " x b1 b2 b3", "b1 b2 b3"},
		{"the quote stands unmarked elsewhere", "b1 b2 b3", "T", []*Node{paragraph("x b1 b2 b3"), column("T")}, "x b1 b2 b3 " + marked, "b1 b2 b3"},
		{"the same word in both columns", "yes yes", "T", []*Node{placeTable("T", "h1|h2", "yes|[yes]", "yes|[yes]")}, "/ h1 h2 / yes [yes] / yes [yes]", "yes yes"},
		{"the same word in three rows", "yes yes yes", "T", []*Node{placeTable("T", "h1|h2", "yes|[yes]", "yes|[yes]", "yes|[yes]")},
			"/ h1 h2 / yes [yes] / yes [yes] / yes [yes]", "yes yes yes"},
		{"the same word, one row mixed", "yes yes", "T", []*Node{placeTable("T", "h1|h2", "yes|[yes]", "no|[yes]")}, "/ h1 h2 / yes [yes] / no [yes]", "yes yes"},
		{"the same word, two rows of three", "yes yes", "T", []*Node{placeTable("T", "h1|h2", "yes|yes", "yes|[yes]", "yes|[yes]")},
			"/ h1 h2 / yes yes / yes [yes] / yes [yes]", "yes yes"},
		{"two columns of three", "b1 c1 b2 c2", "T", []*Node{placeTable("T", "h1|h2|h3", "a1|[b1]|[c1]", "a2|[b2]|[c2]")},
			"/ h1 h2 h3 / a1 [b1] [c1] / a2 [b2] [c2]", "b1 c1 b2 c2"},
		{"a table row", "a1 b1", "T-r1", []*Node{placeTable("T", "h1|h2", "[a1]|[b1]", "a2|b2")}, "/ h1 h2 / [a1] [b1] / a2 b2", "a1 b1"},
		{"a table row, one cell edited", "a1 b1", "T-r1", []*Node{placeTable("T", "h1|h2", "[a1]|[x]", "a2|b2")}, "/ h1 h2 / [a1] [x] / a2 b2", "a1 x"},
		{"two cells of a row, a letter of the first without the mark", "b1x c1", "T", []*Node{placeTable("T", "h1|h2|h3", "a1|[b1]x|[c1]")},
			"/ h1 h2 h3 / a1 [b1]x [c1]", "b1 c1"},
		{"a table row, a cell that grew and still holds its words", "5 10", "T-r1", []*Node{placeTable("T", "h1|h2", "[5]|[100]", "a2|b2")},
			"/ h1 h2 / [5] [100] / a2 b2", "5 100"},
		{"the table deleted and pasted again", "b1 b2", "T", []*Node{placeTable("U", "h1|h2", "a1|[b1]", "a2|[b2]")}, "/ h1 h2 / a1 [b1] / a2 [b2]", "b1 b2"},
		{"the same word, one cell edited", "yes yes yes", "T", []*Node{placeTable("T", "h1|h2", "yes|[yes]", "yes|[no]", "yes|[yes]")},
			"/ h1 h2 / yes [yes] / yes [no] / yes [yes]", "yes no yes"},
		{"the same word, one cell lost its mark", "yes yes yes", "T", []*Node{placeTable("T", "h1|h2", "no|[yes]", "yes|yes", "no|[yes]")},
			"/ h1 h2 / no [yes] / yes yes / no [yes]", "yes yes"},
		{"the column pasted as a table of its own", "b1 b2 b3", "T", []*Node{column("T"), paragraph("x"), placeTable("U", "h2", "[b1]", "[b2]", "[b3]")},
			marked + " x / h2 / b1 / b2 / b3", "b1 b2 b3"},
		{"the column pasted as a table above", "b1 b2 b3", "T", []*Node{placeTable("U", "h2", "[b1]", "[b2]", "[b3]"), paragraph("x"), column("T")},
			"/ h2 / b1 / b2 / b3 x " + marked, "b1 b2 b3"},
		{"the column pasted, then a cell of its own edited", "b1 b2 b3", "T", []*Node{
			placeTable("T", "h1|h2", "a1|[b1]", "a2|[b2x]", "a3|[b3]"), paragraph("x"), placeTable("U", "h2", "[b1]", "[b2]", "[b3]")},
			"/ h1 h2 / a1 [b1] / a2 [b2x] / a3 [b3] x / h2 / b1 / b2 / b3", "b1 b2x b3"},
		{"a new mark on a column", "", "", []*Node{column("T")}, marked, "b1 b2 b3"},
		{"a new mark on a table row", "", "", []*Node{placeTable("T", "h1|h2", "[a1]|[b1]", "a2|b2")}, "/ h1 h2 / [a1] [b1] / a2 b2", "a1 b1"},
		{"a new mark on two paragraphs apart", "", "", []*Node{paragraph("[blue]"), paragraph("x"), paragraph("[blue]")}, "[blue] x blue", "blue"},
		{"a new mark on two paragraphs apart with different words", "", "", []*Node{paragraph("[first]"), paragraph("x"), paragraph("[second]")},
			"[first] x [second]", "first second"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := &Node{Type: "doc", Children: row.nodes}
			place, found := findPlace(t, doc, row.quote, row.block)
			kept := map[MarkRef][]Range{{Type: "proofComment", ID: "c1"}: nil}
			if found {
				kept[MarkRef{Type: "proofComment", ID: "c1"}] = place.Marked()
			}
			after, _ := KeepMarksWithin(doc, kept)
			if drawn := tableLayoutOf(after); drawn != row.after || place.Quote != row.reads {
				t.Errorf("the marks stay on\n\t%s\nand read %q, want\n\t%s\nand %q", drawn, place.Quote, row.after, row.reads)
			}
			if cells := strings.Count(row.after, "["); cells > 1 && max(len(place.Parts), 1)+len(place.Beside) != cells {
				t.Errorf("the place names %d parts and %d beside it, want one for each of the %d marked texts", len(place.Parts), len(place.Beside), cells)
			}
		})
	}
}
