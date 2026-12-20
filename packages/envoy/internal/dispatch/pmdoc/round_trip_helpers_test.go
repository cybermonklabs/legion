package pmdoc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
