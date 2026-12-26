package storesites

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

type executionFact struct {
	Entry string
}

type executionFunction struct {
	ID          string
	Source      register.Source
	Definitions []executionInstruction
	Parameters  []executionParameter
	Free        []int
	Blocks      []executionBlock
	Recover     int
	Results     []string
	Native      string
	External    bool
	Literal     bool
	Transparent bool
	Relevant    bool
	Identity    bool
}

type executionParameter struct {
	Value  int
	Index  int
	Kind   string
	Source register.Source
}

type executionBlock struct {
	Instructions []executionInstruction
	Predecessors []int
	Successors   []int
}

type executionInstruction struct {
	Value    int
	Op       string
	Kind     string
	Bits     int
	Unsigned bool
	Repeated bool
	Args     []int
	Text     string
	Number   int64
	Index    int
	Length   int
	Known    bool
	Types    []string
	Source   register.Source
	Call     *executionCall
}

type executionCall struct {
	Value           int
	Arguments       []int
	At              register.Invocation
	Origin          register.Source
	Results         []string
	Builtin         string
	Request         bool
	Repeated        bool
	Raw             bool
	Helper          bool
	Implementations []register.Source
}

type ssaExecution struct {
	finder        *finder
	functions     map[string]*executionFunction
	objects       map[*types.Func]string
	lowered       map[*ssa.Function]string
	names         map[ast.Node]string
	positions     map[register.Source]token.Pos
	requests      map[token.Pos]bool
	locations     map[token.Pos][]register.Location
	contributions map[register.Source][]register.Location
	calls         []register.Call
	writers       map[string]map[string]bool
	effectVersion int
	contexts      map[string]*executionContext
	order         []*executionContext
	roots         []*executionContext
}

func (f *finder) executionFor(files []*ast.File) *ssaExecution {
	if f.execution != nil {
		return f.execution
	}
	e := &ssaExecution{
		finder:    f,
		functions: map[string]*executionFunction{},
		objects:   map[*types.Func]string{},
		lowered:   map[*ssa.Function]string{},
		names:     map[ast.Node]string{},
		positions: map[register.Source]token.Pos{},
		requests:  map[token.Pos]bool{},
		locations: map[token.Pos][]register.Location{},
		contexts:  map[string]*executionContext{},
	}
	f.execution = e
	for _, fn := range slices.SortedFunc(maps.Keys(f.decls), func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) }) {
		for _, site := range f.summarize(fn).sites {
			if site.origin.IsValid() {
				e.requests[site.origin] = true
			}
		}
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				e.nameLiterals(fn, functionName(fn))
				continue
			}
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				sites, _ := newScope(f, gen, nil).read(gen, packageLevel)
				for _, site := range sites {
					if site.origin.IsValid() {
						e.requests[site.origin] = true
					}
				}
			}
			e.nameLiterals(decl, "init")
		}
	}
	info := *f.pass.TypesInfo
	info.InitOrder = nil
	for _, initializer := range f.pass.TypesInfo.InitOrder {
		if slices.ContainsFunc(files, func(file *ast.File) bool {
			return initializer.Rhs.Pos() >= file.Pos() && initializer.Rhs.End() <= file.End()
		}) {
			info.InitOrder = append(info.InitOrder, initializer)
		}
	}
	program := ssa.NewProgram(f.pass.Fset, ssa.InstantiateGenerics|ssa.GlobalDebug|ssa.BuildSerially)
	for _, imported := range f.pass.Pkg.Imports() {
		program.CreatePackage(imported, nil, nil, true)
	}
	pkg := program.CreatePackage(f.pass.Pkg, files, &info, false)
	pkg.Build()
	retained := e.retainedFunctions(program)
	for _, fn := range slices.SortedFunc(maps.Keys(f.decls), func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) }) {
		if !retained[program.FuncValue(fn)] {
			continue
		}
		if body := program.FuncValue(fn); body != nil {
			e.objects[fn.Origin()] = e.lowerFunction(body)
		}
	}
	if initializer := pkg.Func("init"); initializer != nil {
		e.lowerFunction(initializer)
	}
	e.reduce()
	e.lowered = nil
	return e
}

func (e *ssaExecution) nameLiterals(node ast.Node, name string) {
	e.names[node] = name
	ordinal := 0
	ast.Inspect(node, func(child ast.Node) bool {
		if child == nil || child == node {
			return true
		}
		if literal, ok := child.(*ast.FuncLit); ok {
			ordinal++
			e.nameLiterals(literal, name+"."+strconv.Itoa(ordinal))
			return false
		}
		return true
	})
}

func callableName(fn *types.Func) string {
	if receiver := fn.Signature().Recv(); receiver != nil {
		t := receiver.Type()
		pointer := false
		if ptr, ok := t.(*types.Pointer); ok {
			pointer, t = true, ptr.Elem()
		}
		if named, ok := t.(*types.Named); ok {
			if pointer {
				return "(*" + named.Obj().Name() + ")." + fn.Name()
			}
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	if fn.Pkg() != nil {
		return strings.TrimPrefix(fn.FullName(), fn.Pkg().Path()+".")
	}
	return fn.Name()
}

func (e *ssaExecution) source(pos token.Pos, function string) register.Source {
	at, ok := report.SiteOf(e.finder.pass, pos)
	if !ok {
		return register.Source{}
	}
	source := register.Source{Package: e.finder.pass.Pkg.Path(), Function: function, Origin: register.Origin{Path: at.Path, Line: at.Line, Column: at.Column}}
	e.positions[source] = pos
	e.positions[executionOriginFunction(source)] = pos
	return source
}

func executionID(source register.Source) string {
	return fmt.Sprintf("%s:%s:%s:%d:%d", source.Package, source.Function, source.Origin.Path, source.Origin.Line, source.Origin.Column)
}

func (e *ssaExecution) functionSource(fn *ssa.Function) register.Source {
	if name, ok := e.names[fn.Syntax()]; ok {
		return e.source(fn.Pos(), name)
	}
	if object, ok := fn.Object().(*types.Func); ok {
		object = object.Origin()
		if object.Pkg() == e.finder.pass.Pkg {
			return e.source(object.Pos(), callableName(object))
		}
		if object.Pkg() != nil {
			return register.Source{Package: object.Pkg().Path(), Function: callableName(object)}
		}
	}
	source := e.source(fn.Pos(), fn.Name())
	if source.Package == "" {
		source.Package, source.Function = e.finder.pass.Pkg.Path(), fn.Name()
		if fn.Pkg != nil && fn.Pkg.Pkg != nil {
			source.Package = fn.Pkg.Pkg.Path()
		}
	}
	return source
}

func executionKind(t types.Type) string {
	if t == nil {
		return "other"
	}
	switch t := commonUnderlying(t).(type) {
	case *types.Signature:
		return "func"
	case *types.Pointer:
		return "ptr"
	case *types.Slice:
		return "slice"
	case *types.Array:
		return "array"
	case *types.Map:
		return "map"
	case *types.Chan:
		return "chan"
	case *types.Struct:
		return "struct"
	case *types.Interface:
		return "interface"
	case *types.Tuple:
		return "tuple"
	case *types.Basic:
		if t.Info()&types.IsBoolean != 0 {
			return "bool"
		}
		if t.Info()&types.IsInteger != 0 {
			return "int"
		}
		if t.Info()&types.IsString != 0 {
			return "string"
		}
	}
	return "other"
}

func (e *ssaExecution) integerType(t types.Type) (int, bool) {
	basic, ok := commonUnderlying(t).(*types.Basic)
	if !ok || basic.Info()&types.IsInteger == 0 || basic.Info()&types.IsUntyped != 0 {
		return 0, false
	}
	size := e.finder.pass.TypesSizes.Sizeof(t)
	if size <= 0 || size > 8 {
		return 0, false
	}
	return int(size * 8), basic.Info()&types.IsUnsigned != 0
}

func executionRelevantType(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch t := commonUnderlying(t).(type) {
	case *types.Signature:
		return true
	case *types.Pointer:
		return executionRelevantType(t.Elem(), seen)
	case *types.Slice:
		return executionRelevantType(t.Elem(), seen)
	case *types.Array:
		return executionRelevantType(t.Elem(), seen)
	case *types.Map:
		return executionRelevantType(t.Elem(), seen)
	case *types.Struct:
		for i := range t.NumFields() {
			if executionRelevantType(t.Field(i).Type(), seen) {
				return true
			}
		}
	}
	return false
}

func executionRelevantSignature(signature *types.Signature) bool {
	if receiver := signature.Recv(); receiver != nil && executionRelevantType(receiver.Type(), map[types.Type]bool{}) {
		return true
	}
	for _, tuple := range []*types.Tuple{signature.Params(), signature.Results()} {
		for i := range tuple.Len() {
			if executionRelevantType(tuple.At(i).Type(), map[types.Type]bool{}) {
				return true
			}
		}
	}
	return false
}

func (e *ssaExecution) retainedFunctions(program *ssa.Program) map[*ssa.Function]bool {
	retained := map[*ssa.Function]bool{}
	dependencies := map[*ssa.Function][]*ssa.Function{}
	for object := range e.finder.decls {
		function := program.FuncValue(object)
		if function == nil {
			continue
		}
		summary := e.finder.summarize(object)
		retained[function] = object.Exported() || len(summary.sites) > 0 || len(summary.entries) > 0 || executionRelevantSignature(object.Signature())
		var visit func(*ssa.Function)
		visit = func(body *ssa.Function) {
			for _, block := range body.Blocks {
				for _, instruction := range block.Instrs {
					for _, operand := range instruction.Operands(nil) {
						if operand != nil {
							if target, ok := (*operand).(*ssa.Function); ok {
								if origin := target.Origin(); origin != nil {
									target = origin
								}
								if object, ok := target.Object().(*types.Func); ok && object.Pkg() != nil && object.Pkg() != e.finder.pass.Pkg && report.InModule(object.Pkg().Path()) {
									var fact funcFact
									if e.finder.pass.ImportObjectFact(object.Origin(), &fact) && fact.Execution != nil {
										if definition := e.finder.executionImports[fact.Execution.Entry]; definition != nil && definition.Relevant {
											retained[target] = true
										}
									}
								}
								dependencies[function] = append(dependencies[function], target)
							}
						}
					}
				}
			}
			for _, nested := range body.AnonFuncs {
				visit(nested)
			}
		}
		visit(function)
	}
	for changed := true; changed; {
		changed = false
		for function, targets := range dependencies {
			if !retained[function] && slices.ContainsFunc(targets, func(target *ssa.Function) bool { return retained[target] }) {
				retained[function], changed = true, true
			}
		}
	}
	return retained
}

func executionUnreadAllocation(address ssa.Value) bool {
	seen := map[ssa.Value]bool{}
	var root func(ssa.Value) *ssa.Alloc
	root = func(value ssa.Value) *ssa.Alloc {
		switch value := value.(type) {
		case *ssa.Alloc:
			return value
		case *ssa.FieldAddr:
			return root(value.X)
		case *ssa.IndexAddr:
			return root(value.X)
		case *ssa.ChangeType:
			return root(value.X)
		}
		return nil
	}
	allocation := root(address)
	if allocation == nil {
		return false
	}
	var unread func(ssa.Value) bool
	unread = func(value ssa.Value) bool {
		if seen[value] {
			return true
		}
		seen[value] = true
		references := value.Referrers()
		if references == nil {
			return false
		}
		for _, reference := range *references {
			switch reference := reference.(type) {
			case *ssa.DebugRef:
			case *ssa.Store:
				if reference.Addr != value || reference.Val == value {
					return false
				}
			case *ssa.FieldAddr:
				if !unread(reference) {
					return false
				}
			case *ssa.IndexAddr:
				if !unread(reference) {
					return false
				}
			case *ssa.ChangeType:
				if !unread(reference) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	return unread(allocation)
}

func (e *ssaExecution) liveInstructions(fn *ssa.Function) map[ssa.Instruction]bool {
	live := map[ssa.Instruction]bool{}
	var values []ssa.Value
	keep := func(instruction ssa.Instruction) {
		if live[instruction] {
			return
		}
		live[instruction] = true
		for _, operand := range instruction.Operands(nil) {
			if operand != nil && *operand != nil {
				values = append(values, *operand)
			}
		}
	}
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			switch instruction := instruction.(type) {
			case *ssa.DebugRef:
				var object *types.Func
				switch expression := instruction.Expr.(type) {
				case *ast.SelectorExpr:
					object, _ = e.finder.pass.TypesInfo.Uses[expression.Sel].(*types.Func)
				case *ast.Ident:
					object, _ = e.finder.pass.TypesInfo.Uses[expression].(*types.Func)
				}
				if object != nil {
					object = object.Origin()
					_, native := e.finder.methods[object.FullName()]
					_, helper := e.finder.helpers[object.FullName()]
					if native || helper || len(e.finder.entriesOf(object)) > 0 {
						keep(instruction)
					}
				}
			case *ssa.Store:
				if !executionUnreadAllocation(instruction.Addr) {
					keep(instruction)
				}
			case *ssa.Call, *ssa.Go, *ssa.Defer, *ssa.RunDefers, *ssa.Return, *ssa.Panic, *ssa.If, *ssa.Jump, *ssa.MapUpdate, *ssa.Send, *ssa.Select:
				keep(instruction)
			case *ssa.UnOp:
				if instruction.Op == token.ARROW || instruction.Op == token.MUL {
					keep(instruction)
				}
			case *ssa.Index, *ssa.IndexAddr, *ssa.Slice, *ssa.TypeAssert:
				keep(instruction)
			case *ssa.BinOp:
				if instruction.Op == token.QUO || instruction.Op == token.REM {
					keep(instruction)
				}
			default:
				if _, ok := instruction.(ssa.Value); !ok {
					keep(instruction)
				}
			}
		}
	}
	for len(values) > 0 {
		value := values[len(values)-1]
		values = values[:len(values)-1]
		if instruction, ok := value.(ssa.Instruction); ok {
			keep(instruction)
		}
	}
	return live
}

func (e *ssaExecution) lowerFunction(fn *ssa.Function) string {
	if known, ok := e.lowered[fn]; ok {
		return known
	}
	if origin := fn.Origin(); origin != nil && origin != fn && origin.Syntax() != nil {
		return e.lowerFunction(origin)
	}
	source := e.functionSource(fn)
	transparent := fn.Syntax() == nil && (strings.HasPrefix(fn.Synthetic, "bound method wrapper") || strings.HasPrefix(fn.Synthetic, "wrapper ") || strings.HasPrefix(fn.Synthetic, "thunk ") || strings.HasPrefix(fn.Synthetic, "instantiation wrapper"))
	id := executionID(source)
	if transparent {
		id += ":" + fn.Name()
	}
	e.lowered[fn] = id
	if _, exists := e.functions[id]; exists {
		return id
	}
	if !transparent && fn.Object() == nil && fn.Pkg != nil && fn.Pkg.Pkg != nil && fn.Pkg.Pkg != e.finder.pass.Pkg && report.InModule(fn.Pkg.Pkg.Path()) && e.finder.importExecution(e, id) {
		return id
	}
	if object, ok := fn.Object().(*types.Func); ok && !transparent {
		object = object.Origin()
		if method, native := e.finder.methods[object.FullName()]; native {
			e.functions[id] = &executionFunction{ID: id, Source: source, Native: method.Call(), Relevant: true, Recover: -1}
			return id
		}
		if fn.Blocks == nil && object.Pkg() != nil && report.InModule(object.Pkg().Path()) {
			var fact funcFact
			if e.finder.pass.ImportObjectFact(object, &fact) && fact.Execution != nil && e.finder.importExecution(e, fact.Execution.Entry) {
				e.lowered[fn] = fact.Execution.Entry
				return fact.Execution.Entry
			}
		}
	}
	function := &executionFunction{ID: id, Source: source, External: fn.Blocks == nil, Literal: fn.Parent() != nil, Transparent: transparent, Recover: -1}
	e.functions[id] = function
	if fn.Recover != nil {
		function.Recover = fn.Recover.Index
	}
	for i := range fn.Signature.Results().Len() {
		function.Results = append(function.Results, executionKind(fn.Signature.Results().At(i).Type()))
	}
	ids := map[ssa.Value]int{}
	next := 1
	var value func(ssa.Value) int
	value = func(v ssa.Value) int {
		if v == nil {
			return 0
		}
		if id, ok := ids[v]; ok {
			return id
		}
		id := next
		next++
		ids[v] = id
		definition := executionInstruction{Value: id, Kind: executionKind(v.Type())}
		definition.Bits, definition.Unsigned = e.integerType(v.Type())
		switch v := v.(type) {
		case *ssa.Const:
			definition.Op = "constant"
			if v.Value == nil {
				definition.Text = "nil"
				definition.Known = true
			} else {
				switch v.Value.Kind() {
				case constant.Bool:
					definition.Known = true
					if constant.BoolVal(v.Value) {
						definition.Number = 1
					}
				case constant.Int:
					definition.Number, definition.Known = constant.Int64Val(v.Value)
				case constant.String:
					definition.Text = constant.StringVal(v.Value)
					definition.Known = true
				}
			}
		case *ssa.Function:
			definition.Op = "function"
			definition.Text = e.lowerFunction(v)
		case *ssa.Global:
			definition.Op = "global"
			definition.Text = v.String()
		case *ssa.Builtin:
			definition.Op = "builtin"
			definition.Text = v.Name()
		default:
			return id
		}
		function.Definitions = append(function.Definitions, definition)
		return id
	}
	for i, p := range fn.Params {
		index := i
		if fn.Signature.Recv() != nil {
			index--
		}
		function.Parameters = append(function.Parameters, executionParameter{Value: value(p), Index: index, Kind: executionKind(p.Type()), Source: e.source(p.Pos(), source.Function)})
		function.Relevant = function.Relevant || executionRelevantType(p.Type(), map[types.Type]bool{})
	}
	for _, p := range fn.FreeVars {
		function.Free = append(function.Free, value(p))
		function.Relevant = function.Relevant || executionRelevantType(p.Type(), map[types.Type]bool{})
	}
	live := e.liveInstructions(fn)
	for _, block := range fn.Blocks {
		repeated := false
		for _, candidate := range fn.Blocks {
			for _, successor := range candidate.Succs {
				if successor.Index <= candidate.Index && block.Index >= successor.Index && block.Index <= candidate.Index {
					repeated = true
				}
			}
		}
		out := executionBlock{}
		for _, p := range block.Preds {
			out.Predecessors = append(out.Predecessors, p.Index)
		}
		for _, s := range block.Succs {
			out.Successors = append(out.Successors, s.Index)
		}
		for _, instruction := range block.Instrs {
			if !live[instruction] {
				continue
			}
			op := executionInstruction{Source: e.source(instruction.Pos(), source.Function), Repeated: repeated}
			if v, ok := instruction.(ssa.Value); ok {
				op.Value = value(v)
				op.Kind = executionKind(v.Type())
				op.Bits, op.Unsigned = e.integerType(v.Type())
			}
			operands := func(values ...ssa.Value) {
				for _, v := range values {
					op.Args = append(op.Args, value(v))
				}
			}
			lowerCall := func(call *ssa.CallCommon) {
				op.Call = &executionCall{Value: value(call.Value), Origin: e.source(call.Pos(), source.Function), Request: e.requests[call.Pos()]}
				op.Call.Repeated = repeated
				function.Relevant = function.Relevant || op.Call.Request
				at := op.Call.Origin
				if at.Origin.Line > 0 {
					op.Call.At = register.Invocation{Package: at.Package, Function: at.Function, Path: at.Origin.Path, Line: at.Origin.Line, Column: at.Origin.Column, EndLine: at.Origin.Line}
				}
				for _, arg := range call.Args {
					op.Call.Arguments = append(op.Call.Arguments, value(arg))
				}
				for i := range call.Signature().Results().Len() {
					op.Call.Results = append(op.Call.Results, executionKind(call.Signature().Results().At(i).Type()))
				}
				if builtin, ok := call.Value.(*ssa.Builtin); ok {
					op.Call.Builtin = builtin.Name()
				}
				if callee := call.StaticCallee(); callee != nil {
					if object, ok := callee.Object().(*types.Func); ok {
						object = object.Origin()
						if object.Pkg() != nil && object.Pkg().Path() == recorder && object.Name() == "Raw" {
							op.Call.Raw = true
						}
						if _, ok := e.finder.helpers[object.FullName()]; ok {
							op.Call.Helper = true
						}
					}
				}
				if call.IsInvoke() {
					method := call.Method.Origin()
					op.Call.Implementations = e.finder.executionImplementations(method)
					target := register.Source{Function: callableName(method)}
					if method.Pkg() != nil {
						target.Package = method.Pkg().Path()
					}
					methodID := executionID(target)
					if _, ok := e.functions[methodID]; !ok {
						body := &executionFunction{ID: methodID, Source: target, External: true, Recover: -1}
						if native, ok := e.finder.methods[method.FullName()]; ok {
							body.Native = native.Call()
							body.Relevant = true
						}
						e.functions[methodID] = body
					}
					if _, ok := e.finder.helpers[method.FullName()]; ok {
						op.Call.Helper = true
					}
					definition := executionInstruction{Value: next, Op: "function", Kind: "func", Text: methodID}
					next++
					function.Definitions = append(function.Definitions, definition)
					op.Call.Value = definition.Value
					op.Call.Arguments = append([]int{value(call.Value)}, op.Call.Arguments...)
				}
			}
			switch instruction := instruction.(type) {
			case *ssa.Phi:
				op.Op = "phi"
				operands(instruction.Edges...)
			case *ssa.Alloc:
				op.Op = "alloc"
				if pointer, ok := instruction.Type().Underlying().(*types.Pointer); ok {
					op.Text = executionKind(pointer.Elem())
					if array, ok := pointer.Elem().Underlying().(*types.Array); ok {
						op.Length = int(array.Len())
					}
				}
			case *ssa.MakeClosure:
				op.Op = "closure"
				target := instruction.Fn.(*ssa.Function)
				op.Text = e.lowerFunction(target)
				op.Source = e.source(instruction.Pos(), source.Function)
				if object, ok := target.Object().(*types.Func); ok && target.Synthetic != "" && target.Syntax() == nil {
					object = object.Origin()
					if _, native := e.finder.methods[object.FullName()]; native || len(e.finder.entriesOf(object)) > 0 {
						op.Known = true
					}
					if _, helper := e.finder.helpers[object.FullName()]; helper {
						op.Known = true
					}
				}
				operands(instruction.Bindings...)
				function.Relevant = true
			case *ssa.Call:
				op.Op = "call"
				lowerCall(&instruction.Call)
			case *ssa.Go:
				op.Op = "go"
				lowerCall(&instruction.Call)
				function.Relevant = true
			case *ssa.Defer:
				op.Op = "defer"
				lowerCall(&instruction.Call)
				function.Relevant = true
			case *ssa.RunDefers:
				op.Op = "rundefers"
			case *ssa.Return:
				op.Op = "return"
				operands(instruction.Results...)
			case *ssa.Panic:
				op.Op = "panic"
				operands(instruction.X)
			case *ssa.If:
				op.Op = "if"
				operands(instruction.Cond)
			case *ssa.Jump:
				op.Op = "jump"
			case *ssa.Store:
				op.Op = "store"
				operands(instruction.Addr, instruction.Val)
			case *ssa.UnOp:
				op.Op = "unary"
				op.Text = instruction.Op.String()
				operands(instruction.X)
				if instruction.CommaOk {
					op.Index = 1
				}
			case *ssa.BinOp:
				op.Op = "binary"
				op.Text = instruction.Op.String()
				operands(instruction.X, instruction.Y)
			case *ssa.FieldAddr:
				op.Op = "fieldaddr"
				op.Index = instruction.Field
				operands(instruction.X)
			case *ssa.IndexAddr:
				op.Op = "indexaddr"
				operands(instruction.X, instruction.Index)
			case *ssa.Field:
				op.Op = "field"
				op.Index = instruction.Field
				operands(instruction.X)
			case *ssa.Index:
				op.Op = "index"
				operands(instruction.X, instruction.Index)
			case *ssa.Extract:
				op.Op = "extract"
				op.Index = instruction.Index
				operands(instruction.Tuple)
			case *ssa.ChangeType:
				op.Op = "copy"
				operands(instruction.X)
			case *ssa.Convert:
				op.Op = "convert"
				operands(instruction.X)
			case *ssa.MultiConvert:
				op.Op = "convert"
				operands(instruction.X)
			case *ssa.ChangeInterface:
				op.Op = "copy"
				operands(instruction.X)
			case *ssa.MakeInterface:
				op.Op = "interface"
				op.Text = types.TypeString(instruction.X.Type(), func(p *types.Package) string { return p.Path() })
				operands(instruction.X)
			case *ssa.TypeAssert:
				op.Op = "assert"
				op.Text = types.TypeString(instruction.AssertedType, func(p *types.Package) string { return p.Path() })
				if _, ok := instruction.AssertedType.Underlying().(*types.Interface); ok {
					op.Known = true
					for _, candidate := range e.finder.pass.TypesInfo.Types {
						if candidate.Type == nil {
							continue
						}
						if _, abstract := candidate.Type.Underlying().(*types.Interface); abstract || !types.AssignableTo(candidate.Type, instruction.AssertedType) {
							continue
						}
						op.Types = append(op.Types, types.TypeString(candidate.Type, func(p *types.Package) string { return p.Path() }))
					}
					op.Types = executionUnique(op.Types)
					slices.Sort(op.Types)
				}
				if instruction.CommaOk {
					op.Index = 1
				}
				operands(instruction.X)
			case *ssa.Slice:
				op.Op = "slice"
				operands(instruction.X, instruction.Low, instruction.High, instruction.Max)
			case *ssa.MakeSlice:
				op.Op = "makeslice"
				operands(instruction.Len, instruction.Cap)
			case *ssa.MakeMap:
				op.Op = "makemap"
			case *ssa.MapUpdate:
				op.Op = "mapstore"
				operands(instruction.Map, instruction.Key, instruction.Value)
			case *ssa.Lookup:
				op.Op = "lookup"
				operands(instruction.X, instruction.Index)
				if instruction.CommaOk {
					op.Index = 1
				}
			case *ssa.MakeChan:
				op.Op = "makechan"
				operands(instruction.Size)
			case *ssa.Select:
				op.Op = "select"
				if instruction.Blocking {
					op.Index = 1
				}
				for _, state := range instruction.States {
					operands(state.Chan, state.Send)
					if state.Dir == types.RecvOnly {
						op.Text += "r"
					} else {
						op.Text += "s"
					}
				}
			case *ssa.Send:
				op.Op = "send"
				operands(instruction.Chan, instruction.X)
			case *ssa.Range:
				op.Op = "range"
				operands(instruction.X)
			case *ssa.Next:
				op.Op = "next"
				operands(instruction.Iter)
			case *ssa.DebugRef:
				op.Op = "debug"
				operands(instruction.X)
				if selector, ok := instruction.Expr.(*ast.SelectorExpr); ok {
					if object, ok := e.finder.pass.TypesInfo.Uses[selector.Sel].(*types.Func); ok {
						object = object.Origin()
						if _, native := e.finder.methods[object.FullName()]; native || len(e.finder.entriesOf(object)) > 0 {
							op.Op = "origin"
							op.Source = e.source(selector.Sel.Pos(), source.Function)
						} else if _, helper := e.finder.helpers[object.FullName()]; helper {
							op.Op = "origin"
							op.Source = e.source(selector.Sel.Pos(), source.Function)
						}
					}
				} else if ident, ok := instruction.Expr.(*ast.Ident); ok {
					if object, ok := e.finder.pass.TypesInfo.Uses[ident].(*types.Func); ok {
						object = object.Origin()
						if len(e.finder.entriesOf(object)) > 0 {
							op.Op = "origin"
							op.Source = e.source(ident.Pos(), source.Function)
						} else if _, helper := e.finder.helpers[object.FullName()]; helper {
							op.Op = "origin"
							op.Source = e.source(ident.Pos(), source.Function)
						}
					}
				}
			default:
				op.Op = "unknown"
				for _, operand := range instruction.Operands(nil) {
					if operand != nil {
						operands(*operand)
					}
				}
			}
			out.Instructions = append(out.Instructions, op)
		}
		function.Blocks = append(function.Blocks, out)
	}
	for _, result := range function.Results {
		function.Relevant = function.Relevant || result == "func"
	}
	return id
}

func executionPureInstruction(op executionInstruction) bool {
	switch op.Op {
	case "alloc", "closure", "copy", "convert", "interface", "field", "extract", "makemap", "makechan", "phi", "debug":
		return true
	case "binary":
		return op.Text != "/" && op.Text != "%"
	case "assert":
		return op.Index == 1
	case "unary":
		return op.Text != "<-" && op.Text != "*"
	}
	return false
}

func executionSlice(function *executionFunction) {
	definitions := map[int]executionInstruction{}
	for _, definition := range function.Definitions {
		definitions[definition.Value] = definition
	}
	var pending []int
	add := func(op executionInstruction) {
		pending = append(pending, op.Args...)
		if op.Call != nil {
			pending = append(pending, op.Call.Value)
			pending = append(pending, op.Call.Arguments...)
		}
	}
	for _, block := range function.Blocks {
		for _, op := range block.Instructions {
			if op.Value != 0 {
				definitions[op.Value] = op
			}
			if !executionPureInstruction(op) {
				if op.Value != 0 {
					pending = append(pending, op.Value)
				}
				add(op)
			}
		}
	}
	needed := map[int]bool{}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if id == 0 || needed[id] {
			continue
		}
		needed[id] = true
		add(definitions[id])
	}
	function.Definitions = slices.DeleteFunc(function.Definitions, func(op executionInstruction) bool {
		return !needed[op.Value]
	})
	for i := range function.Blocks {
		function.Blocks[i].Instructions = slices.DeleteFunc(function.Blocks[i].Instructions, func(op executionInstruction) bool {
			return executionPureInstruction(op) && !needed[op.Value]
		})
	}
}

func executionReduceControl(function *executionFunction) {
	for changed := true; changed; {
		changed = false
		for index := range function.Blocks {
			block := &function.Blocks[index]
			for i, successor := range block.Successors {
				if successor <= index || successor == function.Recover {
					continue
				}
				next := function.Blocks[successor]
				if len(next.Instructions) != 1 || next.Instructions[0].Op != "jump" || len(next.Successors) != 1 || next.Successors[0] <= successor {
					continue
				}
				target := next.Successors[0]
				if slices.ContainsFunc(function.Blocks[target].Instructions, func(op executionInstruction) bool { return op.Op == "phi" }) {
					continue
				}
				block.Successors[i] = target
				changed = true
			}
			if len(block.Successors) == 2 && block.Successors[0] == block.Successors[1] && len(block.Instructions) > 0 {
				last := &block.Instructions[len(block.Instructions)-1]
				if last.Op == "if" {
					*last = executionInstruction{Op: "jump"}
					block.Successors = block.Successors[:1]
					changed = true
				}
			}
		}
		if changed {
			executionSlice(function)
		}
	}
	if len(function.Blocks) == 0 {
		return
	}
	reachable := map[int]bool{}
	pending := []int{0}
	if function.Recover >= 0 {
		pending = append(pending, function.Recover)
	}
	for len(pending) > 0 {
		index := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if reachable[index] {
			continue
		}
		reachable[index] = true
		pending = append(pending, function.Blocks[index].Successors...)
	}
	indices := map[int]int{}
	for index := range function.Blocks {
		if reachable[index] {
			indices[index] = len(indices)
		}
	}
	var blocks []executionBlock
	for index, block := range function.Blocks {
		if !reachable[index] {
			continue
		}
		var predecessors []int
		var incoming []int
		for i, predecessor := range block.Predecessors {
			if reachable[predecessor] && slices.Contains(function.Blocks[predecessor].Successors, index) {
				predecessors = append(predecessors, indices[predecessor])
				incoming = append(incoming, i)
			}
		}
		for i := range block.Instructions {
			if op := &block.Instructions[i]; op.Op == "phi" {
				var args []int
				for _, predecessor := range incoming {
					args = append(args, op.Args[predecessor])
				}
				op.Args = args
			}
		}
		for predecessor := range function.Blocks {
			if reachable[predecessor] && slices.Contains(function.Blocks[predecessor].Successors, index) && !slices.Contains(predecessors, indices[predecessor]) {
				predecessors = append(predecessors, indices[predecessor])
			}
		}
		block.Predecessors = predecessors
		block.Successors = slices.Clone(block.Successors)
		for i, successor := range block.Successors {
			block.Successors[i] = indices[successor]
		}
		blocks = append(blocks, block)
	}
	function.Blocks = blocks
	if function.Recover >= 0 {
		function.Recover = indices[function.Recover]
	}
	executionSlice(function)
}

func (e *ssaExecution) reduce() {
	for _, id := range slices.Sorted(maps.Keys(e.functions)) {
		function := e.functions[id]
		executionSlice(function)
		executionReduceControl(function)
		if !function.External && function.Native == "" && len(function.Results) == 0 && function.Recover < 0 && len(function.Blocks) > 0 {
			identity := true
			for index, block := range function.Blocks {
				for _, successor := range block.Successors {
					identity = identity && successor > index
				}
				for _, op := range block.Instructions {
					identity = identity && (executionPureInstruction(op) || op.Op == "if" || op.Op == "jump" || op.Op == "return")
				}
			}
			if identity {
				function.Identity = true
				function.Definitions = nil
				function.Blocks = nil
			}
		}
		for i := range function.Blocks {
			for j := range function.Blocks[i].Instructions {
				op := &function.Blocks[i].Instructions[j]
				if op.Kind != "bool" && op.Op != "origin" && op.Op != "return" && op.Op != "store" && !(op.Op == "closure" && op.Known) {
					op.Source = register.Source{}
				}
			}
		}
	}
	seen := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		function := e.functions[id]
		if function == nil {
			return
		}
		for _, definition := range function.Definitions {
			if definition.Op == "function" {
				visit(definition.Text)
			}
		}
		for _, block := range function.Blocks {
			for _, op := range block.Instructions {
				if op.Op == "closure" {
					visit(op.Text)
				}
			}
		}
	}
	for _, id := range e.objects {
		visit(id)
	}
	for function, id := range e.lowered {
		if function.Name() == "init" && function.Parent() == nil {
			visit(id)
		}
	}
	for id := range e.functions {
		if !seen[id] {
			delete(e.functions, id)
		}
	}
}

func (e *ssaExecution) fact(id string) *executionFact {
	if e.functions[id] == nil {
		return nil
	}
	return &executionFact{Entry: id}
}

func (f *finder) runtimeLocations(files []*ast.File) map[token.Pos][]register.Location {
	e := f.executionFor(files)
	e.solve()
	f.callContexts = e.calls
	return e.locations
}
