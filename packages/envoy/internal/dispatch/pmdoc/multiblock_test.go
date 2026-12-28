package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestMultiblockRangeIsTheTextblocksTheEditorReads(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("L", 250)
	for _, test := range []struct {
		name, markdown, quote string
		ok, whole             bool
	}{
		{"two whole paragraphs", "abc\n\nNext\n", "abc Next", true, true},
		{"a whole heading into a table's first cell", "# abc\n\n| Next | b |\n| --- | --- |\n| c | d |\n", "abc Next", true, true},
		{"from part of a paragraph", "Intro abc\n\nNext\n", "abc Next", true, true},
		{"across four textblocks", "abc\n\n| H | I |\n| --- | --- |\n| Next | d |\n", "abc H I Next", false, false},
		{"a one-character paragraph and two cells", "a\n\n| b![i](x.png) |\n| --- |\n| c![j](y.png) |\n", "a b c", true, false},
		{"more than 240 characters", long + "\n\nNext\n", long + " Next", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			quote, err := FindQuote(doc, test.quote, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := ContainingTextblock(doc, quote.From)
			last, _ := ContainingTextblock(doc, quote.To)
			got, ok := MultiblockRange(doc, quote)
			if ok != test.ok {
				t.Fatalf("MultiblockRange(%q) reports %v, want %v", test.quote, ok, test.ok)
			}
			if whole := got == (Range{From: first.Content.From, To: last.Content.To}); ok && whole != test.whole {
				t.Fatalf("MultiblockRange(%q) = %v, the quote's textblocks run %v to %v", test.quote, got, first.Content, last.Content)
			}
		})
	}
}

func TestVerifyQuoteParagraphsChecksFormattingAndIgnoresCommentMarks(t *testing.T) {
	t.Parallel()
	selection := QuoteParagraphSelection{
		Blockquotes: []string{},
		Paragraphs: []QuoteParagraphRange{
			{BlockID: "first", From: new(3), To: new(9), Runs: []quoteParagraphRun{{Text: "ledger", Marks: "strong"}}},
			{BlockID: "empty", From: new(0), To: new(0), Runs: []quoteParagraphRun{}},
			{BlockID: "last", From: new(0), To: new(6), Runs: []quoteParagraphRun{{Text: "mirror"}}},
		},
	}
	strong := Mark{Type: "strong"}
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("comment"), By: Some("human:alice")}}}
	for _, test := range []struct {
		name string
		runs []*Node
		want error
	}{
		{
			name: "emphasis replaces bold on the same words",
			runs: []*Node{{Type: "text", Text: "ledger", Marks: []Mark{{Type: "emphasis"}}}},
			want: ErrTargetNotFound,
		},
		{
			name: "comment splits bold text without changing its formatting",
			runs: []*Node{
				{Type: "text", Text: "led", Marks: []Mark{strong, comment}},
				{Type: "text", Text: "ger", Marks: []Mark{strong}},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ValidateDocument(&Node{Type: "doc", Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("first")}, Children: append([]*Node{{Type: "text", Text: "📒 "}}, test.runs...)},
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("empty")}},
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("last")}, Children: []*Node{{Type: "text", Text: "mirror follows"}}},
			}}, "verify quote paragraphs")
			if err != nil {
				t.Fatal(err)
			}
			if err := doc.VerifyQuoteParagraphs(selection); !errors.Is(err, test.want) {
				t.Fatalf("VerifyQuoteParagraphs: got %v, want %v", err, test.want)
			}
		})
	}
}
