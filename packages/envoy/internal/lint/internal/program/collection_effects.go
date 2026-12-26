package program

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// StorageRootKind identifies declaration-relative collection storage.
type StorageRootKind uint8

const (
	RootParameter StorageRootKind = iota + 1
	RootReceiver
	RootResult
	RootPackageVar
	RootFresh
	RootCallResult
	RootUnknown
)

// StorageRoot names a declaration slot, package variable or bounded syntax site.
type StorageRoot struct {
	Kind StorageRootKind
	Slot int
	Site int
	Name string
}

// StorageStep is a field, element, dereference or interface-box projection.
type StorageStep struct {
	Kind  string
	Name  string
	Field string
}

// StoragePath is a finite projection from a declaration-relative root.
type StoragePath struct {
	Root  StorageRoot
	Steps []StorageStep
}

// StorageActionKind distinguishes observation, mutation and alias transfer.
type StorageActionKind uint8

const (
	StorageRead StorageActionKind = iota + 1
	StorageWrite
	StorageReturn
	StorageRetain
	StorageInvoke
	StorageEscape
)

// StorageAction records one backing-storage operation or alias transfer.
type StorageAction struct {
	Kind                         StorageActionKind
	From, To                     StoragePath
	Site                         int
	Reason                       string
	SourceFile, SourcePath, Code string
	Target                       int
}

// StorageBinding maps caller storage to a declaration operand or a selected result.
type StorageBinding struct{ From, To StoragePath }

// ProofCondition identifies a structural context callback exclusion.
type ProofCondition struct {
	Key      string
	Setter   Ref
	Function Ref
	Site     int
	Code     string
}

// ProofDependency retains a supplier's declaration identity and syntax digest.
type ProofDependency struct {
	Declaration Ref
	Code        string
	Kind        string
}

// EffectUnknown records a storage operation for which no closed fact exists.
type EffectUnknown struct {
	Path   StoragePath
	Site   int
	Reason string
}

// StorageCall records declaration-slot bindings and selected result destinations.
type StorageCall struct {
	Callee            Ref
	Site              int
	Bindings, Results []StorageBinding
	Arguments         []StorageArgument
	Conditions        []ProofCondition
	Callbacks         []StorageCallback
	FuncStorage       []StoragePath
	Interface, Method int
	StoredKey         string
	Dynamic           bool
}

// StorageArgument preserves exact builtin types, including boxed composite elements.
type StorageArgument struct {
	Slot     int
	To       StoragePath
	Types    []string
	Complete bool
	Paths    []StoragePath
}

// CollectionEffect is a source-derived finite storage graph for one declaration.
type CollectionEffect struct {
	Function       Ref
	Code           string
	At             Pos
	Complete       bool
	Actions        []StorageAction
	Calls          []StorageCall
	Dependencies   []ProofDependency
	Conditions     []ProofCondition
	Unknown        []EffectUnknown
	Values         []StorageValue
	CallbackValues []CollectionCallbackValue
}

// CollectionObligation binds an actual storage root to its complete caller graph.
type CollectionObligation struct {
	Function Ref
	Storage  StoragePath
	Result   int
	Role     string
	Modeled  []StoragePath
}

// CollectionHook identifies a module configuration hook and its enclosing code.
type CollectionHook struct {
	Kind     string
	Function Ref
	Site     int
	Code     string
	At       Pos
}

// StorageValue keeps the exact concrete alternatives boxed at a storage path.
type StorageValue struct {
	Path     StoragePath
	Sources  []StoragePath
	Concrete string
	Type     string
	Types    []string
	Complete bool
}

// StorageCallback identifies a checked function value passed to an external call.
type StorageCallback struct {
	Slot     int
	Function Ref
	Storage  []StoragePath
}

// ReadCollectionEffects supplies declaration facts without exposing foreign syntax.
func (s *Sink) ReadCollectionEffects(lookup func(*types.Func) *CollectionEffect) {
	s.collectionEffects = lookup
}

func (b *builder) collectionEffect(fn *types.Func) *CollectionEffect {
	if fn == nil || fn.Pkg() == nil {
		return nil
	}
	pkg := b.pkg
	if fn.Pkg().Path() != pkg.Path {
		var fact Summary
		if !b.pass.ImportPackageFact(fn.Pkg(), &fact) {
			return nil
		}
		for _, imported := range fact.Packages {
			if imported.Path == fn.Pkg().Path() {
				pkg = imported
				break
			}
		}
	}
	for index := range pkg.CollectionEffects {
		if pkg.CollectionEffects[index].Function.Name == functionName(fn) {
			return &pkg.CollectionEffects[index]
		}
	}
	return nil
}

func (b *builder) readCollectionEffects(s *Sink) {
	s.ReadCollectionEffects(b.collectionEffect)
	s.collectionLiteralRef = b.collectionLiteralRef
	for _, file := range b.sources {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body != s.body {
				continue
			}
			s.collectionOwner = b.collectionDeclarationRef(file, fn)
		}
	}
}

func (b *builder) collectionDeclarationRef(file *ast.File, declaration *ast.FuncDecl) Ref {
	object, _ := b.pass.TypesInfo.Defs[declaration.Name].(*types.Func)
	if object == nil || object.Pkg() == nil {
		return Ref{}
	}
	ref := Ref{Path: object.Pkg().Path(), Name: functionName(object)}
	if declaration.Name.Name != "init" || declaration.Recv != nil {
		return ref
	}
	ordinal := 0
	for _, declared := range file.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "init" || fn.Recv != nil {
			continue
		}
		ordinal++
		if fn == declaration {
			ref.Name = fmt.Sprintf("%s$init%d", filepath.Base(b.pass.Fset.Position(file.Pos()).Filename), ordinal)
			return ref
		}
	}
	return Ref{}
}

func (b *builder) recordCollectionEffects() {
	for _, file := range b.sources {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			object, _ := b.pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if object == nil {
				continue
			}
			ref := b.collectionDeclarationRef(file, fn)
			code := codeHash(b.pass.Fset, &ast.FuncDecl{Recv: fn.Recv, Name: fn.Name, Type: fn.Type, Body: fn.Body})
			effect := CollectionEffect{Function: ref, Code: code, At: b.pos(fn.Pos()), Complete: fn.Body != nil}
			if object.Signature().Recv() != nil && object.Name() == "RewriteQuery" {
				b.pkg.CollectionHooks = append(b.pkg.CollectionHooks, CollectionHook{Kind: "QueryRewriter", Function: ref, Code: code})
			}
			if fn.Body == nil {
				effect.Unknown = []EffectUnknown{{Path: StoragePath{Root: StorageRoot{Kind: RootUnknown}}, Reason: "a declaration without a body"}}
			} else {
				sink := NewSink(b.pass.TypesInfo, fn.Body, object.Signature())
				sink.ReadBodies(b.bodyOf)
				sink.collectionOwner = ref
				reader := &collectionReader{sink: sink, effect: &effect, sites: map[ast.Node]int{}, pathsByNode: map[ast.Node]string{}, left: 1 << 14, builder: b, sourceFile: filepath.Base(b.pass.Fset.File(fn.Pos()).Name())}
				initializationPaths(reflect.ValueOf(fn), "decl", func(node ast.Node, path string) { reader.pathsByNode[node] = path })
				reader.index(fn.Body)
				reader.parameterValues(object.Signature())
				reader.read(fn.Body)
				for _, call := range effect.Calls {
					if !call.Dynamic {
						effect.Dependencies = append(effect.Dependencies, ProofDependency{Declaration: call.Callee, Kind: "call"})
					}
				}
				for _, hook := range reader.hooks {
					hook.Function, hook.Code = ref, code
					b.pkg.CollectionHooks = append(b.pkg.CollectionHooks, hook)
				}
			}
			b.pkg.CollectionEffects = append(b.pkg.CollectionEffects, effect)
		}
	}
}

type collectionReader struct {
	sink        *Sink
	effect      *CollectionEffect
	sites       map[ast.Node]int
	left        int
	hooks       []CollectionHook
	builder     *builder
	sourceFile  string
	pathsByNode map[ast.Node]string
	hookSlices  []StoragePath
}

func (r *collectionReader) index(root ast.Node) {
	ast.Inspect(root, func(node ast.Node) bool {
		if node != nil {
			r.sites[node] = len(r.sites) + 1
		}
		return true
	})
}

func collectionStorage(t types.Type) bool {
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Slice, *types.Array, *types.Map, *types.Pointer, *types.Interface, *types.Signature, *types.Struct:
		return true
	}
	return false
}

func (r *collectionReader) root(variable *types.Var) StoragePath {
	root := StorageRoot{Kind: RootFresh, Name: variable.Name(), Site: int(variable.Pos() - r.sink.body.Pos())}
	switch {
	case packageLevel(variable):
		root = StorageRoot{Kind: RootPackageVar, Name: objectName(variable)}
	case variable == r.sink.recv:
		root = StorageRoot{Kind: RootReceiver, Slot: -1}
	case slices.Contains(r.sink.params, variable):
		root = StorageRoot{Kind: RootParameter, Slot: slices.Index(r.sink.params, variable)}
	case slices.Contains(r.sink.results, variable):
		root = StorageRoot{Kind: RootResult, Slot: slices.Index(r.sink.results, variable)}
	case variable.Pos() < r.sink.body.Pos() || variable.Pos() >= r.sink.body.End():
		return r.collectionCallbackCaptureRoot(variable)
	}
	return StoragePath{Root: root}
}

func storageStep(path StoragePath, kind, name string) StoragePath {
	path.Steps = append(slices.Clone(path.Steps), StorageStep{Kind: kind, Name: name})
	return path
}

func (r *collectionReader) paths(expression ast.Expr) []StoragePath {
	if expression == nil {
		return nil
	}
	if r.left == 0 {
		r.effect.Complete = false
		return []StoragePath{{Root: StorageRoot{Kind: RootUnknown, Name: "collection traversal bound"}}}
	}
	r.left--
	held := r.sink.info.TypeOf(expression)
	if tuple, ok := held.(*types.Tuple); ok && r.sink.info.Types[expression].HasOk() && tuple.Len() == 2 {
		held = tuple.At(0).Type()
	}
	if !collectionStorage(held) {
		return nil
	}
	step := func(paths []StoragePath, kind, name string) []StoragePath {
		for index := range paths {
			paths[index] = storageStep(paths[index], kind, name)
		}
		return paths
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return nil
		}
		if x.Name == "nil" && r.sink.info.Uses[x] == types.Universe.Lookup("nil") {
			return nil
		}
		if variable, ok := r.sink.info.ObjectOf(x).(*types.Var); ok {
			return []StoragePath{r.root(variable)}
		}
		if function, ok := r.sink.info.ObjectOf(x).(*types.Func); ok {
			return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Name: "function " + TextName(function)}}}
		}
	case *ast.SelectorExpr:
		if variable, ok := r.sink.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
			return []StoragePath{r.root(variable)}
		}
		if function, ok := r.sink.info.Uses[x.Sel].(*types.Func); ok && r.sink.info.Selections[x] == nil {
			return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Name: "function " + TextName(function)}}}
		}
		return r.selected(r.paths(x.X), x)
	case *ast.IndexExpr:
		name := "*"
		if value := r.sink.info.Types[x.Index].Value; value != nil {
			name = value.ExactString()
		}
		return step(r.paths(x.X), "element", name)
	case *ast.SliceExpr:
		return r.paths(x.X)
	case *ast.StarExpr:
		return step(r.paths(x.X), "deref", "")
	case *ast.TypeAssertExpr:
		return step(r.paths(x.X), "box", "")
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return r.addressPaths(x.X)
		}
	case *ast.CompositeLit:
		return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Site: r.sites[x]}}}
	case *ast.FuncLit:
		return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Site: r.sites[x], Name: "callback"}}}
	case *ast.CallExpr:
		if r.sink.info.Types[x.Fun].IsType() && len(x.Args) == 1 {
			return r.paths(x.Args[0])
		}
		if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
			if builtin, ok := r.sink.info.Uses[ident].(*types.Builtin); ok {
				switch builtin.Name() {
				case "append":
					if len(x.Args) > 0 {
						if paths := r.paths(x.Args[0]); len(paths) > 0 {
							return paths
						}
						return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Site: r.sites[x]}}}
					}
				case "make", "new":
					return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Site: r.sites[x]}}}
				}
			}
		}
		if fn := calledFunc(r.sink.info, x); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "slices" && len(x.Args) == 1 {
			if fn.Name() == "Clip" {
				return r.paths(x.Args[0])
			}
			if fn.Name() == "Clone" {
				return []StoragePath{{Root: StorageRoot{Kind: RootFresh, Site: r.sites[x]}}}
			}
		}
		return []StoragePath{{Root: StorageRoot{Kind: RootCallResult, Site: r.sites[x], Slot: 0}}}
	}
	return []StoragePath{{Root: StorageRoot{Kind: RootUnknown, Site: r.sites[expression], Name: types.ExprString(expression)}}}
}

func (r *collectionReader) action(kind StorageActionKind, source, target StoragePath, node ast.Node, reason string) {
	action := StorageAction{Kind: kind, From: source, To: target, Site: r.sites[node], Reason: reason}
	if r.builder != nil && kind == StorageWrite && source.Root.Kind == RootPackageVar {
		action.SourceFile, action.SourcePath, action.Code = r.sourceFile, r.pathsByNode[node], codeHash(r.builder.pass.Fset, node)
	}
	r.effect.Actions = append(r.effect.Actions, action)
}

func (r *collectionReader) unsupported(paths []StoragePath, node ast.Node, reason string) {
	r.effect.Complete = false
	for _, path := range paths {
		r.effect.Unknown = append(r.effect.Unknown, EffectUnknown{Path: path, Site: r.sites[node], Reason: reason})
	}
}

func (r *collectionReader) transfer(source ast.Expr, targets []StoragePath, node ast.Node, kind StorageActionKind) {
	sources := r.paths(source)
	for _, from := range sources {
		for _, to := range targets {
			r.action(kind, from, to, node, "")
		}
	}
	concrete, complete := r.argumentTypes(source, map[*types.Var]bool{})
	for _, target := range targets {
		r.effect.Values = append(r.effect.Values, StorageValue{Path: target, Sources: sources, Type: collectionTypeName(r.sink.info.TypeOf(source)), Types: concrete, Complete: complete})
	}
	r.recordCollectionCallbackValue(source, targets)
}

func (r *collectionReader) read(body *ast.BlockStmt) {
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil {
			return true
		}
		switch x := node.(type) {
		case *ast.FuncLit:
			if !r.recordCollectionCallbackLiteral(x) {
				r.effect.Complete = false
			}
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if ident, direct := ast.Unparen(target).(*ast.Ident); !direct || r.sink.objectVar(ident) != nil && packageLevel(r.sink.objectVar(ident)) {
					for _, path := range r.addressPaths(target) {
						r.action(StorageWrite, path, StoragePath{}, x, "backing-storage assignment")
						r.effect.Actions[len(r.effect.Actions)-1].Target = index
					}
				}
				if len(x.Lhs) == len(x.Rhs) {
					r.transfer(x.Rhs[index], r.paths(target), x, StorageRetain)
				} else if len(x.Rhs) == 1 {
					r.tupleStore(x.Rhs[0], index, r.paths(target), x)
				}
				r.hookTarget(target, x)
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if len(x.Names) == len(x.Values) {
					r.transfer(x.Values[index], r.paths(name), x, StorageRetain)
				} else if len(x.Values) == 1 {
					r.tupleStore(x.Values[0], index, r.paths(name), x)
				}
			}
		case *ast.CompositeLit:
			concrete := r.sink.info.TypeOf(x)
			if pointer, ok := concrete.Underlying().(*types.Pointer); ok {
				concrete = pointer.Elem()
			}
			structure, isStruct := concrete.Underlying().(*types.Struct)
			if named, ok := types.Unalias(concrete).(*types.Named); ok && named.Obj().Pkg() != nil {
				for _, path := range r.paths(x) {
					r.effect.Values = append(r.effect.Values, StorageValue{Path: path, Concrete: named.Obj().Pkg().Path() + "." + named.Obj().Name()})
				}
			}
			for index, element := range x.Elts {
				kind, name := "element", strconv.Itoa(index)
				if isStruct && index < structure.NumFields() {
					kind, name = "field", structure.Field(index).Name()
				}
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if isStruct {
						kind, name = "field", types.ExprString(pair.Key)
					} else if key := r.sink.info.Types[pair.Key].Value; key != nil {
						name = key.ExactString()
					} else {
						name = "*"
					}
					element = pair.Value
				}
				if kind == "field" && collectionHookName(name) {
					r.hooks = append(r.hooks, CollectionHook{Kind: name, Site: r.sites[x]})
				}
				for _, root := range r.paths(x) {
					target := storageStep(root, kind, name)
					if kind == "field" && isStruct {
						for field := range structure.Fields() {
							if field.Name() == name {
								target = r.fieldStep(root, name, field)
								break
							}
						}
					}
					r.transfer(element, []StoragePath{target}, x, StorageRetain)
				}
			}
		case *ast.RangeStmt:
			paths := r.paths(x.X)
			var elements []StoragePath
			for _, path := range paths {
				element := storageStep(path, "element", "*")
				elements = append(elements, element)
				r.action(StorageRead, element, StoragePath{}, x, "")
				for _, target := range r.paths(x.Value) {
					r.action(StorageRetain, element, target, x, "")
				}
			}
			for index, expression := range []ast.Expr{x.Key, x.Value} {
				if expression == nil || !collectionStorage(r.sink.info.TypeOf(expression)) {
					continue
				}
				held := collectionRangeType(r.sink.info.TypeOf(x.X), index)
				concrete, complete := collectionArgumentType(held)
				var sources []StoragePath
				if index == 1 {
					sources = elements
				}
				for _, target := range r.paths(expression) {
					r.effect.Values = append(r.effect.Values, StorageValue{Path: target, Sources: sources, Type: collectionTypeName(held), Types: concrete, Complete: complete})
				}
			}
		case *ast.TypeSwitchStmt:
			var expression ast.Expr
			switch assign := x.Assign.(type) {
			case *ast.AssignStmt:
				if len(assign.Rhs) == 1 {
					expression = assign.Rhs[0]
				}
			case *ast.ExprStmt:
				expression = assign.X
			}
			if assertion, ok := expression.(*ast.TypeAssertExpr); ok {
				for _, statement := range x.Body.List {
					clause := statement.(*ast.CaseClause)
					if variable, ok := r.sink.info.Implicits[clause].(*types.Var); ok && collectionStorage(variable.Type()) {
						for _, source := range r.paths(assertion.X) {
							r.action(StorageRetain, source, r.root(variable), x, "")
						}
					}
				}
			}
		case *ast.IndexExpr:
			for _, path := range r.paths(x.X) {
				r.action(StorageRead, storageStep(path, "element", "*"), StoragePath{}, x, "")
			}
		case *ast.ReturnStmt:
			if inFuncLit(r.sink.body, x.Pos()) {
				for _, value := range x.Results {
					for _, path := range r.paths(value) {
						r.action(StorageEscape, path, StoragePath{}, x, "collection returned by a retained callback")
					}
				}
				break
			}
			for index, value := range x.Results {
				if len(x.Results) == len(r.sink.results) {
					r.transfer(value, []StoragePath{{Root: StorageRoot{Kind: RootResult, Slot: index}}}, x, StorageReturn)
				} else if len(x.Results) == 1 {
					for slot := range r.sink.results {
						r.tupleStore(value, slot, []StoragePath{{Root: StorageRoot{Kind: RootResult, Slot: slot}}}, x)
					}
				}
			}
		case *ast.SendStmt:
			for _, path := range r.paths(x.Value) {
				r.action(StorageEscape, path, StoragePath{}, x, "channel send")
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				if _, literal := ast.Unparen(x.X).(*ast.CompositeLit); !literal {
					for _, path := range r.addressPaths(x.X) {
						r.action(StorageEscape, path, StoragePath{}, x, "address escape")
					}
				}
			}
		case *ast.IncDecStmt:
			for _, path := range r.addressPaths(x.X) {
				r.action(StorageWrite, path, StoragePath{}, x, "indexed increment")
			}
		case *ast.CallExpr:
			r.call(x)
		case *ast.GoStmt:
			for _, argument := range x.Call.Args {
				for _, path := range r.paths(argument) {
					r.action(StorageEscape, path, StoragePath{}, x, "goroutine argument")
				}
			}
		}
		return true
	})
	r.recordHookStorage()
}

func collectionRangeType(source types.Type, index int) types.Type {
	if source == nil {
		return nil
	}
	switch source := source.Underlying().(type) {
	case *types.Pointer:
		if array, ok := source.Elem().Underlying().(*types.Array); ok {
			return collectionRangeType(array, index)
		}
	case *types.Slice:
		if index == 1 {
			return source.Elem()
		}
		return types.Typ[types.Int]
	case *types.Array:
		if index == 1 {
			return source.Elem()
		}
		return types.Typ[types.Int]
	case *types.Map:
		if index == 0 {
			return source.Key()
		}
		return source.Elem()
	case *types.Chan:
		return source.Elem()
	case *types.Basic:
		if source.Info()&types.IsString != 0 {
			if index == 1 {
				return types.Typ[types.Int32]
			}
			return types.Typ[types.Int]
		}
	case *types.Signature:
		if source.Params().Len() == 1 {
			if yield, ok := source.Params().At(0).Type().Underlying().(*types.Signature); ok && index < yield.Params().Len() {
				return yield.Params().At(index).Type()
			}
		}
	}
	return nil
}

func (r *collectionReader) addressPaths(expression ast.Expr) []StoragePath {
	if expression == nil {
		return nil
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.IndexExpr:
		name := "*"
		if value := r.sink.info.Types[x.Index].Value; value != nil {
			name = value.ExactString()
		}
		paths := r.addressPaths(x.X)
		for index := range paths {
			paths[index] = storageStep(paths[index], "element", name)
		}
		return paths
	case *ast.SelectorExpr:
		if variable, ok := r.sink.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
			return []StoragePath{r.root(variable)}
		}
		return r.selected(r.addressPaths(x.X), x)
	case *ast.StarExpr:
		paths := r.addressPaths(x.X)
		for index := range paths {
			paths[index] = storageStep(paths[index], "deref", "")
		}
		return paths
	case *ast.TypeAssertExpr:
		return r.addressPaths(x.X)
	default:
		return r.paths(expression)
	}
}

func (r *collectionReader) selected(paths []StoragePath, x *ast.SelectorExpr) []StoragePath {
	if selection := r.sink.info.Selections[x]; selection != nil {
		paths = r.embedded(paths, selection)
	}
	variable, _ := r.sink.info.Uses[x.Sel].(*types.Var)
	for index := range paths {
		paths[index] = r.fieldStep(paths[index], x.Sel.Name, variable)
	}
	return paths
}

func (r *collectionReader) embedded(paths []StoragePath, selection *types.Selection) []StoragePath {
	owner, path := selection.Recv(), selection.Index()
	for _, at := range path[:len(path)-1] {
		if pointer, ok := owner.Underlying().(*types.Pointer); ok {
			owner = pointer.Elem()
		}
		structure, ok := owner.Underlying().(*types.Struct)
		if !ok {
			return []StoragePath{{Root: StorageRoot{Kind: RootUnknown, Name: "an embedded selection of " + selection.Obj().Name()}}}
		}
		field := structure.Field(at)
		for index := range paths {
			paths[index] = r.fieldStep(paths[index], field.Name(), field)
		}
		owner = field.Type()
	}
	return paths
}

func (r *collectionReader) fieldStep(path StoragePath, name string, variable *types.Var) StoragePath {
	path = storageStep(path, "field", name)
	if variable != nil && r.builder != nil {
		path.Steps[len(path.Steps)-1].Field = r.builder.varKey(variable.Origin())
	}
	if variable != nil && collectionHookName(name) {
		if _, slice := variable.Type().Underlying().(*types.Slice); slice {
			if !slices.ContainsFunc(r.hookSlices, func(held StoragePath) bool {
				return held.Root == path.Root && slices.Equal(held.Steps, path.Steps)
			}) {
				r.hookSlices = append(r.hookSlices, path)
			}
		}
	}
	return path
}

func (r *collectionReader) tupleStore(expression ast.Expr, index int, targets []StoragePath, node ast.Node) {
	if len(targets) == 0 {
		return
	}
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok {
		if index != 0 {
			return
		}
		switch ast.Unparen(expression).(type) {
		case *ast.TypeAssertExpr, *ast.IndexExpr:
			r.transfer(expression, targets, node, StorageRetain)
		default:
			r.unsupported(targets, node, "an unsupported multi-value collection storage transfer")
		}
		return
	}
	tuple, ok := r.sink.info.TypeOf(call).(*types.Tuple)
	if !ok || index >= tuple.Len() {
		r.unsupported(targets, node, "a collection result without its declaration slot")
		return
	}
	if !collectionStorage(tuple.At(index).Type()) {
		return
	}
	source := StoragePath{Root: StorageRoot{Kind: RootCallResult, Site: r.sites[call], Slot: index}}
	concrete, complete := collectionArgumentType(tuple.At(index).Type())
	for _, target := range targets {
		r.action(StorageRetain, source, target, node, "")
		r.effect.Values = append(r.effect.Values, StorageValue{Path: target, Sources: []StoragePath{source}, Type: collectionTypeName(tuple.At(index).Type()), Types: concrete, Complete: complete})
	}
}

func (r *collectionReader) call(c *ast.CallExpr) {
	if r.sink.info.Types[c.Fun].IsType() {
		return
	}
	if ident, ok := ast.Unparen(c.Fun).(*ast.Ident); ok {
		if builtin, ok := r.sink.info.Uses[ident].(*types.Builtin); ok {
			for index, argument := range c.Args {
				for _, path := range r.paths(argument) {
					kind := StorageRead
					if index == 0 && slices.Contains([]string{"append", "copy", "clear", "delete"}, builtin.Name()) {
						kind = StorageWrite
						path = storageStep(path, "element", "*")
					}
					r.action(kind, path, StoragePath{}, c, "builtin "+builtin.Name())
					if builtin.Name() == "append" && index > 0 && len(c.Args) > 0 {
						if c.Ellipsis.IsValid() {
							path = storageStep(path, "element", "*")
						}
						for _, target := range r.paths(c) {
							r.action(StorageRetain, path, storageStep(target, "element", "*"), c, "")
						}
					}
				}
				if builtin.Name() == "append" && index > 0 && len(c.Args) > 0 {
					concrete, complete := r.argumentTypes(argument, map[*types.Var]bool{})
					sources := r.paths(argument)
					actualType := r.sink.info.TypeOf(argument)
					if c.Ellipsis.IsValid() {
						if slice, ok := actualType.Underlying().(*types.Slice); ok {
							actualType = slice.Elem()
							concrete, complete = collectionArgumentType(actualType)
						}
						for index := range sources {
							sources[index] = storageStep(sources[index], "element", "*")
						}
					}
					for _, target := range r.paths(c) {
						r.effect.Values = append(r.effect.Values, StorageValue{Path: storageStep(target, "element", "*"), Sources: sources, Type: collectionTypeName(actualType), Types: concrete, Complete: complete})
					}
				}
				if builtin.Name() == "copy" && index == 1 && len(c.Args) == 2 {
					r.shallowElements(argument, r.paths(c.Args[0]), c)
				}
			}
			return
		}
	}
	fn := calledFunc(r.sink.info, c)
	call := StorageCall{Site: r.sites[c], Dynamic: fn == nil}
	var signature *types.Signature
	if fn != nil && fn.Pkg() != nil {
		call.Callee = Ref{Path: fn.Pkg().Path(), Name: functionName(fn)}
		signature = fn.Signature()
		if signature.Recv() != nil && types.IsInterface(signature.Recv().Type()) {
			call.Dynamic = true
			if r.builder != nil {
				value := r.builder.interfaceMethod(fn, nil)
				call.Interface, call.Method = value.Interface, value.Method
			}
		}
	} else if held := r.sink.info.TypeOf(c.Fun); held != nil {
		signature, _ = held.Underlying().(*types.Signature)
	}
	if signature == nil {
		r.effect.Complete = false
		return
	}
	call.FuncStorage = r.paths(c.Fun)
	if selected, ok := withoutInstance(c.Fun).(*ast.SelectorExpr); ok && signature.Recv() != nil {
		if selection := r.sink.info.Selections[selected]; selection != nil && selection.Kind() == types.MethodVal {
			for _, path := range r.embedded(r.paths(selected.X), selection) {
				call.Bindings = append(call.Bindings, StorageBinding{From: path, To: StoragePath{Root: StorageRoot{Kind: RootReceiver, Slot: -1}}})
			}
		}
	}
	r.sink.declarationOperands(c, signature, func(index int, argument ast.Expr, result int) {
		root := StorageRoot{Kind: RootParameter, Slot: index}
		if index < 0 {
			root.Kind = RootReceiver
		}
		paths := r.paths(argument)
		if result >= 0 {
			paths = []StoragePath{{Root: StorageRoot{Kind: RootCallResult, Site: r.sites[argument], Slot: result}}}
		}
		target := StoragePath{Root: root}
		if signature.Variadic() && !c.Ellipsis.IsValid() && index == signature.Params().Len()-1 {
			target = storageStep(target, "element", "*")
		}
		for _, path := range paths {
			call.Bindings = append(call.Bindings, StorageBinding{From: path, To: target})
		}
		actualTypes, complete := r.argumentTypes(argument, map[*types.Var]bool{})
		if tuple, ok := r.sink.info.TypeOf(argument).(*types.Tuple); ok && result >= 0 && result < tuple.Len() {
			actualTypes, complete = collectionArgumentType(tuple.At(result).Type())
		}
		argumentPaths := paths
		if signature.Variadic() && c.Ellipsis.IsValid() && index == signature.Params().Len()-1 {
			argumentPaths = make([]StoragePath, 0, len(paths))
			for _, path := range paths {
				argumentPaths = append(argumentPaths, storageStep(path, "element", "*"))
			}
			actualTypes, complete = nil, false
		}
		call.Arguments = append(call.Arguments, StorageArgument{Slot: index, To: target, Types: actualTypes, Complete: complete, Paths: argumentPaths})
		if held := r.sink.info.TypeOf(argument); held != nil {
			if _, isFunc := held.Underlying().(*types.Signature); isFunc {
				if _, function := r.sink.FuncValue(argument); function != nil && function.Pkg() != nil {
					call.Callbacks = append(call.Callbacks, StorageCallback{Slot: index, Function: Ref{Path: function.Pkg().Path(), Name: functionName(function)}, Storage: paths})
				}
			}
		}
	})
	for index, result := range slices.Collect(signature.Results().Variables()) {
		if collectionStorage(result.Type()) {
			call.Results = append(call.Results, StorageBinding{From: StoragePath{Root: StorageRoot{Kind: RootResult, Slot: index}}, To: StoragePath{Root: StorageRoot{Kind: RootCallResult, Site: r.sites[c], Slot: index}}})
		}
	}
	if call.Dynamic {
		var conditions []ProofCondition
		contextOnly := true
		var origin func(Origin)
		origin = func(value Origin) {
			switch value.Kind {
			case ReadEither:
				for _, child := range value.Of {
					origin(child)
				}
			case ReadNil:
			case ReadStored:
				if value.Var != nil {
					contextOnly = false
					if r.builder != nil {
						call.StoredKey = r.builder.varKey(value.Var)
					}
				} else if value.Name != "" {
					condition := ProofCondition{Key: value.Name, Function: r.effect.Function, Site: r.sites[c], Code: r.effect.Code}
					if !slices.Contains(conditions, condition) {
						conditions = append(conditions, condition)
					}
				} else {
					contextOnly = false
				}
			default:
				contextOnly = false
			}
		}
		for _, value := range r.sink.FuncOrigins(c.Fun) {
			origin(value)
		}
		if contextOnly && len(conditions) > 0 {
			call.Conditions = conditions
			r.effect.Conditions = append(r.effect.Conditions, conditions...)
		} else if len(conditions) > 0 {
			call.StoredKey = ""
		}
	}
	if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "slices" && slices.Contains([]string{"Clone", "Clip", "Contains", "Index", "Equal"}, fn.Name()) || fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "strings" && fn.Name() == "Join" {
		if fn.Name() == "Clone" {
			r.shallowElements(c.Args[0], r.paths(c), c)
		}
		for _, binding := range call.Bindings {
			r.action(StorageRead, binding.From, StoragePath{}, c, "standard collection observation")
		}
		return
	}
	if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "slices" && fn.Name() == "Sort" {
		for _, binding := range call.Bindings {
			r.action(StorageWrite, storageStep(binding.From, "element", "*"), StoragePath{}, c, "ordered sort")
		}
		return
	}
	if len(call.Bindings) > 0 || len(call.Results) > 0 || fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
		r.effect.Calls = append(r.effect.Calls, call)
	}
	if fn != nil && fn.Pkg() != nil && strings.Contains(fn.Pkg().Path(), "github.com/jackc/pgx/v5/pgtype") && slices.Contains([]string{"RegisterType", "RegisterTypes", "RegisterDefaultPgType"}, fn.Name()) {
		r.hooks = append(r.hooks, CollectionHook{Kind: "TypeMap." + fn.Name(), Site: r.sites[c]})
	}
}

func (r *collectionReader) shallowElements(source ast.Expr, targets []StoragePath, node ast.Node) {
	held := r.sink.info.TypeOf(source)
	if held == nil {
		r.unsupported(targets, node, "a shallow collection copy without its element type")
		return
	}
	var element types.Type
	switch held := held.Underlying().(type) {
	case *types.Slice:
		element = held.Elem()
	case *types.Basic:
		return
	default:
		r.unsupported(targets, node, "an unsupported shallow collection copy")
		return
	}
	if !collectionStorage(element) {
		return
	}
	sources := r.paths(source)
	r.unsupported(sources, node, "a shallow collection copy with shared nested storage")
	r.unsupported(targets, node, "a shallow collection copy with shared nested storage")
}

func (r *collectionReader) argumentTypes(expression ast.Expr, seen map[*types.Var]bool) ([]string, bool) {
	var all []string
	complete := true
	depths, completed := map[*types.Var]int{}, map[*types.Var]bool{}
	concrete := map[string]bool{}
	var visit func(ast.Expr) int
	visit = func(expression ast.Expr) int {
		depth := len(seen)
		if r.left == 0 {
			complete, r.effect.Complete = false, false
			return depth
		}
		r.left--
		if expression == nil {
			complete = false
			return depth
		}
		t := r.sink.info.TypeOf(expression)
		if t == nil {
			complete = false
			return depth
		}
		reached := depth
		ident, _ := ast.Unparen(expression).(*ast.Ident)
		if variable, ok := r.sink.info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
			if _, boxed := t.Underlying().(*types.Interface); boxed {
				if completed[variable] {
					return depth
				}
				if !seen[variable] {
					seen[variable], depths[variable] = true, depth
					held := r.sink.assignmentsOf(variable)
					if variable == r.sink.recv || slices.Contains(r.sink.params, variable) || variable.Pos() < r.sink.body.Pos() || variable.Pos() >= r.sink.body.End() {
						complete = false
					}
					complete = complete && !held.unread && len(held.values) > 0
					reached = depth + 1
					for _, value := range held.values {
						if r.left == 0 {
							complete, r.effect.Complete = false, false
							break
						}
						reached = min(reached, visit(value.value))
					}
					delete(seen, variable)
					completed[variable] = reached > depth
					return min(reached, depth)
				}
				reached = depths[variable]
			}
		}
		var alternatives []string
		var known bool
		if r.sink.info.Uses[ident] == types.Universe.Lookup("nil") {
			alternatives, known = []string{"nil"}, true
		} else {
			alternatives, known = collectionArgumentType(t)
		}
		complete = complete && known
		for _, alternative := range alternatives {
			if !concrete[alternative] {
				concrete[alternative] = true
				all = append(all, alternative)
			}
		}
		return reached
	}
	visit(expression)
	return all, complete
}

func collectionArgumentType(t types.Type) ([]string, bool) {
	if t == nil {
		return nil, false
	}
	if _, named := types.Unalias(t).(*types.Named); named {
		return []string{types.TypeString(t, func(pkg *types.Package) string { return pkg.Path() })}, false
	}
	switch t := t.Underlying().(type) {
	case *types.Basic:
		if t.Info()&(types.IsString|types.IsBoolean|types.IsInteger|types.IsFloat) != 0 {
			return []string{t.Name()}, true
		}
	case *types.Slice:
		if basic, ok := types.Unalias(t.Elem()).(*types.Basic); ok && (basic.Kind() == types.String || basic.Kind() == types.Uint8) {
			return []string{"[]" + basic.Name()}, true
		}
	}
	return nil, false
}

func collectionTypeName(t types.Type) string {
	if t == nil {
		return ""
	}
	return types.TypeString(t, func(pkg *types.Package) string { return pkg.Path() })
}

func (r *collectionReader) hookTarget(target ast.Expr, node ast.Node) {
	switch target := ast.Unparen(target).(type) {
	case *ast.IndexExpr:
		r.hookTarget(target.X, node)
	case *ast.SliceExpr:
		r.hookTarget(target.X, node)
	case *ast.StarExpr:
		r.hookTarget(target.X, node)
	case *ast.SelectorExpr:
		if collectionHookName(target.Sel.Name) {
			r.hooks = append(r.hooks, CollectionHook{Kind: target.Sel.Name, Site: r.sites[node]})
		}
	}
}

func (r *collectionReader) recordHookStorage() {
	for _, seed := range r.hookSlices {
		name := seed.Steps[len(seed.Steps)-1].Name
		queue := []StoragePath{seed}
		seen := map[string]bool{}
		found := false
		for len(queue) > 0 && !found {
			path := receiverLedgerPath(queue[0])
			queue = queue[1:]
			key := storagePathKey(path)
			if seen[key] {
				continue
			}
			seen[key] = true
			if r.left <= 0 || len(path.Steps) > 16 {
				r.effect.Complete = false
				r.hooks = append(r.hooks, CollectionHook{Kind: name})
				break
			}
			r.left--
			overlaps := func(other StoragePath) bool {
				_, contains := receiverLedgerTransfer(path, StoragePath{}, other)
				_, element := receiverLedgerTransfer(other, StoragePath{}, path)
				return contains || element
			}
			switch path.Root.Kind {
			case RootResult, RootUnknown:
				found = true
			case RootPackageVar:
				found = len(path.Steps) == 0
			}
			if slices.ContainsFunc(path.Steps, func(step StorageStep) bool { return step.Kind == "capture" }) {
				found = true
			}
			for _, unknown := range r.effect.Unknown {
				if overlaps(unknown.Path) {
					found = true
					break
				}
			}
			for _, action := range r.effect.Actions {
				switch action.Kind {
				case StorageWrite, StorageEscape, StorageReturn:
					if overlaps(action.From) {
						r.hooks = append(r.hooks, CollectionHook{Kind: name, Site: action.Site})
						found = true
					}
				case StorageRetain:
					if next, ok := receiverLedgerTransfer(action.From, action.To, path); ok {
						queue = append(queue, next)
					}
					if next, ok := receiverLedgerTransfer(action.To, action.From, path); ok {
						queue = append(queue, next)
					}
				}
				if found {
					break
				}
			}
			if !found {
				for _, call := range r.effect.Calls {
					if slices.ContainsFunc(call.Bindings, func(binding StorageBinding) bool { return overlaps(binding.From) }) {
						r.hooks = append(r.hooks, CollectionHook{Kind: name, Site: call.Site})
						found = true
						break
					}
				}
			}
			if found && !slices.ContainsFunc(r.hooks, func(hook CollectionHook) bool { return hook.Kind == name }) {
				r.hooks = append(r.hooks, CollectionHook{Kind: name})
			}
		}
	}
}

func collectionHookName(name string) bool {
	return slices.Contains([]string{"Tracer", "TryWrapEncodePlanFuncs", "AfterConnect", "BeforeConnect", "PrepareConn", "BeforeAcquire", "AfterRelease", "ShouldPing"}, name)
}

func (r *collectionReader) parameterValues(signature *types.Signature) {
	for index, parameter := range slices.Collect(signature.Params().Variables()) {
		concrete, complete := collectionArgumentType(parameter.Type())
		r.effect.Values = append(r.effect.Values, StorageValue{Path: StoragePath{Root: StorageRoot{Kind: RootParameter, Slot: index}}, Type: collectionTypeName(parameter.Type()), Types: concrete, Complete: complete})
	}
	if receiver := signature.Recv(); receiver != nil {
		concrete, complete := collectionArgumentType(receiver.Type())
		r.effect.Values = append(r.effect.Values, StorageValue{Path: StoragePath{Root: StorageRoot{Kind: RootReceiver, Slot: -1}}, Type: collectionTypeName(receiver.Type()), Types: concrete, Complete: complete})
	}
}

func storagePathKey(path StoragePath) string {
	return fmt.Sprintf("%d:%d:%d:%s:%v", path.Root.Kind, path.Root.Slot, path.Root.Site, path.Root.Name, path.Steps)
}

func (s *Sink) collectionObligation(variable *types.Var) CollectionObligation {
	reader := &collectionReader{sink: s}
	return CollectionObligation{Function: s.collectionOwner, Storage: reader.root(variable), Role: "actual"}
}
