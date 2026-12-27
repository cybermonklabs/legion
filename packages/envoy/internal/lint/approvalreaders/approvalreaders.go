package approvalreaders

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name: "approvalreaders",
	Doc: "reports a declaration of a non-test file that holds model.ArtifactReview, and a non-test file outside the packages approvalreaders.Excluded names whose string names artifact_reviews, " +
		"in which no anchor of its package's approvalreaders_exemptions.go starts, and an anchor of that table that names no non-test file of the package, repeats another, " +
		"or cites text its file, or for *.go the package's non-test files, does not hold or holds more than once",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass) },
}

// exemptionFile is a package's table of approval reader anchors. Each //approvalreaders:exempt row
// names an anchor's ID, the non-test Go file of the package it stands in, or anyFile, and the text
// that stands there once.
const (
	exemptionFile      = "approvalreaders_exemptions.go"
	exemptionDirective = "//approvalreaders:exempt"
	anyFile            = "*.go"
)

type anchor struct {
	at             token.Pos
	id, file, text string
}

var Excluded = map[string]string{
	report.ModulePath + "/internal/lint": "the code-rule analyzers name the tables their rules are about, and read no row of artifact_reviews",
}

const (
	modelPath  = report.ModulePath + "/internal/dispatch/model"
	reviewName = "ArtifactReview"
	fileRoot   = "envoy/"
)

var reviewTable = sqltext.TablePattern("artifact_reviews")

var (
	namesTable   = regexp.MustCompile(`(?:^|[^\w.])` + reviewTable)
	selectsTable = regexp.MustCompile(`\b(?:from|join)\s+` + reviewTable)
)

type unit struct {
	name       string
	start, end token.Pos
}

type reading struct {
	pos      token.Pos
	in, text string
}

func run(pass *analysis.Pass) error {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	files := map[*token.File]*ast.File{}
	names := map[*ast.File]string{}
	var sources []*ast.File
	for _, file := range pass.Files {
		filename := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(filename, "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		files[pass.Fset.File(file.Pos())] = file
		names[file] = fileRoot + site.Path
		sources = append(sources, file)
	}
	if len(files) == 0 {
		return nil
	}
	dir := strings.TrimPrefix(strings.TrimPrefix(pass.Pkg.Path(), report.ModulePath), "/")
	table := path.Join("packages/envoy", dir, exemptionFile)
	offsets := anchorOffsets(pass, sources, names, dir, table, packageAnchors(pass, sources, names, dir))
	anchoredWithin := func(file *ast.File, start, end token.Pos) bool {
		from, to := pass.Fset.PositionFor(start, false).Offset, pass.Fset.PositionFor(end, false).Offset
		return slices.ContainsFunc(offsets[names[file]], func(offset int) bool { return offset >= from && offset < to })
	}
	fileOf := func(pos token.Pos) *ast.File { return files[pass.Fset.File(pos)] }

	type holding struct {
		pos  token.Pos
		what string
	}
	var found []holding
	for ident, object := range pass.TypesInfo.Defs {
		if object == nil || fileOf(ident.Pos()) == nil {
			continue
		}
		switch object := object.(type) {
		case *types.TypeName:
			if !isReview(object) && reaches(object.Type(), map[*types.Named]bool{}) {
				found = append(found, holding{ident.Pos(), "type " + object.Name()})
			}
		case *types.Var:
			if !object.IsField() && object.Name() != "_" && reaches(object.Type(), nil) {
				found = append(found, holding{ident.Pos(), "var " + object.Name() + " " + types.TypeString(object.Type(), byName)})
			}
		}
	}
	for expression, value := range pass.TypesInfo.Types {
		if value.IsType() && fileOf(expression.Pos()) != nil && reaches(value.Type, nil) {
			found = append(found, holding{expression.Pos(), types.TypeString(value.Type, byName)})
		}
	}
	slices.SortFunc(found, func(a, b holding) int { return cmp.Compare(a.pos, b.pos) })
	reported := map[token.Pos]bool{}
	for _, held := range found {
		file := fileOf(held.pos)
		declared := unitAt(file, held.pos)
		if reported[declared.start] || anchoredWithin(file, declared.start, declared.end) {
			continue
		}
		reported[declared.start] = true
		report.Reportf(pass, declared.start, "%s holds model.ArtifactReview (%s), and no approval reader anchor stands in it: give %s (%s) an anchor whose text stands in it",
			declared.name, held.what, exemptionFile, table)
	}

	if excluded(pass.Pkg.Path()) {
		return nil
	}
	readings := map[*ast.File][]reading{}
	for _, file := range folded.Files {
		if file.Test || names[file.Syntax] == "" {
			continue
		}
		for _, statement := range file.Statements() {
			if namesTable.MatchString(statement.Text) {
				readings[file.Syntax] = append(readings[file.Syntax], reading{statement.Expr.Pos(), cmp.Or(statement.Function, statement.Value, "outside a function"), statement.Text})
			}
		}
	}
	for expression, value := range pass.TypesInfo.Types {
		file := fileOf(expression.Pos())
		if file == nil || value.Value == nil || value.Value.Kind() != constant.String {
			continue
		}
		if text := sqltext.Collapse(constant.StringVal(value.Value)); namesTable.MatchString(text) {
			readings[file] = append(readings[file], reading{expression.Pos(), unitAt(file, expression.Pos()).name, text})
		}
	}
	for file, read := range readings {
		if len(offsets[names[file]]) > 0 {
			continue
		}
		first := slices.MinFunc(read, func(a, b reading) int { return cmp.Compare(a.pos, b.pos) })
		how := "names artifact_reviews where the rule cannot place it after a from or a join"
		if selectsTable.MatchString(first.text) {
			how = "selects from artifact_reviews"
		}
		report.Reportf(pass, first.pos, "%s %s, in %s: %q, and no approval reader anchor stands in the file: give %s (%s) an anchor whose text stands in the file",
			names[file], how, first.in, first.text, exemptionFile, table)
	}
	return nil
}

// packageAnchors reads the anchors of the package's exemptionFile, reporting each row that names
// no non-test Go file of the package, or anyFile, and each row that repeats another.
func packageAnchors(pass *analysis.Pass, sources []*ast.File, names map[*ast.File]string, dir string) []anchor {
	rows := astread.PackageTable(pass, exemptionFile, exemptionDirective, 3)
	if len(rows) == 0 {
		return nil
	}
	if site, ok := report.SiteOf(pass, rows[0].At); !ok || site.Path != path.Join(dir, exemptionFile) {
		report.Reportf(pass, rows[0].At, "%s must be in its owning package directory", exemptionFile)
		return nil
	}
	production := map[string]bool{}
	for _, file := range sources {
		if name := strings.TrimPrefix(names[file], fileRoot); path.Dir(name) == dir && !slices.Contains(astread.AnalysisTables, path.Base(name)) {
			production[path.Base(name)] = true
		}
	}
	var anchors []anchor
	seen := map[[3]string]bool{}
	for _, row := range rows {
		id, file, text := row.Fields[0], row.Fields[1], row.Fields[2]
		if file != anyFile && (!strings.HasSuffix(file, ".go") || file == ".go" || strings.HasSuffix(file, "_test.go") || strings.ContainsAny(file, `/\`) || slices.Contains(astread.AnalysisTables, file)) {
			report.Reportf(pass, row.At, "an approval reader anchor must name a non-test .go basename or %s, not %q", anyFile, file)
			continue
		}
		key := [3]string{id, file, text}
		if seen[key] {
			report.Reportf(pass, row.At, "duplicate approval reader anchor %s for %s %q", id, file, text)
			continue
		}
		seen[key] = true
		if file != anyFile && !production[file] {
			report.Reportf(pass, row.At, "approval reader anchor %s for %s names no production file in this package", id, file)
			continue
		}
		anchors = append(anchors, anchor{at: row.At, id: id, file: file, text: text})
	}
	return anchors
}

// anchorOffsets finds where each anchor's text stands in the package's non-test files, by file
// name, reporting an anchor whose text does not stand in its file, or for anyFile in any of them,
// and an anchor whose text stands there more than once, which could anchor a reader it never meant.
// It reads only the files an anchor names, and never a package's analysis tables, whose rows quote
// the very text the anchors cite.
func anchorOffsets(pass *analysis.Pass, sources []*ast.File, names map[*ast.File]string, dir, table string, anchors []anchor) map[string][]int {
	offsets := map[string][]int{}
	stands := make([]int, len(anchors))
	for _, file := range sources {
		name := names[file]
		base := path.Base(name)
		if path.Dir(strings.TrimPrefix(name, fileRoot)) != dir || slices.Contains(astread.AnalysisTables, base) {
			continue
		}
		var named []int
		for i, anchor := range anchors {
			if anchor.file == anyFile || anchor.file == base {
				named = append(named, i)
			}
		}
		if len(named) == 0 {
			continue
		}
		content, err := pass.ReadFile(pass.Fset.File(file.Pos()).Name())
		if err != nil {
			report.Reportf(pass, file.Package, "the rule cannot read %s for its anchors: %v", name, err)
			continue
		}
		source := string(content)
		for _, i := range named {
			text := anchors[i].text
			for offset := 0; ; {
				index := strings.Index(source[offset:], text)
				if index < 0 {
					break
				}
				offsets[name] = append(offsets[name], offset+index)
				stands[i]++
				offset += index + len(text)
			}
		}
	}
	for i, anchor := range anchors {
		where := fileRoot + path.Join(dir, anchor.file)
		switch {
		case stands[i] == 0 && anchor.file == anyFile:
			report.Reportf(pass, anchor.at, "approval reader anchor %s (%s) cites %q, which no non-test file of %s holds: correct it in %s",
				anchor.id, table, anchor.text, fileRoot+dir+"/", exemptionFile)
		case stands[i] == 0:
			report.Reportf(pass, anchor.at, "approval reader anchor %s (%s) cites %q, which %s does not hold: correct it in %s",
				anchor.id, table, anchor.text, where, exemptionFile)
		case stands[i] > 1:
			report.Reportf(pass, anchor.at, "approval reader anchor %s cites %q, which stands %d times in %s: cite text that stands once",
				anchor.id, anchor.text, stands[i], where)
		}
	}
	return offsets
}

func excluded(path string) bool {
	for prefix := range Excluded {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func isReview(name *types.TypeName) bool {
	return name.Pkg() != nil && name.Pkg().Path() == modelPath && name.Name() == reviewName
}

func reaches(typ types.Type, entered map[*types.Named]bool) bool {
	switch typ := types.Unalias(typ).(type) {
	case *types.Named:
		if isReview(typ.Obj()) {
			return true
		}
		arguments := typ.TypeArgs()
		for index := range arguments.Len() {
			if reaches(arguments.At(index), entered) {
				return true
			}
		}
		pkg := typ.Obj().Pkg()
		if entered == nil || entered[typ] || pkg == nil || !report.InModule(pkg.Path()) {
			return false
		}
		entered[typ] = true
		return reaches(typ.Underlying(), entered)
	case *types.Struct:
		for index := range typ.NumFields() {
			if reaches(typ.Field(index).Type(), entered) {
				return true
			}
		}
	case *types.Pointer:
		return reaches(typ.Elem(), entered)
	case *types.Slice:
		return reaches(typ.Elem(), entered)
	case *types.Array:
		return reaches(typ.Elem(), entered)
	case *types.Chan:
		return reaches(typ.Elem(), entered)
	case *types.Map:
		return reaches(typ.Key(), entered) || reaches(typ.Elem(), entered)
	}
	return false
}

func byName(pkg *types.Package) string {
	return pkg.Name()
}

func unitAt(file *ast.File, pos token.Pos) unit {
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if pos >= decl.Pos() && pos < decl.End() {
				return unit{decl.Name.Name, decl.Pos(), decl.End()}
			}
		case *ast.GenDecl:
			if decl.Tok == token.IMPORT {
				continue
			}
			for _, spec := range decl.Specs {
				each := unit{start: decl.Pos(), end: decl.End()}
				if decl.Lparen.IsValid() {
					each.start, each.end = spec.Pos(), spec.End()
				}
				if pos < each.start || pos >= each.end {
					continue
				}
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					each.name = spec.Name.Name
				case *ast.ValueSpec:
					var declared []string
					for _, name := range spec.Names {
						declared = append(declared, name.Name)
					}
					each.name = strings.Join(declared, ", ")
				}
				return each
			}
		}
	}
	return unit{"outside a declaration", file.Pos(), file.End()}
}
