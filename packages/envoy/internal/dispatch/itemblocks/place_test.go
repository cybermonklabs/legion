package itemblocks

import (
	"slices"
	"strings"
	"testing"
)

func hashesOf(texts ...string) []string {
	hashes := make([]string, len(texts))
	for index, text := range texts {
		hashes[index] = Hash(text)
	}
	return hashes
}

func TestPlaceFindsTheBlocksABodyWasStoredWith(t *testing.T) {
	underParagraph := "Results:\n| a |\n|---|\n| 1 |\n\nDone."
	long := "| a |\n|---|" + strings.Repeat("\n| 1 |", 200)
	endless := "| a |\n|---|" + strings.Repeat("\n| 1 |", 2*placeWork/hashWork)
	for _, test := range []struct {
		name, body string
		stored     []string
		want       []string
	}{
		{"blocks that Split reads otherwise", underParagraph, []string{"Results:", "| a |\n|---|\n| 1 |", "Done."}, nil},
		{"the blank lines that Split read", underParagraph, []string{"Results:\n| a |\n|---|\n| 1 |", "Done."}, nil},
		{"a definition before the first block", "[1]: /u\n\nSee [a][1].\n| a |\n|---|", []string{"See [a][1].", "| a |\n|---|"}, nil},
		{"a definition on the line above the first block", "[1]: /u\n  \"title\"\nSee [a][1].\n| a |\n|---|", []string{"See [a][1].", "| a |\n|---|"}, nil},
		{"definitions in two paragraphs", "[1]: /u\n\n[2]: /v\n\nSee.", []string{"See."}, nil},
		{"many definitions", strings.Repeat("[1]: /u\n", 20_000) + "\nSee.", []string{"See."}, nil},
		{"a first line that names a link, over many lines", "[1]: /u\nSee [a][1]:\n" + long, []string{"See [a][1]:", long}, nil},
		{"a mark that stands alone", "\ufeff\nFirst.\n\nSecond.", []string{"First.", "Second."}, nil},
		{"a mark that stands alone over a definition", "\ufeff \n[1]: /u\nSee.", []string{"See."}, nil},
		{"a mark before the first words", "\ufeff# H\n\nx", []string{"\ufeff# H", "x"}, nil},
		{"a mark before a definition", "\ufeff[1]: /u\n\nSee.", []string{"See."}, nil},
		{"nothing but a mark", "\ufeff\n", nil, nil},
		{"nothing but a definition", "[1]: /u\n", nil, nil},
		{"nothing but a definition, on a line without an end", "[1]: /u", nil, nil},
		{"nothing but definitions under a mark", "\ufeff\n[1]: /u\n[2]:\n/v", nil, nil},
		{"each kind of start, in a long text", "\ufeff\n[1]: /u\nSee [a][1]:\n" + endless, []string{"See [a][1]:", endless}, nil},
		{"code behind blanks and a lone carriage return", "a\n\n\t\rx", []string{"a", "\t\rx"}, nil},
		{"such code many times in a long text", strings.Repeat("# a\n\t\rx\n", 20_000), slices.Repeat([]string{"# a", "\t\rx"}, 20_000), nil},
		{"such code under a mark", "\ufeff\n    \rx", []string{"    \rx"}, nil},
		{"the same text two times", "a\n\na\n\na", []string{"a", "a", "a"}, nil},
		{"line feeds stored from a body of carriage returns", "- a\r\n- b\r\n\r\nLast.\r\n", []string{"- a\n- b", "Last."}, []string{"- a\r\n- b", "Last."}},
		{"carriage returns stored before an edit", "- a\n- b\n\nLast.", []string{"- a\r\n- b", "Last."}, []string{"- a\n- b", "Last."}},
		{"blanks at the end of a text", "\n\n<div>\n  indented  \n \t\nx", []string{"<div>\n  indented  ", "x"}, nil},
		{"no block", " \n\n", nil, nil},
	} {
		want := test.want
		if want == nil {
			want = test.stored
		}
		spans, ok := Place(test.body, hashesOf(test.stored...))
		var texts []string
		for _, span := range spans {
			texts = append(texts, test.body[span.From:span.To])
		}
		if !ok || !slices.Equal(texts, want) {
			t.Errorf("%s: Place(%.99q) = %.999q, %v, want %.999q", test.name, test.body, texts, ok, want)
		}
	}
}

func TestPlaceRefusesBlocksThatAreNotTheBodys(t *testing.T) {
	for _, test := range []struct {
		name, body string
		stored     []string
	}{
		{"a changed text", "First.\n\nSecond.", []string{"First.", "Another."}},
		{"text after the last block", "First.\n\nSecond.", []string{"First."}},
		{"a block too many", "First.", []string{"First.", "Second."}},
		{"another order", "First.\n\nSecond.", []string{"Second.", "First."}},
		{"no block of a body that has one", "First.", nil},
		{"another text under many definitions", strings.Repeat("[1]:\n/u\n", 20_000) + "\nSee.", []string{"Another."}},
	} {
		if spans, ok := Place(test.body, hashesOf(test.stored...)); ok {
			t.Errorf("%s: Place(%.99q) = %v, want no answer", test.name, test.body, spans)
		}
	}
	if spans, ok := Place("First.", []string{"no hash"}); ok {
		t.Errorf("Place reads %v from a hash that is none", spans)
	}
}

func FuzzPlaceFindsWhatSplitReadsWithoutALimit(f *testing.F) {
	for _, body := range []string{
		"", "\f", "a\n\nb", "[1]: /u\n\n[a][1]", "a\r\n\r\n- b\r\n- c", "a\rb\r\rc", "\ufeff# H\n\nx", "\ufeff\nx", "\t\rx", "P\n| a |\n|---|\n| 1 |", "<div>\n  x  \n</div>\n\n  y", "```\n\n```\n\nz",
	} {
		f.Add(body)
	}
	f.Fuzz(func(t *testing.T, body string) {
		var hashes []string
		var want []Span
		for _, block := range splitOf(t, body) {
			hashes, want = append(hashes, block.Hash), append(want, Span{From: block.From, To: block.To})
		}
		starts := firstLines(body)[:1]
		if strings.HasPrefix(body, "\ufeff") {
			starts = firstLines(body)[:2]
		}
		for _, start := range starts {
			if spans, ok := placeFrom(body, start, hashes); ok {
				if !slices.Equal(spans, want) {
					t.Errorf("placeFrom(%q, %d) = %v, want %v", body, start, spans, want)
				}
				return
			}
		}
		t.Errorf("no block of %q is found from %v, want %v", body, starts, want)
	})
}
