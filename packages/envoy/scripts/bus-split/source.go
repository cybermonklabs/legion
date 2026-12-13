package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

// A declaration is one top-level declaration of a Go file with the bytes that move with it: from
// the first comment line above it that follows the declaration before it, to the end of its last
// line, a comment on that line included.
type declaration struct {
	key        string
	text       string
	start, end int
	node       ast.Decl
}

// An importSpec is one import of a file: its alias as written ("" for none), the name its
// declarations qualify with, its path, its source text, and its group, the run of imports a blank
// line ends.
type importSpec struct {
	alias, name, path string
	text              string
	group             int
}

// identity is how replay compares two files' imports.
func (s importSpec) identity() string {
	if s.alias == "" {
		return strconv.Quote(s.path)
	}
	return s.alias + " " + strconv.Quote(s.path)
}

// A goFile is a Go file in the parts the split moves: the text before its imports, its imports, its
// other declarations, and the text after the last of them.
type goFile struct {
	fset         *token.FileSet
	file         *ast.File
	header       string
	imports      []importSpec
	declarations []declaration
	trailer      string
}

func parseGo(name string, src []byte) (*goFile, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	tf := fset.File(f.Package)
	line := tf.Line
	lineStart := func(l int) int { return tf.Offset(tf.LineStart(l)) }
	lineEnd := func(l int) int {
		if l >= tf.LineCount() {
			return len(src)
		}
		return lineStart(l + 1)
	}
	g := &goFile{fset: fset, file: f}
	prev := line(f.Name.End())
	headerEnd := lineEnd(prev)
	comments := f.Comments
	group := -1
	for _, d := range f.Decls {
		first := line(d.Pos())
		if first <= prev {
			return nil, fmt.Errorf("%s:%d: a declaration begins on the line the one before it ends on", name, first)
		}
		for len(comments) > 0 && comments[0].Pos() < d.Pos() {
			if l := line(comments[0].Pos()); l > prev && l < first {
				first = l
			}
			comments = comments[1:]
		}
		last := line(d.End())
		for len(comments) > 0 && line(comments[0].Pos()) <= last {
			last = max(last, line(comments[0].End()))
			comments = comments[1:]
		}
		prev = last
		gen, isGen := d.(*ast.GenDecl)
		if !isGen || gen.Tok != token.IMPORT {
			g.declarations = append(g.declarations, declaration{
				key: declarationKey(d), text: string(src[lineStart(first):lineEnd(last)]),
				start: lineStart(first), end: lineEnd(last), node: d,
			})
			continue
		}
		if len(g.imports) == 0 {
			headerEnd = lineStart(line(gen.Pos()))
		}
		specEnd := 0
		for i, s := range gen.Specs {
			spec := s.(*ast.ImportSpec)
			from := spec.Pos()
			if spec.Doc != nil {
				from = spec.Doc.Pos()
			}
			if i == 0 || line(from) > specEnd+1 {
				group++
			}
			specEnd = line(spec.End())
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, fmt.Errorf("%s: import %s: %w", name, spec.Path.Value, err)
			}
			imp := importSpec{name: packageName(path), path: path, text: string(src[tf.Offset(from):lineEnd(specEnd)]), group: group}
			if spec.Name != nil {
				imp.alias, imp.name = spec.Name.Name, spec.Name.Name
			}
			g.imports = append(g.imports, imp)
		}
	}
	g.header = string(src[:headerEnd])
	g.trailer = string(src[lineEnd(prev):])
	return g, nil
}

// declarationKey is the key split.json names a declaration by: a function's name, a method's
// receiver type and name (Receiver.Name), and a const, var or type group's first name.
func declarationKey(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name
		}
		return receiverName(d.Recv.List[0].Type) + "." + d.Name.Name
	case *ast.GenDecl:
		if len(d.Specs) == 0 {
			return d.Tok.String() + " ()"
		}
		switch s := d.Specs[0].(type) {
		case *ast.TypeSpec:
			return s.Name.Name
		case *ast.ValueSpec:
			return s.Names[0].Name
		}
	}
	return ""
}

func receiverName(t ast.Expr) string {
	for {
		switch e := t.(type) {
		case *ast.StarExpr:
			t = e.X
		case *ast.ParenExpr:
			t = e.X
		case *ast.IndexExpr:
			t = e.X
		case *ast.IndexListExpr:
			t = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// packageName is the name a package is imported under when its import gives none: the last
// element of its path, past a major version element (/v2) or suffix (gopkg.in's .v3), without the
// .go suffix or go- prefix a repository's name can carry (github.com/nats-io/nats.go is package
// nats). The type check below marks an import whose package is named otherwise as unused.
func packageName(path string) string {
	elems := strings.Split(path, "/")
	name := elems[len(elems)-1]
	if len(elems) > 1 && majorVersion(name) {
		name = elems[len(elems)-2]
	}
	if i := strings.LastIndex(name, ".v"); i > 0 && majorVersion(name[i+1:]) {
		name = name[:i]
	}
	return strings.TrimPrefix(strings.TrimSuffix(name, ".go"), "go-")
}

func majorVersion(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	_, err := strconv.Atoi(s[1:])
	return err == nil
}

// stubImporter type-checks a package without its dependencies: each import is an empty package of
// the name packageName reads, but the packages in checked, which are type-checked from source.
// Every name of an empty package is undefined, which the check reports and passes over; what it
// still resolves is each import's name, and every name of a checked package.
type stubImporter struct {
	checked map[string]*types.Package
	stubs   map[string]*types.Package
}

func (s *stubImporter) Import(path string) (*types.Package, error) {
	if p, ok := s.checked[path]; ok {
		return p, nil
	}
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if p, ok := s.stubs[path]; ok {
		return p, nil
	}
	p := types.NewPackage(path, packageName(path))
	p.MarkComplete()
	if s.stubs == nil {
		s.stubs = map[string]*types.Package{}
	}
	s.stubs[path] = p
	return p, nil
}

// typeCheck checks files as one package, passing over every error, and returns what it resolved.
func typeCheck(path string, fset *token.FileSet, files []*ast.File, imports *stubImporter, info *types.Info) *types.Package {
	conf := types.Config{Importer: imports, Error: func(error) {}, FakeImportC: true}
	pkg, _ := conf.Check(path, fset, files, info)
	return pkg
}

// importUses is, for each declaration of g, the indexes in g.imports of the imports it names.
// It refuses a dot import, whose names no selector shows, and an import no declaration names,
// whose package is named other than packageName reads; a blank import is named by none.
func (g *goFile) importUses() ([]map[int]bool, error) {
	info := &types.Info{
		Defs:      map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{},
		Uses:      map[*ast.Ident]types.Object{},
	}
	typeCheck(g.file.Name.Name, g.fset, []*ast.File{g.file}, &stubImporter{}, info)
	spec := map[types.Object]int{}
	for i, s := range g.file.Imports {
		if s.Name != nil && s.Name.Name == "." {
			return nil, fmt.Errorf("the dot import of %s names nothing a selector shows", s.Path.Value)
		}
		if obj := info.Defs[s.Name]; s.Name != nil && obj != nil {
			spec[obj] = i
		} else if obj := info.Implicits[s]; obj != nil {
			spec[obj] = i
		}
	}
	uses := make([]map[int]bool, len(g.declarations))
	named := map[int]bool{}
	for ident, obj := range info.Uses {
		i, ok := spec[obj]
		if !ok {
			continue
		}
		named[i] = true
		for d := range g.declarations {
			if n := g.declarations[d].node; ident.Pos() >= n.Pos() && ident.Pos() < n.End() {
				if uses[d] == nil {
					uses[d] = map[int]bool{}
				}
				uses[d][i] = true
				break
			}
		}
	}
	for i, imp := range g.imports {
		if imp.name != "_" && !named[i] {
			return nil, fmt.Errorf("no declaration names the import of %q as %s: give the import the name of its package", imp.path, imp.name)
		}
	}
	return uses, nil
}

// buildConstraint is the expression of a Go file's //go:build line, or nil where it has none.
func buildConstraint(src []byte) (constraint.Expr, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) {
				return constraint.Parse(c.Text)
			}
		}
	}
	return nil, nil
}
