package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// CollectionReceiverField inventories represented writes and exposures of one exact module field.
type CollectionReceiverField struct {
	Field    string
	Complete bool
	Stores   []CollectionReceiverStore
}

// CollectionReceiverStore binds a field store or address consumer to its source declaration.
type CollectionReceiverStore struct {
	Function    Ref
	Code        string
	Site        int
	Kind        StorageActionKind
	From, To    StoragePath
	Callee      Ref
	Slot        int
	Constructed bool
}

type collectionReceiverFields struct {
	builder      *builder
	fields       map[string]*CollectionReceiverField
	variables    map[string]*types.Var
	exhausted    bool
	fieldsByType map[types.Type]receiverFieldReach
}

type receiverFieldReach struct {
	fields    []*types.Var
	exhausted bool
}

func (b *builder) recordCollectionReceiverFields() {
	ledger := &collectionReceiverFields{builder: b, fields: map[string]*CollectionReceiverField{}, variables: map[string]*types.Var{}}
	for _, file := range b.sources {
		ast.Inspect(file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok {
				if field, ok := b.pass.TypesInfo.Defs[ident].(*types.Var); ok && field.IsField() {
					ledger.field(field)
				}
			}
			return true
		})
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			object, _ := b.pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if object == nil {
				continue
			}
			ref := ledger.builder.collectionDeclarationRef(file, fn)
			var effect *CollectionEffect
			for index := range b.pkg.CollectionEffects {
				if b.pkg.CollectionEffects[index].Function == ref {
					effect = &b.pkg.CollectionEffects[index]
					break
				}
			}
			if effect == nil {
				continue
			}
			sink := NewSink(b.pass.TypesInfo, fn.Body, object.Signature())
			reader := &collectionReader{sink: sink, effect: effect, sites: map[ast.Node]int{}, left: 1 << 14, builder: b}
			reader.index(fn.Body)
			ledger.read(fn.Body, reader)
		}
		for _, declaration := range file.Decls {
			declared, ok := declaration.(*ast.GenDecl)
			if !ok || declared.Tok != token.VAR {
				continue
			}
			ast.Inspect(declared, func(node ast.Node) bool {
				switch x := node.(type) {
				case *ast.CompositeLit:
					ledger.poisonType(b.pass.TypesInfo.TypeOf(x))
				case *ast.AssignStmt:
					for _, target := range x.Lhs {
						if variable := storeVar(b.pass.TypesInfo, target); variable != nil {
							if field := ledger.field(variable); field != nil {
								field.Complete = false
							}
						}
						ledger.poisonType(b.pass.TypesInfo.TypeOf(target))
					}
				}
				return true
			})
		}
	}
	keys := make([]string, 0, len(ledger.fields))
	for key := range ledger.fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if ledger.exhausted {
			ledger.fields[key].Complete = false
		}
		b.pkg.CollectionReceiverFields = append(b.pkg.CollectionReceiverFields, *ledger.fields[key])
	}
}

func (ledger *collectionReceiverFields) field(variable *types.Var) *CollectionReceiverField {
	if variable == nil || !variable.IsField() || variable.Pkg() == nil || !report.InModule(variable.Pkg().Path()) || !collectionStorage(variable.Type()) {
		return nil
	}
	key := ledger.builder.varKey(variable.Origin())
	if key == "" {
		return nil
	}
	if ledger.fields[key] == nil {
		ledger.fields[key] = &CollectionReceiverField{Field: key, Complete: true}
	}
	ledger.variables[key] = variable
	return ledger.fields[key]
}

func (ledger *collectionReceiverFields) reachableFields(t types.Type) []*types.Var {
	if held, ok := ledger.fieldsByType[t]; ok {
		ledger.exhausted = ledger.exhausted || held.exhausted
		return held.fields
	}
	return ledger.walkProjections(t, nil).fields
}

func (ledger *collectionReceiverFields) walkProjections(t types.Type, yield func(*types.Var, []StorageStep)) receiverFieldReach {
	var result receiverFieldReach
	unique := map[*CollectionReceiverField]bool{}
	seen := map[types.Type]bool{}
	steps := make([]StorageStep, 0, 17)
	count := 0
	var walk func(types.Type, int)
	walk = func(t types.Type, depth int) {
		if t == nil || seen[t] {
			return
		}
		if depth > 16 || count > 1<<14 {
			ledger.exhausted = true
			result.exhausted = true
			return
		}
		seen[t] = true
		defer delete(seen, t)
		t = types.Unalias(t)
		if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil && !report.InModule(named.Obj().Pkg().Path()) {
			return
		}
		switch held := t.Underlying().(type) {
		case *types.Pointer:
			walk(held.Elem(), depth+1)
		case *types.Array:
			steps = append(steps, StorageStep{Kind: "element", Name: "*"})
			walk(held.Elem(), depth+1)
			steps = steps[:len(steps)-1]
		case *types.Slice:
			steps = append(steps, StorageStep{Kind: "element", Name: "*"})
			walk(held.Elem(), depth+1)
			steps = steps[:len(steps)-1]
		case *types.Map:
			steps = append(steps, StorageStep{Kind: "element", Name: "*"})
			walk(held.Elem(), depth+1)
			steps = steps[:len(steps)-1]
		case *types.Struct:
			for variable := range held.Fields() {
				steps = append(steps, StorageStep{Kind: "field", Name: variable.Name(), Field: ledger.builder.varKey(variable.Origin())})
				if field := ledger.field(variable); field != nil {
					count++
					if !unique[field] {
						unique[field] = true
						result.fields = append(result.fields, variable)
					}
					if yield != nil {
						yield(variable, steps)
					}
				}
				walk(variable.Type(), depth+1)
				steps = steps[:len(steps)-1]
			}
		}
	}
	walk(t, 0)
	if ledger.fieldsByType == nil {
		ledger.fieldsByType = map[types.Type]receiverFieldReach{}
	}
	ledger.fieldsByType[t] = result
	return result
}

func (ledger *collectionReceiverFields) poisonType(t types.Type) {
	for _, variable := range ledger.reachableFields(t) {
		ledger.field(variable).Complete = false
	}
}

func receiverLedgerPath(path StoragePath) StoragePath {
	steps := make([]StorageStep, 0, len(path.Steps))
	for _, step := range path.Steps {
		if step.Kind != "box" && step.Kind != "deref" {
			steps = append(steps, step)
		}
	}
	path.Steps = steps
	return path
}

func receiverLedgerTransfer(from, to, path StoragePath) (StoragePath, bool) {
	if from.Root != path.Root {
		return StoragePath{}, false
	}
	from, to, path = receiverLedgerPath(from), receiverLedgerPath(to), receiverLedgerPath(path)
	if from.Root != path.Root || len(from.Steps) > len(path.Steps) {
		return StoragePath{}, false
	}
	for index, step := range from.Steps {
		other := path.Steps[index]
		if step.Kind != other.Kind || step.Name != other.Name && !(step.Kind == "element" && (step.Name == "*" || other.Name == "*")) {
			return StoragePath{}, false
		}
	}
	to.Steps = append(slices.Clone(to.Steps), path.Steps[len(from.Steps):]...)
	return to, true
}

func (ledger *collectionReceiverFields) origins(reader *collectionReader, path StoragePath) ([]StoragePath, bool) {
	queue := []StoragePath{receiverLedgerPath(path)}
	seen := map[string]bool{}
	var origins []StoragePath
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		key := storagePathKey(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(seen) > 1<<14 || len(path.Steps) > 16 {
			return origins, false
		}
		linked := false
		for _, action := range reader.effect.Actions {
			if action.Kind != StorageRetain || action.To.Root.Kind != RootFresh || action.To.Root.Name == "" || len(receiverLedgerPath(action.To).Steps) != 0 {
				continue
			}
			if source, ok := receiverLedgerTransfer(action.To, action.From, path); ok {
				queue = append(queue, source)
				linked = true
			}
		}
		if !linked {
			origins = append(origins, path)
		}
	}
	return origins, len(origins) > 0
}

func (ledger *collectionReceiverFields) poisonPaths(paths []StoragePath) {
	for _, path := range paths {
		for _, step := range path.Steps {
			if field := ledger.fields[step.Field]; field != nil {
				field.Complete = false
			}
		}
	}
}

func (ledger *collectionReceiverFields) expose(reader *collectionReader, expression ast.Expr) {
	if expression == nil {
		return
	}
	info := ledger.builder.pass.TypesInfo
	ledger.poisonType(info.TypeOf(expression))
	seen := map[*types.Var]bool{}
	var values func(ast.Expr)
	values = func(expression ast.Expr) {
		if expression == nil {
			return
		}
		ledger.poisonType(info.TypeOf(expression))
		switch x := ast.Unparen(expression).(type) {
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				paths := reader.addressPaths(x.X)
				for _, path := range paths {
					origins, _ := ledger.origins(reader, path)
					ledger.poisonPaths(origins)
				}
				ledger.poisonType(info.TypeOf(x.X))
			}
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			if variable == nil || packageLevel(variable) || seen[variable] {
				return
			}
			seen[variable] = true
			for _, assigned := range reader.sink.assignmentsOf(variable).values {
				if assigned.value != nil {
					ledger.poisonType(info.TypeOf(assigned.value))
					values(assigned.value)
				}
			}
		case *ast.TypeAssertExpr:
			values(x.X)
		case *ast.CallExpr:
			if info.Types[x.Fun].IsType() && len(x.Args) == 1 {
				values(x.Args[0])
			}
		}
	}
	values(expression)
}

func (ledger *collectionReceiverFields) record(reader *collectionReader, variable *types.Var, sources []StoragePath, target StoragePath, node ast.Node, constructed bool) {
	field := ledger.field(variable)
	if field == nil {
		return
	}
	if len(sources) == 0 || inFuncLit(reader.sink.body, node.Pos()) {
		field.Complete = false
		return
	}
	for _, source := range sources {
		if source.Root.Kind == RootUnknown || target.Root.Kind == RootUnknown {
			field.Complete = false
		}
		field.Stores = append(field.Stores, CollectionReceiverStore{Function: reader.effect.Function, Code: reader.effect.Code, Site: reader.sites[node], Kind: StorageRetain, From: source, To: target, Constructed: constructed})
	}
}

func (ledger *collectionReceiverFields) store(reader *collectionReader, variable *types.Var, source ast.Expr, target StoragePath, node ast.Node, constructed bool) {
	paths := reader.paths(source)
	if source != nil && ledger.builder.pass.TypesInfo.Types[source].IsNil() {
		paths = []StoragePath{{Root: StorageRoot{Kind: RootFresh, Name: "nil"}}}
	}
	ledger.record(reader, variable, paths, target, node, constructed)
}

func (ledger *collectionReceiverFields) poisonWrite(reader *collectionReader, target ast.Expr) {
	if field := ledger.field(storeVar(ledger.builder.pass.TypesInfo, target)); field != nil {
		field.Complete = false
	}
	for _, path := range reader.addressPaths(target) {
		origins, _ := ledger.origins(reader, path)
		for _, origin := range origins {
			for _, step := range origin.Steps {
				if field := ledger.fields[step.Field]; field != nil {
					field.Complete = false
				}
			}
		}
	}
	ledger.expose(reader, target)
}

func (ledger *collectionReceiverFields) write(reader *collectionReader, target, source ast.Expr, node ast.Node) {
	info := ledger.builder.pass.TypesInfo
	paths := reader.addressPaths(target)
	if variable := storeVar(info, target); variable != nil {
		ledger.field(variable)
	}
	var resolved []StoragePath
	complete := true
	for _, path := range paths {
		origins, ok := ledger.origins(reader, path)
		resolved = append(resolved, origins...)
		complete = complete && ok
	}
	for _, path := range resolved {
		if len(path.Steps) == 0 {
			continue
		}
		key := path.Steps[len(path.Steps)-1].Field
		for _, projection := range ledger.projectionsOfField(key) {
			if !complete {
				ledger.field(projection).Complete = false
			}
			ledger.store(reader, projection, source, path, node, false)
		}
	}
	t := info.TypeOf(target)
	if t == nil {
		return
	}
	if _, aggregate := t.Underlying().(*types.Struct); !aggregate {
		return
	}
	sources := reader.paths(source)
	ledger.walkProjections(t, func(variable *types.Var, steps []StorageStep) {
		var projected []StoragePath
		for _, path := range sources {
			path.Steps = append(slices.Clone(path.Steps), steps...)
			projected = append(projected, path)
		}
		for _, path := range paths {
			path.Steps = append(slices.Clone(path.Steps), steps...)
			ledger.record(reader, variable, projected, path, node, false)
		}
	})
}

func (ledger *collectionReceiverFields) projectionsOfField(key string) []*types.Var {
	if variable := ledger.variables[key]; variable != nil {
		return []*types.Var{variable}
	}
	return nil
}

func (ledger *collectionReceiverFields) addressConsumer(reader *collectionReader, call *ast.CallExpr, function *types.Func, slot int, expression ast.Expr) bool {
	info := ledger.builder.pass.TypesInfo
	var paths []StoragePath
	seen := map[*types.Var]bool{}
	var address func(ast.Expr)
	address = func(expression ast.Expr) {
		switch x := ast.Unparen(expression).(type) {
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				for _, path := range reader.addressPaths(x.X) {
					origins, _ := ledger.origins(reader, path)
					paths = append(paths, origins...)
				}
			}
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			if variable == nil || packageLevel(variable) || seen[variable] {
				return
			}
			seen[variable] = true
			for _, assigned := range reader.sink.assignmentsOf(variable).values {
				if assigned.value != nil {
					address(assigned.value)
				}
			}
		}
	}
	address(expression)
	found := false
	for _, path := range paths {
		if len(path.Steps) == 0 {
			continue
		}
		key := path.Steps[len(path.Steps)-1].Field
		field := ledger.fields[key]
		if field == nil {
			continue
		}
		found = true
		if function == nil || function.Pkg() == nil || !report.InModule(function.Pkg().Path()) || inFuncLit(reader.sink.body, call.Pos()) {
			field.Complete = false
			continue
		}
		field.Stores = append(field.Stores, CollectionReceiverStore{Function: reader.effect.Function, Code: reader.effect.Code, Site: reader.sites[call], Kind: StorageInvoke, To: path, Callee: Ref{Path: function.Pkg().Path(), Name: functionName(function)}, Slot: slot})
	}
	return found
}

func receiverLedgerAtomic(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "sync/atomic" && named.Obj().Name() == "Pointer" && named.TypeArgs().Len() == 1
}

func (ledger *collectionReceiverFields) call(reader *collectionReader, call *ast.CallExpr) {
	info := ledger.builder.pass.TypesInfo
	if info.Types[call.Fun].IsType() {
		return
	}
	if ident, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if _, builtin := info.Uses[ident].(*types.Builtin); builtin {
			if slices.Contains([]string{"append", "copy", "clear", "delete"}, ident.Name) && len(call.Args) > 0 {
				ledger.expose(reader, call.Args[0])
			}
			return
		}
	}
	if selected, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && receiverLedgerAtomic(info.TypeOf(selected.X)) {
		if selected.Sel.Name == "Load" {
			return
		}
		index := 0
		if selected.Sel.Name == "CompareAndSwap" {
			index = 1
		}
		if index < len(call.Args) && slices.Contains([]string{"Store", "Swap", "CompareAndSwap"}, selected.Sel.Name) {
			ledger.write(reader, selected.X, call.Args[index], call)
		} else {
			ledger.expose(reader, selected.X)
		}
		return
	}
	function := calledFunc(info, call)
	var signature *types.Signature
	if function != nil {
		signature = function.Signature()
	} else if t := info.TypeOf(call.Fun); t != nil {
		signature, _ = t.Underlying().(*types.Signature)
	}
	if signature == nil {
		for _, argument := range call.Args {
			ledger.expose(reader, argument)
		}
		return
	}
	consume := func(slot int, expression ast.Expr, result int) {
		if expression == nil {
			return
		}
		if ledger.addressConsumer(reader, call, function, slot, expression) {
			return
		}
		if result >= 0 {
			ledger.expose(reader, expression)
			return
		}
		if function == nil || function.Pkg() == nil || !report.InModule(function.Pkg().Path()) || ledger.builder.collectionEffect(function) == nil {
			ledger.expose(reader, expression)
			return
		}
		formal := signature.Recv()
		if slot >= 0 && slot < signature.Params().Len() {
			formal = signature.Params().At(slot)
		}
		if formal == nil {
			ledger.expose(reader, expression)
			return
		}
		if len(ledger.reachableFields(formal.Type())) > 0 {
			return
		}
		ledger.walkProjections(info.TypeOf(expression), func(variable *types.Var, steps []StorageStep) {
			path := StoragePath{Root: StorageRoot{Kind: RootParameter, Slot: slot}, Steps: steps}
			if slot < 0 {
				path.Root = StorageRoot{Kind: RootReceiver, Slot: -1}
			}
			left := 1 << 14
			if !ledger.closedUse(function, path, map[string]bool{}, &left, 0) {
				ledger.field(variable).Complete = false
			}
		})
	}
	if selected, ok := withoutInstance(call.Fun).(*ast.SelectorExpr); ok && signature.Recv() != nil {
		if selection := info.Selections[selected]; selection != nil && selection.Kind() == types.MethodVal {
			consume(-1, selected.X, -1)
		}
	}
	reader.sink.declarationOperands(call, signature, consume)
}

func (ledger *collectionReceiverFields) closedUse(function *types.Func, path StoragePath, active map[string]bool, left *int, depth int) bool {
	if function == nil || depth > 32 || *left <= 0 {
		return false
	}
	effect := ledger.builder.collectionEffect(function)
	if effect == nil || !effect.Complete || len(effect.Unknown) > 0 {
		return false
	}
	key := effect.Function.Path + "." + effect.Function.Name + " " + storagePathKey(path)
	if active[key] {
		return false
	}
	active[key] = true
	defer delete(active, key)
	queue := []StoragePath{path}
	seen := map[string]bool{}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		key := storagePathKey(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		(*left)--
		if *left < 0 {
			return false
		}
		for _, action := range effect.Actions {
			switch action.Kind {
			case StorageWrite, StorageEscape:
				if _, applies := receiverLedgerTransfer(action.From, StoragePath{}, path); applies {
					return false
				}
			case StorageRetain, StorageReturn:
				if next, applies := receiverLedgerTransfer(action.From, action.To, path); applies {
					if next.Root.Kind == RootPackageVar || next.Root.Kind == RootResult {
						return false
					}
					queue = append(queue, next)
				}
			}
		}
		for _, call := range effect.Calls {
			for _, binding := range call.Bindings {
				bound, applies := receiverLedgerTransfer(binding.From, binding.To, path)
				if !applies {
					continue
				}
				if call.Dynamic {
					return false
				}
				var callee *types.Func
				if call.Callee.Path == ledger.builder.pass.Pkg.Path() {
					for object := range ledger.builder.declared {
						if object.Pkg() != nil && functionName(object) == call.Callee.Name {
							callee = object
							break
						}
					}
				}
				if !ledger.closedUse(callee, bound, active, left, depth+1) {
					return false
				}
			}
		}
	}
	return true
}

func (ledger *collectionReceiverFields) read(body *ast.BlockStmt, reader *collectionReader) {
	info := ledger.builder.pass.TypesInfo
	parents := ParentsIn(body)
	ast.Inspect(body, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if x.Tok == token.ASSIGN || x.Tok == token.DEFINE {
					if len(x.Lhs) == len(x.Rhs) {
						ledger.write(reader, target, x.Rhs[index], x)
					} else {
						ledger.poisonWrite(reader, target)
					}
				} else {
					ledger.poisonWrite(reader, target)
				}
				if variable := storeVar(info, target); variable != nil && packageLevel(variable) && index < len(x.Rhs) {
					ledger.expose(reader, x.Rhs[index])
				}
				if _, indexed := ast.Unparen(target).(*ast.IndexExpr); indexed && index < len(x.Rhs) {
					ledger.expose(reader, x.Rhs[index])
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				if x.Key != nil {
					ledger.poisonWrite(reader, x.Key)
				}
				if x.Value != nil {
					ledger.poisonWrite(reader, x.Value)
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if len(x.Values) == len(x.Names) {
					ledger.write(reader, name, x.Values[index], x)
				} else if len(x.Values) > 0 {
					ledger.expose(reader, name)
				}
			}
		case *ast.CompositeLit:
			t := info.TypeOf(x)
			if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
				t = pointer.Elem()
			}
			structure, ok := t.Underlying().(*types.Struct)
			if !ok {
				break
			}
			if inFuncLit(body, x.Pos()) {
				ledger.poisonType(info.TypeOf(x))
				break
			}
			set := map[*types.Var]bool{}
			for index, element := range x.Elts {
				var variable *types.Var
				value := element
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						variable, _ = info.Uses[key].(*types.Var)
					}
					value = pair.Value
				} else if index < structure.NumFields() {
					variable = structure.Field(index)
				}
				if variable == nil {
					continue
				}
				set[variable] = true
				for _, target := range reader.paths(x) {
					target = storageStep(target, "field", variable.Name())
					target.Steps[len(target.Steps)-1].Field = ledger.builder.varKey(variable.Origin())
					ledger.store(reader, variable, value, target, x, true)
				}
			}
			for variable := range structure.Fields() {
				field := ledger.field(variable)
				if field == nil || set[variable] {
					continue
				}
				switch variable.Type().Underlying().(type) {
				case *types.Pointer, *types.Slice, *types.Map, *types.Interface, *types.Signature:
					for _, target := range reader.paths(x) {
						target = storageStep(target, "field", variable.Name())
						target.Steps[len(target.Steps)-1].Field = field.Field
						ledger.record(reader, variable, []StoragePath{{Root: StorageRoot{Kind: RootFresh, Name: "nil"}}}, target, x, true)
					}
				}
			}
		case *ast.UnaryExpr:
			if _, fresh := ast.Unparen(x.X).(*ast.CompositeLit); fresh {
				break
			}
			if x.Op != token.AND {
				break
			}
			parent := parents[x]
			for {
				paren, ok := parent.(*ast.ParenExpr)
				if !ok {
					break
				}
				parent = parents[paren]
			}
			switch parent.(type) {
			case *ast.AssignStmt, *ast.ValueSpec, *ast.CallExpr:
			default:
				ledger.expose(reader, x)
			}
		case *ast.CallExpr:
			ledger.call(reader, x)
		case *ast.SendStmt:
			ledger.expose(reader, x.Value)
		case *ast.GoStmt:
			for _, argument := range x.Call.Args {
				ledger.expose(reader, argument)
			}
		case *ast.ReturnStmt:
			for _, result := range x.Results {
				if inFuncLit(body, x.Pos()) {
					ledger.expose(reader, result)
					continue
				}
				if address, ok := ast.Unparen(result).(*ast.UnaryExpr); ok && address.Op == token.AND {
					if _, fresh := ast.Unparen(address.X).(*ast.CompositeLit); !fresh {
						ledger.expose(reader, result)
					}
				}
			}
		}
		return true
	})
}
