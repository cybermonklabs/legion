package pmdoc

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/reearth/ygo/crdt"
)

// mathPropertySources is the formula sources the source property is held for, inline and display
// alike: fixed sources naming each way a source's ends, escapes, dollars, pipes and lines can go
// wrong, and 600 drawn with a fixed seed from an alphabet of the characters that make them.
func mathPropertySources() []string {
	sources := []string{
		"x", "x ", " x", " x ", "x\\", "x\\\\", "a$b", "$", "$$", "a\\$b", "a\\\\$b", "\\", " ", "\t",
		"x\n", "\nx", "a\nb", "$$\nx", "x\n$$", "a\n$$$\nb", "a\n  $$  \nb", "x$", "$x", "{", "}", "\\{",
		"a b", "😀", "\u00a0x\u00a0", "a`b", "a|b", "<b>", "&amp;", "a\\\nb", "x\\ ", "$1", "a $$ b",
		"a $$$ b", "$$ a", "a $$", "x\n a $$$$ b\ny", "a\n$$$$\nb", "\\$", "\\\\",
		// A line of two or more dollars, and runs of dollars inside lines, of a display source.
		"$$\n", "\n$$$", "x\n$$$$$\ny", "a$$b\n$$$ c $$$$\nd", "\n\n$$\n\n",
		// Each line ending both parsers read, with whitespace around it.
		"a\r\nb", "a\rb", "a \n\t b", "a\n\nb",
		// Pipes after an even run of backslashes and after an odd one.
		"|x|", "\\|x\\|", "a\\|b", "a\\\\|b", "a\\\\\\|b", "a\\|", "\\|b", "\\|1",
	}
	random := rand.New(rand.NewSource(2768))
	alphabet := []string{"a", "x", "1", " ", "\\", "$", "{", "}", "_", "^", "\n", "`", "|", "*", "&", "\t"}
	for range 600 {
		var source strings.Builder
		// The bound is drawn again at each step, so the sources are the ones this seed has drawn
		// since the property was first measured.
		for step := 0; step < 1+random.Intn(8); step++ {
			source.WriteString(alphabet[random.Intn(len(alphabet))])
		}
		sources = append(sources, source.String())
	}
	return sources
}

// The browser editor's test of the same property (proof-editor's
// tests/math-canonical-source.test.ts) reads the sources from testdata/math-property-sources.json,
// which holds them as mathPropertySources draws them, in order.
func TestMathPropertySourcesAreTheBrowsersToo(t *testing.T) {
	raw, err := os.ReadFile("testdata/math-property-sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared []string
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatal(err)
	}
	if sources := mathPropertySources(); !slices.Equal(shared, sources) {
		t.Fatalf("testdata/math-property-sources.json holds %d sources other than the %d mathPropertySources draws; write them there as a JSON array", len(shared), len(sources))
	}
}

// mathContainer is a document holding one formula whose source is X, read by a build that
// creates math, so each source is held in each place a formula stands.
type mathContainer struct{ name, markdown string }

var (
	inlineMathContainers = []mathContainer{
		{"top level", "Before $X$ after.\n"},
		{"tight list item", "- Item $X$ after\n- Next\n"},
		{"quote", "> Before $X$ after.\n"},
		{"table cell", "| h |\n| --- |\n| Before $X$ after |\n"},
	}
	displayMathContainers = []mathContainer{
		{"top level", "Above.\n\n$$\nX\n$$\n\nBelow.\n"},
		{"tight list item", "- Item\n  $$\n  X\n  $$\n- Next\n"},
		{"quote", "> $$\n> X\n> $$\n"},
	}
)

// withFormulaSource is template, a document holding one formula of nodeType whose source is X,
// with source in its place.
func withFormulaSource(t *testing.T, template *Node, nodeType, source string) *Node {
	t.Helper()
	tree := cloneNode(template)
	found := 0
	Walk(tree, func(node *Node) bool {
		if node.Type == nodeType && mathSource(node) == "X" {
			node.Children = mathText(source)
			found++
		}
		return true
	})
	if found != 1 {
		t.Fatalf("the template holds %d %s formulas whose source is X, want one", found, nodeType)
	}
	return tree
}

// formulaSources is the source of each formula of nodeType in tree, in document order.
func formulaSources(tree *Node, nodeType string) []string {
	var sources []string
	Walk(tree, func(node *Node) bool {
		if node.Type == nodeType {
			sources = append(sources, mathSource(node))
		}
		return true
	})
	return sources
}

// sourcePropertyFailure is how tree, written with Update by a build that creates math and read
// with Read, fails the source property, or "" where it holds: the tree Read gives holds want, the
// sources of its formulas of nodeType, and reads back from its rendering as itself.
func sourcePropertyFailure(tree *Node, nodeType string, want []string) string {
	EnsureBlockIDs(tree)
	doc := crdt.New(crdt.WithClientID(9))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
		return fmt.Sprintf("Update refuses the tree: %v", err)
	}
	got, err := Read(fragment)
	if err != nil {
		return fmt.Sprintf("Read refuses the written tree: %v", err)
	}
	rendered, err := Render(got)
	if err != nil {
		return fmt.Sprintf("Render refuses the read tree: %v", err)
	}
	if sources := formulaSources(got, nodeType); strings.Join(sources, "\x00") != strings.Join(want, "\x00") || len(sources) != len(want) {
		return fmt.Sprintf("Read gives the sources %q, want %q (rendered %q)", sources, want, rendered)
	}
	back, err := ReadBack(got)
	if err != nil {
		return fmt.Sprintf("the rendering %q does not read back: %v", rendered, err)
	}
	if !back.Equal(got) {
		gotJSON, _ := got.JSON()
		backJSON, _ := back.JSON()
		return fmt.Sprintf("the rendering %q reads back as\n%s\nwant\n%s", rendered, backJSON, gotJSON)
	}
	return ""
}

// Every generated source reads back, written in each place a formula stands by a build that creates
// math: the tree Go's read of the written document gives reads back from its rendering as itself.
// An inline source reads as its canonical form (CanonicalInlineSource), a cell's in a table cell,
// and as no formula where that is empty, a source holding line endings and pipes included; a
// display source reads as it was written, a blank line, a whitespace line, a line of dollars and a
// line feed at either end included, in a tight list item too.
func TestMathSourcePropertyReadsBackInEveryContainer(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	sources := mathPropertySources()
	for _, family := range []struct {
		nodeType   string
		containers []mathContainer
	}{
		{"math_inline", inlineMathContainers},
		{"math_block", displayMathContainers},
	} {
		for _, container := range family.containers {
			t.Run(family.nodeType+"/"+container.name, func(t *testing.T) {
				template, err := Parse(container.markdown)
				if err != nil {
					t.Fatal(err)
				}
				failures := 0
				for _, source := range sources {
					want := []string{source}
					if family.nodeType == "math_inline" {
						want = nil
						if canonical := CanonicalInlineSource(source, container.name == "table cell"); canonical != "" {
							want = []string{canonical}
						}
					}
					tree := withFormulaSource(t, template, family.nodeType, source)
					if failure := sourcePropertyFailure(tree, family.nodeType, want); failure != "" {
						failures++
						if failures <= 8 {
							t.Errorf("source %q: %s", source, failure)
						}
					}
				}
				if failures > 0 {
					t.Errorf("%d of %d sources fail", failures, len(sources))
				}
			})
		}
	}
}

// The canonical form of an inline source drops the whitespace either end holds, the White_Space
// characters both parsers' dollar rules refuse beside a dollar (unicode.IsSpace), drops a backslash
// ending it that escapes nothing, writes each line ending inside it, with the whitespace around
// it, as one space, escapes each `$` no backslash escapes and, in a table cell, writes a `|` after
// an odd run of backslashes, with the last of them, `\Vert`. It is its own canonical form, and its
// whitespace is the whitespace Go's dollar rule refuses: a formula opens before any other
// character, and its canonical source keeps it.
func TestMathCanonicalInlineSource(t *testing.T) {
	for _, row := range []struct {
		source string
		cell   bool
		want   string
	}{
		{"x", false, "x"},
		{"x ", false, "x"},
		{" x", false, "x"},
		{"\tx\u00a0", false, "x"},
		{"x\n", false, "x"},
		{"x\\", false, "x"},
		{"x\\\\", false, "x\\\\"},
		{"x\\\\\\", false, "x\\\\"},
		{"x\\ ", false, "x"},
		{"x \\", false, "x"},
		{"x\\\\ ", false, "x\\\\"},
		{"a$b", false, "a\\$b"},
		{"a\\$b", false, "a\\$b"},
		{"a\\\\$b", false, "a\\\\\\$b"},
		{"$", false, "\\$"},
		{"$$", false, "\\$\\$"},
		{"$1", false, "\\$1"},
		{"\\$", false, "\\$"},
		{"\\", false, ""},
		{" ", false, ""},
		{" \\ ", false, ""},
		{"\\\\", false, "\\\\"},
		{"a b", false, "a b"},
		{"\ufeffx\u200b", false, "\ufeffx\u200b"},
		{"a\nb", false, "a b"},
		{"a\r\nb", false, "a b"},
		{"a\rb", false, "a b"},
		{"a \n\t b", false, "a b"},
		{"a\n\nb", false, "a b"},
		{"a\u00a0\n b", false, "a b"},
		{"a\u2028b", false, "a\u2028b"},
		{"a\\\nb", false, "a\\ b"},
		{"$\n$", false, "\\$ \\$"},
		{"\\|x\\|", false, "\\|x\\|"},
		{"|x|", true, "|x|"},
		{"\\|x\\|", true, "\\Vert x\\Vert"},
		{"a\\|b", true, "a\\Vert b"},
		{"a\\|1", true, "a\\Vert1"},
		{"a\\| b", true, "a\\Vert b"},
		{"a\\|", true, "a\\Vert"},
		{"a\\\\|b", true, "a\\\\|b"},
		{"a\\\\\\|b", true, "a\\\\\\Vert b"},
		{"\\|$", true, "\\Vert\\$"},
		{"a\\|@b", true, "a\\Vert @b"},
	} {
		if got := CanonicalInlineSource(row.source, row.cell); got != row.want {
			t.Errorf("CanonicalInlineSource(%q, %t) = %q, want %q", row.source, row.cell, got, row.want)
		}
	}
	for _, source := range mathPropertySources() {
		for _, cell := range []bool{false, true} {
			canonical := CanonicalInlineSource(source, cell)
			if again := CanonicalInlineSource(canonical, cell); again != canonical {
				t.Errorf("CanonicalInlineSource(%q, %t) = %q, whose canonical form is %q", source, cell, canonical, again)
			}
		}
	}
	restore := CreateStagedForTest()
	defer restore()
	for _, edge := range []rune{'\t', '\v', '\f', ' ', '\u0085', '\u00a0', '\u1680', '\u2000', '\u2028', '\u202f', '\u3000', '\u200b', '\ufeff', 'x'} {
		space := unicode.IsSpace(edge)
		if trimmed := CanonicalInlineSource(string(edge)+"y"+string(edge), false) == "y"; trimmed != space {
			t.Errorf("%U: the canonical form drops it %t, unicode.IsSpace says %t", edge, trimmed, space)
		}
		for _, markdown := range []string{"a $" + string(edge) + "y$ b\n", "a $y" + string(edge) + "$ b\n"} {
			tree, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			if opens := len(formulaSources(tree, "math_inline")) == 1; opens == space {
				t.Errorf("%U: %q reads a formula %t, but the canonical form drops it %t", edge, markdown, opens, space)
			}
		}
	}
}

// A dollar written as a backslash escape or a character reference keeps no following `$` from
// opening a formula, as Pandoc reads it, on a build that creates math: `a\$$y$` is the text `a$`
// and the formula `y`, and `&#36;$x$` the text `$` and the formula `x`. Go writes a text dollar
// right before a formula as the browser editor's writer does, `\$`, and the writing reads back. A
// dollar written bare still keeps the next from opening: an escaped backslash escapes no dollar.
func TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	formula := func(source string) *Node { return &Node{Type: "math_inline", Children: mathText(source)} }
	for _, row := range []struct {
		markdown string
		want     []*Node
		written  string
	}{
		{"a\\$$y$\n", []*Node{text("a$"), formula("y")}, "a\\$$y$\n"},
		{"&#36;$x$\n", []*Node{text("$"), formula("x")}, "\\$$x$\n"},
		{"[&#36;$x$](u)\n", nil, "[\\$$x$](u)\n"},
		{"a\\\\\\$$y$\n", []*Node{text("a\\$"), formula("y")}, "a\\\\\\$$y$\n"},
		{"a\\\\$$y$\n", []*Node{text("a\\$$y$")}, "a\\\\\\$\\$y\\$\n"},
	} {
		t.Run(row.markdown, func(t *testing.T) {
			got, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.want != nil {
				want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.want}}}
				if !got.Equal(want) {
					gotJSON, _ := got.JSON()
					wantJSON, _ := want.JSON()
					t.Fatalf("%q reads\n%s\nwant\n%s", row.markdown, gotJSON, wantJSON)
				}
			}
			if rendered, err := Render(got); err != nil || rendered != row.written {
				t.Fatalf("Render = %q, %v; want %q", rendered, err, row.written)
			}
			if back, err := ReadBack(got); err != nil || !back.Equal(got) {
				t.Fatalf("%q does not read back: %v", row.written, err)
			}
		})
	}
}

// A build that does not read math reads the texts of the measured display failure, and the
// dollars before a formula, exactly as main reads and writes them: the math fence's lines are no
// lines of a formula there, and a dollar before a dollar is text.
func TestMathOffReadsTheDisplayListTextsAsTheBase(t *testing.T) {
	item := func(spread bool, paragraphs ...string) string {
		var content []string
		for _, paragraph := range paragraphs {
			content = append(content, `{"type":"paragraph","content":[{"type":"text","text":"`+paragraph+`"}]}`)
		}
		return fmt.Sprintf(`{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":%t},"content":[%s]}`, spread, strings.Join(content, ","))
	}
	list := func(items ...string) string {
		return `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` + strings.Join(items, ",") + `]}]}`
	}
	paragraph := func(value string) string {
		return `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"` + value + `"}]}]}`
	}
	for _, row := range []struct{ markdown, want, written string }{
		{"- Item\n  $$\n   \n  $$\n- Next\n", list(item(true, "Item $$", "$$"), item(false, "Next")), "- Item $$\n\n  $$\n- Next\n"},
		{"- Item\n  $$\n  x\n  \n  $$\n- Next\n", list(item(true, "Item $$ x", "$$"), item(false, "Next")), "- Item $$ x\n\n  $$\n- Next\n"},
		{"- Item\n  $$\n  \n  x\n  $$\n- Next\n", list(item(true, "Item $$", "x $$"), item(false, "Next")), "- Item $$\n\n  x $$\n- Next\n"},
		{"a\\$$y$\n", paragraph("a$$y$"), "a$$y$\n"},
		{"&#36;$x$\n", paragraph("$$x$"), "$$x$\n"},
	} {
		got, err := Parse(row.markdown)
		if err != nil {
			t.Fatal(err)
		}
		want, err := FromJSON([]byte(row.want))
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(want) {
			gotJSON, _ := got.JSON()
			t.Errorf("%q reads\n%s\nwant main's\n%s", row.markdown, gotJSON, row.want)
		}
		if rendered, err := Render(got); err != nil || rendered != row.written {
			t.Errorf("%q renders %q, %v; want main's %q", row.markdown, rendered, err, row.written)
		}
	}
}

// formulaElement is the inline formula element of the first paragraph of fragment, its second
// child, and the text holding its source.
func formulaElement(t *testing.T, fragment *crdt.YXmlFragment) (*crdt.YXmlElement, *crdt.YXmlText) {
	t.Helper()
	paragraph, ok := fragment.Children()[0].(*crdt.YXmlElement)
	if !ok || len(paragraph.Children()) < 2 {
		t.Fatal("the first block is no paragraph holding a formula")
	}
	formula, ok := paragraph.Children()[1].(*crdt.YXmlElement)
	if !ok || formula.NodeName != "math_inline" {
		t.Fatal("the paragraph's second child is no inline formula")
	}
	source, ok := formula.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatal("the formula holds no text")
	}
	return formula, source
}

// typeInto writes typed over the whole of source, as a person editing the formula leaves it.
func typeInto(doc *crdt.Doc, source *crdt.YXmlText, typed string) {
	doc.Transact(func(txn *crdt.Transaction) {
		source.Delete(txn, 0, source.Len())
		if typed != "" {
			source.Insert(txn, 0, typed, nil)
		}
	})
}

// roomSource is what the room holds as the formula's source.
func roomSource(doc *crdt.Doc, formula *crdt.YXmlElement) string {
	var held string
	doc.Transact(func(*crdt.Transaction) { held = formulaSourceInTransaction(formula) })
	return held
}

// A room whose formula a person is typing holds a source that is not canonical, which Go reads in
// its canonical form. A write of the tree Go read, changing another block or the formula's marks,
// leaves the source the person is typing as it is, in the same element; a write of another source
// writes that one, in its canonical form.
func TestMathRoomKeepsATypedSourceAWriteOfItsCanonicalFormLeaves(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	strong := Mark{Type: "strong", Attrs: Attrs{"marker": "*"}}
	for _, row := range []struct{ typed, canonical string }{
		{"a ", "a"},
		{" a", "a"},
		{"a\\", "a"},
		{"a + ", "a +"},
		{"p$q", "p\\$q"},
	} {
		t.Run(row.typed, func(t *testing.T) {
			tree, err := Parse("Before $a$ after.\n\nNext.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			formula, source := formulaElement(t, fragment)
			typeInto(doc, source, row.typed)
			read, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if sources := formulaSources(read, "math_inline"); len(sources) != 1 || sources[0] != row.canonical {
				t.Fatalf("Go reads the typed source %q as %q, want %q", row.typed, sources, row.canonical)
			}
			read.Children[1].Children[0].Text = "Next, edited."
			writeUpdate(t, doc, fragment, read)
			kept, _ := formulaElement(t, fragment)
			if kept != formula || roomSource(doc, formula) != row.typed {
				t.Fatalf("a write of another block left the formula %q in the same element %t, want %q kept", roomSource(doc, kept), kept == formula, row.typed)
			}
			if after, err := Read(fragment); err != nil || TextContent(after.Children[1]) != "Next, edited." {
				t.Fatalf("the write of the other block was not written: %v", err)
			}
			read.Children[0].Children[1].Marks = []Mark{strong}
			writeUpdate(t, doc, fragment, read)
			if kept, _ := formulaElement(t, fragment); kept != formula || roomSource(doc, formula) != row.typed {
				t.Fatalf("a write of the formula's marks left the source %q, want %q kept", roomSource(doc, formula), row.typed)
			}
			if after, err := Read(fragment); err != nil || !HasMark(after.Children[0].Children[1], "strong") {
				t.Fatalf("the formula's mark was not written: %v", err)
			}
			read.Children[0].Children[1].Children = mathText("b ")
			writeUpdate(t, doc, fragment, read)
			if written := roomSource(doc, formula); written != "b" {
				t.Fatalf("a write of another source left %q, want its canonical form %q", written, "b")
			}
		})
	}
}

// Go finds a quote in the tree it reads, which holds each inline source in its canonical form and
// no formula whose canonical source is empty, and writes a mark over it into the room, which holds
// the source as a person typed it. The mark lands on the words quoted after such a formula, in its
// paragraph and in the next one, and a quote holding the formula whole marks the formula.
func TestMathMarkAfterAFormulaTheRoomHoldsAsTypedLandsOnItsWords(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range []struct {
		name, typed string
		// erased takes the formula's text out of it, as the editor erases a source.
		erased bool
	}{
		{"a source ending in spaces", "a + ", false},
		{"a source opening with a space", " z", false},
		{"a source of a backslash", "\\", false},
		{"a source holding a dollar", "p$q", false},
		{"an emptied source", "", false},
		{"an erased source", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse("Before $f$ after words.\n\nNext words here.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			formula, source := formulaElement(t, fragment)
			if row.erased {
				doc.Transact(func(txn *crdt.Transaction) { formula.Delete(txn, 0, 1) })
			} else {
				typeInto(doc, source, row.typed)
			}
			canonical := CanonicalInlineSource(row.typed, false)
			quotes := []string{"after words", "Next words", "here"}
			if canonical != "" {
				quotes = append(quotes, "Before "+canonical+" after", canonical)
			}
			for index, quote := range quotes {
				read, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				r, err := FindQuote(read, quote, nil, nil)
				if err != nil {
					t.Fatalf("find %q: %v", quote, err)
				}
				id := fmt.Sprintf("c%d", index)
				doc.Transact(func(txn *crdt.Transaction) {
					err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: Attrs{"by": "user:bob", "id": id}})
				})
				if err != nil {
					t.Fatalf("mark %q: %v", quote, err)
				}
				after, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				// A quote of the source alone marks the formula, whose span takes in its edges.
				want := r
				if quote == canonical {
					want = Range{From: r.From - 1, To: r.To + 1}
				}
				if found, marked, ok := FindMark(after, "proofComment", id); !ok || marked != quote || found != want {
					t.Errorf("the comment over %q at %+v reads %q at %+v (found %t), want %+v", quote, r, marked, found, ok, want)
				}
			}
			if !row.erased && roomSource(doc, formula) != row.typed {
				t.Errorf("the marks changed the typed source to %q", roomSource(doc, formula))
			}
		})
	}
}

// An incremental render (Layout.Splice) of a block writes what the whole render writes: a text
// dollar escaped where the document is written as one whose read-back reads math, a build that
// creates math or a document holding a formula, and bare where it is not, as main writes it. A
// change that makes the document read math or stop reading it rewrites blocks it did not touch,
// so it is a whole render.
func TestMathIncrementalRenderWritesWhatTheWholeRenderWrites(t *testing.T) {
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	formula := &Node{Type: "paragraph", Children: []*Node{text("Before "), {Type: "math_inline", Children: mathText("x")}, text(" after $3.")}}
	document := func(first *Node) *Node {
		return &Node{Type: "doc", Children: []*Node{first, paragraph("Costs $5 here."), paragraph("Third $1.")}}
	}
	plain, holding := document(paragraph("Before x after $3.")), document(formula)
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				restore := CreateStagedForTest()
				defer restore()
			}
			spliceCase(t, "a text dollar beside a formula", holding, map[int]*Node{1: paragraph("Costs $6 here.")}, true)
			spliceCase(t, "a formula beside a text dollar", holding, map[int]*Node{0: formula}, true)
			spliceCase(t, "a text dollar where no formula stands", plain, map[int]*Node{1: paragraph("Costs $6 here.")}, true)
			// On a build that does not create math the first formula, or the end of the last, turns
			// every block's dollars around.
			spliceCase(t, "the first formula", plain, map[int]*Node{0: formula}, build.creating)
			spliceCase(t, "the end of the last formula", holding, map[int]*Node{0: paragraph("Before x after $3.")}, build.creating)
			markdown, _, layout, err := RenderWithLayout(plain)
			if err != nil {
				t.Fatal(err)
			}
			got, _, ok := layout.Splice(markdown, []int{1}, func(index int) (*Node, error) {
				return replaceBlocks(plain, map[int]*Node{1: paragraph("Costs $6 here.")}).Children[index], nil
			})
			want := "Before x after $3.\n\nCosts $6 here.\n\nThird $1.\n"
			if build.creating {
				want = "Before x after \\$3.\n\nCosts \\$6 here.\n\nThird \\$1.\n"
			}
			if !ok || got != want {
				t.Fatalf("the incremental render wrote %q (answered %t), want %q", got, ok, want)
			}
		})
	}
}

// In a table cell a person may type a `|` after an odd run of backslashes, which Go reads in the
// cell's canonical form, `\Vert`. A write of the tree Go read leaves the typed source as it is, and
// a mark quoted after the formula, in its cell and in the next, lands on the words quoted.
func TestMathCellRoomKeepsATypedSourceAndMarksLandAfterIt(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	tree, err := Parse("| h | i |\n| --- | --- |\n| Before $a$ after words | next words |\n\nBelow.\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, tree)
	var formula *crdt.YXmlElement
	var walk func(frag *crdt.YXmlFragment)
	walk = func(frag *crdt.YXmlFragment) {
		for _, child := range frag.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok {
				if element.NodeName == "math_inline" {
					formula = element
				}
				walk(&element.YXmlFragment)
			}
		}
	}
	walk(fragment)
	source, ok := formula.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatal("the formula holds no text")
	}
	const typed = "p\\|q"
	typeInto(doc, source, typed)
	read, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if sources := formulaSources(read, "math_inline"); len(sources) != 1 || sources[0] != "p\\Vert q" {
		t.Fatalf("Go reads the typed cell source %q as %q, want %q", typed, sources, "p\\Vert q")
	}
	if back, err := ReadBack(read); err != nil || !back.Equal(read) {
		rendered, _ := Render(read)
		t.Fatalf("the cell does not read back from %q: %v", rendered, err)
	}
	read.Children[1].Children[0].Text = "Below, edited."
	writeUpdate(t, doc, fragment, read)
	if held := roomSource(doc, formula); held != typed {
		t.Fatalf("a write of another block left the cell's formula %q, want %q kept", held, typed)
	}
	for index, quote := range []string{"after words", "next words", "Before p\\Vert q after"} {
		read, err := Read(fragment)
		if err != nil {
			t.Fatal(err)
		}
		r, err := FindQuote(read, quote, nil, nil)
		if err != nil {
			t.Fatalf("find %q: %v", quote, err)
		}
		id := fmt.Sprintf("c%d", index)
		doc.Transact(func(txn *crdt.Transaction) {
			err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: Attrs{"by": "user:bob", "id": id}})
		})
		if err != nil {
			t.Fatalf("mark %q: %v", quote, err)
		}
		after, err := Read(fragment)
		if err != nil {
			t.Fatal(err)
		}
		if found, marked, ok := FindMark(after, "proofComment", id); !ok || marked != quote || found != r {
			t.Errorf("the comment over %q at %+v reads %q at %+v (found %t)", quote, r, marked, found, ok)
		}
	}
}
