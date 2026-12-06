package docs

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
// side stay. An empty written leaves the formula empty.
func inlineMathDocumentWith(t *testing.T, source, written string) *pmdoc.Node {
	t.Helper()
	tree := parseInlineMathDocument(t)
	found := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "math_inline" && pmdoc.TextContent(node) == source {
			node.Children = nil
			if written != "" {
				node.Children = []*pmdoc.Node{{Type: "text", Text: written}}
			}
			found = true
		}
		return true
	})
	if !found {
		t.Fatalf("inlineMathDocument holds no formula whose source is %q", source)
	}
	return tree
}

// formulaSourceEdit is an edit of inlineMathDocument after which the formula whose source is
// source holds written; readsBackAsItself says whether the result must read back as itself, which
// a formula left empty does not, since the document writes it as no formula.
type formulaSourceEdit struct {
	name              string
	op                model.EditOp
	source, written   string
	readsBackAsItself bool
}

// runFormulaSourceEdits runs each edit over inlineMathDocument on a build that may only read math
// and on one that creates it, and requires the result to change that formula's source alone, to
// read back as itself where the edit says so, and to leave the tree it started from as it was.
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
				if edit.readsBackAsItself {
					if back, err := pmdoc.ReadBack(next); err != nil || !back.Equal(next) {
						rendered, _ := pmdoc.Render(next)
						t.Fatalf("the edit does not read back from %q: %v", rendered, err)
					}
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
// and the formula keeps the link or strong mark around it. A find that takes in part of a source
// and text outside it, or reaches from one formula into another, is refused naming the formula,
// as is a source the document would read back otherwise.
func TestApplyOperationReplacesInlineMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	const whole = `a \, b + x_1`
	runFormulaSourceEdits(t, []formulaSourceEdit{
		{"a part of the source", model.EditOp{Op: "replace", Find: `a \, b`, With: "q"}, whole, "q + x_1", true},
		{"the whole source with plain text", model.EditOp{Op: "replace", Find: whole, With: "q"}, whole, "q", true},
		{"the whole source with another spacing command", model.EditOp{Op: "replace", Find: whole, With: `a \; b`}, whole, `a \; b`, true},
		{"the whole source with escaped braces", model.EditOp{Op: "replace", Find: whole, With: `\{y\}`}, whole, `\{y\}`, true},
		{"the whole source with asterisks", model.EditOp{Op: "replace", Find: whole, With: `x*y*z`}, whole, `x*y*z`, true},
		{"a formula in a link", model.EditOp{Op: "replace", Find: "u_1", With: `\{y\}`}, "u_1", `\{y\}`, true},
		{"a formula in strong text", model.EditOp{Op: "replace", Find: "v^2", With: `x*y*z`}, "v^2", `x*y*z`, true},
	})
	for _, refused := range []struct {
		name, find, with, field, formula string
	}{
		{"the end of a source and text after it", "x_1 after", "q", "find", whole},
		{"text before a source and its start", "Before a", "q", "find", whole},
		{"one formula's source into another's", "u_1 sum and bold v", "q", "find", "u_1"},
		{"a source that reads back otherwise", whole, " q", "with", whole},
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
}

// A delete's quote inside an inline formula's source takes that text out of the source alone,
// and one that takes the whole source leaves the formula empty, which the document writes as no
// formula, the text on each side meeting. A quote that takes in part of a source and text outside
// it is refused naming the formula.
func TestApplyOperationDeletesInlineMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	const whole = `a \, b + x_1`
	runFormulaSourceEdits(t, []formulaSourceEdit{
		{"a part of the source", model.EditOp{Op: "delete", Find: `\, `}, whole, "a b + x_1", true},
		{"a part of a formula in strong text", model.EditOp{Op: "delete", Find: "^2"}, "v^2", "v", true},
		{"the whole source", model.EditOp{Op: "delete", Find: whole}, whole, "", false},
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
