package pmdoc

import (
	"strings"
	"testing"
)

func TestTheSourcesOfMarkedTextAfterHTMLOnAHardBreakLineNameItsWrittenBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, open, close, indent string
	}{
		{"inline tag", "<b>", "</b>", ""},
		{"indented block tag", "<div>", "</div>", "    "},
		{"indented comment", "<!-- c -->", "", "    "},
	} {
		t.Run(row.name, func(t *testing.T) {
			html := func(value string) *Node {
				return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
			}
			doc := synthDoc(synthParagraph(
				synthText("a"),
				&Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				html(row.open), synthText("x"), html(row.close), synthText(" "),
				synthText("yé😀", Mark{Type: "emphasis"}, writtenCommentMark("after-html")),
			))
			const live = "a\nx yé😀"
			var wants []RenderSourceSegment
			unit := 0
			for _, char := range live {
				end := unit + len16(string(char))
				wants = append(wants, RenderSourceSegment{Textblock: 0, From: unit, To: end})
				unit = end
			}
			markdown, _, _, ranges, err := RenderWithSources(doc, wants)
			if err != nil {
				t.Fatal(err)
			}
			wantMarkdown := "a\\\n" + row.indent + row.open + "x" + row.close + " *yé😀*\n"
			if markdown != wantMarkdown {
				t.Fatalf("rendered %q, want %q", markdown, wantMarkdown)
			}
			wantFrom := []int{0, 1, len("a\\\n" + row.indent + row.open), strings.Index(markdown, " *"), strings.Index(markdown, "yé😀"), strings.Index(markdown, "é😀"), strings.Index(markdown, "😀")}
			spellings := []string{"a", "\\\n", "x", " ", "y", "é", "😀"}
			if len(ranges) != len(spellings) {
				t.Fatalf("got %d source ranges, want %d", len(ranges), len(spellings))
			}
			for i, spelling := range spellings {
				want := RenderSourceRange{From: wantFrom[i], To: wantFrom[i] + len(spelling), OK: true}
				if got := ranges[i]; got != want {
					t.Errorf("character %q: source %+v, want %+v in %q", spelling, got, want, markdown)
				}
			}
		})
	}
}
