package pmdoc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type wholeSearch struct{ finder *QuoteFinder }

func newWholeSearch(d ValidDocument) wholeSearch { return wholeSearch{d.QuoteFinder()} }

func (s wholeSearch) step(step quoteStep, kept matchFilter) (matches []quoteMatch, across bool) {
	text := s.finder.whole()
	matches = keptMatches(kept, s.finder.doc, text, step.match(text))
	inside := slices.DeleteFunc(slices.Clone(matches), func(match quoteMatch) bool {
		at, held := ContainingTextblock(s.finder.doc, match.From)
		return !held || match.To > at.Content.To
	})
	if len(inside) > 0 {
		return inside, false
	}
	return matches, len(matches) > 0
}

func (s wholeSearch) answers(quote string, occurrence *int) map[string][]any {
	answers := map[string][]any{}
	for _, of := range quotesIn(quote) {
		var matches, spans []quoteMatch
		for _, read := range of.readings {
			step, ok, err := read(s.finder.read, of.text)
			if err != nil || !ok {
				continue
			}
			found, across := s.step(step, of.kept)
			if len(found) > 0 && !across {
				matches = found
				break
			}
			if spans == nil {
				spans = found
			}
		}
		at := occurrence
		if matches == nil && spans != nil {
			matches, at = spans, new(0)
		}
		match, err := s.finder.choose(quote, matches, at)
		answers[of.kind] = []any{placed(matches), match.Range, s.finder.spelling(match), err}
	}
	return answers
}

func editAnswers(finder *QuoteFinder, quote string, occurrence *int) map[string][]any {
	answers := map[string][]any{}
	for _, of := range quotesIn(quote) {
		matches, err := finder.cascade(of.readings, of.text, of.kept)
		if err != nil {
			answers[of.kind] = []any{err}
			continue
		}
		match, err := finder.choose(quote, matches, occurrence)
		answers[of.kind] = []any{placed(matches), match.Range, finder.spelling(match), err}
	}
	return answers
}

func placed(matches []quoteMatch) (places []Range) {
	for _, match := range matches {
		places = append(places, match.Range)
	}
	return places
}

type quoteIn struct {
	kind, text string
	readings   []quoteReading
	kept       matchFilter
}

func quotesIn(quote string) []quoteIn {
	item := ParseListItemQuote(quote)
	return []quoteIn{
		{"quote", quote, quoteCascade[:], nil},
		{"quote as written", quote, writtenCascade, nil},
		{"heading", strings.TrimPrefix(quote, "# "), quoteCascade[:], wholeHeadingMatches},
		{"item", item.Text, quoteCascade[:], item.filter()},
	}
}

func TestAnEditFinderAnswersAsASearchOfTheWholeText(t *testing.T) {
	t.Parallel()
	for seed := range uint64(16) {
		g := &operationGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
		valid := validOf(t, g.document())
		whole, finder := newWholeSearch(valid), valid.EditQuoteFinder()
		text := []rune(whole.finder.whole().value)
		for from := range text {
			for _, length := range []int{1, 2, 3, 6} {
				quote := string(text[from:min(from+length, len(text))])
				for _, marked := range []string{quote, "- " + quote} {
					for _, occurrence := range []*int{nil, new(g.IntN(3))} {
						got, want := editAnswers(finder, marked, occurrence), whole.answers(marked, occurrence)
						for kind, want := range want {
							if !reflect.DeepEqual(got[kind], want) {
								t.Fatalf("seed %d: the %s %q answers\n%s\nwant\n%s\nover %s", seed, kind, marked, described(got[kind]...), described(want...), described(valid.doc))
							}
						}
					}
				}
			}
		}
	}
}

func TestAnEditFinderCountsTheSpaceBehindATextThatNoTextEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]string{"picture": "![a](https://example.com/i.png)", "footnote mark": "[^n]", "line break": ""} {
		t.Run(name, func(t *testing.T) {
			doc := parseFixture(t, fmt.Sprintf("As shown.%s\n\nIt is as shown. Then more.\n\n[^n]: A note.\n", end))
			if end == "" {
				doc.Children[0].Children = append(doc.Children[0].Children, &Node{Type: "hardbreak"})
			}
			finder := validOf(t, doc).EditQuoteFinder()
			for occurrence, want := range []Range{{From: 4, To: 11}, {From: 22, To: 29}} {
				if got, err := finder.Find("shown. ", &occurrence); err != nil || got != want {
					t.Errorf("occurrence %d = %v, %v; want %v", occurrence, got, err, want)
				}
			}
			var ambiguous *ErrTargetAmbiguous
			if _, err := finder.Find("shown. ", nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
				t.Errorf("the quote without an occurrence = %v, want two places", err)
			}
		})
	}
}

func TestTheNormalFormOfATextNamesWhereEachCharacterStood(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, text, normal string
		places             []range16
	}{
		{"a tab", "a\tb", "a b", []range16{{0, 1}, {1, 2}, {2, 3}}},
		{"a space that does not break a line", "a\u00a0b", "a b", []range16{{0, 1}, {1, 2}, {2, 3}}},
		{"white space at both ends and in a row", " \t a  b\n", "a b", []range16{{3, 4}, {4, 6}, {6, 7}}},
		{"two units in one character", "\U0001f600 x", "\U0001f600 x", []range16{{0, 2}, {2, 3}, {3, 4}}},
		{"a byte that is no text", "a\xffb", "a\ufffdb", []range16{{0, 1}, {1, 2}, {2, 3}}},
		{"white space alone", " \t\n", "", []range16{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			normal, places := normalizedRanges(test.text)
			if string(normal) != test.normal || !slices.Equal(places, test.places) {
				t.Errorf("the normal form is %q at %v, want %q at %v", string(normal), places, test.normal, test.places)
			}
		})
	}
}

func TestThePlacesOfAListsItemsShareTheAttributesOfTheList(t *testing.T) {
	t.Parallel()
	doc := parseFixture(t, "- words\n- words\n")
	doc.Children[0].Attrs.carried = carriedAttrs{"from a page": "1"}
	parts := validOf(t, doc).ForEdits().parts
	places := parts.textblockPlaces(parts.holding(textWritten, "words").textblocks)
	if len(places) != 2 {
		t.Fatalf("the words stand at %d places, want 2", len(places))
	}
	for index := range places {
		places[index].doc.Children[0].Attrs.carried["from a place"] = index
	}
	if got := len(doc.Children[0].Attrs.carried); got != 2 {
		t.Errorf("the list has %d attributes, want the two that its places share with it", got)
	}
}

func TestAnEditFinderCountsNoMatchThatSpansTextblocks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, quote string
		find                  func(*QuoteFinder, string) (Range, error)
	}{
		{
			name:     "the plain cascade",
			markdown: "Waits on (the gate on v46). The workflows run.\n\n- Passes (the gate on v46).\n- The errors are read.\n",
			quote:    "v46). The",
			find: func(f *QuoteFinder, quote string) (Range, error) {
				r, _, err := f.FindSpelling(quote, nil)
				return r, err
			},
		},
		{
			name:     "the markdown reading",
			markdown: "Waits on (the gate on v46). **The** workflows run.\n\n- Passes (the gate on v46).\n- **The** errors are read.\n",
			quote:    "v46). **The**",
			find: func(f *QuoteFinder, quote string) (Range, error) {
				r, _, err := f.FindSpelling(quote, nil)
				return r, err
			},
		},
		{
			name:     "the reading as written",
			markdown: "Waits on - v46). The workflows run.\n\n- Passes - v46).\n- The errors are read.\n",
			quote:    "- v46). The",
			find: func(f *QuoteFinder, quote string) (Range, error) {
				return f.FindWritten(quote, nil)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := parseFixture(t, test.markdown)
			var ambiguous *ErrTargetAmbiguous
			if _, err := test.find(NewQuoteFinder(doc), test.quote); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
				t.Fatalf("the anchor finder = %v, want the paragraph and the list's join as two places", err)
			}
			edit := validOf(t, doc).EditQuoteFinder()
			got, err := test.find(edit, test.quote)
			if err != nil {
				t.Fatalf("the edit finder = %v, want the paragraph's one match", err)
			}
			if edit.SpansBlocks(got) || got.To > Size(doc.Children[0]) {
				t.Fatalf("the edit finder resolved %v, want a range inside the first paragraph (size %d)", got, Size(doc.Children[0]))
			}
		})
	}
	doc := parseFixture(t, "The release.\n\n- The first passes.\n- The errors are read.\n")
	for name, finder := range map[string]*QuoteFinder{"anchor": NewQuoteFinder(doc), "edit": validOf(t, doc).EditQuoteFinder()} {
		var ambiguous *ErrTargetAmbiguous
		if _, _, err := finder.FindListItem("- The", nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
			t.Fatalf("the %s finder's selection of `- The` = %v, want the two items", name, err)
		}
	}
}

func TestAnEditFinderResolvesAQuoteOfSpansAloneToTheFirst(t *testing.T) {
	t.Parallel()
	doc := parseFixture(t, "- Passes (the gate on v46).\n- The errors are read.\n\n- Fails (the gate on v46).\n- The errors are kept.\n")
	finder := validOf(t, doc).EditQuoteFinder()
	var ambiguous *ErrTargetAmbiguous
	if _, err := NewQuoteFinder(doc).Find("v46). The", nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("the anchor finder = %v, want both joins as two places", err)
	}
	first, err := finder.Find("v46). The", nil)
	if err != nil || !finder.SpansBlocks(first) {
		t.Fatalf("the edit finder = %v, %v; want the first join, which spans blocks", first, err)
	}
	occurrence := 1
	if got, err := finder.Find("v46). The", &occurrence); err != nil || got != first {
		t.Fatalf("occurrence 1 = %v, %v; want the first join, %v", got, err, first)
	}
	if _, err := finder.Find("(the gate on v46).", nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("a quote inside two items = %v, want them as two places", err)
	}
}
