package program

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// TextInitialization is a phase-independent declaration and its complete initialization store proof.
type TextInitialization struct {
	Name, Code      string
	Zero, Declared  Text
	Stores          []TextInitializationStore
	Writes          []TextInitializationWrite
	Files           []string
	Initializer     *TextInitializationStore
	Proof, Failures []string
	Complete        bool
}

// TextInitializationID identifies a source store without source line numbers.
type TextInitializationID struct {
	Package, File string
	Init, Order   int
	Statement     string
	Target        int
}

// TextInitializationStore is a supported initialization value and its enclosing source identity.
type TextInitializationStore struct {
	ID         TextInitializationID
	Body, Code string
	Value      Text
	Pieces     []string
}

// TextInitializationWrite accounts for an actual store or storage escape of a declaration.
type TextInitializationWrite struct {
	ID               TextInitializationID
	Body, Code, Kind string
	Covered          bool
}

type initializationSource struct {
	file     string
	init     int
	path     string
	body     string
	function *types.Func
}

type initializationCollector struct {
	b                *builder
	functions        map[*types.Func]*ast.FuncDecl
	sources          map[ast.Node]initializationSource
	parents          map[ast.Node]ast.Node
	initial          map[*types.Func]bool
	ordinary         map[*types.Func]bool
	aliases          map[*types.Var][]*types.Var
	declarations     map[*types.Var]*ast.ValueSpec
	functionLiterals []*ast.FuncLit
	proof            map[string]bool
	registries       map[*types.Var]*registryProof
	registryActive   map[*types.Var]bool
	origins          map[*types.Func][]initializationSource
	left             int
	toolchain        []string
	toolchainChecked bool
}

func (b *builder) recordTextInitializations() {
	c := &initializationCollector{b: b, functions: map[*types.Func]*ast.FuncDecl{}, sources: map[ast.Node]initializationSource{},
		initial: map[*types.Func]bool{}, ordinary: map[*types.Func]bool{}, aliases: map[*types.Var][]*types.Var{},
		declarations: map[*types.Var]*ast.ValueSpec{}, proof: map[string]bool{}, registries: map[*types.Var]*registryProof{}, registryActive: map[*types.Var]bool{}, origins: map[*types.Func][]initializationSource{}, left: 1 << 14}
	c.index()
	for _, declared := range b.pkg.Declarations {
		if !declared.Var {
			continue
		}
		var variable *types.Var
		for object := range c.declarations {
			if objectName(object) == declared.Name {
				variable = object
				break
			}
		}
		if variable == nil {
			continue
		}
		held := TextInitialization{Name: declared.Name, Code: declared.Code, Declared: declared.Value, Zero: zeroText(variable.Type()), Complete: true}
		if stringCollection(variable.Type()) {
			held.Zero = Text{Kind: TextDeps, Name: "nil collection"}
			if _, array := variable.Type().Underlying().(*types.Array); array {
				held.Zero.Name = "zero collection"
			}
			if len(c.declarations[variable].Values) == 0 {
				held.Declared = held.Zero
			}
		}
		c.proof = map[string]bool{}
		c.left = 1 << 14
		registryInitializer := false
		for order, initialization := range b.pass.TypesInfo.InitOrder {
			for target, object := range initialization.Lhs {
				if object != variable {
					continue
				}
				source := c.sources[c.declarations[variable]]
				id := TextInitializationID{Package: b.pkg.Path, File: source.file, Init: 0, Order: order, Statement: source.path, Target: target}
				text := declared.Value
				if len(initialization.Lhs) == 1 {
					sink := NewSink(b.pass.TypesInfo, &ast.BlockStmt{}, nil)
					sink.ReadBodies(b.bodyOf)
					if value, recognized, _ := c.registryValue(sink, initialization.Rhs, map[*types.Func]bool{}); recognized {
						text = value
						registryInitializer = true
					}
				}
				held.Declared = text
				store := TextInitializationStore{ID: id, Body: source.body, Code: codeHash(b.pass.Fset, initialization.Rhs), Value: text, Pieces: Pieces(initialization.Rhs)}
				held.Initializer = &store
			}
		}
		for _, file := range b.sources {
			held.Files = append(held.Files, filepath.Base(b.pass.Fset.File(file.Pos()).Name()))
			ast.Inspect(file, func(visited ast.Node) bool {
				if visited == nil {
					return true
				}
				source := c.sources[visited]
				record := func(target ast.Expr, index int, value ast.Expr, kind string) {
					if !c.reaches(collectionAlias(b.pass.TypesInfo, target), variable, map[*types.Var]bool{}) {
						return
					}
					if ident, ok := ast.Unparen(target).(*ast.Ident); ok && b.pass.TypesInfo.ObjectOf(ident) != variable {
						assignment, binding := visited.(*ast.AssignStmt)
						if kind == "store" && binding && (assignment.Tok == token.DEFINE || assignment.Tok == token.ASSIGN) {
							return
						}
					}
					origins := c.origins[source.function]
					if len(origins) == 0 {
						origins = []initializationSource{source}
					}
					for _, origin := range origins {
						c.proof[fmt.Sprintf("init root %s %d %s %s", origin.file, origin.init, origin.path, origin.body)] = true
						id := TextInitializationID{Package: b.pkg.Path, File: origin.file, Init: origin.init, Order: -1, Statement: origin.path + "/" + source.file + "/" + source.path, Target: index}
						write := TextInitializationWrite{ID: id, Body: source.body, Code: codeHash(b.pass.Fset, visited), Kind: kind}
						ident, direct := ast.Unparen(target).(*ast.Ident)
						assignment, assign := visited.(*ast.AssignStmt)
						if direct && b.pass.TypesInfo.ObjectOf(ident) == variable && assign && assignment.Tok == token.ASSIGN && value != nil && c.initial[source.function] && !c.ordinary[source.function] && c.literalFree(visited) {
							sink := NewSink(b.pass.TypesInfo, c.functions[source.function].Body, source.function.Signature())
							sink.ReadBodies(b.bodyOf)
							text, ok := c.value(sink, value, map[*types.Func]bool{})
							write.Covered = ok && c.supportedControl(source.function, visited)
							held.Stores = append(held.Stores, TextInitializationStore{ID: id, Body: source.body, Code: write.Code, Value: text, Pieces: Pieces(value)})
						}
						held.Writes = append(held.Writes, write)
					}
				}
				switch x := visited.(type) {
				case *ast.AssignStmt:
					for index, target := range x.Lhs {
						var value ast.Expr
						if len(x.Rhs) == len(x.Lhs) {
							value = x.Rhs[index]
						}
						record(target, index, value, "store")
					}
				case *ast.IncDecStmt:
					record(x.X, 0, nil, "increment")
				case *ast.RangeStmt:
					if x.Tok == token.ASSIGN {
						if x.Key != nil {
							record(x.Key, 0, nil, "range store")
						}
						if x.Value != nil {
							record(x.Value, 1, nil, "range store")
						}
					}
				case *ast.UnaryExpr:
					if x.Op == token.AND {
						record(x.X, 0, nil, "address escape")
					}
				case *ast.SelectorExpr:
					if selection := b.pass.TypesInfo.Selections[x]; selection != nil && selection.Kind() == types.MethodVal {
						if method, ok := selection.Obj().(*types.Func); ok && method.Signature().Recv() != nil {
							if _, pointer := types.Unalias(method.Signature().Recv().Type()).(*types.Pointer); pointer {
								record(x.X, 0, nil, "pointer receiver escape")
							}
						}
					}
				case *ast.CallExpr:
					if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
						if builtin, ok := b.pass.TypesInfo.Uses[ident].(*types.Builtin); ok && (builtin.Name() == "copy" || builtin.Name() == "append" || builtin.Name() == "clear") && len(x.Args) > 0 {
							record(x.Args[0], 0, nil, "backing write")
						}
					}
				}
				return true
			})
		}
		if len(held.Stores) == 0 && !registryInitializer {
			continue
		}
		for order, init := range b.pass.TypesInfo.InitOrder {
			for target, object := range init.Lhs {
				if object == variable {
					source := c.sources[c.declarations[variable]]
					c.proof[fmt.Sprintf("initializer %s %s %d %d %s", b.pkg.Path, source.file, order, target, codeHash(b.pass.Fset, init.Rhs))] = true
				}
			}
		}
		for _, store := range held.Stores {
			c.proof[fmt.Sprintf("init execution %s %d %s %s", store.ID.File, store.ID.Init, store.ID.Statement, store.Body)] = true
		}
		for _, write := range held.Writes {
			if !write.Covered {
				held.Complete = false
				held.Failures = append(held.Failures, "the package-level variable "+held.Name+", whose "+write.Kind+" is not a supported initialization store")
			}
		}
		slices.SortFunc(held.Stores, func(x, y TextInitializationStore) int { return strings.Compare(fmt.Sprint(x.ID), fmt.Sprint(y.ID)) })
		slices.SortFunc(held.Writes, func(x, y TextInitializationWrite) int { return strings.Compare(fmt.Sprint(x.ID), fmt.Sprint(y.ID)) })
		slices.Sort(held.Failures)
		held.Failures = slices.Compact(held.Failures)
		held.Proof = slices.Sorted(maps.Keys(c.proof))
		b.pkg.TextInitializations = append(b.pkg.TextInitializations, held)
	}
}

func (c *initializationCollector) index() {
	info := c.b.pass.TypesInfo
	for _, file := range c.b.sources {
		ordinal := 0
		for _, declared := range file.Decls {
			source := initializationSource{file: filepath.Base(c.b.pass.Fset.File(file.Pos()).Name()), body: initializationDeclarationCode(c.b.pass.Fset, declared)}
			if fn, ok := declared.(*ast.FuncDecl); ok {
				source.function, _ = info.Defs[fn.Name].(*types.Func)
				if source.function != nil {
					c.functions[source.function] = fn
					if fn.Name.Name == "init" && fn.Recv == nil {
						ordinal++
						source.init = ordinal
						c.initial[source.function] = true
					}
				}
			}
			initializationPaths(reflect.ValueOf(declared), "decl", func(node ast.Node, path string) {
				at := source
				at.path = path
				c.sources[node] = at
				if literal, ok := node.(*ast.FuncLit); ok {
					c.functionLiterals = append(c.functionLiterals, literal)
				}
				if value, ok := node.(*ast.ValueSpec); ok {
					for _, name := range value.Names {
						if variable, ok := info.Defs[name].(*types.Var); ok && packageLevel(variable) {
							c.declarations[variable] = value
						}
					}
				}
				pairedTextStores(node, func(target, value ast.Expr) {
					ident, ok := ast.Unparen(target).(*ast.Ident)
					if !ok {
						return
					}
					variable, _ := info.ObjectOf(ident).(*types.Var)
					if variable == nil {
						return
					}
					switch variable.Type().Underlying().(type) {
					case *types.Slice, *types.Array, *types.Pointer, *types.Map:
						if root := collectionAlias(info, value); root != nil {
							c.aliases[variable] = append(c.aliases[variable], root)
						}
					}
				})
			})
		}
	}
	for changed := true; changed; {
		changed = false
		for fn, declaration := range c.functions {
			if !c.initial[fn] || declaration.Body == nil {
				continue
			}
			ast.Inspect(declaration.Body, func(node ast.Node) bool {
				if _, literal := node.(*ast.FuncLit); literal {
					return false
				}
				if call, ok := node.(*ast.CallExpr); ok {
					callee := calledFunc(info, call)
					if c.functions[callee] != nil && !c.initial[callee] {
						c.initial[callee] = true
						changed = true
					}
				}
				return true
			})
		}
	}
	callees := map[*ast.Ident]bool{}
	for node, source := range c.sources {
		if call, ok := node.(*ast.CallExpr); ok {
			callee := calledFunc(info, call)
			switch fun := withoutInstance(call.Fun).(type) {
			case *ast.Ident:
				callees[fun] = true
			case *ast.SelectorExpr:
				callees[fun.Sel] = true
			}
			if callee != nil && source.function != nil && (!c.initial[source.function] || !c.literalFree(call)) {
				c.ordinary[callee] = true
			}
		}
	}
	for node := range c.sources {
		if ident, ok := node.(*ast.Ident); ok && !callees[ident] {
			if fn, ok := info.Uses[ident].(*types.Func); ok {
				c.ordinary[fn] = true
			}
		}
	}
	for fn := range c.initial {
		if fn.Exported() {
			c.ordinary[fn] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for node, source := range c.sources {
			call, ok := node.(*ast.CallExpr)
			if !ok || source.function == nil || !c.ordinary[source.function] {
				continue
			}
			callee := calledFunc(info, call)
			if c.functions[callee] != nil && !c.ordinary[callee] {
				c.ordinary[callee] = true
				changed = true
			}
		}
	}
	left := 1 << 14
	var enter func(*types.Func, initializationSource, map[*types.Func]bool)
	enter = func(fn *types.Func, origin initializationSource, active map[*types.Func]bool) {
		left--
		if left < 0 || active[fn] || len(active) >= 16 {
			c.ordinary[fn] = true
			return
		}
		c.origins[fn] = append(c.origins[fn], origin)
		active[fn] = true
		defer delete(active, fn)
		if declaration := c.functions[fn]; declaration != nil && declaration.Body != nil {
			ast.Inspect(declaration.Body, func(node ast.Node) bool {
				if _, literal := node.(*ast.FuncLit); literal {
					return false
				}
				if call, ok := node.(*ast.CallExpr); ok {
					callee := calledFunc(info, call)
					if c.functions[callee] != nil {
						at := origin
						at.path += "/" + c.sources[call].path
						at.body += "/" + c.sources[call].body
						enter(callee, at, active)
					}
				}
				return true
			})
		}
	}
	for fn, declaration := range c.functions {
		if declaration.Name.Name == "init" && declaration.Recv == nil {
			enter(fn, c.sources[declaration], map[*types.Func]bool{})
		}
	}
}

func initializationPaths(value reflect.Value, path string, visit func(ast.Node, string)) {
	if !value.IsValid() {
		return
	}
	if value.Kind() == reflect.Interface {
		initializationPaths(value.Elem(), path, visit)
		return
	}
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return
		}
		if node, ok := value.Interface().(ast.Node); ok {
			visit(node, path)
		} else {
			return
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Struct:
		for index := range value.NumField() {
			name := value.Type().Field(index).Name
			if name == "Obj" || name == "Scope" || name == "Comments" || name == "Doc" || name == "Comment" {
				continue
			}
			initializationPaths(value.Field(index), path+"/"+name, visit)
		}
	case reflect.Slice:
		for index := range value.Len() {
			initializationPaths(value.Index(index), path+"/"+strconv.Itoa(index), visit)
		}
	}
}

func (c *initializationCollector) reaches(from, target *types.Var, seen map[*types.Var]bool) bool {
	if from == nil || seen[from] {
		return false
	}
	if from == target {
		return true
	}
	seen[from] = true
	for _, next := range c.aliases[from] {
		if c.reaches(next, target, seen) {
			return true
		}
	}
	return false
}

func (c *initializationCollector) value(sink *Sink, expression ast.Expr, active map[*types.Func]bool) (Text, bool) {
	c.left--
	if c.left < 0 {
		return initializationUnknown("initialization traversal bound"), false
	}
	if text, recognized, ok := c.registryValue(sink, expression, active); recognized {
		return text, ok
	}
	var text Text
	if held := c.b.pass.TypesInfo.TypeOf(expression); held != nil && stringCollection(held) {
		text = sink.collectionSource(expression, newTextWalk())
	} else {
		text = sink.Text(expression)
	}
	valid := true
	var visit func(Text)
	visit = func(each Text) {
		valid = valid && !each.Unpinned && each.Kind != TextCycle
		if each.Kind == TextOther {
			valid = false
		}
		for _, child := range each.Of {
			visit(child)
		}
	}
	visit(text)
	if !valid {
		text.Unpinned = true
	}
	return text, valid
}

func initializationUnknown(reason string) Text {
	return Text{Kind: TextOther, Name: "the unsupported " + strings.TrimSpace(reason), Unpinned: true}
}

func (c *initializationCollector) literalFree(node ast.Node) bool {
	source := c.sources[node]
	for _, candidate := range c.functionLiterals {
		at := c.sources[candidate]
		if at.function == source.function && node.Pos() >= candidate.Pos() && node.End() <= candidate.End() {
			return false
		}
	}
	return true
}

func (c *initializationCollector) supportedControl(fn *types.Func, node ast.Node) bool {
	body := c.functions[fn].Body
	valid := true
	ast.Inspect(body, func(candidate ast.Node) bool {
		if candidate == nil || node.Pos() < candidate.Pos() || node.End() > candidate.End() {
			return false
		}
		switch candidate.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.GoStmt, *ast.DeferStmt, *ast.FuncLit:
			valid = false
		}
		return valid
	})
	return valid
}

func initializationDeclarationCode(fset *token.FileSet, declaration ast.Decl) string {
	switch x := declaration.(type) {
	case *ast.FuncDecl:
		return codeHash(fset, &ast.FuncDecl{Recv: x.Recv, Name: x.Name, Type: x.Type, Body: x.Body})
	case *ast.GenDecl:
		return codeHash(fset, &ast.GenDecl{Tok: x.Tok, Specs: x.Specs})
	}
	return ""
}
