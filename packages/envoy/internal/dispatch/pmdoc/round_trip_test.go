package pmdoc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// roundTripPastedBreak is a hard break the browser editor pasted, which the render writes as a space.
func roundTripPastedBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
}

func roundTripQuote(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }

// roundTripItem is a tight bullet list of one item holding children, with the attributes a parse
// reads it with.
func roundTripItem(children ...*Node) *Node {
	item := &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item}}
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
	{"footnote definition", "x[^n]\n\n[^n]: X\n"},
	{"typed block", ":::callout{#c1 kind=\"note\" title=\"T\"}\nX\n:::\n"},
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

// requireSpelling holds tree's rendering to markdown, and its spelling to requireSpelledTree.
func requireSpelling(t *testing.T, tree *Node, markdown string, lossy *Node, losses ...string) {
	t.Helper()
	if rendered, err := Render(tree); err != nil || rendered != markdown {
		t.Fatalf("Render() = %q, %v, want %q", rendered, err, markdown)
	}
	requireSpelledTree(t, tree, lossy, losses...)
}

// requireSpelledTree holds tree's spelling: its losses to losses (writer/shape, each the nearest
// spelling's), Spell's tree to lossy where it is not nil and to tree otherwise, its rendering to
// Render's, both parses of that rendering to Spell's tree, and spelling that tree again to no loss.
func requireSpelledTree(t *testing.T, tree, lossy *Node, losses ...string) {
	t.Helper()
	rendered, err := Render(tree)
	if err != nil {
		t.Fatal(err)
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
	if spelling.Rendered && spelling.Markdown != rendered {
		t.Fatalf("Spell().Markdown = %q, want Render's %q", spelling.Markdown, rendered)
	}
	again, err := ValidateDocument(spelling.Tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	if respelled, err := Spell(again, 0); err != nil || len(respelled.Losses) != 0 {
		t.Fatalf("Spell(Spell().Tree) lost %v, %v, want nothing", respelled.Losses, err)
	}
}

// The spellings of a title's line feed (spelledTitle), in the order everyTitleSpelling counts them.
const (
	titleRaw = iota
	titleBackslash
	titleReference
)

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
			{"a title whose line after a backslashed one opens a block", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\n~~~\n# b")} }},
			{"a title whose line after a joined one opens a block", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a\n  ~~~\n# b")} }},
			{"a title whose line after a joined one is a delimiter row", func() []*Node { return []*Node{roundTripText("see "), roundTripLink("x", "a|b\n x\n|-|-|\nc")} }},
			{"a code span whose line after a joined one opens a block", func() []*Node { return []*Node{roundTripCode("a\n~~~\n# b\nc")} }},
			{"a code span holding a setext underline after an escaped #", func() []*Node { return []*Node{roundTripText("# "), roundTripCode("a\n===\nb")} }},
			{"a code span whose kept line a joined one makes a rule", func() []*Node { return []*Node{roundTripCode("x\n**\n*\ny")} }},
			{"a code span holding a delimiter row after a link holding a pipe", func() []*Node {
				return []*Node{{Type: "text", Text: "x", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u|v"), Title: Null[string]()}}}}}, roundTripText(" "), roundTripCode("c\n|-|-|\nd")}
			}},
			{"an HTML value whose later line is indented", func() []*Node {
				return []*Node{roundTripText("x "), roundTripHTML("<span\n  title=\"x\">"), roundTripText(" y")}
			}},
			{"an HTML value holding a ::: line", func() []*Node {
				return []*Node{roundTripText("x "), roundTripHTML("<a title=\"\n:::\n\">"), roundTripText(" y")}
			}},
			{"an HTML value holding a pipe", func() []*Node {
				return []*Node{roundTripText("x "), roundTripHTML("<b title=\"a|b\">"), roundTripText(" y")}
			}},
			{"an HTML value holding a delimiter row after a line holding a pipe", func() []*Node { return []*Node{roundTripText("a | b "), roundTripHTML("<a title=\"\n|-|-|\n\">")} }},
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

	// Each line feed of a title, a code span and an HTML value is judged after the line before it as
	// the render writes it: backslashed, joined to the line before by a reference or a space, after
	// escaped text, a pasted line break (a space) or a link's syntax, and inside the containers
	// around it.
	t.Run("each line feed is judged after the line as written", func(t *testing.T) {
		t.Parallel()
		title := func(title string) *Node { return roundTripParagraph(roundTripText("see "), roundTripLink("x", title)) }
		code := func(before []*Node, text string) *Node {
			return roundTripParagraph(append(before, roundTripCode(text))...)
		}
		typed := func(children ...*Node) *Node {
			return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: children}
		}
		footnote := func(children ...*Node) []*Node {
			return []*Node{
				roundTripParagraph(roundTripText("x"), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}}),
				{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}, Children: children},
			}
		}
		pipeLink := &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u|v"), Title: Null[string]()}}}}}
		for _, row := range []struct {
			name        string
			tree, lossy *Node
			losses      []string
		}{
			{name: "a title a\\n~~~\\n# b in a paragraph", tree: roundTripDoc(title("a\n~~~\n# b"))},
			{name: "a title a\\n~~~\\n# b in a quote", tree: roundTripDoc(roundTripQuote(title("a\n~~~\n# b")))},
			{name: "a title a\\n~~~\\n# b in a list item", tree: roundTripDoc(roundTripItem(title("a\n~~~\n# b")))},
			{name: "a title a\\n~~~\\n# b in a footnote definition", tree: roundTripDoc(footnote(title("a\n~~~\n# b"))...)},
			{name: "a title a\\n~~~\\n# b in a typed block", tree: roundTripDoc(typed(title("a\n~~~\n# b")))},
			{name: "a title a\\n~~~\\n# b in a heading written setext", tree: roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripLink("x", "a\n~~~\n# b")))},
			{name: "a title whose line after a reference opens a block", tree: roundTripDoc(title("a\n  ~~~\n# b"))},
			{name: "a title whose line after a reference is a delimiter row of that line's cells", tree: roundTripDoc(title("a|b\n x\n|-|-|\nc"))},
			{name: "text whose line after a hard break opens a fence, in a footnote definition", tree: roundTripDoc(footnote(roundTripParagraph(roundTripText("a\n~~~\nb")))...)},
			{name: "a code span a\\n~~~\\n# b\\nc", tree: roundTripDoc(code(nil, "a\n~~~\n# b\nc")),
				lossy: roundTripDoc(code(nil, "a ~~~ # b\nc")), losses: []string{"code/line-feed"}},
			{name: "a code span a\\n~~~\\n# b\\nc in a quote", tree: roundTripDoc(roundTripQuote(code(nil, "a\n~~~\n# b\nc"))),
				lossy: roundTripDoc(roundTripQuote(code(nil, "a ~~~ # b\nc"))), losses: []string{"code/line-feed"}},
			{name: "text # and a code span a\\n===\\nb", tree: roundTripDoc(code([]*Node{roundTripText("# ")}, "a\n===\nb")),
				lossy: roundTripDoc(code([]*Node{roundTripText("# ")}, "a ===\nb")), losses: []string{"code/line-feed"}},
			{name: "text # and a code span a\\n===\\nb in a level-one heading", tree: roundTripDoc(roundTripHeading(1, roundTripText("# "), roundTripCode("a\n===\nb"))),
				lossy: roundTripDoc(roundTripHeading(1, roundTripText("# "), roundTripCode("a === b"))), losses: []string{"code/line-feed"}},
			{name: "text # and a code span a\\n===\\nb in a heading written setext", tree: roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripText("# "), roundTripCode("a\n===\nb"))),
				lossy: roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripText("# "), roundTripCode("a ===\nb"))), losses: []string{"code/line-feed"}},
			{name: "a code span whose kept line a joined one makes a rule, in a list item", tree: roundTripDoc(roundTripItem(code(nil, "x\n**\n*\ny"))),
				lossy: roundTripDoc(roundTripItem(code(nil, "x ** *\ny"))), losses: []string{"code/line-feed"}},
			{name: "a code span after a pasted line break, holding a delimiter row of that line's cells", tree: roundTripDoc(code([]*Node{roundTripText("a | b"), roundTripPastedBreak()}, "c\n|-|-|\nd")),
				lossy: roundTripDoc(code([]*Node{roundTripText("a | b"), roundTripPastedBreak()}, "c |-|-|\nd")), losses: []string{"code/line-feed"}},
			{name: "a code span after a link holding a pipe, holding a delimiter row of that line's cells", tree: roundTripDoc(code([]*Node{pipeLink, roundTripText(" ")}, "c\n|-|-|\nd")),
				lossy: roundTripDoc(code([]*Node{pipeLink, roundTripText(" ")}, "c |-|-|\nd")), losses: []string{"code/line-feed"}},
			{name: "an HTML value whose later line is indented", tree: roundTripDoc(roundTripParagraph(roundTripText("x "), roundTripHTML("<span\n  title=\"x\">"), roundTripText(" y"))),
				lossy: roundTripDoc(roundTripParagraph(roundTripText("x "), roundTripHTML("<span\ntitle=\"x\">"), roundTripText(" y"))), losses: []string{"html/line-indent"}},
			{name: "an HTML value holding a ::: line in a typed block", tree: roundTripDoc(typed(roundTripParagraph(roundTripText("x "), roundTripHTML("<a title=\"\n:::\n\">"), roundTripText(" y")))),
				lossy: roundTripDoc(typed(roundTripParagraph(roundTripText("x <a title=\"\n:::\n\"> y")))), losses: []string{"html/not-one-construct"}},
			{name: "an HTML value holding a pipe in a table cell", tree: inContext(t, "| h |\n| --- |\n| X |\n", roundTripText("x "), roundTripHTML("<b title=\"a|b\">"), roundTripText(" y")),
				lossy: inContext(t, "| h |\n| --- |\n| X |\n", roundTripText("x "), roundTripHTML("<b title=\"a&#124;b\">"), roundTripText(" y")), losses: []string{"html/table-pipe"}},
			{name: "an HTML value holding a delimiter row of the cells of the line it opens on", tree: roundTripDoc(roundTripParagraph(roundTripText("a | b "), roundTripHTML("<a title=\"\n|-|-|\n\">"))),
				lossy: roundTripDoc(roundTripParagraph(roundTripText("a | b <a title=\"\n|-|-|\n\">"))), losses: []string{"html/not-one-construct"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				requireSpelledTree(t, row.tree, row.lossy, row.losses...)
			})
		}
	})

	// A line a paragraph's earlier line reads otherwise than alone, a code span's delimiter at a line
	// start, an HTML value whose text the paragraph reads otherwise, and fallbacks near the base's
	// bytes. Each is stored so that both parses read Spell's bytes back as Spell's tree, which Render
	// writes too; a shape markdown spells is stored as written, and a write within the base's bytes
	// fits.
	t.Run("a block read back as the parse reads it", func(t *testing.T) {
		t.Parallel()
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
			markdown := spelling.Markdown
			if !spelling.Rendered {
				if markdown, err = Render(tree); err != nil {
					t.Fatal(err)
				}
			}
			requireReadsBack(t, markdown, spelling.Tree)
			requireNoListedSpellingReadsBack(t, tree, spelling)
			if len(spelling.missed) != 0 {
				t.Fatalf("Spell() missed blocks %v: they read back on their own, not in the document", spelling.missed)
			}
			if room == 0 {
				if rendered, err := Render(tree); err != nil || rendered != markdown {
					t.Fatalf("Render() = %q, %v, want Spell's %q", rendered, err, markdown)
				}
			}
			return spelling
		}
		faithful := func(t *testing.T, tree *Node) {
			t.Helper()
			spelling := spell(t, tree, 0)
			if len(spelling.Losses) != 0 || !asWritten(spelling.Tree).Equal(asWritten(tree)) {
				got, _ := spelling.Tree.JSON()
				t.Fatalf("Spell() lost %v, tree %s, want the tree as written: markdown spells it", spelling.Losses, got)
			}
		}
		see := func(title string) *Node {
			return roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", title)))
		}
		pipes := strings.Repeat("y", lineBeforeBytes) + " a | b "
		for _, row := range []struct {
			name  string
			tree  *Node
			spell bool
		}{
			{"a title a\\n<span>\\n+ b", see("a\n<span>\n+ b"), true},
			{"a title a\\n<x>\\n# b", see("a\n<x>\n# b"), true},
			{"a title after an ordered item 10.", see("a\n10. b\n===\nc"), true},
			{"a title after a lone complete tag, opening a fence", see("a\n<x>\n~~~\nb"), true},
			{"text ~~~ see, then a title a\\n# b", roundTripDoc(roundTripParagraph(roundTripText("~~~ see "), roundTripLink("x", "a\n# b"))), true},
			{"a line past 1,024 bytes holding pipes, then a title holding a delimiter row", roundTripDoc(roundTripParagraph(roundTripText(pipes), roundTripLink("x", "c\n|-|-|\nd"))), true},
			{"a code span a\\n<x>\\n## c", roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripCode("a\n<x>\n## c"))), false},
			{"a code span &\\n`` alone", roundTripDoc(roundTripParagraph(roundTripCode("&\n``"))), true},
			{"a code span &\\n`` alone before a paragraph", roundTripDoc(roundTripParagraph(roundTripCode("&\n``")), roundTripParagraph(roundTripText("after"))), true},
			{"a code span \\n``\\nb alone", roundTripDoc(roundTripParagraph(roundTripCode("\n``\nb"))), true},
			{"a code span &\\n`` after a hard break", roundTripDoc(roundTripParagraph(roundTripText("x"), roundTripHardBreak(), roundTripCode("&\n``"))), true},
			{"an HTML value #\\n after ! and x", roundTripDoc(roundTripParagraph(roundTripText("!"), roundTripText("x "), roundTripHTML("#\n"))), false},
			{"an HTML value    # b\\r after x and x", roundTripDoc(roundTripParagraph(roundTripText("x "), roundTripText("x "), roundTripHTML("   # b\r"))), false},
			{"an HTML value ***\\n   in a level-one heading after a hard break", roundTripDoc(roundTripHeading(1, roundTripText("a"), roundTripHardBreak(), roundTripText("x "), roundTripHTML("***\n  "))), false},
		} {
			t.Run(row.name, func(t *testing.T) {
				if row.spell {
					faithful(t, row.tree)
					return
				}
				spell(t, row.tree, 0)
			})
		}
		// Each fallback is no longer than the base's bytes for its block, so a write
		// within the base's bytes fits. A title's blank line takes the room; the node after it,
		// from the document's end, takes its fallback first.
		for _, row := range []struct {
			name string
			node []*Node
		}{
			{"an HTML value ~~~ after x at a paragraph's end", []*Node{roundTripText("x "), roundTripHTML("~~~")}},
			{"a code span \\r\\na ", []*Node{roundTripCode("\r\na ")}},
		} {
			t.Run(row.name, func(t *testing.T) {
				tree := roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb")), roundTripParagraph(row.node...))
				base, err := BaseBytes(tree)
				if err != nil {
					t.Fatal(err)
				}
				spelling := spell(t, tree, len(base))
				if !spelling.Fits || len(spelling.Markdown) > len(base) {
					t.Fatalf("Spell() = %q, %d bytes, fits %v, want within the base's %d bytes %q", spelling.Markdown, len(spelling.Markdown), spelling.Fits, len(base), base)
				}
			})
		}
		// A code span holding line feeds before a hard break and a line the base writes raw after
		// it: on one line, its fallback makes that line a setext underline or a delimiter row, which
		// the head escapes, so the block steps on to the node's removal to fit the base's bytes.
		long := strings.Repeat("y", 1030)
		spanAndOpener := func(before ...*Node) *Node {
			return roundTripParagraph(append(before, roundTripText("1. "), roundTripCode("<x>\n'\n10. b"), roundTripHardBreak(), roundTripText("==="))...)
		}
		callout := func(children ...*Node) *Node {
			return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: children}
		}
		footnote := func(children ...*Node) []*Node {
			return []*Node{
				roundTripParagraph(roundTripText("x"), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}}),
				{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}, Children: children},
			}
		}
		for _, row := range []struct {
			name string
			tree *Node
		}{
			{"1., a code span <x>\\n'\\n10. b, a hard break and ===", roundTripDoc(roundTripParagraph(roundTripText("1. "), roundTripCode("<x>\n'\n10. b"), roundTripHardBreak(), roundTripText("===")))},
			{"x, a code span <span>\\na\\n'\\n\\tb, a hard break and ===", roundTripDoc(roundTripParagraph(roundTripText("x "), roundTripCode("<span>\na\n'\n\tb"), roundTripHardBreak(), roundTripText("===")))},
			{"a code span 1.\\n`\\nx  \\n[x]: u, a hard break and |-|", roundTripDoc(roundTripParagraph(roundTripCode("1.\n`\nx  \n[x]: u"), roundTripHardBreak(), roundTripText("|-|")))},
			{"the same in a level-one heading", roundTripDoc(roundTripHeading(1, roundTripText("1. "), roundTripCode("<x>\n'\n10. b"), roundTripHardBreak(), roundTripText("===")))},
			{"the same after a 1,030-byte line", roundTripDoc(roundTripParagraph(roundTripText(long+"\n1. "), roundTripCode("<x>\n'\n10. b"), roundTripHardBreak(), roundTripText("===")))},
			{"the same in a footnote definition", roundTripDoc(footnote(spanAndOpener())...)},
			{"the same in a typed block", roundTripDoc(callout(spanAndOpener()))},
			{"the same in a heading written setext", roundTripDoc(roundTripHeading(1, roundTripText("h"), roundTripHardBreak(), roundTripText("1. "), roundTripCode("<x>\n'\n10. b"), roundTripHardBreak(), roundTripText("===")))},
		} {
			t.Run(row.name, func(t *testing.T) {
				base, err := BaseBytes(row.tree)
				if err != nil {
					t.Fatal(err)
				}
				spelling := spell(t, row.tree, len(base))
				if !spelling.Fits || len(spelling.Markdown) > len(base) {
					t.Fatalf("Spell() = %q, %d bytes, fits %v, want within the base's %d bytes %q", spelling.Markdown, len(spelling.Markdown), spelling.Fits, len(base), base)
				}
			})
		}
		// An HTML value that opens a construct running past it, into the text after a hard break,
		// reads back otherwise there: it steps to its fallback, and the loss is logged.
		for _, row := range []struct {
			name string
			tree *Node
		}{
			{"an unclosed declaration before a hard break and <x>", roundTripDoc(roundTripParagraph(roundTripText("> "), roundTripText("x "), roundTripHTML("<!x\n-|-\n``"), roundTripHardBreak(), roundTripText("<x>")))},
			{"an unclosed declaration in a level-one heading before a hard break and <x>", roundTripDoc(roundTripHeading(1, roundTripText("a"), roundTripHardBreak(), roundTripText("*"), roundTripText("x "), roundTripHTML("<!x\nb\\\na\"b"), roundTripHardBreak(), roundTripText("<x>")))},
			{"an unclosed declaration holding an image in a level-one heading before a hard break and <x>", roundTripDoc(roundTripHeading(1, roundTripText("x "), roundTripHTML("<!x\n![x](i.png)"), roundTripHardBreak(), roundTripText("<x>")))},
			{"an unclosed declaration holding an image in a typed block before a hard break and <x>", roundTripDoc(callout(roundTripParagraph(roundTripText("x "), roundTripHTML("<!x\n![x](i.png)"), roundTripHardBreak(), roundTripText("<x>"))))},
		} {
			t.Run(row.name, func(t *testing.T) {
				if spelling := spell(t, row.tree, 0); len(spelling.Losses) == 0 {
					t.Fatalf("Spell() = %q lost nothing, want the HTML value's loss", spelling.Markdown)
				}
			})
		}
	})

	// The last rung: a block whose nodes all stand at their removal and that still reads back
	// otherwise becomes the block the parse gives only where a parse gives one and its reading runs
	// past none of its bytes. Its text is read here as the release before writes it, raw, since
	// this build's renderer escapes each such text: text opening an HTML block of kind 1, which
	// runs past two paragraphs after it and which the parse refuses, keeps the removal's tree; text
	// opening a fence takes the code block the parse gives where it ends the document, and keeps the
	// removal's tree before two paragraphs, into which it runs.
	t.Run("the last rung", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, text             string
			last, crossing, parsed bool
		}{
			{"text opening an HTML block of kind 1 before two paragraphs", "<pre>", false, false, false},
			{"text opening an HTML block of kind 1 ending the document", "<pre>", true, false, false},
			{"text opening a fence before two paragraphs", "~~~", false, true, false},
			{"text opening a fence ending the document", "~~~", true, false, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				b := newBlockSpeller(roundTripParagraph(roundTripHTML("<b>"), roundTripText(row.text)), false)
				for _, n := range b.nodes {
					n.at = n.removal()
				}
				b.build()
				verdict, err := b.check(row.text, false, row.last, footnoteContext{})
				if err != nil {
					t.Fatal(err)
				}
				if verdict.readsBack || verdict.crossing != row.crossing {
					t.Fatalf("the paragraph's reading of %q reads back %v, runs past its bytes %v, want it read otherwise, running past them %v", row.text, verdict.readsBack, verdict.crossing, row.crossing)
				}
				if b.step(verdict) || !b.done || b.parsed != row.parsed {
					t.Fatalf("the paragraph is done %v, takes the parse's block %v, want done and taking it %v", b.done, b.parsed, row.parsed)
				}
				if row.parsed && (len(verdict.parsed) != 1 || verdict.parsed[0].Type != "code_block") {
					t.Fatalf("the parse gives %d blocks for the paragraph's bytes, want the one code block", len(verdict.parsed))
				}
			})
		}
	})

	// A one-byte HTML value between `a*` and `*b`, whose removal joins the two texts into a
	// delimiter run, in a document whose base bytes stand one byte under the bound: the write fits,
	// and no block of it is longer than the base's bytes for it.
	t.Run("a one-byte HTML value between a* and *b, one byte under the bound", func(t *testing.T) {
		t.Parallel()
		filler := strings.TrimSpace(strings.Repeat("filler ", 140))
		blocks := []*Node{roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb"))}
		for range (MaxDocumentBytes - 4096) / (len(filler) + 2) {
			blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
		}
		pad := roundTripParagraph(roundTripText("p"))
		blocks = append(blocks, pad, roundTripParagraph(roundTripText("a*"), roundTripHTML("x"), roundTripText("*b")))
		tree := roundTripDoc(blocks...)
		EnsureBlockIDs(tree)
		base, err := BaseBytes(tree)
		if err != nil {
			t.Fatal(err)
		}
		pad.Children[0].Text += strings.Repeat("p", MaxDocumentBytes-1-len(base))
		if base, err = BaseBytes(tree); err != nil || len(base) != MaxDocumentBytes-1 {
			t.Fatalf("the base writes %d bytes, %v, want %d", len(base), err, MaxDocumentBytes-1)
		}
		valid, err := ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		spelling, err := Spell(valid, MaxDocumentBytes)
		if err != nil || !spelling.Fits || len(spelling.Markdown) > MaxDocumentBytes {
			t.Fatalf("Spell() = %d bytes, fits %v, %v, want within %d", len(spelling.Markdown), spelling.Fits, err, MaxDocumentBytes)
		}
		requireReadsBack(t, spelling.Markdown, spelling.Tree)
		_, mainOffsets, err := BaseBytesWithOffsets(tree)
		if err != nil {
			t.Fatal(err)
		}
		mainBytes := map[string]int{}
		for _, offset := range mainOffsets {
			mainBytes[offset.ID] = offset.To - offset.From
		}
		for _, offset := range spelling.Offsets {
			if main, held := mainBytes[offset.ID]; held && offset.To-offset.From > main {
				t.Fatalf("block %s is %d bytes, past the base's %d for it", offset.ID, offset.To-offset.From, main)
			}
		}
	})

	// The time of the check: a document near the bound of two thousand paragraphs, each holding a
	// title whose first choice misreads and an HTML value no markdown spells, takes at most ten
	// rounds, and both parses read its bytes back as its tree. So does a chain of two thousand
	// paragraphs, each holding a code span whose first choice opens a fence that runs into the
	// paragraph after it.
	t.Run("the time of the check", func(t *testing.T) {
		t.Parallel()
		filler := " " + strings.Repeat("words ", 75)
		for _, row := range []struct {
			name      string
			paragraph func() *Node
		}{
			{"each paragraph holding a misread title and a lossy HTML value", func() *Node {
				return roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n<span>\n+ b"), roundTripText(" and "), roundTripHTML("~~~"), roundTripText(filler))
			}},
			{"each paragraph's code span opening a fence into the next", func() *Node {
				return roundTripParagraph(roundTripCode("&\n``"), roundTripText(filler+strings.Repeat("words ", 5)))
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				blocks := make([]*Node, 0, 2000)
				for range 2000 {
					blocks = append(blocks, row.paragraph())
				}
				valid, err := ValidateDocument(roundTripDoc(blocks...), "test")
				if err != nil {
					t.Fatal(err)
				}
				started := time.Now()
				spelling, err := Spell(valid, 0)
				took := time.Since(started)
				if err != nil {
					t.Fatal(err)
				}
				if len(spelling.Markdown) > MaxDocumentBytes || len(spelling.Markdown) < MaxDocumentBytes*9/10 {
					t.Fatalf("Spell() wrote %d bytes, want near %d", len(spelling.Markdown), MaxDocumentBytes)
				}
				if spelling.rounds > 10 || len(spelling.missed) != 0 {
					t.Fatalf("Spell() took %d rounds, missed %v, want at most 10 and none", spelling.rounds, spelling.missed)
				}
				requireReadsBack(t, spelling.Markdown, spelling.Tree)
				t.Logf("Spell of %d bytes in 2,000 paragraphs: %d rounds, %v", len(spelling.Markdown), spelling.rounds, took)
			})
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
		requireSpelling(t,
			roundTripDoc(roundTripFrontmatter("---\na\rb\n---"), roundTripParagraph(roundTripText("after"))),
			"---\na\nb\n---\n\nafter\n",
			roundTripDoc(roundTripFrontmatter("---\na\nb\n---"), roundTripParagraph(roundTripText("after"))),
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
		// An unspelled write keeps the tree as written and spells its rendering within its room as
		// Spell does: the nearest spelling of a shape no markdown spells, lost with the decode cap, and
		// from the document's end each node's fallback until it fits, lost with both the bound and the
		// decode cap, on one loss: the room and the history keep that node as written, and the store
		// its fallback. An HTML value that takes its fallback is lost once, with the fallback's shape,
		// though its text holds nothing a paragraph keeps.
		for _, row := range []struct {
			name   string
			tree   *Node
			losses []string
			stored *Node
		}{
			{
				"an unspelled write within its room",
				roundTripDoc(roundTripParagraph(roundTripHTML("~~~")), filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\nb"))),
				[]string{"html/not-one-construct/decode-cap", "title/line-break/bound+decode-cap"},
				roundTripDoc(roundTripParagraph(roundTripText("~~~")), filler, roundTripParagraph(roundTripText("see "), roundTripLink("x", "a  b"))),
			},
			{
				"an unspelled write whose HTML value takes its fallback",
				roundTripDoc(filler, roundTripParagraph(roundTripText("x"), roundTripHTML("~~~"))),
				[]string{"html/paragraph-text/bound+decode-cap"},
				roundTripDoc(filler, roundTripParagraph(roundTripText("x"))),
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				faithful, err := Render(row.tree)
				if err != nil {
					t.Fatal(err)
				}
				room := len(faithful) - 1
				spelling, err := Form{}.Unspelled().Within(room).Spell(row.tree)
				if err != nil {
					t.Fatal(err)
				}
				if !spelling.Fits || len(spelling.Markdown) > room {
					t.Fatalf("Spell() = %d bytes, fits %v, want at most %d", len(spelling.Markdown), spelling.Fits, room)
				}
				if spelling.Tree != row.tree {
					got, _ := spelling.Tree.JSON()
					t.Fatalf("Spell().Tree = %s, want the tree as written", got)
				}
				if got := lossKeys(spelling.Losses); !slices.Equal(got, row.losses) {
					t.Fatalf("Spell() lost %q, want %q: a nearest spelling with the decode cap, a fallback with the bound and the decode cap", got, row.losses)
				}
				requireReadsBack(t, spelling.Markdown, row.stored)
			})
		}
		// Each kind of fallback, for one node, takes no write past the base's bytes for it: a
		// language's fallback is the base's first line of it, so a backtick on a later line forces no
		// tilde fence the base never wrote, front matter's and an HTML value's drop a U+FEFF, which
		// the render writes `&#xFEFF;` where it opens the document, and a block whose fallback is
		// longer than the base's bytes for it takes its removal.
		t.Run("each fallback kind within the base's bytes", func(t *testing.T) {
			image := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Some("a\n\nb")}}}
			for _, row := range []struct {
				name string
				doc  *Node
			}{
				{"a language a\\n` over ~~~", roundTripDoc(roundTripCodeBlock("a\n`", "~~~"))},
				{"a language a\\n` over ten tildes", roundTripDoc(roundTripCodeBlock("a\n`", strings.Repeat("~", 10)))},
				{"a language a\\n`b over backticks", roundTripDoc(roundTripCodeBlock("a\n`b", "````"))},
				{"a language a b", roundTripDoc(roundTripCodeBlock("a b", "x"))},
				{"a language ~~a`b over tildes", roundTripDoc(roundTripCodeBlock("~~a`b", "~~~~"))},
				{"front matter opening with a U+FEFF", roundTripDoc(roundTripFrontmatter("\ufeffx"))},
				{"front matter that is not the first block", roundTripDoc(roundTripParagraph(roundTripText("x")), roundTripFrontmatter("---\na: 1\n---"))},
				{"an HTML value opening with a U+FEFF after its <", roundTripDoc(roundTripParagraph(roundTripHTML("<\ufeffa")))},
				{"an HTML value holding a line break in a heading written ATX", roundTripDoc(roundTripHeading(3, roundTripText("x "), roundTripHTML("<span\ntitle=\"x\">")))},
				{"a title a\\n\\nb in a level-one heading", roundTripDoc(roundTripHeading(1, roundTripLink("x", "a\n\nb")))},
				{"a title a\\n\\n\\nb in a paragraph", roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n\n\nb")))},
				{"an image's title a\\n\\nb", roundTripDoc(roundTripParagraph(roundTripText("see "), image))},
				{"a code span a\\n~~~\\nb in a list item", roundTripDoc(roundTripItem(roundTripParagraph(roundTripCode("a\n~~~\nb"))))},
				{"a code span c\\nd in a level-two heading", roundTripDoc(roundTripHeading(2, roundTripCode("c\nd")))},
				{"a code span's carriage return in a quote", roundTripDoc(roundTripQuote(roundTripParagraph(roundTripCode("a\rb"))))},
			} {
				t.Run(row.name, func(t *testing.T) {
					base, err := BaseBytes(row.doc)
					if err != nil {
						t.Fatal(err)
					}
					spelling := spell(t, row.doc, len(base))
					if len(spelling.Markdown) > len(base) {
						t.Fatalf("Spell() = %q, %d bytes, past the base's %q, %d", spelling.Markdown, len(spelling.Markdown), base, len(base))
					}
				})
			}
		})
		// Over the corpus and layout_test.go's generated documents, each node's fallback changes that
		// node alone, and a write within the base's bytes of a document holding no linked image,
		// whose link the base drops, fits.
		t.Run("each fallback over the corpus", func(t *testing.T) {
			documents := roundTripCorpus(t)
			documents = append(documents, generatedDocument(t, 1<<14))
			for index, doc := range documents {
				if !holdsCandidate(doc) {
					continue
				}
				for at, b := range newDocumentSpeller(doc, maxSpanCells, false).blocks {
					if b == nil {
						continue
					}
					for _, n := range b.nodes {
						written := b.tree
						if !n.toFallback() {
							continue
						}
						b.build()
						if b.tree != nil && written != nil {
							if changed := changedPaths(written, b.tree); !pathsOn(changed, n) {
								t.Fatalf("document %d: the fallback of the node at %d/%v changed %v", index, at, n.path, changed)
							}
						}
						n.at = 0
						b.build()
					}
				}
				if BaseFormDiffers(doc) {
					continue
				}
				base, err := BaseBytes(doc)
				if err != nil {
					t.Fatalf("document %d: %v", index, err)
				}
				valid, err := ValidateDocument(doc, "test")
				if err != nil {
					t.Fatalf("document %d: %v", index, err)
				}
				spelling, err := Spell(valid, len(base))
				if err != nil || !spelling.Fits || len(spelling.Markdown) > len(base) {
					t.Fatalf("document %d: Spell() = %d bytes, fits %v, %v, want within the base's %d", index, len(spelling.Markdown), spelling.Fits, err, len(base))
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

// changedPaths is the path of each node of after that does not hold what the node of before at the
// same place holds.
func changedPaths(before, after *Node) [][]int {
	var changed [][]int
	var walk func(before, after *Node, path []int)
	walk = func(before, after *Node, path []int) {
		if before == after || before.EqualWithBlockIDs(after) {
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

// pathsOn reports whether every path is the ladder node's block or a node under it (a block's
// fallback is a node of its own), a path on the way to it, or, for an inline node, one of its
// textblock's inline nodes from to.
func pathsOn(paths [][]int, n *ladderNode) bool {
	target := n.path
	for _, path := range paths {
		switch {
		case len(path) <= len(target) && slices.Equal(path, target[:len(path)]):
		case n.from < 0 && slices.Equal(path[:len(target)], target):
		case n.from >= 0 && len(path) == len(target)+1 && slices.Equal(path[:len(target)], target) &&
			path[len(target)] >= n.from && path[len(target)] < n.to:
		default:
			return false
		}
	}
	return true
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

// LossyAsBaseBytes writes a level-one or level-two heading whose code span holds a line feed no
// markdown spells ATX, as the release before writes it, so a refusal of it is that release's in its
// words; a heading whose code span's every line reads on is written setext, as Render writes it.
func TestLossyAsBaseBytesWritesALossyHeadingCodeSpanATX(t *testing.T) {
	t.Parallel()
	for _, level := range []int{1, 2} {
		lossy := roundTripDoc(roundTripHeading(level, roundTripCode("a\n~~~\nb")))
		base, err := BaseBytes(lossy)
		if err != nil {
			t.Fatal(err)
		}
		if written, err := LossyAsBaseBytes(lossy); err != nil || written != base {
			t.Fatalf("level %d: LossyAsBaseBytes() = %q, %v, want the base's %q", level, written, err, base)
		}
		spellable := roundTripDoc(roundTripHeading(level, roundTripCode("c\nd")))
		rendered, err := Render(spellable)
		if err != nil {
			t.Fatal(err)
		}
		if written, err := LossyAsBaseBytes(spellable); err != nil || written != rendered {
			t.Fatalf("level %d: LossyAsBaseBytes() = %q, %v, want Render's setext %q", level, written, err, rendered)
		}
	}
}
