package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"sort"
	"strings"
)

type srcFile struct {
	path      string
	dir       string
	scope     bool
	src       []byte
	lines     []string
	ids       [][]string
	functions []string
	ordinals  []int
	ast       *ast.File
	tf        *token.File
	pkgName   string
}

type funcDecl struct {
	name, recv string
	pkgName    string
	fd         *ast.FuncDecl
	f          *srcFile
	durPos     []int
	durNames   []string
	wrapper    bool
}

func (d *funcDecl) qual() string {
	if d.recv != "" {
		return d.recv + "." + d.name
	}
	return d.name
}

type varRef struct {
	spec    *ast.ValueSpec
	i       int
	f       *srcFile
	isConst bool
}

// pkgIndex is one directory's declarations. fields holds the fields of its
// struct types by each name they declare: typeOf and fieldOf both look a
// selector up there where its receiver's type is not shown.
type pkgIndex struct {
	dir            string
	files          []*srcFile
	funcs          map[string][]*funcDecl
	types          map[string]*ast.TypeSpec
	vars           map[string]varRef
	fields         map[string][]*ast.Field
	clockCache     map[*ast.FuncDecl]map[*ast.Object]bool
	elapsedFields  map[fieldKey]bool
	returnsElapsed map[*funcDecl]bool
}

// parsePackages parses each of paths into the package of its directory, and
// exits 2, after naming each file that does not parse, when one does not.
func parsePackages(paths []string, blobs map[string][]byte) ([]string, map[string]*pkgIndex) {
	fset := token.NewFileSet()
	pkgs := map[string]*pkgIndex{}
	var dirs []string
	parseFailed := false
	for _, p := range paths {
		f := &srcFile{path: p, dir: path.Dir(p), scope: strings.HasSuffix(p, "_test.go"), src: blobs[p]}
		af, err := parser.ParseFile(fset, p, f.src, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "census: parse error: %v\n", err)
			parseFailed = true
			continue
		}
		f.ast = af
		f.tf = fset.File(af.Pos())
		f.pkgName = af.Name.Name
		pk := pkgs[f.dir]
		if pk == nil {
			pk = &pkgIndex{dir: f.dir, funcs: map[string][]*funcDecl{}, types: map[string]*ast.TypeSpec{},
				vars: map[string]varRef{}, fields: map[string][]*ast.Field{}, clockCache: map[*ast.FuncDecl]map[*ast.Object]bool{}}
			pkgs[f.dir] = pk
			dirs = append(dirs, f.dir)
		}
		pk.files = append(pk.files, f)
	}
	if parseFailed {
		os.Exit(2)
	}
	sort.Strings(dirs)
	return dirs, pkgs
}

// analyze indexes the package's declarations, then finds the pattern lines
// of its scope files and its helpers (P6), which those lines make.
func (pk *pkgIndex) analyze() {
	pk.index()
	pk.markReturnsElapsed()
	pk.elapsedFields = pk.elapsedFieldDecls()
	for _, f := range pk.files {
		if f.scope {
			f.matchLines(map[string]map[int]bool{"P9": pk.p9Lines(f), "P23": pk.p23Lines(f)})
		}
	}
	pk.markWrappers()
}

func collapse(b []byte) string {
	return strings.Join(strings.Fields(string(b)), " ")
}

func baseName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return baseName(e.X)
	case *ast.ParenExpr:
		return baseName(e.X)
	case *ast.IndexExpr:
		return baseName(e.X)
	case *ast.IndexListExpr:
		return baseName(e.X)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			return x.Name + "." + e.Sel.Name
		}
	}
	return ""
}

func isDuration(e ast.Expr) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "time" && s.Sel.Name == "Duration"
}

func timeSel(e ast.Expr, names map[string]bool) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "time" && x.Obj == nil && names[s.Sel.Name]
}

func unwrapCallee(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
}

func (pk *pkgIndex) index() {
	for _, f := range pk.files {
		for _, decl := range f.ast.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				fd := &funcDecl{name: d.Name.Name, pkgName: f.pkgName, fd: d, f: f}
				if d.Recv != nil && len(d.Recv.List) > 0 {
					fd.recv = baseName(d.Recv.List[0].Type)
				}
				pos := 0
				for _, field := range d.Type.Params.List {
					n := len(field.Names)
					if n == 0 {
						n = 1
					}
					if isDuration(field.Type) {
						for k := range n {
							fd.durPos = append(fd.durPos, pos+k)
							name := "_"
							if len(field.Names) > 0 {
								name = field.Names[k].Name
							}
							fd.durNames = append(fd.durNames, name)
						}
					}
					pos += n
				}
				pk.funcs[fd.name] = append(pk.funcs[fd.name], fd)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						pk.types[s.Name.Name] = s
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, field := range st.Fields.List {
								if len(field.Names) == 0 {
									n := embeddedName(field.Type)
									pk.fields[n] = append(pk.fields[n], field)
								}
								for _, nm := range field.Names {
									pk.fields[nm.Name] = append(pk.fields[nm.Name], field)
								}
							}
						}
					case *ast.ValueSpec:
						for i, nm := range s.Names {
							pk.vars[nm.Name] = varRef{spec: s, i: i, f: f, isConst: d.Tok == token.CONST}
						}
					}
				}
			}
		}
	}
}

func (pk *pkgIndex) isPackage(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	_, isVar := pk.vars[id.Name]
	return !isVar
}

func inspectNoSel(e ast.Node, visit func(ast.Node) bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if !visit(n) {
			return false
		}
		if s, ok := n.(*ast.SelectorExpr); ok {
			inspectNoSel(s.X, visit)
			return false
		}
		return true
	})
}

func (pk *pkgIndex) sourceFile(name string) *srcFile {
	for _, f := range pk.files {
		if f.path == name {
			return f
		}
	}
	panic("source file not indexed: " + name)
}
