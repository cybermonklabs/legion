package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// moveTwinFiles carries each program file that the build tags leave out, such as a file under
// //go:build !testhooks, to the package its twins go to. Its twins are the declarations of the
// same names in the files that the tags admit. The mover type-checks only the build of its tags, so
// it reads such a file by its syntax alone, and a file it cannot carry stops the move with its name.
// It returns one line for each such file: where the file goes, or why it stops the move.
func (rw *rewriter) moveTwinFiles(root string, out fileChanges) ([]string, error) {
	var report, refusals []string
	for _, name := range rw.p.leftOut {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		dest, content, err := rw.twinFile(root, name)
		if err != nil {
			line := fmt.Sprintf("file built only without the tags the mover reads: %s stops the move: %v", name, err)
			report = append(report, line)
			refusals = append(refusals, line)
			continue
		}
		report = append(report, fmt.Sprintf("file built only without the tags the mover reads: %s goes to %s with its twins", name, dest))
		original := filepath.Join(packageDir(root, rw.p.home()), name)
		if dest == rw.p.home() {
			if content != nil {
				out[original] = content
			}
			continue
		}
		if err := out.createOrMerge(filepath.Join(packageDir(root, dest), name), content); err != nil {
			return report, err
		}
		out[original] = nil
	}
	if len(refusals) != 0 {
		return report, errors.New(strings.Join(refusals, "\n"))
	}
	return report, nil
}

// twinFile returns the destination of the left-out file name and its source there. For a file
// that stays in the source package, the source is nil where nothing in it changes.
func (rw *rewriter) twinFile(root, name string) (string, []byte, error) {
	src, err := os.ReadFile(filepath.Join(packageDir(root, rw.p.home()), name))
	if err != nil {
		return "", nil, err
	}
	fset := token.NewFileSet()
	// The parser resolves each name the file declares to the innermost declaration in scope, which
	// tells a local name from a package name of the same spelling.
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return "", nil, err
	}
	twins := map[string]*decl{}
	for _, d := range rw.p.decls {
		if d.recv != "" {
			twins[d.recv+"."+d.names[0]] = d
			continue
		}
		for _, n := range d.names {
			twins[n] = d
		}
	}
	// The file's own declarations, each with its twin's object.
	own := map[*ast.Ident]types.Object{}
	dest := ""
	setDest := func(key string, id *ast.Ident) error {
		twin := twins[key]
		if twin == nil {
			return fmt.Errorf("it declares %s, which no file the tags admit declares", key)
		}
		if dest != "" && rw.dest[twin] != dest {
			return fmt.Errorf("its twins go to %s and to %s", dest, rw.dest[twin])
		}
		dest = rw.dest[twin]
		var obj types.Object
		if fn, ok := twin.node.(*ast.FuncDecl); ok {
			obj = rw.p.info.Defs[fn.Name]
		} else {
			obj = rw.p.types.Scope().Lookup(id.Name)
		}
		if obj == nil {
			return fmt.Errorf("the twin of %s has no object", key)
		}
		own[id] = obj
		return nil
	}
	for _, node := range f.Decls {
		switch n := node.(type) {
		case *ast.FuncDecl:
			key := n.Name.Name
			if n.Recv != nil {
				key = receiver(n) + "." + key
			}
			if n.Name.Name == "init" {
				return "", nil, errors.New("it declares an init function, which has no twin to follow")
			}
			if err := setDest(key, n.Name); err != nil {
				return "", nil, err
			}
		case *ast.GenDecl:
			for _, spec := range n.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if err := setDest(s.Name.Name, s.Name); err != nil {
						return "", nil, err
					}
				case *ast.ValueSpec:
					for _, id := range s.Names {
						if id.Name == "_" {
							return "", nil, errors.New("it declares a blank name, which has no twin to follow")
						}
						if err := setDest(id.Name, id); err != nil {
							return "", nil, err
						}
					}
				}
			}
		}
	}
	if dest == "" {
		dest = rw.p.home()
	}
	t := twinRewrite{rw: rw, fset: fset, file: f, dest: dest, own: own, imports: map[string]string{}}
	if err := t.rewrite(); err != nil {
		return "", nil, err
	}
	content, err := t.render(src)
	if err != nil {
		return "", nil, err
	}
	if dest == rw.p.home() && bytes.Equal(content, src) {
		return dest, nil, nil
	}
	return dest, content, nil
}

type twinRewrite struct {
	rw    *rewriter
	fset  *token.FileSet
	file  *ast.File
	dest  string
	own   map[*ast.Ident]types.Object
	edits []sourceEdit
	// imports are the packages the rewritten file names, by local name, and specs the import lines
	// of the file as written. kept holds the blank and dot imports, which no selector names: a blank
	// import runs its package's initializer, and a dot import names that package's declarations
	// without a qualifier.
	imports map[string]string
	specs   map[string]string
	kept    []string
	// topLevel holds the file's declarations outside functions, skip the identifiers that declare a
	// name or name a field, and receivers the identifiers of receiver types.
	topLevel    map[any]bool
	skip        map[*ast.Ident]bool
	receivers   map[*ast.Ident]bool
	importNames map[string]string
	refusals    []string
}

type sourceEdit struct {
	start, end int
	text       string
}

func (t *twinRewrite) offset(pos token.Pos) int { return t.fset.Position(pos).Offset }

func (t *twinRewrite) replace(id *ast.Ident, text string) {
	if text != id.Name {
		t.edits = append(t.edits, sourceEdit{t.offset(id.Pos()), t.offset(id.End()), text})
	}
}

// qualified names the declaration of name in package pkg from the destination.
func (t *twinRewrite) qualified(pkg, name string) string {
	if pkg == t.dest {
		return name
	}
	alias := packageName(pkg)
	t.imports[alias] = t.rw.packagePath(pkg)
	return alias + "." + name
}

// importedName gives the name of the package of path. The last part of a path is not always that
// name: github.com/jackc/pgx/v5 is package pgx.
func (rw *rewriter) importedName(path string) string {
	for _, pkg := range rw.p.types.Imports() {
		if pkg.Path() == path {
			return pkg.Name()
		}
	}
	dir, base := filepath.Split(path)
	if number, ok := strings.CutPrefix(base, "v"); ok && dir != "" && strings.Trim(number, "0123456789") == "" {
		return filepath.Base(dir)
	}
	return base
}

func (t *twinRewrite) rewrite() error {
	t.skip, t.receivers, t.topLevel = map[*ast.Ident]bool{}, map[*ast.Ident]bool{}, map[any]bool{}
	t.importNames, t.specs = map[string]string{}, map[string]string{}
	for _, spec := range t.file.Imports {
		path := importPath(spec)
		if spec.Name != nil && (spec.Name.Name == "_" || spec.Name.Name == ".") {
			t.kept = append(t.kept, spec.Name.Name+" "+strconv.Quote(path))
			continue
		}
		alias := t.rw.importedName(path)
		text := strconv.Quote(path)
		if spec.Name != nil {
			alias = spec.Name.Name
			text = alias + " " + text
		}
		t.importNames[alias] = path
		t.specs[alias] = text
	}
	for _, d := range t.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			t.topLevel[d] = true
		case *ast.GenDecl:
			for _, s := range d.Specs {
				t.topLevel[s] = true
			}
		}
	}
	declare := func(id *ast.Ident) { t.skip[id] = true }
	ast.Inspect(t.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Recv != nil {
				ast.Inspect(n.Recv.List[0].Type, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok {
						t.receivers[id] = true
					}
					return true
				})
			}
		case *ast.Field:
			for _, id := range n.Names {
				declare(id)
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, x := range n.Lhs {
					if id, ok := x.(*ast.Ident); ok {
						declare(id)
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, x := range []ast.Expr{n.Key, n.Value} {
					if id, ok := x.(*ast.Ident); ok {
						declare(id)
					}
				}
			}
		case *ast.DeclStmt:
			ast.Inspect(n, func(m ast.Node) bool {
				switch s := m.(type) {
				case *ast.ValueSpec:
					for _, id := range s.Names {
						declare(id)
					}
				case *ast.TypeSpec:
					declare(s.Name)
				}
				return true
			})
		case *ast.LabeledStmt:
			t.skip[n.Label] = true
		case *ast.BranchStmt:
			if n.Label != nil {
				t.skip[n.Label] = true
			}
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); ok {
				t.skip[id] = true
			}
		case *ast.ImportSpec:
			if n.Name != nil {
				t.skip[n.Name] = true
			}
		}
		return true
	})
	t.skip[t.file.Name] = true
	for _, d := range t.file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		ast.Inspect(d, t.walk)
	}
	if len(t.refusals) != 0 {
		slices.Sort(t.refusals)
		return errors.New(strings.Join(slices.Compact(t.refusals), "; "))
	}
	return nil
}

// local reports whether id names a declaration inside one of the file's functions. A local name
// hides a package name of the same spelling only inside its own block. A name the parser leaves
// unresolved is declared in another file of the package, or is predeclared.
func (t *twinRewrite) local(id *ast.Ident) bool {
	return id.Obj != nil && !t.topLevel[id.Obj.Decl]
}

func (t *twinRewrite) walk(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		if x, ok := n.X.(*ast.Ident); ok && !t.local(x) && t.importNames[x.Name] != "" {
			// A qualified name of another package: inside that package it loses its qualifier.
			if t.importNames[x.Name] == t.rw.packagePath(t.dest) {
				t.edits = append(t.edits, sourceEdit{t.offset(x.Pos()), t.offset(n.Sel.Pos()), ""})
			} else {
				t.imports[x.Name] = t.importNames[x.Name]
			}
			return false
		}
		// A method of the api server that moves or takes a new name cannot be followed by syntax
		// alone.
		for _, d := range t.rw.p.decls {
			if d.recv != t.rw.p.serverName() || d.names[0] != n.Sel.Name {
				continue
			}
			obj := t.rw.p.info.Defs[d.node.(*ast.FuncDecl).Name]
			if t.rw.dest[d] != t.dest || obj != nil && t.rw.renamed(obj) != n.Sel.Name {
				t.refusals = append(t.refusals, fmt.Sprintf("it calls %s, a method of the server that goes to %s", n.Sel.Name, t.rw.dest[d]))
			}
		}
		ast.Inspect(n.X, t.walk)
		return false
	case *ast.CompositeLit:
		if id, ok := n.Type.(*ast.Ident); ok && id.Name == t.rw.p.serverName() && !t.local(id) && t.dest != t.rw.p.home() {
			t.refusals = append(t.refusals, "it writes a literal of the server")
		}
	case *ast.Ident:
		t.use(n)
	}
	return true
}

// use rewrites one identifier of the file that may name a declaration of the api package.
func (t *twinRewrite) use(id *ast.Ident) {
	if obj, ok := t.own[id]; ok {
		t.replace(id, t.rw.renamed(obj))
		return
	}
	if t.skip[id] || t.local(id) {
		return
	}
	obj := t.rw.p.types.Scope().Lookup(id.Name)
	if obj == nil {
		return
	}
	d := t.rw.p.declOf(obj)
	if d == nil {
		return
	}
	if d == t.rw.server && id.Name == t.rw.p.serverName() {
		switch {
		case t.dest == "api":
		case t.receivers[id] || t.dest == "core":
			t.replace(id, "Server")
		default:
			t.replace(id, t.qualified("core", "Server"))
		}
		return
	}
	to, name := t.rw.dest[d], t.rw.renamed(obj)
	switch {
	case to == t.dest:
		t.replace(id, name)
	case to == "core" || t.dest == "api":
		t.replace(id, t.qualified(to, name))
	default:
		t.refusals = append(t.refusals, fmt.Sprintf("it names %s, which goes to %s while the file goes to %s", id.Name, to, t.dest))
	}
}

// render applies the edits and writes the file in the destination package with the imports it
// names.
func (t *twinRewrite) render(src []byte) ([]byte, error) {
	slices.SortFunc(t.edits, func(a, b sourceEdit) int { return a.start - b.start })
	start := t.offset(t.file.Name.End())
	for _, d := range t.file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			start = t.offset(g.End())
		}
	}
	var body bytes.Buffer
	at := start
	for _, e := range t.edits {
		if e.start < at {
			return nil, fmt.Errorf("overlapping edits at offset %d", e.start)
		}
		body.Write(src[at:e.start])
		body.WriteString(e.text)
		at = e.end
	}
	body.Write(src[at:])
	var out bytes.Buffer
	out.Write(src[:t.offset(t.file.Package)])
	name := packageName(t.dest)
	if t.dest == t.rw.p.home() {
		name = t.file.Name.Name
	}
	out.WriteString("package " + name + "\n")
	var specs []string
	for alias, path := range t.imports {
		if path == t.rw.packagePath(t.dest) {
			continue
		}
		spec, ok := t.specs[alias]
		if !ok || t.importNames[alias] != path {
			spec = strconv.Quote(path)
		}
		specs = append(specs, spec)
	}
	self := specPath(strconv.Quote(t.rw.packagePath(t.dest)))
	for _, spec := range t.kept {
		if specPath(spec) != self {
			specs = append(specs, spec)
		}
	}
	slices.SortFunc(specs, func(a, b string) int { return strings.Compare(specPath(a), specPath(b)) })
	if len(specs) != 0 {
		out.WriteString("\nimport (\n\t" + strings.Join(specs, "\n\t") + "\n)\n")
	}
	out.Write(body.Bytes())
	return format.Source(out.Bytes())
}

func specPath(spec string) string {
	_, path, _ := strings.Cut(spec, `"`)
	return path
}
