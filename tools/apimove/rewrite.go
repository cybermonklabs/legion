package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type rewriter struct {
	p      *pkg
	fset   *token.FileSet
	ctx    build.Context
	dest   map[*decl]string
	names  map[types.Object]string
	server *decl
	upper  *upperServerState
	// wrapper is set when an earlier move left the api server as a wrapper of core.Server: its
	// methods then move as methods of each package's own Server, which wraps the same core.Server.
	wrapper bool
	// twinReport says where each file that the build tags leave out goes.
	twinReport []string
	// packageNames holds, by name, the paths of the packages that the api package imports.
	packageNames map[string]map[string]bool
	fileImports  map[fragmentFile]*fragmentImports
}

func newRewrite(p *pkg, fset *token.FileSet, placements map[*decl]string) (*rewriter, error) {
	rw := &rewriter{
		p: p, fset: fset, ctx: build.Default, dest: placements,
		names: map[types.Object]string{},
	}
	for _, d := range p.decls {
		if !validMovePackage(placements[d]) {
			return nil, fmt.Errorf("no valid destination for %s:%s", d.file.name, d.name())
		}
		if p.sourceLabel() == "core" && d.kind == "method" && d.recv == p.serverName() && placements[d] != "core" {
			method := p.info.Defs[d.node.(*ast.FuncDecl).Name].(*types.Func)
			if _, pointer := types.Unalias(method.Signature().Recv().Type()).(*types.Pointer); !pointer {
				return nil, fmt.Errorf("%s: cannot move %s to %s without changing how its value receiver is copied", fset.Position(d.node.Pos()), d.name(), placements[d])
			}
		}
		if spec := typeSpec(d.node); spec != nil && spec.Name.Name == p.serverName() {
			rw.server = d
		}
	}
	if rw.server != nil && rw.dest[rw.server] != "core" && !(p.sourceLabel() == "api" && rw.dest[rw.server] == "api") {
		return nil, fmt.Errorf("server belongs in api/core, got %s", rw.dest[rw.server])
	}
	rw.wrapper = rw.server != nil && rw.dest[rw.server] == "api" && p.serverWrapper(rw.server) != nil
	forced, err := rw.structuralMethodNames()
	if err != nil {
		return nil, err
	}
	forcedSpellings := make(map[string]bool)
	for obj, name := range forced {
		rw.names[obj] = name
		forcedSpellings[name] = true
	}

	used := map[string]map[string]bool{}
	for _, d := range p.decls {
		for _, obj := range rw.declaredObjects(d) {
			scope := rw.namespace(d, obj)
			if used[scope] == nil {
				used[scope] = map[string]bool{}
			}
			used[scope][obj.Name()] = true
		}
	}
	existing, err := existingNames(p.apiDir(p.dir), p.sourceLabel(), placements)
	if err != nil {
		return nil, err
	}
	if p.sourceLabel() == "core" {
		for _, d := range p.decls {
			dest := placements[d]
			if d.kind == "type" && d != rw.server && existing[dest][d.name()] {
				delete(existing, dest+"."+d.name())
			}
		}
	}
	for scope, names := range existing {
		if used[scope] == nil {
			used[scope] = map[string]bool{}
		}
		for name := range names {
			used[scope][name] = true
		}
	}
	export := map[types.Object]bool{}
	for _, d := range p.decls {
		if p.isRefusalForwardList(d) {
			continue
		}
		ast.Inspect(d.node, func(node ast.Node) bool {
			id, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			obj := origin(p.info.Uses[id])
			if owner := p.declOf(obj); owner != nil && rw.dest[owner] != rw.dest[d] {
				export[obj] = true
			}
			return true
		})
		rw.collectCoreTestAliasExports(d, export)
		rw.collectForwardedSignatureExports(d, export)
	}
	rw.collectLiteralExports(export)
	embedded := map[types.Object]types.Object{}
	for id, defined := range p.info.Defs {
		field, ok := defined.(*types.Var)
		typ, local := p.info.Uses[id].(*types.TypeName)
		if !ok || !field.Embedded() || !local || typ.Pkg() != p.types {
			continue
		}
		embedded[field] = typ
		if d := p.declOf(field); export[field] || rw.sharedServerFields(d) {
			export[typ] = true
		}
	}
	for _, d := range p.decls {
		for _, obj := range rw.declaredObjects(d) {
			if d == rw.server && rw.wrapper {
				// The api server that wraps core.Server stays in api under its own name.
				continue
			}
			if d == rw.server && rw.dest[d] == "core" && obj.Name() == "server" {
				if used["core"]["Server"] {
					return nil, fmt.Errorf("core already declares Server")
				}
				rw.names[obj] = "Server"
				used["core"]["Server"] = true
				continue
			}
			if rw.names[obj] != "" || obj.Name() == "_" || obj.Name() == "init" {
				continue
			}
			// A name an earlier move already declared in the destination package takes a suffix,
			// and a name that another package now reads is exported.
			collides := embedded[obj] == nil && rw.dest[d] != p.sourceLabel() && existing[rw.namespace(d, obj)][obj.Name()]
			exports := !obj.Exported() && embedded[obj] == nil &&
				(export[obj] || isField(obj) && rw.sharedServerFields(d))
			if !collides && !exports {
				continue
			}
			scope := used[rw.namespace(d, obj)]
			name := obj.Name()
			if exports {
				name = exported(name)
			}
			for scope[name] || forcedSpellings[name] || rw.memberNameExists(d, obj, name) || rw.shadowsEmbedded(used, d, name) {
				name += "ForAPI"
			}
			scope[name] = true
			rw.names[obj] = name
		}
	}
	for field, typ := range embedded {
		if name := rw.renamed(typ); name != field.Name() {
			rw.names[field] = name
		}
	}
	if shadows := rw.embeddedShadows(existing); len(shadows) != 0 {
		return nil, errors.New(strings.Join(shadows, "\n"))
	}
	return rw, nil
}

// shadowsEmbedded says whether the name name for the api server method d would put one name on
// core.Server and on a Server that embeds it, where a call meant for the one finds the other.
func (rw *rewriter) shadowsEmbedded(used map[string]map[string]bool, d *decl, name string) bool {
	if !rw.wrapper || d.recv != "server" {
		return false
	}
	if rw.dest[d] != "core" {
		return used["core.server"][name]
	}
	for scope, names := range used {
		if dest, recv, ok := strings.Cut(scope, "."); ok && recv == "server" && dest != "core" && names[name] {
			return true
		}
	}
	return false
}

// embeddedShadows refuses a move after which a method of core.Server that this move writes or
// renames has the name of a method of a Server that embeds core.Server, or a renamed method of
// such a Server has the name of a method or field of core.Server. A call through the embedding
// Server would then find the other method: it still compiles, and it may call itself.
func (rw *rewriter) embeddedShadows(existing map[string]map[string]bool) []string {
	if !rw.wrapper {
		return nil
	}
	final := map[string]map[string]*decl{}
	add := func(scope, name string, d *decl) {
		if final[scope] == nil {
			final[scope] = map[string]*decl{}
		}
		if final[scope][name] == nil {
			final[scope][name] = d
		}
	}
	for scope, names := range existing {
		if dest, recv, ok := strings.Cut(scope, "."); ok && recv == "server" {
			for name := range names {
				add(dest, name, nil)
			}
		}
	}
	type moved struct {
		d       *decl
		name    string
		renamed bool
	}
	var methods []moved
	for _, d := range rw.p.decls {
		if d == rw.server {
			for _, obj := range rw.declaredObjects(d) {
				if isField(obj) {
					add("api", obj.Name(), d)
				}
			}
			continue
		}
		fn, ok := d.node.(*ast.FuncDecl)
		if !ok || d.recv != "server" {
			continue
		}
		obj := rw.p.info.Defs[fn.Name]
		if obj == nil {
			continue
		}
		name := rw.renamed(obj)
		add(rw.dest[d], name, d)
		methods = append(methods, moved{d, name, name != obj.Name()})
	}
	var shadows []string
	for _, m := range methods {
		dest := rw.dest[m.d]
		switch {
		case dest == "core":
			for _, scope := range sorted(final) {
				if other, ok := final[scope][m.name]; ok && scope != "core" && other != m.d {
					shadows = append(shadows, fmt.Sprintf("embedded name: %s goes to core.Server as %s, and the %s Server that embeds core.Server has a method or field %s", moveLocation(m.d), m.name, scope, m.name))
				}
			}
		case m.renamed:
			if _, ok := final["core"][m.name]; ok {
				shadows = append(shadows, fmt.Sprintf("embedded name: %s becomes %s of the %s Server, and core.Server, which it embeds, has a method or field %s", moveLocation(m.d), m.name, dest, m.name))
			}
		}
	}
	return shadows
}

func (rw *rewriter) memberNameExists(d *decl, obj types.Object, name string) bool {
	receiver := d.recv
	if isField(obj) {
		receiver = d.names[0]
	}
	if receiver == "" {
		return false
	}
	typ := rw.p.types.Scope().Lookup(receiver)
	if typ == nil {
		return false
	}
	found, index, _ := types.LookupFieldOrMethod(typ.Type(), true, rw.p.types, name)
	return found != nil || index != nil
}

func (rw *rewriter) sharedServerFields(d *decl) bool {
	return rw.p.sourceLabel() == "api" && d != nil && rw.dest[d] == "core" &&
		(d == rw.server || strings.HasPrefix(d.name(), "server") && strings.HasSuffix(d.name(), "State"))
}

func (rw *rewriter) declaredObjects(d *decl) []types.Object {
	var found []types.Object
	ast.Inspect(d.node, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		obj := origin(rw.p.info.Defs[id])
		if obj != nil && rw.p.declOf(obj) == d {
			found = append(found, obj)
		}
		return true
	})
	return found
}

func (rw *rewriter) namespace(d *decl, obj types.Object) string {
	name := rw.dest[d]
	if d.recv != "" {
		return name + "." + d.recv
	}
	if isField(obj) {
		return name + "." + d.names[0]
	}
	return name
}

func isField(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	return ok && v.IsField()
}

func origin(obj types.Object) types.Object {
	switch obj := obj.(type) {
	case *types.Var:
		return obj.Origin()
	case *types.Func:
		return obj.Origin()
	default:
		return obj
	}
}

func exported(name string) string {
	r, n := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(r)) + name[n:]
}

func (rw *rewriter) renamed(obj types.Object) string {
	if name, ok := rw.names[origin(obj)]; ok {
		return name
	}
	return obj.Name()
}

func (rw *rewriter) renameDecl(d *decl, name string) string {
	for _, obj := range rw.declaredObjects(d) {
		if obj.Name() == name && !isField(obj) {
			return rw.renamed(obj)
		}
	}
	return name
}

func (rw *rewriter) newReceiver(d *decl) string {
	if d.recv == rw.p.serverName() {
		if rw.dest[d] == "api" {
			return "server"
		}
		return "Server"
	}
	if spec := rw.p.types.Scope().Lookup(d.recv); spec != nil {
		return rw.renamed(spec)
	}
	return d.recv
}

func (rw *rewriter) movingServer() bool {
	return rw.p.sourceLabel() == "api" && rw.server != nil && rw.dest[rw.server] == "core"
}

// serverMethods says whether methods of the api server move as methods of each destination's
// Server: when this move takes the server to core, or when an earlier move already did.
func (rw *rewriter) serverMethods() bool {
	return rw.movingServer() || rw.wrapper || rw.server != nil && rw.p.sourceLabel() == "core"
}

type fragmentFile struct {
	source *file
	dest   string
}

type fragmentImports struct {
	reserved  map[string]bool
	generated map[string]string
}

func (rw *rewriter) importsForFile(source *file, dest string) *fragmentImports {
	key := fragmentFile{source, dest}
	if imports := rw.fileImports[key]; imports != nil {
		return imports
	}
	imports := &fragmentImports{reserved: map[string]bool{}, generated: map[string]string{}}
	for node := range ast.Preorder(source.ast) {
		if id, ok := node.(*ast.Ident); ok {
			imports.reserved[id.Name] = true
		}
	}
	if rw.fileImports == nil {
		rw.fileImports = map[fragmentFile]*fragmentImports{}
	}
	rw.fileImports[key] = imports
	return imports
}

func (rw *rewriter) fragment(d *decl) (renderedDecl, error) {
	result := renderedDecl{source: d, imports: map[string]string{}}
	piece := &fragmentRewrite{
		rewriter: rw, d: d, result: &result, pkg: rw.dest[d],
		imports: rw.importsForFile(d.file, rw.dest[d]), omitted: make(map[*ast.Ident]bool),
		coreTypes: make(map[*ast.Ident]bool), coreValues: make(map[types.Object]bool),
		coreExpressions: make(map[*ast.SelectorExpr]bool),
		coreCallees:     make(map[types.Object]bool), coreFunctions: make(map[*ast.Ident]bool),
		wrapperLiterals: make(map[*ast.Ident]bool),
		wrapperReturns:  make(map[*ast.ReturnStmt]*types.Signature),
	}
	for _, spec := range d.file.ast.Imports {
		var obj types.Object
		if spec.Name != nil {
			obj = rw.p.info.Defs[spec.Name]
		} else {
			obj = rw.p.info.Implicits[spec]
		}
		if name, ok := obj.(*types.PkgName); ok {
			piece.imports.reserved[name.Name()] = true
			if (d.imports[name.Name()] || name.Name() == ".") && name.Imported().Path() != rw.packagePath(rw.dest[d]) {
				result.imports[name.Name()] = name.Imported().Path()
			}
		}
	}
	piece.readCallbacks()
	piece.readWrapperReturns()
	piece.rewriteRefusalSiteNames()
	var literals []*ast.CompositeLit
	ast.Inspect(d.node, func(node ast.Node) bool {
		if piece.err != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.Field:
			if rw.upper != nil && rw.upper.field == node && rw.dest[d] != "api" {
				start := node.Pos()
				if node.Doc != nil {
					start = node.Doc.Pos()
				}
				piece.edit(start, node.End(), "")
				return false
			}
			piece.preserveFieldVisibility(node)
		case *ast.CallExpr:
			piece.adaptArguments(node)
		case *ast.ReturnStmt:
			piece.wrapCoreTestServerReturn(node)
			piece.unwrapReturnedServer(node)
		case *ast.SelectorExpr:
			return piece.selection(node)
		case *ast.Ident:
			if !piece.omitted[node] {
				piece.identifier(node)
			}
		case *ast.CompositeLit:
			piece.literal(node)
			literals = append(literals, node)
		}
		return true
	})
	for i := len(literals) - 1; i >= 0; i-- {
		piece.rewriteStructLiteral(literals[i])
	}
	return result, piece.err
}

type fragmentRewrite struct {
	*rewriter
	d               *decl
	result          *renderedDecl
	pkg             string
	imports         *fragmentImports
	omitted         map[*ast.Ident]bool
	coreTypes       map[*ast.Ident]bool
	coreValues      map[types.Object]bool
	coreExpressions map[*ast.SelectorExpr]bool
	coreCallees     map[types.Object]bool
	coreFunctions   map[*ast.Ident]bool
	// wrapperLiterals are the type names of api server literals that become the destination
	// package's own Server; wrapperReturns are the results to unwrap where a moved function
	// returns the api server, which becomes *core.Server outside api.
	wrapperLiterals map[*ast.Ident]bool
	wrapperReturns  map[*ast.ReturnStmt]*types.Signature
	err             error

	// wrapperLocals are the variables that hold a literal of the api server and nothing else.
	wrapperLocals map[types.Object]bool
}

func (f *fragmentRewrite) edit(start, end token.Pos, text string) {
	f.result.edits = append(f.result.edits, textEdit{
		start: f.fset.PositionFor(start, false).Offset,
		end:   f.fset.PositionFor(end, false).Offset,
		text:  text,
	})
}

func (f *fragmentRewrite) qualifier(pkg *types.Package) string {
	if pkg == nil {
		return ""
	}
	if pkg == f.p.types {
		return f.qualify(f.p.sourceLabel())
	}
	if pkg.Path() == f.packagePath(f.pkg) {
		// A package that an earlier move wrote is the destination itself.
		return ""
	}
	return f.importName(pkg.Name(), pkg.Path())
}

func (f *fragmentRewrite) qualify(pkg string) string {
	if pkg == f.pkg {
		return ""
	}
	return f.importName(filepath.Base(pkg), f.packagePath(pkg))
}

func (f *fragmentRewrite) importName(hint, path string) string {
	for _, alias := range sorted(f.result.imports) {
		if alias != "." && alias != "_" && f.result.imports[alias] == path {
			return alias
		}
	}
	if alias := f.imports.generated[path]; alias != "" {
		f.result.imports[alias] = path
		return alias
	}
	relative, apiPackage := strings.CutPrefix(path, f.p.apiPath()+"/")
	if parent, leaf, nested := strings.Cut(relative, "/"); apiPackage && nested && leaf == hint && f.takenPackageName(hint, path) {
		hint = parent + exported(leaf)
	}
	base := "apiMove" + exported(hint)
	alias := hint
	if apiPackage && f.takenPackageName(hint, path) {
		// Qualify the alias when another package uses the preferred name.
		alias = "api" + hint
	}
	if f.imports.reserved[alias] {
		alias = base
	}
	for i := 2; f.imports.reserved[alias]; i++ {
		alias = base + strconv.Itoa(i)
	}
	f.imports.reserved[alias] = true
	f.imports.generated[path] = alias
	f.result.imports[alias] = path
	return alias
}

// takenPackageName reports whether an imported or planned API package already uses the name.
func (rw *rewriter) takenPackageName(name, path string) bool {
	if rw.packageNames == nil {
		rw.packageNames = map[string]map[string]bool{}
		addName := func(name, path string) {
			if rw.packageNames[name] == nil {
				rw.packageNames[name] = map[string]bool{}
			}
			rw.packageNames[name][path] = true
		}
		for _, dest := range rw.dest {
			addName(filepath.Base(dest), rw.packagePath(dest))
		}
		var add func(pkg *types.Package, depth int)
		add = func(pkg *types.Package, depth int) {
			for _, imported := range pkg.Imports() {
				addName(imported.Name(), imported.Path())
				if depth == 0 && strings.HasPrefix(imported.Path(), rw.p.apiPath()+"/") {
					add(imported, 1)
				}
			}
		}
		add(rw.p.types, 0)
	}
	for other := range rw.packageNames[name] {
		if other != path {
			return true
		}
	}
	return false
}

func qualified(alias, name string) string {
	if alias == "" {
		return name
	}
	return alias + "." + name
}

func (f *fragmentRewrite) identifier(id *ast.Ident) {
	obj := origin(f.p.info.Defs[id])
	if obj != nil {
		if field, ok := obj.(*types.Var); ok && field.Embedded() {
			if typ := f.p.info.Uses[id]; f.p.declOf(typ) != nil {
				name := qualified(f.qualify(f.dest[f.p.declOf(typ)]), f.renamed(typ))
				if name != id.Name {
					f.edit(id.Pos(), id.End(), name)
				}
				return
			}
		}
		if name := f.renamed(obj); name != id.Name {
			f.edit(id.Pos(), id.End(), name)
		}
		return
	}
	obj = origin(f.p.info.Uses[id])
	if f.coreFunctions[id] {
		f.forwardCoreCallback(id, obj.(*types.Func))
		return
	}
	d := f.p.declOf(obj)
	if d == nil {
		return
	}
	if f.adaptCoreTestAlias(id) {
		return
	}
	name := f.renamed(obj)
	switch {
	case d == f.server && obj.Name() == f.p.serverName() && f.serverMethods():
		if f.p.sourceLabel() == "api" && f.pkg == "api" && !f.coreTypes[id] {
			return
		}
		if f.inMethodReceiver(id) {
			name = f.newReceiver(f.d)
		} else if f.wrapperLiterals[id] {
			name = "Server"
		} else {
			name = qualified(f.qualify("core"), "Server")
		}
	case isField(obj):
	default:
		name = qualified(f.qualify(f.dest[d]), name)
	}
	if name != id.Name {
		f.edit(id.Pos(), id.End(), name)
	}
}

func (f *fragmentRewrite) inMethodReceiver(id *ast.Ident) bool {
	d, ok := f.d.node.(*ast.FuncDecl)
	return ok && d.Recv != nil && d.Recv.Pos() <= id.Pos() && id.End() <= d.Recv.End()
}

func (f *fragmentRewrite) literal(lit *ast.CompositeLit) {
	if f.wrapper {
		f.wrapperLiteral(lit)
		return
	}
	if !f.movingServer() || f.pkg != "api" {
		return
	}
	id, ok := lit.Type.(*ast.Ident)
	if !ok || f.p.declOf(f.p.info.Uses[id]) != f.server {
		return
	}
	core := qualified(f.qualify("core"), "Server")
	if len(lit.Elts) == 0 {
		f.edit(lit.Rbrace, lit.Rbrace, "Server: &"+core+"{}")
		return
	}
	f.edit(lit.Lbrace, lit.Lbrace+1, "{Server: &"+core+"{")
	f.edit(lit.Rbrace, lit.Rbrace+1, "},}")
}

// wrapperLiteral rewrites a literal of the api server that leaves api. In a subject the literal
// names that subject's own Server, which has the same single field. In core the literal reduces to
// the core.Server it wraps.
func (f *fragmentRewrite) wrapperLiteral(lit *ast.CompositeLit) {
	id, ok := lit.Type.(*ast.Ident)
	if !ok || f.pkg == "api" || f.p.declOf(f.p.info.Uses[id]) != f.server {
		return
	}
	if f.pkg != "core" {
		f.wrapperLiterals[id] = true
		return
	}
	value := ast.Expr(nil)
	if len(lit.Elts) == 1 {
		if kv, ok := lit.Elts[0].(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Server" {
				value = kv.Value
			}
		}
	}
	if value == nil {
		f.err = fmt.Errorf("%s: a literal of the api server moves to core without its core.Server", moveLocation(f.d))
		return
	}
	f.omitted[id] = true
	f.edit(lit.Type.Pos(), value.Pos(), "(*")
	f.edit(value.End(), lit.Rbrace+1, ")")
}

func (f *fragmentRewrite) selection(sel *ast.SelectorExpr) bool {
	if x, ok := sel.X.(*ast.Ident); ok {
		if name, ok := f.p.info.Uses[x].(*types.PkgName); ok {
			// A name of the package that an earlier move wrote, read from inside that package,
			// loses its qualifier.
			if name.Imported().Path() == f.packagePath(f.pkg) {
				f.edit(x.Pos(), sel.Sel.Pos(), "")
			}
			return false
		}
	}
	selection := f.p.info.Selections[sel]
	if selection == nil {
		return true
	}
	f.omitted[sel.Sel] = true
	obj := origin(selection.Obj())
	owner := f.p.declOf(obj)
	if f.p.sourceLabel() == "core" && selection.Kind() != types.MethodExpr && f.hasWrapper(sel.X, f.pkg) {
		if method, ok := obj.(*types.Func); !ok || !f.serverMethod(method) || f.dest[owner] == "core" {
			f.edit(sel.X.End(), sel.X.End(), ".Server")
		}
	}
	if owner == nil {
		if name := f.renamed(obj); name != sel.Sel.Name {
			f.edit(sel.Sel.Pos(), sel.Sel.End(), name)
		}
		return true
	}
	if f.upper != nil && obj == f.upper.object {
		return true
	}
	if f.wrapper && owner == f.server && isField(obj) && obj.Name() == "Server" && f.pkg != "api" && !f.hasWrapper(sel.X, f.pkg) {
		// Outside api, a value of the api server type is the core.Server that it wrapped.
		f.edit(sel.X.End(), sel.End(), "")
		return true
	}
	name := f.renamed(obj)
	// A field of a struct type that a server method declares inside its body has that method as
	// its owner too: only a method of the server is called through a server.
	if method, ok := obj.(*types.Func); ok && f.serverMethod(method) && f.serverMethods() && owner.recv == f.p.serverName() {
		dest := f.dest[owner]
		if selection.Kind() == types.MethodExpr {
			if f.p.sourceLabel() == "core" {
				if dest == "core" {
					if name != sel.Sel.Name {
						f.edit(sel.Sel.Pos(), sel.Sel.End(), name)
					}
					return true
				}
				if len(selection.Index()) != 1 {
					f.err = fmt.Errorf("%s: cannot preserve the receiver of promoted method expression %s", f.fset.Position(sel.Pos()), sel.Sel.Name)
					return false
				}
			}
			if f.retainingMethodIdentity() || dest == "core" {
				receiver := f.p.serverName()
				if dest != "core" || f.pkg != "api" || !isTestBridge(f.d) {
					receiver = f.wrapperType(dest)
				}
				f.edit(sel.X.Pos(), sel.X.End(), "(*"+receiver+")")
				if name != sel.Sel.Name {
					f.edit(sel.Sel.Pos(), sel.Sel.End(), name)
				}
				return false
			}
			if dest != f.pkg || f.pkg != "api" || f.coreExpressions[sel] {
				return f.methodExpression(sel, obj.(*types.Func), dest, name)
			}
		} else if dest != "core" && !f.hasWrapper(sel.X, dest) {
			if dest == "api" && f.pkg != "api" {
				f.err = fmt.Errorf("%s would import api to call %s", f.pkg, obj.Name())
				return false
			}
			if f.refuseUpperStateAdapter(owner) {
				return false
			}
			f.edit(sel.X.Pos(), sel.X.Pos(), "(&"+f.wrapperType(dest)+"{Server: ")
			end := "})"
			if f.hasWrapper(sel.X, f.pkg) {
				end = ".Server" + end
			}
			f.edit(sel.X.End(), sel.X.End(), end)
		}
	}
	if name != sel.Sel.Name {
		f.edit(sel.Sel.Pos(), sel.Sel.End(), name)
	}
	return true
}

func (f *fragmentRewrite) hasWrapper(expr ast.Expr, pkg string) bool {
	if pkg != f.pkg || pkg == "core" {
		return false
	}
	if pkg == "api" && f.p.sourceLabel() == "api" {
		id, ok := ast.Unparen(expr).(*ast.Ident)
		return !ok || !f.coreValues[f.p.info.Uses[id]]
	}
	if f.wrapperLiteralExpr(expr) {
		return true
	}
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok && f.wrapperLocal(f.p.info.Uses[id]) {
		return true
	}
	method, ok := f.d.node.(*ast.FuncDecl)
	if !ok || method.Recv == nil || f.d.recv != f.p.serverName() {
		return false
	}
	expr = ast.Unparen(expr)
	id, ok := expr.(*ast.Ident)
	if !ok || len(method.Recv.List[0].Names) != 1 {
		return false
	}
	return f.p.info.Uses[id] == f.p.info.Defs[method.Recv.List[0].Names[0]]
}

// serverMethod says whether fn is a method of the api server, not of a type that a server method
// declares inside its body.
func (rw *rewriter) serverMethod(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && rw.p.declOf(named.Obj()) == rw.server
}

// wrapperLocal says whether obj is a variable of the declaration that only a literal of the api
// server sets: outside api it holds the destination's own Server.
func (f *fragmentRewrite) wrapperLocal(obj types.Object) bool {
	if !f.wrapper || obj == nil {
		return false
	}
	if f.wrapperLocals == nil {
		f.wrapperLocals = map[types.Object]bool{}
		set := map[types.Object]int{}
		literal := map[types.Object]int{}
		record := func(lhs []ast.Expr, rhs []ast.Expr) {
			for i, x := range lhs {
				id, ok := x.(*ast.Ident)
				if !ok {
					continue
				}
				v := f.p.info.Defs[id]
				if v == nil {
					v = f.p.info.Uses[id]
				}
				if v == nil {
					continue
				}
				set[v]++
				if len(rhs) == len(lhs) && f.wrapperLiteralExpr(rhs[i]) {
					literal[v]++
				}
			}
		}
		ast.Inspect(f.d.node, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				record(n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				lhs := make([]ast.Expr, len(n.Names))
				for i, name := range n.Names {
					lhs[i] = name
				}
				if n.Type != nil {
					// A written type keeps the variable an api server, whatever it holds.
					record(lhs, nil)
				} else {
					record(lhs, n.Values)
				}
			case *ast.UnaryExpr:
				// A variable whose address is taken can be set through that address.
				if id, ok := n.X.(*ast.Ident); ok && n.Op == token.AND {
					record([]ast.Expr{id}, nil)
				}
			}
			return true
		})
		for v, n := range set {
			if literal[v] == n {
				f.wrapperLocals[v] = true
			}
		}
	}
	return f.wrapperLocals[obj]
}

// wrapperLiteralExpr says whether expr is a literal of the api server, or its address, that this
// move renames to the destination's own Server.
func (f *fragmentRewrite) wrapperLiteralExpr(expr ast.Expr) bool {
	if !f.wrapper {
		return false
	}
	expr = ast.Unparen(expr)
	if unary, ok := expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		expr = ast.Unparen(unary.X)
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return false
	}
	id, ok := lit.Type.(*ast.Ident)
	return ok && f.p.declOf(f.p.info.Uses[id]) == f.server
}

func (f *fragmentRewrite) wrapperType(pkg string) string {
	if pkg == "api" {
		return "server"
	}
	return qualified(f.qualify(pkg), "Server")
}

func (f *fragmentRewrite) methodExpression(expr *ast.SelectorExpr, method *types.Func, pkg, name string) bool {
	if pkg == "api" && f.pkg != "api" {
		f.err = fmt.Errorf("%s would import api to bind %s", f.pkg, method.Name())
		return false
	}
	if f.refuseUpperStateAdapter(f.p.declOf(method)) {
		return false
	}
	typeName := "server"
	wrapped := f.p.sourceLabel() == "api" && f.pkg == "api" && !f.coreExpressions[expr] && !f.routeFile()
	if !wrapped {
		typeName = qualified(f.qualify("core"), "Server")
	}
	text := f.forwardingClosure(method.Signature(), 0, typeName, func(recv string, args []string) string {
		if wrapped {
			recv += ".Server"
		}
		return "(&" + f.wrapperType(pkg) + "{Server: " + recv + "})." + name + "(" + strings.Join(args, ", ") + ")"
	})
	f.edit(expr.Pos(), expr.End(), text)
	return false
}

func (f *fragmentRewrite) typeName(t types.Type) string {
	return renderTypeName(t, func(obj *types.TypeName) string {
		if d := f.p.declOf(obj); d != nil {
			return qualified(f.qualify(f.dest[d]), f.renamed(obj))
		}
		return ""
	}, f.qualifier)
}

func renderTypeName(t types.Type, named func(*types.TypeName) string, qualifier types.Qualifier) string {
	switch t := t.(type) {
	case *types.Pointer:
		return "*" + renderTypeName(t.Elem(), named, qualifier)
	case *types.Slice:
		return "[]" + renderTypeName(t.Elem(), named, qualifier)
	case *types.Map:
		return "map[" + renderTypeName(t.Key(), named, qualifier) + "]" + renderTypeName(t.Elem(), named, qualifier)
	case *types.Named:
		if name := named(t.Obj()); name != "" {
			return name
		}
	}
	return types.TypeString(t, qualifier)
}

func (rw *rewriter) addServers(root string, out fileChanges) error {
	if !rw.serverMethods() {
		return nil
	}
	need := map[string]bool{}
	for _, d := range rw.p.decls {
		if d.recv == rw.p.serverName() && rw.dest[d] != "core" && !(rw.wrapper && rw.dest[d] == "api") {
			need[rw.dest[d]] = true
		}
	}
	if rw.wrapper {
		// A literal of the api server becomes a literal of its destination's Server.
		for _, d := range rw.p.decls {
			if dest := rw.dest[d]; dest != "api" && dest != "core" && !need[dest] && rw.hasServerLiteral(d) {
				need[dest] = true
			}
		}
	}
	for _, d := range rw.p.decls {
		// The api server that wraps core.Server is already declared in api.
		if _, fn := rw.coreTestAlias(d); fn != nil && !rw.wrapper {
			need["api"] = true
			break
		}
	}
	for _, pkg := range sorted(need) {
		name := "Server"
		fields := "*core.Server"
		if pkg == "api" {
			name = "server"
			if rw.upper != nil && rw.dest[rw.upper.declaration] != "api" {
				fields += "\n\topenAPI " + rw.renamed(rw.p.types.Scope().Lookup("servedOpenAPI"))
			}
		}
		content := fmt.Sprintf("package %s\n\nimport %q\n\ntype %s struct {\n\t%s\n}\n", filepath.Base(pkg), rw.packagePath("core"), name, fields)
		if err := out.create(filepath.Join(rw.packageDir(root, pkg), "server_embedding.go"), []byte(content)); err != nil {
			return err
		}
	}
	return nil
}

func (rw *rewriter) hasServerLiteral(d *decl) bool {
	found := false
	ast.Inspect(d.node, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if id, ok := lit.Type.(*ast.Ident); ok && rw.p.declOf(rw.p.info.Uses[id]) == rw.server {
				found = true
			}
		}
		return !found
	})
	return found
}
