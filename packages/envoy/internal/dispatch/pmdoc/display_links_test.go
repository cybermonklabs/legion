package pmdoc

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestADisplayReadCountsALinkForEachPieceThatHoldsIt(t *testing.T) {
	t.Parallel()
	const address, title = "/address", "title"
	const link = len(address) + len(title)
	const definition = "\n\n[r]: " + address + " \"" + title + "\"\n"
	for _, row := range []struct {
		name, markdown string
		bytes          int
	}{
		{"a full use", "[x][r]" + definition, link},
		{"a collapsed use", "[r][]" + definition, link},
		{"a shortcut use", "[r]" + definition, link},
		{"three uses", "[r] and [x][r]\n\n- [r][]" + definition, 3 * link},
		{"an image", "![x][r]" + definition, link},
		{"a use in an image's description", "![a [x][r] b](/i)" + definition, link + len("/i")},
		{"an inline link over three pieces", "[a *b* c](" + address + " \"" + title + "\")\n", 3 * link},
		{"an inline link over a hard break", "[a\\\nb](" + address + ")\n", 2 * len(address)},
		{"an inline link over three lines", "[a\nb \\_ c\nd](" + address + ")\n", len(address)},
		{"an image in a link", "[a ![b](/i)](" + address + ")\n", 2*len(address) + len("/i")},
		{"a link around one whole image", "[![b](/i)](" + address + " \"" + title + "\")\n", link + len("/i")},
		{"a link around one whole image without a description", "[![](/i)](" + address + " \"" + title + "\")\n", link + len("/i")},
		{"a use around one whole image without a description", "[![](/i)][r]" + definition, link + len("/i")},
		{"a link of no text", "[](" + address + ")\n", len(address)},
		{"a bare address", "https://example.com/a\n", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, limit := range []int{row.bytes, row.bytes - 1} {
				budget := NewWriteBudget()
				budget.elements.linkLimit = limit
				if _, _, err := displayRoot([]byte(row.markdown), false, budget, displayDefinitions{}); (err == nil) != (limit == row.bytes) {
					t.Errorf("a read of %q in a bound of %d bytes answers %v, and its links hold %d", row.markdown, limit, err, row.bytes)
				}
			}
		})
	}
}

func TestADisplayReadsBlocksShareItsLinkBound(t *testing.T) {
	t.Parallel()
	budget := NewWriteBudget()
	budget.elements.linkLimit = len("/first") + len("/second") - 1
	drawn := func(part string) string {
		encoded, err := json.Marshal((&Node{Type: "doc", Children: displaySpanNodes([]byte(part), 0, budget, displayDefinitions{}, DisplayBody, unvisitedDisplay{})}).toDisplayJSON())
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	if first := drawn("[a](/first)\n"); !strings.Contains(first, `"href":"/first"`) {
		t.Errorf("a first block within the bound is drawn as %s, want its link", first)
	}
	if second := drawn("[b](/second)\n"); !strings.Contains(second, `"text":"[b](/second)"`) {
		t.Errorf("a second block that passes the bound is drawn as %s, want its text", second)
	}
}

const usesAtTheLinkBound = 256

func usesOfALink(uses int) string {
	address := "/" + strings.Repeat("a", MaxDisplayLinkBytes/usesAtTheLinkBound-1)
	return strings.Repeat("[x][r] ", uses) + "\n\n[r]: " + address + "\n"
}

func TestADisplayReadPastItsLinkBoundDrawsTheTextAsWritten(t *testing.T) {
	t.Parallel()
	links := 0
	Walk(ReadForDisplay(usesOfALink(usesAtTheLinkBound), DisplayBody), func(node *Node) bool {
		if len(node.Marks) == 1 && node.Marks[0].Type == "link" {
			links++
		}
		return true
	})
	if links != usesAtTheLinkBound {
		t.Errorf("a text whose links hold the bound's %d bytes is drawn with %d links, want %d", MaxDisplayLinkBytes, links, usesAtTheLinkBound)
	}
	past := usesOfALink(usesAtTheLinkBound + 1)
	if drawn := ReadForDisplay(past, DisplayBody); !drawn.Equal(literalDocument(past)) {
		t.Errorf("a text of one link more is not drawn as it was written")
	}
}

func TestADisplayReadPastItsLinkBoundInLinksAroundImagesDrawsTheTextAsWritten(t *testing.T) {
	t.Parallel()
	const uses = 256
	address := "/" + strings.Repeat("&amp;", (MaxDisplayLinkBytes/uses-1)/len("&amp;"))
	markdown := func(uses int) string { return strings.Repeat("[![](i)][r] ", uses) + "\n\n[r]: " + address + "\n" }
	linked := 0
	Walk(ReadForDisplay(markdown(uses/2), DisplayBody), func(node *Node) bool {
		if image, ok := node.Attrs.Core.(ImageAttrs); ok && len(image.Link.Value()) == 1+(len(address)-1)/len("&amp;") {
			linked++
		}
		return true
	})
	if linked != uses/2 {
		t.Errorf("a text within the bound is drawn with %d linked images, want %d", linked, uses/2)
	}
	past := markdown(uses + 1)
	if drawn := ReadForDisplay(past, DisplayBody); !drawn.Equal(literalDocument(past)) {
		t.Errorf("a text past the bound is not drawn as it was written")
	}
}

func TestATextPastTheLinkBoundHidesNoTaskFormComment(t *testing.T) {
	t.Parallel()
	const form = "- [ ] <!-- -->\n"
	if reading := ReadTaskFormComments(form); len(reading.Comments) != 1 || !reading.Comments[0].Form {
		t.Fatalf("%q reads as %+v, want one form's comment", form, reading)
	}
	past := form + "\n" + usesOfALink(usesAtTheLinkBound+1)
	if reading := ReadTaskFormComments(past); !reading.Unread || len(reading.Comments) != 0 {
		t.Errorf("a text past the link bound reads %d comments, unread %v, want it unread", len(reading.Comments), reading.Unread)
	}
}
