package pmdoc

import (
	"cmp"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// findNear returns the only match of quote, or the one nearest to near where there are several.
func findNear(finder *QuoteFinder, quote string, near int) (Range, error) {
	found, err := finder.Find(quote, nil)
	if !errors.As(err, new(*ErrTargetAmbiguous)) {
		return found, err
	}
	matches, err := finder.Matches(quote)
	if err != nil {
		return Range{}, err
	}
	return slices.MinFunc(matches, func(left, right Range) int {
		return cmp.Or(max(left.From-near, near-left.From)-max(right.From-near, near-right.From), left.From-right.From)
	}), nil
}

func TestFindQuoteDisambiguatesByOccurrenceAndNearest(t *testing.T) {
	t.Parallel()
	doc, err := Parse("brown X brown Y brown\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FindQuote(doc, "brown", nil); !errors.As(err, new(*ErrTargetAmbiguous)) {
		t.Fatalf("want ambiguity, got %v", err)
	}

	one := 1
	rangeAtOccurrence, err := FindQuote(doc, "brown", &one)
	if err != nil || rangeAtOccurrence.From != 1+text.Units16("brown X ") {
		t.Fatalf("occurrence 1: %v %v", rangeAtOccurrence, err)
	}

	near := 1 + text.Units16("brown X brown Y b")
	rangeNearHint, err := findNear(NewQuoteFinder(doc), "brown", near)
	if err != nil || rangeNearHint.From != 1+text.Units16("brown X brown Y ") {
		t.Fatalf("nearest: %v %v", rangeNearHint, err)
	}
	if _, err := FindQuote(doc, "purple", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("want not found, got %v", err)
	}

	normalized, err := Parse("the quick\nbrown fox\n")
	if err != nil {
		t.Fatal(err)
	}
	normalizedRange, err := FindQuote(normalized, "quick brown", nil)
	if err != nil || normalizedRange != (Range{From: 5, To: 16}) {
		t.Fatalf("normalized whitespace range = %v, %v", normalizedRange, err)
	}
}

func TestBlockQuoteRangeUsesTheBlockAndUTF16Offsets(t *testing.T) {
	t.Parallel()
	doc, err := Parse("ledger\n\n📒 ledger\n")
	if err != nil {
		t.Fatal(err)
	}
	doc.Children[0].Attrs.BlockID = Some("first")
	doc.Children[1].Attrs.BlockID = Some("second")
	valid, err := ValidateDocument(doc, "test block quote")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := valid.BlockQuoteRange("second", 3, 9, "ledger"); err != nil || got != (Range{From: 12, To: 18}) {
		t.Fatalf("second block's ledger = %v, %v, want {12 18}", got, err)
	}
	if _, err := valid.BlockQuoteRange("second", 2, 8, "ledger"); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("a quote at different offsets returned %v", err)
	}
	if _, err := valid.BlockQuoteRange("removed", 0, 6, "ledger"); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("a quote in a missing block returned %v", err)
	}
}

func TestFindQuoteStripsInlineMarkdownFromQuote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		markdown string
		quote    string
		want     Range
	}{
		{
			name:     "inline code",
			markdown: "Use `config` with care.\n",
			quote:    "Use `config`",
			want:     Range{From: 1, To: 11},
		},
		{
			name:     "strong emphasis",
			markdown: "A **bold** statement.\n",
			quote:    "**bold**",
			want:     Range{From: 3, To: 7},
		},
		{
			name:     "underscore emphasis",
			markdown: "A __quiet__ statement.\n",
			quote:    "__quiet__",
			want:     Range{From: 3, To: 8},
		},
		{
			name:     "link",
			markdown: "Read [the guide](https://example.com).\n",
			quote:    "Read [the guide](https://example.com)",
			want:     Range{From: 1, To: 15},
		},
		{
			name:     "autolink",
			markdown: "See <https://example.com>.\n",
			quote:    "See <https://example.com>",
			want:     Range{From: 1, To: 24},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			got, err := FindQuote(doc, test.quote, nil)
			if err != nil {
				t.Fatalf("FindQuote(%q) = %v", test.quote, err)
			}
			if got != test.want {
				t.Fatalf("FindQuote(%q) = %v, want %v", test.quote, got, test.want)
			}
		})
	}
}

func TestFindQuoteDoesNotStripLiteralMarkdownCharacters(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		quote    string
	}{
		{name: "intraword underscore", markdown: "snakecase\n", quote: "snake_case"},
		{name: "URL underscore", markdown: "https://x/ab\n", quote: "https://x/a_b"},
		{name: "code block", markdown: "```text\ncode\n```\n", quote: "`code`"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := FindQuote(doc, test.quote, nil); !errors.Is(err, ErrTargetNotFound) {
				t.Fatalf("FindQuote(%q) = %v, want ErrTargetNotFound", test.quote, err)
			}
		})
	}
}

func TestFindQuoteMissNamesThreeNearestBlocksInOrder(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Closest rendered block.\n\nA distant block.\n\nClosest but later.\n\nClose enough.\n\nZebra.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = FindQuote(doc, "Closest unmatched quote", nil)
	if !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("FindQuote miss = %v, want ErrTargetNotFound", err)
	}
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) {
		t.Fatalf("FindQuote miss = %T, want *ErrQuoteNotFound", err)
	}
	want := []string{"Closest rendered block.", "Closest but later.", "Close enough."}
	if !reflect.DeepEqual(missing.Nearest, want) {
		t.Fatalf("nearest = %q, want %q", missing.Nearest, want)
	}
}

func TestFindQuoteMissWithOneBlockNamesOne(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Only block.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = FindQuote(doc, "missing", nil)
	var missing *ErrQuoteNotFound
	if !errors.As(err, &missing) {
		t.Fatalf("FindQuote miss = %v, want *ErrQuoteNotFound", err)
	}
	if want := []string{"Only block."}; !reflect.DeepEqual(missing.Nearest, want) {
		t.Fatalf("nearest = %q, want %q", missing.Nearest, want)
	}
}

func TestFindQuoteMatchesHeadingWrittenWithATXMarker(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Decisions needed\n\nDecisions needed\n\n## Decisions needed\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FindQuote(doc, "Decisions needed", nil); !errors.As(err, new(*ErrTargetAmbiguous)) {
		t.Fatalf("bare text matches the paragraph and both headings: err = %v, want ErrTargetAmbiguous", err)
	}
	var ambiguous *ErrTargetAmbiguous
	_, err = FindQuote(doc, "# Decisions needed", nil)
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("# quote matches only the two headings: err = %v", err)
	}
	occurrence := 1
	second, err := FindQuote(doc, "## Decisions needed", &occurrence)
	if err != nil {
		t.Fatalf("FindQuote(## heading, occurrence 1) = %v", err)
	}
	heading, err := FindHeading(doc, "Decisions needed", &occurrence)
	if err != nil {
		t.Fatal(err)
	}
	if second.From != heading.From+1 || second.To != heading.To-1 {
		t.Fatalf("heading quote = %+v, want the text range inside heading %+v", second, heading)
	}
	if _, err := FindQuote(doc, "#Decisions needed", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("a # without a space is not a heading marker: err = %v, want ErrTargetNotFound", err)
	}
	if _, err := FindQuote(doc, "# ", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("an empty heading quote matches nothing: err = %v, want ErrTargetNotFound", err)
	}
}

func TestFindQuoteHeadingMarkerToleratesInlineMarkdownAndWhitespace(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Use `config` with care\n\nUse config with care in the body.\n")
	if err != nil {
		t.Fatal(err)
	}
	heading, err := FindHeading(doc, "Use config with care", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, quote := range []string{"# Use `config` with care", "#  Use  config   with care", "## Use config with care"} {
		got, err := FindQuote(doc, quote, nil)
		if err != nil {
			t.Fatalf("FindQuote(%q) = %v", quote, err)
		}
		if got.From != heading.From+1 || got.To != heading.To-1 {
			t.Fatalf("FindQuote(%q) = %+v, want the heading text range inside %+v", quote, got, heading)
		}
	}
}

func TestFindQuoteHeadingMarkerMatchesWholeTitlesOnly(t *testing.T) {
	backLinks := "# Back-links in issue specs\n\nA spec links back to its issue.\n\n## Back-link\n\nEach issue lists its specs.\n"
	heading := func(level int, value string) *Node {
		return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(float64(level))}}, Children: []*Node{{Type: "text", Text: value}}}
	}
	for _, test := range []struct {
		name, markdown   string
		doc              *Node
		quote            string
		heading, matches int
	}{
		{name: "the whole title of the shorter heading", markdown: backLinks, quote: "## Back-link", heading: 1},
		{name: "the whole title under a marker of another level", markdown: backLinks, quote: "# Back-link", heading: 1},
		{name: "the start of the longer heading's title", markdown: backLinks, quote: "# Back-links", heading: -1},
		{name: "the end of the longer heading's title", markdown: backLinks, quote: "# issue specs", heading: -1},
		{name: "a paragraph's text", markdown: backLinks, quote: "## Each issue lists its specs.", heading: -1},
		{name: "two headings of one title at one level", markdown: "## Back-link\n\nText.\n\n## Back-link\n", quote: "## Back-link", matches: 2},
		{name: "two headings of one title at two levels", markdown: "# Back-link\n\nText.\n\n## Back-link\n", quote: "## Back-link", matches: 2},
		{
			name:     "a whole title matched with its whitespace normalized beside part of a title matched exactly",
			markdown: "# Design notes here\n\n## Design  notes\n", quote: "## Design notes", heading: 1,
		},
		{
			name:  "a title between whitespace at the heading's edges",
			doc:   &Node{Type: "doc", Children: []*Node{heading(2, "Back-link list"), heading(2, " Back-link ")}},
			quote: "## Back-link", heading: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := test.doc
			if doc == nil {
				var err error
				if doc, err = Parse(test.markdown); err != nil {
					t.Fatal(err)
				}
			}
			titles := headingTitles(doc)
			got, err := FindQuote(doc, test.quote, nil)
			switch {
			case test.matches > 0:
				var ambiguous *ErrTargetAmbiguous
				if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != test.matches {
					t.Fatalf("FindQuote(%q) = %v, %v; want %d headings", test.quote, got, err, test.matches)
				}
				for index, candidate := range ambiguous.Candidates {
					if candidate.Range != titles[index] {
						t.Fatalf("candidate %d = %v, want heading %d's title %v", index, candidate.Range, index, titles[index])
					}
				}
			case test.heading < 0:
				if !errors.Is(err, ErrTargetNotFound) {
					t.Fatalf("FindQuote(%q) = %v, %v; want ErrTargetNotFound", test.quote, got, err)
				}
			default:
				if err != nil || got != titles[test.heading] {
					t.Fatalf("FindQuote(%q) = %v, %v; want heading %d's title %v", test.quote, got, err, test.heading, titles[test.heading])
				}
			}
		})
	}
}

func headingTitles(doc *Node) []Range {
	var titles []Range
	pos := 0
	for _, child := range doc.Children {
		end := pos + nodeSize(child)
		if child.Type == "heading" {
			title := TextContent(child)
			leading := text.Units16(title) - text.Units16(strings.TrimLeftFunc(title, unicode.IsSpace))
			trailing := text.Units16(title) - text.Units16(strings.TrimRightFunc(title, unicode.IsSpace))
			titles = append(titles, Range{From: pos + 1 + leading, To: end - 1 - trailing})
		}
		pos = end
	}
	return titles
}

func TestFindHeadingMatchesTitleAcrossLevels(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# A\n\ntext\n\n## A\n\n# B\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FindHeading(doc, "A", nil); !errors.As(err, new(*ErrTargetAmbiguous)) {
		t.Fatalf("two headings titled A: err = %v, want ErrTargetAmbiguous", err)
	}
	one := 1
	r, err := FindHeading(doc, "A", &one)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Range{From: 9, To: 12}) {
		t.Fatalf("second A = %v, want [9,12)", r)
	}
	if r, err := FindHeading(doc, "B", nil); err != nil || r != (Range{From: 12, To: 15}) {
		t.Fatalf("B = %v %v", r, err)
	}
	if _, err := FindHeading(doc, "text", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("paragraph text is not a heading: %v", err)
	}
	if got := Size(doc); got != 15 {
		t.Fatalf("Size = %d, want 15", got)
	}
}

func TestTheMarkersThatAQuoteNamesComeOffATextOfOneLine(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, quote, text, want string }{
		{name: "two markers", markdown: "- 1. a\n", quote: "- 1. a", text: "- 1. b", want: "b"},
		{name: "the item's own marker alone", markdown: "- a\n", quote: "- a", text: "- b", want: "b"},
		{name: "a quote's second paragraph", markdown: "- > x\n  >\n  > a\n", quote: "> a", text: "> b", want: "b"},
		{name: "two lines of a quote", markdown: "> a\n> c\n", quote: "> a\n> c", text: "> b", want: "b"},
		{name: "a line feed at the end", markdown: "> a\n", quote: "> a", text: "> b\n\n", want: "b"},
		{name: "a carriage return at the end", markdown: "> a\n", quote: "> a", text: "> b\r", want: "b"},
		{name: "a space at the end", markdown: "> a\n", quote: "> a", text: "> b ", want: "b "},
		{name: "three spaces behind a quote's marker", markdown: "> a\n", quote: "> a", text: ">    b", want: "b"},
		{name: "a tab for an item's space", markdown: "- 1. a\n", quote: "- 1. a", text: "-\t1.\tb", want: "b"},
		{name: "as many markers as a document may nest", markdown: "- - a\n", quote: "- - a", text: strings.Repeat("- ", 50) + "b", want: strings.Repeat("- ", 48) + "b"},

		{name: "a second line", markdown: "> a\n", quote: "> a", text: "> b\n> c", want: "> b\n> c"},
		{name: "a carriage return", markdown: "> a\n", quote: "> a", text: "> b\r> c", want: "> b\r> c"},
		{name: "a second line of spaces", markdown: "> a\n", quote: "> a", text: "> b\n  ", want: "> b\n  "},
		{name: "a byte order mark", markdown: "> a\n", quote: "> a", text: "\ufeff> b", want: "\ufeff> b"},
		{name: "a byte order mark in the quote", markdown: "> a\n", quote: "\ufeff> a", text: "> b", want: "> b"},
		{name: "a tab behind a quote's marker", markdown: "> a\n", quote: "> a", text: "> \tb", want: "> \tb"},
		{name: "code behind a quote's marker", markdown: "> a\n", quote: "> a", text: ">     b", want: ">     b"},
		{name: "code in the quote", markdown: "> a\n", quote: ">     a", text: "> b", want: "> b"},
		{name: "a rule of hyphens", markdown: "- - a\n", quote: "- - a", text: "- - -", want: "- - -"},
		{name: "a rule of stars", markdown: "- - a\n", quote: "- - a", text: "* * *  ", want: "* * *  "},
		{name: "a rule of four hyphens", markdown: "- a\n", quote: "- a", text: "- ---", want: "- ---"},
		{name: "a rule in a quote", markdown: "> - a\n", quote: "> - a", text: "> - - -", want: "> - - -"},
		{name: "a rule behind a marker", markdown: "- a\n", quote: "- a", text: "- ***", want: "***"},
		{name: "a rule of hyphens as the quote", markdown: "- - a\n", quote: "- - -", text: "- - b", want: "- - b"},
		{name: "a rule of stars as the quote", markdown: "- - a\n", quote: "* * *  ", text: "- - b", want: "- - b"},
		{name: "a rule of four hyphens as the quote", markdown: "- a\n", quote: "- ---", text: "- b", want: "- b"},
		{name: "one marker more than a document may nest", markdown: "- - a\n", quote: "- - a", text: strings.Repeat("- ", 50) + "> b", want: strings.Repeat("- ", 50) + "> b"},
		{name: "one marker more in the quote", markdown: "- - a\n", quote: strings.Repeat("- ", 50) + "> a", text: "- - b", want: "- - b"},
		{name: "an item's second paragraph", markdown: "- 1. x\n\n     a\n", quote: "- 1. a", text: "- 1. b", want: "- 1. b"},
		{name: "the text of a callout in an item", markdown: "- :::callout{#c1 kind=\"note\" title=\"T\"}\n  a\n  :::\n", quote: "- a", text: "- b", want: "- b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if taken := textblockOf(t, doc, "a").WithoutNamedMarkers(test.quote, test.text); taken.Text != test.want || (taken.Count > 0) != (test.want != test.text) {
				t.Fatalf("%q without the markers of %q = %+v, want %q", test.text, test.quote, taken, test.want)
			}
		})
	}
}

func textblockOf(t *testing.T, doc *Node, quote string) TextblockAt {
	t.Helper()
	found, err := FindQuote(doc, quote, nil)
	if err != nil {
		t.Fatal(err)
	}
	at, ok := ContainingTextblock(doc, found.From)
	if !ok {
		t.Fatalf("no textblock holds %q", quote)
	}
	return at
}

func TestListMarksAndFindMarkAttrs(t *testing.T) {
	t.Parallel()
	doc, err := FromJSON(fixtureNamed(t, "marks").PMJSON)
	if err != nil {
		t.Fatal(err)
	}
	want := []Marked{
		{MarkRef: MarkRef{"proofComment", "c1"}, By: "user:sami"},
		{MarkRef: MarkRef{"dispatchAsk", "a1"}, By: "session:01a0"},
		{MarkRef: MarkRef{"proofSuggestion", "s1"}, By: "session:01a0"},
	}
	if got := ListMarks(doc); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListMarks = %v, want %v", got, want)
	}
	attrs, ok := FindMarkAttrs(doc, "proofSuggestion", "s1")
	if !ok || attrsOf[SuggestionMarkAttrs](attrs.Core).Kind.Value() != "replace" || attrs.By().Value() != "session:01a0" {
		t.Fatalf("FindMarkAttrs = %v %v", attrs, ok)
	}
	if _, ok := FindMarkAttrs(doc, "proofComment", "nope"); ok {
		t.Fatal("unknown id must not resolve")
	}
}

func TestMarkRangeThenFindMark(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	want, err := Parse("The quick brown fox.\n")
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, want)
	})
	if err != nil {
		t.Fatal(err)
	}

	rangeBrown, err := FindQuote(want, "brown", nil)
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = MarkRange(txn, frag, rangeBrown, Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("a1"), By: Some("session:x")}}})
	})
	if err != nil {
		t.Fatal(err)
	}

	tree, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	got, quote, ok := FindMark(tree, "dispatchAsk", "a1")
	if !ok || quote != "brown" || got != rangeBrown {
		t.Fatalf("FindMark = %v %q %v", got, quote, ok)
	}

	doc.Transact(func(txn *crdt.Transaction) {
		err = Unmark(txn, frag, "dispatchAsk", "a1")
	})
	if err != nil {
		t.Fatal(err)
	}
	tree, err = Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := FindMark(tree, "dispatchAsk", "a1"); ok {
		t.Fatal("mark still present after Unmark")
	}
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "The quick brown fox.\n" {
		t.Fatalf("text changed by marking: %q", markdown)
	}
}

func TestFindMarkSpansTextblocks(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	tree, err := Parse("one\n\ntwo\n")
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, fragment, tree)
	})
	if err != nil {
		t.Fatal(err)
	}
	range_, err := FindQuote(tree, "one two", nil)
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = MarkRange(txn, fragment, range_, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:alice")}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	marked, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	got, quote, found := FindMark(marked, "proofComment", "c1")
	if !found || quote != "one two" || got != range_ {
		t.Fatalf("FindMark = %v %q %t, want %v %q true", got, quote, found, range_, "one two")
	}
}

func TestFindMarkReadsEachOfTwoMarksOfOneTypeOnOneRun(t *testing.T) {
	t.Parallel()
	bob := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}
	alice := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c2"), By: Some("user:alice")}}}
	for name, shared := range map[string][]Mark{"bob first": {bob, alice}, "alice first": {alice, bob}} {
		t.Run(name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "quick ", Marks: []Mark{bob}},
				{Type: "text", Text: "brown", Marks: shared},
				{Type: "text", Text: " fox", Marks: []Mark{alice}},
			}}}}
			if got, quote, ok := FindMark(doc, "proofComment", "c1"); !ok || quote != "quick brown" || got != (Range{From: 1, To: 12}) {
				t.Fatalf("FindMark(c1) = %v %q %t, want {1 12} \"quick brown\" true", got, quote, ok)
			}
			if got, quote, ok := FindMark(doc, "proofComment", "c2"); !ok || quote != "brown fox" || got != (Range{From: 7, To: 16}) {
				t.Fatalf("FindMark(c2) = %v %q %t, want {7 16} \"brown fox\" true", got, quote, ok)
			}
			if attrs, ok := FindMarkAttrs(doc, "proofComment", "c2"); !ok || attrs.By().Value() != "user:alice" {
				t.Fatalf("FindMarkAttrs(c2) = %v %t, want Alice's", attrs, ok)
			}
			covering, spans := MarksCovering(doc, Range{From: 7, To: 12})
			if len(covering) != 2 || !containsSameMark(covering, bob) || !containsSameMark(covering, alice) || len(spans) != 0 {
				t.Fatalf("MarksCovering(brown) = %v, %v, want both comments and no span", covering, spans)
			}
			bobsRef := Marked{MarkRef: MarkRef{Type: "proofComment", ID: "c1"}, By: "user:bob"}
			alicesRef := Marked{MarkRef: MarkRef{Type: "proofComment", ID: "c2"}, By: "user:alice"}
			if refs := ListMarks(doc); !reflect.DeepEqual(refs, []Marked{bobsRef, alicesRef}) &&
				!reflect.DeepEqual(refs, []Marked{alicesRef, bobsRef}) {
				t.Fatalf("ListMarks = %v, want each comment once with its author", refs)
			}
		})
	}
}

func TestMarkRangeKeepsAnotherMarkOfTheTypeOnTheSameText(t *testing.T) {
	t.Parallel()
	for _, markType := range []string{"proofComment", "proofSuggestion", "dispatchAsk"} {
		t.Run(markType, func(t *testing.T) {
			first := Mark{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "user:bob"}, false)}
			second := Mark{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m2", "by": "user:alice"}, false)}
			marked := func(t *testing.T) (*crdt.Doc, *crdt.YXmlFragment) {
				t.Helper()
				doc := crdt.New()
				frag := doc.GetXmlFragment("prosemirror")
				tree, err := Parse("The quick brown fox\n")
				if err != nil {
					t.Fatal(err)
				}
				doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, frag, tree) })
				if err != nil {
					t.Fatal(err)
				}
				for _, step := range []struct {
					quote string
					mark  Mark
				}{{"quick brown", first}, {"brown", second}} {
					r, err := FindQuote(tree, step.quote, nil)
					if err != nil {
						t.Fatal(err)
					}
					doc.Transact(func(txn *crdt.Transaction) { err = MarkRange(txn, frag, r, step.mark) })
					if err != nil {
						t.Fatal(err)
					}
				}
				return doc, frag
			}
			quoteOf := func(t *testing.T, frag *crdt.YXmlFragment, id string) (string, bool) {
				t.Helper()
				tree, err := Read(frag)
				if err != nil {
					t.Fatal(err)
				}
				_, quote, ok := FindMark(tree, markType, id)
				return quote, ok
			}

			_, frag := marked(t)
			if quote, ok := quoteOf(t, frag, "m1"); !ok || quote != "quick brown" {
				t.Fatalf("first mark reads %q %t, want \"quick brown\"", quote, ok)
			}
			if quote, ok := quoteOf(t, frag, "m2"); !ok || quote != "brown" {
				t.Fatalf("second mark reads %q %t, want \"brown\"", quote, ok)
			}
			var brownKeys []string
			spans, err := yTextRanges(frag)
			if err != nil {
				t.Fatal(err)
			}
			for _, span := range spans {
				operations, err := yTextDeltaInTransaction(span.text)
				if err != nil {
					t.Fatal(err)
				}
				for _, operation := range operations {
					if operation.Insert == "brown" {
						for key := range operation.Attributes {
							brownKeys = append(brownKeys, key)
						}
					}
				}
			}
			if len(brownKeys) != 2 || brownKeys[0] == brownKeys[1] || yattrToMarkName(brownKeys[0]) != markType || yattrToMarkName(brownKeys[1]) != markType {
				t.Fatalf("the shared run's Y attribute keys = %v, want two distinct keys that both read as %s", brownKeys, markType)
			}

			for _, removed := range []struct{ id, keptID, keptQuote string }{{"m1", "m2", "brown"}, {"m2", "m1", "quick brown"}} {
				doc, frag := marked(t)
				doc.Transact(func(txn *crdt.Transaction) { err = Unmark(txn, frag, markType, removed.id) })
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := quoteOf(t, frag, removed.id); ok {
					t.Fatalf("Unmark(%s) left it in the document", removed.id)
				}
				if quote, ok := quoteOf(t, frag, removed.keptID); !ok || quote != removed.keptQuote {
					t.Fatalf("after Unmark(%s), %s reads %q %t, want %q", removed.id, removed.keptID, quote, ok, removed.keptQuote)
				}
			}
		})
	}
}

func TestSpliceInlineKeepsNeighbourMarks(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Keep **this** and change that.\n")
	if err != nil {
		t.Fatal(err)
	}
	rangeChange, err := FindQuote(doc, "change that", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("*alter* those")
	if err != nil {
		t.Fatal(err)
	}
	out, err := splice(doc, rangeChange, with)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(out)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "Keep **this** and *alter* those.\n" {
		t.Fatalf("md = %q", markdown)
	}
}

func TestSpliceAcrossBlocksReplacesBlocks(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Title\n\nOne.\n\nTwo.\n\nThree.\n")
	if err != nil {
		t.Fatal(err)
	}
	from, err := FindQuote(doc, "One.", nil)
	if err != nil {
		t.Fatal(err)
	}
	to, err := FindQuote(doc, "Two.", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("- a\n- b\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := splice(doc, Range{From: from.From, To: to.To}, with)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(out)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "# Title\n\n- a\n- b\n\nThree.\n" {
		t.Fatalf("md = %q", markdown)
	}
}

func TestSpliceNestedTextblocks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		markdown string
		quote    string
		want     string
	}{
		{
			name:     "list item",
			markdown: "- one\n- two\n",
			quote:    "one",
			want:     "- uno\n- two\n",
		},
		{
			name:     "nested list item",
			markdown: "- outer\n  - one\n  - two\n",
			quote:    "one",
			want:     "- outer\n  - uno\n  - two\n",
		},
		{
			name:     "blockquote paragraph",
			markdown: "> one\n>\n> two\n",
			quote:    "one",
			want:     "> uno\n>\n> two\n",
		},
		{
			name:     "table cell",
			markdown: "| one |\n| :--- |\n| two |\n",
			quote:    "one",
			want:     "| uno |\n| :--- |\n| two |\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			r, err := FindQuote(doc, test.quote, nil)
			if err != nil {
				t.Fatal(err)
			}
			with, err := Parse("uno\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := splice(doc, r, with)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := Render(got)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Splice() = %q, want %q", markdown, test.want)
			}
		})
	}
}

func TestSpliceCrossListItemsReplacesOnlySelectedItems(t *testing.T) {
	t.Parallel()
	doc, err := Parse("- one\n- two\n- three\n")
	if err != nil {
		t.Fatal(err)
	}
	from, err := FindQuote(doc, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	to, err := FindQuote(doc, "two", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("- uno\n- dos\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := splice(doc, Range{From: from.From, To: to.To}, with)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "- uno\n- dos\n- three\n" {
		t.Fatalf("Splice() = %q", markdown)
	}
}

func TestSpliceAcrossTextblocksKeepsPartialBoundaries(t *testing.T) {
	t.Parallel()
	doc, err := Parse("a b c\n\nd e f\n")
	if err != nil {
		t.Fatal(err)
	}
	from, err := FindQuote(doc, "b c", nil)
	if err != nil {
		t.Fatal(err)
	}
	to, err := FindQuote(doc, "d e", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("X\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := splice(doc, Range{From: from.From, To: to.To}, with)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "a X f\n" {
		t.Fatalf("Splice() = %q, want %q", markdown, "a X f\n")
	}
}

func spliceRange(t *testing.T, doc *Node, fx spliceFixture) Range {
	t.Helper()
	if fx.Point == "" {
		from, err := FindQuote(doc, fx.From, nil)
		if err != nil {
			t.Fatal(err)
		}
		to, err := FindQuote(doc, fx.To, nil)
		if err != nil {
			t.Fatal(err)
		}
		return Range{From: from.From, To: to.To}
	}
	var pos int
	switch fx.Point {
	case "doc-start":
		pos = 0
	case "doc-end":
		pos = Size(doc)
	default:
		at, err := FindQuote(doc, fx.At, nil)
		if err != nil {
			t.Fatal(err)
		}
		block := textblockContaining(doc, at.From)
		if block.To == 0 {
			t.Fatalf("point %q is not in a textblock", fx.Point)
		}
		switch fx.Point {
		case "after":
			pos = at.To
		case "before":
			pos = at.From
		case "after-textblock":
			pos = block.To
		case "before-textblock":
			pos = block.From
		default:
			t.Fatalf("unknown point %q", fx.Point)
		}
	}
	return Range{From: pos, To: pos}
}

func textblockContaining(doc *Node, position int) Range {
	var block Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) && pos+1 <= position && position <= end-1 {
			block = Range{From: pos, To: end}
			return false
		}
		return true
	})
	return block
}

func TestSpliceMatchesEngineReplaceRange(t *testing.T) {
	installCounterBlockIDs(t)
	for _, fx := range loadSpliceFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc, err := Parse(fx.Markdown)
			if err != nil {
				t.Fatal(err)
			}
			r := spliceRange(t, doc, fx)
			with, err := Parse(fx.Replacement)
			if err != nil {
				t.Fatal(err)
			}
			got, err := splice(doc, r, with)
			if err != nil {
				t.Fatal(err)
			}
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Splice() differs from engine replaceRange\n got: %s\nwant: %s", actual, fx.PMJSON)
			}
		})
	}
}

func TestSpliceBlockReplacementDoesNotFlattenIntoParagraph(t *testing.T) {
	t.Parallel()
	doc, err := Parse("a b c\n")
	if err != nil {
		t.Fatal(err)
	}
	r, err := FindQuote(doc, "b", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("```\ncode\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := splice(doc, r, with)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Children) != 3 || got.Children[0].Type != "paragraph" || got.Children[1].Type != "code_block" || got.Children[2].Type != "paragraph" {
		t.Fatalf("Splice() blocks = %#v, want paragraph/code_block/paragraph", got.Children)
	}
	if got.Children[0].Children[0].Text != "a " || got.Children[1].Children[0].Text != "code" || got.Children[2].Children[0].Text != " c" {
		t.Fatalf("Splice() did not preserve paragraph boundaries: %#v", got.Children)
	}
}

func TestSpliceDoesNotJoinTextblocksWithDifferentAttrs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		markdown string
		from     string
		to       string
		want     []string
	}{
		{
			name:     "heading levels",
			markdown: "# a b\n\n## c d\n",
			from:     "b",
			to:       "c",
			want:     []string{"heading", "paragraph", "heading"},
		},
		{
			name:     "code languages",
			markdown: "```go\na b\n```\n\n```js\nc d\n```\n",
			from:     "b",
			to:       "c",
			want:     []string{"code_block", "paragraph", "code_block"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			from, err := FindQuote(doc, test.from, nil)
			if err != nil {
				t.Fatal(err)
			}
			to, err := FindQuote(doc, test.to, nil)
			if err != nil {
				t.Fatal(err)
			}
			with, err := Parse("X\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := splice(doc, Range{From: from.From, To: to.To}, with)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Children) != len(test.want) {
				t.Fatalf("Splice() has %d blocks, want %d", len(got.Children), len(test.want))
			}
			for index, nodeType := range test.want {
				if got.Children[index].Type != nodeType {
					t.Fatalf("Splice() block %d = %q, want %q", index, got.Children[index].Type, nodeType)
				}
			}
		})
	}
}

func TestSpliceAtBlockBoundariesAndDeletes(t *testing.T) {
	t.Parallel()
	doc, err := Parse("One.\n\nTwo.\n")
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("Replacement.\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := splice(doc, Range{From: 0, To: 6}, with)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "Replacement.\n\nTwo.\n" {
		t.Fatalf("Splice(block boundary) = %q", markdown)
	}

	empty, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	got, err = splice(doc, Range{From: 0, To: 6}, empty)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err = Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "Two.\n" {
		t.Fatalf("Splice(delete block) = %q", markdown)
	}

	only, err := Parse("One.\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err = splice(only, Range{From: 0, To: 6}, empty)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(empty) {
		t.Fatalf("Splice(delete all blocks) = %#v, want one empty paragraph", got)
	}
}

func TestMarkRangeSupportsCodeBlocksAndMultipleBlocks(t *testing.T) {
	t.Parallel()
	doc, err := Parse("```\ncode\n```\n\none\n\ntwo\n")
	if err != nil {
		t.Fatal(err)
	}

	state := crdt.New()
	frag := state.GetXmlFragment("prosemirror")
	state.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, doc)
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err := FindQuote(doc, "code", nil)
	if err != nil {
		t.Fatal(err)
	}
	state.Transact(func(txn *crdt.Transaction) {
		err = MarkRange(txn, frag, code, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("code"), By: Some("session:x")}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	one, err := FindQuote(doc, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	two, err := FindQuote(doc, "two", nil)
	if err != nil {
		t.Fatal(err)
	}
	state.Transact(func(txn *crdt.Transaction) {
		err = MarkRange(txn, frag, Range{From: one.From, To: two.To}, Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("both"), By: Some("session:x")}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if !hasMark(got, "proofComment") || !hasMark(got, "dispatchAsk") {
		t.Fatal("marks were not applied across every selected text span")
	}
}

func TestAMarkNotAllowedWhereItsTextStandsIsTheOnlyErrMarkNotAllowed(t *testing.T) {
	t.Parallel()
	doc, err := Parse("---\ntitle: Hello world\n---\n\n```\nrun the tests\n```\n\nIntro.\n")
	if err != nil {
		t.Fatal(err)
	}
	state := crdt.New()
	frag := state.GetXmlFragment("prosemirror")
	writeUpdate(t, state, frag, doc)
	quote := func(text string) Range {
		t.Helper()
		found, err := FindQuote(doc, text, nil)
		if err != nil {
			t.Fatalf("find %q: %v", text, err)
		}
		return found
	}
	mark := func(r Range, markType string) error {
		var err error
		state.Transact(func(txn *crdt.Transaction) {
			err = MarkRange(txn, frag, r, Mark{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "session:x"}, false)})
		})
		return err
	}
	for _, test := range []struct {
		name, markType, place string
		r                     Range
	}{
		{name: "an ask in a code block", markType: "dispatchAsk", r: quote("run the tests"), place: "a code block"},
		{name: "a comment in the front matter", markType: "proofComment", r: quote("Hello world"), place: "the front matter"},
		{name: "an ask in the front matter", markType: "dispatchAsk", r: quote("Hello world"), place: "the front matter"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := mark(test.r, test.markType)
			var notAllowed *MarkNotAllowedError
			if !errors.Is(err, ErrMarkNotAllowed) || !errors.Is(err, ErrSchema) || !errors.As(err, &notAllowed) || notAllowed.Place() != test.place {
				t.Fatalf("mark %s = %v, want ErrMarkNotAllowed and ErrSchema in %q", test.markType, err, test.place)
			}
		})
	}
	if err := mark(quote("run the tests"), "proofComment"); err != nil {
		t.Fatalf("a comment in a code block = %v, want it marked", err)
	}
	for _, test := range []struct {
		name     string
		r        Range
		markType string
	}{
		{name: "an unknown mark type", r: quote("Intro."), markType: "bogus"},
		{name: "an empty range", r: Range{From: 3, To: 3}, markType: "proofComment"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := mark(test.r, test.markType); !errors.Is(err, ErrSchema) || errors.Is(err, ErrMarkNotAllowed) {
				t.Fatalf("%s = %v, want ErrSchema that is not ErrMarkNotAllowed", test.name, err)
			}
		})
	}
}

func TestMatchesListsEveryMatch(t *testing.T) {
	t.Parallel()
	doc, err := Parse("brown ones\n\nbrown two\n\nbrown three\n")
	if err != nil {
		t.Fatal(err)
	}
	finder := NewQuoteFinder(doc)
	all, err := finder.Matches("brown")
	if err != nil || len(all) != 3 {
		t.Fatalf("Matches(brown) = %v, %v; want three matches", all, err)
	}
	one := 1
	want, err := FindQuote(doc, "brown", &one)
	if err != nil {
		t.Fatal(err)
	}
	if all[one] != want {
		t.Fatalf("Matches(brown) = %v, want Find's %v at index %d", all, want, one)
	}
	if _, err := finder.Matches("purple"); err != ErrTargetNotFound {
		t.Fatalf("Matches(purple) = %v, want ErrTargetNotFound itself", err)
	}
}

func TestFindQuoteReadsNoTablePaddingInAQuote(t *testing.T) {
	doc, err := Parse("A **bold** word.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, quote := range []string{
		"| **bold** " + strings.Repeat("|  ", 98) + "|\n" + strings.Repeat("| --- ", 99) + "|\n" + strings.Repeat("| |\n", 99),
		"| **bold** |\n| --- | --- |\n| |\n",
	} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err = FindQuote(doc, quote, nil)
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("allocated=%d", allocated)
		if !errors.Is(err, ErrTargetNotFound) {
			t.Errorf("FindQuote(%q) = %v, want ErrTargetNotFound", quote, err)
		}
		if allocated > 4<<20 {
			t.Errorf("FindQuote(%q) allocated %d bytes, want at most %d", quote, allocated, 4<<20)
		}
	}
}
