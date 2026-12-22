package transform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
)

func (e *extraction) analyze(ctx context.Context) error {
	for _, md := range e.moving {
		e.spans = append(e.spans, [2]token.Pos{md.start, md.end})
	}
	for _, g := range e.tests {
		e.spans = append(e.spans, [2]token.Pos{token.Pos(g.tf.Base()), token.Pos(g.tf.Base() + g.tf.Size() + 1)})
	}
	slices.SortFunc(e.spans, func(a, b [2]token.Pos) int { return cmp.Compare(a[0], b[0]) })
	merged := e.spans[:0]
	for _, s := range e.spans {
		if n := len(merged); n > 0 && s[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], s[1])
			continue
		}
		merged = append(merged, s)
	}
	e.spans = merged
	if err := e.readPackageNames(ctx); err != nil {
		return err
	}
	syntax := make([]*ast.File, len(e.pkgFiles))
	for i, g := range e.pkgFiles {
		syntax[i] = g.f
	}
	var external *types.Package
	var externalUses map[*ast.Ident]types.Object
	var unbound []unboundName
	pass := func(standard types.Importer) {
		conf := e.typeConfig(ctx, standard)
		e.info = &types.Info{
			Defs:   map[*ast.Ident]types.Object{},
			Uses:   map[*ast.Ident]types.Object{},
			Scopes: map[ast.Node]*types.Scope{},
			Types:  map[ast.Expr]types.TypeAndValue{},
		}
		e.pkg, _ = conf.Check(e.x.SourcePackage, e.fset, syntax, e.info)
		unbound = e.recoverUses()
		external, externalUses = e.externalTypeUses(conf)
	}
	pass(nil)
	if len(e.unresolvedMovedMembers(externalUses)) != 0 {
		pass(e.standardTypes(ctx))
		for _, sel := range e.unresolvedMovedMembers(externalUses) {
			g := e.files[e.fset.File(sel.Pos())]
			reason := fmt.Sprintf("cannot resolve %s in %s, and the move removes access to a member with that name", sel.Sel.Name, declName(g, sel.Pos()))
			if e.standardUnavailable {
				reason = fmt.Sprintf("cannot resolve %s in %s because the installed Go tool could not be read, and the move removes access to a member with that name", sel.Sel.Name, declName(g, sel.Pos()))
			}
			e.findings = append(e.findings, g.finding("unresolved-member", sel.Sel.Pos(), reason))
		}
	}

	e.fwd, e.fwdIDs = map[types.Object]bool{}, map[string]bool{}
	for _, md := range e.moving {
		for _, id := range declared(md.decl) {
			if obj := e.info.Defs[id]; obj != nil && obj.Exported() {
				e.fwd[obj] = true
				e.fwdIDs[obj.Name()] = true
			}
		}
	}
	// A name that may refer to a declaration the move takes from its file's package, where no
	// forwarder keeps the name, is a reference the move may break and no rewrite can settle.
	for _, u := range unbound {
		if !e.moved(u.obj.Pos()) || e.moved(u.id.Pos()) || e.x.Aliases && e.fwd[u.obj] {
			continue
		}
		g := e.files[e.fset.File(u.id.Pos())]
		e.findings = append(e.findings, g.finding("unresolved-reference", u.id.Pos(), fmt.Sprintf("%s uses %s %s rather than the declaration map %s moves to %s",
			declName(g, u.id.Pos()), u.id.Name, u.why, e.x.ID, e.x.DestPackage)))
	}
	e.refs, e.inner, e.local = map[*goFile][]*ast.Ident{}, map[*goFile]map[string]bool{}, map[*goFile]map[string]string{}
	for id, obj := range e.info.Uses {
		e.checkUse(id, obj)
		if !e.x.Aliases && e.fwd[obj] && !e.moved(id.Pos()) {
			g := e.files[e.fset.File(id.Pos())]
			e.refs[g] = append(e.refs[g], id)
		}
	}
	if e.x.Aliases {
		e.checkSignatures()
	} else {
		for id, obj := range e.info.Defs {
			if obj != nil && obj.Parent() != nil && obj.Parent() != e.pkg.Scope() {
				e.declareInner(e.files[e.fset.File(id.Pos())], id.Name)
			}
		}
	}
	e.checkUnkeyedLiterals()
	e.checkMethods()
	e.checkPrivateConversions()
	e.checkExternalTestUses(external, externalUses)
	e.checkDestinationPackage(ctx)
	if len(e.findings) > 0 {
		return e.x.refuse(ctx, e.findings)
	}
	return nil
}

// recoverUses adds to e.info.Uses each reference of the source package's files that the check
// did not record. The check types an imported package as one with no members, and go/types does
// not visit what an invalid operand or type makes moot: the type an invalid value is asserted
// to, the type arguments of an invalid generic type, the keys of a literal of an invalid type.
// Each such identifier is bound as go/types binds a name, in the innermost scope the check
// recorded around it and at its own position, so a local declaration of the same name still
// hides a package-level one. It returns, unbound, each such identifier that may yet name a
// top-level declaration of the package: a bare literal key, which names a field where the
// literal's type is a struct, and a name inside a function literal the check did not reach,
// whose own declarations it does not know.
func (e *extraction) recoverUses() []unboundName {
	var unbound []unboundName
	top := e.pkg.Scope()
	for _, g := range e.pkgFiles {
		ast.PreorderStack(g.f, nil, func(n ast.Node, ancestors []ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok || e.info.Uses[id] != nil {
				return true
			}
			if _, ok := e.info.Defs[id]; ok {
				return true
			}
			parent := ancestors[len(ancestors)-1]
			kv, _ := parent.(*ast.KeyValueExpr)
			key := kv != nil && kv.Key == id
			if !key && !mayRefer(id, parent) {
				return true
			}
			obj, reached := e.binding(id, ancestors)
			switch {
			case !reached:
				if obj := top.Lookup(id.Name); obj != nil {
					unbound = append(unbound, unboundName{id, obj, "inside a function literal the type check did not reach, so it may name a local declaration"})
				}
			case key:
				if obj != nil && obj.Parent() == top {
					unbound = append(unbound, unboundName{id, obj, "as the key of a literal whose type the type check could not read, so it may name a field"})
				}
			case obj != nil:
				e.info.Uses[id] = obj
			}
			return true
		})
	}
	return unbound
}

// An unboundName is an identifier the check left unrecorded that may name obj, a top-level
// declaration of the source package, and may be what why says instead.
type unboundName struct {
	id  *ast.Ident
	obj types.Object
	why string
}

// mayRefer reports whether id, a child of parent, can stand for an object a scope holds: not
// where it declares a name, selects a field or method, or labels a statement.
func mayRefer(id *ast.Ident, parent ast.Node) bool {
	switch p := parent.(type) {
	case *ast.File, *ast.ImportSpec, *ast.LabeledStmt, *ast.BranchStmt:
		return false
	case *ast.FuncDecl:
		return p.Name != id
	case *ast.TypeSpec:
		return p.Name != id
	case *ast.ValueSpec:
		return !slices.Contains(p.Names, id)
	case *ast.Field:
		return !slices.Contains(p.Names, id)
	case *ast.SelectorExpr:
		return p.Sel != id
	case *ast.AssignStmt:
		return p.Tok != token.DEFINE || !slices.Contains(p.Lhs, ast.Expr(id))
	case *ast.RangeStmt:
		return p.Tok != token.DEFINE || p.Key != id && p.Value != id
	}
	return true
}

// binding is the object id names in the innermost scope the check recorded among its ancestors,
// looked up at id's position, or nil where no scope holds the name. It reports false inside a
// function the check did not reach, whose own declarations it does not know.
func (e *extraction) binding(id *ast.Ident, ancestors []ast.Node) (types.Object, bool) {
	for i := len(ancestors) - 1; i >= 0; i-- {
		node, function := ancestors[i], false
		switch n := node.(type) {
		case *ast.FuncDecl:
			node, function = n.Type, true
		case *ast.FuncLit:
			node, function = n.Type, true
		}
		if scope := e.info.Scopes[node]; scope != nil {
			_, obj := scope.LookupParent(id.Name, id.Pos())
			return obj, true
		}
		if function {
			return nil, false
		}
	}
	return nil, true
}

func (e *extraction) standardTypes(ctx context.Context) types.Importer {
	exports := e.standardExports(ctx)
	return importer.ForCompiler(token.NewFileSet(), "gc", func(p string) (io.ReadCloser, error) {
		if file := exports[p]; file != "" {
			return os.Open(file)
		}
		return nil, fmt.Errorf("no standard-library export for %s", p)
	})
}

// Use the installed Go tool, not the build path of this executable. A binary
// built with -trimpath or copied from another machine may have no usable GOROOT.
func (e *extraction) standardExports(ctx context.Context) map[string]string {
	e.standardUnavailable = false
	blocked := map[string]bool{"GOCACHEPROG": true, "GOOS": true, "GOARCH": true, "GOEXPERIMENT": true, "GOROOT": true}
	env := make([]string, 0, len(os.Environ())+8)
	for _, setting := range os.Environ() {
		name, _, _ := strings.Cut(setting, "=")
		if !blocked[name] {
			env = append(env, setting)
		}
	}
	env = append(env, "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off",
		"GOENV=off", "GOFLAGS=", "GO111MODULE=off", "CGO_ENABLED=0")
	rootCmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	rootCmd.Env = env
	rawRoot, err := rootCmd.Output()
	if err != nil {
		e.standardUnavailable = true
		return nil
	}
	root := strings.TrimSpace(string(rawRoot))
	if !filepath.IsAbs(root) {
		e.standardUnavailable = true
		return nil
	}
	var pkgs []string
	for p := range e.names {
		switch p {
		case ".", "cmd", "std", "all", "tool", "work":
			continue
		}
		if !fs.ValidPath(p) || p == "..." || strings.HasPrefix(p, ".../") || strings.Contains(p, "/.../") || strings.HasSuffix(p, "/...") {
			continue
		}
		if dir, err := os.Stat(filepath.Join(root, "src", filepath.FromSlash(p))); err == nil && dir.IsDir() {
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return nil
	}
	slices.Sort(pkgs)
	cmd := exec.CommandContext(ctx, "go", append([]string{"list", "-e", "-export", "-json", "--"}, pkgs...)...)
	cmd.Dir, cmd.Env = root, env
	out, err := cmd.Output()
	if err != nil {
		e.standardUnavailable = true
		return nil
	}
	exports := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			ImportPath, Export string
			Standard           bool
		}
		err := dec.Decode(&pkg)
		if err == io.EOF {
			break
		}
		if err != nil {
			e.standardUnavailable = true
			return nil
		}
		if pkg.Standard && filepath.IsAbs(pkg.Export) {
			exports[pkg.ImportPath] = pkg.Export
		}
	}
	return exports
}

func (e *extraction) typeConfig(ctx context.Context, standard types.Importer) types.Config {
	imported := map[string]*types.Package{}
	conf := types.Config{Error: func(error) {}, FakeImportC: true}
	conf.Importer = importerFunc(func(p string) (*types.Package, error) {
		if pkg, ok := imported[p]; ok {
			return pkg, nil
		}
		if standard != nil {
			if pkg, err := standard.Import(p); err == nil {
				imported[p] = pkg
				return pkg, nil
			}
		}
		name := e.names[p].name
		if name == "" {
			name = path.Base(p)
		}
		pkg := types.NewPackage(p, name)
		pkg.MarkComplete()
		imported[p] = pkg
		if standard != nil {
			if files := e.localImports[p]; len(files) != 0 {
				if typed := e.checkLocalImport(ctx, p, files, conf); typed != nil {
					imported[p] = typed
					return typed, nil
				}
			}
		}
		return pkg, nil
	})
	return conf
}

func (e *extraction) checkLocalImport(ctx context.Context, pkg string, entries []*gitx.Entry, conf types.Config) *types.Package {
	oids := make([]string, len(entries))
	for i, en := range entries {
		oids[i] = en.OID
	}
	blobs, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	files := make([]*ast.File, 0, len(entries))
	for _, en := range entries {
		f, err := parser.ParseFile(fset, en.Path, blobs[en.OID], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		if f.Name.Name == e.names[pkg].name && !constrained(&goFile{path: en.Path, f: f}) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return nil
	}
	conf.IgnoreFuncBodies = true
	typed, _ := conf.Check(pkg, fset, files, nil)
	return typed
}

func (e *extraction) unresolvedMovedMembers(externalUses map[*ast.Ident]types.Object) []*ast.SelectorExpr {
	names, testNames, externalHooks := map[string]bool{}, map[string]bool{}, map[string]bool{}
	movesExternal := slices.ContainsFunc(e.external, func(g *goFile) bool { return e.moved(g.f.Package) })
	for _, obj := range e.info.Defs {
		if obj == nil || obj.Parent() == e.pkg.Scope() {
			continue
		}
		testOnly := false
		switch member := obj.(type) {
		case *types.Func:
			file := e.files[e.fset.File(obj.Pos())]
			testOnly = file != nil && file.test()
			if movesExternal && testOnly && obj.Exported() {
				externalHooks[obj.Name()] = true
			}
			if !e.moved(obj.Pos()) || obj.Exported() && !testOnly {
				continue
			}
		case *types.Var:
			if !member.IsField() || obj.Exported() || !e.moved(obj.Pos()) {
				continue
			}
		default:
			continue
		}
		if testOnly {
			testNames[obj.Name()] = true
		} else {
			names[obj.Name()] = true
		}
	}
	if len(names) == 0 && len(testNames) == 0 && len(externalHooks) == 0 {
		return nil
	}
	var unresolved []*ast.SelectorExpr
	scan := func(files []*goFile, uses map[*ast.Ident]types.Object, movedUses map[string]bool) {
		for _, g := range files {
			ast.Inspect(g.f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || uses[sel.Sel] != nil {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok {
					if _, isPackage := uses[id].(*types.PkgName); isPackage {
						return true
					}
				}
				if e.moved(sel.Pos()) {
					if movedUses[sel.Sel.Name] {
						unresolved = append(unresolved, sel)
					}
					return true
				}
				if names[sel.Sel.Name] || g.test() && testNames[sel.Sel.Name] {
					unresolved = append(unresolved, sel)
				}
				return true
			})
		}
	}
	scan(e.pkgFiles, e.info.Uses, nil)
	scan(e.external, externalUses, externalHooks)
	return unresolved
}

func (e *extraction) externalTypeUses(conf types.Config) (*types.Package, map[*ast.Ident]types.Object) {
	if len(e.external) == 0 {
		return nil, nil
	}
	syntax := make([]*ast.File, len(e.external))
	for i, g := range e.external {
		syntax[i] = g.f
	}
	imports := conf.Importer
	conf.Importer = importerFunc(func(p string) (*types.Package, error) {
		if p == e.x.SourcePackage {
			return e.pkg, nil
		}
		return imports.Import(p)
	})
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	external, _ := conf.Check(e.x.SourcePackage+"_test", e.fset, syntax, info)
	return external, info.Uses
}

// A source-package test helper is unavailable across the move unless it is a
// method that moves with its receiver and the external test also moves.
func (e *extraction) checkExternalTestUses(external *types.Package, uses map[*ast.Ident]types.Object) {
	for id, obj := range uses {
		useMoves, declMoves := e.moved(id.Pos()), e.moved(obj.Pos())
		switch obj.Pkg() {
		case e.pkg:
			if !useMoves && !declMoves {
				continue
			}
			if useMoves && declMoves && e.receiverMovesWithTest(obj) {
				continue
			}
		case external:
			if useMoves == declMoves {
				continue
			}
		default:
			continue
		}
		hook := e.files[e.fset.File(obj.Pos())]
		if hook == nil || !hook.test() {
			continue
		}
		g := e.files[e.fset.File(id.Pos())]
		e.findings = append(e.findings, g.finding("moved-test-dependency", id.Pos(),
			fmt.Sprintf("%s uses %s from %s, which will not resolve in that test after the move",
				declName(g, id.Pos()), id.Name, hook.path)))
	}
}

func (e *extraction) receiverMovesWithTest(obj types.Object) bool {
	f, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	recv := f.Signature().Recv()
	if recv == nil {
		return false
	}
	named := namedOf(recv.Type())
	return named != nil && e.fwd[named.Origin().Obj()]
}

// namedOf is the named type t or the pointer t points to, through aliases, else nil.
func namedOf(t types.Type) *types.Named {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, _ := t.(*types.Named)
	return named
}

// declareInner records name as declared in g below package scope, where the name g refers to the
// destination package by must not reach.
func (e *extraction) declareInner(g *goFile, name string) {
	if e.inner[g] == nil {
		e.inner[g] = map[string]bool{}
	}
	e.inner[g][name] = true
}

// checkSignatures handles, with aliases, the text a forwarder copies from a moved declaration:
// an exported func's signature and an exported type's type parameters. Each name they declare
// is one the name for the destination package must not take in their file, and each unexported
// moved name they use is refused: the forwarder copies it into the source package, which no
// longer has it.
func (e *extraction) checkSignatures() {
	type copied struct {
		owner string
		node  ast.Node
	}
	for _, md := range e.moving {
		var parts []copied
		switch d := md.decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() {
				parts = append(parts, copied{d.Name.Name, d.Type})
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if s, ok := spec.(*ast.TypeSpec); ok && s.Name.IsExported() && s.TypeParams != nil {
					parts = append(parts, copied{s.Name.Name, s.TypeParams})
				}
			}
		}
		g := md.file
		for _, part := range parts {
			ast.Inspect(part.node, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				if e.info.Defs[id] != nil {
					e.declareInner(g, id.Name)
				}
				if obj := e.info.Uses[id]; obj != nil && obj.Pkg() == e.pkg && obj.Parent() == e.pkg.Scope() && !obj.Exported() && e.moved(obj.Pos()) {
					e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s's signature uses %s, which moves to %s unexported, so the forwarder left in %s cannot name it",
						part.owner, obj.Name(), e.x.DestPackage, e.x.SourcePackage)))
				}
				return true
			})
		}
	}
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(p string) (*types.Package, error) { return f(p) }

// declared lists the top-level names d declares: none for a method.
func declared(d ast.Decl) []*ast.Ident {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return []*ast.Ident{d.Name}
		}
	case *ast.GenDecl:
		var ids []*ast.Ident
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				ids = append(ids, s.Name)
			case *ast.ValueSpec:
				ids = append(ids, s.Names...)
			}
		}
		return ids
	}
	return nil
}

// moved reports whether p is in what moves.
func (e *extraction) moved(p token.Pos) bool {
	_, found := slices.BinarySearchFunc(e.spans, p, func(s [2]token.Pos, p token.Pos) int {
		switch {
		case s[1] <= p:
			return -1
		case s[0] > p:
			return 1
		}
		return 0
	})
	return found
}

// movedTest is the moved test file that holds p, or nil.
func (e *extraction) movedTest(p token.Pos) *goFile {
	for _, g := range e.tests {
		if g.contains(p) {
			return g
		}
	}
	return nil
}

// checkUse records the use of obj at id where the move breaks it.
func (e *extraction) checkUse(id *ast.Ident, obj types.Object) {
	g := e.files[e.fset.File(id.Pos())]
	if g == nil || obj == nil {
		return
	}
	inside := e.moved(id.Pos())
	if pn, ok := obj.(*types.PkgName); ok {
		if inside && pn.Imported().Path() == e.x.DestPackage {
			e.findings = append(e.findings, g.finding("destination-import", id.Pos(), fmt.Sprintf("%s uses %s, the package it moves into", declName(g, id.Pos()), e.x.DestPackage)))
		}
		return
	}
	if obj.Pkg() != e.pkg {
		return
	}
	top := obj.Parent() == e.pkg.Scope()
	declaredMoved := e.moved(obj.Pos())
	switch {
	case inside && top && !declaredMoved:
		e.findings = append(e.findings, g.finding("unmoved-dependency", id.Pos(), fmt.Sprintf("%s uses %s, which map %s leaves in %s", declName(g, id.Pos()), obj.Name(), e.x.ID, e.x.SourcePackage)))
	case inside || !declaredMoved || e.fwd[obj]:
	case e.movedTest(obj.Pos()) != nil:
		e.findings = append(e.findings, g.finding("moved-test-dependency", id.Pos(), fmt.Sprintf("%s uses %s, which moves with %s to %s", declName(g, id.Pos()), obj.Name(), e.movedTest(obj.Pos()).path, e.x.DestPackage)))
	case top:
		e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s uses %s, which moves to %s unexported", declName(g, id.Pos()), obj.Name(), e.x.DestPackage)))
	case obj.Exported():
	default:
		owner := e.files[e.fset.File(obj.Pos())]
		switch o := obj.(type) {
		case *types.Func:
			e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s calls %s, an unexported method of moved type %s", declName(g, id.Pos()), o.Name(), receiverName(o))))
		case *types.Var:
			if o.IsField() && owner != nil {
				e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s uses %s, an unexported field of moved type %s", declName(g, id.Pos()), o.Name(), declName(owner, o.Pos()))))
			}
		}
	}
}

// receiverName is the name of the type a method is declared on.
func receiverName(f *types.Func) string {
	sig, ok := f.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "?"
	}
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return t.String()
}

// An unkeyed literal can no longer set private fields of a moved type.
// Even when every field is exported, go vet rejects the cross-package literal.
func (e *extraction) checkUnkeyedLiterals() {
	for expr, tv := range e.info.Types {
		lit, ok := expr.(*ast.CompositeLit)
		if !ok || len(lit.Elts) == 0 || e.moved(lit.Pos()) {
			continue
		}
		if _, keyed := lit.Elts[0].(*ast.KeyValueExpr); keyed {
			continue
		}
		named := namedOf(tv.Type)
		if named == nil || named.Obj().Pkg() != e.pkg || !e.moved(named.Obj().Pos()) {
			continue
		}
		if _, ok := named.Underlying().(*types.Struct); !ok {
			continue
		}
		g := e.files[e.fset.File(lit.Pos())]
		e.findings = append(e.findings, g.finding("unkeyed-literal", lit.Pos(),
			fmt.Sprintf("%s constructs moved struct %s without field names", declName(g, lit.Pos()), named.Obj().Name())))
	}
}

// checkMethods records methods which depend on an unexported method name continuing to belong to
// the source package.
func (e *extraction) checkMethods() {
	movedMethods := map[string]string{}
	movedInterfaces := map[string]string{}
	for _, md := range e.moving {
		if d, ok := md.decl.(*ast.FuncDecl); ok && d.Recv != nil && !d.Name.IsExported() {
			movedMethods[d.Name.Name] = receiverBase(d.Recv)
		}
		ast.Inspect(md.decl, func(n ast.Node) bool {
			it, ok := n.(*ast.InterfaceType)
			if !ok {
				return true
			}
			tv, ok := e.info.Types[it]
			if !ok || tv.Type == nil {
				return true
			}
			iface, ok := tv.Type.Underlying().(*types.Interface)
			if !ok {
				return true
			}
			iface.Complete()
			for i := range iface.NumMethods() {
				method := iface.Method(i)
				if !method.Exported() && method.Pkg() == e.pkg {
					movedInterfaces[method.Name()] = declName(md.file, it.Pos())
				}
			}
			return true
		})
	}
	for _, g := range append(e.pkgFiles, e.others...) {
		if e.movedTest(g.f.Package) != nil {
			continue
		}
		for _, d := range g.f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if g.test() && fd.Recv != nil && e.types[receiverBase(fd.Recv)] {
				e.findings = append(e.findings, g.finding("test-method", fd.Pos(), fmt.Sprintf("method %s on moved type %s", fd.Name.Name, receiverBase(fd.Recv))))
			}
			if fd.Recv != nil && !e.moved(fd.Pos()) {
				if iface := movedInterfaces[fd.Name.Name]; iface != "" {
					e.findings = append(e.findings, g.finding("private-method", fd.Name.Pos(), fmt.Sprintf("%s declares method %s, whose unexported name belongs to moved interface %s", declName(g, fd.Name.Pos()), fd.Name.Name, iface)))
				}
			}
		}
		if len(movedMethods) == 0 {
			continue
		}
		ast.Inspect(g.f, func(n ast.Node) bool {
			it, ok := n.(*ast.InterfaceType)
			if !ok || e.moved(it.Pos()) {
				return true
			}
			for _, field := range it.Methods.List {
				for _, name := range field.Names {
					if t, ok := movedMethods[name.Name]; ok {
						e.findings = append(e.findings, g.finding("private-method", name.Pos(), fmt.Sprintf("%s declares interface method %s, which moved type %s satisfies only while it stays in %s", declName(g, name.Pos()), name.Name, t, e.x.SourcePackage)))
					}
				}
			}
			return true
		})
	}
}

// checkPrivateConversions records a conversion whose identical private fields cease to be
// identical once one named struct crosses the package boundary.
func (e *extraction) checkPrivateConversions() {
	for expr, result := range e.info.Types {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || !e.info.Types[call.Fun].IsType() {
			continue
		}
		left, right := namedOf(e.info.Types[call.Args[0]].Type), namedOf(result.Type)
		if left == nil || right == nil || left == right {
			continue
		}
		var moved, stays *types.Named
		switch {
		case e.movedPrivateStruct(left):
			moved, stays = left, right
		case e.movedPrivateStruct(right):
			moved, stays = right, left
		default:
			continue
		}
		if stays.Obj().Pkg() != e.pkg || e.moved(stays.Obj().Pos()) {
			continue
		}
		g := e.files[e.fset.File(call.Pos())]
		e.findings = append(e.findings, g.finding("private-method", call.Pos(), fmt.Sprintf("%s converts moved struct %s with unexported fields to %s, whose identical underlying struct is in %s", declName(g, call.Pos()), moved.Obj().Name(), stays.Obj().Name(), e.x.SourcePackage)))
	}
	for expr, tv := range e.info.Types {
		st, ok := expr.(*ast.StructType)
		if !ok || e.moved(st.Pos()) {
			continue
		}
		for _, md := range e.moving {
			for _, id := range declared(md.decl) {
				obj := e.info.Defs[id]
				if obj == nil {
					continue
				}
				named, ok := obj.Type().(*types.Named)
				if !ok || !e.movedPrivateStruct(named) || !types.Identical(tv.Type, named.Underlying()) {
					continue
				}
				g := e.files[e.fset.File(st.Pos())]
				e.findings = append(e.findings, g.finding("private-method", st.Pos(), fmt.Sprintf("%s spells the underlying struct of moved type %s with unexported fields", declName(g, st.Pos()), named.Obj().Name())))
			}
		}
	}
}

func (e *extraction) movedPrivateStruct(named *types.Named) bool {
	if named.Obj().Pkg() != e.pkg || !e.moved(named.Obj().Pos()) {
		return false
	}
	st, ok := named.Underlying().(*types.Struct)
	return ok && privateStructField(st)
}

func privateStructField(st *types.Struct) bool {
	for i := range st.NumFields() {
		field := st.Field(i)
		if !field.Exported() {
			return true
		}
		if nested, ok := field.Type().Underlying().(*types.Struct); ok && privateStructField(nested) {
			return true
		}
	}
	return false
}

// readPackageNames learns the package name and imports of every local package. A local package's
// imports are type-checked recursively, so its standard-library dependencies are available to
// the source package's second type-check pass.
func (e *extraction) readPackageNames(ctx context.Context) error {
	e.names = map[string]pkgName{}
	addName := func(p string) {
		if _, seen := e.names[p]; seen {
			return
		}
		name, sure := guessName(p)
		e.names[p] = pkgName{name, sure}
	}
	for _, files := range [][]*goFile{e.pkgFiles, e.external} {
		for _, g := range files {
			for _, spec := range g.f.Imports {
				if p, err := strconv.Unquote(spec.Path.Value); err == nil {
					addName(p)
				}
			}
		}
	}
	var mods []string
	for _, en := range e.entries {
		if path.Base(en.Path) == "go.mod" {
			mods = append(mods, en.OID)
		}
	}
	blobs, err := e.r.Blobs(ctx, mods)
	if err != nil {
		return err
	}
	modules := map[string]string{}
	goFiles := map[string][]*gitx.Entry{}
	for i := range e.entries {
		en := &e.entries[i]
		switch {
		case path.Base(en.Path) == "go.mod":
			if mod := modfile.ModulePath(blobs[en.OID]); mod != "" {
				modules[mod] = path.Dir(en.Path)
			}
		case en.Type == "blob" && en.Mode != "120000" && strings.HasSuffix(en.Path, ".go") && !strings.HasSuffix(en.Path, "_test.go"):
			goFiles[path.Dir(en.Path)] = append(goFiles[path.Dir(en.Path)], en)
		}
	}
	e.localImports = map[string][]*gitx.Entry{}
	for dir, files := range goFiles {
		best, root := "", ""
		for mod, candidate := range modules {
			within := candidate == "." || dir == candidate || strings.HasPrefix(dir, candidate+"/")
			if within && len(candidate) > len(root) {
				best, root = mod, candidate
			}
		}
		if best == "" {
			continue
		}
		rel := dir
		if root != "." {
			rel = strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
		}
		p := path.Join(best, rel)
		e.localImports[p] = files
		addName(p)
	}
	var oids []string
	for _, files := range e.localImports {
		for _, en := range files {
			oids = append(oids, en.OID)
		}
	}
	sources, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return err
	}
	e.imports = map[string][]string{}
	for pkg, files := range e.localImports {
		imports := map[string]bool{}
		named := false
		for _, en := range files {
			f, err := parser.ParseFile(token.NewFileSet(), en.Path, sources[en.OID], parser.ImportsOnly|parser.ParseComments)
			if err != nil || buildConstrained(f) {
				continue
			}
			if !named {
				e.names[pkg] = pkgName{f.Name.Name, true}
				named = true
			}
			for _, spec := range f.Imports {
				if p, err := strconv.Unquote(spec.Path.Value); err == nil {
					addName(p)
					imports[p] = true
				}
			}
		}
		e.imports[pkg] = slices.Sorted(maps.Keys(imports))
	}
	return nil
}

// checkDestinationPackage refuses a destination package that already declares a name the move
// brings, or whose imports would make the destination package reach itself after the move.
func (e *extraction) checkDestinationPackage(ctx context.Context) {
	destName := e.destName
	brought := map[string]map[string]bool{destName: {}, destName + "_test": {}}
	for _, md := range e.moving {
		for _, id := range declared(md.decl) {
			brought[destName][id.Name] = true
		}
		e.checkMovedImportCycle(md)
	}
	for _, g := range e.tests {
		clause := destName
		external := strings.HasSuffix(g.f.Name.Name, "_test")
		if external {
			clause += "_test"
		}
		for _, d := range g.f.Decls {
			for _, id := range declared(d) {
				brought[clause][id.Name] = true
			}
		}
		if external {
			continue
		}
		for _, spec := range g.f.Imports {
			if p, err := strconv.Unquote(spec.Path.Value); err == nil && e.packageReaches(p, e.x.DestPackage, false) {
				e.findings = append(e.findings, g.finding("import-cycle", spec.Pos(), fmt.Sprintf("%s imports %s, which reaches %s after the move", g.path, p, e.x.DestPackage)))
			}
		}
	}
	sourceImportsDest := e.sourceImportsDestination()
	for _, g := range e.others {
		for _, d := range g.f.Decls {
			for _, id := range declared(d) {
				if brought[g.f.Name.Name][id.Name] && id.Name != "_" && id.Name != "init" {
					e.findings = append(e.findings, g.finding("occupied-destination", id.Pos(), fmt.Sprintf("%s already declares %s, which map %s moves into %s", g.path, id.Name, e.x.ID, e.x.DestPackage)))
				}
			}
		}
		if g.f.Name.Name != destName || constrained(g) {
			continue
		}
		for _, spec := range g.f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err == nil && (e.packageReaches(p, e.x.DestPackage, sourceImportsDest) || !e.x.Aliases && e.rewritesImporter(ctx, p)) {
				e.findings = append(e.findings, g.finding("import-cycle", spec.Pos(), fmt.Sprintf("%s imports %s, which reaches %s after the move", g.path, p, e.x.DestPackage)))
			}
		}
	}
}

func (e *extraction) rewritesImporter(ctx context.Context, pkg string) bool {
	entries := e.localImports[pkg]
	oids := make([]string, len(entries))
	for i, entry := range entries {
		oids[i] = entry.OID
	}
	blobs, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, entry.Path, blobs[entry.OID], parser.ParseComments)
		if err != nil || constrained(&goFile{path: entry.Path, f: f}) {
			continue
		}
		local := importedAs(f, e.x.SourcePackage, e.name)
		if local == "" {
			continue
		}
		found := false
		ast.Inspect(f, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if ok && id.Name == local && e.fwdIDs[sel.Sel.Name] {
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func (e *extraction) checkMovedImportCycle(md *movedDecl) {
	seen := map[string]bool{}
	ast.Inspect(md.decl, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || seen[id.Name] {
			return true
		}
		pn, ok := e.info.Uses[id].(*types.PkgName)
		if !ok {
			return true
		}
		p := pn.Imported().Path()
		if p == e.x.DestPackage || !e.packageReaches(p, e.x.DestPackage, false) {
			return true
		}
		seen[id.Name] = true
		g := md.file
		e.findings = append(e.findings, g.finding("import-cycle", id.Pos(), fmt.Sprintf("%s imports %s, which reaches %s after the move", declName(g, id.Pos()), p, e.x.DestPackage)))
		return true
	})
}

func (e *extraction) sourceImportsDestination() bool {
	return e.x.Aliases && len(e.fwd) > 0 || !e.x.Aliases && len(e.refs) > 0
}

func (e *extraction) packageReaches(start, target string, sourceImportsDest bool) bool {
	seen := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if p == target {
			return true
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		queue = append(queue, e.imports[p]...)
		if sourceImportsDest && p == e.x.SourcePackage {
			queue = append(queue, e.x.DestPackage)
		}
	}
	return false
}
