package instrument

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/types/typeutil"
)

type promotionMethod struct {
	name string
	path []int
}

type promotionEdge struct {
	target *promotionNode
	access string
}

type promotionNode struct {
	typeOf   types.Type
	methods  []promotionMethod
	edges    []promotionEdge
	parents  []*promotionNode
	relevant bool
}

type promotionIndex struct {
	census *census
	byType typeutil.Map
	all    []*promotionNode
}

func (p *promotionIndex) add(t types.Type) *promotionNode {
	if t == nil {
		return nil
	}
	if tuple, ok := t.(*types.Tuple); ok {
		for value := range tuple.Variables() {
			p.add(value.Type())
		}
		return nil
	}
	t = types.Unalias(t)
	if node, _ := p.byType.At(t).(*promotionNode); node != nil {
		return node
	}
	if _, ok := t.(*types.TypeParam); ok {
		return nil
	}
	if named, ok := t.(*types.Named); ok && named.TypeParams().Len() > 0 && named.TypeArgs().Len() == 0 {
		return nil
	}
	if iface, ok := t.Underlying().(*types.Interface); ok && !iface.IsMethodSet() {
		return nil
	}
	node := &promotionNode{typeOf: t}
	p.byType.Set(t, node)
	p.all = append(p.all, node)
	for _, method := range slices.Sorted(maps.Keys(publications)) {
		object, index, _ := types.LookupFieldOrMethod(t, false, nil, method)
		fn, ok := object.(*types.Func)
		if !ok || len(index) < 2 || !p.census.publishes(fn) {
			continue
		}
		node.methods = append(node.methods, promotionMethod{name: method, path: slices.Clone(index[:len(index)-1])})
	}
	if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == natsGo && named.Obj().Name() == "Conn" {
		return node
	}
	edge := func(child types.Type, access string) {
		target := p.add(child)
		if target == nil {
			return
		}
		node.edges = append(node.edges, promotionEdge{target: target, access: access})
		target.parents = append(target.parents, node)
	}
	switch under := t.Underlying().(type) {
	case *types.Struct:
		edge(types.NewPointer(t), imported.support("PointerTo")+"(%s)")
		for i, field := range slices.Collect(under.Fields()) {
			edge(field.Type(), fmt.Sprintf("%%s.Field(%d).Type", i))
		}
	case *types.Pointer:
		edge(under.Elem(), "%s.Elem()")
	case *types.Array:
		edge(under.Elem(), "%s.Elem()")
	case *types.Slice:
		edge(under.Elem(), "%s.Elem()")
	case *types.Chan:
		edge(under.Elem(), "%s.Elem()")
	case *types.Map:
		edge(under.Key(), "%s.Key()")
		edge(under.Elem(), "%s.Elem()")
	case *types.Signature:
		for i, parameter := range slices.Collect(under.Params().Variables()) {
			edge(parameter.Type(), fmt.Sprintf("%%s.In(%d)", i))
		}
		for i, result := range slices.Collect(under.Results().Variables()) {
			edge(result.Type(), fmt.Sprintf("%%s.Out(%d)", i))
		}
	}
	return node
}

func (p *promotionIndex) mark() {
	var queue []*promotionNode
	for _, node := range p.all {
		if len(node.methods) > 0 || node.relevant {
			node.relevant = true
			queue = append(queue, node)
		}
	}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		for _, parent := range node.parents {
			if !parent.relevant {
				parent.relevant = true
				queue = append(queue, parent)
			}
		}
	}
}

func (p *promotionIndex) hasUnemitted(t types.Type, emitted *typeutil.Map) bool {
	node, _ := p.byType.At(types.Unalias(t)).(*promotionNode)
	if node == nil || !node.relevant {
		return false
	}
	seen := map[*promotionNode]bool{}
	var visit func(*promotionNode) bool
	visit = func(node *promotionNode) bool {
		if !node.relevant || seen[node] {
			return false
		}
		if emitted != nil && emitted.At(node.typeOf) != nil {
			return false
		}
		seen[node] = true
		if len(node.methods) > 0 {
			return true
		}
		for _, edge := range node.edges {
			if visit(edge.target) {
				return true
			}
		}
		return false
	}
	return visit(node)
}

func (p *promotionIndex) emit(t types.Type, expression string, emitted *typeutil.Map) string {
	node, _ := p.byType.At(types.Unalias(t)).(*promotionNode)
	if node == nil || !node.relevant {
		return ""
	}
	var out strings.Builder
	seen := map[*promotionNode]bool{}
	var visit func(*promotionNode, string)
	visit = func(node *promotionNode, expression string) {
		if !node.relevant || seen[node] {
			return
		}
		if emitted != nil && emitted.At(node.typeOf) != nil {
			return
		}
		seen[node] = true
		if emitted != nil {
			emitted.Set(node.typeOf, true)
		}
		for _, method := range node.methods {
			var path []string
			for _, field := range method.path {
				path = append(path, fmt.Sprint(field))
			}
			fmt.Fprintf(&out, "%s(%s, %q, %s); ", imported.hook("RegisterNativePromotion"), expression, method.name, imported.fields(strings.Join(path, ", ")))
		}
		for _, edge := range node.edges {
			if edge.target.relevant {
				visit(edge.target, fmt.Sprintf(edge.access, expression))
			}
		}
	}
	visit(node, expression)
	return out.String()
}

type externalRoot struct {
	typeOf types.Type
	build  func(*adapters) string
}

type localRoot struct {
	file   *sourceFile
	typeOf types.Type
	body   *ast.BlockStmt
	after  ast.Node
	name   string
}

const (
	registerPromotions = fresh + "RegisterPromotions"
	witness            = fresh + "Type"
)

func (a *adapters) witness(spelled string) string {
	return fmt.Sprintf("%s := %s([1]*(%s){}[0]); ", witness, a.support("TypeOf"), spelled)
}

func methodExpression(signature *types.Signature) *types.Signature {
	parameters := []*types.Var{types.NewParam(token.NoPos, nil, "", signature.Recv().Type())}
	for parameter := range signature.Params().Variables() {
		parameters = append(parameters, parameter)
	}
	return types.NewSignatureType(nil, nil, nil, types.NewTuple(parameters...), signature.Results(), signature.Variadic())
}

func (g *generator) promotions() {
	index := &promotionIndex{census: g.census}
	for _, pkg := range g.census.program.packages {
		if pkg.path == g.census.recorder() {
			continue
		}
		g.promotionPackage(pkg, index)
	}
}

func (g *generator) promotionPackage(pkg *sourcePackage, index *promotionIndex) {
	direct := map[*types.Package]bool{pkg.types: true}
	for _, imported := range pkg.types.Imports() {
		direct[imported] = true
	}
	var pkgRoots []types.Type
	var externalRoots []externalRoot
	var localRoots []localRoot
	seenPkg := typeutil.Map{}
	addPkgRoot := func(t types.Type) {
		if t == nil {
			return
		}
		if tuple, ok := t.(*types.Tuple); ok {
			for value := range tuple.Variables() {
				if value.Type() != nil {
					index.add(value.Type())
					if seenPkg.At(value.Type()) == nil {
						seenPkg.Set(value.Type(), true)
						pkgRoots = append(pkgRoots, value.Type())
					}
				}
			}
			return
		}
		index.add(t)
		if seenPkg.At(t) == nil {
			seenPkg.Set(t, true)
			pkgRoots = append(pkgRoots, t)
		}
	}

	for _, file := range pkg.files {
		var stack []ast.Node
		decls := map[*types.TypeName]*ast.DeclStmt{}
		declBlock := map[*ast.DeclStmt]ast.Node{}
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, node)
			var body *ast.BlockStmt
			for i := len(stack) - 2; i >= 0; i-- {
				switch own := stack[i].(type) {
				case *ast.FuncDecl:
					body = own.Body
				case *ast.FuncLit:
					body = own.Body
				}
				if body != nil {
					break
				}
			}
			switch node := node.(type) {
			case *ast.TypeSpec:
				if name, ok := pkg.info.Defs[node.Name].(*types.TypeName); ok && node.Name.Name != "_" {
					for i := len(stack) - 2; i >= 0; i-- {
						if stmt, ok := stack[i].(*ast.DeclStmt); ok {
							decls[name] = stmt
							if i > 0 {
								declBlock[stmt] = stack[i-1]
							}
							break
						}
					}
					if node.TypeParams == nil {
						if stmt := decls[name]; stmt != nil {
							index.add(name.Type())
							localRoots = append(localRoots, localRoot{file: file, typeOf: name.Type(), body: body, after: stmt, name: node.Name.Name})
						} else {
							addPkgRoot(name.Type())
						}
					}
				}
			case *ast.Ident:
				if inst, ok := pkg.info.Instances[node]; ok {
					addPkgRoot(inst.Type)
					for arg := range inst.TypeArgs.Types() {
						addPkgRoot(arg)
					}
					if fn, ok := pkg.info.Uses[node].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg() != pkg.types && direct[fn.Pkg()] && fn.Exported() {
						sig := fn.Signature()
						if sig.Recv() == nil {
							args := slices.Collect(inst.TypeArgs.Types())
							if !slices.ContainsFunc(args, func(arg types.Type) bool { return !pkgNameable(pkg.types, direct, arg) }) {
								fnPkg, fnName := fn.Pkg(), fn.Name()
								externalRoots = append(externalRoots, externalRoot{
									typeOf: inst.Type,
									build: func(a *adapters) string {
										spelled := make([]string, len(args))
										for i, arg := range args {
											spelled[i] = a.spell(arg)
										}
										return fmt.Sprintf("%s(%s.%s[%s])", a.support("FunctionType"), a.qualify(fnPkg), fnName, strings.Join(spelled, ", "))
									},
								})
							}
						}
					}
					if body != nil {
						if !pkgNameable(pkg.types, direct, inst.Type) {
							if after, ok := localSpellable(pkg.types, direct, decls, declBlock, stack, body, inst.Type); ok {
								localRoots = append(localRoots, localRoot{file: file, typeOf: inst.Type, body: body, after: after})
							}
						}
						for arg := range inst.TypeArgs.Types() {
							if !pkgNameable(pkg.types, direct, arg) {
								if after, ok := localSpellable(pkg.types, direct, decls, declBlock, stack, body, arg); ok {
									localRoots = append(localRoots, localRoot{file: file, typeOf: arg, body: body, after: after})
								}
							}
						}
					}
				}
				if obj := pkg.info.Uses[node]; obj != nil {
					addPkgRoot(obj.Type())
					if obj.Pkg() != nil && obj.Pkg() != pkg.types && direct[obj.Pkg()] && obj.Exported() {
						switch obj := obj.(type) {
						case *types.Func:
							sig := obj.Signature()
							if sig.Recv() == nil && sig.TypeParams().Len() == 0 {
								fnPkg, fnName := obj.Pkg(), obj.Name()
								externalRoots = append(externalRoots, externalRoot{
									typeOf: obj.Type(),
									build: func(a *adapters) string {
										return fmt.Sprintf("%s(%s.%s)", a.support("FunctionType"), a.qualify(fnPkg), fnName)
									},
								})
							}
						case *types.Var:
							if obj.Parent() == obj.Pkg().Scope() {
								varPkg, varName := obj.Pkg(), obj.Name()
								externalRoots = append(externalRoots, externalRoot{
									typeOf: obj.Type(),
									build: func(a *adapters) string {
										return fmt.Sprintf("%s(&%s.%s)", a.support("TypeOf"), a.qualify(varPkg), varName)
									},
								})
							}
						}
					}
				}
			case *ast.SelectorExpr:
				if sel := pkg.info.Selections[node]; sel != nil {
					if fn, ok := sel.Obj().(*types.Func); ok && fn.Exported() && fn.Pkg() != nil && fn.Pkg() != pkg.types {
						sig := fn.Signature()
						if sig.Recv() != nil && sig.TypeParams().Len() == 0 && pkgNameable(pkg.types, direct, sig.Recv().Type()) {
							expressed := methodExpression(sig)
							index.add(expressed)
							recv, fnName := sig.Recv().Type(), fn.Name()
							externalRoots = append(externalRoots, externalRoot{
								typeOf: expressed,
								build: func(a *adapters) string {
									return fmt.Sprintf("%s((%s).%s)", a.support("FunctionType"), a.spell(recv), fnName)
								},
							})
						}
					}
				}
			}
			if expr, ok := node.(ast.Expr); ok {
				if tv, ok := pkg.info.Types[expr]; ok && tv.Type != nil {
					addPkgRoot(tv.Type)
					if body != nil {
						var items []types.Type
						if tuple, ok := tv.Type.(*types.Tuple); ok {
							for value := range tuple.Variables() {
								items = append(items, value.Type())
							}
						} else {
							items = []types.Type{tv.Type}
						}
						for _, item := range items {
							if item == nil || pkgNameable(pkg.types, direct, item) {
								continue
							}
							if named, ok := types.Unalias(item).(*types.Named); ok && decls[named.Obj()] != nil {
								continue
							}
							if after, ok := localSpellable(pkg.types, direct, decls, declBlock, stack, body, item); ok {
								localRoots = append(localRoots, localRoot{file: file, typeOf: item, body: body, after: after})
							}
						}
					}
				}
			}
			return true
		})
	}

	index.mark()
	held := g.adapters[pkg]
	emitted := typeutil.Map{}
	for _, root := range pkgRoots {
		if !pkgNameable(pkg.types, direct, root) || !index.hasUnemitted(root, &emitted) {
			continue
		}
		statements := index.emit(root, witness, &emitted)
		if statements == "" {
			continue
		}
		held.promotions = append(held.promotions, "{ "+held.witness(held.spell(root))+statements+" }")
	}
	for _, root := range externalRoots {
		if !index.hasUnemitted(root.typeOf, &emitted) {
			continue
		}
		statements := index.emit(root.typeOf, witness, &emitted)
		if statements == "" {
			continue
		}
		held.promotions = append(held.promotions, fmt.Sprintf("{ %s := %s; %s }", witness, root.build(held), statements))
	}
	if len(held.promotions) > 0 {
		for _, file := range pkg.files {
			if !fileHasPackageInit(file.syntax) {
				continue
			}
			var lastImport ast.Node
			for _, decl := range file.syntax.Decls {
				if imported, ok := decl.(*ast.GenDecl); ok && imported.Tok == token.IMPORT {
					lastImport = imported
				}
			}
			if lastImport != nil {
				file.after(lastImport, "; var _ = "+registerPromotions+"()")
			} else {
				file.replace(file.syntax.Name.End(), file.syntax.Name.End(), "; var _ = "+registerPromotions+"()")
			}
		}
	}

	seenLocal := map[string]bool{}
	for _, root := range localRoots {
		if !index.hasUnemitted(root.typeOf, nil) {
			continue
		}
		spelled := root.name
		if spelled == "" {
			spelled = spellInFile(pkg.types, root.file, root.typeOf)
		}
		bodyPos := token.NoPos
		if root.body != nil {
			bodyPos = root.body.Pos()
		}
		key := fmt.Sprintf("%s/%d/%d/%s", root.file.path, bodyPos, positionOf(root.after), spelled)
		if seenLocal[key] {
			continue
		}
		seenLocal[key] = true
		statements := index.emit(root.typeOf, witness, nil)
		if statements == "" {
			continue
		}
		text := "{ " + held.witness(spelled) + statements + " }; "
		if root.after != nil {
			root.file.after(root.after, "; "+text)
		} else if root.body != nil {
			root.file.within(root.body, " "+text)
		}
	}
}

func positionOf(node ast.Node) token.Pos {
	if node == nil {
		return token.NoPos
	}
	return node.Pos()
}

func fileHasPackageInit(file *ast.File) bool {
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			if decl.Tok == token.VAR {
				return true
			}
		case *ast.FuncDecl:
			if decl.Recv == nil && decl.Name.Name == "init" {
				return true
			}
		}
	}
	return false
}

func pkgNameable(pkg *types.Package, direct map[*types.Package]bool, t types.Type) bool {
	seen := map[types.Type]bool{}
	var visit func(types.Type) bool
	visit = func(t types.Type) bool {
		if t == nil {
			return false
		}
		if seen[t] {
			return true
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.Basic:
			return t.Info()&types.IsUntyped == 0 && pkg.Scope().Lookup(t.Name()) == nil
		case *types.TypeParam:
			return false
		case *types.Alias:
			obj := t.Obj()
			if obj.Pkg() != nil {
				if obj.Parent() != obj.Pkg().Scope() {
					return false
				}
				if obj.Pkg() != pkg && (!obj.Exported() || !direct[obj.Pkg()]) {
					return false
				}
			} else if pkg.Scope().Lookup(obj.Name()) != nil {
				return false
			}
			for arg := range t.TypeArgs().Types() {
				if !visit(arg) {
					return false
				}
			}
			return visit(types.Unalias(t))
		case *types.Named:
			if t.TypeParams().Len() > 0 && t.TypeArgs().Len() == 0 {
				return false
			}
			if iface, ok := t.Underlying().(*types.Interface); ok && !iface.IsMethodSet() {
				return false
			}
			obj := t.Obj()
			if obj.Pkg() != nil {
				if obj.Parent() != obj.Pkg().Scope() {
					return false
				}
				if obj.Pkg() != pkg && (!obj.Exported() || !direct[obj.Pkg()]) {
					return false
				}
			} else if pkg.Scope().Lookup(obj.Name()) != nil {
				return false
			}
			for arg := range t.TypeArgs().Types() {
				if !visit(arg) {
					return false
				}
			}
			return true
		case *types.Pointer:
			return visit(t.Elem())
		case *types.Slice:
			return visit(t.Elem())
		case *types.Array:
			return visit(t.Elem())
		case *types.Chan:
			return visit(t.Elem())
		case *types.Map:
			return visit(t.Key()) && visit(t.Elem())
		case *types.Struct:
			for field := range t.Fields() {
				if !field.Exported() && field.Pkg() != pkg {
					return false
				}
				if !visit(field.Type()) {
					return false
				}
			}
			return true
		case *types.Interface:
			if !t.IsMethodSet() {
				return false
			}
			for method := range t.Methods() {
				if !method.Exported() && method.Pkg() != pkg {
					return false
				}
				if !visit(method.Type()) {
					return false
				}
			}
			return true
		case *types.Signature:
			for parameter := range t.Params().Variables() {
				if !visit(parameter.Type()) {
					return false
				}
			}
			for result := range t.Results().Variables() {
				if !visit(result.Type()) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return visit(t)
}

func localSpellable(pkg *types.Package, direct map[*types.Package]bool, decls map[*types.TypeName]*ast.DeclStmt, declBlock map[*ast.DeclStmt]ast.Node, stack []ast.Node, body *ast.BlockStmt, t types.Type) (ast.Node, bool) {
	onStack := map[ast.Node]bool{}
	for _, node := range stack {
		onStack[node] = true
	}
	var after ast.Node
	var spelled []types.Object
	seen := map[types.Type]bool{}
	var visit func(types.Type) bool
	visit = func(t types.Type) bool {
		if t == nil {
			return false
		}
		if seen[t] {
			return true
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.Basic:
			if object := types.Universe.Lookup(t.Name()); object != nil {
				spelled = append(spelled, object)
			}
			return t.Info()&types.IsUntyped == 0
		case *types.TypeParam:
			spelled = append(spelled, t.Obj())
			return true
		case *types.Alias:
			obj := t.Obj()
			if obj.Pkg() == nil || obj.Pkg() == pkg {
				spelled = append(spelled, obj)
			}
			if obj.Pkg() != nil {
				if obj.Parent() != obj.Pkg().Scope() {
					stmt := decls[obj]
					if stmt == nil || !onStack[declBlock[stmt]] {
						return false
					}
					if after == nil || after.End() < stmt.End() {
						after = stmt
					}
				} else if obj.Pkg() != pkg && (!obj.Exported() || !direct[obj.Pkg()]) {
					return false
				}
			}
			for arg := range t.TypeArgs().Types() {
				if !visit(arg) {
					return false
				}
			}
			return visit(types.Unalias(t))
		case *types.Named:
			if t.TypeParams().Len() > 0 && t.TypeArgs().Len() == 0 {
				return false
			}
			if iface, ok := t.Underlying().(*types.Interface); ok && !iface.IsMethodSet() {
				return false
			}
			obj := t.Obj()
			if obj.Pkg() == nil || obj.Pkg() == pkg {
				spelled = append(spelled, obj)
			}
			if obj.Pkg() != nil {
				if obj.Parent() != obj.Pkg().Scope() {
					stmt := decls[obj]
					if stmt == nil || !onStack[declBlock[stmt]] {
						return false
					}
					if after == nil || after.End() < stmt.End() {
						after = stmt
					}
				} else if obj.Pkg() != pkg && (!obj.Exported() || !direct[obj.Pkg()]) {
					return false
				}
			}
			for arg := range t.TypeArgs().Types() {
				if !visit(arg) {
					return false
				}
			}
			return true
		case *types.Pointer:
			return visit(t.Elem())
		case *types.Slice:
			return visit(t.Elem())
		case *types.Array:
			return visit(t.Elem())
		case *types.Chan:
			return visit(t.Elem())
		case *types.Map:
			return visit(t.Key()) && visit(t.Elem())
		case *types.Struct:
			for field := range t.Fields() {
				if !field.Exported() && field.Pkg() != pkg {
					return false
				}
				if !visit(field.Type()) {
					return false
				}
			}
			return true
		case *types.Interface:
			if !t.IsMethodSet() {
				return false
			}
			for method := range t.Methods() {
				if !method.Exported() && method.Pkg() != pkg {
					return false
				}
				if !visit(method.Type()) {
					return false
				}
			}
			return true
		case *types.Signature:
			for parameter := range t.Params().Variables() {
				if !visit(parameter.Type()) {
					return false
				}
			}
			for result := range t.Results().Variables() {
				if !visit(result.Type()) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	if !visit(t) {
		return nil, false
	}
	at := body.Lbrace + 1
	if after != nil {
		at = after.End()
	}
	scope := pkg.Scope().Innermost(at)
	if slices.ContainsFunc(spelled, func(object types.Object) bool {
		_, held := scope.LookupParent(object.Name(), at)
		return held != object
	}) {
		return nil, false
	}
	return after, true
}

func spellInFile(pkg *types.Package, file *sourceFile, t types.Type) string {
	return types.TypeString(t, func(other *types.Package) string {
		if other == pkg {
			return ""
		}
		return file.qualify(other)
	})
}
