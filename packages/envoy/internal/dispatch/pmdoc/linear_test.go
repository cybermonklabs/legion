package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// runLinearRow counts each leaf of a counted row: Go's own work, which the coverage build counts.
// A URL slash must not turn one shape name into another level of the subtest path.
func runLinearRow(t *testing.T) {
	t.Helper()
	t.Parallel()
	row := t.Name()
	shapes, ok := countedRows[row]
	if !ok {
		t.Fatalf("no counted shapes for %q", row)
	}
	for _, leaf := range shapes() {
		name := strings.ReplaceAll(leaf.shape, "/", "∕")
		// Go changes spaces to underscores, which would merge two URL spellings.
		if strings.TrimSpace(name) != name {
			name = strings.ReplaceAll(name, " ", "␠")
		}
		t.Run(name+"/"+leaf.operation, func(t *testing.T) {
			if leaf.sizes[0] <= 0 {
				t.Fatalf("%s: no builder size is recorded", leaf.name)
			}
			runCountedLeaf(t, row, leaf)
		})
	}
	runTimedRow(t, row)
}

// linearReading records each leaf's own builder size and its measured bounds.
type linearReading struct {
	small int
	countedReading
}

func withLinearReadings(shapes []countedShape, readings map[string]linearReading) []countedShape {
	for i := range shapes {
		shape := &shapes[i]
		if reading, ok := readings[shape.name]; ok {
			shape.reading = reading.countedReading
			if shape.sizes == [2]int{} {
				shape.sizes = [2]int{reading.small, reading.small * growthStep}
			}
		}
	}
	return shapes
}

// withRecordedSizes gives each leaf of an engine cost row the two builder sizes its counted row
// was recorded at, its small size and growthStep times it, which start its series.
func withRecordedSizes(shapes []countedShape, smallSizes map[string]int) []countedShape {
	for i := range shapes {
		shape := &shapes[i]
		if small, ok := smallSizes[shape.name]; ok && shape.sizes == [2]int{} {
			shape.sizes = [2]int{small, small * growthStep}
		}
	}
	return shapes
}

// linearShape labels one operation on one fixture for both the parent and the child.
func linearShape(shape, operation, unit string) countedShape {
	return countedShape{
		countedLeaf: countedLeaf{name: shape + "/" + operation, unit: unit},
		shape:       shape, operation: operation,
	}
}

// parseGrowthShape holds a markdown operation but not the building of its input. A refusal for the
// marks the document makes is the operation's outcome where allowMarksRefusal says so; any other
// refusal for the elements or nesting it makes is the operation's own bound (refusedAtItsBound).
func parseGrowthShape(shape, operation, unit string, body func(int) string, allowMarksRefusal bool) countedShape {
	leaf := linearShape(shape, operation, unit)
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		markdown := body(size)
		return size, len(markdown), func() countedResult {
			var doc *Node
			var err error
			switch operation {
			case "Parse":
				doc, err = Parse(markdown)
			case "ParseForWrite":
				doc, err = ParseForWrite(markdown, nil)
			case "ParseRendering":
				doc, err = ParseRendering(markdown)
			case "ParseRendering+Render":
				doc, err = ParseRendering(markdown)
				if err != nil {
					t.Fatalf("ParseRendering at %d bytes: %v", len(markdown), err)
				}
				rendered, err := Render(doc)
				if err != nil {
					t.Fatalf("%s at %d bytes: %v", operation, len(markdown), err)
				}
				return countedResult{text: rendered, rendered: true}
			default:
				t.Fatalf("unknown markdown operation %q", operation)
			}
			switch {
			case err == nil:
				return countedResult{tree: doc}
			case allowMarksRefusal && refusedForItsMarks(err):
				return countedResult{text: err.Error()}
			case refusedAtItsBound(err):
				return countedResult{capped: err}
			}
			t.Fatalf("%s at %d bytes: %v", operation, len(markdown), err)
			return countedResult{}
		}
	}
	return leaf
}

// renderGrowthShape builds the render tree outside the operation it holds.
func renderGrowthShape(shape, unit string, body func(int) string, label string) countedShape {
	leaf := linearShape(shape, "Render", unit)
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		text := body(size)
		doc := &Node{Type: "doc", Children: []*Node{paragraph(text)}}
		characters := len(text)
		if label != "" {
			doc.Children = append(doc.Children, footnoteDefinition(label, paragraph("x")))
			characters++
		}
		return size, characters, func() countedResult {
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("Render at %d bytes: %v", len(text), err)
			}
			return countedResult{text: rendered, rendered: true}
		}
	}
	return leaf
}

// TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText holds the engine's reads and writes of
// delimiter- and opener-heavy text to their CPU time through the server's adapter
// (runEngineCostRow). A reader that walks back over a delimiter run for each closer is quadratic,
// as is a writer that searches the remaining text from each opener. ParseRendering reads shapes
// that the write's element limit would refuse at large sizes.
func TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText(t *testing.T) {
	runEngineCostRow(t)
}

// delimiterAndOpenerShapes keeps the different reasons for a repeated scan in separate leaves.
func delimiterAndOpenerShapes() []countedShape {
	var shapes []countedShape
	for _, repeat := range []string{"a_", "a_b*", "a~b_"} {
		shapes = append(shapes, parseGrowthShape(repeat, "ParseRendering", "repeat",
			func(n int) string { return strings.Repeat(repeat, n) }, false))
	}

	// A scan that walks a typed block and its enclosing list for each item is quadratic.
	// Each item adds 200 blank lines so both grow without hitting MaxDocumentElements.
	// Refusing the write would stop the operation before the repeated scans this shape checks.
	spacedItem := "  - p\n" + strings.Repeat("\n", 200)
	shapes = append(shapes, parseGrowthShape("a typed block of spaced items in a list item", "ParseForWrite", "item",
		func(n int) string {
			return "- a\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n" + strings.Repeat(spacedItem, n) + "  :::\n"
		}, false))

	// A typed block ending on a bare quote marker inserts its exits before events already read.
	// Moving the event stream and walking each line's marks once per block is quadratic.
	// Each block adds 200 blank lines. The write must succeed to exercise all the exits.
	bareExit := "> :::callout{#c%d kind=\"note\" title=\"T\"}\n>\nb\n" + strings.Repeat("\n", 200)
	shapes = append(shapes, parseGrowthShape("quoted typed blocks ending on a bare line", "ParseForWrite", "block",
		func(n int) string {
			var text strings.Builder
			for index := range n {
				fmt.Fprintf(&text, bareExit, index)
			}
			return text.String()
		}, false))

	// Searching a run of incompatible openers for each closer is quadratic. The pairs
	// exercise different delimiter characters, unequal tilde run lengths, and the rule of
	// three, which prevents the `*` of `a*a` from closing `**`. Either reader may refuse
	// the resulting marks for their element count or nesting depth, but not take quadratic work.
	// The table also puts delimiters inside a link and interleaves delimiter runs.
	for _, part := range []struct{ before, open, close, after string }{
		{"", "~~a ", "a~ ", ""},
		{"", "~a ", "a~~ ", ""},
		{"", "~~a ", "a* ", ""},
		{"", "*a ", "a~ ", ""},
		{"~a [", "~~a ", "a~ ", "](u)"},
		{"", "*~a", "~*", ""},
		{"", "**a ", "a*a", ""},
		{"", "a**a*a ", "a*a**a", ""},
	} {
		name := part.before + part.open + "…" + part.close + "…" + part.after
		for _, operation := range []string{"ParseRendering", "Parse"} {
			shapes = append(shapes, parseGrowthShape(name, operation, "pair",
				func(n int) string {
					return part.before + strings.Repeat(part.open, n) + strings.Repeat(part.close, n) + part.after
				}, true))
		}
	}
	for _, repeat := range []string{"[a", "a_b&", "<a", "[^a"} {
		shapes = append(shapes, renderGrowthShape(repeat, "repeat",
			func(n int) string { return strings.Repeat(repeat, n) }, ""))
	}
	return withRecordedSizes(shapes, delimiterAndOpenerSizes)
}

// The small builder size each delimiter and opener leaf was recorded at.
var delimiterAndOpenerSizes = map[string]int{
	"**a …a*a…/Parse":          292,
	"**a …a*a…/ParseRendering": 292,
	"*a …a~ …/Parse":           682,
	"*a …a~ …/ParseRendering":  341,
	"*~a…~*…/Parse":            819,
	"*~a…~*…/ParseRendering":   819,
	"<a/Render":                16,
	"[^a/Render":               2,
	"[a/Render":                4,
	"a typed block of spaced items in a list item/ParseForWrite": 4,
	"a**a*a …a*a**a…/Parse":                                      19,
	"a**a*a …a*a**a…/ParseRendering":                             19,
	"a_/ParseRendering":                                          256,
	"a_b&/Render":                                                32,
	"a_b*/ParseRendering":                                        1024,
	"a~b_/ParseRendering":                                        1024,
	"quoted typed blocks ending on a bare line/ParseForWrite":    32,
	"~a [~~a …a~ …](u)/Parse":                                    292,
	"~a [~~a …a~ …](u)/ParseRendering":                           292,
	"~a …a~~ …/Parse":                                            292,
	"~a …a~~ …/ParseRendering":                                   292,
	"~~a …a* …/Parse":                                            585,
	"~~a …a* …/ParseRendering":                                   585,
	"~~a …a~ …/Parse":                                            292,
	"~~a …a~ …/ParseRendering":                                   292,
}

// refusedForItsMarks reports whether err refuses markdown for the inline marks it makes: more
// elements than a write may make, or marks nested past maxInlineNesting.
func refusedForItsMarks(err error) bool {
	nesting := nestingError{}
	return errors.Is(err, ErrTooManyElements) || errors.As(err, &nesting) && nesting.inline
}

// TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds guards against scanning a whole delimiter
// run from each character and case-folding a footnote label from each `[^` before one `]`.
// It also guards against joining the remaining text at each line feed to check for whitespace
// and against rescanning a run of `~` from each `~`, each by its CPU time through the server's
// adapter (runEngineCostRow).
func TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds(t *testing.T) {
	runEngineCostRow(t)
}

// runsAndLabelsShapes separates the scans that the run, footnote and line-feed inputs exercise.
func runsAndLabelsShapes() []countedShape {
	var shapes []countedShape
	for _, delimiter := range []string{"*", "_", "~"} {
		shapes = append(shapes, renderGrowthShape("a run of "+delimiter, "byte",
			func(n int) string { return strings.Repeat(delimiter, n) }, ""))
	}
	for _, footnote := range []struct{ description, label string }{
		{"no footnote", ""}, {"a short label defined", "a"}, {"a long label defined", strings.Repeat("b", 1000)},
	} {
		shapes = append(shapes, renderGrowthShape("[^a before one ] with "+footnote.description, "byte",
			func(n int) string { return strings.Repeat("[^a", (n-1)/3) + "]" + strings.Repeat("x", (n-1)%3) }, footnote.label))
	}
	shapes = append(shapes, renderGrowthShape("line feeds", "repeat",
		func(n int) string { return strings.Repeat("a\n", n) }, ""))

	// A run after an escaped `~` may open or close, so its run is scanned rather than
	// refused. The repeated escapes are read as a rendering so no element limit stops them.
	shapes = append(shapes,
		parseGrowthShape("a run of ~", "Parse", "byte", func(n int) string { return "a" + strings.Repeat("~", n-1) }, false),
		parseGrowthShape(`\~ and a run of ~`, "Parse", "byte", func(n int) string { return `\~` + strings.Repeat("~", n-2) }, false),
		parseGrowthShape(`a\~~ repeated`, "ParseRendering", "repeat", func(n int) string { return strings.Repeat(`a\~~`, n) }, false),
	)
	return withRecordedSizes(shapes, runsAndLabelsSizes)
}

// The small builder size each run, footnote label and line feed leaf was recorded at.
var runsAndLabelsSizes = map[string]int{
	"[^a before one ] with a long label defined/Render":  512,
	"[^a before one ] with a short label defined/Render": 32,
	"[^a before one ] with no footnote/Render":           8,
	"\\~ and a run of ~/Parse":                           512,
	"a run of */Render":                                  256,
	"a run of _/Render":                                  256,
	"a run of ~/Parse":                                   512,
	"a run of ~/Render":                                  512,
	"a\\~~ repeated/ParseRendering":                      128,
	"line feeds/Render":                                  256,
}

// TestParseIsLinearInATableOfEscapedPipes guards against comparing every code span with every
// escaped pipe in the document, by its CPU time through the server's adapter (runEngineCostRow).
// Each table row holds an escaped pipe in a code span. ParseRendering lets the parser reach the
// escaped pipes without a write element limit.
func TestParseIsLinearInATableOfEscapedPipes(t *testing.T) {
	runEngineCostRow(t)
}

// escapedPipeTableShapes keeps one growing code-span cell per row.
func escapedPipeTableShapes() []countedShape {
	const header, row = "| a |\n| --- |\n", "`\\|`\n"
	return withRecordedSizes([]countedShape{
		parseGrowthShape(`a table of \| cells`, "ParseRendering", "row",
			func(n int) string { return header + strings.Repeat(row, n) }, false),
	}, map[string]int{"a table of \\| cells/ParseRendering": 409})
}

// TestParseIsLinearInFootnoteReferences holds one paragraph referring to each definition, many
// paragraphs with their own definitions, and references that match only up to case, by their CPU
// time through the server's adapter (runEngineCostRow). Walking every definition for each
// reference is quadratic. The number of definitions grows with the number of references.
func TestParseIsLinearInFootnoteReferences(t *testing.T) {
	runEngineCostRow(t)
}

// footnoteReferenceShapes grows references and definitions together, one of each per unit.
func footnoteReferenceShapes() []countedShape {
	var shapes []countedShape
	for _, shape := range []struct {
		name string
		each func(int) (string, string)
	}{
		{"one paragraph that refers to each definition", func(index int) (string, string) {
			return fmt.Sprintf("x[^%d]", index), fmt.Sprintf("[^%d]: Note %[1]d.\n\n", index)
		}},
		{"many paragraphs that each refer to their own definition", func(index int) (string, string) {
			return fmt.Sprintf("Text %d[^%[1]d].\n\n", index), fmt.Sprintf("[^%d]: Note %[1]d.\n\n", index)
		}},
		{"references that match their definitions up to case", func(index int) (string, string) {
			return fmt.Sprintf("x[^N%d]", index), fmt.Sprintf("[^n%d]: Note %[1]d.\n\n", index)
		}},
	} {
		shapes = append(shapes, parseGrowthShape(shape.name, "ParseRendering", "reference",
			func(n int) string {
				var markdown, definitions strings.Builder
				for index := 1; index <= n; index++ {
					reference, definition := shape.each(index)
					markdown.WriteString(reference)
					definitions.WriteString(definition)
				}
				return markdown.String() + "\n\n" + definitions.String()
			}, false))
	}
	return withRecordedSizes(shapes, footnoteReferenceSizes)
}

// The small builder size each footnote reference leaf was recorded at.
var footnoteReferenceSizes = map[string]int{
	"many paragraphs that each refer to their own definition/ParseRendering": 3616,
	"one paragraph that refers to each definition/ParseRendering":            2512,
	"references that match their definitions up to case/ParseRendering":      1168,
}

// TestBareURLShapesParseAndRenderLinearly holds a read and its render as one operation, by its
// CPU time through the server's adapter (runEngineCostRow). The tokenizer reads markdown and the
// transform reads decoded text. A line can try an address after whitespace, punctuation, an
// escape, a character reference or a letter outside ASCII, and refuse it only at the domain, its
// `@` or its previous character. Nothing scanned on a refused read may be scanned again from the
// next opening.
//
// A text `<` before each address can open a comment, a processing instruction, a declaration,
// a CDATA section or a tag, whose closer a reader searches for past the next `<` in a quoted
// attribute value. unreadableRun holds every family of text the writer must escape, before the
// plain text after the prefix.
func TestBareURLShapesParseAndRenderLinearly(t *testing.T) {
	runEngineCostRow(t)
}

// bareURLShapes keeps the rejected address spellings and the escaped opener/closer pairs apart.
func bareURLShapes() []countedShape {
	var shapes []countedShape
	for _, repeat := range []string{
		"_www.a", "-www.x_", `(https://-a.b\`, ".www.a&", ".www", "www.", `www\.`, `www\.a `, "HTTP://a ", ` "'https://-a.b`, `(""www.a_`, ` ".www.a`,
		";https://-a.b", "x;www.a_", `\*https://-a`, "&amp;https://-a.", "éhttps://-a.", `http\://-a.`, `www\.a_`, `x"www.a_`, ";;", `\*`, ";a_a@", "é+a@b-", `www\.a@`,
	} {
		shapes = append(shapes, readAndRenderShape(repeat, "", repeat, ""))
	}
	for _, html := range []struct{ opener, closer string }{
		{"&lt;!-- a@b.cc ", "-->"}, {"&lt;?x;https://a.bc/ ", "?>"}, {"&lt;!X a@b.cc ", ">"}, {"&lt;![CDATA[ a@b.cc ", "]]>"},
		{`&lt;a b="x;a@b.cc `, `">`}, {`&lt;a b='&lt;a c="x;a@b.cc `, `'>`},
	} {
		shapes = append(shapes, readAndRenderShape(html.opener+"…"+html.closer, "", html.opener, html.closer))
	}
	shapes = append(shapes, readAndRenderShape("unreadableRun before repeated lorem ipsum", unreadableRun, "lorem ipsum ", ""))
	return withRecordedSizes(shapes, bareURLSizes)
}

<<<<<<< conflict 1 of 1
+++++++ pzyxmrsk 4f778736 "Merge main a1394b1a into legion/LINUX-3461 (LINUX-3461)"
// The small builder size each bare URL leaf was recorded at.
var bareURLSizes = map[string]int{
	" \"'https://-a.b/ParseRendering+Render":                          16,
	" \".www.a/ParseRendering+Render":                                 32,
	"&amp;https://-a./ParseRendering+Render":                          16,
	"&lt;!-- a@b.cc …-->/ParseRendering+Render":                       32,
	"&lt;!X a@b.cc …>/ParseRendering+Render":                          16,
	"&lt;![CDATA[ a@b.cc …]]>/ParseRendering+Render":                  24,
	"&lt;?x;https://a.bc/ …?>/ParseRendering+Render":                  6,
	"&lt;a b=\"x;a@b.cc …\">/ParseRendering+Render":                   908,
	"&lt;a b='&lt;a c=\"x;a@b.cc …'>/ParseRendering+Render":           604,
	"(\"\"www.a_/ParseRendering+Render":                               28,
	"(https://-a.b\\/ParseRendering+Render":                           32,
	"-www.x_/ParseRendering+Render":                                   36,
	".www.a&/ParseRendering+Render":                                   64,
	".www/ParseRendering+Render":                                      64,
	";;/ParseRendering+Render":                                        128,
	";a_a@/ParseRendering+Render":                                     50,
	";https://-a.b/ParseRendering+Render":                             32,
	"HTTP://a /ParseRendering+Render":                                 56,
	"\\*/ParseRendering+Render":                                       128,
	"\\*https://-a/ParseRendering+Render":                             20,
	"_www.a/ParseRendering+Render":                                    42,
	"http\\://-a./ParseRendering+Render":                              40,
	"unreadableRun before repeated lorem ipsum/ParseRendering+Render": 160,
	"www./ParseRendering+Render":                                      64,
	"www\\./ParseRendering+Render":                                    50,
	"www\\.a /ParseRendering+Render":                                  73,
	"www\\.a@/ParseRendering+Render":                                  36,
	"www\\.a_/ParseRendering+Render":                                  36,
	"x\"www.a_/ParseRendering+Render":                                 32,
	"x;www.a_/ParseRendering+Render":                                  256,
	"é+a@b-/ParseRendering+Render":                                    36,
	"éhttps://-a./ParseRendering+Render":                              32,
%%%%%%% diff from: vzrnrzml e8f2b35d "test(listener): the listener's test rigs hold their routes' bounds, so a slow runner fails no behavior row (INFRA-6469) (#9497)"
\\\\\\\        to: kqlqzsmy b1b98da9 "fix(dispatch): the merged head's text runs read no mark reach outside its order, and the fixtures follow main's corpus"
 // Bare URL readings (Go 1.27.3).
 var bareURLReadings = map[string]linearReading{
 	" \"'https://-a.b/ParseRendering+Render":                          {16, countedReading{past: 5194, most: 5568.375, scanMost: 30.25, pastMost: 5827.18431503296, bytesPastMost: 5371.70810546875, targetC: 4.067780208587647, bytesTargetC: 4.016563415527344}},
 	" \".www.a/ParseRendering+Render":                                 {32, countedReading{past: 3789, most: 3969.84375, scanMost: 16.125, pastMost: 4328.7124703125, bytesPastMost: 5111.24925, targetC: 1.5806808268229167, bytesTargetC: 1.997609592013889}},
 	"&amp;https://-a./ParseRendering+Render":                          {16, countedReading{past: 2896, most: 3475.625, scanMost: 28.3125, pastMost: 3211.7588265625, bytesPastMost: 726.1645857142857, targetC: 2.436410698784722, bytesTargetC: 1.0151935763888889}},
 	"&lt;!-- a@b.cc …-->/ParseRendering+Render":                       {32, countedReading{past: 6353, most: 6633.5, searchedMost: 65.8125, scanMost: 45.34375, pastMost: 8297, bytesPastMost: 6089.464285714285, targetC: 7.5, bytesTargetC: 7.5}},
 	"&lt;!X a@b.cc …>/ParseRendering+Render":                          {16, countedReading{past: 5754, most: 6270.8125, searchedMost: 33.8046875, scanMost: 43.4375, pastMost: 6661.2, bytesPastMost: 5075.828571428571, targetC: 7, bytesTargetC: 7}},
 	"&lt;![CDATA[ a@b.cc …]]>/ParseRendering+Render":                  {24, countedReading{past: 14200.886904761905, most: 13471.75, searchedMost: 165.57291666666666, scanMost: 73.08333333333333, pastMost: 16144.886904761903, bytesPastMost: 22728.333333333336, targetC: 10, bytesTargetC: 10}},
 	"&lt;?x;https://a.bc/ …?>/ParseRendering+Render":                  {6, countedReading{past: 4982, most: 6430, searchedMost: 41.416666666666664, scanMost: 41.5, pastMost: 5492.3, bytesPastMost: 4661.409523809523, targetC: 10.5, bytesTargetC: 10.5}},
 	"&lt;a b=\"x;a@b.cc …\">/ParseRendering+Render":                   {908, countedReading{past: 20823, most: 20832.35682819383, searchedMost: 14, scanMost: 178.03303964757708, pastMost: 83292, bytesPastMost: 32150.907488986784, targetC: 9, bytesTargetC: 9}},
 	"&lt;a b='&lt;a c=\"x;a@b.cc …'>/ParseRendering+Render":           {604, countedReading{past: 31926, most: 31932.688741721853, searchedMost: 26, scanMost: 217.0496688741722, pastMost: 97973.40000000001, bytesPastMost: 33592.310312204354, targetC: 13.5, bytesTargetC: 13.5}},
 	"(\"\"www.a_/ParseRendering+Render":                               {28, countedReading{past: 2771.015306122449, most: 3045.6785714285716, scanMost: 19.178571428571427, pastMost: 3066.717274860242, bytesPastMost: 1104.8784725386638, targetC: 1.3038005676269528, bytesTargetC: 0.5524219665527342}},
 	"(https://-a.b\\/ParseRendering+Render":                           {32, countedReading{past: 2658, most: 2947.28125, scanMost: 27.15625, pastMost: 3164.181048925781, bytesPastMost: 662.8236776785715, targetC: 1.9528589850531688, bytesTargetC: 0.6093537597656251}},
 	"-www.x_/ParseRendering+Render":                                   {36, countedReading{past: 3556.0158730158732, most: 3878.5555555555557, scanMost: 31.27777777777778, pastMost: 3935.499469086735, bytesPastMost: 1179.8425186709449, targetC: 1.3013840743170848, bytesTargetC: 0.4616205342610678}},
-	".www.a&/ParseRendering+Render":                                   {64, countedReading{past: 1318, most: 1409.125, scanMost: 7.046875, pastMost: 1568.4951059570312, bytesPastMost: 364.51008861607147, targetC: 0.4832081519232857, bytesTargetC: 0.14069339667426217}},
+	".www.a&/ParseRendering+Render":                                   {64, countedReading{past: 1318, most: 1409.125, scanMost: 7.046875, pastMost: 1561.4951059570312, bytesPastMost: 338.68866004464286, targetC: 0.4832081519232857, bytesTargetC: 0.14069339667426217}},
 	".www/ParseRendering+Render":                                      {64, countedReading{past: 811, most: 931.390625, scanMost: 8.078125, pastMost: 899.209, bytesPastMost: 85.62677142857143, targetC: 0.17015625, bytesTargetC: 0.029455729166666667}},
 	";;/ParseRendering+Render":                                        {128, countedReading{past: 334, most: 368.8515625, scanMost: 2.0234375, pastMost: 370.25166953125, bytesPastMost: 17.4221, targetC: 0.03496495903862847, bytesTargetC: 0.004255750868055555}},
 	";a_a@/ParseRendering+Render":                                     {50, countedReading{past: 2018, most: 2171.68, scanMost: 10.1, pastMost: 2231.3809838294983, bytesPastMost: 1056.2506365094866, targetC: 0.5268666267395019, bytesTargetC: 0.29275970458984374}},
 	";https://-a.b/ParseRendering+Render":                             {32, countedReading{past: 2572, most: 2859.59375, scanMost: 26.15625, pastMost: 3026.4302394531255, bytesPastMost: 552.3180497767858, targetC: 1.7532030843098965, bytesTargetC: 0.4778809204101564}},
 	"HTTP://a /ParseRendering+Render":                                 {56, countedReading{past: 2204, most: 2332.4464285714284, scanMost: 18.089285714285715, pastMost: 2674.0919169006347, bytesPastMost: 4036.397856377551, targetC: 1.036357841491699, bytesTargetC: 1.7377558593749998}},
 	"\\*/ParseRendering+Render":                                       {128, countedReading{past: 216, most: 284.0078125, scanMost: 4.0625, pastMost: 239.67852539062503, bytesPastMost: 20.585121428571433, targetC: 0.022838083902994792, bytesTargetC: 0.005188313802083334}},
 	"\\*https://-a/ParseRendering+Render":                             {20, countedReading{past: 2706, most: 3091.8, scanMost: 24.25, pastMost: 2981.731564086914, bytesPastMost: 365.00260267857146, targetC: 1.7020466918945312, bytesTargetC: 0.341486328125}},
 	"_www.a/ParseRendering+Render":                                    {42, countedReading{past: 5082, most: 5622.238095238095, scanMost: 40.26190476190476, pastMost: 5608.981412460328, bytesPastMost: 3255.171540579826, targetC: 1.5960652923583984, bytesTargetC: 0.903929931640625}},
 	"http\\://-a./ParseRendering+Render":                              {40, countedReading{past: 2074, most: 2295.375, scanMost: 21.125, pastMost: 2462.226240112305, bytesPastMost: 508.00103250558044, targetC: 1.1982291361490889, bytesTargetC: 0.36786072794596364}},
 	"unreadableRun before repeated lorem ipsum/ParseRendering+Render": {160, countedReading{past: 165728, most: 197302.975, scanMost: 886.58125, pastMost: 184368.56322265626, bytesPastMost: 13575.803339285714, targetC: 14.383150634765625, bytesTargetC: 7.2700673828125}},
 	"www./ParseRendering+Render":                                      {64, countedReading{past: 420, most: 562.015625, scanMost: 8.078125, pastMost: 466.09274765624997, bytesPastMost: 193.59205357142858, targetC: 0.08891347927517361, bytesTargetC: 0.046702745225694446}},
 	"www\\./ParseRendering+Render":                                    {50, countedReading{past: 1008, most: 1215.24, scanMost: 14.14, pastMost: 1115.3319282531738, bytesPastMost: 213.4150451660156, targetC: 0.2650171067979601, bytesTargetC: 0.07504179212782118}},
 	"www\\.a /ParseRendering+Render":                                  {73, countedReading{past: 2885, most: 2984.876712328767, scanMost: 13.068493150684931, pastMost: 3508.017211088181, bytesPastMost: 5178.648440299208, targetC: 1.0536397955152725, bytesTargetC: 1.5634479539659292}},
-	"www\\.a@/ParseRendering+Render":                                  {36, countedReading{past: 639, most: 790.3611111111111, scanMost: 7.083333333333333, pastMost: 707.6776111221315, bytesPastMost: 227.9793958612351, targetC: 0.23551992840237093, bytesTargetC: 0.10941492377387155}},
+	"www\\.a@/ParseRendering+Render":                                  {36, countedReading{past: 639, most: 790.3611111111111, scanMost: 7.083333333333333, pastMost: 701.6776111221315, bytesPastMost: 208.67780855964787, targetC: 0.23551992840237093, bytesTargetC: 0.10941492377387155}},
 	"www\\.a_/ParseRendering+Render":                                  {36, countedReading{past: 3313, most: 3580.0833333333335, scanMost: 20.25, pastMost: 3666.1632139953613, bytesPastMost: 1803.605547059462, targetC: 1.2111221330430775, bytesTargetC: 0.6637731153700088}},
 	"x\"www.a_/ParseRendering+Render":                                 {32, countedReading{past: 2529, most: 2768.71875, scanMost: 16.1875, pastMost: 2803.15266328125, bytesPastMost: 1171.5008285714287, targetC: 1.057687744140625, bytesTargetC: 0.4836345486111111}},
 	"x;www.a_/ParseRendering+Render":                                  {256, countedReading{past: 2529, most: 2558.96484375, scanMost: 16.0234375, pastMost: 4722.22130625, bytesPastMost: 2023.8661714285713, targetC: 1.057687744140625, bytesTargetC: 0.4836358506944444}},
 	"é+a@b-/ParseRendering+Render":                                    {36, countedReading{past: 1515, most: 1735.388888888889, scanMost: 14.13888888888889, pastMost: 1677.13495814209, bytesPastMost: 137.35021178075397, targetC: 0.5560183749728734, bytesTargetC: 0.09020817057291669}},
 	"éhttps://-a./ParseRendering+Render":                              {32, countedReading{past: 2548, most: 2795.46875, scanMost: 26.15625, pastMost: 2997.6789340087894, bytesPastMost: 286.8156254464286, targetC: 1.7348724305894645, bytesTargetC: 0.3113897433810765}},
>>>>>>> conflict 1 of 1 ends
}

// TestUnclosedRawHTMLShapesParseAndRenderLinearly holds a read and its render as one operation,
// by its CPU time through the server's adapter (runEngineCostRow). A declaration opens at `<!`
// and an ASCII letter and closes at `>`, possibly on a later line. Comments close at `-->`,
// processing instructions at `?>`, and CDATA sections at `]]>`. Walking to the end of the block
// from each opener without a closer is quadratic.
//
// Each `[` in the CDATA shape can open a link. ParseRendering avoids a write refusal that
// would stop the parser before it reaches all the openers.
func TestUnclosedRawHTMLShapesParseAndRenderLinearly(t *testing.T) {
	runEngineCostRow(t)
}

// unclosedRawHTMLShapes uses a leading word so each opener belongs to a paragraph.
func unclosedRawHTMLShapes() []countedShape {
	var shapes []countedShape
	for _, repeat := range []string{"<!a", "<!A", "<!--", "<?", "<![CDATA["} {
		shapes = append(shapes, readAndRenderShape("p "+repeat, "p ", repeat, ""))
	}
	shapes = append(shapes, readAndRenderShape("x <!a and a line feed", "", "x <!a\n", ""))
	return withRecordedSizes(shapes, unclosedRawHTMLSizes)
}

// The small builder size each unclosed raw HTML leaf was recorded at.
var unclosedRawHTMLSizes = map[string]int{
	"p <!--/ParseRendering+Render":                8,
	"p <!A/ParseRendering+Render":                 10,
	"p <![CDATA[/ParseRendering+Render":           6,
	"p <!a/ParseRendering+Render":                 10,
	"p <?/ParseRendering+Render":                  8,
	"x <!a and a line feed/ParseRendering+Render": 64,
}

func readAndRenderShape(name, head, repeat, tail string) countedShape {
	return parseGrowthShape(name, "ParseRendering+Render", "repeat",
		func(n int) string { return head + strings.Repeat(repeat, n) + tail + "._\n" }, false)
}

// A cut fragment of many `<!--` that no `-->` closes is balanced (balanceCutMarkdown), and its tags
// read (headlineTags), in time linear in its length. A comment runs to the first `-->` past its
// `<!--`, and the reader searches for that `-->` once over any byte: where a search finds none, a
// search from a later `<!--` reads nothing (headlineTagReader). Each `<!--` below opens no tag, and
// each `*` pairs with the next, so the text holds no tag and the balancer keeps every byte of it.
// The search is one call into the standard library, which no counter sees, so each reader is a
// timed row (unclosedCommentCutRows), held by its CPU time in a process of its own (runTimedRow).
func TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments(t *testing.T) {
	t.Parallel()
	runTimedRow(t, t.Name())
}

// commentCloserScan is the call the rows of unclosedCommentCutRows would repeat from each `<!--`
// were a failed search for a comment's end not remembered (headlineTagReader).
const commentCloserScan = "headlineTagReader's strings.Index for the `-->` that ends a comment, over the rest of the text"

// unclosedCommentCutRows are TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments's
// timed rows, one for each reader, each up to timedCommentTarget bytes.
func unclosedCommentCutRows() []timedRow {
	const shape = "<!--*"
	var rows []timedRow
	for _, reader := range []struct {
		name string
		read func(text string) (bool, error)
	}{
		{"balanceCutMarkdown", func(text string) (bool, error) {
			balanced, _, err := balanceCutMarkdown(text)
			return balanced == text, err
		}},
		{"headlineTags", func(text string) (bool, error) { return len(headlineTags(text)) == 0, nil }},
	} {
		rows = append(rows, timedRow{
			shape: shape, operation: reader.name, name: fmt.Sprintf("%s of %q", reader.name, shape),
			full: timedCommentTarget, walk: commentCloserScan,
			input: func(size int) func() (string, error) {
				// An even count of them, so that every `*` has another to pair with.
				text := strings.Repeat(shape, size/len(shape)/2*2)
				return func() (string, error) {
					kept, err := reader.read(text)
					if err != nil {
						return "", err
					}
					if !kept {
						return "", fmt.Errorf("%s of %d bytes of %q read a tag or took a byte out", reader.name, size, shape)
					}
					return "no tag, every byte kept", nil
				}
			},
		})
	}
	return rows
}

// Each emoji follows bold punctuation inside one run of touching marked texts. Walking that run
// from every emoji is quadratic, even though it holds no space-only text. These CPU-time rows
// measure the real Render call, including its spelling search and read-back, on marked trees
// built before the measured operation.
func TestRenderIsLinearOnTouchingMarkedEmoji(t *testing.T) {
	t.Parallel()
	runTimedRow(t, t.Name())
}

// touchingMarkedEmojiRows grows each paragraph to 16,000 pairs. Size counts the bytes of the
// pair's text, not its Markdown syntax, and each input builds the tree outside the timed call.
func touchingMarkedEmojiRows() []timedRow {
	var rows []timedRow
	for _, shape := range []struct {
		name, word, emoji string
		commonItalic      bool
	}{
		{"bold punctuation and italic emoji", "!", "😀", false},
		{"italic Ctrl words before emoji", "Ctrl!", "😀 ", true},
	} {
		unit := len(shape.word) + len(shape.emoji)
		rows = append(rows, timedRow{
			shape: shape.name, operation: "Render", name: "rendering " + shape.name,
			full: 16_000 * unit, walk: "the space-only-text check over the run of touching marks from each emoji",
			input: func(size int) func() (string, error) {
				wordMarks := []Mark{strongMark("*")}
				if shape.commonItalic {
					wordMarks = append(wordMarks, emphasisMark("*"))
				}
				emojiMarks := []Mark{emphasisMark("*")}
				pairs := size / unit
				nodes := make([]*Node, 0, pairs*2)
				for range pairs {
					nodes = append(nodes, textNode(shape.word, wordMarks), textNode(shape.emoji, emojiMarks))
				}
				tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}
				return func() (string, error) { return rendered(Render(tree)) }
			},
		})
	}
	return rows
}

// The writings differ only around the emoji: a struck space before bold `!` and an italic emoji,
// or struck x there. Render writes each run, alone, beside unmarked words or a hard break, again in
// later writings, after an unclosed comment opener, and two paragraphs together as it writes each
// alone; the engine reads every writing back as its tree.
func TestInlineWritingsKeepTouchingRunAnswersLocal(t *testing.T) {
	t.Parallel()
	run := func(spaced bool) []*Node {
		text := "x"
		if spaced {
			text = " "
		}
		return []*Node{
			textNode(text, []Mark{{Type: "strike_through"}}),
			textNode("!", []Mark{strongMark("*")}),
			textNode("😀", []Mark{emphasisMark("*")}),
		}
	}
	gap := func() *Node { return textNode(" gap ", nil) }
	joined := func(spacedFirst bool, separator *Node) []*Node {
		return append(append(run(spacedFirst), separator), run(!spacedFirst)...)
	}
	commented := append([]*Node{textNode("x <", nil), textNode("!-- ", nil)}, joined(true, gap())...)
	commented = append(commented, textNode(" -->", nil))
	for _, row := range []struct {
		name   string
		writes [][]*Node
	}{
		{"unmarked gap, true then false", [][]*Node{joined(true, gap())}},
		{"unmarked gap, false then true", [][]*Node{joined(false, gap())}},
		{"hard break", [][]*Node{joined(true, &Node{Type: "hardbreak"})}},
		{"successive writings", [][]*Node{run(true), run(false), run(true)}},
		{"after an unclosed comment opener", [][]*Node{commented}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, nodes := range row.writes {
				readsBackThroughRender(t, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}})
			}
		})
	}
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprintf("paragraphs, spaced first %t", first), func(t *testing.T) {
			t.Parallel()
			paragraphs := []*Node{{Type: "paragraph", Children: run(first)}, {Type: "paragraph", Children: run(!first)}}
			var separate []string
			for _, paragraph := range paragraphs {
				written, err := Render(&Node{Type: "doc", Children: []*Node{paragraph}})
				if err != nil {
					t.Fatal(err)
				}
				separate = append(separate, strings.TrimSuffix(written, "\n"))
			}
			got, err := Render(&Node{Type: "doc", Children: paragraphs})
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Join(separate, "\n\n") + "\n"; got != want {
				t.Errorf("Render together = %q, want separate paragraphs %q", got, want)
			}
		})
	}
}

// readsBackThroughRender asserts that Render writes doc as Markdown the engine reads back as doc,
// as far as Markdown holds it (asMarkdownHoldsIt).
func readsBackThroughRender(t *testing.T, doc *Node) {
	t.Helper()
	written, err := Render(doc)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	back, err := Parse(written)
	if err != nil {
		t.Fatalf("Parse(%q): %v", written, err)
	}
	treeWriting{writer: "Render", markdown: written}.check(t, "the engine", back, asMarkdownHoldsIt(doc))
}

// A search hit's snippet is answered in work linear in its source, up to the most characters a
// source holds (searchSnippetWindow), on the shapes of searchSnippetCostRows: a source of many
// lines whose cut draws code, and a cut of many code spans the balancer takes leftovers from
// between. SearchSnippet reads a hit three times at most, each read one display parse of a text no
// longer than the source (TestASearchSnippetReadsAHitThreeTimesAtMost), and the rest of its work
// is walks of the source, so its work grows with the source alone. Each shape is held by its CPU
// time through the server's adapter (runEngineCostRow), up to the shape's own size.
func TestSearchSnippetIsLinearInItsSource(t *testing.T) {
	runEngineCostRow(t)
}

// searchSnippetWindow is the most characters of a body a search hit's source holds: api/search.go
// hands ts_headline the 4000 characters around the query's first term, and SearchSnippet is given
// the text ts_headline read.
const searchSnippetWindow = 4_000

// searchSnippetShapes are TestSearchSnippetIsLinearInItsSource's leaves, one for each shape of
// searchSnippetCostRows, each from a growthStep-th of its shape's size
// (searchSnippetCostRow.full), a count of the source's characters, to that size, the most the
// shape's source holds. A snippet that marks no zqai fails its leaf.
func searchSnippetShapes() []countedShape {
	var shapes []countedShape
	for _, row := range searchSnippetCostRows() {
		leaf := linearShape(row.name, "SearchSnippet", "character")
		leaf.sizes = [2]int{row.full / growthStep, row.full}
		leaf.seriesEnd = row.full
		leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
			headline, source := row.build(size)
			return size, len(source), func() countedResult {
				snippet := mustSearchSnippet(t, headline, source, snippetStart, snippetStop, DisplayLatest)
				if !strings.Contains(snippet, snippetStart+"zqai"+snippetStop) {
					t.Fatalf("the snippet %q of a source of %d characters marks no zqai", snippet, size)
				}
				return countedResult{text: snippet}
			}
		}
		shapes = append(shapes, leaf)
	}
	return shapes
}

// searchSnippetCostRow is a shape of a search hit: its name, the display reads SearchSnippet makes
// of it, the size its leaf of TestSearchSnippetIsLinearInItsSource ends at, and the hit with a
// source of size characters, its headline the window ts_headline answers for zqai there with
// headlineOptions.
type searchSnippetCostRow struct {
	name  string
	reads int
	full  int
	build func(size int) (headline, source string)
}

// searchSnippetCostRows are hits whose cut draws code. In the first a comment runs over blank-line
// paragraphs to the line of the match, so the source is one block of HTML that draws no code, the
// cut draws the code span `y`, and the run of blocks that holds the cut is the whole source. In the
// next three a block of HTML ends in a line that text.CodeRanges reads as a fence's opening line,
// so it reads the cut as prose, where the display read opens a fenced code block under the block of
// HTML and holds the cut's code span in it: 1,491 characters of a source of 3,941 stand above the
// match, in lines of `c`, `€` or `😀`, and the rest below it, in lines of `m`, `€` or `😀`. In the
// last the cut is one token of code spans with a `_` after each, which opens nothing the cut
// closes, so the balancer takes every `_` out and the answer draws every code span: each byte it
// draws as code is checked against the ranges the balancer took out, which grow with the spans,
// so a check that read every range taken out for each span it read would read pairs of them
// (drawsCodeOutside). Each is read twice, the answer and the source. Each is held up to the
// window, but the last up to four windows: such pairs are a few steps each, so a check that read
// them would stay under its leaf's growth bound at one window and pass it at four.
func searchSnippetCostRows() []searchSnippetCostRow {
	const words = " end one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
		"fifteen sixteen seventeen eighteen nineteen twenty"
	rows := []searchSnippetCostRow{{
		// Within this row's sizes the verdict cannot see a cost in pairs of the source's
		// characters: up to one window each call's fixed cost outweighs such a cost, so the
		// row's quadratic control passes there and is caught only past the window. The row's cost
		// stays bounded because ts_headline hands SearchSnippet at most searchSnippetWindow
		// characters, whatever the body holds.
		name:  "a comment over blank-line paragraphs",
		reads: 2,
		full:  searchSnippetWindow,
		build: func(size int) (string, string) {
			head, tail := "<!-- note\n", "--> zqai `y`"+words
			return snippetStart + "zqai" + snippetStop + " `y`" + words,
				head + strings.Repeat("w\n\n", (size-len(head)-len(tail))/3) + tail
		},
	}}
	var match strings.Builder
	match.WriteString("`y-z` zqai")
	for index := range 21 {
		fmt.Fprintf(&match, " w%d", index)
	}
	for _, lines := range [][2]string{{"c", "m"}, {"€", "€"}, {"😀", "😀"}} {
		rows = append(rows, searchSnippetCostRow{
			name:  fmt.Sprintf("a fenced code block under a block of HTML, in lines of %q", lines[0]),
			reads: 2,
			full:  searchSnippetWindow,
			build: func(size int) (string, string) {
				head, line, tail := "<!-- a note\n\n```--> closes it\n\n```\n\n", match.String()+"\n\n", "\n```"
				// Each line above is three characters and each below two, split as the 1,455 and
				// 2,360 characters of the source of 3,941.
				room := size - len(head) - len(line) - len(tail)
				above := room * 1_455 / 3_815 / 3
				below := (room - 3*above) / 2
				source := head + strings.Repeat(lines[0]+"\n\n", above) + line + strings.Repeat(lines[1]+"\n", below) + tail
				return strings.Replace(match.String(), "zqai", snippetStart+"zqai"+snippetStop, 1), source
			},
		})
	}
	var before strings.Builder
	before.WriteString("Before")
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&before, " w%d", index)
	}
	rows = append(rows, searchSnippetCostRow{
		name:  "a token of code spans with a leftover after each",
		reads: 2,
		full:  4 * searchSnippetWindow,
		build: func(size int) (string, string) {
			head, tail := before.String()+" ", "zqai After."
			return snippetStart + "zqai" + snippetStop, head + strings.Repeat("`a`_b", (size-len(head)-len(tail))/5) + tail
		},
	})
	return rows
}

// TestUpdateIsLinearInTheBlockCount counts the work of seeding or replacing contiguous blocks.
// Inserting contiguous children one at a time is quadratic if ygo walks to each index.
// A rebuild writes the stored rendering whole, whatever its block count.
//
// Replacing every other block requires a separate delete and insert at each index. ygo finds each
// index from the fragment's nearest search marker (crdt/yxml.go findXMLChildMarker, in the pinned
// fork), which the run before left beside it, so those calls grow linearly, as the growth leaf
// "replacing every other heading with a paragraph" holds. A traversal of the live fragment for
// each replaced block makes the write quadratic. The test counts the items Update reaches and
// compares Update's statement count with ygo's count for the same edits.
func TestUpdateIsLinearInTheBlockCount(t *testing.T) {
	runLinearRow(t)
}

// updateShapes builds a fresh document outside each measured Update.
func updateShapes() []countedShape {
	var shapes []countedShape
	for _, test := range []struct{ name, from, to, unit string }{
		{"seeding paragraphs", "", "a\n\n", "block"},
		{"seeding a quote of rules", "", "> ***\n", "block"},
		{"replacing headings with paragraphs", "#\n", "a\n\n", "block"},
		{"replacing every other heading with a paragraph", "#\n\na\n\n", "a\n\na\n\n", "block pair"},
		{"replacing a quote of headings with a quote of rules", "> #\n", "> ***\n", "block"},
	} {
		leaf := linearShape(test.name, "Update", test.unit)
		leaf.prepare = func(t *testing.T, blocks int) (int, int, func() countedResult) {
			doc := crdt.New(crdt.WithClientID(1))
			fragment := doc.GetXmlFragment("prosemirror")
			if test.from != "" {
				writeUpdate(t, doc, fragment, repeatedBlocks(t, test.from, blocks))
			}
			want := repeatedBlocks(t, test.to, blocks)
			return blocks, len(test.to) * blocks, func() countedResult {
				return countedUpdate(t, doc, fragment, want, blocks)
			}
		}
		shapes = append(shapes, leaf)
	}
	return withLinearReadings(append(shapes, alternatingShape()), updateReadings)
}

// Update readings (Go 1.27.3).
var updateReadings = map[string]linearReading{
	"replacing a quote of headings with a quote of rules/Update": {128, countedReading{past: 774.875, most: 773.443359375, pastMost: 1016.4742062500001, bytesPastMost: 3441.3816089285715, targetC: 0.23302392578125, bytesTargetC: 0.7756380615234375}},
	"replacing every other block/Update":                         {512, countedReading{past: 935.3646763392857, most: 934.33740234375, pastMost: 3219.6424363392857, bytesPastMost: 10297.287132857144, targetC: 0.5508, bytesTargetC: 2.0466}},
	"replacing every other heading with a paragraph/Update":      {128, countedReading{past: 1865.7566964285713, most: 1863.7724609375, pastMost: 2465.0463972098214, bytesPastMost: 7071.8543, targetC: 0.5780186157226562, bytesTargetC: 1.6943134765625}},
	"replacing headings with paragraphs/Update":                  {128, countedReading{past: 1178.205357142857, most: 1176.337890625, pastMost: 1361.8663154436383, bytesPastMost: 4652.445022767857, targetC: 0.17714212799072265, bytesTargetC: 0.6324486389160157}},
	"seeding a quote of rules/Update":                            {128, countedReading{past: 337, most: 341.53125, pastMost: 440.5528521484375, bytesPastMost: 2235.7545124999997, targetC: 0.09987736511230469, bytesTargetC: 0.5150059814453125}},
	"seeding paragraphs/Update":                                  {128, countedReading{past: 769, most: 770.78125, pastMost: 887.4410120605468, bytesPastMost: 3911.47883125, targetC: 0.11423708724975586, bytesTargetC: 0.49578594970703127}},
}

// alternatingAllowance is how many items a block Update may reach replacing every other block
// (UpdateWork). It reaches 3 a block at 512 and 4,096 blocks: it lists each child, lists the text of
// each kept paragraph, and deletes each heading and inserts a paragraph and its text in its place
// (work_test.go's row U6). ygo's search for each index is no item of Update's; its statements are
// in the ratio below. A count moves with no load, so 4 leaves one item a block for a change of
// Update's own work, while a counted listing of the live fragment for each replaced block reaches
// half the blocks squared.
const alternatingAllowance = 4

// alternatingStatementRatio is how many times the statements of ygo's own Delete and Insert at each
// replaced index, each inserting the very paragraph Update writes there, Update's may be. Both grow
// linearly, so the ratio is Update's own work for each block: comparing each kept block and aligning
// the runs. It reads 1.412026 at 512 blocks and 1.407012 at 4,096 (474,699 and 3,827,046 statements
// against ygo's 336,183 and 2,719,981). A count moves with no load, so 1.6 leaves room only for a
// small change of that work, and a walk of the live fragment before each run's Delete (a Children
// call), which grows with the blocks, is far past it: 6.0034 at 512 blocks and 37.6550 at 4,096
// (2,018,251 and 102,420,838 statements).
const alternatingStatementRatio = 1.6

// alternatingFloor and alternatingCeiling bound statements per allowed item. The readings
// are 231.786621 at 512 blocks and 233.584351 at 4,096 blocks.
// The bounds are a quarter of the lower reading and four times the higher reading.
const (
	alternatingFloor   = 231.786621 / countedMargin
	alternatingCeiling = 233.584351 * countedMargin
)

// alternatingShape replaces each heading between two kept paragraphs as a run of its own. Its
// ygo comparison deletes each heading and inserts in its place the very paragraph Update writes
// there (createTypeFromElementNode of want's own node), so the two write the same content and
// differ only in Update's own work.
func alternatingShape() countedShape {
	leaf := linearShape("replacing every other block", "Update", "block")
	seed := func(t *testing.T, blocks int) (*crdt.Doc, *crdt.YXmlFragment, *Node) {
		doc, fragment := writeTree(t, repeatedBlocks(t, "#\n\na\n\n", blocks/2), crdt.WithClientID(1))
		return doc, fragment, repeatedBlocks(t, "a\n\n", blocks)
	}
	leaf.prepare = func(t *testing.T, blocks int) (int, int, func() countedResult) {
		doc, fragment, want := seed(t, blocks)
		return 2 * (blocks / 2), len("a\n\n") * blocks, func() countedResult {
			return countedUpdate(t, doc, fragment, want, blocks)
		}
	}
	leaf.prepareWalks = func(t *testing.T, blocks int) (int, int, func() countedResult) {
		doc, fragment, want := seed(t, blocks)
		return 2 * (blocks / 2), len("a\n\n") * blocks, func() countedResult {
			err := doc.TransactE(func(txn *crdt.Transaction) error {
				for index := 0; index < blocks; index += 2 {
					fragment.Delete(txn, index, 1)
					paragraph, err := createTypeFromElementNode(txn, want.Children[index])
					if err != nil {
						return err
					}
					fragment.Insert(txn, index, paragraph)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ygo's Delete and Insert of %d blocks: %v", blocks, err)
			}
			return countedResult{blocks: blocks / 2}
		}
	}
	return leaf
}

// countedUpdate reads back only in the invoking build so the count covers the write alone.
func countedUpdate(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, want *Node, blocks int) countedResult {
	t.Helper()
	writeUpdate(t, doc, fragment, want)
	if os.Getenv(countedModeEnv) == "" {
		requireUpdateReadBack(t, fragment, want)
	}
	return countedResult{blocks: blocks}
}

func requireUpdateReadBack(t *testing.T, fragment *crdt.YXmlFragment, want *Node) {
	t.Helper()
	if got, err := Read(fragment); err != nil || !got.Equal(want) {
		t.Fatalf("%d blocks read back otherwise (%v)", len(want.Children), err)
	}
}

// repeatedBlocks is the tree of unit written blocks times, read as a stored rendering is, which no
// element limit stops.
func repeatedBlocks(t *testing.T, unit string, blocks int) *Node {
	t.Helper()
	tree, err := ParseRendering(strings.Repeat(unit, blocks))
	if err != nil {
		t.Fatalf("parse %d of %q: %v", blocks, unit, err)
	}
	return tree
}

func writeUpdate(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
	t.Helper()
	if err := updateDocument(doc, fragment, tree); err != nil {
		t.Fatalf("update: %v", err)
	}
}

// updateDocument is writeUpdate for a call that answers its error rather than failing a test
// (BenchmarkUpdateReplacingEveryOtherBlock's scatteredSeed).
func updateDocument(doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) })
}

// Merged words whose first and last stored markers differ, beside an italic space held with `_`,
// the space first or the words first, and before bold x or an unmarked emoji. Render writes each
// row so that the engine reads it back as its tree.
func TestInlineWhitespaceSpansKeepRunEndsDirectional(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, own                 string
		spaceFirst, unmarkedEmoji bool
	}{
		{"forward ignores run end", "*", true, false},
		{"backward accepts run end", "*", false, false},
		{"backward accepts own mark too", "_", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			word := textNode("!!", []Mark{emphasisMark(row.own)})
			space := textNode(" ", []Mark{emphasisMark("_")})
			nodes := []*Node{word, space, textNode("x", []Mark{strongMark("*")})}
			if row.spaceFirst {
				nodes = []*Node{space, word}
			}
			if row.unmarkedEmoji {
				nodes[2] = textNode("😀", nil)
			}
			readsBackThroughRender(t, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}})
		})
	}
}

// Spaces and tabs under italic, bold and strikethrough marks, beside words and merged words held
// with `_`, the tree whose spans of spaces or tabs alone a writer asks about in any order. Render
// writes it so that the engine reads it back as the tree.
func TestInlineSpaceAnswersKeepDirectionAndQueryOrder(t *testing.T) {
	t.Parallel()
	italic, bold, struck, underscored := emphasisMark("*"), strongMark("*"), Mark{Type: "strike_through"}, emphasisMark("_")
	nodes := []*Node{
		textNode(" ", []Mark{italic}), textNode("\t", []Mark{italic, bold}), textNode("w", []Mark{italic}),
		textNode("x", nil), textNode(" ", []Mark{italic}), textNode("!!", []Mark{underscored}),
		textNode(" ", []Mark{italic}), textNode("\t", []Mark{italic, struck}), textNode(" ", []Mark{struck}),
	}
	readsBackThroughRender(t, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}})
}

// A run of texts that are each a space or a tab alone, all under one mark while a second mark
// toggles from one text to the next, is written once. Asking for each text whether a mark's whole
// span holds only spaces or tabs (spaceOnlyMark, from chooseDelimiters and hasSpaceOnlyDelimiter)
// walks that span again from each text, which grows with the square of the run. These CPU-time
// rows hold the real Render of such a paragraph, its marks in the order every tree holds them, to
// linear growth.
func TestRenderIsLinearOnRunsOfMarkedWhitespace(t *testing.T) {
	t.Parallel()
	runTimedRow(t, t.Name())
}

// markedWhitespaceRows grows a paragraph to 16,000 texts between the words A and x.
func markedWhitespaceRows() []timedRow {
	var rows []timedRow
	for _, shape := range []struct {
		name          string
		kept, toggled Mark
	}{
		{"italic spaces and tabs with bold on every other one", emphasisMark("*"), strongMark("*")},
		{"struck spaces and tabs with bold on every other one", Mark{Type: "strike_through"}, strongMark("*")},
		{"italic spaces and tabs with strikethrough on every other one", emphasisMark("*"), Mark{Type: "strike_through"}},
	} {
		rows = append(rows, timedRow{
			shape: shape.name, operation: "Render", name: "rendering " + shape.name,
			full: 16_000, walk: "the span of a mark of only spaces or tabs, walked again from each text",
			input: func(size int) func() (string, error) {
				nodes := make([]*Node, 0, size+2)
				nodes = append(nodes, textNode("A", nil))
				for k := range size {
					if k%2 == 0 {
						nodes = append(nodes, textNode(" ", []Mark{shape.kept, shape.toggled}))
					} else {
						nodes = append(nodes, textNode("\t", []Mark{shape.kept}))
					}
				}
				nodes = append(nodes, textNode("x", nil))
				tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}
				return func() (string, error) { return rendered(Render(tree)) }
			},
		})
	}
	return rows
}
