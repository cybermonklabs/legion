package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// SentText is the text of a statement a body sends whose SQL is no constant, at the statement's
// call: an Exec, a Query or a QueryRow that takes a context and its SQL, or a pgx batch's Queue.
type SentText struct {
	At   Pos
	Text Text
}

// ConstantTexts is each text expression may hold where every value it takes is a constant: a
// constant expression; a package-level string variable of the module whose text fold reads, which
// vars names ("<path>.<name>") for the caller to hold to its declaration, since only the merged
// program knows whether a function assigns it; a local of the body whose every store is such a
// value, or the empty text where its declaration gives none; or a call of a function of the
// package, whose body ReadBodies answers, each of whose returns lists such a value. ok is false
// for any other value: a parameter, a field, a variable of another module, a + of a value built
// at run time, a call through an interface or a func value, a call's result a local takes, and a
// local the body stores as Sink cannot follow (an increment, an assignment that computes, an
// address taken, a store in a function literal).
func (s *Sink) ConstantTexts(fold *sqltext.Result, expression ast.Expr) (texts, vars []string, ok bool) {
	read := &constantReader{fold: fold, texts: map[string]bool{}, vars: map[string]bool{}, entered: map[*types.Func]bool{}}
	if !read.of(s, expression, map[*types.Var]bool{}) {
		return nil, nil, false
	}
	return slices.Sorted(maps.Keys(read.texts)), slices.Sorted(maps.Keys(read.vars)), true
}

// constantReader is one reading of ConstantTexts: the texts it found, the package-level variables
// they came from, and the functions it is inside.
type constantReader struct {
	fold    *sqltext.Result
	texts   map[string]bool
	vars    map[string]bool
	entered map[*types.Func]bool
}

func (read *constantReader) of(s *Sink, expression ast.Expr, seen map[*types.Var]bool) bool {
	if value := s.info.Types[expression].Value; value != nil {
		if value.Kind() != constant.String {
			return false
		}
		read.texts[constant.StringVal(value)] = true
		return true
	}
	var name *ast.Ident
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		name = x
	case *ast.SelectorExpr:
		if _, selected := s.info.Selections[x]; !selected {
			name = x.Sel
		}
	case *ast.CallExpr:
		return read.returned(s, x)
	}
	variable, ok := s.info.Uses[name].(*types.Var)
	switch {
	case name == nil || !ok:
		return false
	case packageLevel(variable):
		text, known := read.fold.Text(expression)
		if !known || !report.InModule(variable.Pkg().Path()) || !isString(variable.Type()) {
			return false
		}
		read.texts[text] = true
		read.vars[objectName(variable)] = true
		return true
	case variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End():
		return false
	case seen[variable]:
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
			read.texts[""] = true
		case each.value != nil:
			if !read.of(s, each.value, seen) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// returned adds each text c, a call of a function of the package with one string result,
// answers, where each of its returns lists a value ConstantTexts reads.
func (read *constantReader) returned(s *Sink, c *ast.CallExpr) bool {
	fn := calledFunc(s.info, c)
	if fn == nil || s.bodies == nil || read.entered[fn] {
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
	read.entered[fn] = true
	defer delete(read.entered, fn)
	callee := NewSink(s.info, body, fn.Signature())
	callee.ReadBodies(s.bodies)
	all := true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) != 1 || !read.of(callee, x.Results[0], map[*types.Var]bool{}) {
				all = false
			}
		}
		return all
	})
	return all
}

// constantTexts is each text, collapsed, a statement n sends may hold where its SQL, expression,
// is no constant and Sink.ConstantTexts reads it, with the package-level variables those texts
// come from; nil otherwise.
func (b *builder) constantTexts(n *node, expression ast.Expr) (texts, vars []string) {
	if _, known := b.fold.Text(expression); known {
		return nil, nil
	}
	sink := n.sink
	if sink == nil {
		sink = NewSink(b.pass.TypesInfo, n.body, n.sig)
		sink.ReadBodies(b.bodyOf)
	}
	texts, vars, ok := sink.ConstantTexts(b.fold, expression)
	if !ok {
		return nil, nil
	}
	for index := range texts {
		texts[index] = sqltext.Collapse(texts[index])
	}
	slices.Sort(texts)
	return slices.Compact(texts), vars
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

// recordAssignedVars writes Package.AssignedVars from every function and function literal of the
// package (Sink.Assigned), not only those the summary keeps, and from the address each
// package-level variable declaration's value takes.
func (b *builder) recordAssignedVars() {
	held := map[string]bool{}
	add := func(variable *types.Var) {
		if variable != nil && packageLevel(variable) {
			held[objectName(variable)] = true
		}
	}
	for _, n := range b.nodes {
		if n.body == nil {
			continue
		}
		for _, variable := range NewSink(b.pass.TypesInfo, n.body, n.sig).Assigned() {
			add(variable)
		}
	}
	declarations := NewSink(b.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			if gen, ok := declared.(*ast.GenDecl); !ok || gen.Tok != token.VAR {
				continue
			}
			ast.Inspect(declared, func(visited ast.Node) bool {
				if x, ok := visited.(*ast.UnaryExpr); ok && x.Op == token.AND {
					add(declarations.rootVar(x.X))
				}
				return true
			})
		}
	}
	b.pkg.AssignedVars = slices.Sorted(maps.Keys(held))
}
