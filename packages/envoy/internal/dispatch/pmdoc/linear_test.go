package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
)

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
		if strings.TrimSpace(name) != name {
			name = strings.ReplaceAll(name, " ", "␠")
		}
		t.Run(name+"/"+leaf.operation, func(t *testing.T) {
			if leaf.sizes[0] <= 0 {
				t.Fatalf("%s: no builder size is recorded", leaf.name)
			}
			runCountedLeaf(t, row, leaf)
		})
		if leaf.stepsFull != 0 {
			t.Run(name+"/"+leaf.operation+" steps", func(t *testing.T) {
				runCountedSteps(t, row, leaf)
			})
		}
	}
}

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

func linearShape(shape, operation, unit string) countedShape {
	return countedShape{
		countedLeaf: countedLeaf{name: shape + "/" + operation, unit: unit},
		shape:       shape, operation: operation,
	}
}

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
			if err != nil {
				if !(allowMarksRefusal && refusedForItsMarks(err)) {
					t.Fatalf("%s at %d bytes: %v", operation, len(markdown), err)
				}
				return countedResult{text: err.Error()}
			}
			return countedResult{tree: doc}
		}
	}
	return leaf
}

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

// TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText counts work in Goldmark and the
// bytes read by standard-library searches. A reader that walks back over a delimiter run for
// each closer is quadratic, as is a renderer that searches the remaining text from each opener.
// ParseRendering exercises shapes that the write's element limit would reject at large sizes.
// Each shape runs at two sizes, and the a_b& render runs again in counted steps up to 512 KiB
// (stepsFull).
func TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText(t *testing.T) {
	runLinearRow(t)
}

func delimiterAndOpenerShapes() []countedShape {
	var shapes []countedShape
	for _, repeat := range []string{"a_", "a_b*", "a~b_"} {
		shapes = append(shapes, parseGrowthShape(repeat, "ParseRendering", "repeat",
			func(n int) string { return strings.Repeat(repeat, n) }, false))
	}

	spacedItem := "  - p\n" + strings.Repeat("\n", 200)
	shapes = append(shapes, parseGrowthShape("a typed block of spaced items in a list item", "ParseForWrite", "item",
		func(n int) string {
			return "- a\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n" + strings.Repeat(spacedItem, n) + "  :::\n"
		}, false))

	bareExit := "> :::callout{#c%d kind=\"note\" title=\"T\"}\n>\nb\n" + strings.Repeat("\n", 200)
	shapes = append(shapes, parseGrowthShape("quoted typed blocks ending on a bare line", "ParseForWrite", "block",
		func(n int) string {
			var text strings.Builder
			for index := range n {
				fmt.Fprintf(&text, bareExit, index)
			}
			return text.String()
		}, false))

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
		shape := renderGrowthShape(repeat, "repeat", func(n int) string { return strings.Repeat(repeat, n) }, "")
		if repeat == "a_b&" {
			shape.stepsFull = (512 << 10) / len(repeat)
		}
		shapes = append(shapes, shape)
	}
	return withLinearReadings(shapes, delimiterAndOpenerReadings)
}

var delimiterAndOpenerReadings = map[string]linearReading{
	"**a …a*a…/Parse":          {292, countedReading{past: 1563.5308219178082, most: 1576.6986301369864, scanMost: 7, pastMost: 3039.636419242786, bytesPastMost: 2840.8589087806804, targetC: 0.6240933524966081, bytesTargetC: 0.6080283444462758}},
	"**a …a*a…/ParseRendering": {292, countedReading{past: 1366.0308219178082, most: 1378.9075342465753, scanMost: 7, pastMost: 2676.11562203779, bytesPastMost: 2840.7455788437815, targetC: 0.5539002199052858, bytesTargetC: 0.6079967789948867}},
	"*a …a~ …/Parse":           {682, countedReading{past: 1369.0312107247591, most: 1374.1187683284456, scanMost: 7, pastMost: 3996.1455427743203, bytesPastMost: 3508.500193701888, targetC: 0.47556466674804687, bytesTargetC: 0.43078271484375}},
	"*a …a~ …/ParseRendering":  {341, countedReading{past: 1187.0314201927106, most: 1197.1290322580646, scanMost: 7, pastMost: 2346.9254476890487, bytesPastMost: 2457.743337853968, targetC: 0.41993194580078125, bytesTargetC: 0.43076025390625}},
	"*~a…~*…/Parse":            {819, countedReading{past: 1770.060003488575, most: 1779.3040293040292, scanMost: 7, pastMost: 4833.261562669789, bytesPastMost: 4661.767632100392, targetC: 0.4617497338189019, bytesTargetC: 0.4859283447265625}},
	"*~a…~*…/ParseRendering":   {819, countedReading{past: 1654.060003488575, most: 1663.2942612942613, scanMost: 7, pastMost: 4516.849565828358, bytesPastMost: 4661.677632931866, targetC: 0.4315394507514106, bytesTargetC: 0.48591189914279515}},
	"<a/Render":                {16, countedReading{past: 852, most: 1148.0625, searchedMost: 1.9921875, scanMost: 4.0625, pastMost: 981.6, bytesPastMost: 192.4857142857143, targetC: 1, bytesTargetC: 1}},
	"[^a/Render":               {2, countedReading{past: 50, most: 376.5, searchedMost: 2.9375, pastMost: 74.3, bytesPastMost: 18.285714285714285, targetC: 1.5, bytesTargetC: 1.5}},
	"[a/Render":                {4, countedReading{past: 48, most: 211.25, searchedMost: 1.96875, pastMost: 80.39999999999999, bytesPastMost: 29.714285714285715, targetC: 1, bytesTargetC: 1}},
	"a typed block of spaced items in a list item/ParseForWrite": {4, countedReading{past: 124607, most: 128204.5, scanMost: 238, pastMost: 167711.0806441906, bytesPastMost: 237113.6548546411, targetC: 1330.3728593885983, bytesTargetC: 1720.9602380083707}},
	"a**a*a …a*a**a…/Parse":                                      {19, countedReading{past: 3213.308270676692, most: 3421.5789473684213, scanMost: 13, pastMost: 3575.335612591175, bytesPastMost: 3712.5591028757453, targetC: 2.352354398404699, bytesTargetC: 2.427689876141789}},
	"a**a*a …a*a**a…/ParseRendering":                             {19, countedReading{past: 2827.0526315789475, most: 3028.6315789473683, scanMost: 13, pastMost: 3149.9847416218417, bytesPastMost: 3711.8115866174653, targetC: 2.098324301773192, bytesTargetC: 2.4275019247748157}},
	"a_/ParseRendering":                                          {256, countedReading{past: 473, most: 486.4921875, scanMost: 2, pastMost: 584.297547265625, bytesPastMost: 436.29569285714285, targetC: 0.05367358567979601, bytesTargetC: 0.040385498046875}},
	"a_b&/Render":                                                {32, countedReading{past: 129, most: 143.78125, pastMost: 516, bytesPastMost: 66, targetC: 2, bytesTargetC: 2}},
	"a_b*/ParseRendering":                                        {1024, countedReading{past: 1267.015625, most: 1270.1650390625, scanMost: 4, pastMost: 3457.9782687500006, bytesPastMost: 3433.7459553571434, targetC: 0.26414962429470484, bytesTargetC: 0.28503499348958333}},
	"a~b_/ParseRendering":                                        {1024, countedReading{past: 1247.515625, most: 1250.826171875, scanMost: 5, pastMost: 3401.5397375000002, bytesPastMost: 2963.307555357143, targetC: 0.2596961941189236, bytesTargetC: 0.2467268337673611}},
	"quoted typed blocks ending on a bare line/ParseForWrite":    {32, countedReading{past: 27126.959821428572, most: 27205.71875, scanMost: 300.13671875, pastMost: 49468.98218640209, bytesPastMost: 121101.38390655423, targetC: 86.19607393894104, bytesTargetC: 213.3811925507685}},
	"~a [~~a …a~ …](u)/Parse":                                    {292, countedReading{past: 1422.0313111545988, most: 1440.2705479452054, scanMost: 10.030821917808218, pastMost: 2650.4539390311747, bytesPastMost: 2407.732138541605, targetC: 0.5193736799748756, bytesTargetC: 0.5099857201635929}},
	"~a [~~a …a~ …](u)/ParseRendering":                           {292, countedReading{past: 1243.0313111545988, most: 1260.3219178082193, scanMost: 10.030821917808218, pastMost: 2316.832037380108, bytesPastMost: 2407.6175746929725, targetC: 0.45399996880835003, bytesTargetC: 0.509931228226458}},
	"~a …a~~ …/Parse":                                            {292, countedReading{past: 1366.0308219178082, most: 1377.3835616438357, scanMost: 10, pastMost: 2674.8412192867613, bytesPastMost: 2480.339287127954, targetC: 0.5533614059567703, bytesTargetC: 0.5169540427586851}},
	"~a …a~~ …/ParseRendering":                                   {292, countedReading{past: 1183.0308219178082, most: 1194.2945205479452, scanMost: 10, pastMost: 2337.507391794902, bytesPastMost: 2480.315669924084, targetC: 0.48810949174576945, bytesTargetC: 0.5169483942042259}},
	"~~a …a* …/Parse":                                            {585, countedReading{past: 1377.0312576312576, most: 1382.6905982905982, scanMost: 9, pastMost: 4012.9395624246813, bytesPastMost: 3609.3669177836746, targetC: 0.556274834819758, bytesTargetC: 0.516978962851887}},
	"~~a …a* …/ParseRendering":                                   {585, countedReading{past: 1194.0312576312576, most: 1199.6461538461538, scanMost: 9, pastMost: 3520.743366935854, bytesPastMost: 3609.2264410280045, targetC: 0.4910229206087572, bytesTargetC: 0.5169483942042259}},
	"~~a …a~ …/Parse":                                            {292, countedReading{past: 1366.0308219178082, most: 1377.373287671233, scanMost: 10, pastMost: 2674.836700476421, bytesPastMost: 2480.418492089742, targetC: 0.5533594954162915, bytesTargetC: 0.5170028861413609}},
	"~~a …a~ …/ParseRendering":                                   {292, countedReading{past: 1183.0308219178082, most: 1194.2842465753424, scanMost: 10, pastMost: 2337.5028729845617, bytesPastMost: 2480.315669924084, targetC: 0.48810758120529063, bytesTargetC: 0.5169483942042259}},
}

func refusedForItsMarks(err error) bool {
	nesting := nestingError{}
	return errors.Is(err, ErrTooManyElements) || errors.As(err, &nesting) && nesting.inline
}

// TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds guards against scanning a whole delimiter
// run from each character and case-folding a footnote label from each `[^` before one `]`.
// It also guards against joining the remaining text at each line feed to check for whitespace
// and against Goldmark's strikethrough parser rescanning a run from each `~`.
func TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds(t *testing.T) {
	runLinearRow(t)
}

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

	shapes = append(shapes,
		parseGrowthShape("a run of ~", "Parse", "byte", func(n int) string { return "a" + strings.Repeat("~", n-1) }, false),
		parseGrowthShape(`\~ and a run of ~`, "Parse", "byte", func(n int) string { return `\~` + strings.Repeat("~", n-2) }, false),
		parseGrowthShape(`a\~~ repeated`, "ParseRendering", "repeat", func(n int) string { return strings.Repeat(`a\~~`, n) }, false),
	)
	shapes = append(shapes,
		shortRunsShape("a paragraph of many short runs"),
		shortRunsShape("a paragraph of many short code texts", Mark{Type: "inlineCode"}),
	)
	return withLinearReadings(shapes, runsAndLabelsReadings)
}

func shortRunsShape(description string, marks ...Mark) countedShape {
	leaf := linearShape(description, "RenderWithLayout", "text")
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		paragraph := &Node{Type: "paragraph"}
		for i := range size {
			inner := typedLink("", fmt.Sprintf("https://b%d.test", i%2), marks...).Marks
			paragraph.Children = append(paragraph.Children, typedLink("*", "https://a.test", inner...))
		}
		doc := &Node{Type: "doc", Children: []*Node{paragraph}}
		return size, size, func() countedResult {
			markdown, _, _, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatalf("RenderWithLayout of %d texts: %v", size, err)
			}
			return countedResult{text: markdown, rendered: true}
		}
	}
	return leaf
}

var runsAndLabelsReadings = map[string]linearReading{
	"[^a before one ] with a long label defined/Render":     {512, countedReading{past: 32.335379464285715, most: 46.060546875, searchedMost: 0.999755859375, pastMost: 129.34151785714286, bytesPastMost: 14, targetC: 0.5, bytesTargetC: 0.5}},
	"[^a before one ] with a short label defined/Render":    {32, countedReading{past: 32.36607142857143, most: 64.90625, searchedMost: 0.99609375, pastMost: 129.46428571428572, bytesPastMost: 16.857142857142858, targetC: 0.5, bytesTargetC: 0.5}},
	"[^a before one ] with no footnote/Render":              {8, countedReading{past: 17.107142857142858, most: 96.625, searchedMost: 0.984375, pastMost: 49.50714285714286, bytesPastMost: 14.857142857142858, targetC: 0.5, bytesTargetC: 0.5}},
	"\\~ and a run of ~/Parse":                              {512, countedReading{past: 184, most: 190.958984375, scanMost: 1.99951171875, pastMost: 232.73859296875, bytesPastMost: 7.523557142857144, targetC: 0.011752168443467883, bytesTargetC: 0.0009509819878472223}},
	"a run of */Render":                                     {256, countedReading{past: 60, most: 78.1640625, scanMost: 2.00390625, pastMost: 64.35429970703125, bytesPastMost: 7.76055625, targetC: 0.003064380645751953, bytesTargetC: 0.0006838955349392361}},
	"a run of _/Render":                                     {256, countedReading{past: 48, most: 66.35546875, scanMost: 2.00390625, pastMost: 51.059290234375, bytesPastMost: 7.760518750000001, targetC: 0.00243985833062066, bytesTargetC: 0.0006838751898871528}},
	"a run of ~/Parse":                                      {512, countedReading{past: 182, most: 189.31640625, scanMost: 1.999755859375, pastMost: 230.10057910156252, bytesPastMost: 7.523557142857144, targetC: 0.011598326365152995, bytesTargetC: 0.0009509819878472223}},
	"a run of ~/Render":                                     {512, countedReading{past: 509, most: 527.869140625, scanMost: 6.001953125, pastMost: 645.677413671875, bytesPastMost: 27.206875, targetC: 0.03295655229356554, bytesTargetC: 0.0020143296983506946}},
	"a\\~~ repeated/ParseRendering":                         {128, countedReading{past: 668.015625, most: 695.859375, scanMost: 5, pastMost: 831.23026640625, bytesPastMost: 812.4658285714286, targetC: 0.15742152913411459, bytesTargetC: 0.15077788628472222}},
	"a paragraph of many short code texts/RenderWithLayout": {64, countedReading{past: 1780, most: 1784.734375, pastMost: 4372, bytesPastMost: 16964.107142857145, targetC: 5, bytesTargetC: 20}},
	"a paragraph of many short runs/RenderWithLayout":       {64, countedReading{past: 18403.046875, most: 18524.578125, scanMost: 118.59375, pastMost: 28771.046875, bytesPastMost: 89771.07142857143, targetC: 20, bytesTargetC: 50}},
	"line feeds/Render":                                     {256, countedReading{past: 286, most: 287.15234375, pastMost: 371.799206640625, bytesPastMost: 466.2229107142857, targetC: 0.029802858140733506, bytesTargetC: 0.060497300889756946}},
}

// TestParseIsLinearInATableOfEscapedPipes guards against comparing every code span with every
// escaped pipe in the document. Each table row holds an escaped pipe in a code span.
// ParseRendering lets the parser reach the escaped pipes without a write element limit.
func TestParseIsLinearInATableOfEscapedPipes(t *testing.T) {
	runLinearRow(t)
}

func escapedPipeTableShapes() []countedShape {
	const header, row = "| a |\n| --- |\n", "`\\|`\n"
	return withLinearReadings([]countedShape{
		parseGrowthShape(`a table of \| cells`, "ParseRendering", "row",
			func(n int) string { return header + strings.Repeat(row, n) }, false),
	}, escapedPipeTableReadings)
}

var escapedPipeTableReadings = map[string]linearReading{
	"a table of \\| cells/ParseRendering": {409, countedReading{past: 2010.03108627314, most: 2022.9388753056235, scanMost: 5.034229828850855, pastMost: 8040.12434509256, bytesPastMost: 11338.192804750262, targetC: 2.5, bytesTargetC: 2.5}},
}

// TestNoReaderRegistersGoldmarksTableASTTransformer checks the display and inline readers as
// well as the document reader. Goldmark's transformer compares every escaped pipe with every
// code span; pmdoc's unescapeTablePipes does the same job in one walk of the cells.
func TestNoReaderRegistersGoldmarksTableASTTransformer(t *testing.T) {
	t.Parallel()
	const table = "| a | b |\n| --- | --- |\n| `\\|` | x |\n"
	tree, err := ParseRendering(table)
	if err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	if _, err := Render(tree); err != nil {
		t.Fatalf("render the table: %v", err)
	}
	_ = ReadForDisplay(table, DisplayLatest)
	const inline = "`\\|` a"
	if _, err := ParseInline(inline, NewWriteBudget()); err != nil {
		t.Fatalf("parse the inline markdown: %v", err)
	}

	goldmarks := reflect.TypeOf(extension.NewTableASTTransformer())
	check := func(name string, p parser.Parser) {
		t.Run(name, func(t *testing.T) {
			for _, registered := range astTransformerTypes(t, p) {
				if registered == goldmarks {
					t.Errorf("registers goldmark's table AST transformer (%s), whose work in a table of escaped pipes is quadratic", registered)
				}
			}
		})
	}
	check("blockReader", blockReader.md.Parser())
	check("displayReader", displayReader.md.Parser())
	for _, entry := range []struct {
		name string
		read inlineReader
	}{
		{"inlineMarkdown", inlineMarkdown},
		{"storedMarkdown", storedMarkdown},
		{"flankingMarkdown", flankingMarkdown},
	} {
		for _, labels := range [][]string{nil, {"note"}} {
			if _, _, err := parseInlineWithDefinitions(inline, labels, entry.read); err != nil {
				t.Fatalf("build %s with definitions %v: %v", entry.name, labels, err)
			}
		}
		check(entry.name+".run", entry.read.run)
		check(entry.name+".withDefinitions", entry.read.withDefinitions)
	}
}

func astTransformerTypes(t *testing.T, p parser.Parser) []reflect.Type {
	t.Helper()
	value := reflect.ValueOf(p)
	if value.Kind() != reflect.Pointer || value.Elem().Kind() != reflect.Struct {
		t.Fatalf("goldmark parser %T is not a pointer to a struct", p)
	}
	built := value.Elem().FieldByName("astTransformers")
	config := value.Elem().FieldByName("config")
	if built.Kind() != reflect.Slice || config.Kind() != reflect.Pointer || !config.IsNil() {
		t.Fatalf("goldmark parser %T does not have a built astTransformers slice and a cleared config", p)
	}
	types := make([]reflect.Type, 0, built.Len())
	for i := range built.Len() {
		slot := built.Index(i)
		if slot.Kind() != reflect.Interface || slot.IsNil() {
			t.Fatalf("goldmark parser %T has an unreadable AST transformer at %d", p, i)
		}
		types = append(types, slot.Elem().Type())
	}
	return types
}

// TestParseIsLinearInFootnoteReferences counts one paragraph referring to each definition,
// many paragraphs with their own definitions, and references that match only up to case.
// Walking every definition for each reference is quadratic. pmdoc's footnoteReferenceParser
// looks up definitions in a map it builds once per parse.
// The number of definitions grows with the number of references.
func TestParseIsLinearInFootnoteReferences(t *testing.T) {
	runLinearRow(t)
}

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
	return withLinearReadings(shapes, footnoteReferenceReadings)
}

var footnoteReferenceReadings = map[string]linearReading{
	"many paragraphs that each refer to their own definition/ParseRendering": {3616, countedReading{past: 6110.562618520859, most: 6097.872580199115, scanMost: 42.46439435840708, pastMost: 24442.250474083437, bytesPastMost: 32473.26422250316, targetC: 21.495654235145384, bytesTargetC: 21.495654235145384}},
	"one paragraph that refers to each definition/ParseRendering":            {2512, countedReading{past: 4186.617208826206, most: 4178.927199442675, scanMost: 30.342157643312103, pastMost: 16746.468835304822, bytesPastMost: 24089.68516833485, targetC: 15.36132279344859, bytesTargetC: 15.36132279344859}},
	"references that match their definitions up to case/ParseRendering":      {1168, countedReading{past: 4197.015655577299, most: 4189.929794520548, scanMost: 30.644798801369863, pastMost: 16788.062622309197, bytesPastMost: 25449.21722113503, targetC: 15.5, bytesTargetC: 15.5}},
}

// TestParseIsLinearInLinkTitlesAndFootnoteLabels guards against a walk over a paragraph's lines
// for each piece of a link or label that is read from it. A title has a piece on each of its lines.
func TestParseIsLinearInLinkTitlesAndFootnoteLabels(t *testing.T) {
	runLinearRow(t)
}

func linkTitleShapes() []countedShape {
	return withLinearReadings([]countedShape{
		parseGrowthShape("one title over many lines", "ParseRendering", "line",
			func(n int) string { return `[a](/u "` + strings.Repeat("a\n", n-1) + `a")` }, false),
		parseGrowthShape("a titled link on each line", "ParseRendering", "line",
			func(n int) string { return strings.Repeat("[a](/u \"a\")\n", n) }, false),
		parseGrowthShape("a footnote reference on each line", "ParseRendering", "line",
			func(n int) string { return strings.Repeat("a[^1]\n", n) + "\n[^1]: a\n" }, false),
	}, linkTitleReadings)
}

var linkTitleReadings = map[string]linearReading{
	"a footnote reference on each line/ParseRendering": {2048, countedReading{past: 1351.4285714285713, most: 1351.329833984375, scanMost: 6.00439453125, pastMost: 5405.714285714285, bytesPastMost: 8976.504464285714, targetC: 0.5, bytesTargetC: 0.5}},
	"a titled link on each line/ParseRendering":        {2048, countedReading{past: 1887.4285714285713, most: 1887.2921142578125, scanMost: 12, pastMost: 7549.714285714285, bytesPastMost: 9614.058035714286, targetC: 0.5, bytesTargetC: 0.5}},
	"one title over many lines/ParseRendering":         {2048, countedReading{past: 452.42857142857144, most: 452.37921142578125, scanMost: 2.00439453125, pastMost: 1809.7142857142858, bytesPastMost: 4511.879464285715, targetC: 0.5, bytesTargetC: 0.5}},
}

// TestBareURLShapesParseAndRenderLinearly counts a read and its render as one operation, and a
// repeated host whose underscore ends it as a render alone.
// The tokenizer reads markdown and the transform reads decoded text. A line can try an
// address after whitespace, punctuation, an escape, a character reference or a letter outside
// ASCII, and refuse it only at the domain, its `@` or its previous character. Nothing scanned
// on a refused read may be scanned again from the next opening.
//
// A text `<` before each address can open a comment, a processing instruction, a declaration,
// a CDATA section or a tag. The renderer searches to the closer at the end of the run, past the
// next `<` in a quoted attribute value. It escapes each such `<`, so the readers do not repeat
// those searches. A paragraph that reads back in no spelling is written in every spelling
// runSpellings lists; unreadableRun needs all the families. Each writing includes the plain
// text after the prefix and is read back once (TestRenderReadsEachWritingBackUnderAReaderOnce).
func TestBareURLShapesParseAndRenderLinearly(t *testing.T) {
	runLinearRow(t)
}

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
	shapes = append(shapes, renderGrowthShape("https://a_b.c_.d.e/ and a blank", "repeat",
		func(n int) string { return strings.Repeat("https://a_b.c_.d.e/", n) + " " }, ""))
	shapes = append(shapes, readAndRenderShape("unreadableRun before repeated lorem ipsum", unreadableRun, "lorem ipsum ", ""))
	return withLinearReadings(shapes, bareURLReadings)
}

var bareURLReadings = map[string]linearReading{
	" \"'https://-a.b/ParseRendering+Render":                          {16, countedReading{past: 4805, most: 5188.8125, scanMost: 30.25, pastMost: 5332.18431503296, bytesPastMost: 4973.8509626116065, targetC: 4.067780208587647, bytesTargetC: 4.016563415527344}},
	" \".www.a/ParseRendering+Render":                                 {32, countedReading{past: 3773, most: 3956, scanMost: 16.125, pastMost: 4182.7124703125, bytesPastMost: 4736.106392857143, targetC: 1.5806808268229167, bytesTargetC: 1.997609592013889}},
	"&amp;https://-a./ParseRendering+Render":                          {16, countedReading{past: 2853, most: 3419.5, scanMost: 28.3125, pastMost: 3172.7588265625, bytesPastMost: 683.9503, targetC: 2.436410698784722, bytesTargetC: 1.0151935763888889}},
	"&lt;!-- a@b.cc …-->/ParseRendering+Render":                       {32, countedReading{past: 6037, most: 6317.40625, searchedMost: 65.8125, scanMost: 45.34375, pastMost: 7980.999999999999, bytesPastMost: 5379.642857142858, targetC: 7.5, bytesTargetC: 7.5}},
	"&lt;!X a@b.cc …>/ParseRendering+Render":                          {16, countedReading{past: 5561, most: 6088.9375, searchedMost: 33.8046875, scanMost: 43.4375, pastMost: 6468.2, bytesPastMost: 4356.400000000001, targetC: 7, bytesTargetC: 7}},
	"&lt;![CDATA[ a@b.cc …]]>/ParseRendering+Render":                  {30, countedReading{past: 14192.319047619048, most: 14074.495833333332, searchedMost: 165.65833333333333, scanMost: 73.53333333333333, pastMost: 16144.886904761903, bytesPastMost: 21694.933333333338, targetC: 10, bytesTargetC: 10}},
	"&lt;?x;https://a.bc/ …?>/ParseRendering+Render":                  {6, countedReading{past: 5048, most: 6496.833333333333, searchedMost: 41.416666666666664, scanMost: 41.5, pastMost: 5492.3, bytesPastMost: 4056.647619047619, targetC: 10.5, bytesTargetC: 10.5}},
	"&lt;a b=\"x;a@b.cc …\">/ParseRendering+Render":                   {908, countedReading{past: 20823, most: 20832.35682819383, searchedMost: 14, scanMost: 178.03303964757708, pastMost: 83292, bytesPastMost: 32150.907488986784, targetC: 9, bytesTargetC: 9}},
	"&lt;a b='&lt;a c=\"x;a@b.cc …'>/ParseRendering+Render":           {604, countedReading{past: 31926, most: 31932.688741721853, searchedMost: 26, scanMost: 217.0496688741722, pastMost: 97973.40000000001, bytesPastMost: 33592.310312204354, targetC: 13.5, bytesTargetC: 13.5}},
	"(\"\"www.a_/ParseRendering+Render":                               {28, countedReading{past: 2733.015306122449, most: 3006.035714285714, scanMost: 19.178571428571427, pastMost: 3028.717274860242, bytesPastMost: 1104.8784725386638, targetC: 1.3038005676269528, bytesTargetC: 0.5524219665527342}},
	"(https://-a.b\\/ParseRendering+Render":                           {32, countedReading{past: 2612, most: 2894.75, scanMost: 27.15625, pastMost: 3164.181048925781, bytesPastMost: 625.39510625, targetC: 1.9528589850531688, bytesTargetC: 0.6093537597656251}},
	"-www.x_/ParseRendering+Render":                                   {36, countedReading{past: 3556.0158730158732, most: 3878.5555555555557, scanMost: 31.27777777777778, pastMost: 3935.499469086735, bytesPastMost: 1179.8425186709449, targetC: 1.3013840743170848, bytesTargetC: 0.4616205342610678}},
	".www.a&/ParseRendering+Render":                                   {64, countedReading{past: 1200, most: 1293.359375, scanMost: 7.046875, pastMost: 1450.4951059570312, bytesPastMost: 266.18866004464286, targetC: 0.4832081519232857, bytesTargetC: 0.14069339667426217}},
	".www/ParseRendering+Render":                                      {64, countedReading{past: 790, most: 912.09375, scanMost: 8.078125, pastMost: 878.2090000000001, bytesPastMost: 76.60891428571429, targetC: 0.17015625, bytesTargetC: 0.029455729166666667}},
	";;/ParseRendering+Render":                                        {128, countedReading{past: 206, most: 242.40625, scanMost: 2.0234375, pastMost: 242.25166953125, bytesPastMost: 15.243528571428572, targetC: 0.03496495903862847, bytesTargetC: 0.004255750868055555}},
	";a_a@/ParseRendering+Render":                                     {50, countedReading{past: 2018, most: 2171.68, scanMost: 10.1, pastMost: 2231.3809838294983, bytesPastMost: 1056.2506365094866, targetC: 0.5268666267395019, bytesTargetC: 0.29275970458984374}},
	";https://-a.b/ParseRendering+Render":                             {32, countedReading{past: 2506, most: 2787.4375, scanMost: 26.15625, pastMost: 2963.430239453125, bytesPastMost: 514.8180497767858, targetC: 1.7532030843098965, bytesTargetC: 0.4778809204101564}},
	"HTTP://a /ParseRendering+Render":                                 {56, countedReading{past: 2322, most: 2450.5178571428573, scanMost: 18.089285714285715, pastMost: 2674.0919169006347, bytesPastMost: 3541.030509438775, targetC: 1.036357841491699, bytesTargetC: 1.7377558593749998}},
	"\\*/ParseRendering+Render":                                       {128, countedReading{past: 186, most: 254.453125, scanMost: 4.0625, pastMost: 209.678525390625, bytesPastMost: 18.370835714285715, targetC: 0.022838083902994792, bytesTargetC: 0.005188313802083334}},
	"\\*https://-a/ParseRendering+Render":                             {20, countedReading{past: 2620, most: 2998.35, scanMost: 24.25, pastMost: 2895.731564086914, bytesPastMost: 352.1454598214286, targetC: 1.7020466918945312, bytesTargetC: 0.341486328125}},
	"_www.a/ParseRendering+Render":                                    {42, countedReading{past: 5293, most: 5622.238095238095, scanMost: 40.26190476190476, pastMost: 5608.981412460328, bytesPastMost: 3185.2939895594177, targetC: 1.5960652923583984, bytesTargetC: 0.903929931640625}},
	"http\\://-a./ParseRendering+Render":                              {40, countedReading{past: 2041, most: 2255.625, scanMost: 21.125, pastMost: 2462.226240112305, bytesPastMost: 477.5438896484376, targetC: 1.1982291361490889, bytesTargetC: 0.36786072794596364}},
	"https://a_b.c_.d.e/ and a blank/Render":                          {32, countedReading{past: 6224, most: 6457.6875, scanMost: 41.3125, pastMost: 8686.4, bytesPastMost: 3792.1571428571, targetC: 9.5, bytesTargetC: 9.5}},
	"unreadableRun before repeated lorem ipsum/ParseRendering+Render": {160, countedReading{past: 86544.17232142857, most: 201921.13125, scanMost: 2611.45625, pastMost: 105184.73554408483, bytesPastMost: 12615.817625, targetC: 14.383150634765625, bytesTargetC: 7.2700673828125}},
	"www./ParseRendering+Render":                                      {64, countedReading{past: 348, most: 492.71875, scanMost: 8.078125, pastMost: 394.09274765625, bytesPastMost: 155.59205357142858, targetC: 0.08891347927517361, bytesTargetC: 0.046702745225694446}},
	"www\\./ParseRendering+Render":                                    {50, countedReading{past: 758, most: 967.08, scanMost: 14.14, pastMost: 865.3319282531739, bytesPastMost: 187.42647373744416, targetC: 0.2650171067979601, bytesTargetC: 0.07504179212782118}},
	"www\\.a /ParseRendering+Render":                                  {73, countedReading{past: 2781, most: 2880.8630136986303, scanMost: 13.068493150684931, pastMost: 3404.0172110881804, bytesPastMost: 4669.6699667179955, targetC: 1.0536397955152725, bytesTargetC: 1.5634479539659292}},
	"www\\.a@/ParseRendering+Render":                                  {36, countedReading{past: 588, most: 743.1944444444445, scanMost: 7.083333333333333, pastMost: 656.6776111221313, bytesPastMost: 158.20161808345733, targetC: 0.23551992840237093, bytesTargetC: 0.10941492377387155}},
	"www\\.a_/ParseRendering+Render":                                  {36, countedReading{past: 3035, most: 3304.9166666666665, scanMost: 20.25, pastMost: 3388.1632139953617, bytesPastMost: 1803.605547059462, targetC: 1.2111221330430775, bytesTargetC: 0.6637731153700088}},
	"x\"www.a_/ParseRendering+Render":                                 {32, countedReading{past: 2497, most: 2735.3125, scanMost: 16.1875, pastMost: 2771.15266328125, bytesPastMost: 1171.5008285714287, targetC: 1.057687744140625, bytesTargetC: 0.4836345486111111}},
	"x;www.a_/ParseRendering+Render":                                  {256, countedReading{past: 2529, most: 2558.96484375, scanMost: 16.0234375, pastMost: 4722.22130625, bytesPastMost: 2023.8661714285713, targetC: 1.057687744140625, bytesTargetC: 0.4836358506944444}},
	"é+a@b-/ParseRendering+Render":                                    {36, countedReading{past: 1578, most: 1735.388888888889, scanMost: 14.13888888888889, pastMost: 1677.13495814209, bytesPastMost: 123.19148162202382, targetC: 0.5560183749728734, bytesTargetC: 0.09020817057291669}},
	"éhttps://-a./ParseRendering+Render":                              {32, countedReading{past: 2486, most: 2726.59375, scanMost: 26.15625, pastMost: 2935.6789340087894, bytesPastMost: 286.8156254464286, targetC: 1.7348724305894645, bytesTargetC: 0.3113897433810765}},
}

// TestUnclosedRawHTMLShapesParseAndRenderLinearly counts a read and its render as one operation.
// A declaration opens at `<!` and an ASCII letter and closes at `>`, possibly on a later line.
// Comments close at `-->`, processing instructions at `?>`, and CDATA sections at `]]>`.
// Walking to the end of the block from each opener without a closer is quadratic.
// unclosedRawHTML records a missing closer by kind so later openers do not repeat the walk.
// inlineRawHTMLParser handles declarations itself so Goldmark does not repeat the walk for `<!A`.
//
// Each `[` in the CDATA shape can open a link. ParseRendering avoids a write refusal that
// would stop the parser before it reaches all the openers.
func TestUnclosedRawHTMLShapesParseAndRenderLinearly(t *testing.T) {
	runLinearRow(t)
}

func unclosedRawHTMLShapes() []countedShape {
	var shapes []countedShape
	for _, repeat := range []string{"<!a", "<!A", "<!--", "<?", "<![CDATA["} {
		shapes = append(shapes, readAndRenderShape("p "+repeat, "p ", repeat, ""))
	}
	shapes = append(shapes, readAndRenderShape("x <!a and a line feed", "", "x <!a\n", ""))
	return withLinearReadings(shapes, unclosedRawHTMLReadings)
}

var unclosedRawHTMLReadings = map[string]linearReading{
	"p <!--/ParseRendering+Render":                {8, countedReading{past: 730, most: 1372.625, searchedMost: 21.125, scanMost: 4.625, pastMost: 859.6, bytesPastMost: 192.34285714285713, targetC: 2, bytesTargetC: 2}},
	"p <!A/ParseRendering+Render":                 {10, countedReading{past: 503, most: 1013.1, searchedMost: 9.5, scanMost: 3.5, pastMost: 624.5, bytesPastMost: 219.77142857142857, targetC: 1.5, bytesTargetC: 1.5}},
	"p <![CDATA[/ParseRendering+Render":           {6, countedReading{past: 1612, most: 2464.5, searchedMost: 55.333333333333336, scanMost: 9.833333333333334, pastMost: 1830.6999999999998, bytesPastMost: 2324.876190476191, targetC: 4.5, bytesTargetC: 4.5}},
	"p <!a/ParseRendering+Render":                 {10, countedReading{past: 503, most: 1013.1, searchedMost: 9.5, scanMost: 3.5, pastMost: 624.5, bytesPastMost: 219.77142857142857, targetC: 1.5, bytesTargetC: 1.5}},
	"p <?/ParseRendering+Render":                  {8, countedReading{past: 385, most: 1026.75, searchedMost: 11.125, scanMost: 2.625, pastMost: 449.79999999999995, bytesPastMost: 123.17142857142856, targetC: 1, bytesTargetC: 1}},
	"x <!a and a line feed/ParseRendering+Render": {64, countedReading{past: 1538, most: 1613.734375, searchedMost: 17.998046875, scanMost: 6.046875, pastMost: 1828.6618080078124, bytesPastMost: 2071.872875, targetC: 0.5606902160644531, bytesTargetC: 0.55392333984375}},
}

func readAndRenderShape(name, head, repeat, tail string) countedShape {
	return parseGrowthShape(name, "ParseRendering+Render", "repeat",
		func(n int) string { return head + strings.Repeat(repeat, n) + tail + "._\n" }, false)
}

// A cut fragment of many `<!--` that no `-->` closes is balanced (balanceCutMarkdown), and its tags
// read (headlineTags), in work linear in its length. A comment runs to the first `-->` past its
// `<!--`, and the reader searches for that `-->` once over any byte: where a search finds none, a
// search from a later `<!--` reads nothing (headlineTagReader). Each `<!--` below opens no tag, and
// each `*` pairs with the next, so the text holds no tag and the balancer keeps every byte of it.
// The search is one call into the standard library, and the bytes it reaches are counted in
// ScanWork (commentCloser), so each reader is a counted leaf: were a failed search not remembered,
// each `<!--` would search the rest of the text, and the larger size would reach about growthStep²
// times the bytes.
func TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments(t *testing.T) {
	runLinearRow(t)
}

func unclosedCommentCutShapes() []countedShape {
	const pair = "<!--*<!--*"
	var shapes []countedShape
	for _, reader := range []struct {
		name string
		read func(text string) bool
	}{
		{"balanceCutMarkdown", func(text string) bool { balanced, _ := balanceCutMarkdown(text); return balanced == text }},
		{"headlineTags", func(text string) bool { return len(headlineTags(text)) == 0 }},
	} {
		leaf := linearShape(pair, reader.name, "pair")
		leaf.sizes = [2]int{256, 256 * growthStep}
		leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
			text := strings.Repeat(pair, size)
			return size, len(text), func() countedResult {
				if !reader.read(text) {
					t.Fatalf("%s of %d pairs of %q read a tag or took a byte out", reader.name, size, pair)
				}
				return countedResult{text: strings.Clone("no tag, every byte kept")}
			}
		}
		shapes = append(shapes, leaf)
	}
	return withLinearReadings(shapes, unclosedCommentCutReadings)
}

var unclosedCommentCutReadings = map[string]linearReading{
	"<!--*<!--*/balanceCutMarkdown": {256, countedReading{past: 171, most: 171.3984375, scanMost: 9.998046875, pastMost: 684, bytesPastMost: 4339.714285714285, targetC: 5, bytesTargetC: 5}},
	"<!--*<!--*/headlineTags":       {256, countedReading{past: 32, most: 32.1171875, scanMost: 9.998046875, pastMost: 128, bytesPastMost: 1, targetC: 5, bytesTargetC: 5}},
}

// A search hit's snippet is answered in work linear in its source, up to the most characters a
// source holds (searchSnippetWindow), on the shapes of searchSnippetCostRows: a source of many
// lines whose cut draws code, and a cut of many code spans the balancer takes leftovers from
// between. SearchSnippet reads a hit three times at most, each read one display parse of a text no
// longer than the source (TestASearchSnippetReadsAHitThreeTimesAtMost), and the rest of its work
// is walks of the source, so its work grows with the source alone. Each shape is a counted leaf
// (searchSnippetShapes): the display parse is goldmark's, which the counted build counts, and the
// calls into the standard library and its regular expressions are made once a hit, not once a
// line.
func TestSearchSnippetIsLinearInItsSource(t *testing.T) {
	runLinearRow(t)
}

const searchSnippetWindow = 4_000

func searchSnippetShapes() []countedShape {
	var shapes []countedShape
	for _, row := range searchSnippetCostRows() {
		leaf := linearShape(row.name, "SearchSnippet", "character")
		leaf.sizes = [2]int{row.full / growthStep, row.full}
		leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
			headline, source := row.build(size)
			return size, len(source), func() countedResult {
				snippet := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown
				if !strings.Contains(snippet, snippetStart+"zqai"+snippetStop) {
					t.Fatalf("the snippet %q of a source of %d characters marks no zqai", snippet, size)
				}
				return countedResult{text: snippet}
			}
		}
		shapes = append(shapes, leaf)
	}
	return withLinearReadings(shapes, searchSnippetReadings)
}

var searchSnippetReadings = map[string]linearReading{
	"a comment over blank-line paragraphs/SearchSnippet":                         {500, countedReading{past: 152.2462857142857, most: 151.1905, scanMost: 1.312, pastMost: 605.9341707142856, bytesPastMost: 1343.6287085714284, targetC: 0.1120217, bytesTargetC: 0.2614448}},
	"a fenced code block under a block of HTML, in lines of \"c\"/SearchSnippet": {500, countedReading{past: 164.00714285714287, most: 163.42475, scanMost: 1.19, pastMost: 656.0285714285715, bytesPastMost: 1271.1758171428573, targetC: 0.1257856, bytesTargetC: 0.2532936}},
	"a fenced code block under a block of HTML, in lines of \"€\"/SearchSnippet": {500, countedReading{past: 167.49971428571428, most: 166.80675, scanMost: 1.8695, pastMost: 669.9988571428571, bytesPastMost: 1288.73504, targetC: 0.1275624, bytesTargetC: 0.2542664}},
	"a fenced code block under a block of HTML, in lines of \"😀\"/SearchSnippet": {500, countedReading{past: 169.68257142857144, most: 168.9205, scanMost: 2.29225, pastMost: 678.7302857142857, bytesPastMost: 1314.1782400000002, targetC: 0.1286729, bytesTargetC: 0.2613784}},
	"a token of code spans with a leftover after each/SearchSnippet":             {2000, countedReading{past: 590.2031428571429, most: 587.1616875, scanMost: 1.7954375, pastMost: 2360.8125714285716, bytesPastMost: 2740.5133142857144, targetC: 0.1108575, bytesTargetC: 0.13455025}},
}

type searchSnippetCostRow struct {
	name  string
	reads int
	full  int
	build func(size int) (headline, source string)
}

func searchSnippetCostRows() []searchSnippetCostRow {
	const words = " end one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
		"fifteen sixteen seventeen eighteen nineteen twenty"
	rows := []searchSnippetCostRow{{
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

var updateReadings = map[string]linearReading{
	"replacing a quote of headings with a quote of rules/Update": {128, countedReading{past: 865.875, most: 864.57421875, pastMost: 1107.47420625, bytesPastMost: 2934.9083946428577, targetC: 0.23302392578125, bytesTargetC: 0.7756380615234375}},
	"replacing every other block/Update":                         {512, countedReading{past: 935.3646763392857, most: 934.33740234375, pastMost: 3219.6424363392857, bytesPastMost: 10297.287132857144, targetC: 0.5508, bytesTargetC: 2.0466}},
	"replacing every other heading with a paragraph/Update":      {128, countedReading{past: 1991.7566964285713, most: 1989.78125, pastMost: 2591.0463972098214, bytesPastMost: 5815.122157142857, targetC: 0.5780186157226562, bytesTargetC: 1.6943134765625}},
	"replacing headings with paragraphs/Update":                  {128, countedReading{past: 1322.205357142857, most: 1320.41015625, pastMost: 1505.8663154436385, bytesPastMost: 3713.230737053572, targetC: 0.17714212799072265, bytesTargetC: 0.6324486389160157}},
	"seeding a quote of rules/Update":                            {128, countedReading{past: 379, most: 384.59375, pastMost: 482.55285214843747, bytesPastMost: 1914.0402267857144, targetC: 0.09987736511230469, bytesTargetC: 0.5150059814453125}},
	"seeding paragraphs/Update":                                  {128, countedReading{past: 890, most: 892.46875, pastMost: 1008.4410120605469, bytesPastMost: 3157.121688392858, targetC: 0.11423708724975586, bytesTargetC: 0.49578594970703127}},
}

const alternatingAllowance = 4

const alternatingStatementRatio = 1.6

const (
	alternatingFloor   = 231.786621 / countedMargin
	alternatingCeiling = 233.584351 * countedMargin
)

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
				var buffers writeBuffers
				for index := 0; index < blocks; index += 2 {
					fragment.Delete(txn, index, 1)
					paragraph, err := createTypeFromElementNode(txn, want.Children[index], &buffers)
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

func updateDocument(doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) })
}
