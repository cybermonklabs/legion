// Package gatenames holds the rule that a comment of the Dispatch server's package api
// (internal/dispatch/api) that cites a check by a refuse… or within… name cites one the code
// declares: the names of the checks a route passes through are the words api's comments cite more
// than any other kind of name, and the ones a merge that takes one side of a comment whole is most
// likely to leave naming something gone.
//
// A citation is a refuse… or within… name (a word of the prefix, an ASCII capital and letters and
// digits) on a line of a .go file of api's directory that starts with //, test files and files the
// build leaves out included. A declaration is any object a package of the module declares whose
// name starts with such a name (types.Info.Defs: functions, methods, fields, variables, constants
// and types), or a name gatenames.TSGateNames admits, which a .ts or .tsx file of the repository
// declares (TestEveryTSGateNameIsDeclared, internal/dispatch/api/comment_names_test.go, reads each
// file it names). A name declared in another package is allowed, since a comment of a route's file
// cites the checks of the packages a route reaches as readily as its own; a name declared nowhere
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
// file. A local run therefore uses an empty GOCACHE. In Bazel the rule runs in rules_go's nogo,
// whose action for a package holds every source of its rule, the files the build leaves out among
// them, so a change to one of them re-vets the package. The local run:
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

// cited is the package fact of api: the citations of its non-test files, and those of the files of
// its directory the build leaves out that belong to its external test package, api_test, each in
// the order of the files' names and their lines.
type cited struct {
	Citations []Citation
	External  []Citation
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
	// ignored is whether the citation is in a file the pass's build leaves out.
	ignored bool
}

func run(pass *analysis.Pass, tsGateNames map[string]string) error {
	if !report.InModule(pass.Pkg.Path()) {
		return nil
	}
	names := declaredNames(pass)
	// No package imports a main package, a test's generated one among them, so its names serve no
	// pass and it exports none.
	if pass.Pkg.Name() != "main" && len(names) > 0 {
		pass.ExportPackageFact(&declared{Names: names})
	}
	switch pass.Pkg.Path() {
	case apiPackage:
		source, tests, external, ignoredNames, err := citations(pass)
		if err != nil {
			return err
		}
		pass.ExportPackageFact(&cited{Citations: carried(source), External: carried(external)})
		if !slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return isTest(pass.Fset.File(file.Pos()).Name()) }) {
			return nil
		}
		if err := judge(pass, tests, names, ignoredNames, tsGateNames, "api's test build"); err != nil {
			return err
		}
		if len(source)+len(tests) == 0 {
			report.Absence(pass, token.NoPos, "no comment of package api cites a refuse… or within… check, so the rule reads nothing it could fail on")
		}
		if len(names) == 0 {
			report.Absence(pass, token.NoPos, "no package of api's test build declares a refuse… or within… name, so the rule could hold no citation to one")
		}
	case externalPackage:
		_, _, own, _, err := citations(pass)
		if err != nil {
			return err
		}
		for _, imported := range pass.Pkg.Imports() {
			var fact cited
			if imported.Path() == apiPackage && pass.ImportPackageFact(imported, &fact) {
				own = append(own, fact.External...)
			}
		}
		return judge(pass, own, names, nil, tsGateNames, "api_test")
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
		return judge(pass, fact.Citations, names, nil, tsGateNames, "cmd/dispatch")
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

// declaredNames is the refuse… or within… names the pass's package declares, each a name its own
// declared name starts with, and those the fact of each package it imports carries, sorted.
func declaredNames(pass *analysis.Pass) []string {
	var names []string
	for _, object := range pass.TypesInfo.Defs {
		// A name the pattern matches starts with one of its two words.
		if object == nil || !strings.HasPrefix(object.Name(), "refuse") && !strings.HasPrefix(object.Name(), "within") {
			continue
		}
		if name := declaredName.FindString(object.Name()); name != "" {
			names = append(names, name)
		}
	}
	for _, imported := range pass.Pkg.Imports() {
		var fact declared
		if pass.ImportPackageFact(imported, &fact) {
			names = append(names, fact.Names...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// judge reports each citation whose name names neither holds nor tsGateNames admits; a citation
// in a file the build leaves out may also name one of ignoredNames, the names the files the build
// leaves out declare, which the build that compiles that file holds (a !race file of a race build,
// say). It fails on a citation whose site it cannot place in a file of the module.
func judge(pass *analysis.Pass, citations []Citation, names, ignoredNames []string, tsGateNames map[string]string, reach string) error {
	for _, citation := range citations {
		if _, found := slices.BinarySearch(names, citation.Name); found {
			continue
		}
		if citation.ignored && slices.Contains(ignoredNames, citation.Name) {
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

// citations is each citation of the pass's .go files and of those the build leaves out, each in
// the order of the files' names and their lines, apart by the package a file belongs to: api's
// non-test files, its test files of package api, and its test files of package api_test; and
// ignoredNames, the refuse… or within… names the top-level declarations of the files the build
// leaves out start with.
func citations(pass *analysis.Pass) (source, tests, external []Citation, ignoredNames []string, err error) {
	type file struct {
		name string
		// lines is the file's line table where it is one of the pass's own files.
		lines *token.File
		// clause is the package name its package clause declares.
		clause string
	}
	var files []file
	directory := ""
	for _, syntax := range pass.Files {
		lines := pass.Fset.File(syntax.Pos())
		if !strings.HasSuffix(lines.Name(), ".go") {
			continue
		}
		files = append(files, file{name: lines.Name(), lines: lines, clause: syntax.Name.Name})
		if site, ok := report.SiteOf(pass, syntax.Package); ok {
			directory = path.Dir(site.Path)
		}
	}
	if directory == "" {
		return nil, nil, nil, nil, nil
	}
	for _, name := range pass.IgnoredFiles {
		if strings.HasSuffix(name, ".go") {
			files = append(files, file{name: name})
		}
	}
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(filepath.Base(a.name), filepath.Base(b.name)) })
	clauses := token.NewFileSet()
	for _, file := range files {
		content, err := pass.ReadFile(file.name)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("gatenames: read %s: %w", file.name, err)
		}
		// The build fails on no file it leaves out, so one whose package clause does not parse
		// stays api's rather than failing the rule.
		if file.lines == nil {
			if syntax, err := parser.ParseFile(clauses, file.name, content, parser.SkipObjectResolution); err == nil {
				file.clause = syntax.Name.Name
				ignoredNames = append(ignoredNames, topLevelNames(syntax)...)
			} else if syntax, err := parser.ParseFile(clauses, file.name, content, parser.PackageClauseOnly); err == nil {
				file.clause = syntax.Name.Name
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
				} else {
					citation.ignored = true
				}
				*into = append(*into, citation)
			}
		}
	}
	return source, tests, external, ignoredNames, nil
}

// topLevelNames is the refuse… or within… name each top-level declaration of file starts with.
func topLevelNames(file *ast.File) []string {
	var names []string
	add := func(ident *ast.Ident) {
		if name := declaredName.FindString(ident.Name); name != "" {
			names = append(names, name)
		}
	}
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			add(declaration.Name)
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name)
					}
				case *ast.TypeSpec:
					add(spec.Name)
				}
			}
		}
	}
	return names
}

// isTest is whether the file named name is a test file.
func isTest(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}
