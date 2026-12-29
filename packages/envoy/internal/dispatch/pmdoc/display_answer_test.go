package pmdoc

import (
	"encoding/json"
	"testing"
)

func TestTheDisplayOfAnAnswerKeepsItsSingleLineBreaks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, answer, hardBreaks string }{
		{"in a paragraph", "First line\nsecond line\n\nNext paragraph", "First line  \nsecond line\n\nNext paragraph"},
		{"two in a row of lines", "One\ntwo\nthree", "One  \ntwo  \nthree"},
		{"in emphasis and in a link's words", "A *b\nc* [d\ne](https://example.com/)", "A *b  \nc* [d  \ne](https://example.com/)"},
		{"in a list item and a quote", "- one\n  two\n\n> three\n> four", "- one  \n  two\n\n> three  \n> four"},
		{"beside a break that the text writes", "One\\\ntwo\nthree", "One\\\ntwo  \nthree"},
		{"with spaces at the line's end", "One \ntwo", "One  \ntwo"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := displayReading(t, row.answer, DisplayAnswer)
			if want := displayReading(t, row.hardBreaks, DisplayLatest); string(got) != string(want) {
				t.Errorf("the answer %q displays as\n%s\nwant\n%s", row.answer, got, want)
			}
		})
	}
	for _, text := range []string{
		"One paragraph\\.", "```\nline one\nline two\n```", "`a\nb`", "![one\ntwo](https://example.com/p.png)",
		"| a | b |\n| - | - |\n| c | d |", "One  \ntwo", "",
	} {
		if got, want := displayReading(t, text, DisplayAnswer), displayReading(t, text, DisplayLatest); string(got) != string(want) {
			t.Errorf("%q, which holds no single line break in a paragraph, displays as\n%s\nwant\n%s", text, got, want)
		}
	}
	var doc struct {
		Content []struct{ Content []struct{ Type, Text string } }
	}
	if err := json.Unmarshal(displayReading(t, "First line\nsecond line", DisplayAnswer), &doc); err != nil {
		t.Fatal(err)
	}
	if parts := doc.Content[0].Content; len(parts) != 3 || parts[0].Text != "First line" || parts[1].Type != "hardbreak" || parts[2].Text != "second line" {
		t.Errorf("the answer's paragraph holds %+v, want its two lines with a break between them", parts)
	}
}
