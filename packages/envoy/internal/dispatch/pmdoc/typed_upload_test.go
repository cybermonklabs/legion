package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

type typedUploadRow struct {
	name  string
	nodes []*Node
}

func typedBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

func typedUploadRows() []typedUploadRow {
	strong, emphasis, strike, code := Mark{Type: "strong"}, Mark{Type: "emphasis"}, Mark{Type: "strike_through"}, Mark{Type: "inlineCode"}
	lowStrong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("_")}}}
	lowEmphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("_")}}}
	comment := writtenCommentMark("c1")
	var rows []typedUploadRow
	for _, text := range []string{
		"plain words", "see https://a.example/b here", "https://a.example/b", "http://localhost:80/x", "www.a.example here", "ask a@example.com here",
		"mailto:a@b.example", "xmpp:a@b.example", "<https://a.example> here", "<a@b.example>", "http://a.example/b_c*d", "https://a.example/?a=1&b=2 here",
		"(https://a.example/b), and www.a.example.", "ftp://a.example/x", "INFRA-1 and dispatch://INFRA-1", "a trailing space ", "a\nb", "a\rb",
	} {
		rows = append(rows, typedUploadRow{text, []*Node{typedText(text)}})
	}
	return append(
		rows,
		typedUploadRow{"a line break at the end", []*Node{typedText("a"), typedBreak()}},
		typedUploadRow{"two line breaks at the end", []*Node{typedText("a"), typedBreak(), typedBreak()}},
		typedUploadRow{"a line break inside", []*Node{typedText("a"), typedBreak(), typedText("b")}},
		typedUploadRow{"a line break inside, and one at the end", []*Node{typedText("a"), typedBreak(), typedText("b"), typedBreak()}},
		typedUploadRow{"a line break inside bold text", []*Node{typedText("a", strong), typedBreak(), typedText("b", strong)}},
		typedUploadRow{"an address before a line break", []*Node{typedText("see https://a.example/b"), typedBreak(), typedText("here")}},
		typedUploadRow{"an address and a line break at the end", []*Node{typedText("see https://a.example/b"), typedBreak()}},
		typedUploadRow{"an address in bold text", []*Node{typedText("see https://a.example/b here", strong)}},
		typedUploadRow{"a bold address", []*Node{typedText("see "), typedText("https://a.example/b", strong), typedText(" here")}},
		typedUploadRow{"a slanted mail address", []*Node{typedText("ask "), typedText("a@example.com", emphasis), typedText(" here")}},
		typedUploadRow{"a deleted address", []*Node{typedText("see "), typedText("www.a.example", strike), typedText(" here")}},
		typedUploadRow{"an address beside code", []*Node{typedText("run "), typedText("make", code), typedText(" or see https://a.example/b")}},
		typedUploadRow{"an address in code", []*Node{typedText("run "), typedText("curl https://a.example/b", code)}},
		typedUploadRow{"a bold line break at the end", []*Node{typedText("a", strong), typedBreak()}},
		typedUploadRow{"bold text typed with low lines", []*Node{typedText("a "), typedText("b", lowStrong), typedText(" c")}},
		typedUploadRow{"slanted text typed with low lines", []*Node{typedText("a "), typedText("b", lowEmphasis), typedText(" c")}},
		typedUploadRow{"a comment on a part of an address", []*Node{typedText("see https://a."), typedText("example", comment), typedText("/b here")}},
		typedUploadRow{"a comment beside an address", []*Node{typedText("see https://a.example/b "), typedText("here", comment)}},
	)
}

func typedUploadTree(t *testing.T, block string, nodes []*Node) *Node {
	t.Helper()
	tree, err := Parse("first\n\n" + block + "\n\nlast\n")
	if err != nil {
		t.Fatal(err)
	}
	held := 0
	Walk(tree, func(node *Node) bool {
		if isTextblock(node.Type) && TextContent(node) == "X" {
			node.Children = nodes
			held++
		}
		return true
	})
	if held != 1 || len(tree.Children) != 3 {
		t.Fatalf("%q gives %d blocks, %d of them for the typed text; want 3 and 1", block, len(tree.Children), held)
	}
	return tree
}

func TestAnUploadLeavesTypedTextUnchanged(t *testing.T) {
	t.Parallel()
	for _, within := range []struct{ name, markdown string }{
		{"a paragraph", "X"},
		{"a heading", "## X"},
		{"a low heading", "#### X"},
		{"a list item", "- X\n- other"},
		{"a quote", "> X"},
		{"a table's head", "| X | b |\n| --- | --- |\n| c | d |"},
		{"a table's cell", "| a | b |\n| --- | --- |\n| c | X |"},
		{"a callout", ":::callout{kind=\"note\"}\nX\n:::"},
	} {
		for _, row := range typedUploadRows() {
			t.Run(within.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				live := typedUploadTree(t, within.markdown, row.nodes)
				markdown, err := Render(live)
				if err != nil {
					t.Fatal(err)
				}
				uploaded, _, _, err := ParseWritten(strings.TrimSuffix(markdown, "last\n")+"last now\n", live)
				if err != nil {
					t.Fatalf("ParseWritten of %q: %v", markdown, err)
				}
				if len(uploaded.Children) != 3 {
					t.Fatalf("the upload of %q holds %d blocks, want 3", markdown, len(uploaded.Children))
				}
				if got, want := blockIDsOf(uploaded.Children[1]), blockIDsOf(live.Children[1]); !slices.Equal(got, want) {
					t.Errorf("the upload of %q gives the typed text's blocks the ids %q, want live's %q", markdown, got, want)
				}
				if got := uploaded.Children[2].ID(); got == live.Children[2].ID() {
					t.Errorf("the changed paragraph kept live's id %q, want a fresh one", got)
				}
			})
		}
	}
}

func TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		nodes  []*Node
		upload string
	}{
		{"another address", []*Node{typedText("see https://a.example/b here")}, "see https://a.example/c here"},
		{"another word beside an address", []*Node{typedText("see https://a.example/b here")}, "see https://a.example/b there"},
		{"a link on a plain word", []*Node{typedText("see the page here")}, "see the [page](https://a.example/b) here"},
		{"an address with a title", []*Node{typedText("see https://a.example/b here")}, "see [https://a.example/b](https://a.example/b \"b\") here"},
		{"bold text made slanted", []*Node{typedText("a "), typedText("b", Mark{Type: "strong"}), typedText(" c")}, "a *b* c"},
		{"a link on a word that is no address", []*Node{typedText("see page here")}, "see [page](page) here"},
		{"a link to a path that reads like a web address", []*Node{typedText("see www.a.example here")}, "see [www.a.example](www.a.example) here"},
		{"a line break inside is a space", []*Node{typedText("a"), typedBreak(), typedText("b")}, "a b"},
		{"a line break inside is taken away", []*Node{typedText("a"), typedBreak(), typedText("b")}, "ab"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live := typedUploadTree(t, "X", row.nodes)
			uploaded, _, _, err := ParseWritten("first\n\n"+row.upload+"\n\nlast\n", live)
			if err != nil {
				t.Fatal(err)
			}
			if got := uploaded.Children[1].ID(); got == live.Children[1].ID() {
				t.Errorf("the changed paragraph kept live's id %q, want a fresh one", got)
			}
			if UnchangedUploadedBlock(uploaded.Children[1], live.Children[1]) {
				t.Error("UnchangedUploadedBlock = true for the changed paragraph, want false")
			}
		})
	}
}
