package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// slashTreesPath is the shared definition of c-html-unquoted-slash's rollout trees, which the
// browser rows and server two-build checks load as well.
const slashTreesPath = "../../../../proof-editor/tests/fixtures/html-unquoted-slash-trees.json"

type slashTree struct {
	Name  string          `json:"name"`
	Seed  string          `json:"seed"`
	Input json.RawMessage `json:"input"`
}

func slashTreeSets(t *testing.T) map[string]slashTree {
	t.Helper()
	raw, err := os.ReadFile(slashTreesPath)
	if err != nil {
		t.Fatal(err)
	}
	var sets struct {
		HTMLNodeTrees    []slashTree `json:"htmlNodeTrees"`
		LiteralTextTrees []slashTree `json:"literalTextTrees"`
	}
	if err := json.Unmarshal(raw, &sets); err != nil {
		t.Fatal(err)
	}
	trees := map[string]slashTree{}
	for _, tree := range append(sets.HTMLNodeTrees, sets.LiteralTextTrees...) {
		trees[tree.Name] = tree
	}
	return trees
}

// slashValues are CommonMark 0.31.2's unquoted attribute values with a `/` after their first
// character, which stays in the value, each with whether its tag name opens an HTML block of
// type 6 on its own.
var slashValues = []struct {
	tag   string
	basic bool
}{
	{"<div class=a/b>", true},
	{"<DIV CLASS=A/B>", true},
	{"<a href=/docs/x>", false},
	{"<img src=img/a.png>", false},
	{"<link href=/css/a.css>", true},
	{"<iframe src=//x.test/e>", true},
	{"<kbd a=//b>", false},
}

// slashOutline is node as nested `type[child, ...]` text: a text node is its quoted string and its
// marks, an html node its quoted value.
func slashOutline(node *Node) string {
	switch node.Type {
	case "text":
		var marks []string
		for _, mark := range node.Marks {
			marks = append(marks, mark.Type)
		}
		if len(marks) == 0 {
			return strconv.Quote(node.Text)
		}
		return strconv.Quote(node.Text) + "<" + strings.Join(marks, "+") + ">"
	case "html":
		return "html(" + strconv.Quote(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()) + ")"
	}
	children := make([]string, 0, len(node.Children))
	for _, child := range node.Children {
		children = append(children, slashOutline(child))
	}
	return node.Type + "[" + strings.Join(children, ", ") + "]"
}

type slashRow struct {
	name, markdown, want string
	// block is a reading the strict reader refuses as block HTML.
	block bool
	// inline is one paragraph, which the inline reader reads too.
	inline bool
	// recorded is a reading whose tree holds a type-6 tag at the start of its first line, which no
	// writer wrote back at main: ParseForWrite reads back its rendering, and that answer is logged,
	// not judged, since the first-line guard that would keep it is not this check's.
	recorded bool
}

func slashRows() []slashRow {
	html := func(value string) string { return "html(" + strconv.Quote(value) + ")" }
	paragraph := func(children ...string) string { return "paragraph[" + strings.Join(children, ", ") + "]" }
	doc := func(children ...string) string { return "doc[" + strings.Join(children, ", ") + "]" }
	q := strconv.Quote
	after := paragraph(q("After"))
	list := `bullet_list[list_item[paragraph["item"]]]`
	var rows []slashRow
	for _, value := range slashValues {
		tag := value.tag
		tail := doc(paragraph(html(tag), q(" tail")), after)
		if value.basic {
			tail = doc(paragraph(html(tag+" tail")), after)
		}
		rows = append(rows,
			slashRow{"mid-line " + tag, "before " + tag + " tail\n", doc(paragraph(q("before "), html(tag), q(" tail"))), false, true, false},
			slashRow{"guarded " + tag, "[]()" + tag + " tail\n", doc(paragraph(html(tag), q(" tail"))), false, true, value.basic},
			slashRow{"raw alone " + tag, tag + "\n\nAfter\n", doc(paragraph(html(tag)), after), value.basic, false, false},
			slashRow{"raw with a tail " + tag, tag + " tail\n\nAfter\n", tail, value.basic, false, false},
		)
		for _, ending := range []struct{ name, separator, before string }{{"soft", "\n", "before"}, {"hard", "\\\n", "before\\"}} {
			want := doc(paragraph(q("before "), html(tag), q(" tail")))
			if ending.name == "hard" {
				want = doc(paragraph(q("before"), "hardbreak[]", html(tag), q(" tail")))
			}
			if value.basic {
				want = doc(paragraph(q(ending.before)), paragraph(html(tag+" tail")))
			}
			rows = append(rows, slashRow{"later " + ending.name + " line " + tag, "before" + ending.separator + tag + " tail\n", want, value.basic, !value.basic, false})
		}
	}
	for _, suffix := range []string{"\ntail", "\n- item"} {
		rows = append(rows, slashRow{"block path absorbs " + strconv.Quote(suffix), "<img src=img/a.png>" + suffix + "\n", doc(paragraph(html("<img src=img/a.png>" + suffix))), true, false, false})
		for _, tag := range []string{"<a href=/about>", "<img src=/logo.png>", "<kbd a=/b>", "<a href=/docs/x>", "<kbd a=//b>"} {
			want := doc(paragraph(html(tag), q(" tail")))
			if suffix != "\ntail" {
				want = doc(paragraph(html(tag)), list)
			}
			rows = append(rows, slashRow{"block path paragraph " + tag + " " + strconv.Quote(suffix), tag + suffix + "\n", want, false, suffix == "\ntail", false})
		}
		for _, tag := range []string{"<kbd a=/>", `<kbd a="b/c">`, "<kbd a='b/c'>", `<a href="/docs/x">`, "<kbd a='//b'>"} {
			rows = append(rows, slashRow{"control block " + tag + " " + strconv.Quote(suffix), tag + suffix + "\n", doc(paragraph(html(tag + suffix))), true, false, false})
		}
	}
	for _, tag := range []string{"<a href=/about>", "<img src=/logo.png>", "<kbd a=/b>", "<kbd a=/>", `<kbd a="b/c">`, "<kbd a='//b'>"} {
		rows = append(rows, slashRow{"control mid-line " + tag, "before " + tag + " tail\n", doc(paragraph(q("before "), html(tag), q(" tail"))), false, true, false})
	}
	for _, invalid := range []string{"<kbd a=>", `<kbd a=b"c>`, "<kbd a=b`c>", "<kbd a==b>", "<1kbd a=b>"} {
		rows = append(rows, slashRow{"control invalid " + invalid, "before " + invalid + " tail\n", doc(paragraph(q("before " + invalid + " tail"))), false, true, false})
	}
	return rows
}

// Every server reader reads a `/` after the first character of an unquoted attribute value as
// part of that value, in the inline construct and in the complete-tag block construct: mid-line
// and behind an empty link the tag is one HTML node with its exact value; alone on a first line
// before a blank line it is one HTML node, which the strict reader keeps as the one tag alone on
// its line, save for a tag of a block-level name; `<img src=img/a.png>` on a first line opens a
// block of type 7 holding the next line or list item, which the strict reader refuses as block
// HTML and a display reader draws as one HTML node. A value that opens with `/` opens no block,
// whether or not it holds a later `/`, save `<kbd a=/>`, whose `/>` closes its tag; a quoted value
// and an invalid tag read as before. These rows judge readings of the given bytes; behind an empty
// link, a tag of a block-level name is the first thing its line's rendering holds, so
// ParseForWrite's read-back of that rendering is a writer's first-line answer, logged and not
// judged.
func TestALaterSlashInAnUnquotedValueStaysInTheValueForEveryServerReader(t *testing.T) {
	t.Parallel()
	for _, row := range slashRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, reader := range []struct {
				name string
				read func(string) (*Node, error)
			}{
				{"Parse", Parse},
				{"ParseRendering", ParseRendering},
				{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
			} {
				tree, err := reader.read(row.markdown)
				if row.recorded && reader.name == "ParseForWrite" {
					t.Logf("recorded: %s(%q) = %s, %v", reader.name, row.markdown, slashOutlineOrNil(tree), err)
					continue
				}
				switch {
				case row.block && !errors.Is(err, ErrBlockHTML):
					t.Errorf("%s(%q) = %v, %v; want the refusal of block HTML", reader.name, row.markdown, slashOutlineOrNil(tree), err)
				case !row.block && err != nil:
					t.Errorf("%s(%q): %v", reader.name, row.markdown, err)
				case !row.block && slashOutline(tree) != row.want:
					t.Errorf("%s(%q) =\n\t%s\nwant\n\t%s", reader.name, row.markdown, slashOutline(tree), row.want)
				}
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				if got := slashOutline(ReadForDisplay(row.markdown, mode)); got != row.want {
					t.Errorf("ReadForDisplay(%q, %d) =\n\t%s\nwant\n\t%s", row.markdown, mode, got, row.want)
				}
			}
			if row.inline {
				nodes, err := ParseInline(strings.TrimSuffix(row.markdown, "\n"), NewWriteBudget())
				want := strings.TrimSuffix(strings.TrimPrefix(row.want, "doc[paragraph["), "]]")
				if err != nil {
					t.Errorf("ParseInline(%q): %v", row.markdown, err)
				} else if got := slashOutline(&Node{Type: "inline", Children: nodes}); got != "inline["+want+"]" {
					t.Errorf("ParseInline(%q) =\n\t%s\nwant\n\tinline[%s]", row.markdown, got, want)
				}
			}
		})
	}
}

func slashOutlineOrNil(tree *Node) string {
	if tree == nil {
		return "nothing"
	}
	return slashOutline(tree)
}

// The server's adapter of the one serializer writes each tree that holds a slash value as an HTML
// node, and each tree whose text holds the same tag as characters, so that Parse reads it back as
// that tree, and its second and third writes are its first. Each tree stands mid-line, before a
// space and a strong word, and alone on a first line followed by a hard break and a text line. A
// tag of a block-level name as an HTML node alone on a first line followed by text is no tree any
// writer read back at main: it opens a block of type 6 there, and it is recorded, not judged.
func TestTheAdapterWritesSlashValueTreesBackThreeTimes(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	shared := slashTreeSets(t)
	for _, value := range slashValues {
		for _, literal := range []bool{false, true} {
			for _, firstLine := range []bool{false, true} {
				leaf := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value.tag)}}}
				kind := "html node"
				if literal {
					leaf = text(value.tag)
					kind = "literal text"
				}
				authored := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{leaf, hardBreak, text("tail")}}}}
				seed := ""
				if !firstLine {
					tree, ok := shared[kind+" mid-line "+value.tag]
					if !ok {
						t.Fatalf("%s holds no %s mid-line tree for %s", slashTreesPath, kind, value.tag)
					}
					var err error
					if authored, err = FromJSON(tree.Input); err != nil {
						t.Fatalf("%s: %v", tree.Name, err)
					}
					seed = tree.Seed
				}
				recorded := firstLine && !literal && value.basic
				name := fmt.Sprintf("%s literal=%t first-line=%t", value.tag, literal, firstLine)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var writes []string
					current := authored
					for turn := 1; turn <= 3; turn++ {
						markdown, err := Render(current)
						if err != nil {
							t.Fatalf("write %d: Render: %v", turn, err)
						}
						writes = append(writes, markdown)
						if !firstLine && turn == 1 && markdown != seed {
							t.Fatalf("shared tree writes %q, want seed %q", markdown, seed)
						}
						back, err := Parse(markdown)
						t.Logf("write %d: %q reads back as %s (%v)", turn, markdown, slashOutlineOrNil(back), err)
						if recorded {
							if err == nil {
								current = back
							}
							continue
						}
						if err != nil {
							t.Fatalf("write %d: Parse(%q): %v", turn, markdown, err)
						}
						if !back.Equal(authored) {
							t.Fatalf("write %d: %q reads back as\n\t%s\nwant\n\t%s", turn, markdown, slashOutline(back), slashOutline(authored))
						}
						current = back
					}
					if !recorded && (writes[1] != writes[0] || writes[2] != writes[0]) {
						t.Errorf("the writes differ: %q", writes)
					}
					if recorded {
						return
					}
					if err := RefuseMisreadDocument(authored); err != nil {
						t.Errorf("RefuseMisreadDocument: %v", err)
					}
				})
			}
		}
	}
}
