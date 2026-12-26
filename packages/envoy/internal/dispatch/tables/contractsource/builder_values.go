package contractsource

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

type builderFragmentKind uint8

const (
	builderUnknown builderFragmentKind = iota
	builderText
	builderConcat
	builderChoice
	builderParamHole
	builderScalarHole
	builderIdentifierHole
)

// BuilderFragment is a symbolic SQL expression; choice children are alternatives, not concatenated text.
type BuilderFragment struct {
	Kind     builderFragmentKind
	Text     string
	Parts    []BuilderFragment
	Source   token.Pos
	Value    ssa.Value
	Identity string
	Unknown  []string
	Depth    int
}

const (
	builderStepLimit      = 100000
	builderDepthLimit     = 32
	builderSequenceLimit  = 256
	builderNodeLimit      = 32768
	builderTextLimit      = 1048576
	builderBranchLimit    = 128
	builderObjectLimit    = 32768
	builderWorkBytesLimit = 16777216
)

func builderValueReasons(value builderValue) []string {
	return builderNestedReasons(value, map[*builderObject]bool{}, 0)
}

func builderNestedReasons(value builderValue, seen map[*builderObject]bool, depth int) []string {
	if depth >= 128 {
		return []string{"builder aggregate depth bound exceeded"}
	}
	reasons := append([]string(nil), value.unknown...)
	if value.fragment != nil {
		reasons = append(reasons, builderReasons(*value.fragment)...)
	}
	if value.object != nil && !seen[value.object] {
		seen[value.object] = true
		reasons = append(reasons, value.object.unknown...)
		reasons = append(reasons, builderNestedReasons(value.object.text, seen, depth+1)...)
		for _, element := range value.object.elements {
			reasons = append(reasons, builderNestedReasons(element, seen, depth+1)...)
		}
		for _, element := range value.object.entries {
			reasons = append(reasons, builderNestedReasons(element, seen, depth+1)...)
		}
	}
	for _, field := range value.record {
		reasons = append(reasons, builderNestedReasons(field, seen, depth+1)...)
	}
	for _, item := range value.tuple {
		reasons = append(reasons, builderNestedReasons(item, seen, depth+1)...)
	}
	return reasons
}

type builderValue struct {
	literal  constant.Value
	fragment *BuilderFragment
	object   *builderObject
	record   map[string]builderValue
	function *builderFunction
	pointer  *builderCell
	tuple    []builderValue
	typ      types.Type
	unknown  []string
	source   token.Pos
}

type builderObject struct {
	id       int
	elements []builderValue
	entries  map[string]builderValue
	keys     []builderValue
	unknown  []string
	special  string
	text     builderValue
	done     bool
	busy     bool
}

type builderCell struct {
	value   builderValue
	unknown []string
}

type builderEnvironment struct {
	values map[types.Object]*builderCell
	parent *builderEnvironment
}

type builderFunction struct {
	pkg      *packages.Package
	typ      *ast.FuncType
	body     *ast.BlockStmt
	receiver *ast.FieldList
	closure  *builderEnvironment
}

type builderGlobal struct {
	pkg         *packages.Package
	expression  ast.Expr
	typ         types.Type
	ssa         *ssa.Global
	unsupported string
}

type builderEvaluator struct {
	a               *analyzer
	packages        []*packages.Package
	functions       map[*types.Func]*builderFunction
	declarations    map[*types.Var]builderGlobal
	globals         map[types.Object]*builderCell
	loading         map[types.Object]bool
	steps           int
	depth           int
	nodes           int
	bytes           int
	branches        int
	nextID          int
	objectCount     int
	target          *ast.CallExpr
	argument        int
	result          builderValue
	stopped         bool
	expressionDepth int
	taintedCells    map[*builderCell]bool
	cells           []*builderCell
	globalTainted   []string
	fatal           []string
	loopDepth       int
	selfAppend      *ast.CallExpr
}

func builderNamedType(typ types.Type, path, name string) bool {
	if typ == nil {
		return false
	}
	typ = types.Unalias(typ)
	if _, pointer := typ.(*types.Pointer); pointer {
		return false
	}
	named, ok := typ.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}

func (a *analyzer) builderFragments(value ssa.Value, target ssa.CallInstruction) (BuilderFragment, []string) {
	e := &builderEvaluator{
		a: a, functions: map[*types.Func]*builderFunction{}, declarations: map[*types.Var]builderGlobal{},
		globals: map[types.Object]*builderCell{}, loading: map[types.Object]bool{}, taintedCells: map[*builderCell]bool{},
	}
	pkgs, err := inventoryPackages(a.program)
	if err != nil {
		return BuilderFragment{Kind: builderUnknown}, []string{err.Error()}
	}
	e.packages = pkgs
	e.index()
	var result builderValue
	if target != nil && e.locateTarget(value, target) {
		fn := e.sourceFunction(target.Parent())
		if fn == nil {
			result = e.refuse(target.Pos(), "execution has no compiler-mapped source body")
		} else {
			env := &builderEnvironment{values: map[types.Object]*builderCell{}}
			e.bindUnknown(fn.pkg, fn.receiver, env)
			e.bindUnknown(fn.pkg, fn.typ.Params, env)
			e.bindZero(fn.pkg, fn.typ.Results, env)
			control := e.statements(fn.pkg, env, fn.body.List)
			if e.stopped && len(control.unknown) == 0 {
				result = e.result
			} else if len(control.unknown) != 0 {
				result = builderValue{unknown: control.unknown}
			} else {
				result = e.refuse(target.Pos(), "execution is not reached by the bounded source slice")
			}
		}
	} else {
		result = e.ssaValue(value, target, map[ssa.Value]bool{})
	}
	if len(e.fatal) != 0 {
		result = builderValue{unknown: sortedUnique(append(builderValueReasons(result), e.fatal...))}
	}
	fragment := e.asFragment(result, token.NoPos)
	unknown := builderReasons(fragment)
	return fragment, sortedUnique(unknown)
}

func (e *builderEvaluator) tick(pos token.Pos) builderValue {
	e.steps++
	if e.steps > builderStepLimit {
		return e.refuse(pos, "builder step bound exceeded")
	}
	return builderValue{}
}

func (e *builderEvaluator) refuse(pos token.Pos, reason string) builderValue {
	if pos.IsValid() {
		reason = e.a.program.SSA.Fset.PositionFor(pos, false).String() + ": " + reason
	}
	return builderValue{unknown: []string{reason}}
}

func (e *builderEvaluator) refuseEffect(pos token.Pos, reason string) builderValue {
	value := e.refuse(pos, reason)
	e.fatal = sortedUnique(append(e.fatal, value.unknown...))
	return value
}

func (e *builderEvaluator) identity(pos token.Pos) string {
	e.nextID++
	return fmt.Sprintf("%d:%d", pos, e.nextID)
}

func builderReasons(fragment BuilderFragment) []string {
	result := append([]string(nil), fragment.Unknown...)
	if fragment.Kind == builderUnknown && len(result) == 0 {
		result = append(result, "builder fragment is unresolved")
	}
	for _, part := range fragment.Parts {
		result = append(result, builderReasons(part)...)
	}
	return result
}

func (e *builderEvaluator) node(fragment BuilderFragment) BuilderFragment {
	e.nodes += 1 + len(fragment.Parts)
	e.bytes += len(fragment.Text)
	depth := 1
	for _, part := range fragment.Parts {
		if part.Depth >= depth {
			depth = part.Depth + 1
		}
	}
	if depth > 128 {
		return BuilderFragment{Kind: builderUnknown, Source: fragment.Source, Unknown: []string{"builder fragment depth bound exceeded"}}
	}
	fragment.Depth = depth
	if e.nodes > builderNodeLimit || e.bytes > builderWorkBytesLimit {
		return BuilderFragment{Kind: builderUnknown, Source: fragment.Source, Unknown: []string{"builder fragment size bound exceeded"}}
	}
	return fragment
}

func (e *builderEvaluator) newCell(value builderValue) *builderCell {
	cell := &builderCell{value: value, unknown: builderValueReasons(value)}
	e.cells = append(e.cells, cell)
	return cell
}

func (e *builderEvaluator) asFragment(value builderValue, pos token.Pos) BuilderFragment {
	if !pos.IsValid() {
		pos = value.source
	}
	if len(value.unknown) != 0 {
		return BuilderFragment{Kind: builderUnknown, Source: pos, Unknown: value.unknown}
	}
	if value.fragment != nil {
		return *value.fragment
	}
	if value.literal != nil && value.literal.Kind() == constant.String {
		return e.node(BuilderFragment{Kind: builderText, Text: constant.StringVal(value.literal), Source: pos})
	}
	return BuilderFragment{Kind: builderUnknown, Source: pos, Unknown: []string{"builder value is not SQL text"}}
}

func (e *builderEvaluator) text(value string, pos token.Pos) builderValue {
	e.bytes += len(value)
	if len(value) > builderTextLimit || e.bytes > builderWorkBytesLimit {
		return e.refuse(pos, "builder text bound exceeded")
	}
	return builderValue{literal: constant.MakeString(value), typ: types.Typ[types.String], source: pos}
}

func builderString(value builderValue) (string, bool) {
	if len(value.unknown) == 0 && value.literal != nil && value.literal.Kind() == constant.String {
		return constant.StringVal(value.literal), true
	}
	if len(value.unknown) == 0 && value.fragment != nil && value.fragment.Kind == builderText {
		return value.fragment.Text, true
	}
	return "", false
}

func builderInt(value builderValue) (int64, bool) {
	if len(value.unknown) != 0 || value.literal == nil || value.literal.Kind() != constant.Int {
		return 0, false
	}
	integer := constant.ToInt(value.literal)
	if integer.Kind() != constant.Int {
		return 0, false
	}
	return constant.Int64Val(integer)
}

func builderBool(value builderValue) (bool, bool) {
	if len(value.unknown) == 0 && value.literal != nil && value.literal.Kind() == constant.Bool {
		return constant.BoolVal(value.literal), true
	}
	return false, false
}

func (e *builderEvaluator) concat(left, right builderValue, pos token.Pos) builderValue {
	if unknown := append(builderValueReasons(left), builderValueReasons(right)...); len(unknown) != 0 {
		return builderValue{unknown: sortedUnique(unknown), source: pos}
	}
	if a, ok := builderString(left); ok {
		if a == "" {
			return right
		}
		if b, ok := builderString(right); ok {
			if len(a) > builderTextLimit-len(b) {
				return e.refuse(pos, "builder text bound exceeded")
			}
			return e.text(a+b, pos)
		}
	}
	if b, ok := builderString(right); ok && b == "" {
		return left
	}
	var parts []BuilderFragment
	for _, value := range []builderValue{left, right} {
		part := e.asFragment(value, pos)
		if part.Kind == builderConcat {
			parts = append(parts, part.Parts...)
		} else {
			parts = append(parts, part)
		}
	}
	fragment := e.node(BuilderFragment{Kind: builderConcat, Source: pos, Parts: parts})
	return builderValue{fragment: &fragment, typ: types.Typ[types.String]}
}

func (e *builderEvaluator) joinValue(left, right builderValue, id string, pos token.Pos) builderValue {
	unknown := append(append([]string(nil), left.unknown...), right.unknown...)
	if len(unknown) != 0 {
		return builderValue{unknown: sortedUnique(unknown), typ: left.typ}
	}
	if left.literal != nil && right.literal != nil && left.literal.Kind() == right.literal.Kind() && constant.Compare(left.literal, token.EQL, right.literal) {
		return left
	}
	if left.record != nil && right.record != nil {
		result := builderValue{record: map[string]builderValue{}, typ: left.typ}
		for name, value := range left.record {
			other, ok := right.record[name]
			if !ok {
				return e.refuse(pos, "branch record shapes differ")
			}
			result.record[name] = e.joinValue(value, other, id, pos)
		}
		if len(left.record) != len(right.record) {
			return e.refuse(pos, "branch record shapes differ")
		}
		return result
	}
	if left.object != nil || right.object != nil || left.pointer != nil || right.pointer != nil || left.function != nil || right.function != nil {
		return e.refuse(pos, "branch-dependent aggregate identity or function is unsupported")
	}
	if left.tuple != nil && right.tuple != nil && len(left.tuple) == len(right.tuple) {
		result := builderValue{tuple: make([]builderValue, len(left.tuple))}
		for index := range result.tuple {
			result.tuple[index] = e.joinValue(left.tuple[index], right.tuple[index], id, pos)
		}
		return result
	}
	leftText := left.literal != nil && left.literal.Kind() == constant.String || left.fragment != nil
	rightText := right.literal != nil && right.literal.Kind() == constant.String || right.fragment != nil
	if leftText && rightText {
		fragment := e.node(BuilderFragment{Kind: builderChoice, Source: pos, Identity: id, Parts: []BuilderFragment{e.asFragment(left, pos), e.asFragment(right, pos)}})
		return builderValue{fragment: &fragment, typ: types.Typ[types.String]}
	}
	return e.refuse(pos, "non-text branch-dependent value is unresolved")
}

func (e *builderEvaluator) ssaValue(value ssa.Value, target ssa.CallInstruction, seen map[ssa.Value]bool) builderValue {
	if value == nil || seen[value] || len(seen) >= builderDepthLimit {
		return e.refuse(token.NoPos, "recursive or missing SSA builder value")
	}
	seen[value] = true
	defer delete(seen, value)
	if literal, ok := value.(*ssa.Const); ok && literal.Value != nil {
		return builderValue{literal: literal.Value, typ: literal.Type()}
	}
	if global, ok := value.(*ssa.Global); ok {
		if object, ok := global.Object().(*types.Var); ok {
			return e.global(object, global.Pos())
		}
	}
	if load, ok := value.(*ssa.UnOp); ok && load.Op == token.MUL {
		if _, ok := load.X.(*ssa.Global); ok {
			return e.ssaValue(load.X, target, seen)
		}
	}
	if binary, ok := value.(*ssa.BinOp); ok && binary.Op == token.ADD {
		return e.concat(e.ssaValue(binary.X, target, seen), e.ssaValue(binary.Y, target, seen), binary.Pos())
	}
	if sources, known := e.a.flow.sources(value); known && len(sources) == 1 {
		switch value.(type) {
		case *ssa.ChangeType, *ssa.Convert, *ssa.ChangeInterface, *ssa.MakeInterface:
			return e.ssaValue(sources[0], target, seen)
		}
	}
	return e.refuse(value.Pos(), "SSA builder value has no bound source expression: "+value.Name())
}

func (e *builderEvaluator) locateTarget(value ssa.Value, target ssa.CallInstruction) bool {
	fn := e.sourceFunction(target.Parent())
	if fn == nil {
		return false
	}
	ast.Inspect(fn.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if ok && call.Lparen == target.Pos() {
			e.target = call
			return false
		}
		return true
	})
	if e.target == nil {
		return false
	}
	index := -1
	for i, argument := range target.Common().Args {
		if argument == value {
			index = i
			break
		}
	}
	if index < 0 {
		return false
	}
	if !target.Common().IsInvoke() && target.Common().Signature().Recv() != nil {
		if selector, ok := e.target.Fun.(*ast.SelectorExpr); ok {
			if selection := fn.pkg.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
				index--
			}
		}
	}
	if index < 0 || index >= len(e.target.Args) {
		return false
	}
	e.argument = index
	return true
}

func (e *builderEvaluator) sourceFunction(fn *ssa.Function) *builderFunction {
	if fn == nil {
		return nil
	}
	if object, ok := fn.Object().(*types.Func); ok {
		if result := e.functions[object]; result != nil {
			return result
		}
	}
	for _, pkg := range e.packages {
		for _, file := range pkg.Syntax {
			var result *builderFunction
			ast.Inspect(file, func(node ast.Node) bool {
				if literal, ok := node.(*ast.FuncLit); ok && literal.Type.Func == fn.Pos() {
					result = &builderFunction{pkg: pkg, typ: literal.Type, body: literal.Body}
					return false
				}
				return result == nil
			})
			if result != nil {
				return result
			}
		}
	}
	return nil
}

func builderKey(value builderValue) (string, bool) {
	if len(value.unknown) != 0 || value.literal == nil {
		return "", false
	}
	return strconv.Itoa(int(value.literal.Kind())) + ":" + value.literal.ExactString(), true
}
