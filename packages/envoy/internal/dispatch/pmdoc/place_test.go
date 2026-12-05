package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestFindPlaceFindsTheQuoteByItsBlocksAndItsContext(t *testing.T) {
	t.Parallel()
	const twins = "left hit right\n\nleft hit right\n"
	const typedSurvivor = ":::callout{#A}\nleft hit right\n:::\n"
	inA := QuotePlace{FirstBlockID: "A", LastBlockID: "A"}
	inB := QuotePlace{FirstBlockID: "B", LastBlockID: "B"}
	type match struct {
		quote string
		place QuotePlace
	}
	for _, test := range []struct {
		name     string
		markdown string
		ids      []string
		quote    string
		place    QuotePlace
		want     Range
		wantErr  error
		// A not-found case also checks a nearby place that must match. A finder that
		// always returns not found must fail this row, too.
		control *match
	}{
		{
			name:     "short context in the named block",
			markdown: "outer left hit right tail\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			want:     Range{From: 12, To: 15},
		},
		{
			name:     "identical paragraphs are told apart by id",
			markdown: twins,
			ids:      []string{"A", "B"},
			quote:    "hit",
			place:    inB,
			want:     Range{From: 22, To: 25},
		},
		{
			name:     "the same id still finds its paragraph after the twins swap",
			markdown: twins,
			ids:      []string{"B", "A"},
			quote:    "hit",
			place:    inB,
			want:     Range{From: 6, To: 9},
		},
		{
			name:     "a moved block is found below another block with the quote",
			markdown: "old hit\n\nnew hit\n",
			ids:      []string{"B", "A"},
			quote:    "hit",
			place:    inA,
			want:     Range{From: 14, To: 17},
		},
		{
			name:     "endpoints in adjacent paragraphs",
			markdown: "left alpha\n\nbeta right\n",
			ids:      []string{"A", "B"},
			quote:    "alpha beta",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "B", Prefix: "left", Suffix: "right"},
			want:     Range{From: 6, To: 17},
		},
		{
			name:     "context picks the second match in one block",
			markdown: "left hit old then hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "then", Suffix: "right"},
			want:     Range{From: 19, To: 22},
		},
		{
			name:     "two matches in one block with empty context",
			markdown: "left hit old then hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    inA,
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "changed quote",
			markdown: "left new right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "new", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"}},
			want:     Range{From: 6, To: 9},
		},
		{
			name:     "changed prefix",
			markdown: "new hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "new", Suffix: "right"}},
			want:     Range{From: 5, To: 8},
		},
		{
			name:     "changed suffix",
			markdown: "left hit new\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "new"}},
			want:     Range{From: 6, To: 9},
		},
		{
			name:     "id no block carries",
			markdown: "left hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    inB,
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: inA},
			want:     Range{From: 6, To: 9},
		},
		{
			name:     "a deleted typed block is not found on its twin",
			markdown: typedSurvivor,
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "B", LastBlockID: "B", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right", WholeBlockContext: true}},
			want:     Range{From: 7, To: 10},
		},
		{
			name:     "one id on two blocks with context matching one",
			markdown: "old hit right\n\nleft hit right\n",
			ids:      []string{"A", "A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			want:     Range{From: 21, To: 24},
		},
		{
			name:     "one id on two blocks with context matching both",
			markdown: twins,
			ids:      []string{"A", "A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"},
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "newlines and runs of spaces in quote and context",
			markdown: "left   side alpha\n\nbeta    right   side\n",
			ids:      []string{"A", "B"},
			quote:    "alpha\n\n   beta",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "B", Prefix: "left \t side", Suffix: "right\n\nside"},
			want:     Range{From: 13, To: 24},
		},
		{
			name:     "a literal match and a whitespace-normalized match both count",
			markdown: "alpha beta\n\nalpha   beta\n",
			quote:    "alpha beta",
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "a nested item is named by its top-level list",
			markdown: "- outer\n  - left hit right\n- tail\n",
			ids:      []string{"list"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "list", LastBlockID: "list", Prefix: "outer left", Suffix: "right tail"},
			want:     Range{From: 17, To: 20},
		},
		{
			name:     "empty prefix at the start and empty suffix at the end",
			markdown: "before\n\nhit\n\nafter\n",
			ids:      []string{"before", "A", "after"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", WholeBlockContext: true},
			want:     Range{From: 9, To: 12},
		},
		{
			name:     "equal whole-block context",
			markdown: "left hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			want:     Range{From: 6, To: 9},
		},
		{
			name:     "whole-block prefix must equal more than its ending",
			markdown: "outer left hit right\n",
			ids:      []string{"A"},
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"}},
			want:     Range{From: 12, To: 15},
		},
		{
			name:     "whole-block suffix must equal more than its beginning",
			markdown: ":::callout{#A}\nleft hit right changed\n:::\n",
			quote:    "hit",
			place:    QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockID: "A", LastBlockID: "A", Prefix: "left", Suffix: "right"}},
			want:     Range{From: 7, To: 10},
		},
		{
			name:     "one match without endpoint constraints",
			markdown: "before\n\nleft hit right\n",
			quote:    "hit",
			want:     Range{From: 14, To: 17},
		},
		{
			name:     "two matches without endpoint constraints",
			markdown: twins,
			quote:    "hit",
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "only one current paragraph holds the untyped blocks whole text",
			markdown: "other\n\nleft   hit right\n",
			quote:    "hit",
			place:    QuotePlace{FirstBlockText: "left hit right", LastBlockText: "left hit right", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			want:     Range{From: 15, To: 18},
		},
		{
			name:     "two current paragraphs hold the untyped blocks whole text",
			markdown: twins,
			quote:    "hit",
			place:    QuotePlace{FirstBlockText: "left hit right", LastBlockText: "left hit right", Prefix: "left", Suffix: "right", WholeBlockContext: true},
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "first endpoint is ambiguous before checking the only complete match",
			markdown: "alpha\n\nbeta\n\nalpha\n",
			quote:    "alpha beta",
			place:    QuotePlace{FirstBlockText: "alpha", LastBlockText: "beta", WholeBlockContext: true},
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "last endpoint is ambiguous before checking the only complete match",
			markdown: "beta\n\nalpha\n\nbeta\n",
			quote:    "alpha beta",
			place:    QuotePlace{FirstBlockText: "alpha", LastBlockText: "beta", WholeBlockContext: true},
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "no block holds the whole text after a split",
			markdown: "alpha\n\nbeta\n",
			quote:    "alpha beta",
			place:    QuotePlace{FirstBlockText: "alpha beta", LastBlockText: "alpha beta", WholeBlockContext: true},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "alpha beta", place: QuotePlace{WholeBlockContext: true}},
			want:     Range{From: 1, To: 12},
		},
		{
			name:     "bold keeps a whole-text endpoint found with short context",
			markdown: "outer left **hit** right tail\n",
			quote:    "hit",
			place:    QuotePlace{FirstBlockText: "outer left hit right tail", LastBlockText: "outer left hit right tail", Prefix: "left", Suffix: "right"},
			want:     Range{From: 12, To: 15},
		},
		{
			name:     "a heading and a paragraph can both hold the same whole text",
			markdown: "# Q\n\nQ\n",
			quote:    "Q",
			place:    QuotePlace{FirstBlockText: "Q", LastBlockText: "Q"},
			wantErr:  ErrPlaceAmbiguous,
		},
		{
			name:     "list item boundaries are kept in the whole text",
			markdown: "- a\n- bc hit\n",
			quote:    "hit",
			place:    QuotePlace{FirstBlockText: "ab c hit", LastBlockText: "ab c hit"},
			wantErr:  ErrPlaceNotFound,
			control:  &match{quote: "hit", place: QuotePlace{FirstBlockText: "a bc hit", LastBlockText: "a bc hit"}},
			want:     Range{From: 11, To: 14},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := parsePlaceFixture(t, test.markdown, test.ids...)
			got, err := FindPlace(doc, test.quote, test.place)
			if !errors.Is(err, test.wantErr) {
				if test.wantErr != nil {
					t.Fatalf("FindPlace(%q) = %v, %v, want %v", test.quote, got, err, test.wantErr)
				}
				t.Fatalf("FindPlace(%q) = %v, %v, want %v, nil", test.quote, got, err, test.want)
			}
			if test.wantErr == nil && got != test.want {
				t.Fatalf("FindPlace(%q) = %v, want %v", test.quote, got, test.want)
			}
			if control := test.control; control != nil {
				got, err := FindPlace(doc, control.quote, control.place)
				if err != nil || got != test.want {
					t.Fatalf("FindPlace(%q) with the matching control place = %v, %v, want %v, nil", control.quote, got, err, test.want)
				}
			}
		})
	}
}

func TestWholeBlockPlaceIsTheTextAroundTheQuoteInItsBlocks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		markdown   string
		quote      string
		occurrence int
		want       QuotePlace
	}{
		{
			name:     "a typed block keeps its stored id and all its context",
			markdown: ":::callout{#note}\nleft   before:hit:right   after\n:::\n",
			quote:    "hit",
			want:     QuotePlace{FirstBlockID: "note", LastBlockID: "note", Prefix: "left before:", Suffix: ":right after", WholeBlockContext: true},
		},
		{
			name:     "an untyped block uses its whole text not its minted id",
			markdown: "left   before:**hit**:right   after\n",
			quote:    "hit",
			want:     QuotePlace{FirstBlockText: "left before:hit:right after", LastBlockText: "left before:hit:right after", Prefix: "left before:", Suffix: ":right after", WholeBlockContext: true},
		},
		{
			name:     "typed first endpoint and untyped last endpoint",
			markdown: ":::callout{#first}\nleft:alpha\n:::\n\nbeta:right\n",
			quote:    "alpha beta",
			want:     QuotePlace{FirstBlockID: "first", LastBlockText: "beta:right", Prefix: "left:", Suffix: ":right", WholeBlockContext: true},
		},
		{
			name:     "untyped first endpoint and typed last endpoint",
			markdown: "left:alpha\n\n:::callout{#last}\nbeta:right\n:::\n",
			quote:    "alpha beta",
			want:     QuotePlace{FirstBlockText: "left:alpha", LastBlockID: "last", Prefix: "left:", Suffix: ":right", WholeBlockContext: true},
		},
		{
			name:     "the lists whole text and context keep the boundary between items",
			markdown: "- ab\n- c:hit:d\n",
			quote:    "hit",
			want:     QuotePlace{FirstBlockText: "ab c:hit:d", LastBlockText: "ab c:hit:d", Prefix: "ab c:", Suffix: ":d", WholeBlockContext: true},
		},
		{
			name:       "the range selects the second occurrence within the block",
			markdown:   "left:hit:middle:hit:right\n",
			quote:      "hit",
			occurrence: 1,
			want:       QuotePlace{FirstBlockText: "left:hit:middle:hit:right", LastBlockText: "left:hit:middle:hit:right", Prefix: "left:hit:middle:", Suffix: ":right", WholeBlockContext: true},
		},
		{
			name:       "an occurrence selects a block even when the version holds an identical twin",
			markdown:   "hit\n\nhit\n",
			quote:      "hit",
			occurrence: 1,
			want:       QuotePlace{FirstBlockText: "hit", LastBlockText: "hit", WholeBlockContext: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := parsePlaceFixture(t, test.markdown)
			r, err := FindQuote(doc, test.quote, &test.occurrence, nil)
			if err != nil {
				t.Fatalf("FindQuote(%q, occurrence %d): %v", test.quote, test.occurrence, err)
			}
			if got := WholeBlockPlace(doc, r); got != test.want {
				t.Fatalf("WholeBlockPlace(%v) = %+v, want %+v", r, got, test.want)
			}
		})
	}
}

// BenchmarkFindPlaceAdversarialPrefix is FindPlace over one paragraph of n a's with the quote a,
// which stands at every rune, and a prefix of m a's and then a b, which stands nowhere: the
// review's input (#7345). Comparing the prefix again at each match cost n times m; finding it
// once costs n plus m, so the time grows with n alone. The whole-block-context case reads the same
// input as a place an occurrence takes (WholeBlockPlace) is read.
func BenchmarkFindPlaceAdversarialPrefix(b *testing.B) {
	for _, size := range []struct{ text, prefix int }{{20_000, 10_000}, {40_000, 20_000}, {80_000, 40_000}} {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat("a", size.text)}}}}}
		prefix := strings.Repeat("a", size.prefix) + "b"
		for _, whole := range []bool{false, true} {
			name := fmt.Sprintf("context/n=%d/m=%d", size.text, size.prefix)
			if whole {
				name = "whole-block-" + name
			}
			place := QuotePlace{Prefix: prefix, WholeBlockContext: whole}
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := FindPlace(doc, "a", place); !errors.Is(err, ErrPlaceNotFound) {
						b.Fatalf("FindPlace = %v, want %v", err, ErrPlaceNotFound)
					}
				}
			})
		}
	}
}

func parsePlaceFixture(t *testing.T, markdown string, ids ...string) *Node {
	t.Helper()
	doc, err := ParseRendering(markdown)
	if err != nil {
		t.Fatalf("ParseRendering(%q): %v", markdown, err)
	}
	// Apply live ids after parse, which otherwise replaces duplicate ids.
	for index, id := range ids {
		doc.Children[index].Attrs[BlockIDAttr] = id
	}
	return doc
}
