package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"go/types"
	"os"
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
	// packageNames holds, by name, the paths of the packages that the source package imports.
	packageNames map[string]map[string]bool
	// callers holds the files of other packages with the names and calls that the move changes.
	callers fileChanges
	// wrapped holds the packages whose Of function the moved code or a caller uses.
	wrapped map[string]bool
	// used holds the names that each package, and each type of it, declares after the move.
	used map[string]map[string]bool
	// forced holds the names that an interface gives to methods.
	forced map[string]bool
	// embedded gives the type of each embedded field, whose name the field takes.
	embedded map[types.Object]types.Object
}

func newRewrite(p *pkg, fset *token.FileSet, placements map[*decl]string) (*rewriter, error) {
	rw := &rewriter{
		p: p, fset: fset, ctx: build.Default, dest: placements,
		names: map[types.Object]string{}, wrapped: map[string]bool{},
	}
	for _, d := range p.decls {
		if !token.IsIdentifier(packageName(placements[d])) || packageName(placements[d]) == "_" {
			return nil, fmt.Errorf("no valid destination for %s:%s", d.file.name, d.name())
		}
		if spec := typeSpec(d.node); spec != nil && spec.Name.Name == p.serverName() {
			rw.server = d
		}
	}
	if rw.server != nil && rw.dest[rw.server] != "core" && rw.dest[rw.server] != p.home() {
		return nil, fmt.Errorf("server belongs in api/core, got %s", rw.dest[rw.server])
	}
	rw.wrapper = rw.server != nil && rw.dest[rw.server] == "api" && p.serverWrapper(rw.server) != nil
	forced, err := rw.structuralMethodNames()
	if err != nil {
		return nil, err
	}
	rw.forced = make(map[string]bool)
	for obj, name := range forced {
		rw.names[obj] = name
		rw.forced[name] = true
	}

	used := map[string]map[string]bool{}
	rw.used = used
	for _, d := range p.decls {
		for _, obj := range rw.declaredObjects(d) {
			scope := rw.namespace(d, obj)
			if used[scope] == nil {
				used[scope] = map[string]bool{}
			}
			used[scope][obj.Name()] = true
		}
	}
	existing, err := existingNames(p, placements)
	if err != nil {
		return nil, err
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
		ast.Inspect(d.node, func(node ast.Node) bool {
			if p.forwardsList(d) != nil {
				return false // each package keeps the arguments that it declares
			}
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
	rw.embedded = embedded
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
			collides := embedded[obj] == nil && rw.dest[d] != p.home() && rw.joinsNames(d, obj) && existing[rw.namespace(d, obj)][obj.Name()]
			exports := !obj.Exported() && embedded[obj] == nil &&
				(export[obj] || isField(obj) && rw.sharedServerFields(d))
			if !collides && !exports {
				continue
			}
			name := obj.Name()
			if exports {
				name = exported(name)
			}
			rw.take(d, obj, name)
		}
	}
	rw.nameEmbeddedFields()
	if shadows := rw.embeddedShadows(existing); len(shadows) != 0 {
		return nil, errors.New(strings.Join(shadows, "\n"))
	}
	return rw, nil
}

// take gives obj the name, or the name with a suffix where another holds it.
func (rw *rewriter) take(d *decl, obj types.Object, name string) {
	scope := rw.used[rw.namespace(d, obj)]
	for scope[name] || rw.forced[name] || rw.memberNameExists(d, obj, name) || rw.shadowsEmbedded(rw.used, d, name) {
		name += "ForAPI"
	}
	scope[name] = true
	rw.names[obj] = name
}

func (rw *rewriter) nameEmbeddedFields() {
	for field, typ := range rw.embedded {
		if name := rw.renamed(typ); name != field.Name() {
			rw.names[field] = name
		}
	}
}

// exportType gives the type a name that other packages can use. A caller needs it where it bound a
// method, and must now write the function's parameters and results.
func (rw *rewriter) exportType(d *decl, obj *types.TypeName) {
	if !token.IsExported(rw.renamed(obj)) {
		rw.take(d, obj, exported(obj.Name()))
		rw.nameEmbeddedFields()
	}
}

// embeds says whether this move leaves a core.Server that the Servers of the destinations embed, with
// methods of its own.
func (rw *rewriter) embeds() bool {
	return rw.wrapper || rw.p.home() == "core"
}

// shadowsEmbedded says whether the name name for the server method d would put one name on
// core.Server and on a Server that embeds it, where a call meant for the one finds the other.
func (rw *rewriter) shadowsEmbedded(used map[string]map[string]bool, d *decl, name string) bool {
	if !rw.embeds() || d.recv != rw.p.serverName() {
		return false
	}
	if rw.dest[d] != "core" {
		return used["core."+rw.p.serverName()][name]
	}
	for scope, names := range used {
		if dest, recv, ok := strings.Cut(scope, "."); ok && recv == rw.p.serverName() && dest != "core" && names[name] {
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
	if !rw.embeds() {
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
		if dest, recv, ok := strings.Cut(scope, "."); ok && recv == rw.p.serverName() {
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
					add(rw.dest[d], obj.Name(), d)
				}
			}
			continue
		}
		fn, ok := d.node.(*ast.FuncDecl)
		if !ok || d.recv != rw.p.serverName() {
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
	return d != nil && rw.p.home() == "api" && rw.dest[d] == "core" &&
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

// joinsNames says whether obj stands among names that its destination declares already. The members of
// a type do so for the server alone: another type that moves beside one of its name takes a suffix,
// so its members are its own.
func (rw *rewriter) joinsNames(d *decl, obj types.Object) bool {
	return d.recv == rw.p.serverName() || d.recv == "" && !isField(obj)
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

// movingServer says whether this move takes the api server to core.
func (rw *rewriter) movingServer() bool {
	return rw.server != nil && rw.p.home() == "api" && rw.dest[rw.server] == "core"
}

// serverMethods says whether methods of the server move as methods of each destination's Server:
// when this move takes the server to core, or when an earlier move already did.
func (rw *rewriter) serverMethods() bool {
	return rw.movingServer() || rw.embeds()
}

// fragment rewrites the part of d that goes to the package pkg, which is all of it for every
// declaration but a list of forwards.
func (rw *rewriter) fragment(d *decl, pkg string) (renderedDecl, error) {
	result := renderedDecl{source: d, imports: map[string]string{}}
	piece := &fragmentRewrite{
		rewriter: rw, d: d, result: &result, pkg: pkg, elsewhere: map[ast.Expr]bool{},
		reserved: make(map[string]bool), omitted: make(map[*ast.Ident]bool),
		coreTypes: make(map[*ast.Ident]bool), coreValues: make(map[types.Object]bool),
		coreExpressions: make(map[*ast.SelectorExpr]bool),
		coreCallees:     make(map[types.Object]bool), coreFunctions: make(map[*ast.Ident]bool),
		wrapperLiterals: make(map[*ast.Ident]bool), operands: make(map[*ast.Ident]bool),
		wrapperReturns: make(map[*ast.ReturnStmt]*types.Signature),
	}
	ast.Inspect(d.file.ast, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id != d.file.ast.Name {
			piece.reserved[id.Name] = true
		}
		return true
	})
	for _, spec := range d.file.ast.Imports {
		var obj types.Object
		if spec.Name != nil {
			obj = rw.p.info.Defs[spec.Name]
		} else {
			obj = rw.p.info.Implicits[spec]
		}
		if name, ok := obj.(*types.PkgName); ok && (d.imports[name.Name()] || name.Name() == ".") &&
			name.Imported().Path() != rw.packagePath(pkg) {
			result.imports[name.Name()] = name.Imported().Path()
		}
	}
	piece.divideForwards()
	piece.readCallbacks()
	piece.readWrapperReturns()
	var literals []*ast.CompositeLit
	ast.Inspect(d.node, func(node ast.Node) bool {
		if expr, ok := node.(ast.Expr); piece.err != nil || ok && piece.elsewhere[expr] {
			return false
		}
		switch node := node.(type) {
		case *ast.Field:
			if rw.upper != nil && rw.upper.field == node && pkg != "api" {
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
		case *ast.AssignStmt:
			for _, target := range node.Lhs {
				piece.keepReceiver(target)
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				piece.keepReceiver(node.X)
			}
		case *ast.ReturnStmt:
			piece.wrapCoreTestServerReturn(node)
			piece.unwrapReturnedServer(node)
		case *ast.SelectorExpr:
			if id, ok := ast.Unparen(node.X).(*ast.Ident); ok {
				piece.operands[id] = true
			}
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
	reserved        map[string]bool
	omitted         map[*ast.Ident]bool
	coreTypes       map[*ast.Ident]bool
	coreValues      map[types.Object]bool
	coreExpressions map[*ast.SelectorExpr]bool
	coreCallees     map[types.Object]bool
	coreFunctions   map[*ast.Ident]bool
	// operands are the names that a selector selects from, such as the s of s.Load.
	operands map[*ast.Ident]bool
	// wrapperLiterals are the type names of api server literals that become the destination
	// package's own Server; wrapperReturns are the results to unwrap where a moved function
	// returns the api server, which becomes *core.Server outside api.
	wrapperLiterals map[*ast.Ident]bool
	wrapperReturns  map[*ast.ReturnStmt]*types.Signature
	err             error
	// elsewhere are the arguments of a list of forwards that go to another package.
	elsewhere map[ast.Expr]bool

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
		return f.qualify(f.p.home())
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
	return f.importName(packageName(pkg), f.packagePath(pkg))
}

func (f *fragmentRewrite) importName(hint, path string) string {
	for _, alias := range sorted(f.result.imports) {
		if alias != "." && alias != "_" && f.result.imports[alias] == path {
			return alias
		}
	}
	// A package under api that shares its name with another package takes the second name in every
	// file, so that two declarations of one file cannot give the one name to both.
	second := "api" + hint
	alias := hint
	if strings.HasPrefix(path, f.p.apiPath()+"/") && f.takenPackageName(hint, path) || f.reserved[alias] || f.result.imports[alias] != "" {
		alias = second
	}
	for i := 2; f.reserved[alias] || f.result.imports[alias] != ""; i++ {
		alias = second + strconv.Itoa(i)
	}
	f.result.imports[alias] = path
	return alias
}

// takenPackageName says whether a package other than path that the source package, or a package of
// the api directory that it imports, imports is called name.
func (rw *rewriter) takenPackageName(name, path string) bool {
	if rw.packageNames == nil {
		rw.packageNames = map[string]map[string]bool{}
		var add func(pkg *types.Package, depth int)
		add = func(pkg *types.Package, depth int) {
			for _, imported := range pkg.Imports() {
				if rw.packageNames[imported.Name()] == nil {
					rw.packageNames[imported.Name()] = map[string]bool{}
				}
				rw.packageNames[imported.Name()][imported.Path()] = true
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
	if f.p.home() == "core" && !f.operands[id] && f.hasWrapper(id, f.pkg) {
		// The receiver of a method that leaves core is its destination's Server. As a value it stands
		// where the code wants the core.Server that it embeds.
		f.edit(id.End(), id.End(), ".Server")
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
		if f.pkg == "api" && !f.coreTypes[id] {
			return
		}
		if f.inMethodReceiver(id) || f.wrapperLiterals[id] {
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

// keepReceiver refuses an assignment to the receiver of a method that leaves core, and its address: in
// the new package both would reach the core.Server that the caller's Server embeds.
func (f *fragmentRewrite) keepReceiver(expr ast.Expr) {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if ok && f.p.home() == "core" && f.p.info.Uses[id] != nil && f.hasWrapper(id, f.pkg) {
		f.err = fmt.Errorf("%s: the method moves to %s, and it assigns its receiver %s or takes its address", moveLocation(f.d), f.pkg, id.Name)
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
			if dest == f.pkg && dest == f.p.home() && f.p.home() == "core" {
				if name != sel.Sel.Name {
					f.edit(sel.Sel.Pos(), sel.Sel.End(), name)
				}
				return false
			}
			// apirefusal finds a listed method by its own entry point, which a function around it hides.
			if f.p.forwardsList(f.d) != nil || dest == "core" {
				receiver := "server"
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
			value := ""
			switch {
			case f.hasWrapper(sel.X, f.pkg):
				value = ".Server"
			case f.p.home() == "core":
				value, _ = embeddedPath(selection)
			}
			before, after := f.serverOf(dest)
			f.insertLiteralText(sel.X.Pos(), before, false)
			f.edit(sel.X.End(), sel.X.End(), value+after)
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
	if pkg == "api" {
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

// serverOf is the text to write before and after a core.Server for the Server of pkg around it.
func (f *fragmentRewrite) serverOf(pkg string) (before, after string) {
	if pkg == "api" {
		return "(&server{Server: ", "})"
	}
	f.wrapped[pkg] = true
	return serverOf(f.qualify(pkg))
}

// serverOf is the text to write before and after a core.Server for the Server around it of the
// package that alias names, "" for the package that the text stands in.
func serverOf(alias string) (before, after string) {
	return qualified(alias, "Of") + "(", ")"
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
	wrapped := f.pkg == "api" && !f.coreExpressions[expr] && !f.routeFile()
	if !wrapped {
		typeName = qualified(f.qualify("core"), "Server")
	}
	text := f.forwardingClosure(method.Signature(), 0, typeName, func(recv string, args []string) string {
		if wrapped {
			recv += ".Server"
		}
		before, after := f.serverOf(pkg)
		return before + recv + after + "." + name + "(" + strings.Join(args, ", ") + ")"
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

// renderTypeName writes a type with the name that named gives each declared type in it, however deep,
// since a name can change and types.TypeString knows only the package's alias.
func renderTypeName(t types.Type, named func(*types.TypeName) string, qualifier types.Qualifier) string {
	render := func(t types.Type) string { return renderTypeName(t, named, qualifier) }
	declared := func(obj *types.TypeName, args *types.TypeList) string {
		name := named(obj)
		if name == "" {
			name = obj.Name()
			if obj.Pkg() != nil && qualifier != nil {
				name = qualified(qualifier(obj.Pkg()), name)
			}
		}
		if args.Len() == 0 {
			return name
		}
		var texts []string
		for arg := range args.Types() {
			texts = append(texts, render(arg))
		}
		return name + "[" + strings.Join(texts, ", ") + "]"
	}
	switch t := t.(type) {
	case *types.Pointer:
		return "*" + render(t.Elem())
	case *types.Slice:
		return "[]" + render(t.Elem())
	case *types.Array:
		return "[" + strconv.FormatInt(t.Len(), 10) + "]" + render(t.Elem())
	case *types.Map:
		return "map[" + render(t.Key()) + "]" + render(t.Elem())
	case *types.Chan:
		switch t.Dir() {
		case types.SendOnly:
			return "chan<- " + render(t.Elem())
		case types.RecvOnly:
			return "<-chan " + render(t.Elem())
		default:
			return "chan (" + render(t.Elem()) + ")"
		}
	case *types.Signature:
		var args, results []string
		for i := range t.Params().Len() {
			text := render(t.Params().At(i).Type())
			if t.Variadic() && i == t.Params().Len()-1 {
				text = "..." + strings.TrimPrefix(text, "[]")
			}
			args = append(args, text)
		}
		for result := range t.Results().Variables() {
			results = append(results, render(result.Type()))
		}
		text := "func(" + strings.Join(args, ", ") + ")"
		if len(results) != 0 {
			text += " (" + strings.Join(results, ", ") + ")"
		}
		return text
	case *types.Named:
		return declared(t.Obj(), t.TypeArgs())
	case *types.Alias:
		return declared(t.Obj(), t.TypeArgs())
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
	for pkg := range rw.wrapped {
		need[pkg] = true
	}
	for _, pkg := range sorted(need) {
		filename := filepath.Join(packageDir(root, pkg), "server_embedding.go")
		if pkg == "api" {
			fields := "*core.Server"
			if rw.upper != nil && rw.dest[rw.upper.declaration] != "api" {
				fields += "\n\topenAPI " + rw.renamed(rw.p.types.Scope().Lookup("servedOpenAPI"))
			}
			content := fmt.Sprintf("package api\n\nimport %q\n\ntype server struct {\n\t%s\n}\n", rw.packagePath("core"), fields)
			if err := out.create(filename, []byte(content)); err != nil {
				return err
			}
			continue
		}
		content := fmt.Appendf(nil, serverFile, packageName(pkg), rw.packagePath("core"))
		// Another run of the mover may have left calls of Of behind.
		before, err := externalSource(filename, out)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if rw.wrapped[pkg] || bytes.Contains(before, []byte("\nfunc Of(")) {
			content = append(content, serverOfFunction...)
		}
		out[filename] = content
	}
	return nil
}

// serverFile declares the Server of a package under api. The mover writes it whole, so a package's
// own methods stand in other files.
const serverFile = `package %s

import %q

// Server is the core server with the methods of this package.
type Server struct {
	*core.Server
}
`

// serverOfFunction is written where a call uses it, so that no package holds a dead function.
const serverOfFunction = `
// Of is for a caller that holds only the server of core. A Server keeps nothing of its own, so each
// call may make one.
func Of(s *core.Server) *Server { return &Server{Server: s} }
`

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
