package pmdoc

import (
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestFindPlainMatchesTheTextAloneOverlapsIncluded(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, markdown string) *Node {
		t.Helper()
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return doc
	}

	overlapping := NewQuoteFinder(parse(t, "aaa\n"))
	for _, row := range []struct {
		occurrence int
		want       Range
	}{{0, Range{From: 1, To: 3}}, {1, Range{From: 2, To: 4}}} {
		if got, err := overlapping.FindPlain("aa", new(row.occurrence)); err != nil || got != row.want {
			t.Fatalf("aa occurrence %d in aaa = %v, %v; want %v", row.occurrence, got, err, row.want)
		}
	}
	var ambiguous *ErrTargetAmbiguous
	if _, err := overlapping.FindPlain("aa", nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("aa in aaa with no occurrence = %v, want *ErrTargetAmbiguous naming the two overlapping matches", err)
	}
	var past *ErrQuoteNotFound
	if _, err := overlapping.FindPlain("aa", new(2)); !errors.As(err, &past) || past.Matches != 2 {
		t.Fatalf("aa occurrence 2 in aaa = %v, want *ErrQuoteNotFound counting the two matches", err)
	}
	if _, err := overlapping.FindPlain("aa", new(-1)); !errors.As(err, &past) {
		t.Fatalf("aa occurrence -1 in aaa = %v, want *ErrQuoteNotFound", err)
	}

	twice := NewQuoteFinder(parse(t, "brown X brown\n"))
	if got, err := twice.FindPlain("brown", new(1)); err != nil || got != (Range{From: 1 + text.Units16("brown X "), To: 1 + text.Units16("brown X brown")}) {
		t.Fatalf("brown occurrence 1 = %v, %v; want the second brown", got, err)
	}
	if _, err := twice.FindPlain("brown", nil); !errors.As(err, &ambiguous) {
		t.Fatalf("brown twice with no occurrence = %v, want *ErrTargetAmbiguous", err)
	}
	if got, err := twice.FindPlain("X", nil); err != nil || got != (Range{From: 1 + text.Units16("brown "), To: 1 + text.Units16("brown X")}) {
		t.Fatalf("X, which the text holds once, with no occurrence = %v, %v; want its one match", got, err)
	}

	across := NewQuoteFinder(parse(t, "😀a\n\nb😀\n"))
	for _, row := range []struct {
		name   string
		finder *QuoteFinder
		quote  string
		span   Range
		want   Range
		unique bool
	}{
		{name: "overlapping matches", finder: overlapping, quote: "aa", span: Range{From: 1, To: 4}},
		{name: "first overlap alone", finder: overlapping, quote: "aa", span: Range{From: 1, To: 3}, want: Range{From: 1, To: 3}, unique: true},
		{name: "second overlap alone", finder: overlapping, quote: "aa", span: Range{From: 2, To: 4}, want: Range{From: 2, To: 4}, unique: true},
		{name: "neither overlap fits", finder: overlapping, quote: "aa", span: Range{From: 2, To: 3}},
		{name: "repeat outside the span", finder: twice, quote: "brown", span: Range{From: 9, To: 14}, want: Range{From: 9, To: 14}, unique: true},
		{name: "first UTF16 pair", finder: across, quote: "😀", span: Range{From: 1, To: 4}, want: Range{From: 1, To: 3}, unique: true},
		{name: "second UTF16 pair", finder: across, quote: "😀", span: Range{From: 6, To: 9}, want: Range{From: 7, To: 9}, unique: true},
		{name: "across textblocks", finder: across, quote: "a b", span: Range{From: 3, To: 7}, want: Range{From: 3, To: 7}, unique: true},
		{name: "cross-block start excluded", finder: across, quote: "a b", span: Range{From: 4, To: 7}},
		{name: "cross-block end excluded", finder: across, quote: "a b", span: Range{From: 3, To: 6}},
		{name: "literal heading marker", finder: NewQuoteFinder(parse(t, "\\# Heading words\n")), quote: "# Heading words", span: Range{From: 1, To: 16}, want: Range{From: 1, To: 16}, unique: true},
		{name: "literal Markdown punctuation", finder: NewQuoteFinder(parse(t, "`**bold**`\n")), quote: "**bold**", span: Range{From: 1, To: 9}, want: Range{From: 1, To: 9}, unique: true},
		{name: "synthetic trailing endpoint", finder: NewQuoteFinder(parse(t, "blue # Q![x](u).\n")), quote: "# Q ", span: Range{From: 0, To: 20}},
		{name: "synthetic leading endpoint", finder: NewQuoteFinder(parse(t, "blue ![x](u)# Q.\n")), quote: " # Q", span: Range{From: 0, To: 20}},
		{name: "real trailing space", finder: NewQuoteFinder(parse(t, "blue # Q ![x](u).\n")), quote: "# Q ", span: Range{From: 0, To: 20}, want: Range{From: 6, To: 10}, unique: true},
		{name: "interior image separator", finder: NewQuoteFinder(parse(t, "blue #![x](u)Q.\n")), quote: "# Q", span: Range{From: 0, To: 20}, want: Range{From: 6, To: 9}, unique: true},
		{name: "empty quote", finder: twice, span: Range{From: 1, To: 14}},
		{name: "missing quote", finder: twice, quote: "absent", span: Range{From: 1, To: 14}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, unique, err := row.finder.FindPlainIn(row.quote, row.span)
			if err != nil || unique != row.unique || got != row.want {
				t.Fatalf("FindPlainIn(%q, %v) = %v, %t, %v; want %v, %t, nil", row.quote, row.span, got, unique, err, row.want, row.unique)
			}
		})
	}
	if got, unique, err := NewQuoteFinder(nil).FindPlainIn("x", Range{}); !errors.Is(err, ErrSchema) || unique || got != (Range{}) {
		t.Fatalf("FindPlainIn on no document = %v, %t, %v; want zero range, false, ErrSchema", got, unique, err)
	}

	for _, row := range []struct {
		name, markdown, plain, marked string
		want                          Range
	}{
		{"bold words", "Ship **bold words** now.\n", "bold words", "**bold words**", Range{From: 6, To: 16}},
		{"a heading", "# Heading words\n", "Heading words", "# Heading words", Range{From: 1, To: 14}},
		{"white space the text does not hold", "alpha beta\n", "alpha beta", "alpha   beta", Range{From: 1, To: 11}},
		{"a link", "Read [the guide](https://example.com).\n", "the guide", "[the guide](https://example.com)", Range{From: 6, To: 15}},
		{"a character reference", "salt &amp; pepper\n", "salt & pepper", "salt &amp; pepper", Range{From: 1, To: 14}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := parse(t, row.markdown)
			finder := NewQuoteFinder(doc)
			if _, err := finder.FindPlain(row.plain, nil); err != nil {
				t.Fatalf("the plain text %q of %q: %v", row.plain, row.markdown, err)
			}
			var missing *ErrQuoteNotFound
			if _, err := finder.FindPlain(row.marked, nil); !errors.As(err, &missing) || missing.Matches != 0 {
				t.Fatalf("%q in %q = %v, want *ErrQuoteNotFound: its characters are not the text's", row.marked, row.markdown, err)
			}
			span := Range{From: 0, To: Size(doc)}
			if got, unique, err := finder.FindPlainIn(row.plain, span); err != nil || !unique || got != row.want {
				t.Fatalf("FindPlainIn(%q, %v) = %v, %t, %v; want %v, true, nil", row.plain, span, got, unique, err, row.want)
			}
			if got, unique, err := finder.FindPlainIn(row.marked, span); err != nil || unique || got != (Range{}) {
				t.Fatalf("FindPlainIn(%q, %v) = %v, %t, %v; want no literal match", row.marked, span, got, unique, err)
			}
			if _, err := FindQuote(doc, row.marked, nil, nil); err != nil {
				t.Fatalf("control: Find reads %q in %q as the text it stands for: %v", row.marked, row.markdown, err)
			}
		})
	}
}

func TestFindPlainOverReturnsTheOnlyMatchThatHoldsAPiece(t *testing.T) {
	t.Parallel()
	const start = 1
	for _, row := range []struct {
		name, text, quote string
		pieces, want      []Range
	}{
		{name: "its first word", text: "x beta gamma x", quote: "beta gamma", pieces: []Range{{2, 6}}, want: []Range{{2, 12}}},
		{name: "its last word", text: "x beta gamma x", quote: "beta gamma", pieces: []Range{{7, 12}}, want: []Range{{2, 12}}},
		{name: "both its words", text: "x beta gamma x", quote: "beta gamma", pieces: []Range{{2, 6}, {7, 12}}, want: []Range{{2, 12}}},
		{name: "a piece that passes its end", text: "x beta gamma x", quote: "beta gamma", pieces: []Range{{7, 14}}},
		{name: "a piece beside it", text: "x beta gamma x", quote: "beta gamma", pieces: []Range{{0, 1}}},
		{name: "the last of three words, two of them the quote", text: "ha ha ha", quote: "ha ha", pieces: []Range{{6, 8}}, want: []Range{{3, 8}}},
		{name: "the middle of three words, in two matches", text: "ha ha ha", quote: "ha ha", pieces: []Range{{3, 5}}},
		{name: "the middle and the last", text: "ha ha ha", quote: "ha ha", pieces: []Range{{3, 5}, {6, 8}}, want: []Range{{3, 8}}},
		{name: "pieces of two matches far apart", text: "go on, and then at last go on", quote: "go on", pieces: []Range{{0, 2}, {27, 29}},
			want: []Range{{0, 5}, {24, 29}}},
		{name: "no quote", text: "x beta", pieces: []Range{{2, 6}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: row.text}}}}}
			shifted := func(ranges []Range) []Range {
				moved := make([]Range, 0, len(ranges))
				for _, r := range ranges {
					moved = append(moved, Range{From: r.From + start, To: r.To + start})
				}
				return moved
			}
			got, err := NewQuoteFinder(doc).FindPlainOver(row.quote, shifted(row.pieces))
			if err != nil || !slices.Equal(got, shifted(row.want)) {
				t.Fatalf("FindPlainOver(%q, %v) in %q = %v, %v; want %v, nil", row.quote, row.pieces, row.text, got, err, shifted(row.want))
			}
		})
	}
}
