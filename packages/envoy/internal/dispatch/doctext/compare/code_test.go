package compare_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func goPlaces(t *testing.T, markdown string) doctext.Places {
	t.Helper()
	places, err := doctext.Go().Places(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	return places[0]
}

func placesAt(t *testing.T, markdown string, code, links []string) doctext.Places {
	t.Helper()
	var places doctext.Places
	find := func(words string) int {
		at := strings.Index(markdown, words)
		if at < 0 {
			t.Fatalf("%q holds no %q", markdown, words)
		}
		return at
	}
	for _, words := range code {
		at := find(words)
		places.Code = append(places.Code, text.CodeRange{Start: at, End: at + len(words)})
	}
	for _, words := range links {
		at := find(words)
		places.Links = append(places.Links, text.LinkRange{Open: at, Words: at + strings.Index(words, "]"), Close: at + len(words)})
	}
	return places
}

func TestBothCopiesAgreeWhatStandsInCodeButForTheNamedForms(t *testing.T) {
	t.Parallel()
	differing := 0
	for _, c := range smalltextcases.Read(t, "../../text/testdata/cases/small-texts.json") {
		server, editor := goPlaces(t, c.Text), placesAt(t, c.Text, c.Code, c.Links)
		for _, words := range []string{"`code`", "`[c](/u)`"} {
			if at := strings.Index(c.Text, words); at >= 0 {
				editor.Code = append(editor.Code, text.CodeRange{Start: at, End: at + len(words)})
			}
		}
		if !compare.SameCode(c.Text, server, editor) {
			t.Errorf("%s: %q is no named form: the server finds the code %v, the editor %v", c.Name, c.Text, server.Code, editor.Code)
		}
		if strings.Join(c.Code, " ") != strings.Join(c.GoCopy.Code, " ") {
			differing++
		}
	}
	if differing == 0 {
		t.Error("no small text stands in code for one copy alone, so this test shows no form")
	}
}

func TestAnotherAnswerAboutCodeIsNoNamedForm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		code, links    []string
	}{
		{"an indented line that the editor takes for text", "a\n\n    CORE-1\n", nil, nil},
		{"an indented line behind a carriage return and a line feed", "a\r\n\r\n    CORE-1\r\n", nil, nil},
		{"a code span that the editor takes for text", "a `CORE-1` b\n", nil, nil},
		{"a code block that the editor takes for text", "```\nCORE-1\n```\n", nil, nil},
		{"a word of a code block that the editor takes for text", "```\nCORE-1 a\n```\n", []string{"CORE-1"}, nil},
		{"a word that the editor takes for code", "a CORE-1 b\n", []string{"CORE-1"}, nil},
		{"an indented line under a paragraph", "a\n    CORE-1\n", []string{"CORE-1"}, nil},
		{"an indented line past the end of a table", "| a |\n| --- |\n| 1 |\n\n    CORE-1\n", nil, nil},
		{"a word in a row of a table", "| a |\n| --- |\n| CORE-1 |\n", []string{"CORE-1"}, nil},
		{"a code span beside a link without a backtick", "See [w](/a) and `CORE-1`.\n", nil, []string{"[w](/a)"}},
		{"a code span beside a backtick in the words of a link", "See [`w`](/a) and `CORE-1`.\n", []string{"`w`"}, []string{"[`w`](/a)"}},
		{"a code span under front matter", "---\na: b\n---\n\n`CORE-1`\n", nil, nil},
		{"an indented line in a typed block", ":::callout{#c kind=\"note\" title=\"T\"}\n    CORE-1\n:::\n", nil, nil},
		{"an indented line under a line of = that ends a heading", "a\n===\n    CORE-1\n", nil, nil},
	} {
		if server := goPlaces(t, row.markdown); compare.SameCode(row.markdown, server, placesAt(t, row.markdown, row.code, row.links)) {
			t.Errorf("%s: %q counts as the same, where the server finds the code %v and the editor %q", row.name, row.markdown, server.Code, row.code)
		}
	}
}
