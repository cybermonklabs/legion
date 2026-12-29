package main

import (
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
}

func newRewrite(p *pkg, fset *token.FileSet, placements map[*decl]string) (*rewriter, error) {
	rw := &rewriter{
		p: p, fset: fset, ctx: build.Default, dest: placements,
		names: map[types.Object]string{},
	}
	for _, d := range p.decls {
		if !token.IsIdentifier(placements[d]) || placements[d] == "_" {
			return nil, fmt.Errorf("no valid destination for %s:%s", d.file.name, d.name())
		}
		if spec := typeSpec(d.node); spec != nil && spec.Name.Name == "server" {
			rw.server = d
		}
	}
	if rw.server != nil && rw.dest[rw.server] != "core" && rw.dest[rw.server] != "api" {
		return nil, fmt.Errorf("server belongs in api/core, got %s", rw.dest[rw.server])
	}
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
	export := map[types.Object]bool{}
	for _, d := range p.decls {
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
			if d == rw.server && rw.dest[d] == "core" && obj.Name() == "server" {
				if used["core"]["Server"] {
					return nil, fmt.Errorf("core already declares Server")
				}
				rw.names[obj] = "Server"
				used["core"]["Server"] = true
				continue
			}
			if rw.names[obj] != "" || obj.Exported() || obj.Name() == "_" || obj.Name() == "init" {
				continue
			}
			if embedded[obj] != nil || !export[obj] && !(isField(obj) && rw.sharedServerFields(d)) {
				continue
			}
			scope := used[rw.namespace(d, obj)]
			name := exported(obj.Name())
			for scope[name] || forcedSpellings[name] || rw.memberNameExists(d, obj, name) {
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
	return rw, nil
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
	return d != nil && rw.dest[d] == "core" &&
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
	if d.recv == "server" {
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
	return rw.server != nil && rw.dest[rw.server] == "core"
}

func (rw *rewriter) fragment(d *decl) (renderedDecl, error) {
	result := renderedDecl{source: d, imports: map[string]string{}}
	piece := &fragmentRewrite{
		rewriter: rw, d: d, result: &result, pkg: rw.dest[d],
		reserved: make(map[string]bool), omitted: make(map[*ast.Ident]bool),
		coreTypes: make(map[*ast.Ident]bool), coreValues: make(map[types.Object]bool),
		coreExpressions: make(map[*ast.SelectorExpr]bool),
		coreCallees:     make(map[types.Object]bool), coreFunctions: make(map[*ast.Ident]bool),
	}
	ast.Inspect(d.file.ast, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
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
		if name, ok := obj.(*types.PkgName); ok && (d.imports[name.Name()] || name.Name() == ".") {
			result.imports[name.Name()] = name.Imported().Path()
		}
	}
	piece.readCallbacks()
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
	reserved        map[string]bool
	omitted         map[*ast.Ident]bool
	coreTypes       map[*ast.Ident]bool
	coreValues      map[types.Object]bool
	coreExpressions map[*ast.SelectorExpr]bool
	coreCallees     map[types.Object]bool
	coreFunctions   map[*ast.Ident]bool
	err             error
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
		return f.qualify("api")
	}
	return f.importName(pkg.Name(), pkg.Path())
}

func (f *fragmentRewrite) qualify(pkg string) string {
	if pkg == f.pkg {
		return ""
	}
	return f.importName(pkg, f.packagePath(pkg))
}

func (f *fragmentRewrite) importName(hint, path string) string {
	for _, alias := range sorted(f.result.imports) {
		if alias != "." && alias != "_" && f.result.imports[alias] == path {
			return alias
		}
	}
	base := "apiMove" + exported(hint)
	alias := hint
	if f.reserved[alias] || f.result.imports[alias] != "" {
		alias = base
	}
	for i := 2; f.reserved[alias] || f.result.imports[alias] != ""; i++ {
		alias = base + strconv.Itoa(i)
	}
	f.result.imports[alias] = path
	return alias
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
	case d == f.server && obj.Name() == "server" && f.movingServer():
		if f.pkg == "api" && !f.coreTypes[id] {
			return
		}
		if f.inMethodReceiver(id) {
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

func (f *fragmentRewrite) selection(sel *ast.SelectorExpr) bool {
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
	name := f.renamed(obj)
	if f.movingServer() && owner.recv == "server" {
		dest := f.dest[owner]
		if selection.Kind() == types.MethodExpr {
			if f.retainingMethodIdentity() || dest == "core" {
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
	if pkg == "api" {
		id, ok := ast.Unparen(expr).(*ast.Ident)
		return !ok || !f.coreValues[f.p.info.Uses[id]]
	}
	method, ok := f.d.node.(*ast.FuncDecl)
	if !ok || method.Recv == nil || f.d.recv != "server" {
		return false
	}
	expr = ast.Unparen(expr)
	id, ok := expr.(*ast.Ident)
	if !ok || len(method.Recv.List[0].Names) != 1 {
		return false
	}
	return f.p.info.Uses[id] == f.p.info.Defs[method.Recv.List[0].Names[0]]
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
	wrapped := f.pkg == "api" && !f.coreExpressions[expr] && !f.routeFile()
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
	if !rw.movingServer() {
		return nil
	}
	need := map[string]bool{}
	for _, d := range rw.p.decls {
		if d.recv == "server" && rw.dest[d] != "core" {
			need[rw.dest[d]] = true
		}
	}
	for _, d := range rw.p.decls {
		if _, fn := rw.coreTestAlias(d); fn != nil {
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
		content := fmt.Sprintf("package %s\n\nimport %q\n\ntype %s struct {\n\t%s\n}\n", pkg, rw.packagePath("core"), name, fields)
		if err := out.create(filepath.Join(packageDir(root, pkg), "server_embedding.go"), []byte(content)); err != nil {
			return err
		}
	}
	return nil
}
