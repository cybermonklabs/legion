package pmdoc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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

func roundTripPastedBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
}

func roundTripQuote(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }

func roundTripItem(children ...*Node) *Node {
	item := &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item}}
}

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

func lossKeys(losses []Loss) []string {
	keys := make([]string, 0, len(losses))
	for _, loss := range losses {
		keys = append(keys, loss.Writer+"/"+loss.Shape+"/"+loss.Cause)
	}
	slices.Sort(keys)
	return keys
}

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

func requireSpelling(t *testing.T, tree *Node, markdown string, lossy *Node, losses ...string) {
	t.Helper()
	if rendered, err := Render(tree); err != nil || rendered != markdown {
		t.Fatalf("Render() = %q, %v, want %q", rendered, err, markdown)
	}
	requireSpelledTree(t, tree, lossy, losses...)
}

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

const (
	titleRaw = iota
	titleBackslash
	titleReference
)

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
