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
	"maps"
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
	// TextCall is the result of a call of the module's function Name (TextName), Of what each of
	// its parameters takes: for a variadic parameter's own arguments, one TextDeps of them.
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
	// TextOther is text the census cannot render, Name saying why, and Of the dependencies it
	// can still pin.
	TextOther
	// TextField is the string field Name ("<path>.<type>.<field>") of a struct type of the module,
	// which the census admits while no function assigns it and every composite literal of the
	// module sets it to a constant (Package.FieldLiterals, Package.FieldStores).
	TextField
	// TextElem is an element of the package-level map Name ("<path>.<name>") of the module, which
	// the census admits while its literal holds only constants and no function writes it or hands
	// it on (Package.Maps, Package.MapWrites).
	TextElem
	// TextDeps is a string collection's dependencies, Of, with no scalar text to render.
	TextDeps
	// TextRef is node Value of the current recorded call's TextCallGraph.Nodes. Reading it
	// replaces the reference with that node, without an extra logical visit or call depth.
	TextRef
)

// Text is where a value that feeds a statement's text comes from, as the summary keeps it, for
// the capability census's built-statement stops (Census.Built). When is, for a return of
// TextFunc.Returns or TextFunc.Results and a value of a TextAll, what the parameters of its
// function hold wherever it is the value read (Sink.guards): a value no frame's constant arguments
// can meet is never read. Result is, for a TextCall that a package-level declaration takes one of
// several text results of, that result's number from 1 (TextFunc.Results); 0 reads TextFunc.Returns.
type Text struct {
	Kind   TextKind
	Name   string
	Value  int
	Of     []Text
	When   []TextGuard
	Result int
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
// (TextName); Code, the hash of its signature and body (codeHash); Returns, the text of its first
// string result at each return, of its string collection result where it returns no string, or of
// its first integer result where it returns neither; Results, where more than one of its results
// holds text, the text of each result at each return, nil for a result that holds none; Calls,
// each call of a function of the module that has a string or an integer parameter, its function
// literals' included, with repeated subtrees held once per call (TextCallGraph); Built, the text
// of each statement of the body's QueryRows that is no constant (Sink.Built), in the body's
// order; Sent, the text of each statement the
// body sends whose SQL is no constant (Sink.SentTexts); PinSent, SQL sent inside function
// literals, for dependency pins rather than statement-site indices; Pieces, each string literal of
// its body (Pieces); and Names, each package-level declaration of the module the text of a
// statement its body sends names (NamedDeclarations), which a pin of its code covers with it.
type TextFunc struct {
	Name, Code string
	Returns    []Text
	Calls      []TextCallGraph
	Built      []Text
	Sent       []SentText
	PinSent    []Text
	Results    [][]Text
	Pieces     []string
	Names      []string
}

// TextHash is the code hash (codeHash) of one declared function of the package that Texts does
// not keep, by TextName, and Names, each package-level declaration of the module the text of a
// statement its body sends names (NamedDeclarations): what a stop that pins the function's code
// reads it by.
type TextHash struct {
	Name, Code string
	Names      []string
}

// NamedDeclarations is the name ("<path>.<name>") of each package-level constant or variable of
// the module that the text of a statement body sends, its function literals' included, names as
// Sink.Text reads it, once, sorted: what a pin of body's code covers with that code, so that an
// edit of a statement held in such a declaration moves the pin.
func NamedDeclarations(info *types.Info, body *ast.BlockStmt, sig *types.Signature) []string {
	sink := NewSink(info, body, sig)
	held := map[string]bool{}
	var collect func(text Text)
	collect = func(text Text) {
		if text.Kind == TextDecl {
			held[text.Name] = true
		}
		for _, each := range text.Of {
			collect(each)
		}
	}
	ast.Inspect(body, func(visited ast.Node) bool {
		c, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		argument := sink.sentSQL(c)
		if argument == nil && (sink.rowRead(c) || sink.guardedStatement(c)) {
			argument = sink.statementArgument(c)
		}
		if argument != nil {
			collect(sink.Text(argument))
		}
		return true
	})
	return slices.Sorted(maps.Keys(held))
}

// TextDeclaration is a package-level constant or variable of a string, an integer, a string
// collection or a function that returns one: Name, "<path>.<name>"; Code, the hash of its
// declaration; Var, whether it is a variable; Value, the text or dependencies of its declared
// value, none for a function, whose code alone a pin covers; and its string literals (Pieces).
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
		return s.localText(ident, object, seen)
	}
	return other
}

func (s *Sink) localText(ident *ast.Ident, object *types.Var, seen map[*types.Var]bool) Text {
	if seen[object] {
		return Text{Kind: TextCycle, Name: object.Name()}
	}
	seen[object] = true
	defer delete(seen, object)
	held := s.assignmentsOf(object)
	if held.unread {
		return Text{Kind: TextOther, Name: "the local " + object.Name() + ", which the body assigns as the census cannot follow"}
	}
	all := Text{Kind: TextAll}
	if slices.Contains(s.results, object) && !slices.ContainsFunc(s.body.List, func(statement ast.Stmt) bool {
		assignment, ok := statement.(*ast.AssignStmt)
		return ok && assignment.End() <= ident.Pos() && s.assigns(assignment, object)
	}) {
		all.Of = append(all.Of, zeroText(object.Type()))
	}
	for _, each := range held.values {
		unread := Text{Kind: TextOther, Name: "the local " + object.Name() + ", which a result of a call gives"}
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
		return s.opaqueText("the call "+types.ExprString(c.Fun), c, seen)
	case report.InModule(fn.Pkg().Path()):
		if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
			return s.opaqueText("the interface call "+types.ExprString(c.Fun), c, seen)
		}
		return Text{Kind: TextCall, Name: TextName(fn), Of: s.callOperands(c, fn.Signature(), seen)}
	}
	name := fn.Pkg().Path() + "." + fn.Name()
	if name == "cmp.Or" && len(c.Args) > 1 {
		alternatives := Text{Kind: TextAll}
		for _, argument := range c.Args {
			alternatives.Of = append(alternatives.Of, s.text(argument, seen))
		}
		return alternatives
	}
	if !slices.Contains(pureTextFunctions, name) || fn.Signature().Recv() != nil {
		return s.opaqueText("the call "+types.ExprString(c.Fun), c, seen)
	}
	pure := Text{Kind: TextPure, Name: name}
	arguments := c.Args
	if name == "fmt.Sprintf" && (len(arguments) == 0 || s.info.Types[arguments[0]].Value == nil) {
		return s.opaqueText("fmt.Sprintf with a format that is no constant", c, seen)
	}
	if name == "strings.Join" && len(arguments) == 2 {
		elements, ok := s.literalElements(arguments[0])
		if !ok {
			unread := Text{Kind: TextOther, Name: "strings.Join of a slice that is no literal"}
			unread.Of = []Text{s.collectionSource(arguments[0], seen), s.text(arguments[1], seen)}
			return unread
		}
		arguments = append(slices.Clone(elements), arguments[1])
	}
	if c.Ellipsis.IsValid() {
		return s.opaqueText("a call of "+name+" that spreads a slice", c, seen)
	}
	for _, argument := range arguments {
		pure.Of = append(pure.Of, s.text(argument, seen))
	}
	return pure
}

func (s *Sink) callOperands(c *ast.CallExpr, signature *types.Signature, seen map[*types.Var]bool) []Text {
	var operands []Text
	if inner := s.Spread(c); inner != nil {
		for index := range s.info.TypeOf(inner).(*types.Tuple).Len() {
			unread := Text{Kind: TextOther, Name: "a result of " + types.ExprString(inner.Fun) + " that a call forwards"}
			operands = append(operands, s.resultText(inner, index, unread, seen))
		}
	} else {
		for _, argument := range c.Args {
			if held := s.info.TypeOf(argument); held != nil && stringCollection(held) {
				operands = append(operands, s.collectionSource(argument, seen))
			} else {
				operands = append(operands, s.text(argument, seen))
			}
		}
	}
	if selector, ok := withoutInstance(c.Fun).(*ast.SelectorExpr); ok {
		if selection := s.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			operands = operands[1:]
		}
	}
	if last := signature.Params().Len() - 1; signature.Variadic() && !c.Ellipsis.IsValid() {
		operands = append(operands[:last:last], Text{Kind: TextDeps, Of: operands[last:]})
	}
	return operands
}

func (s *Sink) opaqueText(name string, c *ast.CallExpr, seen map[*types.Var]bool) Text {
	return Text{Kind: TextOther, Name: name, Of: s.opaqueOperands(c, seen)}
}

func (s *Sink) opaqueOperands(c *ast.CallExpr, seen map[*types.Var]bool) []Text {
	if s.info.Types[c.Fun].IsBuiltin() {
		return nil
	}
	operands := c.Args
	if selector, ok := withoutInstance(c.Fun).(*ast.SelectorExpr); ok {
		if selection := s.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			operands = append(slices.Clone(operands), selector.X)
		}
	}
	var known []Text
	for _, operand := range operands {
		held := s.info.TypeOf(operand)
		switch nested, called := ast.Unparen(operand).(*ast.CallExpr); {
		case held == nil:
		case stringCollection(held):
			known = append(known, s.collectionSource(operand, seen))
		case holdsText(held):
			known = append(known, s.text(operand, seen))
		case called:
			known = append(known, s.opaqueOperands(nested, seen)...)
		}
	}
	if variable := s.objectVar(c.Fun); packageLevel(variable) && report.InModule(variable.Pkg().Path()) && textFunction(variable.Type()) {
		known = append(known, Text{Kind: TextDecl, Name: objectName(variable)})
	}
	return known
}

func (s *Sink) resultText(c *ast.CallExpr, index int, unread Text, seen map[*types.Var]bool) Text {
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
		unread.Of = s.opaqueOperands(c, seen)
		return unread
	}
	if primaryResult(slices.Collect(fn.Signature().Results().Variables())) != index {
		return unread
	}
	return s.callText(c, seen)
}

func (s *Sink) declaredText(c *ast.CallExpr, index int) Text {
	unread := Text{Kind: TextOther, Name: "a value of a call with more than one result"}
	seen := map[*types.Var]bool{}
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
		unread.Of = s.opaqueOperands(c, seen)
		return unread
	}
	results := slices.Collect(fn.Signature().Results().Variables())
	if !holdsText(results[index].Type()) {
		return unread
	}
	called := s.callText(c, seen)
	if called.Kind == TextCall && countTexts(results) > 1 {
		called.Result = index + 1
	}
	return called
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

// TextReturns is the text of TextFunc.Returns, but a string collection's (collectionDependencies),
// at each of the body's returns, but its function literals', each with what the parameters hold
// where it runs (pathGuards); a return of one call's results takes that call's result
// (resultText), and a return that lists no result is unread text.
func (s *Sink) TextReturns() []Text {
	index := primaryResult(s.results)
	if index < 0 {
		return nil
	}
	return s.returnTexts(index, s.Text)
}

func (s *Sink) resultTexts() [][]Text {
	if countTexts(s.results) < 2 {
		return nil
	}
	texts := make([][]Text, len(s.results))
	for index, result := range s.results {
		if !holdsText(result.Type()) {
			continue
		}
		texts[index] = s.returnTexts(index, func(expression ast.Expr) Text {
			if stringCollection(result.Type()) {
				return s.collectionSource(expression, map[*types.Var]bool{})
			}
			if ident, ok := ast.Unparen(expression).(*ast.Ident); ok {
				if variable, ok := s.info.Uses[ident].(*types.Var); ok && slices.Contains(s.results, variable) {
					return s.localText(ident, variable, map[*types.Var]bool{})
				}
			}
			return s.Text(expression)
		})
	}
	return texts
}

func (s *Sink) returnTexts(index int, read func(ast.Expr) Text) []Text {
	var texts []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			text := Text{Kind: TextOther, Name: "a return that lists no result"}
			switch {
			case len(x.Results) == len(s.results):
				text = read(x.Results[index])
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

func primaryResult(results []*types.Var) int {
	if index := slices.IndexFunc(results, func(result *types.Var) bool { return isString(result.Type()) }); index >= 0 {
		return index
	}
	if slices.ContainsFunc(results, func(result *types.Var) bool { return stringCollection(result.Type()) }) {
		return -1
	}
	return slices.IndexFunc(results, func(result *types.Var) bool { return isInt(result.Type()) })
}

func holdsText(t types.Type) bool {
	return isString(t) || isInt(t) || stringCollection(t)
}

func countTexts(results []*types.Var) int {
	count := 0
	for _, result := range results {
		if holdsText(result.Type()) {
			count++
		}
	}
	return count
}

func textFunction(t types.Type) bool {
	signature, ok := t.Underlying().(*types.Signature)
	return ok && countTexts(slices.Collect(signature.Results().Variables())) > 0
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
				recorded := TextFunc{Name: TextName(fn), Returns: sink.TextReturns(), Results: sink.resultTexts(), Calls: sink.TextCalls(), Built: sink.Built(), Sent: sink.SentTexts(b.pos),
					PinSent: sink.pinSentTexts(), Names: NamedDeclarations(info, x.Body, fn.Signature())}
				if len(recorded.Returns) == 0 && slices.ContainsFunc(sink.results, func(result *types.Var) bool { return stringCollection(result.Type()) }) {
					recorded.Returns = []Text{sink.collectionDependencies()}
				}
				code := codeHash(b.pass.Fset, &ast.FuncDecl{Recv: x.Recv, Name: x.Name, Type: x.Type, Body: x.Body})
				if len(recorded.Returns) == 0 && len(recorded.Calls) == 0 && len(recorded.Built) == 0 && len(recorded.Sent) == 0 && len(recorded.PinSent) == 0 {
					b.pkg.Hashes = append(b.pkg.Hashes, TextHash{Name: recorded.Name, Code: code, Names: recorded.Names})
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
			function := textFunction(object.Type())
			if !holdsText(object.Type()) && !function {
				continue
			}
			text := zeroText(object.Type())
			if held, ok := object.(*types.Const); ok {
				text = constText(held.Val())
			}
			var pieces []string
			if len(value.Values) == len(value.Names) {
				if stringCollection(object.Type()) {
					text = sink.collectionSource(value.Values[index], map[*types.Var]bool{})
				} else if !function {
					text = sink.Text(value.Values[index])
				}
				pieces = Pieces(value.Values[index])
			} else if len(value.Values) > 0 {
				if c, ok := ast.Unparen(value.Values[0]).(*ast.CallExpr); ok {
					text = sink.declaredText(c, index)
				} else {
					text = Text{Kind: TextOther, Name: "a value of a call with more than one result"}
				}
				pieces = Pieces(value.Values[0])
			}
			if function {
				text = Text{Kind: TextDeps}
			}
			b.pkg.Declarations = append(b.pkg.Declarations, TextDeclaration{Name: objectName(object), Code: code, Var: declared.Tok == token.VAR, Value: text, Pieces: pieces})
		}
	}
}

func stringCollection(t types.Type) bool {
	switch held := t.Underlying().(type) {
	case *types.Array:
		return isString(held.Elem())
	case *types.Slice:
		return isString(held.Elem())
	}
	return false
}

func (s *Sink) collectionDependencies() Text {
	text := Text{Kind: TextDeps}
	seen := map[*types.Var]bool{}
	index := slices.IndexFunc(s.results, func(result *types.Var) bool { return stringCollection(result.Type()) })
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			switch {
			case len(x.Results) == len(s.results):
				text.Of = append(text.Of, s.collectionSource(x.Results[index], seen))
			case len(x.Results) == 1:
				text.Of = append(text.Of, s.collectionSource(x.Results[0], seen))
			default:
				text.Of = append(text.Of, Text{Kind: TextOther, Name: "a string collection return that lists no result"})
			}
		}
		return true
	})
	return text
}

func (s *Sink) collectionSource(expression ast.Expr, seen map[*types.Var]bool) Text {
	text := Text{Kind: TextDeps}
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if x.Name == "nil" && s.info.Uses[x] == types.Universe.Lookup("nil") {
			return text
		}
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok || !stringCollection(variable.Type()) || packageLevel(variable) {
			return s.text(expression, seen)
		}
		if seen[variable] {
			return text
		}
		seen[variable] = true
		defer delete(seen, variable)
		parameter := slices.Contains(s.params, variable)
		if parameter {
			text.Of = append(text.Of, s.text(expression, seen))
		} else if variable != s.recv && !slices.Contains(s.results, variable) && (variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End()) {
			text.Of = append(text.Of, Text{Kind: TextOther, Name: "the captured string collection " + variable.Name()})
		}
		if s.assignmentsOf(variable).unread {
			text.Of = append(text.Of, Text{Kind: TextOther, Name: "the local " + variable.Name() + ", whose collection stores the census cannot follow"})
		}
		root := func(expression ast.Expr) *types.Var {
			return collectionAlias(s.info, expression)
		}
		aliases := map[*types.Var]bool{variable: true}
		for changed := true; changed; {
			changed = false
			link := func(target, value ast.Expr) {
				alias := root(target)
				if alias != nil && !packageLevel(alias) && stringCollection(alias.Type()) && aliases[root(value)] && !aliases[alias] {
					aliases[alias] = true
					changed = true
				}
			}
			ast.Inspect(s.body, func(visited ast.Node) bool {
				switch store := visited.(type) {
				case *ast.AssignStmt:
					if len(store.Lhs) == len(store.Rhs) {
						for index, target := range store.Lhs {
							link(target, store.Rhs[index])
						}
					}
				case *ast.ValueSpec:
					if len(store.Names) == len(store.Values) {
						for index, name := range store.Names {
							link(name, store.Values[index])
						}
					}
				}
				return true
			})
		}
		add := func(value ast.Expr) {
			text.Of = append(text.Of, s.collectionSource(value, seen))
		}
		ast.Inspect(s.body, func(visited ast.Node) bool {
			switch store := visited.(type) {
			case *ast.AssignStmt:
				for index, target := range store.Lhs {
					if !aliases[root(target)] {
						continue
					}
					switch {
					case len(store.Rhs) == len(store.Lhs):
						add(store.Rhs[index])
					case len(store.Rhs) == 1:
						add(store.Rhs[0])
					}
				}
				if len(store.Rhs) == len(store.Lhs) {
					for index, value := range store.Rhs {
						source := root(value)
						held := s.info.TypeOf(value)
						if !aliases[source] || held == nil {
							continue
						}
						if _, basic := held.Underlying().(*types.Basic); basic {
							continue
						}
						target := root(store.Lhs[index])
						if target == nil || packageLevel(target) || !aliases[target] {
							text.Of = append(text.Of, Text{Kind: TextOther, Name: "the store of the local string collection " + variable.Name(),
								Of: []Text{s.collectionSource(value, seen)}})
						}
					}
				}
			case *ast.ValueSpec:
				for index, name := range store.Names {
					if !aliases[root(name)] {
						continue
					}
					if len(store.Values) == len(store.Names) {
						add(store.Values[index])
					} else if len(store.Values) == 1 {
						add(store.Values[0])
					}
				}
				if len(store.Values) == len(store.Names) {
					for index, value := range store.Values {
						source := root(value)
						held := s.info.TypeOf(value)
						if !aliases[source] || held == nil {
							continue
						}
						if _, basic := held.Underlying().(*types.Basic); basic {
							continue
						}
						target := root(store.Names[index])
						if target == nil || packageLevel(target) || !aliases[target] {
							text.Of = append(text.Of, Text{Kind: TextOther, Name: "the store of the local string collection " + variable.Name(),
								Of: []Text{s.collectionSource(value, seen)}})
						}
					}
				}
			case *ast.SendStmt:
				if aliases[root(store.Value)] {
					text.Of = append(text.Of, Text{Kind: TextOther, Name: "the send of the local string collection " + variable.Name()})
				}
			case *ast.RangeStmt:
				if aliases[root(store.Value)] {
					add(store.X)
				}
			case *ast.CallExpr:
				if held := s.info.Types[store.Fun]; held.IsType() {
					return true
				}
				if fun, ok := ast.Unparen(store.Fun).(*ast.Ident); ok {
					if builtin, ok := s.info.Uses[fun].(*types.Builtin); ok {
						if builtin.Name() == "copy" && len(store.Args) == 2 && aliases[root(store.Args[0])] {
							add(store.Args[1])
						}
						return true
					}
				}
				shared := func(argument ast.Expr) bool {
					if !aliases[root(argument)] {
						return false
					}
					held := s.info.TypeOf(argument)
					if held == nil {
						return true
					}
					_, basic := held.Underlying().(*types.Basic)
					return !basic
				}
				passed := slices.ContainsFunc(store.Args, shared)
				if selected, ok := ast.Unparen(store.Fun).(*ast.SelectorExpr); ok && aliases[root(selected.X)] {
					passed = true
				}
				if !passed {
					break
				}
				if fn := calledFunc(s.info, store); fn != nil && fn.Pkg() != nil {
					if fn.Pkg().Path() == "slices" && (fn.Name() == "Clone" || fn.Name() == "Clip" || fn.Name() == "Sort") ||
						fn.Pkg().Path() == "strings" && fn.Name() == "Join" {
						break
					}
				}
				unpinned := !s.collectionReadOnlyCall(store, aliases, map[*types.Func]bool{})
				if !unpinned {
					break
				}
				text.Of = append(text.Of, Text{Kind: TextOther, Name: "the call " + types.ExprString(store.Fun) +
					", which may change the local string collection " + variable.Name(), Of: []Text{s.callText(store, seen)}})
			case *ast.UnaryExpr:
				if store.Op == token.AND && aliases[root(store.X)] {
					text.Of = append(text.Of, Text{Kind: TextOther, Name: "the address of the local string collection " + variable.Name()})
				}
			}
			return true
		})
		if parameter && len(text.Of) == 1 {
			return text.Of[0]
		}
		return text
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			text.Of = append(text.Of, s.collectionSource(element, seen))
		}
		return text
	case *ast.SliceExpr:
		return s.collectionSource(x.X, seen)
	case *ast.CallExpr:
		if held := s.info.Types[x.Fun]; held.IsType() && len(x.Args) == 1 {
			return s.collectionSource(x.Args[0], seen)
		}
		if fun, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
			if builtin, ok := s.info.Uses[fun].(*types.Builtin); ok {
				switch builtin.Name() {
				case "make":
					return text
				case "append":
					for _, argument := range x.Args {
						text.Of = append(text.Of, s.collectionSource(argument, seen))
					}
					return text
				}
			}
		}
		fn := calledFunc(s.info, x)
		if fn != nil && fn.Signature().Results().Len() > 1 {
			textResults := 0
			for result := range fn.Signature().Results().Variables() {
				if isString(result.Type()) || stringCollection(result.Type()) {
					textResults++
				}
			}
			if textResults > 1 {
				return Text{Kind: TextOther, Name: "the string collection result of " + types.ExprString(x.Fun) +
					", whose result index the census cannot follow", Of: []Text{s.callText(x, seen)}}
			}
		}
		if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "slices" && (fn.Name() == "Clone" || fn.Name() == "Clip") && len(x.Args) == 1 {
			return s.collectionSource(x.Args[0], seen)
		}
		return s.text(x, seen)
	default:
		return s.text(expression, seen)
	}
}

func collectionAlias(info *types.Info, expression ast.Expr) *types.Var {
	for expression != nil {
		switch x := ast.Unparen(expression).(type) {
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			return variable
		case *ast.SelectorExpr:
			if variable, ok := info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
				return variable
			}
			expression = x.X
		case *ast.IndexExpr:
			expression = x.X
		case *ast.IndexListExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return nil
			}
			expression = x.X
		case *ast.StarExpr:
			expression = x.X
		case *ast.TypeAssertExpr:
			expression = x.X
		case *ast.CallExpr:
			if fun, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
				if builtin, ok := info.Uses[fun].(*types.Builtin); ok && builtin.Name() == "append" && len(x.Args) > 0 {
					expression = x.Args[0]
					continue
				}
			}
			if len(x.Args) != 1 {
				return nil
			}
			if held := info.Types[x.Fun]; held.IsType() {
				expression = x.Args[0]
				continue
			}
			fn := calledFunc(info, x)
			if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "slices" || fn.Name() != "Clip" {
				return nil
			}
			expression = x.Args[0]
		default:
			return nil
		}
	}
	return nil
}

func (s *Sink) collectionReadOnlyCall(c *ast.CallExpr, aliases map[*types.Var]bool, entered map[*types.Func]bool) bool {
	heldType := s.info.TypeOf(c.Fun)
	if heldType == nil {
		return false
	}
	signature, _ := heldType.Underlying().(*types.Signature)
	if signature == nil {
		return false
	}
	if selected, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && aliases[collectionAlias(s.info, selected.X)] {
		return false
	}
	var passed []int
	for index, argument := range c.Args {
		if !aliases[collectionAlias(s.info, argument)] {
			continue
		}
		held := s.info.TypeOf(argument)
		if held == nil {
			passed = append(passed, index)
			continue
		}
		if _, basic := held.Underlying().(*types.Basic); !basic {
			passed = append(passed, index)
		}
	}
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	if fn.Pkg().Path() == "slices" && slices.Contains([]string{"Clone", "Clip", "Contains", "Index", "Equal"}, fn.Name()) ||
		fn.Pkg().Path() == "strings" && fn.Name() == "Join" {
		return true
	}
	if !report.InModule(fn.Pkg().Path()) || s.bodies == nil || entered[fn] || len(entered) >= 16 {
		return false
	}
	body := s.bodies(fn)
	if body == nil {
		return false
	}
	entered[fn] = true
	defer delete(entered, fn)
	callee := NewSink(s.info, body, fn.Signature())
	callee.ReadBodies(s.bodies)
	shared := map[*types.Var]bool{}
	for _, index := range passed {
		if signature.Variadic() && index >= signature.Params().Len()-1 {
			index = signature.Params().Len() - 1
		}
		if index >= len(callee.params) {
			return false
		}
		shared[callee.params[index]] = true
	}
	for changed := true; changed; {
		changed = false
		link := func(target, value ast.Expr) {
			variable := collectionAlias(s.info, target)
			if variable != nil && !packageLevel(variable) && stringCollection(variable.Type()) && shared[collectionAlias(s.info, value)] && !shared[variable] {
				shared[variable] = true
				changed = true
			}
		}
		ast.Inspect(body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for index, target := range x.Lhs {
						link(target, x.Rhs[index])
					}
				}
			case *ast.ValueSpec:
				if len(x.Names) == len(x.Values) {
					for index, target := range x.Names {
						link(target, x.Values[index])
					}
				}
			}
			return true
		})
	}
	readOnly := true
	ast.Inspect(body, func(visited ast.Node) bool {
		if !readOnly {
			return false
		}
		shares := func(expression ast.Expr) bool {
			return expression != nil && shared[collectionAlias(s.info, expression)]
		}
		escaped := func(expression ast.Expr) bool {
			if expression == nil || s.info.TypeOf(expression) == nil {
				return false
			}
			_, basic := s.info.TypeOf(expression).Underlying().(*types.Basic)
			return !basic && shares(expression)
		}
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if shares(target) {
					if _, ident := ast.Unparen(target).(*ast.Ident); !ident {
						readOnly = false
					}
				}
				if len(x.Rhs) == len(x.Lhs) && escaped(x.Rhs[index]) {
					variable := collectionAlias(s.info, target)
					if variable == nil || packageLevel(variable) || !shared[variable] {
						readOnly = false
					}
				}
			}
		case *ast.ValueSpec:
			if len(x.Values) == len(x.Names) {
				for index, value := range x.Values {
					if escaped(value) {
						variable := collectionAlias(s.info, x.Names[index])
						if variable == nil || packageLevel(variable) || !shared[variable] {
							readOnly = false
						}
					}
				}
			}
		case *ast.UnaryExpr:
			readOnly = x.Op != token.AND || !shares(x.X)
		case *ast.SendStmt:
			readOnly = !escaped(x.Value)
		case *ast.ReturnStmt:
			readOnly = !slices.ContainsFunc(x.Results, escaped)
		case *ast.CompositeLit:
			for _, element := range x.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					element = pair.Value
				}
				if escaped(element) {
					readOnly = false
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				readOnly = !shares(x.Key) && !shares(x.Value)
			}
		case *ast.CallExpr:
			if held := s.info.Types[x.Fun]; held.IsType() {
				break
			}
			if fun, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
				if builtin, ok := s.info.Uses[fun].(*types.Builtin); ok {
					switch builtin.Name() {
					case "copy", "clear":
						readOnly = len(x.Args) == 0 || !shares(x.Args[0])
					case "append":
						readOnly = len(x.Args) == 0 || !shares(x.Args[0])
						for index, argument := range x.Args {
							if index > 0 && escaped(argument) && !(x.Ellipsis.IsValid() && index == len(x.Args)-1) {
								readOnly = false
							}
						}
					}
					break
				}
			}
			if slices.ContainsFunc(x.Args, escaped) {
				readOnly = callee.collectionReadOnlyCall(x, shared, entered)
			}
			if selected, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && shares(selected.X) {
				readOnly = false
			}
		}
		return readOnly
	})
	return readOnly
}
