package program

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// Leave is how the value of a LeavesError site leaves its function.
type Leave uint8

const (
	// LeavesBySend is a send on a channel, whatever the channel: another goroutine, the caller's
	// among them, can receive it.
	LeavesBySend Leave = iota + 1
	// LeavesByPanic is a panic, which unwinds into the caller.
	LeavesByPanic
)

func (l Leave) String() string {
	switch l {
	case LeavesBySend:
		return "send"
	case LeavesByPanic:
		return "panic"
	}
	return "an unknown way"
}

// Leaving is what a LeavesError site of the package says: "<how> <type>", then " <target>" where it
// has one, the channel a send is on ("send error api.treeStore.errs", "panic error").
func (p *Package) Leaving(site CensusSite) string {
	text := site.Leaves.String() + " " + p.Strings[site.Type]
	if target := p.Strings[site.Name]; target != "" {
		text += " " + target
	}
	return text
}

// errorType is the predeclared error, which HoldsError asks whether a type takes.
var errorType = types.Universe.Lookup("error").Type()

// HoldsError reports whether the type checker shows that a value of type t can hold an error: an
// error is assignable to t (error, any, an interface whose methods are Error's alone); t
// implements error, so its value is one; t is CodePackage's Code, which a refusal's code is; t is
// a type parameter whose constraint admits one of those; or t holds one in a struct field, an
// element, a map's key, a pointer's target, a func's parameters or results, or a chan's element.
// No other interface holds one: a value of it takes an error only through an assertion or a
// conversion of an error-typed value, which is a use of its own.
func HoldsError(t types.Type) bool {
	return holdsError(t, map[types.Type]bool{})
}

func holdsError(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil && objectName(named.Obj()) == CodePackage+".Code" {
		return true
	}
	if parameter, ok := t.(*types.TypeParam); ok {
		return admitsError(parameter, seen)
	}
	if types.AssignableTo(errorType, t) || types.Implements(t, errorInterface) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holdsError(u.Elem(), seen)
	case *types.Slice:
		return holdsError(u.Elem(), seen)
	case *types.Array:
		return holdsError(u.Elem(), seen)
	case *types.Chan:
		return holdsError(u.Elem(), seen)
	case *types.Map:
		return holdsError(u.Key(), seen) || holdsError(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if holdsError(field.Type(), seen) {
				return true
			}
		}
	case *types.Signature:
		for _, tuple := range []*types.Tuple{u.Params(), u.Results()} {
			for each := range tuple.Variables() {
				if holdsError(each.Type(), seen) {
					return true
				}
			}
		}
	}
	return false
}

// admitsError reports whether parameter's constraint admits a type that holds an error: error
// satisfies it, or one of the types its terms name holds one.
func admitsError(parameter *types.TypeParam, seen map[types.Type]bool) bool {
	constraint, ok := parameter.Constraint().Underlying().(*types.Interface)
	if !ok {
		return false
	}
	if types.Satisfies(errorType, constraint) {
		return true
	}
	for index := range constraint.NumEmbeddeds() {
		switch embedded := constraint.EmbeddedType(index).(type) {
		case *types.Union:
			for term := range embedded.Len() {
				if holdsError(embedded.Term(term).Type(), seen) {
					return true
				}
			}
		default:
			if holdsError(embedded, seen) {
				return true
			}
		}
	}
	return false
}

// leaveSite is a LeavesError site before record names it in Strings.
type leaveSite struct {
	at          Pos
	leaves      Leave
	typ, target string
}

// readLeaves reads each LeavesError site of n's own body: a send and a panic of a value whose type
// can hold an error.
func (b *builder) readLeaves(n *node) {
	info := b.pass.TypesInfo
	add := func(at token.Pos, leaves Leave, t types.Type, target string) {
		n.leaves = append(n.leaves, leaveSite{at: b.pos(at), leaves: leaves, typ: typeText(t), target: target})
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SendStmt:
			if value := info.TypeOf(x.Value); value != nil && HoldsError(value) {
				add(x.Pos(), LeavesBySend, value, b.leaveTarget(x.Chan))
			}
		}
		return true
	})
	for _, c := range n.calls {
		ident, ok := withoutInstance(c.expr.Fun).(*ast.Ident)
		if !ok || len(c.expr.Args) != 1 {
			continue
		}
		if builtin, ok := info.Uses[ident].(*types.Builtin); !ok || builtin.Name() != "panic" {
			continue
		}
		if value := info.TypeOf(c.expr.Args[0]); value != nil && HoldsError(value) {
			add(c.expr.Pos(), LeavesByPanic, value, "")
		}
	}
}

// recordLeaves writes n's LeavesError sites beside census, its other census sites, in the order
// of the body's source.
func (b *builder) recordLeaves(n *node, census []CensusSite) []CensusSite {
	if len(n.leaves) == 0 {
		return census
	}
	for _, site := range n.leaves {
		census = append(census, CensusSite{At: site.at, Kind: LeavesError, Name: b.str(site.target), Leaves: site.leaves, Type: b.str(site.typ)})
	}
	slices.SortStableFunc(census, func(x, y CensusSite) int {
		return cmp.Or(cmp.Compare(x.At.Line, y.At.Line), cmp.Compare(x.At.Column, y.At.Column))
	})
	return census
}

// leaveTarget names the channel a send is on: a package-level variable by its package's name and
// its own, a local by its name, a field by its key (fieldNames), an element by what holds it and
// its index where that is a constant, as the source writes the constant's value, a pointee by what
// holds it, and any other expression as the source writes it.
func (b *builder) leaveTarget(target ast.Expr) string {
	info := b.pass.TypesInfo
	switch x := ast.Unparen(target).(type) {
	case *ast.Ident:
		if variable, ok := info.ObjectOf(x).(*types.Var); ok {
			if packageLevel(variable) {
				return variable.Pkg().Name() + "." + variable.Name()
			}
			return "local " + variable.Name()
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[x]; ok && selection.Kind() == types.FieldVal {
			field := selection.Obj().(*types.Var).Origin()
			if name, ok := b.keyer.fieldNames(field.Pkg())[field]; ok {
				return field.Pkg().Name() + "." + name
			}
			return "field " + field.Name()
		}
		if variable, ok := info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
			return variable.Pkg().Name() + "." + variable.Name()
		}
	case *ast.IndexExpr:
		if index := info.Types[x.Index].Value; index != nil {
			return "element " + index.ExactString() + " of " + b.leaveTarget(x.X)
		}
		return "element of " + b.leaveTarget(x.X)
	case *ast.StarExpr:
		return "pointee of " + b.leaveTarget(x.X)
	}
	return types.ExprString(target)
}

// typeText is t with each package named by its name.
func typeText(t types.Type) string {
	return types.TypeString(t, func(pkg *types.Package) string { return pkg.Name() })
}
