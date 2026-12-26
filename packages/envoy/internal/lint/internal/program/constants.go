package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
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

func (s *Sink) pinSentTexts() []Text {
	return s.literalPinSent(nil)
}

// LiteralPinSent is the statement dependencies of literal, with captures read in s and
// literal-local parameters kept opaque rather than indexed as parameters of s.
func (s *Sink) LiteralPinSent(literal *ast.FuncLit) []Text {
	return s.literalPinSent(literal)
}

func (s *Sink) literalPinSent(target *ast.FuncLit) []Text {
	var sent []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		literal, ok := visited.(*ast.FuncLit)
		if !ok {
			return true
		}
		if target != nil && (literal.Pos() > target.Pos() || literal.End() < target.End()) {
			return false
		}
		signature, _ := s.info.TypeOf(literal).(*types.Signature)
		nested := NewSink(s.info, literal.Body, signature)
		nested.ReadBodies(s.bodies)
		nested.ReadCollectionEffects(s.collectionEffects)
		nested.collectionLiteralRef = s.collectionLiteralRef
		if s.collectionLiteralRef != nil {
			nested.collectionOwner = s.collectionLiteralRef(literal)
		}
		var texts []Text
		if target == nil || literal == target {
			built := nested.Built()
			texts = append(texts, built...)
			for _, statement := range nested.SentTexts(func(token.Pos) Pos { return Pos{} }) {
				if slices.ContainsFunc(built, func(text Text) bool { return reflect.DeepEqual(text, statement.Text) }) {
					continue
				}
				texts = append(texts, statement.Text)
			}
			texts = append(texts, nested.pinSentTexts()...)
		} else {
			texts = append(texts, nested.literalPinSent(target)...)
		}
		for _, text := range texts {
			sent = append(sent, s.bindLiteralText(literal, text))
		}
		return false
	})
	return sent
}

func (s *Sink) bindLiteralText(literal *ast.FuncLit, text Text) Text {
	captures := map[string]*ast.Ident{}
	ast.Inspect(literal.Body, func(visited ast.Node) bool {
		ident, ok := visited.(*ast.Ident)
		if !ok {
			return true
		}
		variable, ok := s.info.Uses[ident].(*types.Var)
		if !ok || packageLevel(variable) || variable.IsField() || variable.Pos() >= literal.Pos() ||
			variable.Pos() < s.body.Pos() && !slices.Contains(s.params, variable) {
			return true
		}
		if stringCollection(variable.Type()) {
			captures["the captured string collection "+variable.Name()] = ident
		} else if !isString(variable.Type()) && !isInt(variable.Type()) {
			return true
		}
		captures["the variable "+variable.Name()] = ident
		return true
	})
	var bind func(Text) Text
	bind = func(text Text) Text {
		if text.Kind == TextParam {
			text.Kind = TextOther
			text.Name = "parameter " + strconv.Itoa(text.Value) + " of a function literal, whose calls the statement text does not give"
			text.Value = 0
		}
		if text.Kind == TextOther && !text.Unpinned {
			if ident := captures[text.Name]; ident != nil {
				var bound Text
				if stringCollection(s.info.TypeOf(ident)) {
					bound = s.collectionSource(ident, newTextWalk())
				} else {
					bound = s.Text(ident)
				}
				bound.Obligations = append(bound.Obligations, text.Obligations...)
				bound.ProofOnly = bound.ProofOnly || text.ProofOnly
				return bound
			}
		}
		text.When = nil
		for index := range text.Of {
			text.Of[index] = bind(text.Of[index])
		}
		return text
	}
	return bind(text)
}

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

func (b *builder) recordAssignedVars() {
	aliases := map[*types.Var][]*types.Var{}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			pairedTextStores(visited, func(target, value ast.Expr) {
				ident, ok := ast.Unparen(target).(*ast.Ident)
				if !ok {
					return
				}
				variable, _ := b.pass.TypesInfo.ObjectOf(ident).(*types.Var)
				if variable == nil {
					return
				}
				switch variable.Type().Underlying().(type) {
				case *types.Slice, *types.Pointer:
					if source := collectionAlias(b.pass.TypesInfo, value); source != nil {
						aliases[variable] = append(aliases[variable], source)
					}
				}
			})
			return true
		})
	}
	held := map[string]bool{}
	seen := map[*types.Var]bool{}
	var add func(*types.Var)
	add = func(variable *types.Var) {
		if variable == nil || seen[variable] {
			return
		}
		seen[variable] = true
		if packageLevel(variable) {
			held[objectName(variable)] = true
		}
		for _, source := range aliases[variable] {
			add(source)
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
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					switch ast.Unparen(target).(type) {
					case *ast.IndexExpr, *ast.StarExpr:
						if variable := collectionAlias(b.pass.TypesInfo, target); !packageLevel(variable) {
							add(variable)
						}
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					add(collectionAlias(b.pass.TypesInfo, x.X))
				}
			case *ast.CallExpr:
				if len(x.Args) < 2 {
					break
				}
				fun, ok := ast.Unparen(x.Fun).(*ast.Ident)
				if !ok {
					break
				}
				if builtin, ok := b.pass.TypesInfo.Uses[fun].(*types.Builtin); ok &&
					(builtin.Name() == "copy" || builtin.Name() == "append") {
					add(collectionAlias(b.pass.TypesInfo, x.Args[0]))
				}
			}
			return true
		})
	}
	b.pkg.AssignedVars = slices.Sorted(maps.Keys(held))
}
