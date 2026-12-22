package program

import (
	"go/ast"
	"go/constant"
	"go/types"
	"maps"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Where a call's result comes from as the sink reads it: a wrap of errors followed to what it
// wraps, a call outside the module read by its form (outside) or by the function it calls back
// (callbackErrors, hookErrors), and the arguments through which such a call can run code of the
// module (passed, Inert).

// result is where result index of c, a call of the body, comes from. A wrap of errors is followed
// to what it wraps: fmt.Errorf to its %w operands, and errors.Join to each operand; an error of a
// call outside the module is ReadOutside where its form may carry no mapped error (outside), and
// the error of the function it calls back where callbackErrors names it (callback); a call through
// a func value is followed through that value (ReadFuncCall).
func (s *Sink) result(c *ast.CallExpr, index int, as valueKind, seen map[*types.Var]bool) Origin {
	fn := calledFunc(s.info, c)
	if fn == nil {
		if value := s.info.Types[c.Fun]; as != readsStatus && value.IsValue() && !value.IsBuiltin() {
			if _, isFunc := value.Type.Underlying().(*types.Signature); isFunc {
				return Origin{Kind: ReadFuncCall, Result: index, Call: c, Name: s.unreadOf(c).Name, Of: s.FuncOrigins(c.Fun)}
			}
		}
		return s.unreadOf(c)
	}
	if fn.Pkg() == nil {
		return s.unreadOf(c)
	}
	sig := fn.Signature()
	switch as {
	case readsError:
		if collected, ok := s.collected(c, fn); ok {
			return collected
		}
		if at, ok := callbackErrors[fn.FullName()]; ok && at < len(c.Args) {
			return s.callback(c, at)
		}
		if hooks, ok := hookErrors[fn.FullName()]; ok {
			origins := []Origin{s.unreadOf(c)}
			for hook := range hooks {
				origins = append(origins, Origin{Kind: ReadHook, Value: hook, Call: c})
			}
			return either(origins)
		}
		if read, ok := guardedReads[fn.FullName()]; ok {
			return s.guardedRead(c, fn, read, index)
		}
		if row, ok := s.oneRow(c, fn, index); ok {
			return row
		}
		if s.databaseError(c, fn) {
			return Origin{Kind: ReadDatabase}
		}
		if wrapped, ok := s.wrapped(c, fn); ok {
			var origins []Origin
			for _, operand := range wrapped {
				origins = append(origins, s.values(operand, as, seen)...)
			}
			if len(origins) == 0 {
				return Origin{Kind: ReadUnread}
			}
			return either(origins)
		}
		if outside, ok := s.outside(c, fn); ok {
			return outside
		}
	case readsStatus:
		if sig.Recv() != nil && isCode(sig.Recv().Type()) && sig.Params().Len() == 0 {
			if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
				return Origin{Kind: ReadCodeStatus, Of: []Origin{either(s.values(selector.X, readsCode, maps.Clone(seen)))}}
			}
		}
		code, status := Origin{Kind: ReadNone}, Origin{Kind: ReadNone}
		for _, argument := range c.Args {
			switch t := s.info.TypeOf(argument); {
			case code.Kind == ReadNone && isCode(t):
				code = either(s.values(argument, readsCode, maps.Clone(seen)))
			case status.Kind == ReadNone && types.Identical(t, types.Typ[types.Int]):
				status = either(s.values(argument, readsStatus, maps.Clone(seen)))
			}
		}
		return Origin{Kind: ReadResult, Value: index, Name: guardName(fn), Call: c, Of: []Origin{code, status}}
	}
	if !report.InModule(fn.Pkg().Path()) {
		if as == readsFunc {
			return Origin{Kind: ReadOutside, Name: guardName(fn), Call: c, Result: index, Of: s.passed(c, seen)}
		}
		return s.unreadOf(c)
	}
	if sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
		key := s.moduleInterface(c)
		if key == "" {
			return s.unreadOf(c)
		}
		return Origin{Kind: ReadResult, Value: index, Call: c, Name: InterfaceResult + key, Of: []Origin{s.unreadOf(c)}}
	}
	return Origin{Kind: ReadResult, Value: index, Call: c}
}

// passed is each argument of c, a call that runs a function outside the module, whose value can
// run code of the module (ReadArgument): one of a func type, read as a func value (a spread
// slice's elements, Elements marked), and one of an interface type or of a named type of the
// module with methods (a spread slice's by its elements' type).
func (s *Sink) passed(c *ast.CallExpr, seen map[*types.Var]bool) []Origin {
	var origins []Origin
	for index, argument := range c.Args {
		t := s.info.TypeOf(argument)
		spread := c.Ellipsis.IsValid() && index == len(c.Args)-1
		if slice, ok := t.Underlying().(*types.Slice); ok && spread {
			t = slice.Elem()
		}
		switch _, isFunc := t.Underlying().(*types.Signature); {
		case isFunc && spread:
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Elements: true, Of: s.elements(argument, maps.Clone(seen))})
		case isFunc:
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Of: s.values(argument, readsFunc, maps.Clone(seen))})
		case types.IsInterface(t) || ModuleMethods(t):
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Elements: spread})
		}
	}
	return origins
}

// Passed is each argument of c, a call through a func value of the body that can run a function
// outside the module, whose value can run code of the module (passed, Call.Arguments).
func (s *Sink) Passed(c *ast.CallExpr) []Origin {
	return s.passed(c, map[*types.Var]bool{})
}

// ModuleMethods reports whether t, or the type it points to, is a named type of the module that is
// no interface and has a method.
func ModuleMethods(t types.Type) bool {
	if moduleTypeKey(t) == "" {
		return false
	}
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	return types.NewMethodSet(types.NewPointer(t)).Len() > 0
}

// moduleInterface is the interface c, a call of an interface method, calls it through, as
// types.TypeString writes it, where that is a named interface of the module with no type
// arguments; "" for any other.
func (s *Sink) moduleInterface(c *ast.CallExpr) string {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	return ModuleInterface(s.info.TypeOf(selector.X))
}

// ModuleInterface is t as types.TypeString writes it, where t is a named interface of the module
// with no type arguments; "" for any other type.
func ModuleInterface(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || !types.IsInterface(named) || named.TypeArgs().Len() > 0 || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return ""
	}
	return types.TypeString(named, nil)
}

// outside is the error of c, a call of fn outside the module, as ReadOutside: a package-level
// function, a method of a package-level variable of a package outside the module, or
// context.Context's Err; ok is false for any other call.
func (s *Sink) outside(c *ast.CallExpr, fn *types.Func) (Origin, bool) {
	if report.InModule(fn.Pkg().Path()) {
		return Origin{}, false
	}
	name := fn.Pkg().Path() + "." + fn.Name()
	inert := true
	recv := fn.Signature().Recv()
	switch {
	case recv == nil:
	case name == "context.Err" && namedName(recv.Type()) == "context.Context":
		return Origin{Kind: ReadOutside, Name: "context.Context.Err", Value: 1}, true
	default:
		selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if !ok {
			return Origin{}, false
		}
		variable := s.objectVar(selector.X)
		if variable == nil || !packageLevel(variable) || report.InModule(variable.Pkg().Path()) {
			return Origin{}, false
		}
		name = objectName(variable) + "." + fn.Name()
		inert = Inert(variable.Type())
	}
	switch name {
	case "fmt.Errorf":
		wraps, ok := wrapOperands(s.info, c)
		inert = ok && len(wraps) == 0
	case "errors.New":
	default:
		for _, argument := range c.Args {
			inert = inert && Inert(s.info.TypeOf(argument))
		}
	}
	if inert {
		return Origin{Kind: ReadOutside, Name: name, Value: 1}, true
	}
	return Origin{Kind: ReadOutside, Name: name}, true
}

// Inert reports whether no value of t can reach code of the module: followed through pointers,
// fields, elements, map keys and values and type arguments, it holds no func type, no interface
// type and no type the module declares with a method, of its own or promoted, on it or its pointer,
// that returns an error. A type outside the module that holds none of those runs no code of the
// module, whatever its methods.
func Inert(t types.Type) bool {
	return inert(t, map[types.Type]bool{})
}

func inert(t types.Type, seen map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	if seen[t] {
		return true
	}
	seen[t] = true
	if named, ok := t.(*types.Named); ok {
		if named.Obj().Pkg() != nil && report.InModule(named.Obj().Pkg().Path()) && returnsError(named) {
			return false
		}
		for argument := range named.TypeArgs().Types() {
			if !inert(argument, seen) {
				return false
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return true
	case *types.Pointer:
		return inert(u.Elem(), seen)
	case *types.Slice:
		return inert(u.Elem(), seen)
	case *types.Array:
		return inert(u.Elem(), seen)
	case *types.Chan:
		return inert(u.Elem(), seen)
	case *types.Map:
		return inert(u.Key(), seen) && inert(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if !inert(field.Type(), seen) {
				return false
			}
		}
		return true
	}
	return false
}

// returnsError reports whether a method of named or of its pointer, its own or promoted, returns
// an error.
func returnsError(named *types.Named) bool {
	for _, each := range []types.Type{named, types.NewPointer(named)} {
		set := types.NewMethodSet(each)
		for selection := range set.Methods() {
			for result := range selection.Type().(*types.Signature).Results().Variables() {
				if types.Identical(result.Type(), errorType) {
					return true
				}
			}
		}
	}
	return false
}

// callbackErrors are the functions outside the module whose error is the error of the function
// argument at the index they call, and none of their own (result): ygo's Doc.TransactE returns what
// fn returns, after its observers, and re-raises fn's panic (crdt/doc.go transactInternal, read at
// cybermonklabs/ygo v1.55.1-legion.26, the version go.mod's replace requires).
var callbackErrors = map[string]int{"(*github.com/reearth/ygo/crdt.Doc).TransactE": 0}

// hookErrors are the methods outside the module that run functions of the module their receiver
// holds and answer those functions' errors beside their own (ReadHook), by FullName: ygo's
// websocket.Server.Apply answers its OnInject hook's refusal wrapped in ErrInjectRefused, and the
// failure of its room's load as it stands, which its persistence adapter's LoadDoc or
// LoadDocContext and its OnLoadDocument hook make, each wrapped with %w (provider/websocket
// inject.go Apply, server.go getOrCreateRoom, loadRoom and loadRoomDoc, read at cybermonklabs/ygo
// v1.55.1-legion.26, the version go.mod's replace requires).
var hookErrors = map[string][]Hook{
	"(*github.com/reearth/ygo/provider/websocket.Server).Apply": {
		{Field: "OnInject"},
		{Field: "OnLoadDocument"},
		{Interface: "PersistenceAdapter", Method: "LoadDoc", Result: 1},
		{Interface: "PersistenceAdapterLoadContext", Method: "LoadDocContext", Result: 1},
	},
}

// Hook is one function a method of hookErrors runs: the func the receiver's struct field Field
// holds, or the method Method of each type of the closure that implements the interface Interface
// of the method's own package; its result Result is its error.
type Hook struct {
	Field, Interface, Method string
	Result                   int
}

// hooked reports whether c calls a method hookErrors names.
func hooked(info *types.Info, c *ast.CallExpr) bool {
	fn := calledFunc(info, c)
	if fn == nil {
		return false
	}
	_, ok := hookErrors[fn.FullName()]
	return ok
}

// callback is where the error of the function argument at of c, a call of a pgx collector or of
// a function callbackErrors names, passes comes from: pgx's own row-to functions scan into the
// type they are instantiated with, so their error is the database's own where that type is inert;
// any other func value is followed as ReadCallback, as a func value (FuncOrigins).
func (s *Sink) callback(c *ast.CallExpr, at int) Origin {
	argument := c.Args[at]
	unread := Origin{Kind: ReadUnread, Name: "callback " + types.ExprString(argument)}
	signature, _ := s.info.TypeOf(argument).Underlying().(*types.Signature)
	if signature == nil {
		return unread
	}
	result := -1
	for index := range signature.Results().Len() {
		if types.Identical(signature.Results().At(index).Type(), errorType) {
			result = index
		}
	}
	if result < 0 {
		return unread
	}
	if _, fn := s.FuncValue(argument); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == pgxPath {
		for index := range signature.Results().Len() {
			if index != result && !Inert(signature.Results().At(index).Type()) {
				return unread
			}
		}
		return Origin{Kind: ReadDatabase}
	}
	return Origin{Kind: ReadCallback, Value: at, Result: result, Call: c}
}

// wrapped is each operand c, a call of fn, wraps where fn wraps errors: fmt.Errorf's %w operands
// (wrapOperands), and errors.Join's operands. ok is false for any other function, for a format
// wrapOperands does not read, holds no %w or holds one with no argument left, and for errors.Join
// given a slice.
func (s *Sink) wrapped(c *ast.CallExpr, fn *types.Func) ([]ast.Expr, bool) {
	switch {
	case fn.Pkg().Path() == "errors" && fn.Name() == "Join" && fn.Signature().Recv() == nil:
		if c.Ellipsis.IsValid() {
			return nil, false
		}
		return c.Args, true
	case fn.Pkg().Path() == "fmt" && fn.Name() == "Errorf":
		wraps, ok := wrapOperands(s.info, c)
		if !ok {
			return nil, false
		}
		var operands []ast.Expr
		for _, at := range wraps {
			if at+1 >= len(c.Args) {
				return nil, false
			}
			operands = append(operands, c.Args[at+1])
		}
		return operands, len(operands) > 0
	}
	return nil, false
}

// wrapOperands is the index, among the arguments after the format of c, a call of fmt.Errorf, of
// each argument a %w verb of the format takes, as fmt reads the format (sqltext.Printf); a %w
// with no argument left takes the argument count, which names none. ok is false for a format that
// is no constant, for a spread call, whose argument count is unknown, and for a format with a
// directive that does not parse (fmt's BADINDEX and NOVERB): fmt reads on past such a directive by
// the rules of its error recovery, a bad index taking no argument, and the census does not take
// those rules as what the format wraps.
func wrapOperands(info *types.Info, c *ast.CallExpr) (wraps []int, ok bool) {
	if len(c.Args) == 0 || c.Ellipsis.IsValid() {
		return nil, false
	}
	value := info.Types[c.Args[0]].Value
	if value == nil || value.Kind() != constant.String {
		return nil, false
	}
	format := constant.StringVal(value)
	reading := sqltext.NewPrintf(len(c.Args) - 1)
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			continue
		}
		verb, end, argument := reading.Directive(format, at)
		at = end - 1
		switch {
		case argument < 0 && verb != '%':
			return nil, false
		case verb == 'w':
			wraps = append(wraps, argument)
		}
	}
	return wraps, true
}
