package pmdoc

import (
	"errors"
	"slices"
	"testing"
)

func TestHeadingQuotesUseTheEnginesMarker(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Title\n\nTitle\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := FindQuote(doc, "#\tTitle", nil, nil)
	if err != nil || got != (Range{From: 1, To: 6}) {
		t.Fatalf("heading quoted with a tab = %v, %v; want the heading alone", got, err)
	}
	for _, quote := range []string{"`# Title`", "\\# Title"} {
		if _, err := FindQuote(doc, quote, nil, nil); !errors.Is(err, ErrTargetNotFound) {
			t.Errorf("literal marker %q = %v, want no match", quote, err)
		}
	}
	missing := quoteNotFound(doc, "#\tTitle absent").(*ErrQuoteNotFound)
	if !slices.Equal(missing.Nearest, []string{"Title", "Title"}) {
		t.Fatalf("nearest = %q, want both rendered titles", missing.Nearest)
	}
}

func TestListItemQuotesUseTheEnginesTaskBox(t *testing.T) {
	t.Parallel()
	for _, quote := range []string{"- [x]\n  next", "3) [X]\n   next", "+ [ ]\n  next"} {
		item := ParseListItemQuote(quote)
		if item.Checked == nil || item.Text != "next" {
			t.Errorf("ParseListItemQuote(%q) = %#v, want a task box followed by next", quote, item)
		}
	}
	for _, quote := range []string{"- \\[x] next", "- `[x]` next", "not a list"} {
		if item := ParseListItemQuote(quote); item.Checked != nil {
			t.Errorf("ParseListItemQuote(%q) = %#v, want no task box", quote, item)
		}
	}
}
