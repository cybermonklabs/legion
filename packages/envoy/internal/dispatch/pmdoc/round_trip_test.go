package pmdoc

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// The five writers that write their text as it stands: a front-matter node's text,
// an inline HTML node's value, a code block's language, a link's or an image's title, and a code
// span's text. A tree markdown spells is written so both parses read it back as written; a tree no
// markdown spells is written in its nearest spelling, whose tree Spell returns with the loss.

func roundTripDoc(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }

func roundTripParagraph(children ...*Node) *Node {
	return &Node{Type: "paragraph", Children: children}
}

func roundTripText(text string) *Node { return &Node{Type: "text", Text: text} }

func roundTripCode(text string) *Node {
	return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "inlineCode"}}}
}

func roundTripLink(text, title string) *Node {
	return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://u.test"), Title: Some(title)}}}}}
}

func roundTripHTML(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

func roundTripHeading(level int, children ...*Node) *Node {
	return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}, Children: children}
}

func roundTripCodeBlock(language, text string) *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{roundTripText(text)}}
}

func roundTripFrontmatter(text string) *Node {
	return &Node{Type: "frontmatter", Children: []*Node{roundTripText(text)}}
}

func roundTripHardBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

// roundTripContexts are the blocks an inline shape is written in: each template's `X` is the
// shape's nodes.
var roundTripContexts = []struct{ name, template string }{
	{"paragraph", "X\n"},
	{"ATX heading", "### X\n"},
	{"setext heading", "a\\\nX\n===\n"},
	{"level-one heading", "# X\n"},
	{"table cell", "| h |\n| --- |\n| X |\n"},
	{"list item", "- X\n"},
	{"quote", "> X\n"},
}

// inContext is template's tree with its `X` text node replaced by nodes.
func inContext(t *testing.T, template string, nodes ...*Node) *Node {
	t.Helper()
	doc, err := Parse(template)
	if err != nil {
		t.Fatalf("parse %q: %v", template, err)
	}
	var replace func(*Node) bool
	replace = func(node *Node) bool {
		for index, child := range node.Children {
			if child.Type == "text" && child.Text == "X" {
				node.Children = slices.Concat(node.Children[:index], nodes, node.Children[index+1:])
				return true
			}
			if replace(child) {
				return true
			}
		}
		return false
	}
	if !replace(doc) {
		t.Fatalf("template %q holds no X", template)
	}
	return doc
}

// lossKey is a loss as a row names it: its writer, shape and cause.
func lossKeys(losses []Loss) []string {
	keys := make([]string, 0, len(losses))
	for _, loss := range losses {
		keys = append(keys, loss.Writer+"/"+loss.Shape+"/"+loss.Cause)
	}
	slices.Sort(keys)
	return keys
}

// requireReadsBack fails unless both parses of markdown read it back as want, block ids aside.
func requireReadsBack(t *testing.T, markdown string, want *Node) {
	t.Helper()
	wanted := asWritten(want)
	for _, parse := range []struct {
		name string
		read func(string) (*Node, error)
	}{
		{"ParseRendering", ParseRendering},
		{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
	} {
		back, err := parse.read(markdown)
		if err != nil || !back.Equal(wanted) {
			got, _ := back.JSON()
			wantJSON, _ := wanted.JSON()
			t.Fatalf("%s(%q) = %s, %v, want %s", parse.name, markdown, got, err, wantJSON)
		}
	}
}

// requireSpelling holds tree's spelling to markdown, its losses to losses (writer/shape, each the
// nearest spelling's) and both parses to lossy where it is not nil, and to tree otherwise; Spell's
// tree reads as that tree, and spelling it again loses nothing.
func requireSpelling(t *testing.T, tree *Node, markdown string, lossy *Node, losses ...string) {
	t.Helper()
	rendered, err := Render(tree)
	if err != nil || rendered != markdown {
		t.Fatalf("Render() = %q, %v, want %q", rendered, err, markdown)
	}
	want := tree
	if lossy != nil {
		want = lossy
	}
	requireReadsBack(t, rendered, want)
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	spelling, err := Spell(valid, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantLosses := slices.Clone(losses)
	for index := range wantLosses {
		wantLosses[index] += "/" + CauseNearestSpelling
	}
	slices.Sort(wantLosses)
	if got := lossKeys(spelling.Losses); !slices.Equal(got, wantLosses) {
		t.Fatalf("Spell() lost %q, want %q", got, wantLosses)
	}
	if !asWritten(spelling.Tree).Equal(asWritten(want)) {
		got, _ := spelling.Tree.JSON()
		wantJSON, _ := want.JSON()
		t.Fatalf("Spell().Tree = %s, want %s", got, wantJSON)
	}
	if spelling.Rendered && spelling.Markdown != markdown {
		t.Fatalf("Spell().Markdown = %q, want %q", spelling.Markdown, markdown)
	}
	again, err := ValidateDocument(spelling.Tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	if respelled, err := Spell(again, 0); err != nil || len(respelled.Losses) != 0 {
		t.Fatalf("Spell(Spell().Tree) lost %v, %v, want nothing", respelled.Losses, err)
	}
}

// everyTitleSpelling is every spelling of title in each of the three delimiters, each line feed
// raw, raw before a backslash, or `&#10;`, and each carriage return `&#13;`.
func everyTitleSpelling(title string, escapePipes bool) []string {
	var spellings []string
	for _, delimiter := range []byte{'"', '\'', '('} {
		lines := titleLines(title, delimiter, escapePipes)
		choices := make([]int, len(lines)-1)
		for {
			var written strings.Builder
			written.WriteString(" " + string(delimiter) + lines[0])
			for feed, choice := range choices {
				next := lines[feed+1]
				switch choice {
				case titleRaw:
					written.WriteString("\n" + next)
				case titleBackslash:
					if next == "" {
						written.WriteString("\n" + next)
						continue
					}
					backslashed, ok := titleBackslashed(next)
					if !ok {
						backslashed = next
					}
					written.WriteString("\n" + backslashed)
				default:
					written.WriteString("&#10;" + next)
				}
			}
			written.WriteByte(titleCloser(delimiter))
			spellings = append(spellings, written.String())
			at := 0
			for at < len(choices) && choices[at] == titleReference {
				choices[at] = titleRaw
				at++
			}
			if at == len(choices) {
				break
			}
			choices[at]++
		}
	}
	return spellings
}

func TestEachWriterSpellsItsTextOrItsNearestSpelling(t *testing.T) {
	t.Parallel()
	t.Run("the six shapes of c-round-trip", func(t *testing.T) {
		t.Parallel()
		requireSpelling(t,
			roundTripDoc(roundTripFrontmatter("---\n---\n- one\n---"), roundTripParagraph(roundTripText("after"))),
			"---\n ---\n- one\n---\n\nafter\n",
			roundTripDoc(roundTripFrontmatter("---\n ---\n- one\n---"), roundTripParagraph(roundTripText("after"))),
			"frontmatter/fence-line")
		requireSpelling(t,
			roundTripDoc(roundTripParagraph(roundTripHTML("~~~")), roundTripParagraph(roundTripText("after"))),
			"\\~~~\n\nafter\n",
			roundTripDoc(roundTripParagraph(roundTripText("~~~")), roundTripParagraph(roundTripText("after"))),
			"html/not-one-construct")
		requireSpelling(t, roundTripDoc(roundTripCodeBlock("a\nb", "x")), "```a&#10;b\nx\n```\n", nil)
		requireSpelling(t, roundTripDoc(roundTripCodeBlock("~~a`b", "x")), "~~~\\~~a`b\nx\n~~~\n", nil)
		requireSpelling(t, roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb"))), "see [x](https://u.test \"a\n&#10;b\")\n", nil)
		requireSpelling(t,
			roundTripDoc(roundTripParagraph(roundTripCode("a\n~~~\nb"))),
			"`a ~~~\nb`\n",
			roundTripDoc(roundTripParagraph(roundTripCode("a ~~~\nb"))),
			"code/line-feed")
	})

	// The controls: each reads back in the bytes the release before writes, and keeps them:
	// ParseForWrite takes them, and they render again byte for byte.
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			tree *Node
			want string
		}{
			{"a title a\\nb in a paragraph", roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\nb"))), "see [x](https://u.test \"a\nb\")\n"},
			{"a title a\\nb in a quote", roundTripDoc(&Node{Type: "blockquote", Children: []*Node{roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\nb"))}}), "> see [x](https://u.test \"a\nb\")\n"},
			{"a title a\\n2. b in a paragraph", roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n2. b"))), "see [x](https://u.test \"a\n2. b\")\n"},
			{"a title a  \\nb in a paragraph", roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a  \nb"))), "see [x](https://u.test \"a  \nb\")\n"},
			{"a title a  \\nb in a quote", roundTripDoc(&Node{Type: "blockquote", Children: []*Node{roundTripParagraph(roundTripText("see "), roundTripLink("x", "a  \nb"))}}), "> see [x](https://u.test \"a  \nb\")\n"},
			{"a title a\\nb in a level-one heading holding a hard break", roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripLink("x", "a\nb"))), "h\\\n[x](https://u.test \"a\nb\")\n===\n"},
			{"an inner tab in a language", roundTripDoc(roundTripCodeBlock("a\tb", "x")), "```a\tb\nx\n```\n"},
			{"the language c++", roundTripDoc(roundTripCodeBlock("c++", "x")), "```c++\nx\n```\n"},
			{"a backtick in a language under tildes", roundTripDoc(roundTripCodeBlock("a`b", "x")), "~~~a`b\nx\n~~~\n"},
			{"a leading tilde in a language under backticks", roundTripDoc(roundTripCodeBlock("~note", "x")), "```~note\nx\n```\n"},
			{"a code span c\\nd in a paragraph", roundTripDoc(roundTripParagraph(roundTripCode("c\nd"))), "`c\nd`\n"},
			{"a code span c\\n    ~~~\\nd in a paragraph", roundTripDoc(roundTripParagraph(roundTripCode("c\n    ~~~\nd"))), "`c\n    ~~~\nd`\n"},
			{"a code span c\\nd in a level-one heading holding a hard break", roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripCode("c\nd"))), "h\\\n`c\nd`\n===\n"},
			{"an HTML span", roundTripDoc(roundTripParagraph(roundTripHTML("<b>"), roundTripText("bold"), roundTripHTML("</b>"))), "<b>bold</b>\n"},
			{"an HTML tag first", roundTripDoc(roundTripParagraph(roundTripHTML("<b>"), roundTripText("x"))), "<b>x\n"},
			{"a complete tag first, an HTML tag after it", roundTripDoc(roundTripParagraph(roundTripHTML(`<a id="x">`), roundTripHTML("</a>"), roundTripText("x"))), "<a id=\"x\"></a>x\n"},
			{"a complete tag first, a code span after it", roundTripDoc(roundTripParagraph(roundTripHTML(`<a id="x">`), roundTripCode("c"))), "<a id=\"x\">`c`\n"},
			{"an HTML tag across a line", roundTripDoc(roundTripParagraph(roundTripText("x "), roundTripHTML("<span\ntitle=\"x\">"), roundTripText(" y"))), "x <span\ntitle=\"x\"> y\n"},
			{"front matter a: 1", roundTripDoc(roundTripFrontmatter("---\na: 1\n---"), roundTripParagraph(roundTripText("x"))), "---\na: 1\n---\n\nx\n"},
			{"front matter of two lines", roundTripDoc(roundTripFrontmatter("---\na\nb\n---"), roundTripParagraph(roundTripText("x"))), "---\na\nb\n---\n\nx\n"},
		} {
			t.Run(row.name, func(t *testing.T) {
				requireSpelling(t, row.tree, row.want, nil)
				if base, err := BaseBytes(row.tree); err != nil || base != row.want {
					t.Fatalf("BaseBytes() = %q, %v, want the base's %q", base, err, row.want)
				}
				written, err := ParseForWrite(row.want, nil)
				if err != nil {
					t.Fatalf("ParseForWrite(%q): %v", row.want, err)
				}
				if again, err := Render(written); err != nil || again != row.want {
					t.Fatalf("Render(ParseForWrite(%q)) = %q, %v, want it byte for byte", row.want, again, err)
				}
			})
		}
	})

	// The shortest faithful spelling: no shorter spelling of the same title, over each line feed's
	// three spellings and the three delimiters, reads back.
	t.Run("shortest faithful spelling", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, title, want string
		}{
			{"a blank line", "a\n\nb", ` "a` + "\n" + `&#10;b"`},
			{"two blank lines", "a\n\n\nb", ` "a` + "\n" + `&#10;` + "\n" + `b"`},
			{"a line opening with #", "a\n# b", ` "a` + "\n" + `\# b"`},
			{"a line opening with ~~~", "a\n~~~ b", ` "a` + "\n" + `\~~~ b"`},
			{"a line opening with <div>", "a\n<div>b", ` "a` + "\n" + `\<div>b"`},
			{"a line opening with a footnote definition", "a\n[^n]: b", ` "a` + "\n" + `\[^n]: b"`},
			{"a line ===", "a\n===\nb", ` "a` + "\n" + `\===` + "\n" + `b"`},
			{"a line opening with -", "a\n- b", ` "a` + "\n" + `\- b"`},
			{"a line opening with 1.", "a\n1. b", ` "a` + "\n" + `1\. b"`},
			{"a line opening with >", "a\n> b", ` "a` + "\n" + `\> b"`},
			{"a line opening with :::", "a\n:::x\nb", ` "a` + "\n" + `\:::x` + "\n" + `b"`},
			{"a line opening with spaces", "a\n  b", ` "a&#10;  b"`},
			{"a quote and a blank line", "a\"\n\nb", ` 'a"` + "\n" + `&#10;b'`},
			{"a title that reads back keeps its quotes", "a\nb", ` "a` + "\n" + `b"`},
		} {
			t.Run(row.name, func(t *testing.T) {
				tree := roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", row.title)))
				prefix, suffix := "see [x](https://u.test", ")\n"
				requireSpelling(t, tree, prefix+row.want+suffix, nil)
				for _, spelling := range everyTitleSpelling(row.title, false) {
					if len(spelling) >= len(row.want) {
						continue
					}
					markdown := prefix + spelling + suffix
					back, err := ParseRendering(markdown)
					written, writeErr := ParseForWrite(markdown, nil)
					if err == nil && writeErr == nil && back.Equal(asWritten(tree)) && written.Equal(asWritten(tree)) {
						t.Fatalf("the shorter spelling %q reads back as %q's tree, want %q the shortest", spelling, row.title, row.want)
					}
				}
			})
		}
		// A level-one heading holding a title with a line feed is shorter setext.
		requireSpelling(t, roundTripDoc(roundTripHeading(1, roundTripLink("x", "a\nb"))), "[x](https://u.test \"a\nb\")\n===\n", nil)
	})

	// Every shape in every block it can stand in reads back as written, or as its nearest spelling's
	// tree where no markdown spells it, and spelling that tree again loses nothing.
	t.Run("every shape in every block", func(t *testing.T) {
		t.Parallel()
		shapes := []struct {
			name  string
			nodes func() []*Node
		}{
			{"a title holding a line feed", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\nb")} }},
			{"a title holding a blank line", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\n\nb")} }},
			{"a title holding a carriage return", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\rb")} }},
			{"a title opening a line with a block", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\n# b\n- c\n> d")} }},
			{"an image's title holding a blank line", func() []*Node {
				return []*Node{roundTripText("see "), {Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Some("a\n\nb")}}}}
			}},
			{"a linked image's link title holding a blank line", func() []*Node {
				return []*Node{roundTripText("see "), {Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Null[string](), Link: Some("https://u.test"), LinkTitle: Some("a\n\nb")}}}}
			}},
			{"a code span holding a line feed", func() []*Node { return []*Node{roundTripCode("c\nd")} }},
			{"a code span holding a fence line", func() []*Node { return []*Node{roundTripCode("a\n~~~\nb")} }},
			{"a code span holding a carriage return", func() []*Node { return []*Node{roundTripCode("a\rb")} }},
			{"an HTML value that is no construct", func() []*Node { return []*Node{roundTripText("x "), roundTripHTML("~~~")} }},
			{"an HTML comment holding a fence line", func() []*Node { return []*Node{roundTripText("x "), roundTripHTML("<!--\n~~~\n-->")} }},
			{"an HTML value holding a carriage return", func() []*Node { return []*Node{roundTripText("x "), roundTripHTML("<span\rtitle=\"x\">")} }},
		}
		for _, context := range roundTripContexts {
			for _, shape := range shapes {
				t.Run(context.name+"/"+shape.name, func(t *testing.T) {
					tree := inContext(t, context.template, shape.nodes()...)
					valid, err := ValidateDocument(tree, "test")
					if err != nil {
						t.Fatal(err)
					}
					spelling, err := Spell(valid, 0)
					if err != nil {
						t.Fatal(err)
					}
					markdown, err := Render(tree)
					if err != nil {
						t.Fatal(err)
					}
					requireReadsBack(t, markdown, spelling.Tree)
					for _, loss := range spelling.Losses {
						if loss.Writer == WriterTitle || loss.Writer == WriterLanguage {
							t.Fatalf("Spell() lost %v of a writer markdown always spells", loss)
						}
					}
					again, err := ValidateDocument(spelling.Tree, "test")
					if err != nil {
						t.Fatal(err)
					}
					if respelled, err := Spell(again, 0); err != nil || len(respelled.Losses) != 0 {
						t.Fatalf("Spell(Spell().Tree) lost %v, %v, want nothing", respelled.Losses, err)
					}
				})
			}
		}
	})

	t.Run("front matter that is not the first block is a code block", func(t *testing.T) {
		t.Parallel()
		requireSpelling(t,
			roundTripDoc(roundTripParagraph(roundTripText("x")), roundTripFrontmatter("---\na: 1\n---")),
			"x\n\n```\n---\na: 1\n---\n```\n",
			roundTripDoc(roundTripParagraph(roundTripText("x")), &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{roundTripText("---\na: 1\n---")}}),
			"frontmatter/not-first")
		requireSpelling(t,
			roundTripDoc(roundTripFrontmatter("x"), roundTripParagraph(roundTripText("after"))),
			"---\nx\n---\n\nafter\n",
			roundTripDoc(roundTripFrontmatter("---\nx\n---"), roundTripParagraph(roundTripText("after"))),
			"frontmatter/missing-fence")
		requireSpelling(t,
			roundTripDoc(roundTripFrontmatter("---\r\na: 1\r\n---"), roundTripParagraph(roundTripText("after"))),
			"---\na: 1\n---\n\nafter\n",
			roundTripDoc(roundTripFrontmatter("---\na: 1\n---"), roundTripParagraph(roundTripText("after"))),
			"frontmatter/carriage-return")
	})

	// The fallbacks: from the document's end, each node holding one of the five writers' shapes
	// takes its own fallback until the rendering fits.
	t.Run("fallbacks", func(t *testing.T) {
		t.Parallel()
		filler := roundTripParagraph(roundTripText(strings.Repeat("filler ", 40)))
		spell := func(t *testing.T, tree *Node, room int) DocumentSpelling {
			t.Helper()
			valid, err := ValidateDocument(tree, "test")
			if err != nil {
				t.Fatal(err)
			}
			spelling, err := Spell(valid, room)
			if err != nil {
				t.Fatal(err)
			}
			if !spelling.Fits || len(spelling.Markdown) > room {
				t.Fatalf("Spell() = %d bytes, fits %v, want at most %d", len(spelling.Markdown), spelling.Fits, room)
			}
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			return spelling
		}
		t.Run("the rule loses more than the fewest", func(t *testing.T) {
			// One blank line written as spaces would fit; the node's fallback writes all three so.
			// Every render writes a title's carriage return as `&#13;`, the base's too, so blank
			// lines are the title's shape that the fallback shortens.
			tree := roundTripDoc(filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb\n\nc\n\nd")))
			faithful, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			spelling := spell(t, tree, len(faithful)-1)
			want := roundTripDoc(filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a  b  c  d")))
			if !asWritten(spelling.Tree).Equal(asWritten(want)) {
				got, _ := spelling.Tree.JSON()
				t.Fatalf("Spell().Tree = %s, want each line feed a space", got)
			}
			if got := lossKeys(spelling.Losses); !slices.Equal(got, []string{"title/line-break/bound"}) {
				t.Fatalf("Spell() lost %q, want the title's line breaks, bound", got)
			}
		})
		t.Run("the rule walks from the document's end", func(t *testing.T) {
			// Either node's fallback alone fits; only the later one takes it.
			tree := roundTripDoc(roundTripCodeBlock("a\nb", "x"), filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb")))
			faithful, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			spelling := spell(t, tree, len(faithful)-3)
			want := roundTripDoc(roundTripCodeBlock("a\nb", "x"), filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a  b")))
			if !asWritten(spelling.Tree).Equal(asWritten(want)) {
				got, _ := spelling.Tree.JSON()
				t.Fatalf("Spell().Tree = %s, want the code block's language kept and the title's line breaks spaces", got)
			}
			if got := lossKeys(spelling.Losses); !slices.Equal(got, []string{"title/line-break/bound"}) {
				t.Fatalf("Spell() lost %q, want the later title alone, bound", got)
			}
		})
		t.Run("front matter x", func(t *testing.T) {
			tree := roundTripDoc(roundTripFrontmatter("x"), filler)
			base, err := BaseBytes(tree)
			if err != nil {
				t.Fatal(err)
			}
			spelling := spell(t, tree, len(base))
			want := roundTripDoc(roundTripParagraph(roundTripText("x")), filler)
			if !asWritten(spelling.Tree).Equal(asWritten(want)) {
				got, _ := spelling.Tree.JSON()
				t.Fatalf("Spell().Tree = %s, want the front matter's x a paragraph", got)
			}
			if got := lossKeys(spelling.Losses); !slices.Equal(got, []string{"frontmatter/paragraph-text/bound"}) {
				t.Fatalf("Spell() lost %q, want the front matter, bound", got)
			}
		})
		t.Run("no fallback fits", func(t *testing.T) {
			tree := roundTripDoc(filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb")))
			valid, err := ValidateDocument(tree, "test")
			if err != nil {
				t.Fatal(err)
			}
			spelling, err := Spell(valid, 10)
			if err != nil || spelling.Fits || len(spelling.Losses) != 0 {
				t.Fatalf("Spell() fits %v, lost %v, %v, want the faithful spelling, not fitting", spelling.Fits, spelling.Losses, err)
			}
		})
		// Over the corpus and layout_test.go's generated documents, each node's fallback changes
		// that node alone, and once every node holds its fallback the rendering is no longer than
		// the base's bytes (a document holding no linked image, whose link the base drops).
		t.Run("each fallback over the corpus", func(t *testing.T) {
			documents := roundTripCorpus(t)
			documents = append(documents, generatedDocument(t, 1<<14))
			for index, doc := range documents {
				candidates := fallbackCandidates(doc)
				all := doc
				for _, candidate := range candidates {
					applied := candidate.apply(doc)
					if changed := changedPaths(doc, applied); !pathsOn(changed, candidate) {
						t.Fatalf("document %d: the fallback of the node at %v changed %v", index, candidate.path, changed)
					}
					all = candidate.apply(all)
				}
				if BaseFormDiffers(doc) {
					continue
				}
				fallen, err := Render(all)
				if err != nil {
					t.Fatalf("document %d: %v", index, err)
				}
				base, err := BaseBytes(doc)
				if err != nil {
					t.Fatalf("document %d: %v", index, err)
				}
				if len(fallen) > len(base) {
					t.Fatalf("document %d: every fallback renders %d bytes, past the base's %d", index, len(fallen), len(base))
				}
			}
		})
	})
}

// roundTripCorpus is every corpus document's tree, read back as a rendering, with
// writer-spellings.md's shapes no markdown spells added to its trees.
func roundTripCorpus(t *testing.T) []*Node {
	t.Helper()
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	var documents []*Node
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := ParseRendering(string(markdown))
		if err != nil {
			continue
		}
		documents = append(documents, doc)
	}
	documents = append(documents,
		roundTripDoc(roundTripFrontmatter("x"), roundTripParagraph(roundTripHTML("~~~")), roundTripParagraph(roundTripCode("a\n~~~\nb")),
			roundTripCodeBlock("a b", "x"), roundTripHeading(2, roundTripLink("x", "a\n\nb"))))
	return documents
}

// changedPaths is the path of each node of after that is not the node of before at the same place.
func changedPaths(before, after *Node) [][]int {
	var changed [][]int
	var walk func(before, after *Node, path []int)
	walk = func(before, after *Node, path []int) {
		if before == after {
			return
		}
		changed = append(changed, slices.Clone(path))
		if len(before.Children) != len(after.Children) {
			return
		}
		for index := range before.Children {
			walk(before.Children[index], after.Children[index], append(path, index))
		}
	}
	walk(before, after, nil)
	return changed
}

// pathsOn reports whether every path is the candidate's node or a node under it (a block's
// fallback is a node of its own), a path on the way to it, or, for an inline candidate, one of its
// textblock's inline nodes from to.
func pathsOn(paths [][]int, candidate fallbackCandidate) bool {
	target := candidate.path
	for _, path := range paths {
		switch {
		case len(path) <= len(target) && slices.Equal(path, target[:len(path)]):
		case candidate.to == candidate.from && slices.Equal(path[:len(target)], target):
		case candidate.to > candidate.from && len(path) == len(target)+1 && slices.Equal(path[:len(target)], target) &&
			path[len(target)] >= candidate.from && path[len(target)] < candidate.to:
		default:
			return false
		}
	}
	return true
}

// TestItemCountBoundsWhatUpdateInserts holds pmdoc.ItemCount to its bound: over the corpus, the
// clocks pmdoc.Update inserts to bring one tree to another, a block of it replaced, are at most the
// item count of the block that replaces it (settlement's estimate, repairSpelling).
func TestItemCountBoundsWhatUpdateInserts(t *testing.T) {
	t.Parallel()
	clocks := func(doc *crdt.Doc) uint64 {
		var sum uint64
		for _, clock := range doc.StateVector() {
			sum += clock
		}
		return sum
	}
	documents := roundTripCorpus(t)
	rng := rand.New(rand.NewPCG(7, 37))
	for index, tree := range documents {
		if len(tree.Children) < 2 {
			continue
		}
		for range min(4, len(tree.Children)) {
			at := rng.IntN(len(tree.Children))
			donor := documents[rng.IntN(len(documents))]
			block := donor.Children[rng.IntN(len(donor.Children))]
			if spelled, _ := spelledTree(roundTripDoc(block)); spelled.Children[0] != block {
				block = spelled.Children[0]
			}
			next := &Node{Type: "doc", Children: slices.Clone(tree.Children)}
			next.Children[at] = block
			if next.Validate() != nil {
				continue
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment("prosemirror")
			if err := doc.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, tree, tree) }); err != nil {
				t.Fatalf("document %d: write it: %v", index, err)
			}
			before := clocks(doc)
			if err := doc.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, next, next) }); err != nil {
				t.Fatalf("document %d: replace block %d: %v", index, at, err)
			}
			items, err := ItemCount(block)
			if err != nil {
				t.Fatal(err)
			}
			if inserted := clocks(doc) - before; inserted > uint64(items) {
				t.Fatalf("document %d: replacing block %d inserted %d clocks, past its item count %d", index, at, inserted, items)
			}
		}
	}
}

// LossyAsBaseBytes writes a node no markdown spells as the release before wrote it and every other
// node as Render writes it: beside a title whose blank line Render spells, an HTML value `~~~` alone
// in a paragraph is written as it stands, where Render writes its nearest spelling.
func TestLossyAsBaseBytesWritesOnlyTheLossyNodeAsTheBaseDid(t *testing.T) {
	t.Parallel()
	tree := roundTripDoc(
		roundTripParagraph(roundTripHTML("~~~")),
		roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb")),
	)
	const spellable = "see [x](https://u.test \"a\n&#10;b\")\n"
	if rendered, err := Render(tree); err != nil || rendered != "\\~~~\n\n"+spellable {
		t.Fatalf("Render() = %q, %v, want the HTML value's nearest spelling beside the title's faithful one", rendered, err)
	}
	if lossy, err := LossyAsBaseBytes(tree); err != nil || lossy != "~~~\n\n"+spellable {
		t.Fatalf("LossyAsBaseBytes() = %q, %v, want the HTML value as it stands beside the title's faithful spelling", lossy, err)
	}
}
