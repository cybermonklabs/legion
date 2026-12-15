package pmdoc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// mathBuilds is a build that may only read math and one that creates it, for a row that must
// hold on both.
var mathBuilds = []struct {
	name     string
	creating bool
}{{"reading build", false}, {"creating build", true}}

func mathFixtures(t *testing.T) []fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/math-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []fixture
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for index := range rows {
		rows[index].YjsUpdateV1, err = base64.StdEncoding.DecodeString(rows[index].YjsUpdateV1B64)
		if err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

// displayedAs is tree as the display read in mode shows it: a body shows its raw HTML as a body
// does (readAsBody), each HTML comment dropped, and every other mode shows tree.
func displayedAs(tree *Node, mode DisplayMode) *Node {
	if mode != DisplayBody {
		return tree
	}
	body := cloneNode(tree)
	readAsBody(body)
	return body
}

func TestMathSharedFixtures(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, fx := range mathFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseForWrite(fx.Markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Go math parse differs from browser\ngot: %s\nwant: %s", actual, fx.PMJSON)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				t.Fatalf("math read-back = %+v, %v", back, err)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(displayedAs(want, mode)) {
					t.Fatalf("display mode %v changed shared math fixture", mode)
				}
			}
		})
	}
}

// A task whose first block is a display formula is read as the browser's editor reads it on the
// build that creates math, the one build whose input grammar reads the formula: the task form, a
// box and the comment alone on the marker line, is a checked or unchecked task with an empty first
// paragraph and the formula after it, its body reading drops the comment, and a box with nothing
// after it on its line is a plain item whose paragraph is the literal box. The comment is the
// task form's in the grammar that reads math and is text of a paragraph in the base grammar, which
// a graph excerpt's decision of it reads (DisplayGrammar.ReadTaskFormComments). TestTaskFormInventory
// leaves the math block to this test, since its rows run in parallel and the build that creates
// math is the whole process's.
func TestATaskFormBeforeADisplayFormulaReadsAsTheBrowserReadsIt(t *testing.T) {
	defer CreateStagedForTest()()
	oracles := map[string]fixture{}
	for _, fx := range mathFixtures(t) {
		oracles[fx.Name] = fx
	}
	const words = "x^2 + y^2"
	for _, row := range []struct {
		name    string
		checked bool
		literal bool
	}{
		{"math-task-form-checked", true, false},
		{"math-task-form-unchecked", false, false},
		{"math-task-form-upper", true, false},
		{"math-task-literal-box-checked", true, true},
		{"math-task-literal-box-unchecked", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fx, found := oracles[row.name]
			if !found {
				t.Fatalf("math-fixtures.json holds no %s", row.name)
			}
			want := taskFormWant{path: []int{0, 0}, checked: row.checked, blocks: []string{"math_block"}, words: []string{words}}
			oracle := taskFormOracle(t, fx)
			doc, err := Parse(fx.Markdown)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			expectTaskFormTree(t, doc, oracle)
			if row.literal {
				expectLiteralReading(t, oracle, want)
				expectLiteralReading(t, doc, want)
				return
			}
			expectFormReading(t, oracle, want, false)
			expectFormReading(t, doc, want, false)
			expectFormReading(t, ReadForDisplay(fx.Markdown, DisplayBody), want, true)
			for _, grammar := range []struct {
				name string
				read DisplayGrammar
				form bool
			}{{"math", DisplayRenderingGrammar(true), true}, {"base", DisplayRenderingGrammar(false), false}} {
				reading := grammar.read.ReadTaskFormComments(fx.Markdown)
				if len(reading.Comments) != 1 || reading.Comments[0].Form != grammar.form {
					t.Errorf("the %s grammar reads the comments %+v, want one, the form's: %t", grammar.name, reading.Comments, grammar.form)
				}
			}
		})
	}
}

func TestMathNodesAreReadAtNAndCreatedAtNPlusOne(t *testing.T) {
	const n = 19
	for _, row := range []struct{ name, markdown string }{
		{"math_inline", "Before $e^{i\\pi}+\\{a_b*c\\}$ after. Literal \\$z\\$.\n"},
		{"math_block", "$$\n\\sum_{i=1}^{n} a_i\n$$\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			element := Element{Kind: NodeElement, Name: row.name}
			if versions, ok := element.Versions(); !ok || versions != elementVersions(n, n+1) {
				t.Fatalf("%s = %+v, %t; want read %d/create %d", row.name, versions, ok, n, n+1)
			}
			restoreNext, err := UseManifestForTest(manifestAsOf(t, n+1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreNext()
			stored, _, err := ParseWritten(row.markdown, nil)
			if err != nil || !holdsMath(stored) {
				t.Fatalf("N+1 creation = %+v, %v", stored, err)
			}
			restoreNext()
			if err := stored.Validate(); err != nil {
				t.Fatal(err)
			}
			rendered, err := Render(stored)
			if err != nil || rendered != row.markdown {
				t.Fatalf("N rendering = %q, %v; want %q", rendered, err, row.markdown)
			}
			plain, _, err := ParseWritten(row.markdown, nil)
			if err != nil || holdsMath(plain) {
				t.Fatalf("N creates math: %+v, %v", plain, err)
			}
			updated, _, err := ParseWritten("Adjacent edit.\n\n"+row.markdown, stored)
			if err != nil || !holdsMath(updated) {
				t.Fatalf("N replacement lost stored math: %+v, %v", updated, err)
			}
			if row.name == "math_inline" {
				inline, err := ParseInlineHolding("$\\alpha+\\{x_1*y\\}$", NewWriteBudget(), stored)
				if err != nil || len(inline) != 1 || inline[0].Type != row.name || MathSource(inline[0]) != "\\alpha+\\{x_1*y\\}" {
					t.Fatalf("held inline source = %+v, %v", inline, err)
				}
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("N read-back lost math: %+v, %v", back, err)
			}
			restoreOld, err := UseManifestForTest(manifestAsOf(t, n-1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreOld()
			if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
				t.Fatalf("N-1 reads math: %v", err)
			}
		})
	}
}

// A stored rendering stamped at or above MathRendererVersion reads with its formulas as math
// nodes, and writes them back as that renderer wrote them. A base-grammar rendering this release
// wrote, one an older renderer wrote, one a newer renderer that creates no math wrote, from the
// next stamp after this renderer's to the last one below MathRendererVersion, and one no renderer
// stamped may spell a text dollar bare, so each reads `$x$` as text, as this build's ParseRendering
// reads it.
func TestMathStoredRenderingReadsFormulasOnlyFromMathRendererVersion(t *testing.T) {
	const markdown = "Costs $x$ here.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n"
	formulasOf := func(tree *Node) []string {
		var formulas []string
		Walk(tree, func(node *Node) bool {
			if node.Type == "math_inline" || node.Type == "math_block" {
				formulas = append(formulas, node.Type+" "+MathSource(node))
			}
			return true
		})
		return formulas
	}
	if createsMath() {
		t.Fatal("this test needs a read-only build: its ParseRendering baseline would read math on a creating build; the stored stamp matters on every build")
	}
	first, later := MathRendererVersion, MathRendererVersion+1
	for _, row := range []struct {
		name  string
		stamp *int
	}{
		{"the first math-grammar stamp", &first},
		{"a later math renderer", &later},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := ParseStoredRendering(markdown, row.stamp)
			if err != nil {
				t.Fatalf("read the rendering %s stamped: %v", row.name, err)
			}
			if want := []string{"math_inline x", `math_block \sum_{i=1}^{n} a_i`}; !slices.Equal(formulasOf(tree), want) {
				t.Fatalf("the rendering %s stamped reads the formulas %q, want %q", row.name, formulasOf(tree), want)
			}
			if written, err := Render(tree); err != nil || written != markdown {
				t.Fatalf("the rendering %s stamped writes back as %q (%v), want %q", row.name, written, err, markdown)
			}
		})
	}
	base, err := ParseRendering(markdown)
	if err != nil {
		t.Fatalf("ParseRendering: %v", err)
	}
	this, older, newer, newerAgain, last := RendererVersion, RendererVersion-1, RendererVersion+1, RendererVersion+2, MathRendererVersion-1
	for _, row := range []struct {
		name  string
		stamp *int
	}{
		{"this renderer", &this},
		{"an older renderer", &older},
		{"a newer renderer that creates no math", &newer},
		{"another newer renderer that creates no math", &newerAgain},
		{"the last renderer below MathRendererVersion", &last},
		{"no renderer", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := ParseStoredRendering(markdown, row.stamp)
			if err != nil {
				t.Fatalf("read the rendering %s stamped: %v", row.name, err)
			}
			if formulas := formulasOf(tree); formulas != nil || !tree.Equal(base) {
				written, _ := Render(tree)
				t.Fatalf("the rendering %s stamped reads the formulas %q and writes back as %q, want ParseRendering's tree, which holds `$x$` as text", row.name, formulas, written)
			}
		})
	}
}

func TestParseRenderedUsesTheKnownGrammarOnEitherBuild(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, build := range mathBuilds {
		for _, row := range []struct {
			name, markdown, typ string
			math                bool
			formulas            []string
		}{
			{"base text dollars", "$x$\n", "paragraph", false, nil},
			{"inline formula", "$x$\n", "paragraph", true, []string{"math_inline x"}},
			{"math-language code", "```math\n$x$\n```\n", "code_block", true, nil},
			{"opaque display source", "$$\n:::not_a_document_block{#literal}\n$$\n", "math_block", true, []string{"math_block :::not_a_document_block{#literal}"}},
		} {
			t.Run(build.name+"/"+row.name, func(t *testing.T) {
				onMathBuild(build.creating, func() {
					tree, err := ParseRendered(row.markdown, row.math)
					if err != nil {
						t.Fatal(err)
					}
					var formulas []string
					Walk(tree, func(node *Node) bool {
						if node.Type == "math_inline" || node.Type == "math_block" {
							formulas = append(formulas, node.Type+" "+MathSource(node))
						}
						return true
					})
					if len(tree.Children) != 1 || tree.Children[0].Type != row.typ || !slices.Equal(formulas, row.formulas) {
						t.Fatalf("known rendering %q read as %+v with formulas %q, want one %s with %q",
							row.markdown, tree.Children, formulas, row.typ, row.formulas)
					}
					if _, err := ParseRendered(":::not_a_document_block{#literal}\n", row.math); err == nil {
						t.Fatal("a known rendering must still refuse unsupported document syntax outside a formula")
					}
				})
			})
		}
	}
}

// Markdown that holds no `$` reads as one tree in the math grammar and in the base grammar, as a
// stored rendering is read (ReadsAlikeInEitherGrammar), which the block index takes a block's
// unchanged sum by across a version of the other grammar; markdown holding a `$` may not, as
// `$y$` reads a formula in one and text in the other.
func TestReadsAlikeInEitherGrammarIsTheStoredReadWithoutADollar(t *testing.T) {
	for _, markdown := range []string{
		"Plain *text*, `code` and [a link](https://example.com).\n",
		"```math\nx^2\n```\n",
		"- a\n  - b\n\n> quoted \\\\ text\n",
		"| a | b |\n| --- | --- |\n| 1 | 2 |\n",
	} {
		base, baseErr := ParseRendered(markdown, false)
		formulas, mathErr := ParseRendered(markdown, true)
		if !ReadsAlikeInEitherGrammar(markdown) || baseErr != nil || mathErr != nil || !base.Equal(formulas) {
			t.Errorf("%q reads alike %t: base %v, math %v, one tree %t; want one tree in either grammar",
				markdown, ReadsAlikeInEitherGrammar(markdown), baseErr, mathErr, baseErr == nil && mathErr == nil && base.Equal(formulas))
		}
	}
	const formula = "$y$\n"
	base, baseErr := ParseRendered(formula, false)
	formulas, mathErr := ParseRendered(formula, true)
	if ReadsAlikeInEitherGrammar(formula) || baseErr != nil || mathErr != nil || base.Equal(formulas) {
		t.Fatalf("%q reads alike %t and as one tree in both grammars (%v, %v); want it read apart", formula, ReadsAlikeInEitherGrammar(formula), baseErr, mathErr)
	}
}

// A paragraph holding a formula is written in the math grammar and keeps the paragraph writer's
// escape of a line the browser editor's reading refuses as a directive
// (refusedByTheBrowserReading): the colon that opens such a line past a no-break space is escaped,
// whether the formula stands on that line or on the line before it, and the rendering reads back
// in the math grammar as the tree it was written from. Read with that colon bare, each line is
// refused.
func TestMathParagraphWritesADirectiveLikeLineEscaped(t *testing.T) {
	for _, markdown := range []string{
		"\u00a0\\:0{x} $y$\n",
		"$y$ then\\\n\u00a0\\:0{x}\n",
	} {
		tree, err := ParseRendered(markdown, true)
		if err != nil {
			t.Fatalf("ParseRendered(%q, true) = %v, want the paragraph read", markdown, err)
		}
		if !WritesMath(tree) {
			t.Fatalf("%q reads with no formula in the math grammar, want one", markdown)
		}
		rendered, err := Render(tree)
		if err != nil || rendered != markdown {
			t.Fatalf("Render(ParseRendered(%q, true)) = %q, %v; want the colon escaped as it was read", markdown, rendered, err)
		}
		read, err := ParseRendered(rendered, true)
		if err != nil || !read.Equal(tree) {
			t.Fatalf("ParseRendered(%q, true) = %v; want the tree it was written from", rendered, err)
		}
		if bare := strings.Replace(markdown, `\:`, ":", 1); func() bool { _, err := Parse(bare); return err == nil }() {
			t.Fatalf("Parse(%q) read the line with its colon bare, want it refused as a directive", bare)
		}
	}
}

// crossBuildDocuments are new documents a build writes from Markdown. formula says that a build
// that creates math writes a formula from the markdown; a build that does not reads its dollars as
// text. Markdown that holds no formula on either build spells its text dollars escaped, so both
// write the same text from it.
var crossBuildDocuments = []struct {
	name, markdown string
	formula        bool
}{
	{"text dollars", "Pay \\$b\\$ now.\n", false},
	{"text dollars after escaped backslashes", "Escaped backslashes: a\\\\\\$\\$y\\$ and a\\\\\\$y\\$.\n", false},
	{"an inline formula", "Pay $b$ now.\n", true},
	{"a display formula", "$$\n\\sum_{i=1}^{n} a_i\n$$\n", true},
	{"a formula in a table cell", "| Item | Cost |\n| --- | --- |\n| tea | $x_1$ |\n", true},
}

// onMathBuild runs do on a build that creates math where creating says so, and on this build,
// which creates none, where it does not. CreateStagedForTest is process-wide, so a test that calls
// onMathBuild is never parallel.
func onMathBuild(creating bool, do func()) {
	if creating {
		defer CreateStagedForTest()()
	}
	do()
}

// writeOnMathBuild is the write of markdown as a new document on the named build (onMathBuild):
// the tree the write makes and the rendering it stores (ParseWritten). It fails t where the tree
// holds a formula and the build creates no math, or where it holds none and the build creates math
// from markdown that holds a formula (formula).
func writeOnMathBuild(t *testing.T, creating bool, markdown string, formula bool) (tree *Node, rendering string) {
	t.Helper()
	onMathBuild(creating, func() {
		doc, written, err := ParseWritten(markdown, nil)
		if err != nil {
			t.Fatalf("write %q: %v", markdown, err)
		}
		tree, rendering = doc, written.Markdown
	})
	if holds := holdsMath(tree); holds != (formula && creating) {
		t.Fatalf("the write of %q holds math %t on a build that creates math %t, want %t", markdown, holds, creating, formula && creating)
	}
	return tree, rendering
}

// A stored rendering reads back as the tree its writer wrote, whether or not the build that wrote
// it and the build that reads it create math. These inputs are new documents (writeOnMathBuild),
// so only a creating writer writes them in the math grammar. Their stamps select that grammar:
// the reader's build does not. A build that creates no math writes the text `Pay $b$ now.` with
// bare dollars, so a build that creates math must read it as text too. docs' stamp and rebuild
// tests also cover the real stamp constructor and a read-only writer re-saving existing math.
func TestMathStoredRenderingReadsBackTheTreeItsWriterWroteWhetherOrNotEitherBuildCreatesMath(t *testing.T) {
	// Not parallel: a build that creates math is CreateStagedForTest's, which is process-wide.
	for _, writer := range mathBuilds {
		stamp := RendererVersion
		if writer.creating {
			stamp = MathRendererVersion
		}
		for _, reader := range mathBuilds {
			t.Run("written on the "+writer.name+", read on the "+reader.name, func(t *testing.T) {
				for _, document := range crossBuildDocuments {
					t.Run(document.name, func(t *testing.T) {
						tree, rendering := writeOnMathBuild(t, writer.creating, document.markdown, document.formula)
						var read *Node
						var err error
						onMathBuild(reader.creating, func() { read, err = ParseStoredRendering(rendering, &stamp) })
						if err != nil || !read.Equal(tree) {
							got, _ := read.JSON()
							want, _ := tree.JSON()
							t.Fatalf("the rendering %q stamped %d reads back as %s (%v), want the tree written, %s", rendering, stamp, got, err, want)
						}
					})
				}
			})
		}
	}
}

func TestMathDefaultGrammarMatchesTheBaseFixtures(t *testing.T) {
	for _, fx := range loadFixtures(t) {
		if !strings.HasPrefix(fx.Name, "math-") {
			continue
		}
		got, _, err := ParseWritten(fx.Markdown, nil)
		if err != nil || holdsMath(got) {
			t.Fatalf("default %s = %+v, %v", fx.Name, got, err)
		}
		want, err := FromJSON(fx.PMJSON)
		if err != nil || !got.Equal(want) {
			t.Fatalf("default %s changed its base tree: %v", fx.Name, err)
		}
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
			if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(displayedAs(want, mode)) {
				t.Fatalf("default %s display %v changed", fx.Name, mode)
			}
		}
	}
}

func TestMathSourceSurvivesAdjacentEditsAndStorage(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	want, err := Parse(fixtureNamed(t, "math-forms").Markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(17))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	restore()
	want.Children[0].Children[0].Text += " Adjacent edit."
	want.Children[1].Children[1].Children[0].Text += "+z_2"
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Read(fragment)
	if err != nil || !stored.Equal(want) {
		t.Fatalf("storage changed math source: %v", err)
	}
	back, err := ReadBack(stored)
	if err != nil || !back.Equal(want) {
		t.Fatalf("N stored read-back changed source: %v", err)
	}
}

func TestMathMixedStoredNodesSurviveReadBackAndEdits(t *testing.T) {
	const n = 19
	restore, err := UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	legacy, err := Parse("```math\nlegacy \\$5 + $$$\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Children[0].Type != "code_block" {
		t.Fatal("legacy math must remain code")
	}
	allow := CreateStagedForTest()
	native, err := Parse(fixtureNamed(t, "math-fences").Markdown)
	allow()
	if err != nil {
		t.Fatal(err)
	}
	mixed := &Node{Type: "doc", Children: append(legacy.Children, native.Children...)}
	for name, version := range map[string]int{"read": n, "create": n + 1} {
		t.Run(name, func(t *testing.T) {
			restore, err := UseManifestForTest(manifestAsOf(t, version))
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			doc := crdt.New(crdt.WithClientID(18))
			fragment := doc.GetXmlFragment("prosemirror")
			seed := CreateStagedForTest()
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, mixed) })
			seed()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(mixed) {
				t.Fatalf("mixed read-back changed node kinds or source: %v", err)
			}
			markdown, err := Render(stored)
			if err != nil {
				t.Fatal(err)
			}
			replaced, _, err := ParseWritten(markdown, stored)
			if err != nil || !replaced.Equal(stored) {
				t.Fatalf("held replacement changed mixed node kinds or source: %v", err)
			}
			stored.Children[1].Children[0].Text += " Adjacent edit."
			stored.Children[2].Children[0].Text += "+z_2"
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, stored) })
			if err != nil {
				t.Fatal(err)
			}
			back, err = Read(fragment)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("mixed source edit changed storage: %v", err)
			}
			if back.Children[0].Type != "code_block" || MathSource(back.Children[0]) != "legacy \\$5 + $$$" {
				t.Fatal("legacy code was converted or changed")
			}
			back, err = ReadBack(back)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("edited mixed read-back changed source: %v", err)
			}
		})
	}
}

func TestMathHeldInlineSpellingReadBackKeepsGrammar(t *testing.T) {
	const source = `\alpha+\{x_1*y\}`
	for _, row := range []struct {
		name string
		text []*Node
	}{
		{"literal tilde text", []*Node{{Type: "text", Text: "~a~ "}}},
		{"strong beside prose", []*Node{
			{Type: "text", Text: "Which here?", Marks: []Mark{{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}}},
			{Type: "text", Text: "Careful. "},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			restoreNext, err := UseManifestForTest(manifestAsOf(t, 20))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreNext()
			formula := &Node{Type: "math_inline", Children: mathText(source)}
			want := &Node{Type: "doc", Children: []*Node{{
				Type: "paragraph", Children: append(row.text, formula),
			}}}
			EnsureBlockIDs(want)
			doc := crdt.New(crdt.WithClientID(19))
			fragment := doc.GetXmlFragment("prosemirror")
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil {
				t.Fatal(err)
			}
			restoreNext()
			restoreN, err := UseManifestForTest(manifestAsOf(t, 19))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreN()
			assertReads := func() {
				t.Helper()
				stored, err := Read(fragment)
				if err != nil || !stored.Equal(want) {
					t.Fatalf("N storage changed the source or tree: %v", err)
				}
				markdown, err := Render(stored)
				if err != nil {
					t.Fatal(err)
				}
				replaced, _, err := ParseWritten(markdown, stored)
				if err != nil || !replaced.Equal(want) {
					gotJSON, _ := json.Marshal(replaced)
					wantJSON, _ := json.Marshal(want)
					t.Fatalf("N rendering %q changed the source or tree: %v\n got: %s\nwant: %s", markdown, err, gotJSON, wantJSON)
				}
				back, err := ReadBack(stored)
				if err != nil || !back.Equal(want) || MathSource(back.Children[0].Children[len(row.text)]) != source {
					t.Fatalf("N read-back changed the source or tree after %q: %v", markdown, err)
				}
			}
			assertReads()
			row.text[len(row.text)-1].Text += "Adjacent edit. "
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil {
				t.Fatal(err)
			}
			assertReads()
		})
	}
}

// mathLookaheadTail is the paragraph after each lookahead body: a try from one of the body's
// openers that ran past its line would hide this formula.
const mathLookaheadTail = "\n\nValid $x_1$.\n"

// mathFailedLookaheadOpeners is the failed-lookahead body's largest size, 30,000 characters.
const mathFailedLookaheadOpeners = 10_000

// mathHeldGroupOpeners is each held-group body's largest size.
const mathHeldGroupOpeners = 50_000

// mathFailedLookahead is openers `$a ` tries, none of which closes on its line, then the tail.
func mathFailedLookahead(openers int) string {
	return strings.Repeat("$a ", openers) + mathLookaheadTail
}

// parseCreatingMath is Parse of markdown as a build that creates math reads it, as
// ParseRendered(markdown, true) is ParseRendering's. It asks this parse for the math reading
// rather than through CreateStagedForTest: a counted leaf's parent runs the leaf's operation beside
// the package's other tests, which that process-wide switch would reach.
func parseCreatingMath(markdown string) (*Node, error) {
	doc, err := parseMarkdown(blockReader.withMath(true, false), markdown, fromStart, dropLeadingMark, true, "", NewWriteBudget(), nil)
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(doc, mintBlockID)
	return doc, nil
}

// TestMathFailedInlineLookaheadGrowsLinearly counts the parse of `$a ` openers that close nowhere
// on their line (mathFailedLookaheadShapes): a try that walked the rest of the line from each
// opener would cost each one the line's length. At its largest size the openers stay text and
// the next paragraph's formula still reads.
func TestMathFailedInlineLookaheadGrowsLinearly(t *testing.T) {
	doc, err := parseCreatingMath(mathFailedLookahead(mathFailedLookaheadOpeners))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Children) != 2 || TextContent(doc.Children[0]) != strings.TrimSpace(strings.Repeat("$a ", mathFailedLookaheadOpeners)) ||
		MathSource(doc.Children[1].Children[1]) != "x_1" {
		t.Fatal("failed inline lookahead changed text or hid the next formula")
	}
	runLinearRow(t)
}

// mathFailedLookaheadShapes is TestMathFailedInlineLookaheadGrowsLinearly's one leaf. It replaces
// a timed row, so its targets are u/2 for the 3 characters of `$a ` (countedReading).
func mathFailedLookaheadShapes() []countedShape {
	// Go 1.27.3 reading.
	return []countedShape{mathLookaheadShape("failed inline math lookahead", "Parse", parseCreatingMath,
		mathFailedLookahead, mathFailedLookaheadOpeners,
		countedReading{past: 429, most: 433.944, scanMost: 3.012, pastMost: 1716, bytesPastMost: 68.31908571428572, targetC: 1.5, bytesTargetC: 1.5})}
}

// TestMathHeldGroupLookaheadGrowsLinearly counts the read of a line of `\text{` groups that each
// open a try (mathHeldGroupShapes): unclosed, nested and closed, and closed one after another. A
// try that indexed the line's held groups again from each opener, or walked again the groups an
// earlier try passed, would cost each opener the line's length.
func TestMathHeldGroupLookaheadGrowsLinearly(t *testing.T) {
	runLinearRow(t)
}

// mathHeldGroupShapes is TestMathHeldGroupLookaheadGrowsLinearly's leaves, one for each line.
// They replace timed rows, so their targets are u/2 for the characters one opener adds: 7 for
// `$\text{`, and 9 for `$\text{` and `a}` or for `$\text{a}` (countedReading).
func mathHeldGroupShapes() []countedShape {
	var shapes []countedShape
	// Go 1.27.3 readings.
	for _, row := range []struct {
		name    string
		line    func(int) string
		reading countedReading
	}{
		{"unclosed groups", func(openers int) string { return strings.Repeat(`$\text{`, openers) },
			countedReading{past: 481, most: 481.93504, scanMost: 7.0024, pastMost: 1924, bytesPastMost: 1714.8891428571428, targetC: 3.5, bytesTargetC: 3.5}},
		{"nested closed groups", func(openers int) string {
			return strings.Repeat(`$\text{`, openers) + strings.Repeat("a}", openers) + " $"
		}, countedReading{past: 875, most: 876.0344, scanMost: 9.00272, pastMost: 3500, bytesPastMost: 755.7924571428572, targetC: 4.5, bytesTargetC: 4.5}},
		{"separate closed groups", func(openers int) string { return strings.Repeat(`$\text{a}`, openers) },
			countedReading{past: 586.5, most: 587.43536, scanMost: 9.0024, pastMost: 2346, bytesPastMost: 1869.7925485714286, targetC: 4.5, bytesTargetC: 4.5}},
	} {
		shapes = append(shapes, mathLookaheadShape(row.name, "ParseRendering", readingMath,
			func(openers int) string { return row.line(openers) + mathLookaheadTail }, mathHeldGroupOpeners, row.reading))
	}
	return shapes
}

// readingMath is ParseRendering of markdown as a build that creates math reads it.
func readingMath(markdown string) (*Node, error) {
	return ParseRendered(markdown, true)
}

// mathLookaheadShape counts parse(body(n)), at openers/growthStep and openers openers. At each
// size the formula after the body must still read; the check reads the tree's fields in test code
// alone, so the count holds the parse only.
func mathLookaheadShape(shape, operation string, parse func(string) (*Node, error), body func(int) string, openers int, reading countedReading) countedShape {
	leaf := linearShape(shape, operation, "opener")
	leaf.reading = reading
	leaf.sizes = [2]int{openers / growthStep, openers}
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		markdown := body(size)
		return size, len(markdown), func() countedResult {
			doc, err := parse(markdown)
			if err != nil {
				t.Fatalf("%s at %d openers: %v", leaf.name, size, err)
			}
			last := doc.Children[len(doc.Children)-1]
			if len(last.Children) != 3 || last.Children[1].Type != "math_inline" ||
				len(last.Children[1].Children) != 1 || last.Children[1].Children[0].Text != "x_1" {
				t.Fatalf("%s at %d openers hid the next line's formula", leaf.name, size)
			}
			return countedResult{tree: doc}
		}
	}
	return leaf
}

// mathRepeatedComments is the repeated-comment source's largest size: 100,000 comments, 300,001
// characters.
const mathRepeatedComments = 100_000

// TestMathCanonicalSourceDropsRepeatedCommentsLinearly counts the canonical form of a letter then
// `%` comments, each followed by a letter on the next line (mathRepeatedCommentShapes). Each
// comment goes with its line ending and the letters meet with no space, since no control word
// stands before any of them. Reading whether one does from the lexer state kept as the source is
// written (withoutComments), and not by walking back over the text written before each comment,
// keeps the work linear in the comments.
func TestMathCanonicalSourceDropsRepeatedCommentsLinearly(t *testing.T) {
	runLinearRow(t)
}

// mathRepeatedCommentShapes is TestMathCanonicalSourceDropsRepeatedCommentsLinearly's one leaf. It
// replaces no row, so its targets are u/2 for the 3 characters of `%\nb` (countedReading). At each
// size the canonical form must be the letters alone.
func mathRepeatedCommentShapes() []countedShape {
	leaf := linearShape("a letter then comments each followed by a letter", "CanonicalInlineSource", "comment")
	leaf.sizes = [2]int{mathRepeatedComments / growthStep, mathRepeatedComments}
	// Go 1.27.3 reading.
	leaf.reading = countedReading{past: 22, most: 22.00392, pastMost: 88, bytesPastMost: 11.983725714285715, targetC: 1.5, bytesTargetC: 1.5}
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		source, want := "a"+strings.Repeat("%\nb", size), "a"+strings.Repeat("b", size)
		return size, len(source), func() countedResult {
			canonical := CanonicalInlineSource(source, false)
			if canonical != want {
				t.Fatalf("%s at %d comments: the canonical form is %d bytes, want the %d letters alone", leaf.name, size, len(canonical), len(want))
			}
			return countedResult{text: canonical, rendered: true}
		}
	}
	return []countedShape{leaf}
}

// mathUnclosedVerbSource is openers times `\verb*`, a CJK code point of its own and a line feed:
// 10 bytes each, so 8,000 openers make 80 KB.
func mathUnclosedVerbSource(openers int) string {
	var source strings.Builder
	source.Grow(openers * 10)
	for index := range openers {
		source.WriteString(`\verb*`)
		source.WriteRune(rune(0x4e00 + index))
		source.WriteByte('\n')
	}
	return source.String()
}

// mathUnclosedVerbCanonical is mathUnclosedVerbSource's canonical form, built without the code
// under test: the first seven verbs take the listed delimiters, and the rest take fallbacks from
// U+00A1 on (mathFallbackCandidate), the last verb the first, since each verb avoids the
// delimiters after it on its line.
func mathUnclosedVerbCanonical(openers int) string {
	var fallbacks []rune
	for char := rune(0xa1); len(fallbacks) < max(0, openers-len(verbDelimiters)); char++ {
		if mathFallbackCandidate(char) {
			fallbacks = append(fallbacks, char)
		}
	}
	var out strings.Builder
	for index := range openers {
		if index > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(`\verb*`)
		if index < len(verbDelimiters) {
			out.WriteByte(verbDelimiters[index])
		} else {
			out.WriteRune(fallbacks[openers-1-index])
		}
	}
	return out.String()
}

// TestMathCanonicalSourceUnclosedVerbsGrowLinearly counts the canonical form of `\verb*`, a CJK
// code point of its own and a line feed, many times over (mathUnclosedVerbShapes). Folding the
// line feeds leaves every verb unclosed on one line, so each verb's content is the rest of that
// line: reading the line's held delimiters once, from its end backwards, keeps the work linear.
func TestMathCanonicalSourceUnclosedVerbsGrowLinearly(t *testing.T) {
	runLinearRow(t)
}

// mathUnclosedVerbShapes is TestMathCanonicalSourceUnclosedVerbsGrowLinearly's one leaf, up to
// 8,000 verbs, 80 KB. It replaces no row, so its targets are u/2 for the 10 bytes of one verb
// (countedReading). At each size the canonical form must be mathUnclosedVerbCanonical's.
func mathUnclosedVerbShapes() []countedShape {
	leaf := linearShape("distinct CJK-delimited unclosed verbs", "CanonicalInlineSource", "verb")
	leaf.sizes = [2]int{1_000, 8_000}
	// Go 1.27.3 reading.
	leaf.reading = countedReading{past: 810.2342857142858, most: 809.46975, pastMost: 3240.937142857143, bytesPastMost: 7356.269714285714, targetC: 5, bytesTargetC: 5}
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		source, want := mathUnclosedVerbSource(size), mathUnclosedVerbCanonical(size)
		return size, len(source), func() countedResult {
			canonical := CanonicalInlineSource(source, false)
			if canonical != want {
				t.Fatalf("%d unclosed verbs: canonical bytes differ", size)
			}
			return countedResult{text: canonical, rendered: true}
		}
	}
	return []countedShape{leaf}
}

func TestMathMarksSurviveBothCRDTWriters(t *testing.T) {
	for _, fx := range mathFixtures(t) {
		if fx.Name != "math-marks" {
			continue
		}
		want, err := FromJSON(fx.PMJSON)
		if err != nil {
			t.Fatal(err)
		}
		doc := crdt.New(crdt.WithClientID(17))
		if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
			t.Fatal(err)
		}
		fragment := doc.GetXmlFragment("prosemirror")
		for step := range 3 {
			if step > 0 {
				Walk(want, func(node *Node) bool {
					if node.Type == "math_inline" {
						node.Marks = nil
						if step == 1 {
							node.Marks = []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/changed"), Title: Null[string]()}}}}
						}
					}
					return true
				})
				doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := Read(fragment)
			if err != nil || !got.Equal(want) {
				t.Fatalf("step %d: stored math marks differ: %v", step, err)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(want) {
				t.Fatalf("step %d: marked math does not read back: %v", step, err)
			}
			if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
				t.Fatalf("step %d: browser lost updated or removed math marks", step)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil || !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(doc, nil)) {
				t.Fatalf("step %d: unchanged math rewrote storage: %v", step, err)
			}
		}
		return
	}
	t.Fatal("shared marked math fixture missing")
}

func TestMathMarksKeepRequiredLinkSpellingAndRejectCode(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, markdown := range []string{
		"Link [$x$](https://example.com/a) end.\n",
		"Link [see $x$ now](https://example.com/a) end.\n",
		"**strong $y$**\n",
		"*emphasis $z$*\n",
		"~~strike $w$~~\n",
	} {
		doc, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := Render(doc)
		if err != nil || rendered != markdown {
			t.Fatalf("marked math %q rendered %q: %v", markdown, rendered, err)
		}
	}
	node := &Node{Type: "math_inline", Marks: []Mark{{Type: "inlineCode"}}, Children: mathText("x")}
	if err := node.Validate(); !errors.Is(err, ErrSchema) {
		t.Fatalf("inline code around math is not refused: %v", err)
	}
}

// A formula's closing `$` followed by a digit does not close it, so a text that starts with a
// digit right after a formula, no mark syntax between, writes that digit as a reference. Nothing
// else does: a document holding no math, with no test setting, keeps the bytes a build that reads
// no math writes, where a `$` right before such a text gives the digit no reference of its own.
func TestMathDigitRightAfterAFormulaIsWrittenAsAReference(t *testing.T) {
	strong := []Mark{{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}}
	address := []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/a$"), Title: Null[string]()}}}}
	text := func(value string, marks []Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(marks []Mark) *Node { return &Node{Type: "math_inline", Marks: marks, Children: mathText("x")} }
	paragraph := func(children ...*Node) *Node {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
		EnsureBlockIDs(doc)
		return doc
	}
	type row struct {
		name string
		tree *Node
		want string
	}
	writes := func(t *testing.T, rows []row) {
		t.Helper()
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				if rendered, err := Render(row.tree); err != nil || rendered != row.want {
					t.Fatalf("Render = %q, %v; want %q", rendered, err, row.want)
				}
				if back, err := ReadBack(row.tree); err != nil || !back.Equal(row.tree) {
					got, _ := back.JSON()
					t.Fatalf("%q reads back as %s, %v", row.want, got, err)
				}
			})
		}
	}
	t.Run("no test setting", func(t *testing.T) {
		writes(t, []row{
			// The reference here is the flanking rules': `**` after a `$` closes before no digit.
			{"a strong dollar before a digit", paragraph(text("a$", strong), text("1 b", nil)), "**a$**&#49; b\n"},
			{"an address ending in a dollar before a digit", paragraph(text("https://example.com/a$", address), text("1 b", nil)), "<https://example.com/a$>1 b\n"},
		})
	})
	restore := CreateStagedForTest()
	defer restore()
	t.Run("a build that creates math", func(t *testing.T) {
		writes(t, []row{
			{"a digit right after a formula", paragraph(formula(nil), text("1 b", nil)), "$x$&#49; b\n"},
			{"a digit right after a formula in the same mark", paragraph(formula(strong), text("1", strong)), "**$x$&#49;**\n"},
			{"a digit after a mark that opens after a formula", paragraph(formula(nil), text("1", strong)), "$x$**1**\n"},
		})
	})
}

// A run the writer writes again in another spelling (inlineWithEscapes) writes each formula of it
// as its source between dollars in every spelling it tries. Tildes before and after a formula make
// the run's first writing, `~q~ $x$ ~r~`, read back as another tree, so the writer writes the run
// again, and the writing it keeps reads back as the tree, the formula's source with it. A strong
// formula and a `.` before a letter are held too: written `a **$x$.**b`, the `**` stands between
// punctuation and a letter and closes no strong text. The attention plan (mathAttentionFlanks)
// already references that letter in the run's first writing, so that row asks no second spelling
// of the writer; it holds that the run is not written so, and that what it is written as reads
// back as the tree, the formula's source with it.
func TestMathARunWrittenAgainWritesItsFormulaAsItsSource(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	strong := []Mark{{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}}
	formula := func(marks []Mark) *Node { return &Node{Type: "math_inline", Marks: marks, Children: mathText("x")} }
	// Each row's lost is a writing of its run that does not read back as the tree, and why says why.
	for _, row := range []struct {
		name, lost, why string
		content         []*Node
	}{
		{
			name:    "a strong formula and a period before a letter",
			content: []*Node{{Type: "text", Text: "a "}, formula(strong), {Type: "text", Text: ".", Marks: strong}, {Type: "text", Text: "b"}},
			lost:    "a **$x$.**b\n",
			why:     "whose `**` closes nothing",
		},
		{
			name:    "tildes before and after a formula",
			content: []*Node{{Type: "text", Text: "~q~ "}, formula(nil), {Type: "text", Text: " ~r~"}},
			lost:    "~q~ $x$ ~r~\n",
			why:     "its first writing, which reads back as another tree",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.content}}}
			EnsureBlockIDs(tree)
			written, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if written == row.lost {
				t.Fatalf("the run is written %q, %s", written, row.why)
			}
			back, err := ReadBack(tree)
			if err != nil || !back.Equal(tree) {
				again, _ := Render(back)
				t.Fatalf("%q reads back as a tree written %q, %v", written, again, err)
			}
			if got := formulaSources(back, "math_inline"); !slices.Equal(got, []string{"x"}) {
				t.Fatalf("%q reads back the formulas %q, want %q", written, got, []string{"x"})
			}
		})
	}
}

// A text `<` whose tag the bytes written after it would close, through a formula's dollars, is
// written escaped (writeInlineRun's openers): unescaped, `a <i title="$x$"> b` reads as one tag
// whose attribute holds the dollars, and no formula. The `<` stands inside its line, where the
// escape of a line's first character (endLine) does not reach it. Escaped, the writing is Go's
// exact text and reads back as the tree, the formula's source with it.
func TestMathALessThanSignWhoseTagWouldHoldAFormulaIsWrittenEscaped(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: `a <i title="`},
		{Type: "math_inline", Children: mathText("x")},
		{Type: "text", Text: `"> b`},
	}}}}
	EnsureBlockIDs(tree)
	if written, err := Render(tree); err != nil || written != "a \\<i title=\"$x$\"> b\n" {
		t.Fatalf("the text is written %q, %v; want %q, its `<` escaped and the formula `$x$`", written, err, "a \\<i title=\"$x$\"> b\n")
	}
	back, err := ReadBack(tree)
	if err != nil || !back.Equal(tree) {
		again, _ := Render(back)
		t.Fatalf("the text reads back as a tree written %q, %v", again, err)
	}
	if got := formulaSources(back, "math_inline"); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("the text reads back the formulas %q, want %q", got, []string{"x"})
	}
}

// A replacement of one paragraph that holds an inline formula is inline content, as one of text
// and marks is: over a range inside a textblock, at a point inside one and over a range across two,
// it continues the text where it lands, and writes no paragraph of its own.
func TestSpliceWritesAnInlineFormulaIntoTheTextblockItLandsIn(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	parse := func(markdown string) *Node {
		t.Helper()
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	quoted := func(doc *Node, quote string) Range {
		t.Helper()
		r, err := FindQuote(doc, quote, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	inside := parse("Before $a$ after.\n")
	across := parse("a b c\n\nd e f\n")
	for _, row := range []struct {
		name, with, want string
		doc              *Node
		at               Range
	}{
		{"over a range inside a textblock", "see $y$ now", "Before $a$ see $y$ now.\n", inside, quoted(inside, "after")},
		{"at a point inside a textblock", "$y$", "Before $a$ $y$after.\n", inside, Range{From: quoted(inside, "after").From, To: quoted(inside, "after").From}},
		{"over a range across two textblocks", "$y$", "a $y$ f\n", across, Range{From: quoted(across, "b c").From, To: quoted(across, "d e").To}},
	} {
		t.Run(row.name, func(t *testing.T) {
			out, err := splice(row.doc, row.at, parse(row.with))
			if err != nil {
				t.Fatal(err)
			}
			if markdown, err := Render(out); err != nil || markdown != row.want {
				t.Fatalf("Splice wrote %q, %v; want %q", markdown, err, row.want)
			}
		})
	}
}

// The editor stores a mark that covers a whole inline formula on the formula, and the formula's
// source carries none: the mark covers the formula's whole span, one run whose text is its source.
// An anchor over text, a formula and more text reads as one span with one quote; one on the
// formula alone quotes its source; a range beside the formula inside the anchor is covered by it;
// and a table row whose only marked run is a formula names that formula's anchor.
func TestFindMarkReadsAnInlineFormulaAsOneRun(t *testing.T) {
	suggestion := Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some("s1"), Kind: Some("replace"), By: Some("user:alice")}}}
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(source string, marks ...Mark) *Node {
		return &Node{Type: "math_inline", Marks: marks, Children: mathText(source)}
	}
	ids := func(marks []Mark) []string {
		var named []string
		for _, mark := range marks {
			named = append(named, mark.Attrs.ID().Value())
		}
		slices.Sort(named)
		return named
	}
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				restore := CreateStagedForTest()
				defer restore()
			}
			// "Before " is 1..8, the formula 8..11 with its source at 9, " after" 11..17.
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				text("Before ", suggestion), formula("x", suggestion, comment), text(" after", suggestion), text("."),
			}}}}
			EnsureBlockIDs(doc)
			if err := doc.Validate(); err != nil {
				t.Fatal(err)
			}
			if r, quote, found := FindMark(doc, "proofSuggestion", "s1"); !found || r != (Range{From: 1, To: 17}) || quote != "Before x after" {
				t.Errorf("the suggestion over text, a formula and text reads %+v %q (found %t), want {1 17} %q", r, quote, found, "Before x after")
			}
			if spans := MarkSpans(doc, "proofSuggestion", "s1"); !slices.Equal(spans, []Range{{From: 1, To: 17}}) {
				t.Errorf("the suggestion's spans = %+v, want one span {1 17}", spans)
			}
			if r, quote, found := FindMark(doc, "proofComment", "c1"); !found || r != (Range{From: 8, To: 11}) || quote != "x" {
				t.Errorf("the comment on the formula alone reads %+v %q (found %t), want {8 11} %q", r, quote, found, "x")
			}
			want := []Marked{{MarkRef: MarkRef{Type: "proofSuggestion", ID: "s1"}, By: "user:alice"}, {MarkRef: MarkRef{Type: "proofComment", ID: "c1"}, By: "user:bob"}}
			if listed := ListMarks(doc); !slices.Equal(listed, want) {
				t.Errorf("ListMarks = %+v, want %+v", listed, want)
			}
			anchors := func(r Range) []Mark {
				covering, _ := MarksCovering(doc, r)
				return covering
			}
			if covering := ids(anchors(Range{From: 12, To: 15})); !slices.Equal(covering, []string{"s1"}) {
				t.Errorf("a range in the text after the formula is covered by %v, want the suggestion", covering)
			}
			if covering := ids(anchors(Range{From: 8, To: 11})); !slices.Equal(covering, []string{"c1", "s1"}) {
				t.Errorf("the formula's range is covered by %v, want the comment and the suggestion", covering)
			}
			if covering := ids(anchors(Range{From: 1, To: 17})); !slices.Equal(covering, []string{"s1"}) {
				t.Errorf("the whole span is covered by %v, want the suggestion", covering)
			}

			restore := CreateStagedForTest()
			table, err := Parse("| h |\n| --- |\n| $x$ |\n| y |\n")
			restore()
			if err != nil {
				t.Fatal(err)
			}
			cell := table.Children[0].Children[1].Children[0].Children[0]
			cell.Children[0].Marks = []Mark{comment}
			id := table.Children[0].ID()
			if marks, err := TableRowMarks(table, id, 1); err != nil || !slices.Equal(marks, []MarkRef{{Type: "proofComment", ID: "c1"}}) {
				t.Errorf("the row holding the commented formula names %+v, %v; want the comment", marks, err)
			}
		})
	}
}

// A mark written over a span that holds an inline formula's whole source goes on the formula, as
// the editor writes it, and reads back over the formula's whole span; Unmark takes it off again. A
// mark asked for over part of a formula's source, or in a display formula's source, is refused
// naming the formula, and writes nothing.
func TestMarkRangeOnAnInlineFormula(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			restore := CreateStagedForTest()
			doc, err := Parse("Before $a \\, b + x_1$ after.\n\n$$\nq_2 + y\n$$\n")
			if err != nil {
				restore()
				t.Fatal(err)
			}
			state := crdt.New()
			frag := state.GetXmlFragment("prosemirror")
			writeUpdate(t, state, frag, doc)
			restore()
			if build.creating {
				restore := CreateStagedForTest()
				defer restore()
			}
			mark := func(quote, id string) error {
				t.Helper()
				r, err := FindQuote(doc, quote, nil, nil)
				if err != nil {
					t.Fatalf("find %q: %v", quote, err)
				}
				state.Transact(func(txn *crdt.Transaction) {
					err = MarkRange(txn, frag, r, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:bob")}}})
				})
				return err
			}
			read := func() *Node {
				t.Helper()
				tree, err := Read(frag)
				if err != nil {
					t.Fatalf("read: %v", err)
				}
				return tree
			}
			// "Before " is 1..8, the formula 8..22 with its source at 9..21, " after" 22..28.
			for _, row := range []struct {
				quote, id string
				want      Range
			}{
				{"Before a \\, b + x_1 after", "c1", Range{From: 1, To: 28}},
				{"a \\, b + x_1", "c2", Range{From: 8, To: 22}},
				// Text before and the whole source, ending where the source ends: the formula whole,
				// as an edit over the same quote reads it (FormulaSourceReach).
				{"Before a \\, b + x_1", "c3", Range{From: 1, To: 22}},
			} {
				if err := mark(row.quote, row.id); err != nil {
					t.Fatalf("mark %q: %v", row.quote, err)
				}
				if r, quote, found := FindMark(read(), "proofComment", row.id); !found || r != row.want || quote != row.quote {
					t.Errorf("the comment marked over %q reads %+v %q (found %t), want %+v and that quote", row.quote, r, quote, found, row.want)
				}
			}
			for _, row := range []struct {
				quote, words, place string
			}{
				{"a \\, b", `inside the source of the inline formula "a \\, b + x_1"`, "the source of an inline formula"},
				{"q_2 + y", `in the source of the display formula "q_2 + y"`, "the source of a display formula"},
			} {
				err := mark(row.quote, "refused")
				var notAllowed *MarkNotAllowedError
				if !errors.As(err, &notAllowed) || !errors.Is(err, ErrMarkNotAllowed) || !strings.Contains(err.Error(), row.words) || notAllowed.Place() != row.place {
					t.Errorf("a comment over %q = %v, want ErrMarkNotAllowed saying %q in %q", row.quote, err, row.words, row.place)
				}
				if _, _, found := FindMark(read(), "proofComment", "refused"); found {
					t.Errorf("the refused comment over %q was written", row.quote)
				}
			}
			for _, id := range []string{"c1", "c2", "c3"} {
				state.Transact(func(txn *crdt.Transaction) { err = Unmark(txn, frag, "proofComment", id) })
				if err != nil {
					t.Fatalf("unmark %s: %v", id, err)
				}
				if _, _, found := FindMark(read(), "proofComment", id); found {
					t.Errorf("comment %s is still in the document after Unmark", id)
				}
			}
			if after := read(); !after.Equal(doc) {
				rendered, _ := Render(after)
				t.Errorf("after both comments were taken off the document reads %q, want it as it was", rendered)
			}
		})
	}
}

func TestMathEmptyInlineCanonicalizesStorage(t *testing.T) {
	allow := CreateStagedForTest()
	tree, err := Parse("Before $x_1$ after.\n")
	if err != nil {
		allow()
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(37))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, tree) })
	allow()
	if err != nil {
		t.Fatal(err)
	}
	paragraph := fragment.Children()[0].(*crdt.YXmlElement)
	formula := paragraph.Children()[1].(*crdt.YXmlElement)
	doc.Transact(func(txn *crdt.Transaction) { formula.Delete(txn, 0, 1) })
	got, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Children[0].Children) != 1 || TextContent(got) != "Before  after." {
		t.Fatalf("an erased browser formula was not dropped with its adjacent text joined: %+v", got)
	}
	back, err := ReadBack(got)
	if err != nil || !back.Equal(got) {
		t.Fatalf("erased browser formula does not read back: %v", err)
	}
	older, err := UseManifestForTest(manifestAsOf(t, 16))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Read(fragment)
	older()
	if !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("a build that does not know math read an empty stored math node: %v", err)
	}
	tree.Children[0].Children[1].Children = nil
	rendered, err := Render(tree)
	if err != nil || rendered != "Before  after.\n" {
		t.Fatalf("a tree write gave an erased inline formula a spelling: %q, %v", rendered, err)
	}
	if err := RefuseMisreadWrite(got, tree); err != nil {
		t.Fatalf("erasing a formula is refused instead of writing its adjacent prose: %v", err)
	}
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, tree) })
	if err != nil {
		t.Fatal(err)
	}
	paragraph = fragment.Children()[0].(*crdt.YXmlElement)
	if len(paragraph.Children()) != 1 {
		t.Fatal("a tree write retained the erased formula instead of one rich-text run")
	}
}

type mathReadingText struct {
	whole, inline, display, equation, fence string
}

func mathReadingCorpus(t *testing.T) mathReadingText {
	t.Helper()
	whole := fixtureNamed(t, "math-reading-walk").Markdown
	blocks := strings.Split(strings.TrimSuffix(whole, "\n"), "\n\n")
	if len(blocks) != 4 {
		t.Fatalf("math reading corpus has %d blocks, want four", len(blocks))
	}
	return mathReadingText{whole: whole, inline: blocks[0], display: blocks[1], equation: blocks[2], fence: blocks[3]}
}

func TestMathCutsReadOpenBlocksInTheBaseGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	walk := mathReadingCorpus(t)
	display, equation, fence := walk.display, walk.equation, walk.fence
	inline := walk.inline[strings.IndexByte(walk.inline, '$') : strings.LastIndexByte(walk.inline, '$')+1]
	displaySource, equationSource, fenceSource := strings.Split(display, "\n")[1], strings.Split(equation, "\n")[1], strings.Split(fence, "\n")[1]
	displayAt, equationAt, fenceAt := strings.IndexByte(display, '\n')+1, strings.IndexByte(equation, '\n')+1, strings.IndexByte(fence, '\n')+1
	for _, row := range []struct {
		name, markdown, firstType string
		// unlabelled is whether the ordinary tree's code block is the math fence the cut leaves
		// open, which the cut answers with no language.
		unlabelled bool
	}{
		{"inbox-thread-title: a display opener alone is text", display[:displayAt-1], "paragraph", false},
		{"inbox-thread-title: an equation opener alone is text", equation[:equationAt-1], "paragraph", false},
		{"inbox-thread-title: a math fence opener alone is empty code with no language", fence[:fenceAt-1], "code_block", true},
		{"referenced-by-excerpt: a cut through display source is ordinary markdown", display[:displayAt+len(displaySource)/2], "paragraph", false},
		{"referenced-by-excerpt: a cut through equation source is ordinary markdown", equation[:equationAt+len(equationSource)/2], "paragraph", false},
		{"referenced-by-excerpt: a cut through fenced source is code with no language", fence[:fenceAt+len(fenceSource)/2], "code_block", true},
		{"search-result: a window starting in display source leaves its closer as text", display[displayAt:], "paragraph", false},
		{"search-result: a window starting in equation source leaves its closer as text", equation[equationAt:], "paragraph", false},
		{"search-result: a window starting in fenced source leaves its closer as empty code", fence[fenceAt:], "paragraph", false},
		{"referenced-by-excerpt: dollars inside an open display source stay ordinary text", display[:displayAt] + inline, "paragraph", false},
		{"referenced-by-excerpt: dollars inside an open equation source stay ordinary text", equation[:equationAt] + inline, "paragraph", false},
		{"referenced-by-excerpt: a container can end a formula before the text ends", "> " + strings.ReplaceAll(display[:displayAt+len(displaySource)/2], "\n", "\n> ") + "\n\nAfter.", "blockquote", false},
		{"referenced-by-excerpt: a container can end an equation before the text ends", "> " + strings.ReplaceAll(equation[:equationAt+len(equationSource)/2], "\n", "\n> ") + "\n\nAfter.", "blockquote", false},
		{"referenced-by-excerpt: a container can end a math fence before the text ends", "> " + strings.ReplaceAll(fence[:fenceAt+len(fenceSource)/2], "\n", "\n> ") + "\n\nAfter.", "blockquote", true},
		{"referenced-by-excerpt: a math fence inside an open display source is code with no language", display[:displayAt] + fence, "paragraph", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, mode := range []DisplayMode{DisplayLatest, DisplayBody, DisplayVersion} {
				for _, ending := range []string{"\n", "\r\n", "\r"} {
					markdown := strings.ReplaceAll(row.markdown, "\n", ending)
					base := DisplayRenderingGrammar(false).ReadForDisplay(markdown, mode)
					want := DisplayRenderingGrammar(false).ReadForDisplay(markdown, mode)
					if row.unlabelled && unlabelledMathFences(want) == 0 {
						t.Fatalf("the ordinary tree of %q holds no math-language code", markdown)
					}
					got := DisplayGrammarNow().Cut().ReadForDisplay(markdown, mode)
					if !got.Equal(want) || base.Children[0].Type != row.firstType || holdsMath(got) {
						actual, _ := got.JSON()
						expected, _ := want.JSON()
						t.Fatalf("cut %q tree = %s, want %s beginning with %s", markdown, actual, expected, row.firstType)
					}
				}
			}
		})
	}
}

func TestMathCutsKeepWholeFormulasBesideAnOpenBlock(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	walk := mathReadingCorpus(t)
	line := walk.inline
	inline := line[strings.IndexByte(line, '$')+1 : strings.LastIndexByte(line, '$')]
	displayLines, equationLines, fenceLines := strings.Split(walk.display, "\n"), strings.Split(walk.equation, "\n"), strings.Split(walk.fence, "\n")
	endings := []string{""}
	for _, block := range []string{walk.display, walk.equation, walk.fence} {
		lines := strings.Split(block, "\n")
		endings = append(endings, lines[0], block[:strings.IndexByte(block, '\n')+1+len(lines[1])/2])
	}
	for index, ending := range endings {
		t.Run(fmt.Sprintf("referenced-by-excerpt: whole formulas survive before cut %d", index), func(t *testing.T) {
			tree := DisplayGrammarNow().Cut().ReadForDisplay(walk.whole+"\n"+ending, DisplayBody)
			var formulas []string
			Walk(tree, func(node *Node) bool {
				if node.Type == "math_inline" || node.Type == "math_block" {
					formulas = append(formulas, node.Type+" "+MathSource(node))
				}
				return true
			})
			want := []string{"math_inline " + inline, "math_block " + displayLines[1], "math_block " + equationLines[1], "math_block " + fenceLines[1]}
			if !slices.Equal(formulas, want) {
				got, _ := tree.JSON()
				t.Fatalf("formulas = %q, want %q: %s", formulas, want, got)
			}
		})
	}
}

func TestMathRenderingCutsKeepTheirStoredGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	walk := mathReadingCorpus(t)
	displayAt, equationAt, fenceAt := strings.IndexByte(walk.display, '\n')+1, strings.IndexByte(walk.equation, '\n')+1, strings.IndexByte(walk.fence, '\n')+1
	for _, build := range mathBuilds {
		func() {
			if build.creating {
				defer CreateStagedForTest()()
			}
			for _, row := range []struct {
				name, markdown, typ string
				math                bool
				// language is the code block's language, empty where it has none, and unlabelled
				// whether a creating build answers it with none, as a fence the cut leaves open.
				language   string
				unlabelled bool
			}{
				{"open display", walk.display[:displayAt+3], "paragraph", true, "", false},
				{"whole display", walk.display, "math_block", true, "", false},
				{"base display", walk.display, "paragraph", false, "", false},
				{"open equation", walk.equation[:equationAt+3], "paragraph", true, "", false},
				{"whole equation", walk.equation, "math_block", true, "", false},
				{"base equation", walk.equation, "paragraph", false, "", false},
				{"whole math-language code", walk.fence, "code_block", true, "math", false},
				{"open math-language code", walk.fence[:fenceAt+3], "code_block", true, "math", true},
				{"base open math-language code", walk.fence[:fenceAt+3], "code_block", false, "math", true},
			} {
				t.Run("referenced-by-excerpt: rendering "+row.name+" on a "+build.name, func(t *testing.T) {
					tree := DisplayRenderingGrammar(row.math).Cut().ReadForDisplay(row.markdown, DisplayVersion)
					if len(tree.Children) != 1 || tree.Children[0].Type != row.typ {
						got, _ := tree.JSON()
						t.Fatalf("stamped cut = %s, want one %s", got, row.typ)
					}
					language := row.language
					if build.creating && row.unlabelled {
						language = ""
					}
					if code, ok := tree.Children[0].Attrs.Core.(CodeBlockAttrs); ok && code.Language.Or("") != language {
						got, _ := tree.JSON()
						t.Fatalf("stamped cut = %s, want the language %q", got, language)
					}
				})
			}
		}()
	}
}

// unlabelledMathFences takes the language off each code block of tree whose language is math, as
// a cut read answers a math-language fence it leaves open, and answers how many it took it off.
func unlabelledMathFences(tree *Node) int {
	taken := 0
	Walk(tree, func(node *Node) bool {
		if code, ok := node.Attrs.Core.(CodeBlockAttrs); ok && code.Language.Or("") == "math" {
			node.Attrs.Core = CodeBlockAttrs{Language: Null[string]()}
			taken++
		}
		return true
	})
	return taken
}

// mathSources is the source of each formula tree draws, in order.
func mathSources(tree *Node) []string {
	var sources []string
	Walk(tree, func(node *Node) bool {
		if node.Type == "math_inline" || node.Type == "math_block" {
			sources = append(sources, MathSource(node))
		}
		return true
	})
	return sources
}

// mathDollarTryLines is each paragraph of the corpus entry math-dollar-tries.md that is one line:
// the dollar tries Pandoc's rule makes on a line, each read alone.
func mathDollarTryLines(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/corpus/math-dollar-tries.md")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, block := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n\n") {
		if !strings.Contains(block, "\n") {
			lines = append(lines, block)
		}
	}
	return lines
}

// TestMathCutsDrawOnlyInlineFormulasTheirUncutLineDraws cuts the walk's line and each one-line
// dollar try of the corpus after each of its bytes, bare and with the ellipsis a first line ends
// in, and reads each cut as text with no stamp on a creating build and as a math-stamped rendering
// on an ordinary build: every cut read that reads math keeps the rule. What the cut draws is a
// leading run of the formulas the uncut line draws: a try the cut can still change, whose closer
// would lie past the cut or whose held text group the cut leaves open, leaves the rest of its line
// as text. So no cut of a line that is one formula, its source holding other dollars, draws a
// formula from inside that source, and each reads as the ordinary tree. A cut that ends at a dollar
// the uncut line follows with a digit is left out: the cut cannot tell that dollar from one that
// ends its text, which closes a formula.
func TestMathCutsDrawOnlyInlineFormulasTheirUncutLineDraws(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	walk := mathReadingCorpus(t)
	lines := append([]string{walk.inline}, mathDollarTryLines(t)...)
	for _, reading := range []struct {
		name     string
		creating bool
		grammar  func() DisplayGrammar
	}{
		{"text with no stamp on a creating build", true, DisplayGrammarNow},
		{"math-stamped rendering on an ordinary build", false, func() DisplayGrammar { return DisplayRenderingGrammar(true) }},
	} {
		func() {
			if reading.creating {
				defer CreateStagedForTest()()
			}
			grammar := reading.grammar()
			nested := 0
			for index, line := range lines {
				uncut := mathSources(grammar.ReadForDisplay(line, DisplayBody))
				whole := slices.Equal(uncut, []string{line[1 : len(line)-1]})
				if whole && strings.Contains(uncut[0], "$") {
					nested++
				}
				t.Run(fmt.Sprintf("inbox-thread-title: %s, corpus line %d cut after each byte", reading.name, index), func(t *testing.T) {
					for end := 1; end <= len(line); end++ {
						if end < len(line) && line[end-1] == '$' && line[end] >= '0' && line[end] <= '9' {
							continue
						}
						for _, ellipsis := range []string{"", "…"} {
							cut := line[:end] + ellipsis
							tree := grammar.Cut().ReadForDisplay(cut, DisplayBody)
							got := mathSources(tree)
							if len(got) > len(uncut) || !slices.Equal(got, uncut[:len(got)]) {
								t.Fatalf("cut %q draws %q, not a leading run of %q, which its uncut line draws", cut, got, uncut)
							}
							ordinary := DisplayRenderingGrammar(false).ReadForDisplay(cut, DisplayBody)
							if whole && end < len(line) && !tree.Equal(ordinary) {
								actual, _ := tree.JSON()
								want, _ := ordinary.JSON()
								t.Fatalf("cut %q of one formula = %s, want the ordinary tree %s", cut, actual, want)
							}
							closed := whole && end == len(line) || index == 0 && end > strings.LastIndexByte(line, '$')
							if closed && !slices.Equal(got, uncut) {
								t.Fatalf("cut %q holds its formulas whole and draws %q, want %q", cut, got, uncut)
							}
						}
					}
				})
			}
			if nested == 0 {
				t.Fatal("the corpus holds no line that is one formula whose source holds dollars")
			}
		}()
	}
}
