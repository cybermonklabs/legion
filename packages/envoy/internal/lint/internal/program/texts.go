package program

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/constant"
	"go/printer"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// TextKind is how a value that feeds a statement's text comes about (Text).
type TextKind int

const (
	// TextConst is a constant the function's own syntax holds, Name its value: a string's text,
	// an integer's digits.
	TextConst TextKind = iota + 1
	// TextDecl is the package-level constant or variable Name, "<path>.<name>", whose declared
	// value the census follows (Package.Declarations).
	TextDecl
	// TextCall is the result of a call of the module's function Name (TextName), Of each argument.
	TextCall
	// TextParam is the function's parameter Value, which the body never assigns.
	TextParam
	// TextPure is a call of the pure string function Name ("fmt.Sprintf", "strings.Join",
	// "strings.Repeat", "strconv.Itoa"), Of each argument: for strings.Join, each element of its
	// slice literal and the separator.
	TextPure
	// TextAll is each value a local takes, Of.
	TextAll
	// TextJoin is the operands of a +, Of, joined in order.
	TextJoin
	// TextCycle is a local read again within its own value, as `q = q + x` reads q: its value at
	// run time, which no one text gives.
	TextCycle
	// TextOther is a value no hash of code holds, Name saying what it is: a request's value, a
	// field, an element, a call through an interface or a func value, text read at run time.
	TextOther
	// TextField is the string field Name ("<path>.<type>.<field>") of a struct type of the module,
	// which the census admits while no function assigns it and every composite literal of the
	// module sets it to a constant (Package.FieldLiterals, Package.FieldStores).
	TextField
	// TextElem is an element of the package-level map Name ("<path>.<name>") of the module, which
	// the census admits while its literal holds only constants and no function writes it or hands
	// it on (Package.Maps, Package.MapWrites).
	TextElem
	// TextNumber is an integer Of written in digits of the base Value: the result of
	// strconv.FormatInt or strconv.FormatUint where its base is a constant from 2 to 10, or an
	// argument of an integer type that fmt.Sprintf formats.
	TextNumber
	// TextIdent is the quoted identifier the Sanitize of pgx.Identifier makes, Of the text of each
	// of its names: each element of its composite literal, or else one value no hash of code holds.
	TextIdent
)

// Text is where a value that feeds a statement's text comes from, as the summary keeps it, for
// the capability census's built-statement stops (Census.Built). When is, for a return of
// TextFunc.Returns and a value of a TextAll, what the parameters of its function hold wherever it
// is the value read (Sink.guards): a value no frame's constant arguments can meet is never read.
type Text struct {
	Kind  TextKind
	Name  string
	Value int
	Of    []Text
	When  []TextGuard
}

// TextGuard is a condition on a parameter of a function, by its index: that its value, a bool's
// "true" or "false", a string's text or an integer's digits, is Value where Equal, and is not
// where not. A guard of Param -1 never holds (neverRead).
type TextGuard struct {
	Param int
	Value string
	Equal bool
}

// TextFunc is what a built-statement stop reads of one declared function of the package: Name
// (TextName); Code, the hash of its signature and body (codeHash); Returns, the text of its
// string result at each return; Calls, each call of a function of the module that has a string
// or an integer parameter (Kind TextCall); Built, the text of each statement of the body's
// QueryRows that is no constant (Sink.Built), in the body's order; Sent, the text of each
// statement the body sends whose SQL is no constant (Sink.SentTexts); and Pieces, each string
// literal of its body (Pieces).
type TextFunc struct {
	Name, Code string
	Returns    []Text
	Calls      []Text
	Built      []Text
	Sent       []SentText
	Pieces     []string
}

// TextHash is the code hash (codeHash) of one declared function of the package that Texts does
// not keep, by TextName: what a stop that pins the function's code reads it by.
type TextHash struct {
	Name, Code string
}

// TextDeclaration is a package-level constant or variable of a string or an integer type: Name,
// "<path>.<name>"; Code, the hash of its declaration; Var, whether it is a variable; the text of
// its declared value; and each string literal of that value (Pieces).
type TextDeclaration struct {
	Name, Code string
	Var        bool
	Value      Text
	Pieces     []string
}

// TextName names a declared function as Text and TextFunc do: "<path>.<name>", or
// "<path>.<receiver type>.<name>" for a method.
func TextName(fn *types.Func) string {
	if receiver := fn.Signature().Recv(); receiver != nil {
		if named := namedName(receiver.Type()); named != "" {
			return named + "." + fn.Name()
		}
	}
	return objectName(fn)
}

var pureTextFunctions = []string{"fmt.Sprintf", "strings.Join", "strings.Repeat", "strconv.Itoa"}

// Text is where expression, a value that feeds a statement's text, comes from.
func (s *Sink) Text(expression ast.Expr) Text {
	return s.text(expression, map[*types.Var]bool{})
}

func (s *Sink) text(expression ast.Expr, seen map[*types.Var]bool) Text {
	other := Text{Kind: TextOther, Name: "the value " + types.ExprString(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.BasicLit:
		return constText(s.info.Types[x].Value)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return other
		}
		return Text{Kind: TextJoin, Of: []Text{s.text(x.X, seen), s.text(x.Y, seen)}}
	case *ast.Ident:
		return s.identText(x, seen, other)
	case *ast.SelectorExpr:
		if _, selected := s.info.Selections[x]; !selected {
			return s.identText(x.Sel, seen, other)
		}
		if key, ok := fieldKey(s.info, x); ok {
			return Text{Kind: TextField, Name: key}
		}
		return Text{Kind: TextOther, Name: "the field " + types.ExprString(x)}
	case *ast.IndexExpr:
		if name, ok := mapElement(s.info, x); ok {
			return Text{Kind: TextElem, Name: name}
		}
	case *ast.CallExpr:
		return s.callText(x, seen)
	}
	return other
}

func (s *Sink) identText(ident *ast.Ident, seen map[*types.Var]bool, other Text) Text {
	switch object := s.info.Uses[ident].(type) {
	case *types.Const:
		if object.Pkg() != nil && object.Parent() == object.Pkg().Scope() && report.InModule(object.Pkg().Path()) {
			return Text{Kind: TextDecl, Name: objectName(object)}
		}
		return constText(object.Val())
	case *types.Var:
		switch {
		case packageLevel(object) && report.InModule(object.Pkg().Path()):
			return Text{Kind: TextDecl, Name: objectName(object)}
		case slices.Contains(s.params, object):
			if index := slices.Index(s.params, object); s.unassigned(index) {
				return Text{Kind: TextParam, Value: index}
			}
			return Text{Kind: TextOther, Name: "the parameter " + object.Name() + ", which the body assigns"}
		case object.Pos() < s.body.Pos() || object.Pos() >= s.body.End() || packageLevel(object):
			return Text{Kind: TextOther, Name: "the variable " + object.Name()}
		}
		if seen[object] {
			return Text{Kind: TextCycle, Name: object.Name()}
		}
		seen[object] = true
		defer delete(seen, object)
		held := s.assignmentsOf(object)
		if held.unread {
			if appended, ok := s.appendedText(object, ident, seen); ok {
				return appended
			}
			return Text{Kind: TextOther, Name: "the local " + object.Name() + ", which the body assigns as the census cannot follow"}
		}
		all := Text{Kind: TextAll}
		unread := Text{Kind: TextOther, Name: "the local " + object.Name() + ", which a result of a call gives"}
		for _, each := range held.values {
			var value Text
			switch {
			case each.zero:
				value = zeroText(object.Type())
			case each.value != nil:
				value = s.text(each.value, seen)
			case each.call != nil:
				value = s.resultText(each.call, each.result, unread, seen)
			default:
				value = unread
			}
			value.When = s.valueGuards(object, each, ident)
			all.Of = append(all.Of, value)
		}
		return all
	}
	return other
}

func constText(value constant.Value) Text {
	switch {
	case value == nil:
		return Text{Kind: TextConst}
	case value.Kind() == constant.String:
		return Text{Kind: TextConst, Name: constant.StringVal(value)}
	}
	return Text{Kind: TextConst, Name: value.ExactString()}
}

func zeroText(t types.Type) Text {
	basic, ok := t.Underlying().(*types.Basic)
	switch {
	case ok && basic.Info()&types.IsInteger != 0:
		return Text{Kind: TextConst, Name: "0"}
	case ok && basic.Info()&types.IsBoolean != 0:
		return Text{Kind: TextConst, Name: "false"}
	}
	return Text{Kind: TextConst}
}

func (s *Sink) callText(c *ast.CallExpr, seen map[*types.Var]bool) Text {
	if t, ok := s.info.Types[c.Fun]; ok && t.IsType() && len(c.Args) == 1 {
		return s.text(c.Args[0], seen)
	}
	fn := calledFunc(s.info, c)
	switch {
	case fn == nil || fn.Pkg() == nil:
		return Text{Kind: TextOther, Name: "the call " + types.ExprString(c.Fun)}
	case report.InModule(fn.Pkg().Path()):
		if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
			return Text{Kind: TextOther, Name: "the interface call " + types.ExprString(c.Fun)}
		}
		called := Text{Kind: TextCall, Name: TextName(fn)}
		for _, argument := range c.Args {
			called.Of = append(called.Of, s.text(argument, seen))
		}
		return called
	}
	if identifier, ok := s.identifierText(c, fn, seen); ok {
		return identifier
	}
	name := fn.Pkg().Path() + "." + fn.Name()
	if number, ok := s.numberText(c, name, seen); ok {
		return number
	}
	if !slices.Contains(pureTextFunctions, name) || fn.Signature().Recv() != nil {
		return Text{Kind: TextOther, Name: "the call " + types.ExprString(c.Fun)}
	}
	pure := Text{Kind: TextPure, Name: name}
	arguments := c.Args
	if name == "fmt.Sprintf" && (len(arguments) == 0 || s.info.Types[arguments[0]].Value == nil) {
		return Text{Kind: TextOther, Name: "fmt.Sprintf with a format that is no constant"}
	}
	if name == "strings.Join" && len(arguments) == 2 {
		elements, ok := s.literalElements(arguments[0])
		if !ok {
			if joined, ok := s.joinedText(arguments[0], s.text(arguments[1], seen), seen); ok {
				return joined
			}
			return Text{Kind: TextOther, Name: "strings.Join of a slice that is no literal"}
		}
		arguments = append(slices.Clone(elements), arguments[1])
	}
	if c.Ellipsis.IsValid() {
		return Text{Kind: TextOther, Name: "a call of " + name + " that spreads a slice"}
	}
	for index, argument := range arguments {
		text := s.text(argument, seen)
		if name == "fmt.Sprintf" && index > 0 && integerType(s.info.TypeOf(argument)) {
			text = Text{Kind: TextNumber, Value: 10, Of: []Text{text}}
		}
		pure.Of = append(pure.Of, text)
	}
	return pure
}

func integerType(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsInteger != 0
}

func (s *Sink) numberText(c *ast.CallExpr, name string, seen map[*types.Var]bool) (Text, bool) {
	if name != "strconv.FormatInt" && name != "strconv.FormatUint" || len(c.Args) != 2 {
		return Text{}, false
	}
	base := s.info.Types[c.Args[1]].Value
	if base == nil {
		return Text{}, false
	}
	digits, exact := constant.Int64Val(constant.ToInt(base))
	if !exact || digits < 2 || digits > 10 {
		return Text{}, false
	}
	return Text{Kind: TextNumber, Value: int(digits), Of: []Text{s.text(c.Args[0], seen)}}, true
}

func (s *Sink) identifierText(c *ast.CallExpr, fn *types.Func, seen map[*types.Var]bool) (Text, bool) {
	receiver := fn.Signature().Recv()
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || receiver == nil || fn.Name() != "Sanitize" || len(c.Args) != 0 || namedName(receiver.Type()) != "github.com/jackc/pgx/v5.Identifier" {
		return Text{}, false
	}
	elements, literal := s.literalElements(selector.X)
	if !literal {
		return Text{Kind: TextIdent, Of: []Text{{Kind: TextOther, Name: "the identifier " + types.ExprString(selector.X)}}}, true
	}
	identifier := Text{Kind: TextIdent}
	for _, element := range elements {
		identifier.Of = append(identifier.Of, s.text(element, seen))
	}
	return identifier, true
}

type localWrite struct {
	at    ast.Node
	path  []ast.Node
	tok   token.Token
	value ast.Expr
}

func (s *Sink) localUses(variable *types.Var) (writes []localWrite, reads [][]ast.Node) {
	var stack []ast.Node
	ast.Inspect(s.body, func(visited ast.Node) bool {
		if visited == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		ident, isIdent := visited.(*ast.Ident)
		if !isIdent {
			stack = append(stack, visited)
			return true
		}
		if s.info.ObjectOf(ident) != variable {
			return false
		}
		path := slices.Clone(stack)
		switch parent := path[len(path)-1].(type) {
		case *ast.AssignStmt:
			if at := slices.Index(parent.Lhs, ast.Expr(ident)); at >= 0 {
				write := localWrite{at: parent, path: path, tok: parent.Tok}
				if len(parent.Lhs) == len(parent.Rhs) {
					write.value = parent.Rhs[at]
				}
				writes = append(writes, write)
				return false
			}
		case *ast.ValueSpec:
			if at := slices.Index(parent.Names, ident); at >= 0 {
				write := localWrite{at: parent, path: path, tok: token.VAR}
				switch len(parent.Values) {
				case 0:
				case len(parent.Names):
					write.value = parent.Values[at]
				default:
					write.tok = token.ILLEGAL
				}
				writes = append(writes, write)
				return false
			}
		}
		reads = append(reads, append(path, ident))
		return false
	})
	return writes, reads
}

func loopOrLiteral(path []ast.Node) bool {
	return slices.ContainsFunc(path, func(node ast.Node) bool {
		switch node.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
			return true
		}
		return false
	})
}

func (s *Sink) holds(write localWrite, read []ast.Node) bool {
	for index := len(write.path) - 1; index >= 0; index-- {
		switch write.path[index].(type) {
		case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
			return slices.Contains(read, write.path[index])
		}
	}
	return false
}

func (s *Sink) appendedText(variable *types.Var, read *ast.Ident, seen map[*types.Var]bool) (Text, bool) {
	if !isString(variable.Type()) || s.jumping() {
		return Text{}, false
	}
	writes, reads := s.localUses(variable)
	for _, each := range reads {
		switch parent := each[len(each)-2].(type) {
		case *ast.UnaryExpr:
			if parent.Op == token.AND {
				return Text{}, false
			}
		case *ast.RangeStmt:
			if parent.Key == each[len(each)-1] || parent.Value == each[len(each)-1] {
				return Text{}, false
			}
		}
		if inLiteral(each) {
			return Text{}, false
		}
	}
	reading := s.pathTo(read)
	delete(seen, variable)
	defer func() { seen[variable] = true }()
	var value *Text
	for _, write := range writes {
		if loopOrLiteral(write.path) || write.tok == token.ILLEGAL || write.value == nil && write.tok != token.VAR {
			return Text{}, false
		}
		if write.at.End() > read.Pos() {
			continue
		}
		next := zeroText(variable.Type())
		if write.value != nil {
			next = s.text(write.value, seen)
		}
		switch write.tok {
		case token.ADD_ASSIGN:
			if value == nil {
				return Text{}, false
			}
			if !s.holds(write, reading) {
				next = Text{Kind: TextAll, Of: []Text{{Kind: TextConst}, next}}
			}
			next = Text{Kind: TextJoin, Of: []Text{*value, next}}
		case token.DEFINE, token.ASSIGN, token.VAR:
			if value != nil && !s.holds(write, reading) {
				next = Text{Kind: TextAll, Of: []Text{*value, next}}
			}
		default:
			return Text{}, false
		}
		value = &next
	}
	if value == nil {
		return Text{}, false
	}
	return *value, true
}

const maxJoinedChoices = 8

func (s *Sink) joinedText(slice ast.Expr, separator Text, seen map[*types.Var]bool) (Text, bool) {
	ident, ok := ast.Unparen(slice).(*ast.Ident)
	if !ok {
		return Text{}, false
	}
	variable, _ := s.info.Uses[ident].(*types.Var)
	if variable == nil || packageLevel(variable) || slices.Contains(s.params, variable) || s.jumping() {
		return Text{}, false
	}
	if elements, ok := variable.Type().Underlying().(*types.Slice); !ok || !isString(elements.Elem()) {
		return Text{}, false
	}
	builtin := func(expression ast.Expr, names ...string) bool {
		called, ok := s.info.Uses[namedIdent(expression)].(*types.Builtin)
		return ok && slices.Contains(names, called.Name())
	}
	appending := func(value ast.Expr) *ast.CallExpr {
		c, ok := ast.Unparen(value).(*ast.CallExpr)
		if !ok || !builtin(c.Fun, "append") || c.Ellipsis.IsValid() || len(c.Args) == 0 {
			return nil
		}
		if first, ok := ast.Unparen(c.Args[0]).(*ast.Ident); !ok || s.info.Uses[first] != variable {
			return nil
		}
		return c
	}
	writes, reads := s.localUses(variable)
	for _, each := range reads {
		if inLiteral(each) {
			return Text{}, false
		}
		switch parent := each[len(each)-2].(type) {
		case *ast.CallExpr:
			if builtin(parent.Fun, "len", "cap") || appending(parent) != nil && parent.Args[0] == each[len(each)-1] {
				continue
			}
			if fn := calledFunc(s.info, parent); fn != nil && fn.Pkg() != nil && fn.Pkg().Path()+"."+fn.Name() == "strings.Join" && parent.Args[0] == each[len(each)-1] {
				continue
			}
		case *ast.IndexExpr:
			switch holder := each[len(each)-3].(type) {
			case *ast.AssignStmt:
				if !slices.Contains(holder.Lhs, ast.Expr(parent)) {
					continue
				}
			case *ast.UnaryExpr:
				if holder.Op != token.AND {
					continue
				}
			default:
				continue
			}
		case *ast.RangeStmt:
			if parent.X == each[len(each)-1] {
				continue
			}
		}
		return Text{}, false
	}
	reading := s.pathTo(ident)
	var fixed []Text
	type choice struct {
		elements []Text
		optional bool
	}
	var choices []choice
	for index, write := range writes {
		if loopOrLiteral(write.path) || write.tok == token.ILLEGAL || write.tok == token.ADD_ASSIGN {
			return Text{}, false
		}
		if index == 0 {
			switch {
			case write.value == nil && write.tok == token.VAR, write.value != nil && s.emptySlice(write.value):
			case write.value != nil:
				elements, ok := s.literalElements(write.value)
				if !ok {
					return Text{}, false
				}
				for _, element := range elements {
					fixed = append(fixed, s.text(element, seen))
				}
			default:
				return Text{}, false
			}
			continue
		}
		added := appending(write.value)
		if added == nil || write.tok != token.ASSIGN {
			return Text{}, false
		}
		if write.at.End() > ident.Pos() {
			continue
		}
		var elements []Text
		for _, element := range added.Args[1:] {
			elements = append(elements, s.text(element, seen))
		}
		choices = append(choices, choice{elements: elements, optional: !s.holds(write, reading)})
	}
	if len(writes) == 0 {
		return Text{}, false
	}
	optional := 0
	for _, each := range choices {
		if each.optional {
			optional++
		}
	}
	if optional > maxJoinedChoices {
		return Text{}, false
	}
	all := Text{Kind: TextAll}
	for mask := range 1 << optional {
		joined := Text{Kind: TextPure, Name: "strings.Join", Of: slices.Clone(fixed)}
		bit := 0
		for _, each := range choices {
			if each.optional {
				bit++
				if mask&(1<<(bit-1)) == 0 {
					continue
				}
			}
			joined.Of = append(joined.Of, each.elements...)
		}
		joined.Of = append(joined.Of, separator)
		all.Of = append(all.Of, joined)
	}
	if len(all.Of) == 1 {
		return all.Of[0], true
	}
	return all, true
}

func (s *Sink) emptySlice(value ast.Expr) bool {
	switch x := ast.Unparen(value).(type) {
	case *ast.Ident:
		return s.info.Types[x].IsNil()
	case *ast.CallExpr:
		called, ok := s.info.Uses[namedIdent(x.Fun)].(*types.Builtin)
		if !ok || called.Name() != "make" || len(x.Args) < 2 {
			return false
		}
		length := s.info.Types[x.Args[1]].Value
		return length != nil && constant.Sign(length) == 0
	}
	return false
}

func namedIdent(expression ast.Expr) *ast.Ident {
	ident, _ := ast.Unparen(expression).(*ast.Ident)
	return ident
}

func (s *Sink) resultText(c *ast.CallExpr, index int, unread Text, seen map[*types.Var]bool) Text {
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
		return unread
	}
	results := fn.Signature().Results()
	first := -1
	for at := range results.Len() {
		if isString(results.At(at).Type()) {
			first = at
			break
		}
	}
	if first != index {
		return unread
	}
	return s.callText(c, seen)
}

// Built is the text of each statement of the body's QueryRows on a DatabaseReceivers type or a
// pgx.BatchResults (rowRead), and of its guarded reads (guardedStatement), that is no constant, in
// the body's order, but its function literals'; a read of such a statement's row is ReadNotFound
// with Name "built <index>" here.
func (s *Sink) Built() []Text {
	var built []Text
	for _, statement := range s.builtStatements() {
		built = append(built, s.Text(statement))
	}
	return built
}

func (s *Sink) builtStatements() []ast.Expr {
	if s.built != nil {
		return *s.built
	}
	statements := []ast.Expr{}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if argument := s.statementArgument(x); argument != nil && (s.rowRead(x) || s.guardedStatement(x)) && s.info.Types[argument].Value == nil {
				statements = append(statements, argument)
			}
		}
		return true
	})
	s.built = &statements
	return statements
}

func (s *Sink) builtName(c *ast.CallExpr) string {
	argument := s.statementArgument(c)
	if argument == nil {
		return ""
	}
	if index := slices.Index(s.builtStatements(), argument); index >= 0 {
		return fmt.Sprintf("built %d", index)
	}
	return ""
}

func (s *Sink) statementArgument(c *ast.CallExpr) ast.Expr {
	for _, argument := range c.Args {
		if t, ok := s.info.TypeOf(argument).Underlying().(*types.Basic); ok && t.Kind() == types.String {
			return argument
		}
	}
	return nil
}

// TextReturns is the text of the function's first string result at each of the body's returns,
// but its function literals', each with what the parameters hold where it runs (pathGuards); a
// return of one call's results takes that call's result (resultText), and a return that lists no
// result is unread text.
func (s *Sink) TextReturns() []Text {
	index := slices.IndexFunc(s.results, func(result *types.Var) bool { return isString(result.Type()) })
	if index < 0 {
		return nil
	}
	var texts []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			text := Text{Kind: TextOther, Name: "a return that lists no result"}
			switch {
			case len(x.Results) == len(s.results):
				text = s.Text(x.Results[index])
			case len(x.Results) == 1:
				text = s.resultText(ast.Unparen(x.Results[0]).(*ast.CallExpr), index, text, map[*types.Var]bool{})
			}
			text.When = s.pathGuards(s.pathTo(x))
			texts = append(texts, text)
		}
		return true
	})
	return texts
}

func (s *Sink) valueGuards(variable *types.Var, each assigned, read *ast.Ident) []TextGuard {
	var at ast.Node
	switch {
	case each.value != nil:
		at = each.value
	case each.call != nil:
		at = each.call
	default:
		return nil
	}
	assignment, reading := s.pathTo(at), s.pathTo(read)
	when := s.pathGuards(assignment)
	if len(assignment) == 0 || len(reading) == 0 || s.jumping() || inLiteral(assignment) || inLiteral(reading) {
		return when
	}
	if !s.reaches(at.End(), read.Pos()) {
		return neverRead
	}
	list, from, to := commonList(assignment, reading)
	if from < 0 || to <= from {
		return when
	}
	for _, between := range list[from+1 : to] {
		switch x := between.(type) {
		case *ast.AssignStmt:
			if s.assigns(x, variable) {
				return neverRead
			}
		case *ast.IfStmt:
			body, other := s.blockAssigns(x.Body, variable), false
			if block, ok := x.Else.(*ast.BlockStmt); ok {
				other = s.blockAssigns(block, variable)
			}
			switch {
			case body && other:
				return neverRead
			case body:
				when = append(when, s.guards(x.Cond, false)...)
			case other:
				when = append(when, s.guards(x.Cond, true)...)
			}
		}
	}
	return when
}

var neverRead = []TextGuard{{Param: -1}}

func (s *Sink) pathGuards(path []ast.Node) []TextGuard {
	jumping := s.jumping()
	var when []TextGuard
	for index := 0; index+1 < len(path); index++ {
		next := path[index+1]
		if x, ok := path[index].(*ast.IfStmt); ok {
			switch next {
			case x.Body:
				when = append(when, s.guards(x.Cond, true)...)
			case x.Else:
				when = append(when, s.guards(x.Cond, false)...)
			}
			continue
		}
		if jumping {
			continue
		}
		for _, before := range statementList(path[index]) {
			if ast.Node(before) == next {
				break
			}
			if early, ok := before.(*ast.IfStmt); ok && early.Else == nil && len(early.Body.List) > 0 {
				if _, returns := early.Body.List[len(early.Body.List)-1].(*ast.ReturnStmt); returns {
					when = append(when, s.guards(early.Cond, false)...)
				}
			}
		}
	}
	return when
}

func (s *Sink) guards(cond ast.Expr, holds bool) []TextGuard {
	switch x := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return s.guards(x.X, !holds)
		}
	case *ast.BinaryExpr:
		switch {
		case x.Op == token.LAND && holds, x.Op == token.LOR && !holds:
			return append(s.guards(x.X, holds), s.guards(x.Y, holds)...)
		case x.Op == token.EQL || x.Op == token.NEQ:
			param, value := s.guardParam(x.X), s.info.Types[x.Y].Value
			if param < 0 {
				param, value = s.guardParam(x.Y), s.info.Types[x.X].Value
			}
			if param >= 0 && value != nil {
				return []TextGuard{{Param: param, Value: constText(value).Name, Equal: (x.Op == token.EQL) == holds}}
			}
		}
	case *ast.Ident:
		if param := s.guardParam(x); param >= 0 && s.params[param].Type().Underlying().(*types.Basic).Info()&types.IsBoolean != 0 {
			return []TextGuard{{Param: param, Value: "true", Equal: holds}}
		}
	}
	return nil
}

func (s *Sink) guardParam(expression ast.Expr) int {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return -1
	}
	variable, _ := s.info.Uses[ident].(*types.Var)
	index := slices.Index(s.params, variable)
	if variable == nil || index < 0 || s.variadic && index == len(s.params)-1 || !s.unassigned(index) {
		return -1
	}
	if basic, ok := variable.Type().Underlying().(*types.Basic); !ok || basic.Info()&(types.IsBoolean|types.IsString|types.IsInteger) == 0 {
		return -1
	}
	return index
}

func (s *Sink) jumping() bool {
	jumps := false
	ast.Inspect(s.body, func(visited ast.Node) bool {
		if branch, ok := visited.(*ast.BranchStmt); ok && branch.Tok == token.GOTO {
			jumps = true
		}
		return !jumps
	})
	return jumps
}

func (s *Sink) pathTo(node ast.Node) []ast.Node {
	var path, stack []ast.Node
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch {
		case visited == nil:
			stack = stack[:len(stack)-1]
			return false
		case path != nil || visited.Pos() > node.Pos() || visited.End() < node.End():
			return false
		}
		stack = append(stack, visited)
		if visited == node {
			path = slices.Clone(stack)
		}
		return true
	})
	return path
}

func inLiteral(path []ast.Node) bool {
	return slices.ContainsFunc(path, func(node ast.Node) bool {
		_, literal := node.(*ast.FuncLit)
		return literal
	})
}

func statementList(node ast.Node) []ast.Stmt {
	switch x := node.(type) {
	case *ast.BlockStmt:
		return x.List
	case *ast.CaseClause:
		return x.Body
	case *ast.CommClause:
		return x.Body
	}
	return nil
}

func commonList(a, b []ast.Node) ([]ast.Stmt, int, int) {
	for depth := 0; depth+1 < len(a) && depth+1 < len(b) && a[depth] == b[depth]; depth++ {
		if a[depth+1] == b[depth+1] {
			continue
		}
		list := statementList(a[depth])
		at := func(node ast.Node) int {
			return slices.IndexFunc(list, func(statement ast.Stmt) bool { return ast.Node(statement) == node })
		}
		return list, at(a[depth+1]), at(b[depth+1])
	}
	return nil, -1, -1
}

func (s *Sink) assigns(assignment *ast.AssignStmt, variable *types.Var) bool {
	return slices.ContainsFunc(assignment.Lhs, func(target ast.Expr) bool {
		ident, ok := ast.Unparen(target).(*ast.Ident)
		return ok && s.info.ObjectOf(ident) == variable
	})
}

func (s *Sink) blockAssigns(block *ast.BlockStmt, variable *types.Var) bool {
	return slices.ContainsFunc(block.List, func(statement ast.Stmt) bool {
		assignment, ok := statement.(*ast.AssignStmt)
		return ok && s.assigns(assignment, variable)
	})
}

// TextCalls is each call of the body, but its function literals', of a function of the module
// that has a string or an integer parameter, as Text of Kind TextCall.
func (s *Sink) TextCalls() []Text {
	var calls []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			fn := calledFunc(s.info, x)
			if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || !textParameters(fn.Signature()) {
				return true
			}
			if called := s.callText(x, map[*types.Var]bool{}); called.Kind == TextCall {
				calls = append(calls, called)
			}
		}
		return true
	})
	return calls
}

func textParameters(signature *types.Signature) bool {
	for param := range signature.Params().Variables() {
		if basic, ok := param.Type().Underlying().(*types.Basic); ok && basic.Info()&(types.IsString|types.IsInteger) != 0 {
			return true
		}
	}
	return false
}

func codeHash(fset *token.FileSet, node any) string {
	var text bytes.Buffer
	if err := printer.Fprint(&text, fset, node); err != nil {
		return ""
	}
	sum := sha256.Sum256(text.Bytes())
	return hex.EncodeToString(sum[:8])
}

func (b *builder) recordTexts() {
	info := b.pass.TypesInfo
	for _, file := range b.sources {
		b.recordTaken(file)
		for _, declared := range file.Decls {
			switch x := declared.(type) {
			case *ast.FuncDecl:
				fn, _ := info.Defs[x.Name].(*types.Func)
				if fn == nil || x.Body == nil {
					continue
				}
				sink := NewSink(info, x.Body, fn.Signature())
				sink.ReadBodies(b.bodyOf)
				recorded := TextFunc{Name: TextName(fn), Returns: sink.TextReturns(), Calls: sink.TextCalls(), Built: sink.Built(), Sent: sink.SentTexts(b.pos)}
				code := codeHash(b.pass.Fset, &ast.FuncDecl{Recv: x.Recv, Name: x.Name, Type: x.Type, Body: x.Body})
				if len(recorded.Returns) == 0 && len(recorded.Calls) == 0 && len(recorded.Built) == 0 && len(recorded.Sent) == 0 {
					b.pkg.Hashes = append(b.pkg.Hashes, TextHash{Name: recorded.Name, Code: code})
					continue
				}
				recorded.Pieces = Pieces(x.Body)
				recorded.Code = code
				b.pkg.Texts = append(b.pkg.Texts, recorded)
			case *ast.GenDecl:
				if x.Tok != token.CONST && x.Tok != token.VAR {
					continue
				}
				b.recordDeclarations(x)
			}
		}
	}
}

func (b *builder) recordTaken(file *ast.File) {
	for _, fn := range takenIn(b.pass.TypesInfo, file) {
		if !slices.Contains(b.pkg.Taken, TextName(fn)) {
			b.pkg.Taken = append(b.pkg.Taken, TextName(fn))
		}
	}
}

func takenIn(info *types.Info, file *ast.File) []*types.Func {
	callees := map[*ast.Ident]bool{}
	ast.Inspect(file, func(visited ast.Node) bool {
		if c, ok := visited.(*ast.CallExpr); ok {
			switch fun := withoutInstance(c.Fun).(type) {
			case *ast.Ident:
				callees[fun] = true
			case *ast.SelectorExpr:
				callees[fun.Sel] = true
			}
		}
		return true
	})
	var taken []*types.Func
	ast.Inspect(file, func(visited ast.Node) bool {
		ident, ok := visited.(*ast.Ident)
		if !ok || callees[ident] {
			return true
		}
		if fn, ok := info.Uses[ident].(*types.Func); ok && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
			taken = append(taken, fn)
		}
		return true
	})
	return taken
}

func (b *builder) recordDeclarations(declared *ast.GenDecl) {
	sink := NewSink(b.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for _, spec := range declared.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		code := codeHash(b.pass.Fset, &ast.GenDecl{Tok: declared.Tok, Specs: []ast.Spec{&ast.ValueSpec{Names: value.Names, Type: value.Type, Values: value.Values}}})
		for index, name := range value.Names {
			object := b.pass.TypesInfo.Defs[name]
			if object == nil {
				continue
			}
			if basic, ok := object.Type().Underlying().(*types.Basic); !ok || basic.Info()&(types.IsString|types.IsInteger) == 0 {
				continue
			}
			text := zeroText(object.Type())
			if held, ok := object.(*types.Const); ok {
				text = constText(held.Val())
			}
			var pieces []string
			if len(value.Values) == len(value.Names) {
				text = sink.Text(value.Values[index])
				pieces = Pieces(value.Values[index])
			} else if len(value.Values) > 0 {
				text = Text{Kind: TextOther, Name: "a value of a call with more than one result"}
			}
			b.pkg.Declarations = append(b.pkg.Declarations, TextDeclaration{Name: objectName(object), Code: code, Var: declared.Tok == token.VAR, Value: text, Pieces: pieces})
		}
	}
}
