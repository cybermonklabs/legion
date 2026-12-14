package pmdoc

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// directiveLikeTextFixture is testdata/directive-like-text.json, which the browser editor's
// writers and strict reader are held to as well
// (packages/proof-editor/tests/directive-like-text.test.ts). Each row puts a text in a block - its
// context's markdown with the word directiveLikeTextPlace read and replaced by the text - and
// gives the bytes each writer writes for that document, so each language reads the other writer's
// bytes as well as its own. Each reading is a markdown and whether a reader refuses it, which
// both readers answer alike.
type directiveLikeTextFixture struct {
	Contexts map[string]string `json:"contexts"`
	Rows     []struct {
		Context string `json:"context"`
		Text    string `json:"text"`
		Browser string `json:"browser"`
		Go      string `json:"go"`
	} `json:"rows"`
	Readings []struct {
		Markdown string `json:"markdown"`
		Refused  bool   `json:"refused"`
	} `json:"readings"`
}

// readDirectiveLikeTextFixture reads testdata/directive-like-text.json.
func readDirectiveLikeTextFixture(t *testing.T) directiveLikeTextFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/directive-like-text.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture directiveLikeTextFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// directiveLikeTextPlace is the word of a context's markdown that a row's text replaces.
const directiveLikeTextPlace = "PLACE"

// leadingListMarker is a bullet list's marker that opens a markdown's first line.
var leadingListMarker = regexp.MustCompile(`^[-+*]([ \t])`)

// Both readers refuse a paragraph line that, past the whitespace it opens with, reads as a
// directive: a colon, a character a directive's name can start with and a `{` on the line, a leaf
// directive, or three colons that open no typed block (browserLineReason). A text that would be
// written as such a line is written with that colon escaped, wherever the line starts: a block's
// first line, a line after a hard break, a line after a no-break space, which only the browser
// editor's reading trims. A text that reads back as written keeps the bytes it always had:
// `10:30`, `ratio 3:2`, `at 10:30 {x}`, a line `:30 min`, a setext heading's line after a no-break
// space. Render writes the browser writer's bytes, but for the bullet that opens a list's first
// line: main's browser writer wrote `*`, and Render writes its own, the one it writes for `- x`,
// as packages/proof-editor/tests/directive-like-text.test.ts holds the browser writers to. Each
// writer's bytes, and Render's, read back as the document that was written, in this reader.
func TestDirectiveLikeTextReadsBackFromEitherWriter(t *testing.T) {
	t.Parallel()
	fixture := readDirectiveLikeTextFixture(t)
	if len(fixture.Rows) == 0 {
		t.Fatal("testdata/directive-like-text.json holds no row")
	}
	ordinary, err := Parse("- x\n")
	if err != nil {
		t.Fatalf("Parse(%q) = %v", "- x\n", err)
	}
	bullet := mustRender(t, ordinary)[:1]
	for _, row := range fixture.Rows {
		t.Run(row.Context+"/"+row.Text, func(t *testing.T) {
			t.Parallel()
			context, ok := fixture.Contexts[row.Context]
			if !ok {
				t.Fatalf("no context %q", row.Context)
			}
			doc, err := Parse(context)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", context, err)
			}
			if placed := placeDirectiveLikeText(doc, row.Text); placed != 1 {
				t.Fatalf("context %q holds %d texts holding %q, want 1", context, placed, directiveLikeTextPlace)
			}
			written := mustRender(t, doc)
			if want := leadingListMarker.ReplaceAllString(row.Browser, bullet+"${1}"); written != want {
				t.Errorf("Render wrote %q, want %q", written, want)
			}
			for _, writer := range []struct{ name, markdown string }{{"Render", written}, {"Go", row.Go}, {"browser", row.Browser}} {
				back, err := Parse(writer.markdown)
				if err != nil {
					t.Errorf("Parse of the %s writer's %q = %v", writer.name, writer.markdown, err)
					continue
				}
				if !back.Equal(doc) {
					t.Errorf("Parse of the %s writer's %q = %q, want the document written", writer.name, writer.markdown, mustRender(t, back))
				}
			}
		})
	}
}

// The readings put a directive-like line under a task item's checkbox, in a quote, in a list, in
// a footnote, on the checkbox's line or on the next one. Where the checkbox ends its line, the
// next line continues the paragraph, and the block parser refuses it where it reads as a
// directive past its containers' prefixes and less than four columns of indentation
// (unsupportedDirectiveParser), a quote's marker before it or not. The server's write path reads
// LF, CRLF and lone CR as line endings (LineFeeds). Parse of that text refuses each reading the
// fixture says is refused, and no other.
func TestDirectiveLikeReadingsAgree(t *testing.T) {
	t.Parallel()
	fixture := readDirectiveLikeTextFixture(t)
	if len(fixture.Readings) == 0 {
		t.Fatal("testdata/directive-like-text.json holds no reading")
	}
	for _, reading := range fixture.Readings {
		_, err := Parse(LineFeeds(reading.Markdown))
		if refused := err != nil; refused != reading.Refused {
			t.Errorf("Parse(LineFeeds(%q)) = %v, want refused %t", reading.Markdown, err, reading.Refused)
		}
	}
}

// placeDirectiveLikeText puts text in place of directiveLikeTextPlace in each text node of doc
// that holds it, and answers how many it changed.
func placeDirectiveLikeText(doc *Node, text string) int {
	placed := 0
	Walk(doc, func(node *Node) bool {
		if node.Type == "text" && strings.Contains(node.Text, directiveLikeTextPlace) {
			node.Text = strings.Replace(node.Text, directiveLikeTextPlace, text, 1)
			placed++
		}
		return true
	})
	return placed
}
