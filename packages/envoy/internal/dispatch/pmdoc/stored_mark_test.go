package pmdoc

import "testing"

// The exported modes read a leading U+FEFF as the private ones did. A whole text
// (DropLeadingMark) drops a literal mark, so the heading behind it is a heading, and reads the
// character reference F0 writes for a content U+FEFF as that character, the first of a paragraph.
// A piece (KeepLeadingMark) keeps a literal mark as its first character.
func TestLeadingMarkModeReadsAsBefore(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		markdown string
		mode     LeadingMarkMode
		wantType string
		wantText string
	}{
		{markdown: "\ufeff# h\n", mode: DropLeadingMark, wantType: "heading", wantText: "h"},
		{markdown: "&#xFEFF;# h\n", mode: DropLeadingMark, wantType: "paragraph", wantText: "\ufeff# h"},
		{markdown: "\ufeff# h\n", mode: KeepLeadingMark, wantType: "paragraph", wantText: "\ufeff# h"},
		{markdown: "&#xFEFF;# h\n", mode: KeepLeadingMark, wantType: "paragraph", wantText: "\ufeff# h"},
	} {
		doc, err := parseStamped(test.markdown, test.mode, NewWriteBudget())
		if err != nil {
			t.Fatalf("parse %q under %s: %v", test.markdown, markModeName(test.mode), err)
		}
		if len(doc.Children) != 1 || doc.Children[0].Type != test.wantType || TextContent(doc.Children[0]) != test.wantText {
			t.Errorf("%q under %s reads %d blocks, the first a %s holding %q, want one %s holding %q",
				test.markdown, markModeName(test.mode), len(doc.Children), doc.Children[0].Type, TextContent(doc.Children[0]), test.wantType, test.wantText)
		}
	}
}

// A stored version keeps its leading mark only where it is Markdown and its producer is a literal
// writer that rendered a tree of its own: a valid producer row (its digest the stored bytes'),
// renderer 9 and native entry, or, with no valid producer row, renderer_version 9. A file row, a
// typeless row, an unstamped or foreign stamp, an upload and a writer of another revision drop it.
func TestStoredMarkModeClassifiesStamps(t *testing.T) {
	t.Parallel()
	renderer := func(revision int) *int { return &revision }
	producer := func(revision int, entry EntryMode, matches bool) *ProducerStamp {
		return &ProducerStamp{Renderer: revision, Entry: entry, DigestMatches: matches}
	}
	for _, test := range []struct {
		name  string
		stamp StoredStamp
		want  LeadingMarkMode
	}{
		{"a file or typeless row", StoredStamp{}, DropLeadingMark},
		{"a file row stamped 9", StoredStamp{Renderer: renderer(9)}, DropLeadingMark},
		{"a file row with a native renderer-9 producer", StoredStamp{Renderer: renderer(9), Producer: producer(9, EntryNative, true)}, DropLeadingMark},
		{"Markdown no build stamped", StoredStamp{IsMarkdown: true}, DropLeadingMark},
		{"Markdown P0 wrote, renderer 9 with no producer", StoredStamp{IsMarkdown: true, Renderer: renderer(9)}, KeepLeadingMark},
		{"Markdown F0 wrote, renderer 10 with no producer", StoredStamp{IsMarkdown: true, Renderer: renderer(10)}, DropLeadingMark},
		{"Markdown an earlier renderer wrote", StoredStamp{IsMarkdown: true, Renderer: renderer(8)}, DropLeadingMark},
		{"Markdown a foreign renderer wrote", StoredStamp{IsMarkdown: true, Renderer: renderer(11)}, DropLeadingMark},
		{"a native renderer-9 producer", StoredStamp{IsMarkdown: true, Renderer: renderer(9), Producer: producer(9, EntryNative, true)}, KeepLeadingMark},
		{"a native renderer-9 producer of an unstamped row", StoredStamp{IsMarkdown: true, Producer: producer(9, EntryNative, true)}, KeepLeadingMark},
		{"an upload by a renderer-9 producer", StoredStamp{IsMarkdown: true, Renderer: renderer(9), Producer: producer(9, EntryUpload, true)}, DropLeadingMark},
		{"a native renderer-10 producer", StoredStamp{IsMarkdown: true, Renderer: renderer(10), Producer: producer(10, EntryNative, true)}, DropLeadingMark},
		{"a native renderer-10 producer of a row stamped 9", StoredStamp{IsMarkdown: true, Renderer: renderer(9), Producer: producer(10, EntryNative, true)}, DropLeadingMark},
		{"a producer whose digest is not the row's, stamped 9", StoredStamp{IsMarkdown: true, Renderer: renderer(9), Producer: producer(10, EntryUpload, false)}, KeepLeadingMark},
		{"a producer whose digest is not the row's, stamped 10", StoredStamp{IsMarkdown: true, Renderer: renderer(10), Producer: producer(9, EntryNative, false)}, DropLeadingMark},
		{"a producer whose digest is not the row's, unstamped", StoredStamp{IsMarkdown: true, Producer: producer(9, EntryNative, false)}, DropLeadingMark},
	} {
		if got := StoredMarkMode(test.stamp); got != test.want {
			t.Errorf("%s: StoredMarkMode = %s, want %s", test.name, markModeName(got), markModeName(test.want))
		}
	}
	for revision := -1; revision <= 12; revision++ {
		if got := IsLiteralWriter(revision); got != (revision == 9) {
			t.Errorf("IsLiteralWriter(%d) = %v, want %v: renderer 9 alone writes a leading U+FEFF as the character", revision, got, revision == 9)
		}
	}
}

// markModeName names mode for a failure message: LeadingMarkMode has no text form of its own.
func markModeName(mode LeadingMarkMode) string {
	switch mode {
	case KeepLeadingMark:
		return "KeepLeadingMark"
	case DropLeadingMark:
		return "DropLeadingMark"
	}
	return "an unknown LeadingMarkMode"
}
