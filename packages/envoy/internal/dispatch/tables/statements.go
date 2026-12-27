package tables

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

const statementStorePath = "github.com/sjawhar/envoy/internal/dispatch/store"

// FragmentSpan identifies text supplied by a declared fragment in a complete statement.
type FragmentSpan struct {
	Name  string
	Start int
	End   int
}

// StatementDeclaration holds compiler-resolved statement metadata without runtime dependencies.
type StatementDeclaration struct {
	Name      string
	SQL       string
	Class     string
	Kind      string
	Status    string
	Detail    string
	Declared  bool
	Template  bool
	Fragments []FragmentSpan
}

// Declarations resolves package-level Statement and Fragment initializers.
type Declarations struct {
	info           *types.Info
	initializers   map[types.Object]ast.Expr
	changed        map[types.Object]bool
	consumedConsts map[types.Object]bool
	completeConsts map[types.Object]bool
	sqlPieces      map[types.Object]bool
	sqlPieceExprs  map[ast.Expr]bool
	pieceSources   map[types.Object][]ast.Expr
	pieceKeys      map[types.Object]string
	pieceDeps      map[string]bool
	fieldValues    map[fieldVisit]*fieldValues
	openFields     []*fieldValues
	fieldDepth     int
	resolving      map[types.Object]bool
}

// ReadDeclarations reads initializers from all files of one type-checked package.
func ReadDeclarations(files []*ast.File, info *types.Info) *Declarations {
	d := &Declarations{
		info:           info,
		initializers:   map[types.Object]ast.Expr{},
		changed:        map[types.Object]bool{},
		consumedConsts: map[types.Object]bool{},
		completeConsts: map[types.Object]bool{},
		sqlPieces:      map[types.Object]bool{},
		sqlPieceExprs:  map[ast.Expr]bool{},
		pieceSources:   map[types.Object][]ast.Expr{},
		pieceKeys:      map[types.Object]string{},
		resolving:      map[types.Object]bool{},
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for i, name := range value.Names {
					if obj := info.Defs[name]; obj != nil {
						d.initializers[obj] = value.Values[i]
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				for _, expr := range node.Lhs {
					if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
						if obj := info.Uses[id]; obj != nil {
							d.changed[obj] = true
						}
					}
				}
			case *ast.IncDecStmt:
				if id, ok := ast.Unparen(node.X).(*ast.Ident); ok {
					if obj := info.Uses[id]; obj != nil {
						d.changed[obj] = true
					}
				}
			case *ast.RangeStmt:
				if node.Tok == token.ASSIGN {
					for _, expr := range []ast.Expr{node.Key, node.Value} {
						if expr == nil {
							continue
						}
						if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
							if obj := info.Uses[id]; obj != nil {
								d.changed[obj] = true
							}
						}
					}
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND {
					if id, ok := ast.Unparen(node.X).(*ast.Ident); ok {
						if obj := info.Uses[id]; obj != nil {
							d.changed[obj] = true
						}
					}
				}
			}
			return true
		})
	}
	d.readSQLPieces(files)
	for obj, expr := range d.initializers {
		if _, ok := obj.(*types.Var); !ok || d.changed[obj] {
			continue
		}
		if declarationType(info.TypeOf(expr)) == "" {
			continue
		}
		d.markTypedSQLConsts(expr)
	}
	return d
}

// UsedByTypedDeclaration reports whether obj is a package constant consumed as SQL by a
// package-level store.NewStatement or store.NewFragment declaration.
func (d *Declarations) UsedByTypedDeclaration(obj types.Object) bool {
	return obj != nil && d.consumedConsts[obj]
}

// ConstantIsCompleteStatement reports whether the constant's exact SQL is the complete
// text of a Statement constructor rather than a piece of its SQL.
func (d *Declarations) ConstantIsCompleteStatement(obj types.Object) bool {
	return obj != nil && d.completeConsts[obj]
}

// IsSQLPiece reports a value used in string construction rather than as a complete
// Statement constructor's SQL.
func (d *Declarations) IsSQLPiece(obj types.Object) bool {
	return obj != nil && d.sqlPieces[obj] && !d.completeConsts[obj]
}

// IsSQLPieceExpression reports text used by a surrounding string construction or matcher.
func (d *Declarations) IsSQLPieceExpression(expr ast.Expr) bool {
	return d.sqlPieceExprs[expr]
}

// SQLPieceFact links a compiler-resolved value to its source expressions and dependencies.
// An empty Symbol identifies unconditional construction or source-pattern uses.
type SQLPieceFact struct {
	Symbol       string
	Expressions  []SQLExpression
	Dependencies []string
}

// SQLExpression identifies an exact source expression, including nested expressions sharing Pos.
type SQLExpression struct {
	Start token.Pos
	End   token.Pos
}

type fieldVisit struct {
	base  any
	field types.Object
}

func functionKey(fn *types.Func) string {
	if fn == nil {
		return ""
	}
	return fn.Origin().FullName()
}

func (d *Declarations) pieceKey(obj types.Object) string {
	if obj == nil {
		return ""
	}
	typ := obj.Type()
	if fn, ok := obj.(*types.Func); ok {
		if fn.Signature().Results().Len() != 1 {
			return ""
		}
		typ = fn.Signature().Results().At(0).Type()
	}
	if !stringPiecesType(typ) {
		return ""
	}
	if key := d.pieceKeys[obj]; key != "" {
		return key
	}
	if fn, ok := obj.(*types.Func); ok {
		return functionKey(fn)
	}
	if obj != nil && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
		return obj.Pkg().Path() + "." + obj.Name()
	}
	return ""
}

// SQLSymbols identifies complete-value origins without treating call arguments as results.
func (d *Declarations) SQLSymbols(expr ast.Expr) []string {
	keys := map[string]bool{}
	seen := map[ast.Expr]bool{}
	var walk func(ast.Expr)
	walk = func(expr ast.Expr) {
		if seen[expr] {
			return
		}
		seen[expr] = true
		switch expr := ast.Unparen(expr).(type) {
		case *ast.Ident:
			obj := d.info.ObjectOf(expr)
			if key := d.pieceKey(obj); key != "" {
				keys[key] = true
			}
			for _, source := range d.pieceSources[obj] {
				walk(source)
			}
		case *ast.SelectorExpr:
			if selection := d.info.Selections[expr]; selection != nil {
				d.fieldSources(expr.X, selection.Obj(), walk)
			} else if key := d.pieceKey(d.info.ObjectOf(expr.Sel)); key != "" {
				keys[key] = true
			}
		case *ast.CallExpr:
			if fn := declarationFunction(d.info, expr.Fun); fn != nil {
				keys[functionKey(fn)] = true
			}
		}
	}
	walk(expr)
	return slices.Sorted(maps.Keys(keys))
}

// SQLPieceFacts exports only positions and symbol keys; it retains no AST or type objects.
func (d *Declarations) SQLPieceFacts() []SQLPieceFact {
	objects, expressions, dependencies := d.sqlPieces, d.sqlPieceExprs, d.pieceDeps
	facts := []SQLPieceFact{{Dependencies: slices.Sorted(maps.Keys(dependencies))}}
	for expr := range expressions {
		facts[0].Expressions = append(facts[0].Expressions, SQLExpression{Start: expr.Pos(), End: expr.End()})
	}
	defer func() {
		d.sqlPieces, d.sqlPieceExprs, d.pieceDeps = objects, expressions, dependencies
	}()
	for obj, sources := range d.pieceSources {
		key := d.pieceKey(obj)
		if key == "" {
			continue
		}
		d.sqlPieces, d.sqlPieceExprs = map[types.Object]bool{obj: true}, map[ast.Expr]bool{}
		d.pieceDeps = map[string]bool{}
		for _, source := range sources {
			d.markSQLPieces(source)
		}
		fact := SQLPieceFact{Symbol: key, Dependencies: slices.Sorted(maps.Keys(d.pieceDeps))}
		for expr := range d.sqlPieceExprs {
			fact.Expressions = append(fact.Expressions, SQLExpression{Start: expr.Pos(), End: expr.End()})
		}
		facts = append(facts, fact)
	}
	return facts
}

func stringPiecesType(typ types.Type) bool {
	if typ == nil {
		return false
	}
	switch typ := typ.Underlying().(type) {
	case *types.Basic:
		return typ.Info()&types.IsString != 0
	case *types.Array:
		return stringPiecesType(typ.Elem())
	case *types.Slice:
		return stringPiecesType(typ.Elem())
	}
	return false
}

func (d *Declarations) markReturnedPieces(body *ast.BlockStmt) {
	ast.Inspect(body, func(node ast.Node) bool {
		if _, nested := node.(*ast.FuncLit); nested {
			return false
		}
		if returned, ok := node.(*ast.ReturnStmt); ok && len(returned.Results) == 1 {
			d.markSQLPieces(returned.Results[0])
		}
		return true
	})
}

// StringConstruction reports compiler-resolved string concatenation and standard text transforms.
func StringConstruction(info *types.Info, expr ast.Expr) bool {
	typ := info.TypeOf(expr)
	if typ == nil {
		return false
	}
	basic, ok := typ.Underlying().(*types.Basic)
	if !ok || basic.Info()&types.IsString == 0 {
		return false
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BinaryExpr:
		return expr.Op == token.ADD
	case *ast.CallExpr:
		fn := declarationFunction(info, expr.Fun)
		if fn == nil || fn.Pkg() == nil {
			return false
		}
		if fn.Pkg().Path() == "regexp" {
			return qualifiedDeclarationReceiver(fn, "regexp", "Regexp") && fn.Name() == "ReplaceAllStringFunc"
		}
		return fn.Pkg().Path() == "strings" || fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf"
	}
	return false
}

func qualifiedDeclarationReceiver(fn *types.Func, pkg, name string) bool {
	if fn.Signature().Recv() == nil {
		return false
	}
	typ := types.Unalias(fn.Signature().Recv().Type())
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(ptr.Elem())
	}
	named, ok := typ.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == pkg && named.Obj().Name() == name
}

func (d *Declarations) readSQLPieces(files []*ast.File) {
	var pieces []ast.Expr
	var calls []*ast.CallExpr
	addSource := func(obj types.Object, expr ast.Expr) {
		if obj != nil && expr != nil {
			d.pieceSources[obj] = append(d.pieceSources[obj], expr)
		}
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if object, ok := d.info.Defs[fn.Name].(*types.Func); ok {
				key := functionKey(object)
				for i := range object.Signature().Params().Len() {
					d.pieceKeys[object.Signature().Params().At(i)] = fmt.Sprintf("%s:param:%d", key, i)
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if _, nested := node.(*ast.FuncLit); nested {
					return false
				}
				if returned, ok := node.(*ast.ReturnStmt); ok && len(returned.Results) == 1 {
					addSource(d.info.Defs[fn.Name], returned.Results[0])
				}
				return true
			})
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.ValueSpec:
				if len(node.Names) == len(node.Values) {
					for i, name := range node.Names {
						addSource(d.info.Defs[name], node.Values[i])
					}
				}
			case *ast.AssignStmt:
				if len(node.Lhs) == len(node.Rhs) {
					for i, lhs := range node.Lhs {
						if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
							addSource(d.info.ObjectOf(id), node.Rhs[i])
						}
						if node.Tok == token.ADD_ASSIGN {
							pieces = append(pieces, lhs, node.Rhs[i])
						}
					}
				}
			case *ast.RangeStmt:
				for _, expr := range []ast.Expr{node.Key, node.Value} {
					if id, ok := expr.(*ast.Ident); ok {
						addSource(d.info.ObjectOf(id), node.X)
					}
				}
			case *ast.BinaryExpr:
				if StringConstruction(d.info, node) {
					pieces = append(pieces, node.X, node.Y)
				}
			case *ast.CallExpr:
				calls = append(calls, node)
				if typ := d.info.TypeOf(node.Fun); typ != nil {
					if sig, ok := typ.Underlying().(*types.Signature); ok {
						parameters := sig
						if fn := declarationFunction(d.info, node.Fun); fn != nil {
							parameters = fn.Origin().Signature()
						}
						offset := 0
						if sel, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok {
							if selection := d.info.Selections[sel]; selection != nil {
								if selection.Kind() == types.MethodExpr {
									offset = 1
									if parameters.Recv() != nil && len(node.Args) > 0 {
										addSource(parameters.Recv(), node.Args[0])
									}
								} else if parameters.Recv() != nil {
									addSource(parameters.Recv(), sel.X)
								}
							}
						}
						for i, arg := range node.Args {
							index := i - offset
							if sig.Variadic() && index >= parameters.Params().Len()-1 {
								index = parameters.Params().Len() - 1
							}
							if index >= 0 && index < parameters.Params().Len() {
								param := parameters.Params().At(index)
								if fn := declarationFunction(d.info, node.Fun); fn != nil {
									d.pieceKeys[param] = fmt.Sprintf("%s:param:%d", functionKey(fn), index)
								}
								addSource(param, arg)
							}
						}
					}
				}
				if StringConstruction(d.info, node) {
					if sel, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok {
						if selection := d.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodVal {
							pieces = append(pieces, sel.X)
						}
					}
					pieces = append(pieces, node.Args...)
				}
				fn := declarationFunction(d.info, node.Fun)
				if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "strings" && len(node.Args) == 2 {
					switch fn.Name() {
					case "HasPrefix", "HasSuffix", "Contains", "Index", "LastIndex", "Count":
						pieces = append(pieces, node.Args[1])
					}
				}
			}
			return true
		})
	}
	for _, call := range calls {
		if declarationFunction(d.info, call.Fun) != nil {
			continue
		}
		var signatures []*types.Signature
		d.functionSources(call.Fun, func(sig *types.Signature) { signatures = append(signatures, sig) })
		for _, sig := range signatures {
			for i, arg := range call.Args {
				index := i
				if sig.Variadic() && index >= sig.Params().Len()-1 {
					index = sig.Params().Len() - 1
				}
				if index < sig.Params().Len() {
					addSource(sig.Params().At(index), arg)
					d.fieldValues = nil
				}
			}
		}
	}
	d.pieceDeps = map[string]bool{}
	for _, piece := range pieces {
		d.markSQLPieces(piece)
	}
}

func (d *Declarations) functionSources(expr ast.Expr, visit func(*types.Signature)) {
	seen := map[ast.Expr]bool{}
	var walk func(ast.Expr)
	walk = func(expr ast.Expr) {
		if seen[expr] {
			return
		}
		seen[expr] = true
		switch expr := ast.Unparen(expr).(type) {
		case *ast.FuncLit:
			if sig, ok := d.info.TypeOf(expr).Underlying().(*types.Signature); ok {
				visit(sig)
			}
		case *ast.Ident:
			obj := d.info.ObjectOf(expr)
			if fn, ok := obj.(*types.Func); ok {
				visit(fn.Origin().Signature())
			} else {
				for _, source := range d.pieceSources[obj] {
					walk(source)
				}
			}
		case *ast.SelectorExpr:
			if selection := d.info.Selections[expr]; selection != nil && selection.Kind() == types.FieldVal {
				d.fieldSources(expr.X, selection.Obj(), walk)
			}
		case *ast.CallExpr:
			if fn := declarationFunction(d.info, expr.Fun); fn != nil {
				for _, returned := range d.pieceSources[fn] {
					walk(returned)
				}
			} else if d.info.Types[expr.Fun].IsType() && len(expr.Args) == 1 {
				walk(expr.Args[0])
			}
		}
	}
	walk(expr)
}

// fieldValues holds the values found for one field of one base expression. While the search that
// found it runs, readers get each value that a cycle adds later.
type fieldValues struct {
	seen    map[ast.Expr]bool
	values  []ast.Expr
	readers []func(ast.Expr)
	open    bool
}

func (v *fieldValues) add(value ast.Expr) {
	if v.seen[value] {
		return
	}
	v.seen[value] = true
	v.values = append(v.values, value)
	for _, read := range v.readers {
		read(value)
	}
}

func (d *Declarations) fieldSources(base ast.Expr, field types.Object, visit func(ast.Expr)) {
	if d.fieldValues == nil {
		d.fieldValues = map[fieldVisit]*fieldValues{}
	}
	key := fieldVisit{base, field}
	if id, ok := ast.Unparen(base).(*ast.Ident); ok {
		key.base = d.info.ObjectOf(id)
	}
	if found := d.fieldValues[key]; found != nil {
		if found.open {
			found.readers = append(found.readers, visit)
		}
		for _, value := range found.values {
			visit(value)
		}
		return
	}
	found := &fieldValues{seen: map[ast.Expr]bool{}, readers: []func(ast.Expr){visit}, open: true}
	d.fieldValues[key] = found
	d.openFields = append(d.openFields, found)
	d.fieldDepth++
	d.searchField(base, field, found.add)
	d.fieldDepth--
	if d.fieldDepth == 0 {
		for _, done := range d.openFields {
			done.open, done.readers = false, nil
		}
		d.openFields = nil
	}
}

func (d *Declarations) searchField(base ast.Expr, field types.Object, visit func(ast.Expr)) {
	seen := map[ast.Expr]bool{}
	var walk func(ast.Expr)
	walk = func(expr ast.Expr) {
		if seen[expr] {
			return
		}
		seen[expr] = true
		switch expr := ast.Unparen(expr).(type) {
		case *ast.Ident:
			for _, source := range d.pieceSources[d.info.ObjectOf(expr)] {
				walk(source)
			}
		case *ast.SelectorExpr:
			if selection := d.info.Selections[expr]; selection != nil {
				d.fieldSources(expr.X, selection.Obj(), walk)
			}
		case *ast.IndexExpr:
			walk(expr.X)
		case *ast.UnaryExpr:
			walk(expr.X)
		case *ast.CallExpr:
			if fn := declarationFunction(d.info, expr.Fun); fn != nil {
				for _, source := range d.pieceSources[fn] {
					walk(source)
				}
			} else if id, ok := expr.Fun.(*ast.Ident); ok && d.info.ObjectOf(id) == types.Universe.Lookup("append") {
				for _, arg := range expr.Args {
					walk(arg)
				}
			}
		case *ast.CompositeLit:
			typ := d.info.TypeOf(expr)
			if typ == nil {
				return
			}
			if structure, ok := typ.Underlying().(*types.Struct); ok {
				for i, element := range expr.Elts {
					if keyed, ok := element.(*ast.KeyValueExpr); ok {
						if id, ok := keyed.Key.(*ast.Ident); ok && d.info.ObjectOf(id) == field {
							visit(keyed.Value)
						}
					} else if i < structure.NumFields() && structure.Field(i) == field {
						visit(element)
					}
				}
			} else {
				for _, element := range expr.Elts {
					walk(element)
				}
			}
		}
	}
	walk(base)
}

func (d *Declarations) markSQLPieces(expr ast.Expr) {
	if d.sqlPieceExprs[expr] {
		return
	}
	d.sqlPieceExprs[expr] = true
	markObject := func(obj types.Object) {
		if key := d.pieceKey(obj); key != "" && d.pieceDeps != nil {
			d.pieceDeps[key] = true
			return
		}
		if obj == nil || d.sqlPieces[obj] {
			return
		}
		d.sqlPieces[obj] = true
		for _, source := range d.pieceSources[obj] {
			d.markSQLPieces(source)
		}
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		markObject(d.info.ObjectOf(expr))
	case *ast.SelectorExpr:
		if selection := d.info.Selections[expr]; selection != nil {
			d.fieldSources(expr.X, selection.Obj(), d.markSQLPieces)
		} else {
			markObject(d.info.ObjectOf(expr.Sel))
		}
	case *ast.BinaryExpr:
		d.markSQLPieces(expr.X)
		d.markSQLPieces(expr.Y)
	case *ast.CallExpr:
		if StringConstruction(d.info, expr) {
			if sel, ok := ast.Unparen(expr.Fun).(*ast.SelectorExpr); ok {
				if selection := d.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodVal {
					d.markSQLPieces(sel.X)
				}
			}
			for _, arg := range expr.Args {
				d.markSQLPieces(arg)
			}
		} else if fn := declarationFunction(d.info, expr.Fun); fn != nil && fn.Pkg() != nil &&
			fn.Pkg().Path() == "strings" && fn.Name() == "NewReplacer" && fn.Signature().Recv() == nil {
			for _, arg := range expr.Args {
				d.markSQLPieces(arg)
			}
		} else if fn := declarationFunction(d.info, expr.Fun); fn != nil {
			markObject(fn)
		} else if id, ok := expr.Fun.(*ast.Ident); ok && d.info.ObjectOf(id) == types.Universe.Lookup("append") {
			for _, arg := range expr.Args {
				d.markSQLPieces(arg)
			}
		} else {
			d.markSQLPieces(expr.Fun)
		}
	case *ast.IndexExpr:
		d.markSQLPieces(expr.X)
	case *ast.SliceExpr:
		d.markSQLPieces(expr.X)
	case *ast.FuncLit:
		d.markReturnedPieces(expr.Body)
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				d.markSQLPieces(keyed.Value)
			} else {
				d.markSQLPieces(element)
			}
		}
	}
}

func (d *Declarations) markTypedSQLConsts(expr ast.Expr) {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return
	}
	fn := declarationFunction(d.info, call.Fun)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != statementStorePath {
		return
	}
	if fn.Name() == "Compose" && fn.Signature().Recv() != nil && declarationType(fn.Signature().Recv().Type()) == "Statement" {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			d.markTypedSQLConsts(sel.X)
		}
		return
	}
	if fn.Signature().Recv() == nil && (fn.Name() == "NewStatement" && len(call.Args) == 3 || fn.Name() == "NewFragment" && len(call.Args) == 2) {
		d.collectConsts(call.Args[1])
		if fn.Name() == "NewStatement" {
			if sql, ok := declarationText(d.info, call.Args[1]); ok {
				d.collectCompleteConsts(call.Args[1], sql)
			}
		}
	}
}

func (d *Declarations) collectConsts(expr ast.Expr) {
	ast.Inspect(expr, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		obj, ok := d.info.Uses[id].(*types.Const)
		if !ok || d.consumedConsts[obj] {
			return true
		}
		d.consumedConsts[obj] = true
		if init, ok := d.initializers[obj]; ok {
			d.collectConsts(init)
		}
		return true
	})
}

func (d *Declarations) collectCompleteConsts(expr ast.Expr, sql string) {
	ast.Inspect(expr, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		obj, ok := d.info.Uses[id].(*types.Const)
		if !ok || d.completeConsts[obj] || obj.Val().Kind() != constant.String || constant.StringVal(obj.Val()) != sql {
			return true
		}
		d.completeConsts[obj] = true
		if init, ok := d.initializers[obj]; ok {
			d.collectCompleteConsts(init, sql)
		}
		return true
	})
}

func declarationType(typ types.Type) string {
	if typ == nil {
		return ""
	}
	typ = types.Unalias(typ)
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(ptr.Elem())
	}
	if named, ok := typ.(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == statementStorePath {
		switch named.Obj().Name() {
		case "Statement", "Fragment":
			return named.Obj().Name()
		}
	}
	return ""
}

func declarationFunction(info *types.Info, expr ast.Expr) *types.Func {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.IndexExpr:
		return declarationFunction(info, expr.X)
	case *ast.IndexListExpr:
		return declarationFunction(info, expr.X)
	case *ast.Ident:
		fn, _ := info.Uses[expr].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		if selection := info.Selections[expr]; selection != nil {
			fn, _ := selection.Obj().(*types.Func)
			return fn
		}
		fn, _ := info.Uses[expr.Sel].(*types.Func)
		return fn
	}
	return nil
}

func declarationText(info *types.Info, expr ast.Expr) (string, bool) {
	value := info.Types[expr].Value
	if value != nil && value.Kind() == constant.String {
		return constant.StringVal(value), true
	}
	return "", false
}

// Resolve reads a typed declaration or composition, retaining unresolved metadata explicitly.
func (d *Declarations) Resolve(expr ast.Expr) (StatementDeclaration, bool) {
	kind := declarationType(d.info.TypeOf(expr))
	if kind == "" {
		return StatementDeclaration{}, false
	}
	value := StatementDeclaration{
		Kind:   kind,
		Status: "unresolved",
		Detail: "typed value has no package-level declaration",
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		obj := d.info.Uses[expr]
		initializer, held := d.initializers[obj]
		if !held || d.changed[obj] || d.resolving[obj] {
			return value, true
		}
		if _, packageVar := obj.(*types.Var); !packageVar {
			return value, true
		}
		d.resolving[obj] = true
		resolved, ok := d.Resolve(initializer)
		delete(d.resolving, obj)
		if ok {
			resolved.Declared = true
			return resolved, true
		}
	case *ast.SelectorExpr:
		value.Detail = "statement declaration belongs to another package and has no source in this package"
		return value, true
	case *ast.CallExpr:
		fn := declarationFunction(d.info, expr.Fun)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != statementStorePath {
			return value, true
		}
		if fn.Name() == "Compose" && fn.Signature().Recv() != nil && declarationType(fn.Signature().Recv().Type()) == "Statement" {
			sel, ok := ast.Unparen(expr.Fun).(*ast.SelectorExpr)
			if !ok {
				return value, true
			}
			selection := d.info.Selections[sel]
			if selection == nil || selection.Kind() != types.MethodVal {
				return value, true
			}
			base, ok := d.Resolve(sel.X)
			if !ok {
				return value, true
			}
			if base.SQL == "" || (base.Status != "static" && !base.Template) {
				if base.Detail == "" {
					base.Detail = value.Detail
				}
				return base, true
			}
			if expr.Ellipsis.IsValid() {
				base.Template = false
				base.Status = "unresolved"
				base.Detail = "composition cannot unpack a fragment slice statically"
				return base, true
			}
			fragments := map[string]StatementDeclaration{}
			for _, arg := range expr.Args {
				fragment, ok := d.Resolve(arg)
				if !ok || fragment.Kind != "Fragment" || !fragment.Declared || fragment.Status != "static" {
					base.Template = false
					base.Status = "unresolved"
					base.Detail = "composition needs package-level constant fragments"
					return base, true
				}
				if _, exists := fragments[fragment.Name]; exists {
					base.Template = false
					base.Status = "unsupported"
					base.Detail = "composition repeats a fragment name"
					return base, true
				}
				fragments[fragment.Name] = fragment
			}
			return composeDeclaration(base, fragments), true
		}
		want := 2
		if kind == "Statement" {
			want = 3
		}
		if fn.Signature().Recv() != nil || fn.Name() != "New"+kind || len(expr.Args) != want {
			return value, true
		}
		var nameOK, sqlOK bool
		value.Name, nameOK = declarationText(d.info, expr.Args[0])
		value.SQL, sqlOK = declarationText(d.info, expr.Args[1])
		if !nameOK || value.Name == "" || !sqlOK {
			value.Detail = "declaration name and SQL must be compile-time string constants"
			return value, true
		}
		if kind == "Statement" {
			class := d.info.Types[expr.Args[2]].Value
			if class == nil || class.Kind() != constant.Int && class.Kind() != constant.String {
				value.Detail = "declaration class must be a compile-time constant"
				return value, true
			}
			value.Class = class.ExactString()
		}
		value.Status, value.Detail = "static", ""
		if strings.Contains(value.SQL, "{{") {
			if kind == "Fragment" {
				value.Status = "unresolved"
				value.Detail = "fragment SQL cannot contain fragment slots"
				return value, true
			}
			if validTemplateSlots(value.SQL) {
				value.Template = true
				value.Status = "unresolved"
				value.Detail = "statement template has unfilled fragment slots"
			} else {
				value.Status = "unresolved"
				value.Detail = "statement has a malformed fragment slot"
			}
		}
		return value, true
	}
	return value, true
}

func validTemplateSlots(text string) bool {
	found := false
	for {
		start := strings.Index(text, "{{")
		if start < 0 {
			return found
		}
		rest := text[start+2:]
		end := strings.Index(rest, "}}")
		if end <= 0 || strings.Contains(rest[:end], "{{") {
			return false
		}
		found = true
		text = rest[end+2:]
	}
}

func composeDeclaration(base StatementDeclaration, fragments map[string]StatementDeclaration) StatementDeclaration {
	base.Template = false
	text := base.SQL
	var sql strings.Builder
	var spans []FragmentSpan
	used := map[string]bool{}
	for {
		start := strings.Index(text, "{{")
		if start < 0 {
			sql.WriteString(text)
			break
		}
		end := strings.Index(text[start+2:], "}}")
		if end < 0 {
			base.Status = "unresolved"
			base.Detail = "statement has an unclosed fragment slot"
			return base
		}
		end += start + 2
		name := text[start+2 : end]
		fragment, held := fragments[name]
		if !held {
			base.Status = "unresolved"
			base.Detail = fmt.Sprintf("statement has no declared fragment %q", name)
			return base
		}
		sql.WriteString(text[:start])
		from := sql.Len()
		sql.WriteString(fragment.SQL)
		spans = append(spans, FragmentSpan{Name: name, Start: from, End: sql.Len()})
		used[name] = true
		text = text[end+2:]
	}
	if len(used) != len(fragments) {
		base.Status = "unsupported"
		base.Detail = "composition supplies a fragment with no slot"
		return base
	}
	if strings.Contains(sql.String(), "{{") {
		base.Status = "unresolved"
		base.Detail = "composition leaves a fragment slot in substituted text"
		return base
	}
	base.SQL = sql.String()
	base.Fragments = spans
	base.Status = "static"
	base.Detail = ""
	return base
}
