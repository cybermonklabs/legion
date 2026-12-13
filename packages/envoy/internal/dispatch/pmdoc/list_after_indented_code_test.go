package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

// A list opens on the line after indented code even where its first item could not interrupt a
// paragraph, as the browser editor's parser reads it with micromark's pull request 273: indented
// code ends where the line's container opens. Go reads each such list as the engine does, in every
// container that can hold the code, and keeps the lines the engine's item goes on to hold past an
// empty item nested in it (emptyItemGuard's pastCodeAttr). Where no indented code is open before
// the list, Go still refuses the empty item it cannot read as the engine does
// (emptyItemEndsOuterItem), as it did before: the correction relaxes no refusal outside its class.
func TestAListAfterIndentedCodeReadsAsTheEngineReadsIt(t *testing.T) {
	t.Parallel()
	read := []struct{ name, markdown string }{
		{"an item numbered 2 after a blank line", "    code\n\n2. word\n"},
		{"a marker line holding nothing, then its words", "    code\n-\n  word\n"},
		{"an item numbered 2 on the next line", "    code\n2. word\n"},
		{"an item numbered 01", "    code\n\n01. word\n"},
		{"an item holding an empty item, then its words", "    code\n- -\n\n  text\n"},
		{"an item holding an empty ordered item numbered 2", "    code\n- 2.\n\n  text\n"},
		{"an item holding an empty item with no blank line after it", "    code\n- -\n  text\n"},
		{"in a quote", ">     code\n> - -\n>\n>   text\n"},
		{"in a bullet item", "- a\n\n      code\n  - -\n\n    text\n"},
		{"in an ordered item", "1. a\n\n       code\n   - -\n\n     text\n"},
		{"in a quote in an ordered item", "1. a\n\n       code\n   > - -\n   >\n   >   text\n"},
		{"in a footnote definition", "x[^f]\n\n[^f]: a\n\n        code\n    - -\n\n      text\n"},
		{"in a typed block", ":::callout{kind=\"note\" title=\"T\"}\n    code\n- -\n\n  text\n:::\n"},
		{"in a typed block in a quote", "> :::callout{kind=\"note\" title=\"T\"}\n>     code\n> - -\n>\n>   text\n> :::\n"},
		{"after a paragraph, an item numbered 2 is the paragraph's", "a\n2. b\n"},
		{"after a paragraph, an item numbered 01 is the paragraph's", "a\n01. b\n"},
	}
	refused := []struct{ name, markdown string }{
		{"an item holding an empty item, with no code before it", "- -\n\n  text\n"},
		{"the same in a quote", "> - -\n>\n>   text\n"},
		{"after code that a quote opened a line earlier ended", "    code\n>\n> - -\n>\n>   text\n"},
		{"after fenced code", "```\ncode\n```\n- -\n\n  text\n"},
	}
	readers := []struct {
		name  string
		parse func(string) (*Node, error)
	}{
		{"Parse", Parse},
		{"ParseRendering", ParseRendering},
		{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
	}
	markdowns := make([]string, len(read))
	for index, row := range read {
		markdowns[index] = row.markdown
	}
	readings := engineReadings(t, markdowns)
	for index, row := range read {
		t.Run(row.name, func(t *testing.T) {
			for _, reader := range readers {
				got, err := reader.parse(row.markdown)
				if err != nil {
					t.Fatalf("%s(%q) = %v", reader.name, row.markdown, err)
				}
				if want := readings[index]; want == nil || !got.Equal(want) {
					g, _ := got.JSON()
					w, _ := want.JSON()
					t.Errorf("%s(%q)\n  got: %s\n want the engine's: %s", reader.name, row.markdown, g, w)
				}
			}
		})
	}
	for _, row := range refused {
		t.Run(row.name, func(t *testing.T) {
			for _, reader := range readers {
				_, err := reader.parse(row.markdown)
				if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "an empty list item followed by a blank line") {
					t.Errorf("%s(%q) = %v, want the refusal of an empty item that ends the item around it", reader.name, row.markdown, err)
				}
			}
		})
	}
}
