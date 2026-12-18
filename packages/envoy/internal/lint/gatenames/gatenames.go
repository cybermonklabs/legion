// Package gatenames holds the rule that a comment of the Dispatch server's package api
// (internal/dispatch/api) that cites a check by a refuse… or within… name cites one the code
// declares: the names of the checks a route passes through are the words api's comments cite more
// than any other kind of name, and the ones a merge that takes one side of a comment whole is most
// likely to leave naming something gone. A merge of main once put back an older comment on the
// write scopes that named a write-scope check that existed nowhere, and nothing read it for three
// weeks.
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
// unknown name is reported at its comment's file and line. The citations of api's test files are
// judged in api's own pass that holds them, whose closure is api's test build. That pass also
// reports, at the package clause of api's first file, a package whose comments cite no name at all
// and a build that declares none, since the rule then reads nothing it could fail on; and the pass
// of cmd/dispatch reports a program that imports no package api carrying its citations.
//
// The rule reads the files of api's directory that the build leaves out (pass.IgnoredFiles) too,
// and a vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to such a file: go vet reuses the package's result, and the rule does not read the changed
// file. A local run therefore uses an empty GOCACHE, as the Bazel tests
// //packages/envoy:code_rules_vet_<n> do, each with a GOCACHE of its own under its TEST_TMPDIR:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; status=$?; rm -rf -- "$dir"; [ "$status" -eq 0 ]
package gatenames

import (
	"fmt"
	"go/ast"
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
		Doc:       "reports a refuse… or within… name that a // comment line of internal/dispatch/api cites and that no package cmd/dispatch reaches (for api's non-test files) or api's test build reaches (for its test files) declares, and that gatenames.TSGateNames does not admit",
		Run:       func(pass *analysis.Pass) (any, error) { return nil, run(pass, tsGateNames) },
		FactTypes: []analysis.Fact{new(declared), new(cited)},
	}
}

const (
	// apiPackage is the package whose comments the rule reads, and rootPackage the program whose
	// pass judges the comments of its non-test files.
	apiPackage  = routes.APIPackage
	rootPackage = report.ModulePath + "/cmd/dispatch"
)

// TSGateNames is each refuse… or within… name that a comment of api cites and that only a .ts or
// .tsx file of the repository declares, keyed by the name, with that file's path from the
// repository's root. TestEveryTSGateNameIsDeclared (internal/dispatch/api/comment_names_test.go)
// reads each file it names, refuses one that is no .ts or .tsx file, and finds the name declared
// there outside comment lines; under Bazel that test reads only the files its target declares, so
// whoever adds an entry declares its file there.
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

// cited is the package fact of api: the citations of its non-test files, in the order of the
// files' names and their lines.
type cited struct {
	Citations []Citation
}

func (*cited) AFact() {}

func (c *cited) String() string {
	if len(c.Citations) == 0 {
		return "cites nothing"
	}
	parts := make([]string, 0, len(c.Citations))
	for _, citation := range c.Citations {
		parts = append(parts, citation.Name+" at "+citation.Site.String())
	}
	return "cites " + strings.Join(parts, ", ")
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
	names := declaredNames(pass)
	// No package imports a main package, a test's generated one among them, so its names serve no
	// pass and it exports none.
	if pass.Pkg.Name() != "main" && len(names) > 0 {
		pass.ExportPackageFact(&declared{Names: names})
	}
	switch pass.Pkg.Path() {
	case apiPackage:
		source, tests, err := citations(pass)
		if err != nil {
			return err
		}
		// A position means nothing outside this pass, so the fact carries each citation's site
		// alone, which cmd/dispatch's pass reports at.
		carried := make([]Citation, len(source))
		for index, citation := range source {
			carried[index] = Citation{Name: citation.Name, Site: citation.Site}
		}
		pass.ExportPackageFact(&cited{Citations: carried})
		if !slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return isTest(pass.Fset.File(file.Pos()).Name()) }) {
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

// citations is each citation of the pass's .go files and of those the build leaves out, those of
// non-test files and those of test files apart, each in the order of the files' names and their
// lines.
func citations(pass *analysis.Pass) (source, tests []Citation, err error) {
	type file struct {
		name  string
		lines *token.File
	}
	var files []file
	directory := ""
	for _, syntax := range pass.Files {
		name := pass.Fset.File(syntax.Pos()).Name()
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		files = append(files, file{name: name, lines: pass.Fset.File(syntax.Pos())})
		if site, ok := report.SiteOf(pass, syntax.Package); ok {
			directory = path.Dir(site.Path)
		}
	}
	if directory == "" {
		return nil, nil, nil
	}
	for _, name := range pass.IgnoredFiles {
		if strings.HasSuffix(name, ".go") {
			files = append(files, file{name: name})
		}
	}
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(filepath.Base(a.name), filepath.Base(b.name)) })
	for _, file := range files {
		content, err := pass.ReadFile(file.name)
		if err != nil {
			return nil, nil, fmt.Errorf("gatenames: read %s: %w", file.name, err)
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
				if isTest(file.name) {
					tests = append(tests, citation)
				} else {
					source = append(source, citation)
				}
			}
		}
	}
	return source, tests, nil
}

// isTest is whether the file named name is a test file.
func isTest(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}
