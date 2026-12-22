// Package gatenames holds the rule that a comment of the Dispatch server's package api
// (internal/dispatch/api) that cites a check by a refuse… or within… name cites one the code
// declares: the names of the checks a route passes through are the words api's comments cite more
// than any other kind of name, and the ones a merge that takes one side of a comment whole is most
// likely to leave naming something gone.
//
// A citation is a refuse… or within… name (a word of the prefix, an ASCII capital and letters and
// digits) on a line of a .go file of api's directory that starts with //, test files and files the
// build leaves out included. The rule reads declarations of functions, methods, fields, variables,
// constants and types from types.Info.Defs for compiled files and from syntax for ignored Go
// files. Test declarations stay in the builds that reach their test package. The rule also admits
// the names gatenames.TSGateNames lists (TestEveryTSGateNameIsDeclared in
// internal/dispatch/api/comment_names_test.go reads the .ts and .tsx files it names).
// A comment may cite checks of any package its judging build reaches. A name declared nowhere
// is a comment that outlived its code, and the reader it misleads cannot tell which. The rule does
// not read what a comment claims: a comment that names only existing things passes, whatever it
// says of them.
//
// A pass sees the declarations of the packages its package imports through facts alone, so each
// package of the module that is no main package, which no package imports, exports as a package
// fact the names it and every package it imports declare, when they declare any. The citations of
// api's non-test files are judged in the pass of cmd/dispatch, the program that serves api's
// routes, whose closure holds every package a route reaches (one such
// citation names a check of cmd/dispatch itself): api gives it its citations as a fact, and each
// unknown name is reported at its comment's file and line. The citations of api's test files of
// package api are judged in api's own pass that holds them, whose closure is api's test build;
// those of its external test files, of package api_test, in api_test's pass, whose closure holds
// api's test build and every other package api_test imports. go list gives an external test
// package no file the build leaves out, so api's pass reads those whose package clause names
// api_test too, and its fact gives their citations to api_test's pass. api's test pass also
// reports, at the package clause of api's first file, a package whose comments cite no name at all
// and a build that declares none, since the rule then reads nothing it could fail on; and the pass
// of cmd/dispatch reports a program that imports no package api carrying its citations.
//
// The rule reads the files of api's directory that the build leaves out (pass.IgnoredFiles) too,
// and a vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to such a file: go vet reuses the package's result, and the rule does not read the changed
// file. A local go vet therefore uses an empty GOCACHE (CI runs the rule in Bazel's nogo,
// //packages/envoy:code_rules_vet, whose result is keyed on every declared file of the package, those
// the build leaves out too):
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; rc=$?; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
package gatenames

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each refuse… or within… name a comment of api cites that no package of the
// module its judging pass reaches declares and TSGateNames does not admit.
var Analyzer = newAnalyzer(TSGateNames)

// newAnalyzer is the rule over tsGateNames, the census of the names only a .ts or .tsx file
// declares: the module's own (TSGateNames), or a test's.
func newAnalyzer(tsGateNames map[string]string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:      "gatenames",
		Doc:       "reports a refuse… or within… name that a // comment line of internal/dispatch/api cites and that no package cmd/dispatch reaches (for api's non-test files), api's test build reaches (for its test files of package api) or api_test reaches (for those of package api_test) declares, and that gatenames.TSGateNames does not admit",
		Run:       func(pass *analysis.Pass) (any, error) { return nil, run(pass, tsGateNames) },
		FactTypes: []analysis.Fact{new(declared), new(cited)},
	}
}

const (
	// apiPackage is the package whose comments the rule reads, externalPackage its external test
	// package, and rootPackage the program whose pass judges the comments of api's non-test files.
	apiPackage      = routes.APIPackage
	externalPackage = apiPackage + "_test"
	rootPackage     = report.ModulePath + "/cmd/dispatch"
)

// TSGateNames is each refuse… or within… name that a comment of api cites and that only a .ts or
// .tsx file of the repository declares, keyed by the name, with that file's path from the
// repository's root. TestEveryTSGateNameIsDeclared (internal/dispatch/api/comment_names_test.go)
// reads each file it names, refuses one that is no .ts or .tsx file, and finds the name declared
// there outside comment lines; under Bazel that test reads only the files its target declares, so
// whoever adds an entry adds its file to api_test's data, which the part that runs the test
// (api_no_database_test) inherits.
var TSGateNames = map[string]string{}

var (
	// gateName matches a citation: a refuse… or within… name standing as a word.
	gateName = regexp.MustCompile(`\b((?:refuse|within)[A-Z][A-Za-z0-9]*)\b`)
	// declaredName matches the refuse… or within… name a declared name starts with.
	declaredName = regexp.MustCompile(`^(?:refuse|within)[A-Z][A-Za-z0-9]*`)
)

// declared is the package fact of each package of the module: the refuse… or within… names it and
// every package it imports declare, sorted.
type declared struct {
	Names []string
}

func (*declared) AFact() {}

func (d *declared) String() string { return "declares " + strings.Join(d.Names, ", ") }

// cited is the package fact of api: its non-test citations, and the citations and declarations
// of ignored external tests. go list supplies those ignored files to api, not api_test.
type cited struct {
	Citations     []Citation
	External      []Citation
	ExternalNames []string
}

func (*cited) AFact() {}

func (c *cited) String() string {
	text := "cites " + described(c.Citations)
	if len(c.External) > 0 {
		text += "; for api_test, cites " + described(c.External)
	}
	return text
}

// described names each of citations at its site, or says there is none.
func described(citations []Citation) string {
	if len(citations) == 0 {
		return "nothing"
	}
	parts := make([]string, 0, len(citations))
	for _, citation := range citations {
		parts = append(parts, citation.Name+" at "+citation.Site.String())
	}
	return strings.Join(parts, ", ")
}

// Citation is one refuse… or within… name a comment line cites, and where.
type Citation struct {
	Name string
	Site report.Site
	// at is the citation's position where its file is one of the pass's own files.
	at token.Pos
}

func run(pass *analysis.Pass, tsGateNames map[string]string) error {
	if !report.InModule(pass.Pkg.Path()) {
		return nil
	}
	pkg := pass.Pkg.Path()
	testBuild := slices.ContainsFunc(pass.Files, func(file *ast.File) bool {
		return isTest(pass.Fset.File(file.Pos()).Name())
	})
	ignored, ownNames, externalNames, err := readIgnored(pass, testBuild)
	if err != nil {
		return err
	}
	var fromAPI cited
	if pkg == externalPackage {
		for _, imported := range pass.Pkg.Imports() {
			if imported.Path() == apiPackage {
				pass.ImportPackageFact(imported, &fromAPI)
				break
			}
		}
		ownNames = append(ownNames, fromAPI.ExternalNames...)
	}
	names := declaredNames(pass, ownNames)
	// No package imports a main package, a test's generated one among them, so its names serve no
	// pass and it exports none.
	if pass.Pkg.Name() != "main" && len(names) > 0 {
		pass.ExportPackageFact(&declared{Names: names})
	}
	switch pkg {
	case apiPackage:
		source, tests, external, err := citations(pass, ignored)
		if err != nil {
			return err
		}
		pass.ExportPackageFact(&cited{Citations: carried(source), External: carried(external), ExternalNames: externalNames})
		if !testBuild {
			return nil
		}
		if err := judge(pass, tests, names, tsGateNames, "api's test build"); err != nil {
			return err
		}
		if len(source)+len(tests) == 0 {
			report.Absence(pass, token.NoPos, "no comment of package api cites a refuse… or within… check, so the rule reads nothing it could fail on")
		}
		if len(names) == 0 {
			report.Absence(pass, token.NoPos, "no package of api's test build declares a refuse… or within… name, so the rule could hold no citation to one")
		}
	case externalPackage:
		_, _, own, err := citations(pass, ignored)
		if err != nil {
			return err
		}
		return judge(pass, append(own, fromAPI.External...), names, tsGateNames, "api_test")
	case rootPackage:
		var fact cited
		found := false
		for _, imported := range pass.Pkg.Imports() {
			if imported.Path() == apiPackage {
				found = pass.ImportPackageFact(imported, &fact)
			}
		}
		if !found {
			report.Absence(pass, token.NoPos, "cmd/dispatch imports no package api carrying its citations, so the refuse… and within… names the comments of api's non-test files cite are judged nowhere")
			return nil
		}
		return judge(pass, fact.Citations, names, tsGateNames, "cmd/dispatch")
	}
	return nil
}

// carried is citations as a fact carries them: each with its site alone, since a position means
// nothing outside the pass that found it, and the pass that imports the fact reports at the site.
func carried(citations []Citation) []Citation {
	sites := make([]Citation, len(citations))
	for index, citation := range citations {
		sites[index] = Citation{Name: citation.Name, Site: citation.Site}
	}
	return sites
}

// declaredNames adds compiled declarations and imported package facts to the ignored names.
func declaredNames(pass *analysis.Pass, names []string) []string {
	for _, object := range pass.TypesInfo.Defs {
		if object != nil {
			names = appendName(names, object.Name())
		}
	}
	for _, imported := range pass.Pkg.Imports() {
		var fact declared
		if pass.ImportPackageFact(imported, &fact) {
			names = append(names, fact.Names...)
		}
	}
	return sortedNames(names)
}

func sortedNames(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}

// judge reports each citation whose name names neither holds nor tsGateNames admits. It fails on
// a citation whose site it cannot place in a file of the module.
func judge(pass *analysis.Pass, citations []Citation, names []string, tsGateNames map[string]string, reach string) error {
	for _, citation := range citations {
		if _, found := slices.BinarySearch(names, citation.Name); found {
			continue
		}
		if _, admitted := tsGateNames[citation.Name]; admitted {
			continue
		}
		const format = "a comment of package api cites %s, a check that no package %s reaches declares and no .ts or .tsx file of gatenames.TSGateNames does: name the check the code runs now, or delete the citation"
		if citation.at.IsValid() {
			report.Reportf(pass, citation.at, format, citation.Name, reach)
			continue
		}
		if err := report.At(pass, citation.Site, format, citation.Name, reach); err != nil {
			return err
		}
	}
	return nil
}

type sourceFile struct {
	name    string
	lines   *token.File // nil if the build leaves out the file
	clause  string
	content []byte // already read if the build leaves out the file
}

// readIgnored reads declarations in excluded Go files. Keep source only for the two passes
// that collect citations.
func readIgnored(pass *analysis.Pass, testBuild bool) (files []sourceFile, own, external []string, err error) {
	pkg := pass.Pkg.Path()
	readsCitations := pkg == apiPackage || pkg == externalPackage
	var positions token.FileSet
	for _, filename := range pass.IgnoredFiles {
		test := isTest(filename)
		if !strings.HasSuffix(filename, ".go") || !readsCitations && !testBuild && test {
			continue
		}
		content, err := pass.ReadFile(filename)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("gatenames: read %s: %w", filename, err)
		}
		file := sourceFile{name: filename, content: content}
		syntax, err := parser.ParseFile(&positions, filename, content, parser.SkipObjectResolution)
		if syntax != nil {
			file.clause = syntax.Name.Name
		}
		if readsCitations {
			files = append(files, file)
		}
		// Excluded files need not parse in this build. Still read their citations.
		if err != nil {
			continue
		}
		switch {
		case file.clause == pass.Pkg.Name() && (testBuild || !test):
			own = appendDeclarations(own, syntax)
		case pkg == apiPackage && file.clause == "api_test" && test:
			external = appendDeclarations(external, syntax)
		}
	}
	return files, own, sortedNames(external), nil
}

func appendName(names []string, candidate string) []string {
	if strings.HasPrefix(candidate, "refuse") || strings.HasPrefix(candidate, "within") {
		if name := declaredName.FindString(candidate); name != "" {
			return append(names, name)
		}
	}
	return names
}

// appendDeclarations reads declaration sites, not references. An identifier reused in a short
// declaration was already declared in the same scope; the census deduplicates its name.
func appendDeclarations(names []string, file *ast.File) []string {
	add := func(id *ast.Ident) {
		if id != nil {
			names = appendName(names, id.Name)
		}
	}
	addVariable := func(expr ast.Expr) {
		if id, ok := expr.(*ast.Ident); ok {
			add(id)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			add(node.Name)
			if node.Recv != nil && len(node.Recv.List) == 1 {
				// A generic receiver's type arguments declare the method's type parameters.
				recv := ast.Unparen(node.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				switch recv := recv.(type) {
				case *ast.IndexExpr:
					addVariable(recv.Index)
				case *ast.IndexListExpr:
					for _, arg := range recv.Indices {
						addVariable(arg)
					}
				}
			}
		case *ast.TypeSpec:
			add(node.Name)
		case *ast.ValueSpec:
			for _, id := range node.Names {
				add(id)
			}
		case *ast.Field:
			for _, id := range node.Names {
				add(id)
			}
		case *ast.StructType:
			for _, field := range node.Fields.List {
				if len(field.Names) == 0 {
					add(embeddedFieldName(field.Type))
				}
			}
		case *ast.ImportSpec:
			add(node.Name)
		case *ast.LabeledStmt:
			add(node.Label)
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				// A type switch guard has no Defs entry; it declares a variable in each case.
				if len(node.Rhs) == 1 {
					if assertion, ok := node.Rhs[0].(*ast.TypeAssertExpr); ok && assertion.Type == nil {
						break
					}
				}
				for _, lhs := range node.Lhs {
					addVariable(lhs)
				}
			}
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				addVariable(node.Key)
				addVariable(node.Value)
			}
		}
		return true
	})
	return names
}

// An embedded struct field declares a field named for its type, even when that type is imported.
func embeddedFieldName(expr ast.Expr) *ast.Ident {
	for {
		switch node := expr.(type) {
		case *ast.Ident:
			return node
		case *ast.SelectorExpr:
			return node.Sel
		case *ast.StarExpr:
			expr = node.X
		case *ast.IndexExpr:
			expr = node.X
		case *ast.IndexListExpr:
			expr = node.X
		default:
			return nil
		}
	}
}

// citations separates api's non-test, internal test and external test citations.
func citations(pass *analysis.Pass, ignored []sourceFile) (source, tests, external []Citation, err error) {
	var files []sourceFile
	directory := ""
	for _, syntax := range pass.Files {
		lines := pass.Fset.File(syntax.Pos())
		if !strings.HasSuffix(lines.Name(), ".go") {
			continue
		}
		files = append(files, sourceFile{name: lines.Name(), lines: lines, clause: syntax.Name.Name})
		if site, ok := report.SiteOf(pass, syntax.Package); ok {
			directory = path.Dir(site.Path)
		}
	}
	if directory == "" {
		return nil, nil, nil, nil
	}
	files = append(files, ignored...)
	slices.SortFunc(files, func(a, b sourceFile) int { return strings.Compare(filepath.Base(a.name), filepath.Base(b.name)) })
	for _, file := range files {
		content := file.content
		if file.lines != nil {
			content, err = pass.ReadFile(file.name)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("gatenames: read %s: %w", file.name, err)
			}
		}
		into := &source
		if isTest(file.name) {
			into = &tests
			if strings.HasSuffix(file.clause, "_test") {
				into = &external
			}
		}
		for index, line := range strings.Split(string(content), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, match := range gateName.FindAllStringSubmatchIndex(line, -1) {
				citation := Citation{
					Name: line[match[2]:match[3]],
					Site: report.Site{Path: directory + "/" + filepath.Base(file.name), Line: index + 1, Column: match[2] + 1},
				}
				if file.lines != nil {
					citation.at = file.lines.LineStart(index+1) + token.Pos(match[2])
				}
				*into = append(*into, citation)
			}
		}
	}
	return source, tests, external, nil
}

// isTest is whether the file named name is a test file.
func isTest(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}
