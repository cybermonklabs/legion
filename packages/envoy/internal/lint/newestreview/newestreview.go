// Package newestreview holds the rule that every newest-review query of
// internal/dispatch/docs/approval_review.go is planned: each package-level constant of that file
// that reads one row of artifact_reviews (its own literals hold "from artifact_reviews" and
// "limit 1") is named in newestReviewQueries, the census of
// internal/dispatch/docs/review_order_plan_test.go.
//
// The newest-review reads take one row in docs.ReviewOrder, and the plan test that census feeds,
// TestNewestReviewReadsTakeTheReviewOrderIndex, holds each to reading that row from
// artifact_reviews_by_artifact_event_seq, the first entry of the document's range, rather than
// reading every review of the document and sorting them, which artifact_reviews_by_artifact
// (created_at desc, id desc) alone would make it do. The plan test proves only the reads it
// names, so a query added to approval_review.go and left out of the census would be unplanned.
//
// The census is a test file's, so the rule is judged in the pass of package docs whose files hold
// its test files; the package's plain pass reports nothing.
package newestreview

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each package-level constant of approval_review.go that reads one row of
// artifact_reviews and that newestReviewQueries does not name.
var Analyzer = &analysis.Analyzer{
	Name: "newestreview",
	Doc:  "reports a package-level constant of internal/dispatch/docs/approval_review.go that reads one row of artifact_reviews and is not in newestReviewQueries, the census of the docs package's plan test",
	Run:  run,
}

const (
	// docsPackage is the package whose file and tests the rule reads.
	docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"
	// reviewFile is the file whose constants the rule reads.
	reviewFile = "approval_review.go"
	// census is the test file's variable that names the planned reads, and constantField the
	// field of each of its rows that names a read's constant.
	census        = "newestReviewQueries"
	constantField = "constant"
	// reviewOrderIndex is the index a planned read takes.
	reviewOrderIndex = "artifact_reviews_by_artifact_event_seq"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != docsPackage {
		return nil, nil
	}
	var reviews *ast.File
	var tests []*ast.File
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, "_test.go") {
			tests = append(tests, file)
			continue
		}
		if filepath.Base(name) == reviewFile {
			reviews = file
		}
	}
	if len(tests) == 0 {
		return nil, nil
	}
	rows := astread.Value(tests, census)
	if rows == nil {
		report.Absence(pass, token.NoPos, "no test file of package docs declares %s, so no newest-review read of %s is held to %s", census, reviewFile, reviewOrderIndex)
		return nil, nil
	}
	if reviews == nil {
		report.Absence(pass, token.NoPos, "%s is gone from package docs, so %s names reads of a file the rule cannot read", reviewFile, census)
		return nil, nil
	}
	planned, ok := plannedConstants(pass, rows)
	if !ok {
		return nil, nil
	}
	for _, declaration := range reviews.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.CONST {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for index, name := range value.Names {
				if index >= len(value.Values) {
					continue
				}
				// A query constant is written as a raw string spliced with ReviewColumns and
				// ReviewOrder, and only its own literals, joined by a space, say which table it reads.
				text := strings.ToLower(sqltext.LiteralsWithin(value.Values[index]))
				if !strings.Contains(text, "from artifact_reviews") || !strings.Contains(text, "limit 1") {
					continue
				}
				if !planned[name.Name] {
					report.Reportf(pass, name.Pos(), "%s reads one row of artifact_reviews and no test explains it; add it to %s so its plan is held to %s", name.Name, census, reviewOrderIndex)
				}
			}
		}
	}
	return nil, nil
}

// plannedConstants is the constant each row of the census names: the string value of its
// constant field, keyed or in its place. A census or a row in a form the rule cannot read is
// reported where it is, never passed over, and ok is false when the census itself is such.
func plannedConstants(pass *analysis.Pass, rows ast.Expr) (planned map[string]bool, ok bool) {
	literal, ok := astread.Composite(pass, rows, census, "the constants it names")
	if !ok {
		return nil, false
	}
	planned = map[string]bool{}
	for _, element := range literal.Elts {
		value := rowConstant(pass, element)
		if value == nil {
			report.Reportf(pass, element.Pos(), "a row of %s whose %s field the rule cannot read as a string constant", census, constantField)
			continue
		}
		planned[*value] = true
	}
	return planned, true
}

// rowConstant is the string value of row's constant field, or nil where row is no struct literal
// with such a field holding a string constant.
func rowConstant(pass *analysis.Pass, row ast.Expr) *string {
	literal, ok := row.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	shape, ok := pass.TypesInfo.TypeOf(literal).Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var field ast.Expr
	for index, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == constantField {
				field = pair.Value
			}
			continue
		}
		if index < shape.NumFields() && shape.Field(index).Name() == constantField {
			field = element
		}
	}
	if field == nil {
		return nil
	}
	text, ok := astread.StringValue(pass, field)
	if !ok {
		return nil
	}
	return &text
}
