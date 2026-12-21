package sqltext_test

import (
	"go/ast"
	"regexp"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// statements reports each statement the fold finds in its pass's files as "<where>: <text>",
// where is "func <Function>", "value <Value>" or "-", after "test " in a test file; and, for each
// call of a function named probe, what Result.Text and Result.In read of its argument.
var statements = &analysis.Analyzer{
	Name:     "statements",
	Doc:      "reports each statement sqltext folds, and what it reads of each argument of probe",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
		for _, file := range folded.Files {
			for _, statement := range file.Statements() {
				where := "-"
				switch {
				case statement.Function != "":
					where = "func " + statement.Function
				case statement.Value != "":
					where = "value " + statement.Value
				}
				if file.Test {
					where = "test " + where
				}
				pass.Reportf(statement.Expr.Pos(), "%s: %s", where, statement.Text)
			}
			ast.Inspect(file.Syntax, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != "probe" {
					return true
				}
				text, ok := folded.Text(call.Args[0])
				pass.Reportf(call.Pos(), "probe: text %q ok %t, %d in it", text, ok, len(folded.In(call.Args[0])))
				return true
			})
		}
		return nil, nil
	},
}

// The statements of each shape the fold reads, each with its function or value:
// a literal, a + chain with a constant of another package and with a variable of another package
// through its fact, a gap padded and filled with the literals within it, a keyword split across
// a +, the names of a declaration and of a method, and the names it does not read: a local, a
// parameter, a local constant and a name of another module.
func TestTheFoldReadsEachShapeOfStatement(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), statements, "github.com/sjawhar/envoy/internal/fold/statements")
}

// Each exported package-level variable of the module whose value has text gets a fact of that
// text, settled to a fixpoint across variables declared in any order; a variable with no value,
// one of a call's several results, a call alone, a number and an unexported variable, which no
// other package can name, get none.
func TestEachVariableWithTextExportsItsText(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), sqltext.Analyzer, "github.com/sjawhar/envoy/internal/fold/facts")
}

// A package of another module gives the fold no text, so it exports no fact.
func TestAPackageOfAnotherModuleExportsNoFact(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), sqltext.Analyzer, "example.com/other")
}

// TablePattern matches a table by its bare name, qualified by public, quoted, and with its schema
// quoted, up to the end of the name, and no longer name that starts with it, quoted or qualified.
func TestTablePatternMatchesEachNameOfTheTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		table, text, want string
	}{
		{"artifact_reviews", "artifact_reviews where", "artifact_reviews"},
		{"artifact_reviews", "public.artifact_reviews r", "public.artifact_reviews"},
		{"artifact_reviews", `"artifact_reviews" r`, `"artifact_reviews"`},
		{"artifact_reviews", `"public"."artifact_reviews"`, `"public"."artifact_reviews"`},
		{"artifact_reviews", `"public".artifact_reviews`, `"public".artifact_reviews`},
		{"artifact_reviews", `public."artifact_reviews"`, `public."artifact_reviews"`},
		{"artifact_reviews", "artifact_reviews.id", "artifact_reviews"},
		{"artifact_reviews", "artifact_reviews_by_artifact_event_seq", ""},
		{"artifact_reviews", `"artifact_reviews_by_artifact_event_seq"`, ""},
		{"artifact_reviews", "public.artifact_reviews_by_artifact_event_seq", ""},
		{"asks", `"public"."asks" a`, `"public"."asks"`},
		{"asks", "asks_archive", ""},
	} {
		if got := regexp.MustCompile("^" + sqltext.TablePattern(tc.table)).FindString(tc.text); got != tc.want {
			t.Errorf("TablePattern(%q) matches %q at its start, in %q; want %q", tc.table, got, tc.text, tc.want)
		}
	}
}
