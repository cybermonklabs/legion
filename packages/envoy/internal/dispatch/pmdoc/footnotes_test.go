package pmdoc

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"
)

func TestABlockCallsTheLabelsItsOwnDefinitionsDoNotDefine(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	reference := func(label string) *Node {
		return &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
	}
	block := &Node{Type: "blockquote", Children: []*Node{
		{Type: "paragraph", Children: []*Node{
			text("Calls "), reference("b"), text(", "), reference("a"), text(", "), reference("b"),
			text(" again, "), reference("C"), text(" and "), reference("d"), text("."),
		}},
		bulletList(false, listItem(false, &Node{Type: "paragraph", Children: []*Node{text("In a list "), reference("c")}})),
		footnoteDefinition("c", paragraph("Defined in the block.")),
	}}
	if got, want := CalledFootnoteLabels(block), []string{"b", "a", "d"}; !slices.Equal(got, want) {
		t.Errorf("CalledFootnoteLabels = %q, want %q", got, want)
	}
	if got := CalledFootnoteLabels(paragraph("No call.")); len(got) != 0 {
		t.Errorf("CalledFootnoteLabels of a block with no reference = %q, want none", got)
	}
}

func TestABlockCallingEachLabelTwiceNamesEachOnceInTheOrderOfItsFirstCall(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	reference := func(label string) *Node {
		return &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
	}
	block := &Node{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}, Children: []*Node{
		{Type: "paragraph", Children: []*Node{
			text("Calls "), reference("b"), text(", "), reference("a"), text(", "), reference("c"),
			text(" and "), reference("b"), text(" again."),
		}},
		{Type: "paragraph", Children: []*Node{
			text("Then "), reference("A"), text(", "), reference("d"), text(", "), reference("a"),
			text(" and "), reference("c"), text(" again."),
		}},
		footnoteDefinition("C", paragraph("Defined in the block.")),
	}}
	if got, want := CalledFootnoteLabels(block), []string{"b", "a", "A", "d"}; !slices.Equal(got, want) {
		t.Errorf("CalledFootnoteLabels = %q, want %q", got, want)
	}
}

func BenchmarkATypedBlockCallingEightThousandLabels(b *testing.B) {
	const labels, perParagraph = 8_000, 100
	block := &Node{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}}
	for first := 0; first < labels; first += perParagraph {
		calls := &Node{Type: "paragraph"}
		for index := first; index < first+perParagraph; index++ {
			calls.Children = append(calls.Children,
				&Node{Type: "text", Text: " calls "},
				&Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("l" + strconv.Itoa(index))}}})
		}
		block.Children = append(block.Children, calls)
	}
	block.Children = append(block.Children, footnoteDefinition("L0", paragraph("Defined in the block.")))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if got := CalledFootnoteLabels(block); len(got) != labels-1 {
			b.Fatalf("CalledFootnoteLabels answers %d labels, want %d", len(got), labels-1)
		}
	}
}

func TestStandInDefinitionsReadBackAsTheLabelsTheyStandFor(t *testing.T) {
	t.Parallel()
	const markdown = "See [^a\\]b] and [^k1]."
	if got := WithStandInDefinitions(markdown, nil); got != markdown {
		t.Errorf("WithStandInDefinitions with no labels = %q, want %q", got, markdown)
	}
	labels := []string{"a]b", "k1"}
	withStandIns := WithStandInDefinitions(markdown, labels)
	if want := markdown + "\n\n[^a\\]b]: x\n\n[^k1]: x"; withStandIns != want {
		t.Fatalf("WithStandInDefinitions = %q, want %q", withStandIns, want)
	}
	doc := ReadForDisplay(withStandIns, DisplayLatest)
	var called, defined []string
	for _, node := range collect(doc, func(n *Node) bool { return n.Type == "footnote_reference" }) {
		label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
		called = append(called, label)
	}
	for _, node := range doc.Children[1:] {
		label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
		defined = append(defined, node.Type+" "+label)
	}
	if !slices.Equal(called, labels) {
		t.Errorf("%q reads the references %q, want %q", withStandIns, called, labels)
	}
	if want := []string{"footnote_definition a]b", "footnote_definition k1"}; !slices.Equal(defined, want) {
		t.Errorf("%q reads %q after its paragraph, want %q", withStandIns, defined, want)
	}
}

func TestStandInDefinitionBudgetCountsEscapedLabelsBeforeConstruction(t *testing.T) {
	t.Parallel()
	const markdown = "Read the indexed note."
	labels := []string{"a]b", "a b", "a\tb", "a\u2003b", "&amp;", "\\", "\xff"}
	const want = markdown + "\n\n[^a\\]b]: x\n\n[^a&#32;b]: x\n\n[^a&#9;b]: x\n\n[^a&#8195;b]: x\n\n[^\\&amp;]: x\n\n[^\\\\]: x\n\n[^�]: x"
	size, fits := standInDefinitionsSize(markdown, labels)
	if !fits || size != len(want) {
		t.Fatalf("temporary definition budget = %d, fits %v; want %d", size, fits, len(want))
	}
	if got := WithStandInDefinitions(markdown, labels); got != want {
		t.Fatalf("stand-ins = %q; want %q", got, want)
	}
	left := len(`a&#8195;b`)
	var escaped strings.Builder
	if !writeEscapedFootnoteLabel(&escaped, "a\u2003b", &left) || left != 0 || escaped.String() != "a&#8195;b" {
		t.Fatalf("exact escaped label = %q, bytes left %d", escaped.String(), left)
	}
	left = len(`a&#8195;b`) - 1
	if writeEscapedFootnoteLabel(nil, "a\u2003b", &left) {
		t.Fatal("the escaped label fits a budget one byte short")
	}
	left = 1
	if writeEscapedFootnoteLabel(nil, "\u2003", &left) {
		t.Fatal("an expanding label crossed the remaining integer allowance")
	}
}

func TestATextWritesTheDefinedLabelsItsCallsHoldUpToCase(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{
		paragraph("Calls."),
		footnoteDefinition("b", paragraph("B.")),
		footnoteDefinition("a]b", paragraph("A.")),
		{Type: "blockquote", Children: []*Node{footnoteDefinition("esc", paragraph("In a quote."))}},
		footnoteDefinition("b", paragraph("B again.")),
		footnoteDefinition("k1", paragraph("K.")),
		footnoteDefinition("k10", paragraph("Longer.")),
	}}
	defined := FootnoteDefinitionLabels(doc)
	if want := []string{"b", "a]b", "esc", "k1", "k10"}; !slices.Equal(defined, want) {
		t.Fatalf("FootnoteDefinitionLabels = %q, want %q", defined, want)
	}
	const written = "See [^K1], [^a\\]b], \\[^esc] and [^k10x]."
	if got, want := KeyFootnoteLabels(defined).Written(written), []string{"a]b", "esc", "k1"}; !slices.Equal(got, want) {
		t.Errorf("KeyFootnoteLabels(defined).Written(%q) = %q, want %q", written, got, want)
	}
	if got := KeyFootnoteLabels(defined).Written("No call."); len(got) != 0 {
		t.Errorf("KeyFootnoteLabels(defined).Written of a text with no call = %q, want none", got)
	}
}

func longBlockCalls() (block string, nine, nineThousand []string) {
	nine = []string{"k1", "a]b", "k3", "src", "k5", "fig", "k7", "ref", "k9"}
	calls := []string{"k1", "src", "K3", "a\\]b", "zz", "k5", "fig", "k1", "k7", "Ref", "k9", "a\\]b", "k3"}
	var written strings.Builder
	for sentence := 1; written.Len() < 2_700; sentence++ {
		fmt.Fprintf(&written, "Step %d reads what the step before it wrote and writes what the next one reads[^%s]. ", sentence, calls[(sentence-1)%len(calls)])
	}
	nineThousand = make([]string, 0, 9_000)
	for index, filler := 0, 0; index < 9_000; index++ {
		if index%1_000 == 500 {
			nineThousand = append(nineThousand, nine[index/1_000])
			continue
		}
		nineThousand = append(nineThousand, "n"+strconv.Itoa(filler))
		filler++
	}
	return strings.TrimSpace(written.String()), nine, nineThousand
}

const blockCallsAllocsChildEnv = "ENVOY_TEST_BLOCK_CALLS_ALLOCS_CHILD"

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func TestABlocksCallsCostNothingForEachLabelItsDocumentDefines(t *testing.T) {
	if !alonetest.Child(blockCallsAllocsChildEnv) {
		alonetest.Run(t, blockCallsAllocsChildEnv, 1)
		return
	}
	block, nine, nineThousand := longBlockCalls()
	few, many := KeyFootnoteLabels(nine), KeyFootnoteLabels(nineThousand)
	if got := few.Written(block); !slices.Equal(got, nine) {
		t.Errorf("the block's reading against the keys of 9 labels = %q, want %q", got, nine)
	}
	if got := many.Written(block); !slices.Equal(got, nine) {
		t.Errorf("the block's reading against the keys of 9,000 labels = %q, want %q", got, nine)
	}
	fewAllocs := testing.AllocsPerRun(10, func() { few.Written(block) })
	manyAllocs := testing.AllocsPerRun(10, func() { many.Written(block) })
	alonetest.Measured(t, "%v allocations against the keys of 9 labels, %v against those of 9,000, for a block of %d bytes", fewAllocs, manyAllocs, len(block))
	if manyAllocs > fewAllocs {
		t.Errorf("the reading of a block of %d bytes makes %v allocations against the keys of 9,000 labels and %v against those of 9; want no more against more labels", len(block), manyAllocs, fewAllocs)
	}
}

const blockTextAllocsChildEnv = "ENVOY_TEST_BLOCK_TEXT_ALLOCS_CHILD"

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func paragraphInPieces(pieces int) *Node {
	var text [][]*Node
	for range pieces / 2 {
		text = append(text, runs("a", codeMark()), runs(" b "))
	}
	doc := synthDoc(synthParagraph(joinedRuns("", append(text, runs("end", codeMark()))...)...))
	EnsureBlockIDs(doc)
	return doc
}

func TestABlocksTextIsNotCopiedForEachPieceOfIt(t *testing.T) {
	if !alonetest.Child(blockTextAllocsChildEnv) {
		alonetest.Run(t, blockTextAllocsChildEnv, 1)
		return
	}
	inPieces := func(pieces int) *Node {
		tree := paragraphInPieces(pieces)
		if len(tree.Children) != 1 || len(tree.Children[0].Children) != pieces+1 {
			t.Fatalf("the fixture is no single block of %d pieces", pieces+1)
		}
		return tree
	}
	few, many := inPieces(10), inPieces(4000)
	reading := func(tree *Node) float64 { return testing.AllocsPerRun(10, func() { BlockText(tree) }) }
	comparing := func(tree *Node) float64 {
		prior := BlockText(tree)
		return testing.AllocsPerRun(10, func() { BlocksGainingText(prior, tree) })
	}
	fewAllocs, manyAllocs, compared := reading(few), reading(many), comparing(many)
	alonetest.Measured(t, "%v allocations for the text of a block in 11 pieces, %v for one in 4,001, and %v to compare that one with the same text", fewAllocs, manyAllocs, compared)
	if manyAllocs > fewAllocs {
		t.Errorf("the text of a block in 4,001 pieces takes %v allocations and that of one in 11 pieces %v; want no more for more pieces", manyAllocs, fewAllocs)
	}
	if compared > manyAllocs {
		t.Errorf("the comparison of an unchanged text takes %v allocations and its reading alone %v; want no more", compared, manyAllocs)
	}
}

func BenchmarkALongBlocksCallsAgainstNineThousandLabels(b *testing.B) {
	block, nine, nineThousand := longBlockCalls()
	keys := KeyFootnoteLabels(nineThousand)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if got := keys.Written(block); !slices.Equal(got, nine) {
			b.Fatalf("the block's reading answers %q, want %q", got, nine)
		}
	}
}

func longLabelOpenCalls() (open, escaped string, labels []string) {
	open = strings.Repeat("[^", 24_999) + "[^k1]"
	escaped = strings.Repeat(`\[^`, 16_665) + `\[^k1]`
	return open, escaped, []string{"k1", strings.Repeat("x", 50_000)}
}

func TestALongBlocksOpenCallsAgainstALongLabelWriteTheSameLabels(t *testing.T) {
	t.Parallel()
	open, escaped, labels := longLabelOpenCalls()
	want := []string{"k1"}
	for _, block := range []struct{ name, markdown string }{{"open", open}, {"escaped", escaped}} {
		if got := KeyFootnoteLabels(labels).Written(block.markdown); !slices.Equal(got, want) {
			t.Errorf("the reading of the %s block of %d bytes = %q, want %q", block.name, len(block.markdown), got, want)
		}
	}
}

func BenchmarkALongBlocksOpenCallsAgainstALongLabel(b *testing.B) {
	open, escaped, labels := longLabelOpenCalls()
	keys := KeyFootnoteLabels(labels)
	want := []string{"k1"}
	read := func(markdown string) func(*testing.B) {
		return func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if got := keys.Written(markdown); !slices.Equal(got, want) {
					b.Fatalf("the block's reading answers %q, want %q", got, want)
				}
			}
		}
	}
	b.Run("open", read(open))
	b.Run("escaped", read(escaped))
}

func TestFootnoteReferencesResolveAsGoldmarksParserResolvesThem(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("l", 1500)
	for _, test := range []struct{ name, markdown string }{
		{"repeated references", "a[^b] b[^a] c[^b] d[^a] e[^c] f[^b]\n\n[^a]: x\n\n[^b]: y\n\n[^c]: z\n"},
		{"references to no definition", "a[^nope] b[^a] c[^missing] d[^a] e[^]\n\n[^a]: x\n"},
		{"a label defined twice", "a[^a] b[^a]\n\n[^a]: first\n\n[^a]: second\n"},
		{"a label of 1,500 characters", "a[^" + long + "] b[^" + long + "x] c[^" + long + "]\n\n[^" + long + "]: x\n"},
		{"an image's ! before a reference", "a![^a] b\n\n[^a]: x\n"},
		{"references after their definitions", "[^a]: x\n\n[^b]: y\n\nc[^b] d[^a] e[^b]\n"},
		{"no definition at all", "a[^a] b[^b]\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := []byte(test.markdown)
			pc, _ := blockReader.readContext(false, NewWriteBudget(), 0)
			ours := footnoteNumbering(readSource(blockReader.md.Parser(), source, pc))
			theirs := footnoteNumbering(goldmark.New(goldmark.WithExtensions(extension.Footnote)).Parser().Parse(gmtext.NewReader(source)))
			if ours != theirs {
				t.Errorf("%q: the document reader numbers %s, goldmark's footnote extension %s", test.markdown, ours, theirs)
			}
		})
	}
}

func footnoteNumbering(root ast.Node) string {
	var references, definitions []string
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *extensionast.FootnoteLink:
			references = append(references, strconv.Itoa(node.Index))
		case *extensionast.Footnote:
			if node.Index > 0 {
				definitions = append(definitions, fmt.Sprintf("%q=%d", node.Ref, node.Index))
			}
		}
		return ast.WalkContinue, nil
	})
	slices.Sort(definitions)
	return fmt.Sprintf("references [%s] and definitions [%s]", strings.Join(references, " "), strings.Join(definitions, " "))
}

func TestFootnoteReferencesResolveToAnEqualLabelFirstAndThenToOneEqualUpToCase(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		resolved       []string
		rendered       string
	}{
		{
			name:     "two definitions apart only in case, each referred to by its own label, and one reference equal to neither",
			markdown: "Upper [^AB], lower [^ab], mixed [^Ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			resolved: []string{`1: definition "AB", as written`, `2: definition "ab", as written`, `2: definition "ab", written "Ab"`},
			rendered: "Upper [^AB], lower [^ab], mixed [^Ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "the reference equal to neither first",
			markdown: "Mixed [^Ab], upper [^AB], lower [^ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			resolved: []string{`1: definition "ab", written "Ab"`, `2: definition "AB", as written`, `1: definition "ab", as written`},
			rendered: "Mixed [^Ab], upper [^AB], lower [^ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "an image's bang before a reference",
			markdown: "Bang ![^AB] and ![^aB].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			resolved: []string{`1: definition "AB", as written`, `2: definition "ab", written "aB"`},
			rendered: "Bang \\![^AB] and \\![^aB].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "a reference no definition matches",
			markdown: "None [^zz], one [^ab].\n\n[^ab]: lower\n",
			resolved: []string{`1: definition "ab", as written`},
			rendered: "None [^zz], one [^ab].\n\n[^ab]: lower\n",
		},
		{
			name:     "a bang whose next byte opens no label, beside the definition its rest would name",
			markdown: "t !x^a] u\n\n[^a]: d\n",
			resolved: nil,
			rendered: "t !x^a] u\n\n[^a]: d\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved := footnoteResolutions(t, test.markdown)
			if got, want := strings.Join(resolved, "; "), strings.Join(test.resolved, "; "); got != want {
				t.Errorf("references resolved as %q, want %q", got, want)
			}
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if rendered != test.rendered {
				t.Errorf("Render(Parse()) = %q, want %q", rendered, test.rendered)
			}
		})
	}
}

func footnoteResolutions(t *testing.T, markdown string) []string {
	t.Helper()
	pc, _ := blockReader.readContext(false, NewWriteBudget(), 0)
	source := []byte(markdown)
	root := readSource(blockReader.md.Parser(), source, pc)
	definitions := map[int]string{}
	var links []*extensionast.FootnoteLink
	if err := ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *extensionast.Footnote:
			if node.Index > 0 {
				definitions[node.Index] = string(node.Ref)
			}
		case *extensionast.FootnoteLink:
			links = append(links, node)
		}
		return ast.WalkContinue, nil
	}); err != nil {
		t.Fatal(err)
	}
	var resolved []string
	for _, link := range links {
		written := "as written"
		if label, set := link.AttributeString(string(referenceLabelAttr)); set {
			written = fmt.Sprintf("written %q", label)
		}
		resolved = append(resolved, fmt.Sprintf("%d: definition %q, %s", link.Index, definitions[link.Index], written))
	}
	return resolved
}
