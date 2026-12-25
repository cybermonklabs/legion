package program

import (
	"go/ast"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// RunnerKind is the kind of a shared runner (Runner): a function of another module that runs the
// function it is handed once for every caller that joins it, or that wraps a function so that it
// runs once.
type RunnerKind uint8

const (
	// GroupRunner is singleflight's Group.Do and Group.DoChan.
	GroupRunner RunnerKind = iota + 1
	// OnceRunner is sync's Once.Do.
	OnceRunner
	// OnceWrapper is sync's OnceFunc, OnceValue and OnceValues.
	OnceWrapper
	// GoRunner is sync's WaitGroup.Go, which starts the function it is handed in a goroutine, as a
	// go statement does.
	GoRunner
)

var runners = []struct {
	path, receiver, name string
	kind                 RunnerKind
}{
	{"golang.org/x/sync/singleflight", "Group", "Do", GroupRunner},
	{"golang.org/x/sync/singleflight", "Group", "DoChan", GroupRunner},
	{"sync", "Once", "Do", OnceRunner},
	{"sync", "", "OnceFunc", OnceWrapper},
	{"sync", "", "OnceValue", OnceWrapper},
	{"sync", "", "OnceValues", OnceWrapper},
	{"sync", "WaitGroup", "Go", GoRunner},
}

// Runner is the kind of shared runner fn is, by its package, the named type of its receiver and its
// name; 0 for any other function.
func Runner(fn *types.Func) RunnerKind {
	if fn == nil || fn.Pkg() == nil {
		return 0
	}
	fn = fn.Origin()
	receiver := ""
	if recv := fn.Signature().Recv(); recv != nil {
		receiver = namedObject(recv.Type())
	}
	for _, each := range runners {
		if fn.Pkg().Path() == each.path && receiver == each.receiver && fn.Name() == each.name {
			return each.kind
		}
	}
	return 0
}

func namedObject(t types.Type) string {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if named, ok := types.Unalias(t).(*types.Named); ok {
		return named.Obj().Name()
	}
	return ""
}

// CarriesContext reports whether t is a context: an *http.Request, whose Context it carries, or a
// type whose method set holds Deadline, Done, Err and Value.
func CarriesContext(t types.Type) bool {
	if t == nil {
		return false
	}
	held := t
	if pointer, ok := held.(*types.Pointer); ok {
		held = pointer.Elem()
	}
	if named, ok := held.(*types.Named); ok && named.Origin().Obj().Pkg() != nil && named.Origin().Obj().Pkg().Path() == "net/http" &&
		named.Origin().Obj().Name() == "Request" {
		return true
	}
	if _, tuple := t.(*types.Tuple); tuple {
		return false
	}
	methods := types.NewMethodSet(t)
	for _, name := range []string{"Deadline", "Done", "Err", "Value"} {
		if methods.Lookup(nil, name) == nil {
			return false
		}
	}
	return true
}

// HoldsContext reports whether t, or the struct a pointer t points to, holds a context in a field,
// or in a field of a struct value it holds.
func HoldsContext(t types.Type) bool {
	if t == nil {
		return false
	}
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	structure, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range structure.NumFields() {
		field := structure.Field(index).Type()
		if _, value := field.Underlying().(*types.Struct); CarriesContext(field) || value && HoldsContext(field) {
			return true
		}
	}
	return false
}

// Contextual reports whether t carries or holds a context.
func Contextual(t types.Type) bool {
	return CarriesContext(t) || HoldsContext(t)
}

// Work is a place a function's own body does work another request can share (WorkOf), which the
// capability census holds a method that renders or unwraps a value to doing none of.
type Work struct {
	At   Pos
	What string
}

// WorkOf is what visited, a node of a function's body, does that another request can share, or "":
// it starts a goroutine, context.AfterFunc's and sync.WaitGroup.Go's among them (a call, a method
// value or a method expression of WaitGroup.Go), calls a shared runner (Runner) or sends a
// func value on a channel, stores a context outside the function's locals or sends one on a
// channel, or hands a context to a call outside the module, and, where throughValues is set, to a
// call through a func value. Every other call of package context runs no work of the caller's, and
// a context such a call makes from none (context.Background()) is not the caller's.
func WorkOf(info *types.Info, visited ast.Node, throughValues bool) string {
	switch x := visited.(type) {
	case *ast.GoStmt:
		return "starts a goroutine"
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[x]; ok && selection.Kind() != types.FieldVal {
			if fn, _ := selection.Obj().(*types.Func); Runner(fn) == GoRunner {
				return "starts a goroutine through " + types.ExprString(x)
			}
		}
	case *ast.SendStmt:
		switch value := info.TypeOf(x.Value); {
		case signatureType(value):
			return "sends a func value on " + types.ExprString(x.Chan) + ", for whatever receives it to run"
		case Contextual(value) && !freshContext(info, x.Value):
			return "sends a context on " + types.ExprString(x.Chan) + ", outside its locals"
		}
	case *ast.AssignStmt:
		for index, target := range x.Lhs {
			if localTarget(info, target) || !Contextual(info.TypeOf(target)) && !Contextual(assignedType(info, x, index)) {
				continue
			}
			if len(x.Lhs) != len(x.Rhs) || !freshContext(info, x.Rhs[index]) {
				return "stores a context in " + types.ExprString(target) + ", outside its locals"
			}
		}
	case *ast.CallExpr:
		fn := calledFunc(info, x)
		switch kind := Runner(fn); {
		case kind == GoRunner:
			return ""
		case kind != 0:
			return "calls a shared runner, " + types.ExprString(x.Fun)
		case info.Types[x.Fun].IsType() || info.Types[x.Fun].IsBuiltin():
			return ""
		case fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context" && fn.Name() == "AfterFunc":
			return "starts a goroutine through context.AfterFunc, which runs its function once the context ends"
		case fn != nil && (fn.Pkg() == nil || fn.Pkg().Path() == "context" || report.InModule(fn.Pkg().Path())):
			return ""
		case fn == nil && !throughValues:
			return ""
		}
		for _, argument := range x.Args {
			if Contextual(info.TypeOf(argument)) && !freshContext(info, argument) {
				return "hands a context to " + types.ExprString(x.Fun) + ", a call outside the module or through a value the census does not follow"
			}
		}
	}
	return ""
}

// RowRead is how visited, a node of a function's body, reads the database's rows, or "": a call of
// a method Query, QueryRow or SendBatch that takes a context.Context first, on a type of
// DatabaseReceivers, which the capability census holds a method that renders or unwraps a value to
// making none of.
func RowRead(info *types.Info, visited ast.Node) string {
	c, ok := visited.(*ast.CallExpr)
	if !ok {
		return ""
	}
	fn := calledFunc(info, c)
	if fn == nil || !slices.Contains(readMethods, fn.Name()) {
		return ""
	}
	recv, params := fn.Signature().Recv(), fn.Signature().Params()
	if recv == nil || params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" || !slices.Contains(DatabaseReceivers, namedName(recv.Type())) {
		return ""
	}
	return "reads rows through " + types.ExprString(c.Fun)
}

func (b *builder) readWorks(n *node) {
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if _, ok := visited.(*ast.FuncLit); ok {
			return false
		}
		if what := WorkOf(b.pass.TypesInfo, visited, false); what != "" {
			n.function.Works = append(n.function.Works, Work{At: b.pos(visited.Pos()), What: what})
		}
		return true
	})
}

func freshContext(info *types.Info, value ast.Expr) bool {
	c, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := calledFunc(info, c)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "context" {
		return false
	}
	return !slices.ContainsFunc(c.Args, func(argument ast.Expr) bool {
		return Contextual(info.TypeOf(argument)) && !freshContext(info, argument)
	})
}

func localTarget(info *types.Info, target ast.Expr) bool {
	ident, ok := ast.Unparen(target).(*ast.Ident)
	if !ok {
		return false
	}
	if ident.Name == "_" {
		return true
	}
	variable, ok := info.ObjectOf(ident).(*types.Var)
	return ok && variable.Pkg() != nil && variable.Parent() != variable.Pkg().Scope() && !variable.IsField()
}

func assignedType(info *types.Info, assign *ast.AssignStmt, index int) types.Type {
	if len(assign.Lhs) == len(assign.Rhs) {
		return info.TypeOf(assign.Rhs[index])
	}
	if tuple, ok := info.TypeOf(assign.Rhs[0]).(*types.Tuple); ok && index < tuple.Len() {
		return tuple.At(index).Type()
	}
	return nil
}

func signatureType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, signature := t.Underlying().(*types.Signature)
	return signature
}
