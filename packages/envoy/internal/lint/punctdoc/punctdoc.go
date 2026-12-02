// Package punctdoc holds the rule that the doc comment of plainPunctuation, the punctuation a word
// of a pull-request body line may hold besides letters and digits
// (internal/dispatch/api/results.go), lists the constant's runes on a line of their own that
// opens `Runes: `, and that list is the set: the runes of the line, the blanks between them left
// out, are the constant's value.
//
// The line builders drop from the line every word that holds any other rune, and a reader learns
// which runes those are from the comment, so a rune added to the constant and not to the comment,
// or the reverse, would leave the comment stating a set the line does not keep. The rule reads
// the doc comment of the const declaration of results.go that names plainPunctuation, its last
// line that opens `Runes: `, and the constant's value through go/types.
package punctdoc

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports a plainPunctuation whose doc comment lists no runes, or other runes than its
// value.
var Analyzer = &analysis.Analyzer{
	Name: "punctdoc",
	Doc:  "reports a plainPunctuation of internal/dispatch/api/results.go whose doc comment's `Runes: ` line lists other runes than the constant holds",
	Run:  run,
}

const (
	// apiPackage and resultsFile are the package and the file that declare the constant.
	apiPackage  = "github.com/sjawhar/envoy/internal/dispatch/api"
	resultsFile = "results.go"
	// punctuation is the constant, and runesLine the opening of its comment's line of runes.
	punctuation = "plainPunctuation"
	runesLine   = "Runes: "
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	var results *ast.File
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.File(file.Pos()).Name()) == resultsFile {
			results = file
		}
	}
	if results == nil {
		report.Absence(pass, token.NoPos, "%s is gone from package api, so the rule finds no %s whose doc comment lists its runes", resultsFile, punctuation)
		return nil, nil
	}
	var doc *ast.CommentGroup
	var name *ast.Ident
	ast.Inspect(results, func(node ast.Node) bool {
		declaration, ok := node.(*ast.GenDecl)
		if !ok || declaration.Tok != token.CONST {
			return true
		}
		for _, spec := range declaration.Specs {
			for _, declared := range spec.(*ast.ValueSpec).Names {
				if declared.Name == punctuation {
					doc, name = declaration.Doc, declared
				}
			}
		}
		return true
	})
	if name == nil {
		report.Absence(pass, token.NoPos, "%s declares no constant %s, so no doc comment lists the runes a word of a pull-request line may hold", resultsFile, punctuation)
		return nil, nil
	}
	var listed string
	for line := range strings.Lines(doc.Text()) {
		if rest, found := strings.CutPrefix(line, runesLine); found {
			listed = strings.Join(strings.Fields(rest), "")
		}
	}
	if listed == "" {
		report.Reportf(pass, name.Pos(), "%s's doc comment lists no runes on a line opening `%s`: list there each rune the constant holds", punctuation, runesLine)
		return nil, nil
	}
	value, ok := pass.Pkg.Scope().Lookup(punctuation).(*types.Const)
	if !ok || value.Val().Kind() != constant.String {
		report.Reportf(pass, name.Pos(), "%s is no string constant of package api, so the runes its doc comment lists are no set the rule can compare", punctuation)
		return nil, nil
	}
	if set := constant.StringVal(value.Val()); listed != set {
		report.Reportf(pass, name.Pos(), "%s's doc comment lists %q, and the set is %q: its `%s` line lists each rune of the constant and no other", punctuation, listed, set, runesLine)
	}
	return nil, nil
}
