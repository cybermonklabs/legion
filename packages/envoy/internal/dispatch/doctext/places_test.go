package doctext_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func placesOf(t *testing.T, codec doctext.Codec, markdown string, place doctext.Place) doctext.Places {
	t.Helper()
	places, err := codec.Places(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: place}})
	if err != nil || len(places) != 1 {
		t.Fatalf("Places(%q): %d answers, %v; want one", markdown, len(places), err)
	}
	return places[0]
}

func standingIn(markdown string, places doctext.Places) smalltextcases.Reading {
	var read smalltextcases.Reading
	for at := range len(markdown) {
		if strings.HasPrefix(markdown[at:], "CORE-") && text.InCode(places.Code, at) {
			read.Code = append(read.Code, markdown[at:at+len("CORE-1")])
		}
	}
	for _, link := range places.Links {
		read.Links = append(read.Links, markdown[link.Open:link.Close])
	}
	for _, question := range places.Questions {
		read.Questions = append(read.Questions, [2]string{question.ID, question.CopiedFrom})
	}
	for _, answer := range places.Answers {
		read.Answers = append(read.Answers, markdown[answer.Start:answer.End])
	}
	if places.Decision.Position > 0 {
		read.Decision = [2]string{strconv.Itoa(places.Decision.Position), places.Decision.Type}
	}
	return read
}

func TestTheGoCopyFindsThePlacesOfTheSmallTexts(t *testing.T) {
	t.Parallel()
	for _, c := range smalltextcases.Read(t, "../text/testdata/cases/small-texts.json") {
		want := c.GoCopy
		want.Blocks = nil
		places := []doctext.Place{doctext.Whole, doctext.Opening}
		if !strings.HasPrefix(c.Text, "---") && !strings.HasPrefix(c.Text, text.ByteOrderMark) {
			places = append(places, doctext.Inside)
		}
		for _, place := range places {
			read := standingIn(c.Text, placesOf(t, doctext.Go(), c.Text, place))
			if got, want := fmt.Sprintf("%q", read), fmt.Sprintf("%q", want); got != want {
				t.Errorf("%s, place %d: Places(%q) finds %s, want %s", c.Name, place, c.Text, got, want)
			}
		}
	}
}

func TestFrontMatterAndAMarkStandAtTheStartAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		markdown        string
		opening, inside []string
	}{
		{"---\n    a\n---\n\n    b\n", []string{"    b\n"}, []string{"    a\n", "    b\n"}},
		{"\ufeff    a\n", []string{"    a\n"}, nil},
		{"\ufeff[w]: /u\n\n[w]\n", []string{"[w]"}, nil},
	} {
		for place, want := range map[doctext.Place][]string{
			doctext.Whole: row.opening, doctext.Opening: row.opening, doctext.Inside: row.inside,
		} {
			places := placesOf(t, doctext.Go(), row.markdown, place)
			var found []string
			for _, code := range places.Code {
				found = append(found, row.markdown[code.Start:code.End])
			}
			for _, link := range places.Links {
				if row.markdown[link.Words] != ']' {
					t.Errorf("%q, place %d: the words of %+v end at %q", row.markdown, place, link, row.markdown[link.Words:])
				}
				found = append(found, row.markdown[link.Open:link.Close])
			}
			if !slices.Equal(found, want) {
				t.Errorf("%q, place %d: %q stand in it, want %q", row.markdown, place, found, want)
			}
		}
	}
}
