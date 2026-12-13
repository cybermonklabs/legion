package docs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestApplyOperationReplacesDisplayMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	restore := pmdoc.CreateStagedForTest()
	tree, err := parseInput("Before.\n\n$$\nx_1 + \\text{CORE-1}\n$$\n\nAfter.\n")
	restore()
	if err != nil {
		t.Fatal(err)
	}
	const replacement = `\frac{a_b}{c*d} + \$5`
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: `\text{CORE-1}`, With: replacement})
	if err != nil {
		t.Fatal(err)
	}
	formula := next.Children[1]
	if formula.Type != "math_block" || pmdoc.TextContent(formula) != "x_1 + "+replacement {
		t.Fatalf("replace changed formula source: %#v", formula)
	}
	back, err := pmdoc.ReadBack(next)
	if err != nil || !back.Equal(next) {
		t.Fatalf("formula edit did not read back: %v", err)
	}
}

// An insert written into a live document on a build that creates math keeps every byte of the
// body of each display formula it writes, a CR LF and a lone carriage return among them, and
// writes each other line ending as a line feed, at the top level and in a quote: the document
// holds each formula with the source the inserted bytes read as, and reads back as itself.
func TestAnInsertKeepsEachCarriageReturnOfItsDisplayFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	tree, err := parseInput("Before.\n")
	if err != nil {
		t.Fatal(err)
	}
	const inserted = "$$\r\na\r\nb\rc\n$$\r\n\r\n> $$\r\n> d\r\n> e\r> f\r\n> $$\r\n"
	next, err := applyAlone(tree, model.EditOp{Op: "insert", After: "end", Markdown: inserted})
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	pmdoc.Walk(next, func(node *pmdoc.Node) bool {
		if node.Type == "math_block" {
			sources = append(sources, pmdoc.MathSource(node))
		}
		return true
	})
	if want := []string{"a\r\nb\rc", "d\r\ne\rf\r"}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("inserting %q writes the display sources %q, want %q", inserted, sources, want)
	}
	if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
		rendered, _ := pmdoc.Render(next)
		t.Fatalf("the insert does not read back from %q: %v", rendered, err)
	}
}

// A replace inside a display formula writes its with as the formula's source, every byte as sent:
// a CR LF and a lone carriage return there are bytes of the source, which the formula keeps, the
// rendering stores, and a read of that stored rendering gives back. A replace inside code writes
// its with with line feeds alone, as code text has always been written.
func TestAReplaceInsideADisplayFormulaKeepsTheCarriageReturnsOfItsWith(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	restore := pmdoc.CreateStagedForTest()
	tree, err := parseInput("Before.\n\n$$\nx_1 + \\text{CORE-1}\n$$\n\n```\ncode CORE-2\n```\n")
	restore()
	if err != nil {
		t.Fatal(err)
	}
	const with = "a\r\nb\rc"
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: `\text{CORE-1}`, With: with})
	if err != nil {
		t.Fatal(err)
	}
	const source = "x_1 + " + with
	if formula := next.Children[1]; formula.Type != "math_block" || pmdoc.MathSource(formula) != source {
		t.Fatalf("the replace writes the formula %#v, want the source %q", formula, source)
	}
	rendered, err := pmdoc.Render(next)
	if err != nil {
		t.Fatal(err)
	}
	if want := "$$\n" + source + "\n$$\n"; !strings.Contains(rendered, want) {
		t.Fatalf("the document is stored as %q, which does not hold the formula's bytes %q", rendered, want)
	}
	stamp := pmdoc.MathRendererVersion
	lineFed, err := pmdoc.RenderingLineFeeds(rendered, pmdoc.StampReadsMath(&stamp))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pmdoc.ParseStoredRendering(lineFed, &stamp)
	if err != nil {
		t.Fatal(err)
	}
	if formula := stored.Children[1]; formula.Type != "math_block" || pmdoc.MathSource(formula) != source {
		t.Fatalf("the stored rendering %q reads back the formula %#v, want the source %q", rendered, formula, source)
	}
	if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
		t.Fatalf("the replace does not read back from %q: %v", rendered, err)
	}
	coded, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "CORE-2", With: with})
	if err != nil {
		t.Fatal(err)
	}
	if code := coded.Children[2]; code.Type != "code_block" || pmdoc.TextContent(code) != "code a\nb\nc" {
		t.Fatalf("the replace writes the code %#v, want the text %q", code, "code a\nb\nc")
	}
}

// inlineMathDocument holds three inline formulas: one between plain text, one inside a link and
// one inside strong text, each source written once in it.
const inlineMathDocument = "Before $a \\, b + x_1$ after.\n\nSee [the $u_1$ sum](https://example.com/a) and **bold $v^2$ text** here.\n"

// parseInlineMathDocument is inlineMathDocument's tree, read as a build that creates math reads it.
func parseInlineMathDocument(t *testing.T) *pmdoc.Node {
	t.Helper()
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	tree, err := parseInput(inlineMathDocument)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// inlineMathDocumentWith is inlineMathDocument's tree with the formula whose source is source
// holding written in its place, and nothing else changed: the formula's marks and the text on each
// side stay. An empty written leaves no formula there, as a read of the document's rendering gives
// it: the formula is taken out, and the text on each side of it joined where both carry the same
// marks.
func inlineMathDocumentWith(t *testing.T, source, written string) *pmdoc.Node {
	t.Helper()
	tree := parseInlineMathDocument(t)
	var edit func(parent *pmdoc.Node) bool
	edit = func(parent *pmdoc.Node) bool {
		for index, child := range parent.Children {
			if child.Type != "math_inline" || pmdoc.TextContent(child) != source {
				if edit(child) {
					return true
				}
				continue
			}
			if written != "" {
				child.Children = []*pmdoc.Node{{Type: "text", Text: written}}
				return true
			}
			children := append(parent.Children[:index:index], parent.Children[index+1:]...)
			if before, after := index-1, index; before >= 0 && after < len(children) &&
				children[before].Type == "text" && children[after].Type == "text" &&
				reflect.DeepEqual(children[before].Marks, children[after].Marks) {
				joined := *children[before]
				joined.Text += children[after].Text
				children = append(append(children[:before:before], &joined), children[after+1:]...)
			}
			parent.Children = children
			return true
		}
		return false
	}
	if !edit(tree) {
		t.Fatalf("inlineMathDocument holds no formula whose source is %q", source)
	}
	return tree
}

// formulaSourceEdit is an edit of inlineMathDocument after which the formula whose source is
// source holds written.
type formulaSourceEdit struct {
	name            string
	op              model.EditOp
	source, written string
}

// runFormulaSourceEdits runs each edit over inlineMathDocument on a build that may only read math
// and on one that creates it, and requires the result to change that formula's source alone, or
// to leave no formula where the edit empties it, to read back as itself, and to leave the tree it
// started from as it was.
func runFormulaSourceEdits(t *testing.T, edits []formulaSourceEdit) {
	t.Helper()
	for _, build := range []struct {
		name     string
		creating bool
	}{{"reading build", false}, {"creating build", true}} {
		for _, edit := range edits {
			t.Run(build.name+"/"+edit.name, func(t *testing.T) {
				tree := parseInlineMathDocument(t)
				if build.creating {
					restore := pmdoc.CreateStagedForTest()
					defer restore()
				}
				next, err := applyAlone(tree, edit.op)
				if err != nil {
					t.Fatalf("%s %q: %v", edit.op.Op, edit.op.Find, err)
				}
				if want := inlineMathDocumentWith(t, edit.source, edit.written); !next.Equal(want) {
					got, _ := next.JSON()
					wanted, _ := want.JSON()
					t.Fatalf("%s %q wrote\n%s\nwant only the formula %q changed to %q:\n%s", edit.op.Op, edit.op.Find, got, edit.source, edit.written, wanted)
				}
				if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
					rendered, _ := pmdoc.Render(next)
					t.Fatalf("the edit does not read back from %q: %v", rendered, err)
				}
				if !tree.Equal(parseInlineMathDocument(t)) {
					t.Fatal("the edit changed the tree it started from")
				}
			})
		}
	}
}

// requireFormulaRefusal requires err to refuse field with a reason naming source as the formula.
func requireFormulaRefusal(t *testing.T, err error, field, source string) {
	t.Helper()
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || invalid.Field != field || !strings.Contains(invalid.Reason, fmt.Sprintf("inline formula %q", source)) {
		t.Fatalf("err = %v, want field %q refused naming the inline formula %q", err, field, source)
	}
}

// A find inside an inline formula's source matches the formula's own text, which it holds
// literally, as a display formula holds its own: the replace writes `with` into the source as it
// was sent, never read as markdown, on a build that may only read math as on one that creates it,
// and the formula keeps the link or strong mark around it. A source the dollars cannot hold as
// written is stored in its canonical form (pmdoc.CanonicalInlineSource), which reads back as
// itself, a line feed as a space and, in a table cell, a `|` after an odd run of backslashes as
// `\Vert`. A find that takes in part of a source and text outside it, or reaches from one formula
// into another, is refused naming the formula.
func TestApplyOperationReplacesInlineMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	const whole = `a \, b + x_1`
	runFormulaSourceEdits(t, []formulaSourceEdit{
		{"a part of the source", model.EditOp{Op: "replace", Find: `a \, b`, With: "q"}, whole, "q + x_1"},
		{"the whole source with plain text", model.EditOp{Op: "replace", Find: whole, With: "q"}, whole, "q"},
		{"the whole source with another spacing command", model.EditOp{Op: "replace", Find: whole, With: `a \; b`}, whole, `a \; b`},
		{"the whole source with escaped braces", model.EditOp{Op: "replace", Find: whole, With: `\{y\}`}, whole, `\{y\}`},
		{"the whole source with asterisks", model.EditOp{Op: "replace", Find: whole, With: `x*y*z`}, whole, `x*y*z`},
		{"a formula in a link", model.EditOp{Op: "replace", Find: "u_1", With: `\{y\}`}, "u_1", `\{y\}`},
		{"a formula in strong text", model.EditOp{Op: "replace", Find: "v^2", With: `x*y*z`}, "v^2", `x*y*z`},
		// Each source below the dollars cannot hold as written is stored in its canonical form.
		{"the whole source with a space before it", model.EditOp{Op: "replace", Find: whole, With: " q"}, whole, "q"},
		{"the whole source with a dollar no backslash escapes", model.EditOp{Op: "replace", Find: whole, With: "p$q"}, whole, `p\$q`},
		{"the end of a source with a backslash that escapes nothing", model.EditOp{Op: "replace", Find: "x_1", With: `x\`}, whole, `a \, b + x`},
		{"the whole source with whitespace alone", model.EditOp{Op: "replace", Find: whole, With: " "}, whole, ""},
		{"the whole source with a line feed", model.EditOp{Op: "replace", Find: whole, With: "q\nr"}, whole, "q r"},
	})
	for _, refused := range []struct {
		name, find, with, field, formula string
	}{
		{"the end of a source and text after it", "x_1 after", "q", "find", whole},
		{"text before a source and its start", "Before a", "q", "find", whole},
		{"part of one formula's source into another's", "_1 sum and bold v", "q", "find", "u_1"},
		// A quote holding u_1's whole source holds that formula; it still takes part of v^2's.
		{"one formula whole into part of another's source", "u_1 sum and bold v", "q", "find", "v^2"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			tree := parseInlineMathDocument(t)
			_, err := applyAlone(tree, model.EditOp{Op: "replace", Find: refused.find, With: refused.with})
			requireFormulaRefusal(t, err, refused.field, refused.formula)
			if refused.field == "find" && !strings.Contains(err.Error(), "wholly inside that formula's source, or wholly outside the formula") {
				t.Fatalf("the refusal %q does not say to find text wholly inside the source or wholly outside the formula", err)
			}
		})
	}
	t.Run("a source in a table cell", func(t *testing.T) {
		restore := pmdoc.CreateStagedForTest()
		defer restore()
		tree, err := parseInput("| h |\n| --- |\n| Before $q_1$ after |\n")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct{ with, stored string }{{`p\|q`, `p\Vert q`}, {"|x|", "|x|"}, {`a\\|b`, `a\\|b`}} {
			next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "q_1", With: row.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", row.with, err)
			}
			var stored []string
			pmdoc.Walk(next, func(node *pmdoc.Node) bool {
				if node.Type == "math_inline" {
					stored = append(stored, pmdoc.TextContent(node))
				}
				return true
			})
			if len(stored) != 1 || stored[0] != row.stored {
				t.Fatalf("replace with %q stored the sources %q, want %q", row.with, stored, row.stored)
			}
			if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
				rendered, _ := pmdoc.Render(next)
				t.Fatalf("the cell does not read back from %q: %v", rendered, err)
			}
		}
	})
}

// A delete's quote inside an inline formula's source takes that text out of the source alone,
// and one that takes the whole source leaves no formula there, the text on each side meeting. A
// quote that takes in part of a source and text outside it is refused naming the formula.
func TestApplyOperationDeletesInlineMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	const whole = `a \, b + x_1`
	runFormulaSourceEdits(t, []formulaSourceEdit{
		{"a part of the source", model.EditOp{Op: "delete", Find: `\, `}, whole, "a b + x_1"},
		{"a part of a formula in strong text", model.EditOp{Op: "delete", Find: "^2"}, "v^2", "v"},
		{"the whole source", model.EditOp{Op: "delete", Find: whole}, whole, ""},
	})
	t.Run("the whole source is written as no formula", func(t *testing.T) {
		next, err := applyAlone(parseInlineMathDocument(t), model.EditOp{Op: "delete", Find: whole})
		if err != nil {
			t.Fatal(err)
		}
		const want = "Before  after.\n\nSee [the $u_1$ sum](https://example.com/a) and **bold $v^2$ text** here.\n"
		if rendered, err := pmdoc.Render(next); err != nil || rendered != want {
			t.Fatalf("Render = %q, %v; want %q", rendered, err, want)
		}
	})
	t.Run("the end of a source and text after it", func(t *testing.T) {
		_, err := applyAlone(parseInlineMathDocument(t), model.EditOp{Op: "delete", Find: "x_1 after"})
		requireFormulaRefusal(t, err, "find", whole)
	})
}

// A `with` of one paragraph that holds an inline formula continues the textblock the match sits
// in, as one of text and marks does: a formula inside a link or a strong mark included, its edge
// whitespace kept, and in a heading or a table cell, which hold no block of their own, too. A build
// that may only read math reads `$y$` as a formula in a document that already holds math, since
// the write then makes no element the document does not hold, and as text in one that holds none,
// where a formula would be one; a build that creates math reads a formula in both.
func TestApplyOperationReplaceWithAnInlineFormulaContinuesTheTextblock(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	// parse is markdown's tree as a build reads it that reads math or does not.
	parse := func(t *testing.T, markdown string, readsMath bool) *pmdoc.Node {
		t.Helper()
		if readsMath {
			restore := pmdoc.CreateStagedForTest()
			defer restore()
		}
		tree, err := parseInput(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	for _, build := range []struct {
		name     string
		creating bool
	}{{"reading build", false}, {"creating build", true}} {
		// Each document holds `after` between before and rest.
		for _, document := range []struct {
			name, before, rest string
			holdsMath          bool
		}{
			{"a paragraph holding math", "Before $a \\, b + x_1$ ", ".\n", true},
			{"a paragraph holding no math", "Before plain ", ".\n", false},
			{"a heading holding math", "# Before $a \\, b + x_1$ ", "\n", true},
			{"a table cell holding math", "| h |\n| --- |\n| Before $a \\, b + x_1$ ", " |\n", true},
		} {
			for _, with := range []struct{ name, with string }{
				{"a formula", "$y$"},
				{"text around a formula", "see $y$ now"},
				{"a formula in a link", "[$y$](https://example.com/b)"},
				{"a formula in a strong mark", "**b $y$**"},
				{"a space before a formula", " $y$"},
			} {
				t.Run(build.name+"/"+document.name+"/"+with.name, func(t *testing.T) {
					tree := parse(t, document.before+"after"+document.rest, true)
					readsMath := build.creating || document.holdsMath
					want := parse(t, document.before+with.with+document.rest, readsMath)
					if build.creating {
						restore := pmdoc.CreateStagedForTest()
						defer restore()
					}
					next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "after", With: with.with})
					if err != nil {
						t.Fatalf("replace with %q: %v", with.with, err)
					}
					if !next.Equal(want) {
						got, _ := next.JSON()
						wanted, _ := want.JSON()
						t.Fatalf("replace with %q wrote\n%s\nwant one paragraph, the formula read as math %t:\n%s", with.with, got, readsMath, wanted)
					}
					if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
						rendered, _ := pmdoc.Render(next)
						t.Fatalf("the replace does not read back from %q: %v", rendered, err)
					}
				})
			}
		}
	}
}

// A formula written inside an inline code span stands beside the code, not inside it: inline code
// cannot hold a formula (pmdoc.AddSpanMarks), so the code span stops at the formula and goes on
// after it, the formula's source carries no mark, and a bold or link span around the match still
// covers the formula. The document holds math, so its build reads the formula.
func TestApplyOperationReplaceWithAFormulaInsideInlineCodeLeavesTheFormulaOutOfTheCode(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	parse := func(t *testing.T, markdown string) *pmdoc.Node {
		t.Helper()
		restore := pmdoc.CreateStagedForTest()
		defer restore()
		tree, err := parseInput(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	for _, row := range []struct{ document, with, want string }{
		{"Before $x_1$ `code after` rest.\n", "$y$", "Before $x_1$ `code `$y$ rest.\n"},
		{"Before $x_1$ `code after` rest.\n", "see $y$ now", "Before $x_1$ `code see `$y$` now` rest.\n"},
		{"Before $x_1$ **bold after** rest.\n", "$y$", "Before $x_1$ **bold $y$** rest.\n"},
		{"Before $x_1$ [link after](https://a.example/1) rest.\n", "$y$", "Before $x_1$ [link $y$](https://a.example/1) rest.\n"},
	} {
		t.Run(row.document+"/"+row.with, func(t *testing.T) {
			next, err := applyAlone(parse(t, row.document), model.EditOp{Op: "replace", Find: "after", With: row.with})
			if err != nil {
				t.Fatalf("replace with %q: %v", row.with, err)
			}
			if want := parse(t, row.want); !next.Equal(want) {
				got, _ := next.JSON()
				wanted, _ := want.JSON()
				t.Fatalf("replace with %q wrote\n%s\nwant\n%s", row.with, got, wanted)
			}
			if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
				rendered, _ := pmdoc.Render(next)
				t.Fatalf("the replace does not read back from %q: %v", rendered, err)
			}
		})
	}
}

// A find that spells a whole link and a whole bold span, each holding an inline formula, spells
// their markup over the formulas too (the formulas carry the marks), so it crosses no span: the
// replace rewrites the link's URL, and then drops both marks, as math-source.e2e.ts's CLI edits
// do. A find that cuts a span's edge without spelling it is still refused.
func TestApplyOperationReplaceSpellingAWholeLinkAndBoldSpanAroundFormulas(t *testing.T) {
	// Not parallel: the build creates math (pmdoc's process-wide policy), as the staged server
	// does, so a find's `$` pairs read as formulas.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	parse := func(t *testing.T, markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := parseInput(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	const linked = "[see $x_{linked}+1$ now](https://example.com/a) and **strong $y_{bold}$**."
	const updated = "[see $x_{linked}+1$ now](https://example.com/updated) and **strong $y_{bold}$**."
	const unmarked = "see $x_{linked}+1$ now and strong $y_{bold}$."
	tree := parse(t, "Before.\n\n"+linked+"\n")
	for _, step := range []struct{ find, with string }{{linked, updated}, {updated, unmarked}} {
		next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: step.find, With: step.with})
		if err != nil {
			t.Fatalf("replace %q with %q: %v", step.find, step.with, err)
		}
		if want := parse(t, "Before.\n\n"+step.with+"\n"); !next.Equal(want) {
			got, _ := next.JSON()
			wanted, _ := want.JSON()
			t.Fatalf("replace %q with %q wrote\n%s\nwant\n%s", step.find, step.with, got, wanted)
		}
		if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
			rendered, _ := pmdoc.Render(next)
			t.Fatalf("the replace does not read back from %q: %v", rendered, err)
		}
		tree = next
	}
	_, err := applyAlone(parse(t, "Before.\n\n"+linked+"\n"), model.EditOp{Op: "replace", Find: "now and strong", With: "q"})
	var crosses *ErrFindCrossesSpan
	if !errors.As(err, &crosses) {
		t.Fatalf("a find over the link's end and the bold span's start that spells neither = %v, want ErrFindCrossesSpan", err)
	}
}

// An accepted suggestion whose replacement holds an inline formula continues the textblock the
// suggestion stands in, as an edit's `with` does: its edge whitespace kept, and no paragraph of its
// own. The build reads the formula because the document already holds math.
func TestAcceptSuggestionWithAnInlineFormulaContinuesTheTextblock(t *testing.T) {
	// Not parallel: the seed temporarily enables staged creation in pmdoc's process-wide policy.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Placeholder.\n")
	parseMath := func(markdown string) *pmdoc.Node {
		t.Helper()
		restore := pmdoc.CreateStagedForTest()
		defer restore()
		tree, err := parseInput(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	seeded := parseMath("Before $a \\, b + x_1$ after.\n")
	restore := pmdoc.CreateStagedForTest()
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return seeded })
	restore()
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "after", nil); err != nil {
		t.Fatal(err)
	}
	// The replacement's leading space is kept, as continueText keeps it for inline content.
	if err := joinedAcceptSuggestion(service, artifactID, "s1", " see $y$ now", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	const want = "Before $a \\, b + x_1$  see $y$ now.\n"
	if got := liveTree(t, service, artifactID); !got.Equal(parseMath(want)) {
		rendered, _ := pmdoc.Render(got)
		t.Fatalf("the accept left %q, want %q", rendered, want)
	}
}

// An accepted suggestion whose replacement is a display formula sent with a CR LF and a lone
// carriage return in its body, as a suggestion created before its creation wrote line feeds holds
// it, reaches the document with each other line ending a line feed and every byte of the body: the
// document holds the formula with the source the replacement's bytes read as.
func TestAcceptSuggestionKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	service, artifactID := seedHoldingMath(t, "Lead $a$.\n\nBody.\n")
	onMathBuild(t, true)
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}, "Body.", nil); err != nil {
		t.Fatal(err)
	}
	const replaceWith = "$$\r\na\r\nb\rc\n$$\r\n"
	if err := joinedAcceptSuggestion(service, artifactID, "s1", replaceWith, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept the display formula %q: %v", replaceWith, err)
	}
	tree := liveTree(t, service, artifactID)
	var sources []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "math_block" {
			sources = append(sources, pmdoc.MathSource(node))
		}
		return true
	})
	if want := []string{"a\r\nb\rc"}; !reflect.DeepEqual(sources, want) {
		rendered, _ := pmdoc.Render(tree)
		t.Fatalf("accepting %q leaves %q, whose display sources are %q, want %q", replaceWith, rendered, sources, want)
	}
}

// mathBuilds is a build that may only read math and one that creates it, for a row that must
// hold on both.
var mathBuilds = []struct {
	name     string
	creating bool
}{{"reading build", false}, {"creating build", true}}

// onMathBuild sets the build a row runs on, until the row ends.
func onMathBuild(t *testing.T, creating bool) {
	t.Helper()
	if creating {
		testcleanup.Add(t, pmdoc.CreateStagedForTest())
	}
}

// parseHoldingMath is markdown's tree as a build that creates math reads it.
func parseHoldingMath(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// seedHoldingMath is a test service whose document holds markdown's tree, math included.
func seedHoldingMath(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Placeholder.\n")
	seeded := parseHoldingMath(t, markdown)
	restore := pmdoc.CreateStagedForTest()
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return seeded })
	restore()
	return service, artifactID
}

// requireAnchor requires tree's markType anchor id to quote quote.
func requireAnchor(t *testing.T, tree *pmdoc.Node, markType, id, quote string) {
	t.Helper()
	if _, got, found := pmdoc.FindMark(tree, markType, id); !found || got != quote {
		rendered, _ := pmdoc.Render(tree)
		t.Fatalf("anchor %s quotes %q (found %t) in %q, want %q", id, got, found, rendered, quote)
	}
}

// A replace whose `with` holds an inline formula, over text inside an open comment, is taken, and
// the comment stays around what it wrote, the formula included: the anchor goes on the formula
// itself, never on its source, which carries no mark. Where the `with` is blocks, the comment
// goes on the first paragraph's formula, as it goes on that paragraph's text.
func TestApplyOperationReplaceWithAFormulaInsideACommentKeepsTheComment(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	comment := pmdoc.Mark{Type: "proofComment", Attrs: testRecordMarkAttrs("c1", "user:alice")}
	for _, build := range mathBuilds {
		for _, row := range []struct{ name, with, quote string }{
			{"a formula", "$y$", "y it"},
			{"text around a formula", "see $y$ now", "see y now it"},
			{"a list holding a formula", "- $y$\n- two", "y"},
		} {
			t.Run(build.name+"/"+row.name, func(t *testing.T) {
				tree := parseHoldingMath(t, "Before $a \\, b + x_1$ after it ends.\n")
				// The comment covers "after it".
				paragraph := tree.Children[0]
				paragraph.Children = append(paragraph.Children[:2],
					&pmdoc.Node{Type: "text", Text: " "},
					&pmdoc.Node{Type: "text", Text: "after it", Marks: []pmdoc.Mark{comment}},
					&pmdoc.Node{Type: "text", Text: " ends."},
				)
				onMathBuild(t, build.creating)
				next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: "after", With: row.with})
				if err != nil {
					t.Fatalf("replace with %q inside the comment: %v", row.with, err)
				}
				requireAnchor(t, next, "proofComment", "c1", row.quote)
				pmdoc.Walk(next, func(node *pmdoc.Node) bool {
					if node.Type == "math_inline" && pmdoc.TextContent(node) == "y" && !pmdoc.HasMark(node, "proofComment") {
						t.Errorf("the written formula carries no comment: %+v", node)
					}
					return true
				})
			})
		}
	}
}

// A comment by quote over text that holds an inline formula's whole source goes on the formula with
// the text, and its anchor quotes the span whole. One over part of a formula's source, or over a
// display formula's source, is refused naming the formula, and the document keeps no mark of it.
func TestMarkQuoteOverAnInlineFormula(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, "Before $a \\, b + x_1$ after.\n\n$$\nq_2 + y\n$$\n")
			onMathBuild(t, build.creating)
			const whole = "Before a \\, b + x_1 after"
			anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: bob}, whole, nil)
			if err != nil || anchored.Quote != whole {
				t.Fatalf("a comment over %q anchors %+v, %v; want that quote", whole, anchored, err)
			}
			tree := liveTree(t, service, artifactID)
			requireAnchor(t, tree, "proofComment", "c1", whole)
			for _, row := range []struct{ quote, words string }{
				{"a \\, b", `inside the source of the inline formula "a \\, b + x_1"`},
				{"q_2 + y", `in the source of the display formula "q_2 + y"`},
			} {
				_, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: "refused", By: bob}, row.quote, nil)
				if err == nil || !strings.Contains(err.Error(), row.words) || strings.Contains(err.Error(), "front matter") {
					t.Errorf("a comment over %q = %v, want a refusal saying %q", row.quote, err, row.words)
				}
				if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), "refused"); found {
					t.Errorf("the refused comment over %q is in the document", row.quote)
				}
			}
		})
	}
}

// A suggestion over text, an inline formula and more text, made by quote or in the editor (which
// marks the formula itself), is accepted over its whole span. One accepted with a formula over text
// inside an open comment leaves the comment around what it wrote, the formula included.
func TestAcceptSuggestionOverAnInlineFormula(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	alice := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "s1"}
	suggestion := pmdoc.Mark{Type: string(MarkSuggestion), Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some("s1"), By: pmdoc.Some("session:s1"), Kind: pmdoc.Some("replace")}}}
	for _, build := range mathBuilds {
		t.Run(build.name+"/made by quote", func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, "Before $a \\, b + x_1$ after.\n")
			onMathBuild(t, build.creating)
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: session}, "Before a \\, b + x_1 after", nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", "Plain", alice); err != nil {
				t.Fatal(err)
			}
			if got := liveTree(t, service, artifactID); !got.Equal(parseHoldingMath(t, "Plain.\n")) {
				rendered, _ := pmdoc.Render(got)
				t.Fatalf("the accept left %q, want %q", rendered, "Plain.\n")
			}
		})
		t.Run(build.name+"/made in the editor", func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, "Before $a \\, b + x_1$ after.\n")
			restore := pmdoc.CreateStagedForTest()
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				paragraph := tree.Children[0]
				paragraph.Children = []*pmdoc.Node{
					{Type: "text", Text: "Before ", Marks: []pmdoc.Mark{suggestion}},
					{Type: "math_inline", Marks: []pmdoc.Mark{suggestion}, Children: paragraph.Children[1].Children},
					{Type: "text", Text: " after", Marks: []pmdoc.Mark{suggestion}},
					{Type: "text", Text: "."},
				}
				return tree
			})
			restore()
			onMathBuild(t, build.creating)
			requireAnchor(t, liveTree(t, service, artifactID), string(MarkSuggestion), "s1", "Before a \\, b + x_1 after")
			if err := joinedAcceptSuggestion(service, artifactID, "s1", "Plain", alice); err != nil {
				t.Fatal(err)
			}
			if got := liveTree(t, service, artifactID); !got.Equal(parseHoldingMath(t, "Plain.\n")) {
				rendered, _ := pmdoc.Render(got)
				t.Fatalf("the accept left %q, want %q", rendered, "Plain.\n")
			}
		})
		t.Run(build.name+"/a formula inside a comment", func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, "Before $a \\, b + x_1$ after it ends.\n")
			onMathBuild(t, build.creating)
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: alice}, "after it", nil); err != nil {
				t.Fatal(err)
			}
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: session}, "after", nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", "$y$", alice); err != nil {
				t.Fatalf("accept a formula inside the comment: %v", err)
			}
			requireAnchor(t, liveTree(t, service, artifactID), string(MarkComment), "c1", "y it")
		})
	}
}

// In a batch of several operations, an edit of an inline formula's source alone writes the
// formula's paragraph, as an edit of the paragraph's text does: when a concurrent change removes
// that paragraph before the version is rendered, the refusal names that operation, and not the
// other operation, whose paragraph stands.
func TestABatchNamesTheOperationWhoseFormulaSourceWentMissing(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, "Alpha $a_1$ paragraph.\n\nBravo paragraph.\n")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			onMathBuild(t, build.creating)
			edit := startEditInFlight(t, service, artifactID,
				model.EditOp{Op: "replace", Find: "a_1", With: "a_2"},
				model.EditOp{Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited."},
			)
			// The paragraph's own text runs, the formula between them.
			edit.browserWrites(t, withoutTopLevelBlock("Alpha  paragraph."))
			_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			var lost *ErrEditLost
			if !errors.As(err, &lost) {
				t.Fatalf("snapshot = %v, want the batch refused", err)
			}
			if want := []int{0}; !reflect.DeepEqual(lost.Ops, want) {
				t.Fatalf("lost operations = %v, want %v: only the formula's paragraph went", lost.Ops, want)
			}
		})
	}
}

// A quote that holds an inline formula's whole source and reaches past it on one side holds the
// formula whole, as the mark writer reads it (pmdoc.FormulaSourceReach): a replace or a delete
// over it writes over the text and the whole formula, where it was refused as crossing the
// formula's edge. A quote that is exactly the source stays a literal source edit, and one over
// part of a source and text beside it stays refused (TestApplyOperationReplacesInlineMathAsLiteralSource).
func TestApplyOperationReadsAQuoteHoldingAWholeSourceAsTheFormula(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	for _, build := range mathBuilds {
		for _, row := range []struct {
			name string
			op   model.EditOp
			want string
		}{
			{"a replace from text before through the source", model.EditOp{Op: "replace", Find: "Before a \\, b + x_1", With: "Plain"}, "Plain after."},
			{"a replace from the source through text after", model.EditOp{Op: "replace", Find: "a \\, b + x_1 after", With: "plain"}, "Before plain."},
			{"a delete from text before through the source", model.EditOp{Op: "delete", Find: "Before a \\, b + x_1"}, " after."},
			{"a delete from the source through text after", model.EditOp{Op: "delete", Find: "a \\, b + x_1 after"}, "Before ."},
		} {
			t.Run(build.name+"/"+row.name, func(t *testing.T) {
				tree := parseHoldingMath(t, "Before $a \\, b + x_1$ after.\n")
				onMathBuild(t, build.creating)
				next, err := applyAlone(tree, row.op)
				if err != nil {
					t.Fatalf("%s %q: %v", row.op.Op, row.op.Find, err)
				}
				paragraph := next.Children[0]
				if len(next.Children) != 1 || len(paragraph.Children) != 1 || paragraph.Children[0].Type != "text" || paragraph.Children[0].Text != row.want {
					got, _ := next.JSON()
					t.Fatalf("%s %q wrote %s, want one paragraph holding the text %q and no formula", row.op.Op, row.op.Find, got, row.want)
				}
			})
		}
	}
}
