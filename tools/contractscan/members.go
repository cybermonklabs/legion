package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	goscanner "go/scanner"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// importSpec is one import of a file: the name it gives the package, "" where it names none, and
// its path.
type importSpec struct {
	name string
	path string
}

// fileCtx is what a type expression of a file resolves in: the file's package, its imports and
// the build `go list` finds those imports in.
type fileCtx struct {
	pkg *goPackage
	build
	imports []importSpec
}

// build is the context `go list` finds a file's imports in, as the scanned tree alone decides it:
// module, the absolute directory of the go.mod nearest above the file, up to the root, or "" where
// none is; work, the absolute path of the go.work nearest above that module, or above the file
// where it is in no module, up to the root, or "" where none is; and tags, the build tags,
// comma-separated as `go list -tags` takes them, under which the file compiles: "" for the default
// build.
type build struct {
	module string
	work   string
	tags   string
}

// goPackage is the file-level type declarations of one package, by name.
type goPackage struct {
	key   string
	types map[string][]*typeDecl
}

type typeDecl struct {
	spec *ast.TypeSpec
	ctx  *fileCtx
}

func (p *goPackage) add(file *ast.File, ctx *fileCtx) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				p.types[ts.Name.Name] = append(p.types[ts.Name.Name], &typeDecl{ts, ctx})
			}
		}
	}
}

// lexicalScope is an immutable link in the lexical environment active at a point in a file.
// Each local type declaration or type parameter adds a link pointing to the enclosing scope, so
// a declaration or struct captures its declaration-site bindings in one pointer.
type lexicalScope struct {
	parent    *lexicalScope
	name      string
	spec      *ast.TypeSpec // non-nil for a local type declaration; nil for a type parameter
	declScope *lexicalScope // scope in which spec.Type itself is evaluated
}

func pushTypeParams(parent *lexicalScope, list *ast.FieldList) *lexicalScope {
	if list == nil {
		return parent
	}
	scope := parent
	for _, field := range list.List {
		for _, name := range field.Names {
			if name.Name != "_" {
				scope = &lexicalScope{parent: scope, name: name.Name}
			}
		}
	}
	return scope
}

func pushTypeParamNames(parent *lexicalScope, names []string) *lexicalScope {
	scope := parent
	for _, name := range names {
		if name != "_" {
			scope = &lexicalScope{parent: scope, name: name}
		}
	}
	return scope
}

type kind int

const (
	kindStruct kind = iota
	kindOther
	kindUnknown
)

// resolved is what a type expression names: a struct, with the context its fields resolve in and
// the identity encoding/json tells it apart by; another kind of type; or a type the scan cannot
// read, with the reason.
type resolved struct {
	kind  kind
	strct *ast.StructType
	ctx   *fileCtx
	scope *lexicalScope
	key   string
	why   string
}

func specKey(spec *ast.TypeSpec) string { return fmt.Sprintf("%p", spec) }

var predeclared = map[string]bool{}

func init() {
	for _, name := range types.Universe.Names() {
		if _, ok := types.Universe.Lookup(name).(*types.TypeName); ok {
			predeclared[name] = true
		}
	}
}

// resolveType is what e, a type of a field of a struct in ctx and scope, names.
func (s *scanner) resolveType(e ast.Expr, ctx *fileCtx, scope *lexicalScope, depth int) resolved {
	if depth > 32 {
		return resolved{kind: kindUnknown, why: "its type is defined through more than 32 others"}
	}
	args := ""
	for {
		switch t := e.(type) {
		case *ast.ParenExpr:
			e = t.X
			continue
		case *ast.StarExpr:
			e = t.X
			continue
		case *ast.IndexExpr:
			args, e = "["+types.ExprString(t.Index)+"]", t.X
			continue
		case *ast.IndexListExpr:
			var list []string
			for _, index := range t.Indices {
				list = append(list, types.ExprString(index))
			}
			args, e = "["+strings.Join(list, ", ")+"]", t.X
			continue
		}
		break
	}
	switch t := e.(type) {
	case *ast.Ident:
		for cur := scope; cur != nil; cur = cur.parent {
			if cur.name != t.Name {
				continue
			}
			if cur.spec == nil {
				return resolved{kind: kindUnknown, why: "it is the type parameter " + t.Name}
			}
			return s.fromSpec(&typeDecl{cur.spec, ctx}, cur.declScope, args, depth)
		}
		if decls := ctx.pkg.types[t.Name]; len(decls) > 0 {
			return s.fromDecls(decls, args, depth)
		}
		if predeclared[t.Name] {
			return resolved{kind: kindOther}
		}
		return resolved{kind: kindUnknown, why: "its package declares no type " + t.Name}
	case *ast.SelectorExpr:
		qualifier, ok := t.X.(*ast.Ident)
		if !ok {
			return resolved{kind: kindUnknown, why: "it is no type name"}
		}
		pkg, err := s.loader.lookup(ctx, qualifier.Name)
		if err != nil {
			return resolved{kind: kindUnknown, why: err.Error()}
		}
		decls := pkg.types[t.Sel.Name]
		if len(decls) == 0 {
			return resolved{kind: kindUnknown, why: fmt.Sprintf("its package declares no type %s", t.Sel.Name)}
		}
		return s.fromDecls(decls, args, depth)
	case *ast.StructType:
		return resolved{kind: kindStruct, strct: t, ctx: ctx, scope: scope, key: fmt.Sprintf("%p", t)}
	}
	return resolved{kind: kindOther}
}

// fromDecls is the type a package declares under one name. Files that build under different
// constraints can each declare it; the scan reads it where every declaration says the same.
func (s *scanner) fromDecls(decls []*typeDecl, args string, depth int) resolved {
	firstType := canonicalType(decls[0].spec)
	for _, other := range decls[1:] {
		if canonicalType(other.spec) != firstType {
			return resolved{kind: kindUnknown, why: fmt.Sprintf("its package declares %s %d times, differently, under build constraints", decls[0].spec.Name.Name, len(decls))}
		}
	}
	return s.fromSpec(decls[0], pushTypeParams(nil, decls[0].spec.TypeParams), args, depth)
}

func canonicalType(spec *ast.TypeSpec) string { return canonical(spec.Type) }

// fromSpec is what a type declaration names: the struct it declares, or what the type it is
// defined as or stands for names. A defined type is a type of its own, which encoding/json tells
// apart from the one it is defined as; an alias is the same type.
func (s *scanner) fromSpec(decl *typeDecl, scope *lexicalScope, args string, depth int) resolved {
	if st, ok := decl.spec.Type.(*ast.StructType); ok {
		return resolved{kind: kindStruct, strct: st, ctx: decl.ctx, scope: scope, key: specKey(decl.spec) + args}
	}
	r := s.resolveType(decl.spec.Type, decl.ctx, scope, depth+1)
	if r.kind == kindStruct && !decl.spec.Assign.IsValid() {
		r.key = specKey(decl.spec) + args
	}
	return r
}

// embeddedName is the field name an embedded type gives its field: the type's name, without a
// package, a pointer or type arguments.
func embeddedName(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		case *ast.SelectorExpr:
			return t.Sel.Name
		default:
			return ""
		}
	}
}

// jsonTag is the json key of a field's tag, as reflect.StructTag reads it.
func jsonTag(tag *ast.BasicLit) string {
	if tag == nil {
		return ""
	}
	text, err := strconv.Unquote(tag.Value)
	if err != nil {
		return ""
	}
	return reflect.StructTag(text).Get("json")
}

// isValidTag is encoding/json's test of a tag name: letters, digits and the punctuation it allows;
// a quote, a backslash and a comma are reserved.
func isValidTag(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return true
}

type jsonField struct {
	name   string
	tagged bool
	index  []int
}

// members is the names encoding/json gives the fields of the struct root, in the order it writes
// them, as its typeFields computes them: each exported field by its tag name or its own name,
// none for `json:"-"`, and the fields of each embedded struct promoted, a level at a time; of
// fields that share a name, the shallowest wins, then a tagged one, and two that still compete
// both vanish. A field whose type it must read and cannot makes the struct unknown, with why.
func (s *scanner) members(root resolved) ([]string, string) {
	type level struct {
		r     resolved
		index []int
	}
	var fields []jsonField
	next := []level{{root, nil}}
	count, nextCount := map[string]int{}, map[string]int{}
	visited := map[string]bool{}
	for len(next) > 0 {
		current := next
		next = nil
		count, nextCount = nextCount, map[string]int{}
		for _, f := range current {
			if visited[f.r.key] {
				continue
			}
			visited[f.r.key] = true
			i := -1
			record := func(name string, tagged bool, index []int) {
				fields = append(fields, jsonField{name, tagged, index})
				if count[f.r.key] > 1 {
					// The struct is reached twice at this depth, so each field it gives competes
					// with itself and vanishes, as encoding/json makes it.
					fields = append(fields, jsonField{name, tagged, index})
				}
			}
			for _, field := range f.r.strct.Fields.List {
				tag := jsonTag(field.Tag)
				name, _, _ := strings.Cut(tag, ",")
				if !isValidTag(name) {
					name = ""
				}
				if len(field.Names) > 0 {
					for _, id := range field.Names {
						i++
						if !ast.IsExported(id.Name) || tag == "-" {
							continue
						}
						if name != "" {
							record(name, true, append(slices.Clone(f.index), i))
						} else {
							record(id.Name, false, append(slices.Clone(f.index), i))
						}
					}
					continue
				}
				i++
				index := append(slices.Clone(f.index), i)
				typeName := embeddedName(field.Type)
				exported := ast.IsExported(typeName)
				if tag == "-" || exported && name != "" {
					if tag != "-" {
						record(name, true, index)
					}
					continue
				}
				t := s.resolveType(field.Type, f.r.ctx, f.r.scope, 0)
				if t.kind == kindUnknown {
					return nil, fmt.Sprintf("it embeds %s, which the scan cannot read: %s", types.ExprString(field.Type), t.why)
				}
				if !exported && t.kind != kindStruct {
					continue
				}
				if name != "" {
					record(name, true, index)
					continue
				}
				if t.kind != kindStruct {
					record(typeName, false, index)
					continue
				}
				nextCount[t.key]++
				if nextCount[t.key] == 1 {
					next = append(next, level{t, index})
				}
			}
		}
	}
	slices.SortStableFunc(fields, func(a, b jsonField) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		if c := len(a.index) - len(b.index); c != 0 {
			return c
		}
		if a.tagged != b.tagged {
			if a.tagged {
				return -1
			}
			return 1
		}
		return slices.Compare(a.index, b.index)
	})
	var kept []jsonField
	for i := 0; i < len(fields); {
		j := i + 1
		for j < len(fields) && fields[j].name == fields[i].name {
			j++
		}
		group := fields[i:j]
		if len(group) == 1 || len(group[0].index) != len(group[1].index) || group[0].tagged != group[1].tagged {
			kept = append(kept, group[0])
		}
		i = j
	}
	slices.SortFunc(kept, func(a, b jsonField) int { return slices.Compare(a.index, b.index) })
	names := make([]string, 0, len(kept))
	for _, f := range kept {
		names = append(names, f.name)
	}
	return names, ""
}

// listedPackage is what `go list` says of one import path in one build, and the package parsed
// from the files it names, once load parses them.
type listedPackage struct {
	ImportPath string
	Name       string
	Dir        string
	GoFiles    []string
	CgoFiles   []string
	Error      *struct{ Err string }
	pkg        *goPackage
}

// loader reads the packages a struct embeds a type of: each import path through `go list` in the
// build of the file that imports it, its module and workspace with the tags it compiles under, so
// it is the package that build compiles, and each package's type declarations parsed once for
// each build, directory and list of files. standalone is the directory of the module that lists
// the imports of a file in no module and no workspace of the tree, which list makes on first use
// and close removes, and standaloneErr is why it could not be made.
type loader struct {
	root   string
	found  map[[2]string]string
	listed map[build]map[string]*listedPackage
	parsed map[string]*goPackage
	fset   *token.FileSet

	standalone    string
	standaloneErr error
}

// newLoader is the loader of the tree at root, which it holds as an absolute path, as GOWORK needs
// one.
func newLoader(root string) *loader {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return &loader{
		root:   root,
		found:  map[[2]string]string{},
		listed: map[build]map[string]*listedPackage{},
		parsed: map[string]*goPackage{},
		fset:   token.NewFileSet(),
	}
}

// nearest is the directory, relative to the root, of the file name in dir or the nearest directory
// above it, or "" where none up to the root holds it. Go looks for a go.mod and a go.work so, up
// from the directory it runs in; the scan stops at the root, so that it finds none above the
// scanned tree for a file in it.
func (l *loader) nearest(dir, name string) string {
	key := [2]string{dir, name}
	if found, ok := l.found[key]; ok {
		return found
	}
	found := ""
	if info, err := os.Stat(filepath.Join(l.root, filepath.FromSlash(dir), name)); err == nil && !info.IsDir() {
		found = dir
	} else if dir != "." && dir != "" {
		found = l.nearest(path.Dir(dir), name)
	}
	l.found[key] = found
	return found
}

// buildOf is the build of the files of dir, relative to the root, with no tags: its module, and the
// go.work nearest above that module, or above dir where it is in no module.
func (l *loader) buildOf(dir string) build {
	var b build
	start := dir
	if module := l.nearest(dir, "go.mod"); module != "" {
		b.module, start = filepath.Join(l.root, filepath.FromSlash(module)), module
	}
	if work := l.nearest(start, "go.work"); work != "" {
		b.work = filepath.Join(l.root, filepath.FromSlash(work), "go.work")
	}
	return b
}

// goBuildLine is the expression of a file's //go:build line, the first among the comments above
// its package clause, where the Go parser reads it, or nil where it has none or that line does not
// parse. tf is the file the parser read src into.
func goBuildLine(tf *token.File, src []byte) constraint.Expr {
	var sc goscanner.Scanner
	sc.Init(tf, src, nil, goscanner.ScanComments)
	for {
		_, tok, lit := sc.Scan()
		if tok != token.COMMENT {
			return nil
		}
		if constraint.IsGoBuild(lit) {
			expr, err := constraint.Parse(lit)
			if err != nil {
				return nil
			}
			return expr
		}
	}
}

// buildTags is the tags, comma-separated as `go list -tags` takes them, under which a file's
// //go:build line holds, so its imports are listed in the build that compiles it: each tag the
// line names only plainly, none it names only negated, as such a tag's presence can only make it
// false, and of the tags it names both ways the first subset, in a fixed order, under which it
// holds. It is "", the default build, for a file with no such line and for one whose line no set
// of its tags satisfies.
func buildTags(tf *token.File, src []byte) string {
	expr := goBuildLine(tf, src)
	if expr == nil {
		return ""
	}
	plain, negated := map[string]bool{}, map[string]bool{}
	var walk func(x constraint.Expr, not bool)
	walk = func(x constraint.Expr, not bool) {
		switch x := x.(type) {
		case *constraint.TagExpr:
			if not {
				negated[x.Tag] = true
			} else {
				plain[x.Tag] = true
			}
		case *constraint.NotExpr:
			walk(x.X, !not)
		case *constraint.AndExpr:
			walk(x.X, not)
			walk(x.Y, not)
		case *constraint.OrExpr:
			walk(x.X, not)
			walk(x.Y, not)
		}
	}
	walk(expr, false)
	set := map[string]bool{}
	var mixed []string
	for tag := range plain {
		if negated[tag] {
			mixed = append(mixed, tag)
		} else {
			set[tag] = true
		}
	}
	slices.Sort(mixed)
	for drop := range 1 << len(mixed) {
		for i, tag := range mixed {
			set[tag] = drop&(1<<i) == 0
		}
		if expr.Eval(func(tag string) bool { return set[tag] }) {
			var tags []string
			for tag, on := range set {
				if on {
					tags = append(tags, tag)
				}
			}
			slices.Sort(tags)
			return strings.Join(tags, ",")
		}
	}
	return ""
}

// prefetch lists, in one `go list` a build, every import of each file of files that embeds a
// type of another package, so the lookups of the directory's structs start no go command each.
func (l *loader) prefetch(files []*goFile) {
	wanted := map[build][]string{}
	for _, f := range files {
		if !embedsSelector(f.ast) {
			continue
		}
		for _, imp := range f.imports {
			if _, done := l.listed[f.build][imp.path]; !done {
				wanted[f.build] = append(wanted[f.build], imp.path)
			}
		}
	}
	for b, paths := range wanted {
		slices.Sort(paths)
		l.list(b, slices.Compact(paths))
	}
}

func embedsSelector(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		structure, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range structure.Fields.List {
			if len(field.Names) != 0 {
				continue
			}
			t := field.Type
			if star, ok := t.(*ast.StarExpr); ok {
				t = star.X
			}
			switch g := t.(type) {
			case *ast.IndexExpr:
				t = g.X
			case *ast.IndexListExpr:
				t = g.X
			}
			if _, ok := t.(*ast.SelectorExpr); ok {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// list runs `go list -e -deps` over paths in b with b's tags, and keeps what it says of each
// package it lists, the dependencies of paths included. It runs in module mode in the directory
// runDir gives, with GOWORK set to b's go.work, else off, so that go looks for no go.mod or
// go.work above the scanned tree; a use or replace in a go.work or go.mod of the tree still takes
// part, whether the directory it names is inside the tree or outside it. A path go cannot list is
// kept with the error it gives.
func (l *loader) list(b build, paths []string) {
	if l.listed[b] == nil {
		l.listed[b] = map[string]*listedPackage{}
	}
	dir, err := l.runDir(b)
	if err != nil {
		for _, p := range paths {
			l.listed[b][p] = &listedPackage{ImportPath: p, Error: &struct{ Err string }{err.Error()}}
		}
		return
	}
	work := b.work
	if work == "" {
		work = "off"
	}
	args := []string{"list", "-e", "-deps", "-json=ImportPath,Name,Dir,GoFiles,CgoFiles,Error"}
	command := "GOWORK=" + work + " go list"
	if b.tags != "" {
		args = append(args, "-tags", b.tags)
		command += " -tags " + b.tags
	}
	cmd := exec.Command("go", append(args, paths...)...)
	cmd.Dir = dir
	// exec.Cmd takes the last value of a key, so these override the caller's.
	cmd.Env = append(os.Environ(), "GOWORK="+work, "GO111MODULE=on")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if derr := decoder.Decode(&p); derr != nil {
			if !errors.Is(derr, io.EOF) {
				err = errors.Join(err, derr)
			}
			break
		}
		l.listed[b][p.ImportPath] = &p
	}
	for _, p := range paths {
		if _, ok := l.listed[b][p]; !ok {
			why := fmt.Sprintf("%s in %s listed no package %s", command, dir, p)
			if err != nil {
				why = fmt.Sprintf("%s in %s: %v: %s", command, dir, err, strings.TrimSpace(stderr.String()))
			}
			l.listed[b][p] = &listedPackage{ImportPath: p, Error: &struct{ Err string }{why}}
		}
	}
}

// runDir is the directory go list runs in for b: its module, else the directory of its go.work,
// else, for a file in no module and no workspace of the tree, the standalone module, made on
// first use. Go takes the go.mod of a module's directory or of the standalone module as the main
// module, and a workspace's main modules from its go.work, so it parses no go.mod above any of
// them.
func (l *loader) runDir(b build) (string, error) {
	switch {
	case b.module != "":
		return b.module, nil
	case b.work != "":
		return filepath.Dir(b.work), nil
	case l.standalone == "" && l.standaloneErr == nil:
		l.standalone, l.standaloneErr = makeStandalone()
	}
	return l.standalone, l.standaloneErr
}

// makeStandalone makes the module that lists the imports of a file in no module and no workspace
// of the scanned tree: a new directory of the system's temporary directory, outside the tree,
// whose go.mod declares a module that requires nothing. Go, run there with GOWORK=off, takes that
// go.mod as the main module, so it looks for none above it, and with nothing required only the
// standard library resolves.
func makeStandalone() (string, error) {
	dir, err := os.MkdirTemp("", "contractscan-standalone-")
	if err != nil {
		return "", fmt.Errorf("the scan cannot make the module that lists the imports of a file in no module or workspace: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module contractscan.invalid/standalone\n"), 0o644); err != nil {
		return "", errors.Join(fmt.Errorf("the scan cannot write the go.mod of the module that lists the imports of a file in no module or workspace: %w", err), os.RemoveAll(dir))
	}
	return dir, nil
}

// close removes the standalone module, where list made one.
func (l *loader) close() error {
	if l.standalone == "" {
		return nil
	}
	if err := os.RemoveAll(l.standalone); err != nil {
		return fmt.Errorf("the scan cannot remove its standalone module %s: %w", l.standalone, err)
	}
	return nil
}

// lookup is the package a file's qualifier names: the import it names, or the one import that
// names no package and whose package is called so.
func (l *loader) lookup(ctx *fileCtx, qualifier string) (*goPackage, error) {
	var unnamed []string
	for _, imp := range ctx.imports {
		if imp.name == qualifier {
			return l.load(ctx.build, imp.path)
		}
		if imp.name == "" {
			unnamed = append(unnamed, imp.path)
		}
	}
	var missing []string
	for _, p := range unnamed {
		if _, ok := l.listed[ctx.build][p]; !ok {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		l.list(ctx.build, missing)
	}
	var errs []string
	for _, p := range unnamed {
		listed := l.listed[ctx.build][p]
		if listed.Error != nil {
			errs = append(errs, listed.Error.Err)
			continue
		}
		if listed.Name == qualifier {
			return l.load(ctx.build, p)
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("no import of its file is package %s that go list reads: %s", qualifier, strings.Join(errs, "; "))
	}
	return nil, fmt.Errorf("no import of its file is package %s", qualifier)
}

// load is the type declarations of the package path that b compiles, parsed from the files
// `go list` names for it. One build shares one parse of a directory's files; another build, of
// another module or workspace or with other tags, parses them apart, so each file's imports are
// listed in the build that listed the file.
func (l *loader) load(b build, importPath string) (*goPackage, error) {
	listed, ok := l.listed[b][importPath]
	if !ok {
		l.list(b, []string{importPath})
		listed = l.listed[b][importPath]
	}
	if listed.Error != nil {
		return nil, fmt.Errorf("go list cannot read %s: %s", importPath, listed.Error.Err)
	}
	if listed.pkg != nil {
		return listed.pkg, nil
	}
	files := append(slices.Clone(listed.GoFiles), listed.CgoFiles...)
	key := b.module + "\x00" + b.work + "\x00" + b.tags + "\x00" + listed.Dir + "\x00" + strings.Join(files, "\x00")
	if pkg := l.parsed[key]; pkg != nil {
		listed.pkg = pkg
		return pkg, nil
	}
	pkg := &goPackage{key: key, types: map[string][]*typeDecl{}}
	for _, name := range files {
		file, err := parser.ParseFile(l.fset, filepath.Join(listed.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("the Go parser refuses %s of %s: %v", name, importPath, err)
		}
		pkg.add(file, &fileCtx{pkg: pkg, build: b, imports: importsOf(file)})
	}
	l.parsed[key] = pkg
	listed.pkg = pkg
	return pkg, nil
}
