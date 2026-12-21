package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// SentText is the text of a statement a body sends whose SQL is no constant, at the statement's
// call: an Exec, a Query or a QueryRow that takes a context and its SQL, or a pgx batch's Queue.
type SentText struct {
	At   Pos
	Text Text
}

// ConstantTexts is each text expression may hold where every value it takes is a constant: a
// constant expression; a local of the body whose every store is such a value, or the empty text
// where its declaration gives none; or a call of a function of the package, whose body ReadBodies
// answers, each of whose returns lists such a value. ok is false for any other value: a
// parameter, a field, a package-level variable, a + of a value built at run time, a call through
// an interface or a func value, a call's result a local takes, and a local the body stores as Sink
// cannot follow (an increment, an assignment that computes, an address taken, a store in a
// function literal).
func (s *Sink) ConstantTexts(expression ast.Expr) (texts []string, ok bool) {
	held := map[string]bool{}
	if !s.constantTexts(expression, held, map[*types.Var]bool{}, map[*types.Func]bool{}) {
		return nil, false
	}
	return slices.Sorted(maps.Keys(held)), true
}

func (s *Sink) constantTexts(expression ast.Expr, texts map[string]bool, seen map[*types.Var]bool, entered map[*types.Func]bool) bool {
	if value := s.info.Types[expression].Value; value != nil {
		if value.Kind() != constant.String {
			return false
		}
		texts[constant.StringVal(value)] = true
		return true
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok || packageLevel(variable) || variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End() {
			return false
		}
		if seen[variable] {
			return true
		}
		seen[variable] = true
		held := s.assignmentsOf(variable)
		if held.unread {
			return false
		}
		for _, each := range held.values {
			switch {
			case each.zero:
				texts[""] = true
			case each.value != nil:
				if !s.constantTexts(each.value, texts, seen, entered) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case *ast.CallExpr:
		return s.returnedTexts(x, texts, entered)
	}
	return false
}

// returnedTexts adds to texts each text c, a call of a function of the package with one string
// result, answers, where each of its returns lists a value ConstantTexts reads.
func (s *Sink) returnedTexts(c *ast.CallExpr, texts map[string]bool, entered map[*types.Func]bool) bool {
	fn := calledFunc(s.info, c)
	if fn == nil || s.bodies == nil || entered[fn] {
		return false
	}
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return false
	}
	results := fn.Signature().Results()
	body := s.bodies(fn)
	if body == nil || results.Len() != 1 || !isString(results.At(0).Type()) {
		return false
	}
	entered[fn] = true
	defer delete(entered, fn)
	callee := NewSink(s.info, body, fn.Signature())
	callee.ReadBodies(s.bodies)
	read := true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) != 1 || !callee.constantTexts(x.Results[0], texts, map[*types.Var]bool{}, entered) {
				read = false
			}
		}
		return read
	})
	return read
}

// constantTexts is each text, collapsed, a statement n sends may hold where its SQL, expression,
// is no constant and Sink.ConstantTexts reads it; nil otherwise.
func (b *builder) constantTexts(n *node, expression ast.Expr) []string {
	if _, known := b.fold.Text(expression); known {
		return nil
	}
	sink := n.sink
	if sink == nil {
		sink = NewSink(b.pass.TypesInfo, n.body, n.sig)
		sink.ReadBodies(b.bodyOf)
	}
	texts, ok := sink.ConstantTexts(expression)
	if !ok {
		return nil
	}
	for index := range texts {
		texts[index] = sqltext.Collapse(texts[index])
	}
	slices.Sort(texts)
	return slices.Compact(texts)
}

// SentTexts is the text of each statement the body sends whose SQL is no constant, but its
// function literals', in the body's order.
func (s *Sink) SentTexts(at func(token.Pos) Pos) []SentText {
	var sent []SentText
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if argument := s.sentSQL(x); argument != nil && s.info.Types[argument].Value == nil {
				sent = append(sent, SentText{At: at(x.Pos()), Text: s.Text(argument)})
			}
		}
		return true
	})
	return sent
}

// sentSQL is the SQL argument of c where c sends a statement: a method Exec, Query or QueryRow
// whose parameters start with a context and a string, or the Queue of a pgx batch; nil otherwise.
func (s *Sink) sentSQL(c *ast.CallExpr) ast.Expr {
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Signature().Recv() == nil {
		return nil
	}
	params := fn.Signature().Params()
	switch {
	case fn.Name() == "Queue" && fn.Pkg() != nil && fn.Pkg().Path() == pgxPath:
		if len(c.Args) > 0 && isString(s.info.TypeOf(c.Args[0])) {
			return c.Args[0]
		}
	case slices.Contains(statementMethods, fn.Name()) && params.Len() >= 2 && len(c.Args) >= 2 &&
		types.TypeString(params.At(0).Type(), nil) == "context.Context" && isString(params.At(1).Type()):
		return c.Args[1]
	}
	return nil
}

// Pieces is each string literal root holds, function literals' included, unquoted and collapsed
// as sqltext.Collapse folds a statement, once, sorted.
func Pieces(root ast.Node) []string {
	held := map[string]bool{}
	ast.Inspect(root, func(visited ast.Node) bool {
		if literal, ok := visited.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				held[sqltext.Collapse(text)] = true
			}
		}
		return true
	})
	return slices.Sorted(maps.Keys(held))
}
