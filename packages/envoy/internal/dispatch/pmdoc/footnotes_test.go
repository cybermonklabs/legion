package pmdoc

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
)

// A block calls each label of its footnote references once, in the order it first calls it, as
// the reference holds it. A label a definition inside the block defines, by the label or only up
// to case, is left out, since the block's own reading resolves the call to that definition, and
// so is every label of a node that is no footnote, such as a list item's marker.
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
	if got, want := labelNames(CalledFootnoteLabels(block, nil)), []string{"b", "a", "d"}; !slices.Equal(got, want) {
		t.Errorf("CalledFootnoteLabels = %q, want %q", got, want)
	}
	if got := CalledFootnoteLabels(paragraph("No call."), nil); len(got) != 0 {
		t.Errorf("CalledFootnoteLabels of a block with no reference = %q, want none", got)
	}
}

// A typed block calls each label once however often it calls it, a call in its second paragraph
// of a label its first paragraph called included, in the order it first calls it and as that
// first reference holds it. Repeats compare byte for byte, so `A` and `a` are two labels, while a
// label the block defines itself is left out up to case: its definition of `C` leaves out `c`.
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
	if got, want := labelNames(CalledFootnoteLabels(block, nil)), []string{"b", "a", "A", "d"}; !slices.Equal(got, want) {
		t.Errorf("CalledFootnoteLabels = %q, want %q", got, want)
	}
}

// BenchmarkATypedBlockCallingEightThousandLabels times the labels one typed block calls
// (CalledFootnoteLabels): a requirement whose 80 paragraphs call 8,000 distinct labels, `l0` to
// `l7999`, 100 to a paragraph with text between the calls, and which defines `L0` itself, so that
// `l0` is left out up to case and the check of each call against the block's own definitions runs
// over every call. The block is built once, outside the timed loop.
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
		if got := CalledFootnoteLabels(block, nil); len(got) != labels-1 {
			b.Fatalf("CalledFootnoteLabels answers %d labels, want %d", len(got), labels-1)
		}
	}
}

// labelNames is the Label of each of labels, in order.
func labelNames(labels []FootnoteLabel) []string {
	names := make([]string, len(labels))
	for index, label := range labels {
		names[index] = label.Label
	}
	return names
}

// spelledAsWritten is each of labels as a label whose markdown spells it as it reads.
func spelledAsWritten(labels ...string) []FootnoteLabel {
	spelled := make([]FootnoteLabel, len(labels))
	for index, label := range labels {
		spelled[index] = FootnoteLabel{Label: label, Spelling: label}
	}
	return spelled
}

// Markdown with a stand-in definition of each label it calls reads each call as a reference to
// that label, and its last blocks are the stand-ins, one footnote definition per label in the
// order given. Each stand-in's label is spelled as the label's spelling: the backslash a text the
// Go renderer stored escapes `]` with, a character reference, and, for a label read from no
// markdown, the serializer's own spelling, which writes its calls. With no label the markdown is
// as it stands.
func TestStandInDefinitionsReadBackAsTheLabelsTheyStandFor(t *testing.T) {
	t.Parallel()
	if got := WithStandInDefinitions("See [^a\\]b] and [^k1].", nil); got != "See [^a\\]b] and [^k1]." {
		t.Errorf("WithStandInDefinitions with no labels = %q, want the markdown as it stands", got)
	}
	for _, row := range []struct {
		name, markdown string
		labels         []FootnoteLabel
		want           string
	}{
		{
			name:     "an escaped bracket",
			markdown: "See [^a\\]b] and [^k1].",
			labels:   []FootnoteLabel{{Label: "a]b", Spelling: "a\\]b"}, {Label: "k1", Spelling: "k1"}},
			want:     "See [^a\\]b] and [^k1].\n\n[^a\\]b]: x\n\n[^k1]: x",
		},
		{
			name:     "a character reference",
			markdown: "See [^a&#93;b] and [^k1].",
			labels:   []FootnoteLabel{{Label: "a]b", Spelling: "a&#93;b"}, {Label: "k1", Spelling: "k1"}},
			want:     "See [^a&#93;b] and [^k1].\n\n[^a&#93;b]: x\n\n[^k1]: x",
		},
		{
			name:     "no spelling",
			markdown: "See [^a&#93;b] and [^k1].",
			labels:   []FootnoteLabel{{Label: "a]b"}, {Label: "k1"}},
			want:     "See [^a&#93;b] and [^k1].\n\n[^a&#93;b]: x\n\n[^k1]: x",
		},
	} {
		withStandIns := WithStandInDefinitions(row.markdown, row.labels)
		if withStandIns != row.want {
			t.Errorf("%s: WithStandInDefinitions = %q, want %q", row.name, withStandIns, row.want)
			continue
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
		if want := labelNames(row.labels); !slices.Equal(called, want) {
			t.Errorf("%s: %q reads the references %q, want %q", row.name, withStandIns, called, want)
		}
		if want := []string{"footnote_definition a]b", "footnote_definition k1"}; !slices.Equal(defined, want) {
			t.Errorf("%s: %q reads %q after its paragraph, want %q", row.name, withStandIns, defined, want)
		}
	}
}

// A document defines each label of its footnote definitions once, in document order, a definition
// in a quote included, each with the spelling the document writes it in. A text writes a defined
// label where it holds `[^label]` with the label in that spelling, compared up to case, and an
// escaped call as well, since the characters are what is read; a label that is only the start of a
// written one is not written, and nor is a call spelling the label otherwise, which the parser
// resolves to no definition of it.
func TestATextWritesTheDefinedLabelsItsCallsHoldUpToCase(t *testing.T) {
	t.Parallel()
	const markdown = "Calls.\n\n[^b]: B.\n\n[^a\\]b]: A.\n\n> [^esc]: In a quote.\n\n[^b]: B again.\n\n[^k1]: K.\n\n[^k10]: Longer.\n"
	doc, spellings, err := ParseRenderingWithFootnoteSpellings(markdown)
	if err != nil {
		t.Fatalf("ParseRenderingWithFootnoteSpellings(%q) = %v", markdown, err)
	}
	defined := FootnoteDefinitionLabels(doc, spellings)
	want := []FootnoteLabel{{"b", "b"}, {"a]b", "a\\]b"}, {"esc", "esc"}, {"k1", "k1"}, {"k10", "k10"}}
	if !slices.Equal(defined, want) {
		t.Fatalf("FootnoteDefinitionLabels = %q, want %q", defined, want)
	}
	const written = "See [^K1], [^a\\]b], \\[^esc] and [^k10x]."
	if got, want := labelNames(KeyFootnoteLabels(defined).Written(written)), []string{"a]b", "esc", "k1"}; !slices.Equal(got, want) {
		t.Errorf("KeyFootnoteLabels(defined).Written(%q) = %q, want %q", written, got, want)
	}
	if got := KeyFootnoteLabels(defined).Written("No call."); len(got) != 0 {
		t.Errorf("KeyFootnoteLabels(defined).Written of a text with no call = %q, want none", got)
	}
	const referenced = "Calls.\n\n[^a&#93;b]: A.\n"
	doc, spellings, err = ParseRenderingWithFootnoteSpellings(referenced)
	if err != nil {
		t.Fatalf("ParseRenderingWithFootnoteSpellings(%q) = %v", referenced, err)
	}
	keys := KeyFootnoteLabels(FootnoteDefinitionLabels(doc, spellings))
	for text, want := range map[string][]FootnoteLabel{
		"See [^A&#93;B].": {{"a]b", "a&#93;b"}},
		"See [^a\\]b].":   nil,
	} {
		if got := keys.Written(text); !slices.Equal(got, want) {
			t.Errorf("Written(%q) against %q = %q, want %q", text, referenced, got, want)
		}
	}
}

// A typed block cut from its document reads its calls as the references the document holds,
// whichever spelling the document writes a label in: the labels it calls come with the spellings
// of its calls, and the stand-ins after its content are spelled so.
func TestATypedBlocksCallsReadAsReferencesInTheirDocumentsSpelling(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"a\\]b", "a&#93;b"} {
		markdown := ":::callout{#c1 kind=\"note\" title=\"T\"}\nCalls [^" + spelling + "].\n:::\n\n[^" + spelling + "]: note\n"
		doc, spellings, err := ParseRenderingWithFootnoteSpellings(markdown)
		if err != nil {
			t.Fatalf("ParseRenderingWithFootnoteSpellings(%q) = %v", markdown, err)
		}
		labels := CalledFootnoteLabels(doc.Children[0], spellings)
		if want := []FootnoteLabel{{"a]b", spelling}}; !slices.Equal(labels, want) {
			t.Errorf("CalledFootnoteLabels of %q = %q, want %q", markdown, labels, want)
			continue
		}
		content := "Calls [^" + spelling + "]."
		read := ReadForDisplay(WithStandInDefinitions(content, labels), DisplayLatest)
		called := collect(read, func(n *Node) bool { return n.Type == "footnote_reference" })
		if len(called) != 1 || attrsOf[FootnoteAttrs](called[0].Attrs.Core).Label.Value() != "a]b" {
			t.Errorf("%q with its stand-ins reads the references %d, want one of a]b", content, len(called))
		}
	}
}

// longBlockCalls is the markdown of one block, a paragraph of about 2,700 bytes of prose whose
// calls name nine labels its document defines, some of them more than once, `k3` written `[^K3]`
// as well as `[^k3]`, `ref` written `[^Ref]` and `a]b` written as the Go renderer escaped it,
// `[^a\]b]`, beside a call of `zz`, which nothing defines; nine, those nine labels in definition
// order, each with the spelling its document writes; and nineThousand, 9,000 distinct labels a
// document defines that hold the nine in the same order, one in each thousand, among labels the
// block never calls.
func longBlockCalls() (block string, nine, nineThousand []FootnoteLabel) {
	nine = spelledAsWritten("k1", "a]b", "k3", "src", "k5", "fig", "k7", "ref", "k9")
	nine[1].Spelling = "a\\]b"
	calls := []string{"k1", "src", "K3", "a\\]b", "zz", "k5", "fig", "k1", "k7", "Ref", "k9", "a\\]b", "k3"}
	var written strings.Builder
	for sentence := 1; written.Len() < 2_700; sentence++ {
		fmt.Fprintf(&written, "Step %d reads what the step before it wrote and writes what the next one reads[^%s]. ", sentence, calls[(sentence-1)%len(calls)])
	}
	nineThousand = make([]FootnoteLabel, 0, 9_000)
	for index, filler := 0, 0; index < 9_000; index++ {
		if index%1_000 == 500 {
			nineThousand = append(nineThousand, nine[index/1_000])
			continue
		}
		nineThousand = append(nineThousand, spelledAsWritten("n"+strconv.Itoa(filler))...)
		filler++
	}
	return strings.TrimSpace(written.String()), nine, nineThousand
}

// blockCallsAllocsChildEnv marks the run of the test binary that measures the reading of one
// block's calls alone (TestABlocksCallsCostNothingForEachLabelItsDocumentDefines).
const blockCallsAllocsChildEnv = "ENVOY_TEST_BLOCK_CALLS_ALLOCS_CHILD"

// The reading of one block's calls (FootnoteLabelKeys.Written) against the keys of the 9,000
// labels a document defines makes no more allocations than against the keys of 9, and answers the
// same labels: the nine the block calls, in definition order, those it calls in another case than
// their definitions and the one the Go renderer escaped among them, and not the one nothing defines
// (longBlockCalls). The server makes the keys of the labels a document defines once and reads each
// block of the document against them (footnotesCalledIn), so a reading that cost something for
// each of those labels would cost a request the document's blocks times its labels.
//
// testing.AllocsPerRun counts every allocation the process makes while it measures, those of
// whatever the other tests of this package leave running included. So the test runs the test
// binary again, for this test alone (alonetest), and the measurement is that run's; it fails
// unless that run reports the measurement.
func TestABlocksCallsCostNothingForEachLabelItsDocumentDefines(t *testing.T) {
	// Not parallel: its run alone counts allocations with testing.AllocsPerRun, which panics
	// during a parallel test.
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

// BenchmarkALongBlocksCallsAgainstNineThousandLabels times the reading of one block of about 2,700
// bytes whose calls name nine labels its document defines against the keys of 9,000 labels
// (longBlockCalls), the keys made once outside the timed loop, as the server makes them once for
// a document (footnotesCalledIn).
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

// longLabelOpenCalls is the markdown of two blocks of about 50,000 bytes, each opening thousands of
// calls that its one `]` closes: open, `[^` written 24,999 times and then `[^k1]`, 25,000 calls;
// escaped, `\[^` written 16,665 times and then `\[^k1]`, 16,666 calls, each opened by a `[^` after
// a backslash; and labels, the labels a document defines, `k1` and one label of 50,000 bytes, `x`
// written 50,000 times, which no call of either block names.
func longLabelOpenCalls() (open, escaped string, labels []FootnoteLabel) {
	open = strings.Repeat("[^", 24_999) + "[^k1]"
	escaped = strings.Repeat(`\[^`, 16_665) + `\[^k1]`
	return open, escaped, spelledAsWritten("k1", strings.Repeat("x", 50_000))
}

// A block of about 50,000 bytes whose one `]` closes the 25,000 calls it opens writes `k1` alone
// against the keys of `k1` and of a label of 50,000 bytes, and so does one whose 16,666 calls each
// open after a backslash (longLabelOpenCalls): of the labels those calls run to, from `k1` to one
// of about 50,000 bytes, only `k1` folds to the key of a label the document defines. A document's
// author sets the length of a label, so the reading of a block must not fold each call open within
// a bound that grows with it: against a label of 50,000 bytes such a bound would fold every call of
// both blocks, for an answer that stays `k1` (BenchmarkALongBlocksOpenCallsAgainstALongLabel times
// both readings).
func TestALongBlocksOpenCallsAgainstALongLabelWriteTheSameLabels(t *testing.T) {
	t.Parallel()
	open, escaped, labels := longLabelOpenCalls()
	want := spelledAsWritten("k1")
	for _, block := range []struct{ name, markdown string }{{"open", open}, {"escaped", escaped}} {
		if got := KeyFootnoteLabels(labels).Written(block.markdown); !slices.Equal(got, want) {
			t.Errorf("the reading of the %s block of %d bytes = %q, want %q", block.name, len(block.markdown), got, want)
		}
	}
}

// BenchmarkALongBlocksOpenCallsAgainstALongLabel times the reading of each block of
// longLabelOpenCalls against the keys of `k1` and of a label of 50,000 bytes: open, whose one `]`
// closes the 25,000 calls it opens, and escaped, whose 16,666 calls each open after a backslash.
// The keys are made once outside the timed loop, as the server makes them once for a document
// (footnotesCalledIn).
func BenchmarkALongBlocksOpenCallsAgainstALongLabel(b *testing.B) {
	open, escaped, labels := longLabelOpenCalls()
	keys := KeyFootnoteLabels(labels)
	want := spelledAsWritten("k1")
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

// footnoteReferenceLabels is the label of each footnote reference doc holds, in document order, as
// the reference carries it.
func footnoteReferenceLabels(doc *Node) []string {
	var labels []string
	Walk(doc, func(node *Node) bool {
		if node.Type == "footnote_reference" {
			labels = append(labels, attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())
		}
		return true
	})
	return labels
}

// A footnote reference resolves as the browser editor's parser resolves it: to a definition whose
// label matches it, and a reference that matches none stays text. Each document reads its
// references in document order with the label each carries. A label of 1,500 characters is past
// the 999 characters that parser takes for a label, so neither its definition nor its references
// read as footnotes, where goldmark's footnote parser bounded no label's length.
func TestFootnoteReferencesResolveAsTheBrowserReadsThem(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("l", 1500)
	for _, test := range []struct {
		name, markdown string
		labels         []string
		definitions    int
	}{
		{"repeated references", "a[^b] b[^a] c[^b] d[^a] e[^c] f[^b]\n\n[^a]: x\n\n[^b]: y\n\n[^c]: z\n", []string{"b", "a", "b", "a", "c", "b"}, 3},
		{"references to no definition", "a[^nope] b[^a] c[^missing] d[^a] e[^]\n\n[^a]: x\n", []string{"a", "a"}, 1},
		{"a label defined twice", "a[^a] b[^a]\n\n[^a]: first\n\n[^a]: second\n", []string{"a", "a"}, 2},
		{"a label of 1,500 characters", "a[^" + long + "] b[^" + long + "x] c[^" + long + "]\n\n[^" + long + "]: x\n", nil, 0},
		{"an image's ! before a reference", "a![^a] b\n\n[^a]: x\n", []string{"a"}, 1},
		{"references after their definitions", "[^a]: x\n\n[^b]: y\n\nc[^b] d[^a] e[^b]\n", []string{"b", "a", "b"}, 2},
		{"no definition at all", "a[^a] b[^b]\n", nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", test.markdown, err)
			}
			if got := footnoteReferenceLabels(doc); !slices.Equal(got, test.labels) {
				t.Errorf("Parse(%q) reads references %q, want %q", test.markdown, got, test.labels)
			}
			definitions := 0
			Walk(doc, func(node *Node) bool {
				if node.Type == "footnote_definition" {
					definitions++
				}
				return true
			})
			if definitions != test.definitions {
				t.Errorf("Parse(%q) reads %d footnote definitions, want %d", test.markdown, definitions, test.definitions)
			}
		})
	}
}

// A footnote reference resolves to a definition whose label matches it up to case, carrying its
// label as written; a reference that matches no definition stays text, and so does a bang whose
// next byte opens no label.
func TestFootnoteReferencesResolveToAnEqualLabelFirstAndThenToOneEqualUpToCase(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		// labels is each reference the reading holds, in document order, with its label as written.
		labels   []string
		rendered string
	}{
		{
			name:     "two definitions apart only in case, each referred to by its own label, and one reference equal to neither",
			markdown: "Upper [^AB], lower [^ab], mixed [^Ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			labels:   []string{"AB", "ab", "Ab"},
			rendered: "Upper [^AB], lower [^ab], mixed [^Ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "the reference equal to neither first",
			markdown: "Mixed [^Ab], upper [^AB], lower [^ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			labels:   []string{"Ab", "AB", "ab"},
			rendered: "Mixed [^Ab], upper [^AB], lower [^ab].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "an image's bang before a reference",
			markdown: "Bang ![^AB] and ![^aB].\n\n[^ab]: lower\n\n[^AB]: upper\n",
			labels:   []string{"AB", "aB"},
			rendered: "Bang \\![^AB] and \\![^aB].\n\n[^ab]: lower\n\n[^AB]: upper\n",
		},
		{
			name:     "a reference no definition matches",
			markdown: "None [^zz], one [^ab].\n\n[^ab]: lower\n",
			labels:   []string{"ab"},
			rendered: "None \\[^zz], one [^ab].\n\n[^ab]: lower\n",
		},
		{
			name:     "a bang whose next byte opens no label, beside the definition its rest would name",
			markdown: "t !x^a] u\n\n[^a]: d\n",
			labels:   nil,
			rendered: "t !x^a] u\n\n[^a]: d\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			if got := footnoteReferenceLabels(doc); !slices.Equal(got, test.labels) {
				t.Errorf("references read as %q, want %q", got, test.labels)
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
