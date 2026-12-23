package refs

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/format"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// envoyModule is the module path of packages/envoy, which every package of this tree begins with.
const envoyModule = "github.com/sjawhar/envoy"

// credentialRuleModuleRoot is packages/envoy from this package's directory, where go test and
// Bazel both run the tests; under Bazel refs_test's data holds the go_files of each package the
// walk enters.
const credentialRuleModuleRoot = "../../.."

// credentialRuleUpdate is the command that writes backlink_credential_rule.txt again.
const credentialRuleUpdate = "go test ./internal/dispatch/refs -run TestTheCredentialRuleIsTheCodeItReaches -update"

// credentialRuleHeader opens backlink_credential_rule.txt, and is hashed with it.
const credentialRuleHeader = `The code the backlink count's credential rule runs: graphstore.ActingCredential and every
declaration it reaches, comments left out. Its sha256 is the count definition's credential_rule,
so a change here gives the backlink count a new definition, and the fill counts every issue again
on deploy. Written by: ` + credentialRuleUpdate + `
`

var updateCredentialRule = flag.Bool("update", false, "rewrite backlink_credential_rule.txt from the code the credential rule reaches")

// ruleTree is the source the credential rule's walk reads: each package's non-test Go files under
// packages/envoy as a linux/amd64 build compiles them, with overlay's text, by path in
// packages/envoy, in place of a file's own or as a file of its own.
type ruleTree struct {
	overlay  map[string]string
	fset     *token.FileSet
	packages map[string]*rulePackage
}

type rulePackage struct {
	path, dir string
	funcs     map[string]*ruleFunc
	methods   map[string]map[string]*ruleFunc // receiver type name, then method name
	types     map[string]*ruleType
	values    map[string]*ruleValue
	inits     []*ruleFunc
}

type ruleFile struct {
	path    string // in packages/envoy
	imports map[string]string
}

type ruleFunc struct {
	pkg  *rulePackage
	file *ruleFile
	fn   *ast.FuncDecl
	key  string // the entry's header
}

type ruleType struct {
	pkg  *rulePackage
	file *ruleFile
	decl *ast.GenDecl
	spec *ast.TypeSpec
}

type ruleValue struct {
	pkg   *rulePackage
	file  *ruleFile
	decl  *ast.GenDecl
	spec  *ast.ValueSpec
	group bool // the decl reads iota, so it is printed whole
}

func newRuleTree(overlay map[string]string) *ruleTree {
	return &ruleTree{overlay: overlay, fset: token.NewFileSet(), packages: map[string]*rulePackage{}}
}

func (t *ruleTree) read(file string) (string, error) {
	if text, ok := t.overlay[file]; ok {
		return text, nil
	}
	text, err := os.ReadFile(filepath.Join(credentialRuleModuleRoot, filepath.FromSlash(file)))
	return string(text), err
}

// load parses the package at importPath, once.
func (t *ruleTree) load(importPath string) (*rulePackage, error) {
	if p, ok := t.packages[importPath]; ok {
		return p, nil
	}
	dir := strings.TrimPrefix(importPath, envoyModule+"/")
	names := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(credentialRuleModuleRoot, filepath.FromSlash(dir)))
	if err != nil {
		return nil, fmt.Errorf("the walk enters %s, whose files this test cannot read (under Bazel, add //packages/envoy/%s:go_files to refs_test's data): %w", importPath, dir, err)
	}
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	for file := range t.overlay {
		if path.Dir(file) == dir {
			names[path.Base(file)] = true
		}
	}
	files := build.Default
	files.GOOS, files.GOARCH = "linux", "amd64"
	files.OpenFile = func(name string) (io.ReadCloser, error) {
		rel, err := filepath.Rel(credentialRuleModuleRoot, name)
		if err != nil {
			return nil, err
		}
		text, err := t.read(filepath.ToSlash(rel))
		return io.NopCloser(strings.NewReader(text)), err
	}
	p := &rulePackage{path: importPath, dir: dir, funcs: map[string]*ruleFunc{}, methods: map[string]map[string]*ruleFunc{},
		types: map[string]*ruleType{}, values: map[string]*ruleValue{}}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := files.MatchFile(filepath.Join(credentialRuleModuleRoot, filepath.FromSlash(dir)), name)
		if err != nil {
			return nil, fmt.Errorf("read the build constraints of %s/%s: %w", dir, name, err)
		}
		if !match {
			continue
		}
		if err := t.parse(p, dir+"/"+name); err != nil {
			return nil, err
		}
	}
	if len(p.funcs)+len(p.methods)+len(p.types)+len(p.values) == 0 {
		return nil, fmt.Errorf("the walk enters %s, which holds no Go file this test can read (under Bazel, add //packages/envoy/%s:go_files to refs_test's data)", importPath, dir)
	}
	t.packages[importPath] = p
	return p, nil
}

func (t *ruleTree) parse(p *rulePackage, name string) error {
	text, err := t.read(name)
	if err != nil {
		return err
	}
	parsed, err := parser.ParseFile(t.fset, name, text, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	file := &ruleFile{path: name, imports: map[string]string{}}
	for _, spec := range parsed.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return fmt.Errorf("read an import of %s: %w", name, err)
		}
		local := path.Base(imported)
		if regexp.MustCompile(`^v[0-9]+$`).MatchString(local) {
			local = path.Base(path.Dir(imported))
		}
		if spec.Name != nil {
			local = spec.Name.Name
		}
		switch local {
		case "_":
			continue
		case ".":
			return fmt.Errorf("%s imports %s with a dot, whose names the walk cannot place", name, imported)
		}
		file.imports[local] = imported
	}
	duplicate := func(what string) error {
		return fmt.Errorf("%s declares %s a second time in %s, so the walk cannot tell which declaration a build compiles", name, what, p.path)
	}
	for _, decl := range parsed.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			f := &ruleFunc{pkg: p, file: file, fn: decl}
			switch {
			case decl.Recv == nil && decl.Name.Name == "init":
				f.key = fmt.Sprintf("init %s.init (%s, %d)", p.path, name, 1+len(slices.DeleteFunc(slices.Clone(p.inits), func(other *ruleFunc) bool { return other.file.path != name })))
				p.inits = append(p.inits, f)
			case decl.Recv == nil:
				if p.funcs[decl.Name.Name] != nil {
					return duplicate("func " + decl.Name.Name)
				}
				f.key = fmt.Sprintf("func %s.%s (%s)", p.path, decl.Name.Name, name)
				p.funcs[decl.Name.Name] = f
			default:
				receiver, pointer := receiverType(decl.Recv.List[0].Type)
				if receiver == "" {
					return fmt.Errorf("%s: a method whose receiver type the walk cannot read, at %s", name, t.fset.Position(decl.Pos()))
				}
				if p.methods[receiver] == nil {
					p.methods[receiver] = map[string]*ruleFunc{}
				}
				if p.methods[receiver][decl.Name.Name] != nil {
					return duplicate("method " + receiver + "." + decl.Name.Name)
				}
				star := ""
				if pointer {
					star = "*"
				}
				f.key = fmt.Sprintf("method %s.(%s%s).%s (%s)", p.path, star, receiver, decl.Name.Name, name)
				p.methods[receiver][decl.Name.Name] = f
			}
		case *ast.GenDecl:
			usesIota := false
			ast.Inspect(decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
					usesIota = true
				}
				return !usesIota
			})
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if p.types[spec.Name.Name] != nil {
						return duplicate("type " + spec.Name.Name)
					}
					p.types[spec.Name.Name] = &ruleType{pkg: p, file: file, decl: decl, spec: spec}
				case *ast.ValueSpec:
					value := &ruleValue{pkg: p, file: file, decl: decl, spec: spec, group: decl.Tok == token.CONST && usesIota}
					for _, id := range spec.Names {
						if id.Name == "_" {
							continue
						}
						if p.values[id.Name] != nil {
							return duplicate(decl.Tok.String() + " " + id.Name)
						}
						p.values[id.Name] = value
					}
				}
			}
		}
	}
	return nil
}

// receiverType is the name of a method's receiver type, with its type parameters left out, and
// whether the receiver is a pointer.
func receiverType(expr ast.Expr) (string, bool) {
	pointer := false
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			pointer, expr = true, e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name, pointer
		default:
			return "", pointer
		}
	}
}

// ruleKind is what the walk knows of an expression's type.
type ruleKind int

const (
	kindUnknown   ruleKind = iota
	kindModule             // a named type declared in packages/envoy (typ)
	kindOutside            // a named type of the standard library: its methods are not followed
	kindUnnamed            // a builtin or unnamed type, which declares no method
	kindInterface          // an interface: a call on it cannot be placed
	kindFunc               // a function type: a call of it is a call through a function value
)

type ruleTypeOf struct {
	kind ruleKind
	typ  *ruleType
}

// ruleScope is a function the walk inspects, or a package-level value's initializer, and the
// names it declares itself: each with the type expression it was declared with, or the expression
// it was assigned (and which result of it), or neither where the walk cannot tell.
type ruleScope struct {
	pkg    *rulePackage
	file   *ruleFile
	locals map[string]ruleLocal
}

type ruleLocal struct {
	typ, value ast.Expr
	result     int
	unknown    bool
}

// ruleWalk walks the code the credential rule runs from graphstore.ActingCredential.
type ruleWalk struct {
	tree     *ruleTree
	entries  map[string]string
	queue    []*ruleFunc
	funcs    map[*ruleFunc]bool
	types    map[*ruleType]bool
	deep     map[*ruleType]bool
	methods  map[*ruleType]bool
	values   map[*ruleValue]bool
	failures []string
}

// walkCredentialRule is the text of backlink_credential_rule.txt for the tree with overlay's
// files: the header, then each entry the walk from graphstore.ActingCredential reaches, by its
// header line, each with its declaration printed with no comment. It fails, naming each, on every
// call or reference the walk cannot place.
func walkCredentialRule(overlay map[string]string) (string, error) {
	w := &ruleWalk{tree: newRuleTree(overlay), entries: map[string]string{}, funcs: map[*ruleFunc]bool{},
		types: map[*ruleType]bool{}, deep: map[*ruleType]bool{}, methods: map[*ruleType]bool{}, values: map[*ruleValue]bool{}}
	graphstore, err := w.tree.load(envoyModule + "/internal/dispatch/graphstore")
	if err != nil {
		return "", err
	}
	start := graphstore.funcs["ActingCredential"]
	if start == nil {
		return "", errors.New("internal/dispatch/graphstore declares no ActingCredential")
	}
	w.reach(start)
	for {
		for len(w.queue) > 0 {
			f := w.queue[0]
			w.queue = w.queue[1:]
			w.inspectFunc(f)
		}
		if !w.reachInits() {
			break
		}
	}
	if len(w.failures) > 0 {
		slices.Sort(w.failures)
		return "", fmt.Errorf("the credential rule's walk from graphstore.ActingCredential cannot place:\n\t%s", strings.Join(slices.Compact(w.failures), "\n\t"))
	}
	var text strings.Builder
	text.WriteString(credentialRuleHeader)
	for _, header := range slices.Sorted(maps.Keys(w.entries)) {
		text.WriteString("\n== " + header + "\n" + w.entries[header] + "\n")
	}
	return text.String(), nil
}

func (w *ruleWalk) fail(pos token.Pos, format string, args ...any) {
	w.failures = append(w.failures, fmt.Sprintf("%s: %s", w.tree.fset.Position(pos), fmt.Sprintf(format, args...)))
}

func (w *ruleWalk) reach(f *ruleFunc) {
	if w.funcs[f] {
		return
	}
	w.funcs[f] = true
	w.entries[f.key] = w.print(f.fn)
	w.queue = append(w.queue, f)
}

// reachInits reaches each init function of an entered package that names a reached
// package-level var, since it can set what the rule reads before the rule runs. It answers
// whether it reached one.
func (w *ruleWalk) reachInits() bool {
	reached := false
	for _, p := range w.tree.packages {
		for _, f := range p.inits {
			if w.funcs[f] {
				continue
			}
			names := false
			ast.Inspect(f.fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					if v := p.values[n.Name]; v != nil && v.decl.Tok == token.VAR && w.values[v] {
						names = true
					}
				case *ast.SelectorExpr:
					if x, ok := n.X.(*ast.Ident); ok {
						if imported, ok := f.file.imports[x.Name]; ok {
							if other := w.tree.packages[imported]; other != nil {
								if v := other.values[n.Sel.Name]; v != nil && v.decl.Tok == token.VAR && w.values[v] {
									names = true
								}
							}
						}
					}
				}
				return !names
			})
			if names {
				w.reach(f)
				reached = true
			}
		}
	}
	return reached
}

func (w *ruleWalk) includeType(t *ruleType) {
	if w.types[t] {
		return
	}
	w.types[t] = true
	w.entries[fmt.Sprintf("type %s.%s (%s)", t.pkg.path, t.spec.Name.Name, t.file.path)] = w.print(&ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{t.spec}})
}

// includeDeep includes t and the declared type of each of its fields, as a composite literal of
// t, or a value of it a call the walk does not follow takes, reads every field.
func (w *ruleWalk) includeDeep(t *ruleType) {
	w.includeType(t)
	if w.deep[t] {
		return
	}
	w.deep[t] = true
	scope := &ruleScope{pkg: t.pkg, file: t.file}
	ast.Inspect(t.spec.Type, func(n ast.Node) bool {
		if expr, ok := n.(ast.Expr); ok {
			if of := w.resolveType(scope, expr); of.kind == kindModule {
				w.includeDeep(of.typ)
			}
		}
		return true
	})
}

// includeMethods reaches every method declared on t and on the types of its fields, which a call
// the walk does not follow (encoding/json's, fmt's) can run through reflection or an interface.
func (w *ruleWalk) includeMethods(t *ruleType) {
	w.includeDeep(t)
	if w.methods[t] {
		return
	}
	w.methods[t] = true
	for _, name := range slices.Sorted(maps.Keys(t.pkg.methods[t.spec.Name.Name])) {
		w.reach(t.pkg.methods[t.spec.Name.Name][name])
	}
	scope := &ruleScope{pkg: t.pkg, file: t.file}
	ast.Inspect(t.spec.Type, func(n ast.Node) bool {
		if expr, ok := n.(ast.Expr); ok && expr != t.spec.Type {
			if of := w.resolveType(scope, expr); of.kind == kindModule && of.typ != t {
				w.includeMethods(of.typ)
			}
		}
		return true
	})
}

func (w *ruleWalk) includeValue(v *ruleValue) {
	if w.values[v] {
		return
	}
	w.values[v] = true
	var names []string
	var node ast.Node
	if v.group {
		for _, spec := range v.decl.Specs {
			for _, id := range spec.(*ast.ValueSpec).Names {
				names = append(names, id.Name)
			}
		}
		for _, spec := range v.decl.Specs {
			if other := v.pkg.values[spec.(*ast.ValueSpec).Names[0].Name]; other != nil {
				w.values[other] = true
			}
		}
		node = v.decl
	} else {
		for _, id := range v.spec.Names {
			names = append(names, id.Name)
		}
		node = &ast.GenDecl{Tok: v.decl.Tok, Specs: []ast.Spec{v.spec}}
	}
	w.entries[fmt.Sprintf("%s %s.%s (%s)", v.decl.Tok, v.pkg.path, strings.Join(names, ","), v.file.path)] = w.print(node)
	scope := &ruleScope{pkg: v.pkg, file: v.file, locals: map[string]ruleLocal{}}
	specs := []ast.Spec{v.spec}
	if v.group {
		specs = v.decl.Specs
	}
	for _, spec := range specs {
		w.inspect(scope, spec)
	}
}

// print is node as gofmt prints it, with no comment and no blank line outside a raw string. It is
// formatted again once its blank lines are gone, so where a removed comment stood leaves neither a
// line nor a break in the alignment of a struct's fields.
func (w *ruleWalk) print(node ast.Node) string {
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			n.Doc = nil
		case *ast.GenDecl:
			n.Doc = nil
		case *ast.Field:
			n.Doc, n.Comment = nil, nil
		case *ast.ValueSpec:
			n.Doc, n.Comment = nil, nil
		case *ast.TypeSpec:
			n.Doc, n.Comment = nil, nil
		}
		return true
	})
	var printed bytes.Buffer
	if err := (&printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 8}).Fprint(&printed, w.tree.fset, node); err != nil {
		w.fail(node.Pos(), "print the declaration: %v", err)
		return ""
	}
	const file = "package p\n\n"
	formatted, err := format.Source([]byte(file + withoutBlankLines(printed.Bytes())))
	if err != nil {
		w.fail(node.Pos(), "format the declaration: %v", err)
		return ""
	}
	return withoutBlankLines(bytes.TrimPrefix(formatted, []byte(file)))
}

// withoutBlankLines is text without its blank lines, but for those inside a raw string literal,
// so that a comment line removed from a body leaves no line of its own behind.
func withoutBlankLines(text []byte) string {
	type span struct{ from, to int }
	var raw []span
	files := token.NewFileSet()
	var s scanner.Scanner
	s.Init(files.AddFile("", files.Base(), len(text)), text, nil, 0)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.STRING && strings.HasPrefix(lit, "`") {
			from := files.Position(pos).Offset
			raw = append(raw, span{from, from + len(lit)})
		}
	}
	var kept strings.Builder
	offset := 0
	for _, line := range strings.SplitAfter(string(text), "\n") {
		inRaw := slices.ContainsFunc(raw, func(r span) bool { return r.from < offset && offset < r.to })
		if inRaw || strings.TrimSpace(line) != "" {
			kept.WriteString(line)
		}
		offset += len(line)
	}
	return strings.TrimRight(kept.String(), "\n")
}

// ruleScopeOf is the names f declares, with what the walk can tell of each one's type.
func ruleScopeOf(f *ruleFunc) *ruleScope {
	scope := &ruleScope{pkg: f.pkg, file: f.file, locals: map[string]ruleLocal{}}
	declare := func(name string, local ruleLocal) {
		if name == "_" {
			return
		}
		if _, ok := scope.locals[name]; ok {
			local = ruleLocal{unknown: true}
		}
		scope.locals[name] = local
	}
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, id := range field.Names {
				declare(id.Name, ruleLocal{typ: field.Type})
			}
		}
	}
	if f.fn.Recv != nil {
		fields(f.fn.Recv)
	}
	fields(f.fn.Type.Params)
	fields(f.fn.Type.Results)
	ast.Inspect(f.fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			fields(n.Type.Params)
			fields(n.Type.Results)
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				return true
			}
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				switch {
				case len(n.Rhs) == len(n.Lhs):
					declare(id.Name, ruleLocal{value: n.Rhs[i]})
				case len(n.Rhs) == 1:
					declare(id.Name, ruleLocal{value: n.Rhs[0], result: i})
				default:
					declare(id.Name, ruleLocal{unknown: true})
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				switch {
				case n.Type != nil:
					declare(id.Name, ruleLocal{typ: n.Type})
				case len(n.Values) == len(n.Names):
					declare(id.Name, ruleLocal{value: n.Values[i]})
				default:
					declare(id.Name, ruleLocal{unknown: true})
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, expr := range []ast.Expr{n.Key, n.Value} {
					if id, ok := expr.(*ast.Ident); ok {
						declare(id.Name, ruleLocal{unknown: true})
					}
				}
			}
		case *ast.TypeSwitchStmt:
			if assign, ok := n.Assign.(*ast.AssignStmt); ok {
				for _, lhs := range assign.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						declare(id.Name, ruleLocal{unknown: true})
					}
				}
			}
			return true
		case *ast.TypeSpec:
			declare(n.Name.Name, ruleLocal{unknown: true})
		}
		return true
	})
	return scope
}

func (w *ruleWalk) inspectFunc(f *ruleFunc) {
	scope := ruleScopeOf(f)
	if f.fn.Recv != nil {
		w.inspect(scope, f.fn.Recv)
	}
	w.inspect(scope, f.fn.Type)
	if f.fn.Body != nil {
		w.inspect(scope, f.fn.Body)
	}
}

// inspect reaches what node names and calls, in scope.
func (w *ruleWalk) inspect(scope *ruleScope, node ast.Node) {
	called := map[ast.Expr]bool{}
	selected := map[*ast.Ident]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			called[unwrapCallee(n.Fun)] = true
			w.call(scope, n)
		case *ast.SelectorExpr:
			selected[n.Sel] = true
			w.selector(scope, n, called[n])
		case *ast.CompositeLit:
			if n.Type == nil {
				return true
			}
			of := w.resolveType(scope, n.Type)
			if of.kind == kindModule {
				w.includeDeep(of.typ)
			}
			// A struct literal's keys are its type's field names, not names of the package.
			_, literal := n.Type.(*ast.StructType)
			if literal || of.kind == kindModule && isStruct(of.typ) {
				for _, elt := range n.Elts {
					if pair, ok := elt.(*ast.KeyValueExpr); ok {
						if key, ok := pair.Key.(*ast.Ident); ok {
							selected[key] = true
						}
					}
				}
			}
		case *ast.Ident:
			if !selected[n] {
				w.name(scope, n, called[n])
			}
		}
		return true
	})
}

func unwrapCallee(expr ast.Expr) ast.Expr {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		default:
			return expr
		}
	}
}

func isStruct(t *ruleType) bool {
	_, ok := t.spec.Type.(*ast.StructType)
	return ok
}

func (s *ruleScope) local(name string) bool {
	_, ok := s.locals[name]
	return ok
}

// name reaches the package-level declaration an identifier of scope's package names, unless a
// name scope declares itself is the one it reads; a call of it call places.
func (w *ruleWalk) name(scope *ruleScope, id *ast.Ident, call bool) {
	if scope.local(id.Name) {
		return
	}
	if v := scope.pkg.values[id.Name]; v != nil {
		w.includeValue(v)
	}
	if t := scope.pkg.types[id.Name]; t != nil {
		w.includeType(t)
	}
	if f := scope.pkg.funcs[id.Name]; f != nil && !call {
		w.reach(f)
	}
}

// selector reaches what x.Sel names where it is not the callee of a call (call), which call
// places: a package's declaration, or a field of a type the walk knows, never a method value.
func (w *ruleWalk) selector(scope *ruleScope, sel *ast.SelectorExpr, call bool) {
	if x, ok := sel.X.(*ast.Ident); ok && !scope.local(x.Name) {
		if imported, ok := scope.file.imports[x.Name]; ok {
			if !strings.HasPrefix(imported, envoyModule+"/") {
				return
			}
			p, err := w.tree.load(imported)
			if err != nil {
				w.fail(sel.Pos(), "%v", err)
				return
			}
			switch {
			case p.values[sel.Sel.Name] != nil:
				w.includeValue(p.values[sel.Sel.Name])
			case p.types[sel.Sel.Name] != nil:
				w.includeType(p.types[sel.Sel.Name])
			case p.funcs[sel.Sel.Name] != nil:
				if !call {
					w.reach(p.funcs[sel.Sel.Name])
				}
			default:
				w.fail(sel.Pos(), "%s declares no %s", imported, sel.Sel.Name)
			}
			return
		}
	}
	if call {
		return
	}
	of := w.typeOf(scope, sel.X, 0)
	switch of.kind {
	case kindModule:
		if w.field(of.typ, sel.Sel.Name) != nil {
			return
		}
		if of.typ.pkg.methods[of.typ.spec.Name.Name][sel.Sel.Name] != nil {
			w.fail(sel.Pos(), "the method value %s.%s, which the walk cannot follow to its calls", of.typ.spec.Name.Name, sel.Sel.Name)
			return
		}
		w.fail(sel.Pos(), "%s, which %s.%s does not declare: a field or method promoted through an embedded field, or none", sel.Sel.Name, of.typ.pkg.path, of.typ.spec.Name.Name)
	case kindOutside:
	default:
		w.fail(sel.Pos(), "the selector .%s of a value whose type the walk cannot work out", sel.Sel.Name)
	}
}

// field is the declared type of t's field name, or nil where t declares no such field of its own.
func (w *ruleWalk) field(t *ruleType, name string) ast.Expr {
	structType, ok := t.spec.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range structType.Fields.List {
		for _, id := range field.Names {
			if id.Name == name {
				return field.Type
			}
		}
	}
	return nil
}

// call places a call: into a function or method the walk follows, into the standard library,
// which it does not follow (each argument of a type of packages/envoy brings in its methods), or a
// builtin or a conversion; anything else fails the walk.
func (w *ruleWalk) call(scope *ruleScope, call *ast.CallExpr) {
	switch callee := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		switch {
		case scope.local(callee.Name):
			w.fail(call.Pos(), "a call through the function value %s", callee.Name)
		case scope.pkg.funcs[callee.Name] != nil:
			w.reach(scope.pkg.funcs[callee.Name])
		case scope.pkg.types[callee.Name] != nil:
			w.includeType(scope.pkg.types[callee.Name])
		case scope.pkg.values[callee.Name] != nil:
			w.fail(call.Pos(), "a call through the package-level function value %s", callee.Name)
		case types.Universe.Lookup(callee.Name) != nil:
		default:
			w.fail(call.Pos(), "a call of %s, which %s does not declare", callee.Name, scope.pkg.path)
		}
	case *ast.SelectorExpr:
		if x, ok := callee.X.(*ast.Ident); ok && !scope.local(x.Name) {
			if imported, ok := scope.file.imports[x.Name]; ok {
				w.packageCall(scope, call, imported, callee.Sel.Name)
				return
			}
		}
		of := w.typeOf(scope, callee.X, 0)
		switch of.kind {
		case kindModule:
			receiver := of.typ.spec.Name.Name
			if method := of.typ.pkg.methods[receiver][callee.Sel.Name]; method != nil {
				w.reach(method)
				return
			}
			if w.field(of.typ, callee.Sel.Name) != nil {
				w.fail(call.Pos(), "a call through the function-valued field %s.%s", receiver, callee.Sel.Name)
				return
			}
			w.fail(call.Pos(), "a call of %s, which %s.%s does not declare: a method promoted through an embedded field, or none", callee.Sel.Name, of.typ.pkg.path, receiver)
		case kindOutside:
			w.outsideCall(scope, call)
		case kindInterface:
			w.fail(call.Pos(), "a call of %s on an interface value", callee.Sel.Name)
		case kindFunc:
			w.fail(call.Pos(), "a call through the function value .%s", callee.Sel.Name)
		default:
			w.fail(call.Pos(), "a call of %s on a value whose type the walk cannot work out", callee.Sel.Name)
		}
	case *ast.FuncLit:
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StructType:
	case *ast.StarExpr:
		if of := w.resolveType(scope, callee.X); of.kind == kindModule {
			w.includeType(of.typ)
		}
	default:
		w.fail(call.Pos(), "a call the walk cannot place")
	}
}

func (w *ruleWalk) packageCall(scope *ruleScope, call *ast.CallExpr, imported, name string) {
	switch {
	case !strings.Contains(strings.Split(imported, "/")[0], "."):
		w.outsideCall(scope, call)
	case strings.HasPrefix(imported, envoyModule+"/"):
		p, err := w.tree.load(imported)
		if err != nil {
			w.fail(call.Pos(), "%v", err)
			return
		}
		switch {
		case p.funcs[name] != nil:
			w.reach(p.funcs[name])
		case p.types[name] != nil:
			w.includeType(p.types[name])
		case p.values[name] != nil:
			w.fail(call.Pos(), "a call through the package-level function value %s.%s", imported, name)
		default:
			w.fail(call.Pos(), "a call of %s.%s, which that package does not declare", imported, name)
		}
	default:
		w.fail(call.Pos(), "a call into %s, outside the repository and the standard library", imported)
	}
}

// outsideCall is a call the walk does not follow: every argument of a type of packages/envoy
// brings in that type's methods, and an argument whose type the walk cannot tell fails it.
func (w *ruleWalk) outsideCall(scope *ruleScope, call *ast.CallExpr) {
	for _, arg := range call.Args {
		switch of := w.typeOf(scope, arg, 0); of.kind {
		case kindModule:
			w.includeMethods(of.typ)
		case kindOutside, kindUnnamed:
		default:
			w.fail(arg.Pos(), "an argument of a call outside the repository whose type the walk cannot work out")
		}
	}
}

// resolveType is what the walk knows of the type expr names in scope's file, bringing in the
// declaration of a type of packages/envoy.
func (w *ruleWalk) resolveType(scope *ruleScope, expr ast.Expr) ruleTypeOf {
	switch e := expr.(type) {
	case *ast.Ident:
		if t := scope.pkg.types[e.Name]; t != nil {
			return w.named(t)
		}
		if _, ok := types.Universe.Lookup(e.Name).(*types.TypeName); ok {
			if e.Name == "error" || e.Name == "any" || e.Name == "comparable" {
				return ruleTypeOf{kind: kindInterface}
			}
			return ruleTypeOf{kind: kindUnnamed}
		}
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			break
		}
		imported, ok := scope.file.imports[x.Name]
		if !ok {
			break
		}
		if !strings.HasPrefix(imported, envoyModule+"/") {
			if strings.Contains(strings.Split(imported, "/")[0], ".") {
				break
			}
			return ruleTypeOf{kind: kindOutside}
		}
		p, err := w.tree.load(imported)
		if err != nil || p.types[e.Sel.Name] == nil {
			break
		}
		return w.named(p.types[e.Sel.Name])
	case *ast.StarExpr:
		return w.resolveType(scope, e.X)
	case *ast.ParenExpr:
		return w.resolveType(scope, e.X)
	case *ast.IndexExpr:
		return w.resolveType(scope, e.X)
	case *ast.IndexListExpr:
		return w.resolveType(scope, e.X)
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType:
		return ruleTypeOf{kind: kindUnnamed}
	case *ast.FuncType:
		return ruleTypeOf{kind: kindFunc}
	case *ast.InterfaceType:
		return ruleTypeOf{kind: kindInterface}
	}
	return ruleTypeOf{}
}

func (w *ruleWalk) named(t *ruleType) ruleTypeOf {
	w.includeType(t)
	switch t.spec.Type.(type) {
	case *ast.InterfaceType:
		return ruleTypeOf{kind: kindInterface, typ: t}
	case *ast.FuncType:
		return ruleTypeOf{kind: kindFunc, typ: t}
	}
	return ruleTypeOf{kind: kindModule, typ: t}
}

// typeOf is what the walk knows of the type of expr in scope; depth bounds a chain of locals.
func (w *ruleWalk) typeOf(scope *ruleScope, expr ast.Expr, depth int) ruleTypeOf {
	if depth > 16 {
		return ruleTypeOf{}
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if local, ok := scope.locals[e.Name]; ok {
			switch {
			case local.unknown:
				return ruleTypeOf{}
			case local.typ != nil:
				return w.resolveType(scope, local.typ)
			case local.value != nil:
				return w.valueType(scope, local.value, local.result, depth+1)
			}
			return ruleTypeOf{}
		}
		if v := scope.pkg.values[e.Name]; v != nil {
			w.includeValue(v)
			return w.declaredValueType(v, e.Name, depth+1)
		}
		switch e.Name {
		case "true", "false":
			return ruleTypeOf{kind: kindUnnamed}
		case "nil":
			return ruleTypeOf{kind: kindUnnamed}
		}
	case *ast.BasicLit:
		return ruleTypeOf{kind: kindUnnamed}
	case *ast.ParenExpr:
		return w.typeOf(scope, e.X, depth+1)
	case *ast.StarExpr:
		return w.typeOf(scope, e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return w.typeOf(scope, e.X, depth+1)
		}
		if of := w.typeOf(scope, e.X, depth+1); of.kind == kindUnnamed {
			return of
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.LAND, token.LOR:
			return ruleTypeOf{kind: kindUnnamed}
		}
		if of := w.typeOf(scope, e.X, depth+1); of.kind == kindUnnamed {
			return of
		}
	case *ast.CompositeLit:
		if e.Type != nil {
			return w.resolveType(scope, e.Type)
		}
	case *ast.FuncLit:
		return ruleTypeOf{kind: kindFunc}
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok && !scope.local(x.Name) {
			if imported, ok := scope.file.imports[x.Name]; ok {
				if !strings.HasPrefix(imported, envoyModule+"/") {
					if strings.Contains(strings.Split(imported, "/")[0], ".") {
						return ruleTypeOf{}
					}
					return ruleTypeOf{kind: kindOutside}
				}
				p, err := w.tree.load(imported)
				if err != nil || p.values[e.Sel.Name] == nil {
					return ruleTypeOf{}
				}
				return w.declaredValueType(p.values[e.Sel.Name], e.Sel.Name, depth+1)
			}
		}
		base := w.typeOf(scope, e.X, depth+1)
		switch base.kind {
		case kindModule:
			if field := w.field(base.typ, e.Sel.Name); field != nil {
				return w.resolveType(&ruleScope{pkg: base.typ.pkg, file: base.typ.file}, field)
			}
		case kindOutside:
			return ruleTypeOf{kind: kindOutside}
		}
	case *ast.CallExpr:
		return w.valueType(scope, e, 0, depth+1)
	case *ast.IndexExpr:
		if of := w.typeOf(scope, e.X, depth+1); of.kind == kindUnnamed {
			return of
		}
	case *ast.SliceExpr:
		return w.typeOf(scope, e.X, depth+1)
	case *ast.TypeAssertExpr:
		if e.Type != nil {
			return w.resolveType(scope, e.Type)
		}
	}
	return ruleTypeOf{}
}

// declaredValueType is the type of the package-level value name of v.
func (w *ruleWalk) declaredValueType(v *ruleValue, name string, depth int) ruleTypeOf {
	scope := &ruleScope{pkg: v.pkg, file: v.file}
	if v.spec.Type != nil {
		return w.resolveType(scope, v.spec.Type)
	}
	for i, id := range v.spec.Names {
		if id.Name == name && i < len(v.spec.Values) {
			return w.typeOf(scope, v.spec.Values[i], depth)
		}
	}
	if v.decl.Tok == token.CONST {
		return ruleTypeOf{kind: kindUnnamed}
	}
	return ruleTypeOf{}
}

// valueType is the type of result of expr: a conversion's type, a builtin's, or a result of a
// function or method of packages/envoy. A call outside the repository answers no type, since a
// generic one can answer a type of the caller's.
func (w *ruleWalk) valueType(scope *ruleScope, expr ast.Expr, result, depth int) ruleTypeOf {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		if result == 0 {
			return w.typeOf(scope, expr, depth)
		}
		if assert, ok := expr.(*ast.TypeAssertExpr); ok && result == 1 && assert.Type != nil {
			return ruleTypeOf{kind: kindUnnamed}
		}
		return ruleTypeOf{}
	}
	var decl *ruleFunc
	switch callee := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if scope.local(callee.Name) {
			return ruleTypeOf{}
		}
		if f := scope.pkg.funcs[callee.Name]; f != nil {
			decl = f
			break
		}
		if t := scope.pkg.types[callee.Name]; t != nil && result == 0 {
			return w.named(t)
		}
		switch callee.Name {
		case "len", "cap", "copy", "string", "int", "int64", "int32", "uint", "uint8", "byte", "rune", "float64", "bool":
			return ruleTypeOf{kind: kindUnnamed}
		case "new":
			if len(call.Args) == 1 {
				return w.resolveType(scope, call.Args[0])
			}
		case "make":
			if len(call.Args) > 0 {
				return w.resolveType(scope, call.Args[0])
			}
		case "append":
			if len(call.Args) > 0 {
				return w.typeOf(scope, call.Args[0], depth)
			}
		}
		return ruleTypeOf{}
	case *ast.SelectorExpr:
		if x, ok := callee.X.(*ast.Ident); ok && !scope.local(x.Name) {
			if imported, ok := scope.file.imports[x.Name]; ok {
				if !strings.HasPrefix(imported, envoyModule+"/") {
					return ruleTypeOf{}
				}
				p, err := w.tree.load(imported)
				if err != nil {
					return ruleTypeOf{}
				}
				if t := p.types[callee.Sel.Name]; t != nil && result == 0 {
					return w.named(t)
				}
				decl = p.funcs[callee.Sel.Name]
				break
			}
		}
		if of := w.typeOf(scope, callee.X, depth); of.kind == kindModule {
			decl = of.typ.pkg.methods[of.typ.spec.Name.Name][callee.Sel.Name]
		}
	case *ast.ArrayType, *ast.MapType, *ast.ChanType:
		return ruleTypeOf{kind: kindUnnamed}
	case *ast.ParenExpr, *ast.StarExpr:
		if result == 0 {
			return w.resolveType(scope, callee)
		}
	}
	if decl == nil || decl.fn.Type.Results == nil {
		return ruleTypeOf{}
	}
	i := 0
	for _, field := range decl.fn.Type.Results.List {
		count := max(1, len(field.Names))
		if result < i+count {
			return w.resolveType(&ruleScope{pkg: decl.pkg, file: decl.file}, field.Type)
		}
		i += count
	}
	return ruleTypeOf{}
}

// credentialRuleOverlay is the tree's file at path in packages/envoy with each of edits applied in
// turn (old, new pairs), failing t where a file holds no old to replace.
func credentialRuleOverlay(t *testing.T, overlay map[string]string, file string, edits ...string) map[string]string {
	t.Helper()
	tree := newRuleTree(overlay)
	text, err := tree.read(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	for i := 0; i+1 < len(edits); i += 2 {
		changed := strings.Replace(text, edits[i], edits[i+1], 1)
		if changed == text {
			t.Fatalf("%s holds no %q to change", file, edits[i])
		}
		text = changed
	}
	merged := map[string]string{}
	for k, v := range overlay {
		merged[k] = v
	}
	merged[file] = text
	return merged
}

// credentialRuleOf is the credential rule's hash over the tree with overlay, failing t where the
// walk fails.
func credentialRuleOf(t *testing.T, overlay map[string]string) string {
	t.Helper()
	text, err := walkCredentialRule(overlay)
	if err != nil {
		t.Fatal(err)
	}
	return backlinkCredentialRule(text)
}

// TestTheCredentialRuleIsTheCodeItReaches holds backlink_credential_rule.txt, whose sha256 the
// count's definition carries as its credential_rule, to the code the rule runs: the walk from
// graphstore.ActingCredential over the tree writes it, and -update writes it again.
func TestTheCredentialRuleIsTheCodeItReaches(t *testing.T) {
	t.Parallel()
	walked, err := walkCredentialRule(nil)
	if err != nil {
		t.Fatal(err)
	}
	if *updateCredentialRule {
		if err := os.WriteFile("backlink_credential_rule.txt", []byte(walked), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if walked == backlinkCredentialRuleSource {
		return
	}
	committed := strings.Split(backlinkCredentialRuleSource, "\n")
	current := strings.Split(walked, "\n")
	line := 0
	for line < len(committed) && line < len(current) && committed[line] == current[line] {
		line++
	}
	t.Errorf("internal/dispatch/refs/backlink_credential_rule.txt is stale: the code the backlink count's credential rule runs has changed (first difference at line %d). "+
		"Write it again with `%s` and commit it. The new text gives the backlink count a new definition, so the fill counts every issue again on deploy.",
		line+1, credentialRuleUpdate)
}

// TestAnEditToAReachedFunctionChangesTheCredentialRule: a statement changed in provedAuthor, which
// ActingCredential calls, changes the hash. Control: a comment added in the same function, on a
// line of its own, leaves it.
func TestAnEditToAReachedFunctionChangesTheCredentialRule(t *testing.T) {
	t.Parallel()
	const author = "internal/dispatch/graphstore/author.go"
	base := credentialRuleOf(t, nil)
	if edited := credentialRuleOf(t, credentialRuleOverlay(t, nil, author,
		"\treturn author{}, false\n", "\treturn author{Kind: authorService}, false\n")); edited == base {
		t.Errorf("a statement changed in provedAuthor left the credential rule %s", base)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		if commented := credentialRuleOf(t, credentialRuleOverlay(t, nil, author,
			"\treturn author{}, false\n", "\t// A comment the rule does not run.\n\treturn author{}, false\n")); commented != base {
			t.Errorf("a comment added in provedAuthor moved the credential rule from %s to %s", base, commented)
		}
	})
}

// TestAnEditToAnUnreachedFunctionLeavesTheCredentialRule: a statement changed in SameAuthor, in
// author.go beside provedAuthor but not reached from ActingCredential, leaves the hash. Control:
// the same change in provedAuthor's own body changes it.
func TestAnEditToAnUnreachedFunctionLeavesTheCredentialRule(t *testing.T) {
	t.Parallel()
	const author = "internal/dispatch/graphstore/author.go"
	base := credentialRuleOf(t, nil)
	if edited := credentialRuleOf(t, credentialRuleOverlay(t, nil, author,
		"\treturn proved && reads && written == read\n", "\treturn reads && proved && written == read\n")); edited != base {
		t.Errorf("a statement changed in SameAuthor, which the rule does not reach, moved the credential rule from %s to %s", base, edited)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		if edited := credentialRuleOf(t, credentialRuleOverlay(t, nil, author,
			"\treturn author{}, false\n", "\treturn author{Kind: authorPerson}, false\n")); edited == base {
			t.Errorf("a statement changed in provedAuthor left the credential rule %s", base)
		}
	})
}

// TestAnEditToAReachedConstChangesTheCredentialRule: the value of authorPerson, which provedAuthor
// reads, changed changes the hash. Control: the value of graphstore.VisibilityProject, which the
// rule does not read, changed leaves it.
func TestAnEditToAReachedConstChangesTheCredentialRule(t *testing.T) {
	t.Parallel()
	base := credentialRuleOf(t, nil)
	if edited := credentialRuleOf(t, credentialRuleOverlay(t, nil, "internal/dispatch/graphstore/author.go",
		`authorPerson  = "person"`, `authorPerson  = "human"`)); edited == base {
		t.Errorf("authorPerson's value changed left the credential rule %s", base)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		if edited := credentialRuleOf(t, credentialRuleOverlay(t, nil, "internal/dispatch/graphstore/graphstore.go",
			`VisibilityProject = "project"`, `VisibilityProject = "projects"`)); edited != base {
			t.Errorf("VisibilityProject's value changed, which the rule does not read, moved the credential rule from %s to %s", base, edited)
		}
	})
}

// TestAnUnresolvableCallFailsTheCredentialRuleWalk: provedAuthor calling CanonicalLogin through a
// function value fails the walk, naming the call. Control: the tree's own provedAuthor walks.
func TestAnUnresolvableCallFailsTheCredentialRuleWalk(t *testing.T) {
	t.Parallel()
	overlay := credentialRuleOverlay(t, nil, "internal/dispatch/graphstore/author.go",
		"\t\treturn author{Kind: authorPerson, ID: model.CanonicalLogin(*actor.Owner)}, true\n",
		"\t\tlogin := model.CanonicalLogin\n\t\treturn author{Kind: authorPerson, ID: login(*actor.Owner)}, true\n")
	_, err := walkCredentialRule(overlay)
	if err == nil || !strings.Contains(err.Error(), "author.go:") || !strings.Contains(err.Error(), "a call through the function value login") {
		t.Errorf("the walk over a provedAuthor that calls through a function value answers %v, want a failure naming the call and its place", err)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		if _, err := walkCredentialRule(nil); err != nil {
			t.Errorf("the walk over the tree's own code fails: %v", err)
		}
	})
}

// TestAMethodPromotedThroughAnEmbeddedFieldFailsTheCredentialRuleWalk: ActingCredential calling
// Holds on a type of graphstore's that embeds *model.Credential, which declares no Holds of its
// own, fails the walk, naming the call. Control: the call on actor.Credential itself walks.
func TestAMethodPromotedThroughAnEmbeddedFieldFailsTheCredentialRuleWalk(t *testing.T) {
	t.Parallel()
	const call = "PersonScope: actor.Credential.Holds(model.ScopePerson),"
	overlay := credentialRuleOverlay(t, nil, "internal/dispatch/graphstore/author.go",
		call, "PersonScope: heldCredential{actor.Credential}.Holds(model.ScopePerson),")
	overlay["internal/dispatch/graphstore/held_credential_fixture.go"] = "package graphstore\n\nimport \"github.com/sjawhar/envoy/internal/dispatch/model\"\n\ntype heldCredential struct{ *model.Credential }\n"
	_, err := walkCredentialRule(overlay)
	if err == nil || !strings.Contains(err.Error(), "a call of Holds, which "+envoyModule+"/internal/dispatch/graphstore.heldCredential does not declare") {
		t.Errorf("the walk over a call of a promoted method answers %v, want a failure naming Holds and heldCredential", err)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		text, err := walkCredentialRule(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "== method "+envoyModule+"/internal/dispatch/model.(*Credential).Holds ") {
			t.Errorf("the walk over %s holds no entry of model.(*Credential).Holds:\n%s", call, text)
		}
	})
}

// TestAnInitThatSetsAReachedVarIsInTheCredentialRule: an init function of graphstore that assigns a
// package-level var provedAuthor reads is an entry of the rule's text. Control: an init that
// assigns a var the rule does not read is not.
func TestAnInitThatSetsAReachedVarIsInTheCredentialRule(t *testing.T) {
	t.Parallel()
	const fixture = "internal/dispatch/graphstore/person_kind_fixture.go"
	reached := credentialRuleOverlay(t, nil, "internal/dispatch/graphstore/author.go",
		"return author{Kind: authorPerson, ID: model.CanonicalLogin(*actor.Owner)}, true",
		"return author{Kind: personKind, ID: model.CanonicalLogin(*actor.Owner)}, true")
	reached[fixture] = "package graphstore\n\nvar personKind = authorPerson\n\nfunc init() { personKind = \"human\" }\n"
	text, err := walkCredentialRule(reached)
	if err != nil {
		t.Fatal(err)
	}
	header := "== init " + envoyModule + "/internal/dispatch/graphstore.init (" + fixture + ", 1)"
	if !strings.Contains(text, header) || !strings.Contains(text, `personKind = "human"`) {
		t.Errorf("the rule's text over an init that sets personKind, which provedAuthor reads, holds no %s:\n%s", header, text)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		unreached := map[string]string{fixture: "package graphstore\n\nvar unreachedKind string\n\nfunc init() { unreachedKind = \"human\" }\n"}
		text, err := walkCredentialRule(unreached)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, fixture) {
			t.Errorf("the rule's text holds an init that sets a var the rule does not read:\n%s", text)
		}
	})
}
