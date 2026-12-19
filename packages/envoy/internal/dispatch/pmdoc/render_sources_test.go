package pmdoc

import (
	"reflect"
	"strings"
	"testing"
)

func TestRenderWithSourcesNamesTheBytesOfEachWrittenCharacter(t *testing.T) {
	t.Parallel()
	text, paragraph, document := synthText, synthParagraph, synthDoc
	prose := func(value string) *Node { return document(paragraph(text(value))) }
	link := func(url string) *Node {
		return text(url, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}})
	}

	// Each fragment is either Markdown syntax with no live character, or one string of
	// expected bytes per live character. An empty string means that character writes nothing.
	type fragment struct {
		syntax     string
		characters []string
	}
	syntax := func(value string) fragment { return fragment{syntax: value} }
	spelled := func(values ...string) fragment { return fragment{characters: values} }
	literal := func(value string) fragment {
		var chars []string
		for _, char := range value {
			chars = append(chars, string(char))
		}
		return spelled(chars...)
	}

	plain := paragraph(text("p"), text("lain", writtenCommentMark("c1")))
	plain.SetID("plain")
	table := &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{paragraph(text("h"))}}}},
		{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{paragraph(text("a|b"))}}}},
	}}
	code := &Node{Type: "code_block", Children: []*Node{text("a\r\nb")}}
	heading := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text("Heading")}}
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	strong, emphasis := Mark{Type: "strong"}, Mark{Type: "emphasis"}
	unreadable, err := Parse(unreadableRun + "lorem ipsum\n")
	if err != nil {
		t.Fatalf("Parse(unreadableRun): %v", err)
	}
	segmented, err := Parse(noOneSpelling)
	if err != nil {
		t.Fatalf("Parse(noOneSpelling): %v", err)
	}
	const bareURL, angleURL = "https://x.com/a", "https://x.com/a`b"

	for _, row := range []struct {
		name string
		tree *Node
		want []fragment
	}{
		{"plain text", document(plain), []fragment{literal("plain"), syntax("\n")}},
		{"leading byte order mark", prose("\ufeff😀a"), []fragment{spelled("&#xFEFF;", "😀", "a"), syntax("\n")}},
		{"second byte order mark", prose("\ufeff\ufeffa"), []fragment{spelled("&#xFEFF;", "\ufeff", "a"), syntax("\n")}},
		{"underscore", prose("_a_"), []fragment{spelled(`\_`, "a", `\_`), syntax("\n")}},
		{"asterisk", prose("***"), []fragment{spelled(`\*`, "*", "*"), syntax("\n")}},
		{"ampersand", prose("&amp;"), []fragment{spelled("&amp;"), literal("amp;"), syntax("\n")}},
		{"held line start", prose("<div"), []fragment{spelled(`\<`), literal("div"), syntax("\n")}},
		{"leading ordered list marker", prose("1. a"), []fragment{spelled("1", `\.`), literal(" a"), syntax("\n")}},
		{"hard break", document(paragraph(text("a"), hardBreak, text("b"))), []fragment{spelled("a", "\\\n", "b"), syntax("\n")}},
		// After a written backslash the break's marker is two spaces, and the break draws both and the line feed.
		{"two-space hard break", document(paragraph(text(`a\`), hardBreak, text("b"))), []fragment{spelled("a", `\\`, "  \n", "b"), syntax("\n")}},
		{"code block CR LF", document(code), []fragment{syntax("```\n"), literal("a\r\nb"), syntax("\n```\n")}},
		{"code language prefix", document(&Node{
			Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("g\no")}}, Children: []*Node{text("body")},
		}), []fragment{syntax("```g\no\n"), literal("body"), syntax("\n```\n")}},
		{"carriage return reference after a backslash", prose("a\\\rb"), []fragment{
			literal("a"), spelled(`\\`, "&#13;"), literal("b"), syntax("\n"),
		}},
		{"table cell pipe", document(table), []fragment{syntax("| "), literal("h"), syntax(" |\n| --- |\n| "), spelled("a", `\|`, "b"), syntax(" |\n")}},
		{"heading", document(heading), []fragment{syntax("## "), literal("Heading"), syntax("\n")}},
		// Render keeps the line ending, but it draws no character in the paragraph.
		{"trailing line feed", prose("a\n"), []fragment{spelled("a", ""), syntax("\n\n")}},
		{"multibyte", prose("aéz"), []fragment{literal("aéz"), syntax("\n")}},
		{"astral", prose("a😀z"), []fragment{literal("a😀z"), syntax("\n")}},
		{"respelling by segments", segmented, []fragment{
			literal("p "), spelled("&#126;", `\\`, "&#97;"), syntax("*"), spelled("&#126;"), syntax("*"),
			literal(" a"), syntax("*"), literal("a"), syntax("*~~*"), spelled("&#126;"), syntax("*~~\n"),
		}},
		{"respelling a complex run by segments", unreadable, []fragment{
			syntax("["), literal("ax@y.zz"), syntax("](mailto:ax@y.zz)</b>"), literal("#!"),
			syntax("<b>*"), literal(".~~"), spelled("&#97;"), syntax("***"), literal("]-"), syntax("**"),
			literal("@"), syntax("*"), literal("@"), syntax("*"), literal(" "),
			spelled(`\*`, `\*`), literal("Which here?"), spelled(`\*`, `\*`),
			literal("Careful. http: www.q z@ http://a.bc ~x "), spelled(`\*`), literal("a "), spelled(`\_`), literal("b "),
			syntax("**"), literal("a."), syntax("**"), spelled("&#98;"), literal(" awww.q "),
			syntax("*"), literal("a"), spelled("&#32;"), syntax("****"), spelled("&#98;"), syntax("***"),
			literal(" lorem ipsum"), syntax("\n"),
		}},
		{"respelling restores first writing", document(paragraph(text(`\a`), text("_", emphasis))), []fragment{
			literal(`\a`), syntax("*"), literal("_"), syntax("*\n"),
		}},
		{"respelling keeps later writing", document(paragraph(text("Note:", emphasis, strong), text(" see below", emphasis))), []fragment{
			syntax("***"), literal("Note:"), syntax("**"), literal(" see below"), syntax("*\n"),
		}},
		{"bare autolink", document(paragraph(link(bareURL), text(" b"))), []fragment{literal(bareURL + " b"), syntax("\n")}},
		{"angle autolink", document(paragraph(link(angleURL), text(" b"))), []fragment{syntax("<"), literal(angleURL), syntax(">"), literal(" b"), syntax("\n")}},
		{"trailing line feed in a quote", document(&Node{Type: "blockquote", Children: []*Node{paragraph(text("a\n "))}}), []fragment{
			syntax("> "), spelled("a", ""), syntax("\n"), spelled("&#32;"), syntax("\n"),
		}},
		{"final hard breaks", document(paragraph(text("a"), hardBreak, hardBreak), paragraph(text("b"))), []fragment{
			literal("a"), spelled("\\\n", "\\\n"), syntax("\n\n"), literal("b"), syntax("\n"),
		}},
		{"final hard break in a heading", document(&Node{
			Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text("h"), hardBreak},
		}), []fragment{literal("h"), spelled("\\\n"), syntax("\n---\n")}},
		{"marker-only item over a sublist", document(&Node{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{
			paragraph(),
			{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(2.0)}}, Children: []*Node{{Type: "list_item", Children: []*Node{paragraph(text("b"))}}}},
		}}}}), []fragment{syntax("- 2. "), literal("b"), syntax("\n")}},
		{"delimiters around a marked space", document(paragraph(text(" ", emphasisMark("*")), text("!!", strongMark("*")))), []fragment{
			syntax("*"), spelled("&#32;"), syntax("***"), literal("!!"), syntax("**\n"),
		}},
		{"astral character after touching space-only marks", document(paragraph(
			text(" ", Mark{Type: "strike_through"}), text("!", strongMark("*")), text("😀", emphasisMark("*")),
		)), []fragment{
			syntax("~~"), spelled("&#32;"), syntax("~~**"), literal("!"), syntax("***"), literal("😀"), syntax("*\n"),
		}},
		{"starred spaces respelling", document(paragraph(
			text(" ", emphasisMark("*")), text("d", strongMark("_"), emphasisMark("_")), text("!", emphasisMark("*")),
		)), []fragment{
			syntax("*"), spelled("&#32;"), syntax("****"), literal("d"), syntax("****"), literal("!"), syntax("*\n"),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var wants []RenderSourceSegment
			var live []rune
			textblock := 0
			Walk(row.tree, func(n *Node) bool {
				if IsTextblock(n.Type) {
					offset := 0
					for _, char := range TextContent(n) {
						end := offset + len16(string(char))
						wants = append(wants, RenderSourceSegment{Textblock: textblock, From: offset, To: end})
						live = append(live, char)
						offset = end
					}
					textblock++
				}
				return true
			})

			var wantMarkdown strings.Builder
			var wantBytes []string
			var wantRanges []RenderSourceRange
			for _, piece := range row.want {
				wantMarkdown.WriteString(piece.syntax)
				for _, bytes := range piece.characters {
					from := wantMarkdown.Len()
					wantMarkdown.WriteString(bytes)
					wantBytes = append(wantBytes, bytes)
					wantRanges = append(wantRanges, RenderSourceRange{From: from, To: wantMarkdown.Len(), OK: bytes != ""})
				}
			}
			if len(wants) != len(wantBytes) {
				t.Fatalf("fixture has %d live characters but %d expected spellings", len(wants), len(wantBytes))
			}

			markdown, offsets, top, ranges, err := RenderWithSources(row.tree, wants)
			if err != nil {
				t.Fatalf("RenderWithSources: %v", err)
			}
			if markdown != wantMarkdown.String() {
				t.Fatalf("RenderWithSources markdown = %q, want %q", markdown, wantMarkdown.String())
			}
			baseMarkdown, baseOffsets, err := RenderWithBlockOffsets(row.tree)
			if err != nil {
				t.Fatalf("RenderWithBlockOffsets: %v", err)
			}
			if markdown != baseMarkdown || !reflect.DeepEqual(offsets, baseOffsets) {
				t.Fatalf("RenderWithSources = (%q, %+v), RenderWithBlockOffsets = (%q, %+v)", markdown, offsets, baseMarkdown, baseOffsets)
			}
			valid, err := ValidateDocument(row.tree, "RenderWithSources")
			if err != nil {
				t.Fatal(err)
			}
			for _, withLayout := range []bool{false, true} {
				gotMarkdown, gotOffsets, layout, gotTop, gotRanges, err := valid.RenderWithSources(wants, withLayout)
				if err != nil || gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) ||
					!reflect.DeepEqual(gotTop, top) || !reflect.DeepEqual(gotRanges, ranges) {
					t.Fatalf("validated render with layout=%t = (%q, %+v, %+v, %+v, %v), want (%q, %+v, %+v, %+v, nil)",
						withLayout, gotMarkdown, gotOffsets, gotTop, gotRanges, err, markdown, offsets, top, ranges)
				}
				if withLayout {
					baseMarkdown, baseOffsets, baseLayout, err := valid.RenderWithLayout()
					if err != nil || gotMarkdown != baseMarkdown || !reflect.DeepEqual(gotOffsets, baseOffsets) ||
						!reflect.DeepEqual(layout, baseLayout) {
						t.Fatalf("validated render's layout differs from RenderWithLayout: %v", err)
					}
				} else if layout != nil {
					t.Fatal("validated render recorded an unrequested layout")
				}
			}

			if len(ranges) != len(wants) {
				t.Fatalf("RenderWithSources returned %d source results, want one for each of %d live characters", len(ranges), len(wants))
			}
			for i, got := range ranges {
				segment, want := wants[i], wantRanges[i]
				if got.OK != want.OK {
					t.Errorf("textblock %d UTF-16 [%d, %d) %q: range present = %t, want %t", segment.Textblock, segment.From, segment.To, live[i], got.OK, want.OK)
					continue
				}
				if !got.OK {
					continue
				}
				if got.From < 0 || got.From > got.To || got.To > len(markdown) {
					t.Errorf("textblock %d UTF-16 [%d, %d) %q: byte range [%d, %d) outside Markdown of length %d", segment.Textblock, segment.From, segment.To, live[i], got.From, got.To, len(markdown))
					continue
				}
				if written := markdown[got.From:got.To]; written != wantBytes[i] || got != want {
					t.Errorf("textblock %d UTF-16 [%d, %d) %q: Markdown[%d:%d] = %q, want Markdown[%d:%d] = %q", segment.Textblock, segment.From, segment.To, live[i], got.From, got.To, written, want.From, want.To, wantBytes[i])
				}
			}
		})
	}
}

func TestRenderWithSourcesKeepsSegmentOrigins(t *testing.T) {
	t.Parallel()
	doc, err := Parse("- # H\n\n| head |\n| --- |\n| cell |\n")
	if err != nil {
		t.Fatal(err)
	}
	// The list item has an empty first paragraph the renderer skips, and the
	// table span adds cells the live tree does not hold. Neither changes the
	// source positions requested here.
	cell := doc.Children[1].Children[0].Children[0]
	spanned, _ := cell.Attrs.Core.(TableCellAttrs)
	spanned.Colspan = Some(2.0)
	cell.Attrs.Core = spanned
	shared := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "same"}}}
	doc.Children = append(doc.Children, shared, &Node{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "x"},
		{Type: "text", Text: "\x00😀z\n", Marks: []Mark{writtenCommentMark("c1")}},
	}}, shared)

	wants := []RenderSourceSegment{
		{Textblock: 6, From: 1, To: 3}, // second use of shared
		{Textblock: 5, From: 2, To: 6}, // start at an astral rune, end at an undrawn LF
		{Textblock: 5, From: 0, To: 4}, // overlaps the previous request
		{Textblock: 4, From: 1, To: 3}, // first use of shared
		{Textblock: 5, From: 5, To: 6}, // the undrawn LF alone
		{Textblock: 0, From: 0, To: 1}, // the omitted paragraph has no characters
		{Textblock: 1, From: 0, To: 1},
		{Textblock: 2, From: 0, To: 4},
		{Textblock: 3, From: 0, To: 4},
	}
	markdown, offsets, top, got, err := RenderWithSources(doc, wants)
	if err != nil {
		t.Fatal(err)
	}
	base, baseOffsets, baseTop, none, err := RenderWithSources(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if base != markdown || !reflect.DeepEqual(baseOffsets, offsets) || !reflect.DeepEqual(baseTop, top) || none != nil {
		t.Fatalf("RenderWithSources without requests = (%q, %+v, %+v, %+v), want (%q, %+v, %+v, nil)", base, baseOffsets, baseTop, none, markdown, offsets, top)
	}

	wantRange := func(from int, text string) RenderSourceRange {
		t.Helper()
		if from < 0 {
			t.Fatalf("fixture Markdown %q does not contain %q", markdown, text)
		}
		return RenderSourceRange{From: from, To: from + len(text), OK: true}
	}
	want := []RenderSourceRange{
		wantRange(strings.LastIndex(markdown, "am"), "am"),
		wantRange(strings.Index(markdown, "😀z"), "😀z"),
		wantRange(strings.Index(markdown, "x�😀"), "x�😀"),
		wantRange(strings.Index(markdown, "am"), "am"),
		{},
		{},
		wantRange(strings.Index(markdown, "H"), "H"),
		wantRange(strings.Index(markdown, "head"), "head"),
		wantRange(strings.Index(markdown, "cell"), "cell"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("source ranges in %q = %+v, want %+v", markdown, got, want)
	}
}

// strongMark is a strong mark storing marker, as a transaction can set it.
func strongMark(marker string) Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some(marker)}}}
}

// emphasisMark is an emphasis mark storing marker, as a transaction can set it.
func emphasisMark(marker string) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some(marker)}}}
}
