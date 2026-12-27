package headcuts

import (
	"go/ast"
	"go/token"
	"path"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "headcuts",
	Doc:  "reports cuts of Dispatch text with text.HeadRunes, text.HeadWords or contracts.OneLineSummary unless the function is listed in its package's headcuts_exemptions.go; also reports invalid and stale exemptions",
	Run:  run,
}

const dispatchDirectory = "internal/dispatch"
const exemptionFile = "headcuts_exemptions.go"
const exemptionDirective = "//headcuts:exempt"

var plain = map[string]map[string]bool{
	"text":      {"HeadRunes": true, "HeadWords": true},
	"contracts": {"OneLineSummary": true},
}

type sourceFile struct {
	path string
	file *ast.File
}

func run(pass *analysis.Pass) (any, error) {
	owner, inModule := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	canReadTable := inModule && (owner == dispatchDirectory || strings.HasPrefix(owner, dispatchDirectory+"/"))
	var files []sourceFile
	ownProduction := false
	for _, file := range pass.Files {
		site, ok := report.SiteOf(pass, file.Package)
		if !ok || strings.HasSuffix(site.Path, "_test.go") {
			continue
		}
		if !strings.HasPrefix(site.Path, dispatchDirectory+"/") {
			continue
		}
		files = append(files, sourceFile{site.Path, file})
		ownProduction = ownProduction || path.Dir(site.Path) == owner
	}
	var exemptions map[*ast.FuncDecl]bool
	if canReadTable && ownProduction {
		exemptions = packageExemptions(pass, owner, files)
	}
	for _, source := range files {
		for _, declaration := range source.file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			listed := exemptions[function]
			if !reportCuts(pass, source.path, function, listed) && listed {
				report.Reportf(pass, function.Pos(), "%s %s is listed in %s but makes no plain cut: take it off the list",
					path.Base(source.path), function.Name.Name, exemptionFile)
			}
		}
	}
	return nil, nil
}

func reportCuts(pass *analysis.Pass, filename string, function *ast.FuncDecl, listed bool) bool {
	if function.Body == nil {
		return false
	}
	found := false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		qualifier, ok := selector.X.(*ast.Ident)
		if !ok || !plain[qualifier.Name][selector.Sel.Name] {
			return true
		}
		found = true
		if !listed {
			report.Reportf(pass, call.Pos(), "%s %s cuts Dispatch text with %s.%s: cut a head a reader draws with refs.FirstLine, itemExcerpt or BlockExcerpt, or list the site in the package's %s with the reason no reader draws it with its references",
				strings.TrimPrefix(filename, dispatchDirectory+"/"), function.Name.Name, qualifier.Name, selector.Sel.Name, exemptionFile)
		}
		return true
	})
	return found
}

func packageExemptions(pass *analysis.Pass, owner string, files []sourceFile) map[*ast.FuncDecl]bool {
	rows := astread.PackageTable(pass, exemptionFile, exemptionDirective, 3)
	if len(rows) == 0 {
		return nil
	}
	table, ok := report.SiteOf(pass, rows[0].At)
	if !ok || table.Path != owner+"/"+exemptionFile {
		report.Reportf(pass, rows[0].At, "%s must be in its owning package directory", exemptionFile)
		return nil
	}
	exemptions := make(map[*ast.FuncDecl]bool, len(rows))
	seen := make(map[[2]string]bool, len(rows))
	for _, row := range rows {
		name, function := row.Fields[0], row.Fields[1]
		if !strings.HasSuffix(name, ".go") || name == ".go" || strings.HasSuffix(name, "_test.go") || strings.ContainsAny(name, `/\`) {
			report.Reportf(pass, row.At, "a headcuts exemption must name a non-test .go basename, not %q", name)
			continue
		}
		if !token.IsIdentifier(function) {
			report.Reportf(pass, row.At, "a headcuts exemption must name a Go identifier, not %q", function)
			continue
		}
		key := [2]string{name, function}
		if seen[key] {
			report.Reportf(pass, row.At, "duplicate headcuts exemption for %s %s", name, function)
			continue
		}
		seen[key] = true
		source := owner + "/" + name
		var file *ast.File
		for _, candidate := range files {
			if candidate.path == source {
				file = candidate.file
				break
			}
		}
		if file == nil {
			report.Reportf(pass, row.At, "headcuts exemption for %s %s names no production file in this package", name, function)
			continue
		}
		var match *ast.FuncDecl
		ambiguous := false
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Name.Name != function {
				continue
			}
			if match != nil {
				ambiguous = true
				break
			}
			match = fn
		}
		switch {
		case ambiguous:
			report.Reportf(pass, row.At, "headcuts exemption for %s %s is ambiguous: more than one declaration in the file has that name", name, function)
		case match == nil:
			report.Reportf(pass, row.At, "headcuts exemption for %s %s names no declaration", name, function)
		default:
			exemptions[match] = true
		}
	}
	return exemptions
}
