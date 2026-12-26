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
	"strings"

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
	// TextCall is the result of a module function Name (TextName). Of has one entry per
	// declaration parameter, without the receiver; a nonspread variadic tail is one TextDeps.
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
)

// Text is where a value that feeds a statement's text comes from, as the summary keeps it, for
// the capability census's built-statement stops (Census.Built). When is, for a return of
// TextFunc.Returns and a value of a TextAll, what the parameters of its function hold wherever it
// is the value read (Sink.guards): a value no frame's constant arguments can meet is never read.
// Unpinned marks a failed dependency proof rather than an opaque runtime value. Result selects
// a declaration result of TextCall, one-based; zero reads the function's primary Returns.
// ProofOnly keeps evaluated dependency evidence without treating its value as statement text.
type Text struct {
	Kind        TextKind
	Name        string
	Value       int
	Of          []Text
	When        []TextGuard
	Unpinned    bool
	Result      int
	ProofOnly   bool
	Obligations []CollectionObligation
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
// (TextName); Code, the hash of its signature and body (codeHash); Returns, the primary string,
// integer or collection result at each return; Results, declaration result slots (nil unsupported);
// Calls, module calls with text-bearing parameters, including those inside function literals;
// Built, the text of each statement of the body's
// QueryRows that is no constant (Sink.Built), in the body's order; Sent, the text of each
// statement the body sends whose SQL is no constant (Sink.SentTexts); PinSent, SQL sent inside
// function literals, for dependency pins rather than statement-site indices; Pieces, each string
// literal of its body (Pieces); and Names, each package-level declaration of the module the text of
// a statement its body sends names (NamedDeclarations), which a pin of its code covers with it.
type TextFunc struct {
	Name, Code string
	Returns    []Text
	Calls      []Text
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
// collection or a function returning one: Name, "<path>.<name>"; Code, the hash of its declaration;
// Var, whether it is a variable; its value's text dependencies; and its string literals (Pieces).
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
	return s.text(expression, newTextWalk())
}

type textWalk struct {
	vars      map[*types.Var]bool
	mutations map[*ast.CallExpr]bool
	active    map[*ast.CallExpr]bool
	left      int
}

func newTextWalk() *textWalk {
	return &textWalk{vars: map[*types.Var]bool{}, mutations: map[*ast.CallExpr]bool{}, active: map[*ast.CallExpr]bool{}, left: 1 << 14}
}

func (s *Sink) textBound(expression ast.Expr, seen *textWalk) (Text, bool) {
	if seen.left > 0 {
		seen.left--
		return Text{}, false
	}
	text := Text{Kind: TextOther, Name: "text whose dependencies exceed the summary's traversal bound", Unpinned: true}
	if call, ok := ast.Unparen(expression).(*ast.CallExpr); ok {
		if fn := calledFunc(s.info, call); fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
			text.Of = []Text{{Kind: TextCall, Name: TextName(fn)}}
		}
	}
	return text, true
}

func (s *Sink) text(expression ast.Expr, seen *textWalk) Text {
	if bounded, exhausted := s.textBound(expression, seen); exhausted {
		return bounded
	}
	other := Text{Kind: TextOther, Name: "the value " + types.ExprString(expression)}
	if textFunction(s.info.TypeOf(expression)) {
		return s.functionText(expression, seen)
	}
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
		if held := s.info.TypeOf(x); held != nil && !textResultType(held) {
			if _, tuple := held.(*types.Tuple); !tuple {
				return s.opaqueText(x, seen)
			}
		}
		if fn := calledFunc(s.info, x); fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) &&
			fn.Signature().Results().Len() == 1 && !textResultType(fn.Signature().Results().At(0).Type()) {
			if receiver := fn.Signature().Recv(); receiver == nil || !types.IsInterface(receiver.Type()) {
				unread := Text{Kind: TextOther, Name: "a call whose primary result the census cannot follow", Unpinned: true}
				return s.resultText(x, 0, unread, seen)
			}
		}
		return s.callText(x, seen)
	}
	return other
}

func (s *Sink) identText(ident *ast.Ident, seen *textWalk, other Text) Text {
	return s.objectText(ident, s.info.Uses[ident], seen, other)
}

func (s *Sink) objectText(ident *ast.Ident, object types.Object, seen *textWalk, other Text) Text {
	switch object := object.(type) {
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
			return Text{Kind: TextOther, Name: "the parameter " + object.Name() + ", which the body assigns",
				Unpinned: nestedTextCollection(object.Type())}
		case !slices.Contains(s.results, object) && (object.Pos() < s.body.Pos() || object.Pos() >= s.body.End()) || packageLevel(object):
			return Text{Kind: TextOther, Name: "the variable " + object.Name()}
		}
		if seen.vars[object] {
			return Text{Kind: TextCycle, Name: object.Name()}
		}
		seen.vars[object] = true
		defer delete(seen.vars, object)
		held := s.assignmentsOf(object)
		if held.unread {
			return Text{Kind: TextOther, Name: "the local " + object.Name() + ", which the body assigns as the census cannot follow",
				Unpinned: nestedTextCollection(object.Type())}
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

func (s *Sink) declarationOperands(c *ast.CallExpr, signature *types.Signature, visit func(int, ast.Expr, int)) {
	offset := 0
	if selector, ok := withoutInstance(c.Fun).(*ast.SelectorExpr); ok {
		if selection := s.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			offset = 1
		}
	}
	operand := 0
	add := func(expression ast.Expr, result int) {
		index := operand - offset
		operand++
		if signature.Variadic() && index >= signature.Params().Len()-1 {
			index = signature.Params().Len() - 1
		}
		visit(index, expression, result)
	}
	for _, argument := range c.Args {
		if tuple, ok := s.info.TypeOf(argument).(*types.Tuple); ok && len(c.Args) == 1 {
			for index := range tuple.Len() {
				add(argument, index)
			}
		} else {
			add(argument, -1)
		}
	}
}

func (s *Sink) callReceiver(c *ast.CallExpr) ast.Expr {
	selector, ok := withoutInstance(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := s.info.Selections[selector]
	if selection == nil {
		return nil
	}
	switch selection.Kind() {
	case types.MethodVal:
		return selector.X
	case types.MethodExpr:
		if len(c.Args) > 0 {
			return c.Args[0]
		}
	}
	return nil
}

func (s *Sink) callOperands(c *ast.CallExpr, signature *types.Signature, seen *textWalk) []Text {
	var operands []Text
	s.declarationOperands(c, signature, func(index int, argument ast.Expr, result int) {
		if index < 0 {
			return
		}
		var value Text
		if result >= 0 {
			value = Text{Kind: TextOther, Name: "a forwarded result whose text the census cannot follow"}
			tuple := s.info.TypeOf(argument).(*types.Tuple)
			if call, ok := ast.Unparen(argument).(*ast.CallExpr); ok && textOperand(tuple.At(result).Type()) {
				value = s.resultText(call, result, value, seen)
			}
		} else if textFunction(s.info.TypeOf(argument)) {
			value = s.functionText(argument, seen)
		} else if !textOperand(s.info.TypeOf(argument)) {
			value = s.opaqueText(argument, seen)
		} else if held := s.info.TypeOf(argument); held != nil && stringCollection(held) {
			value = s.collectionSource(argument, seen)
		} else {
			value = s.argumentText(argument, seen)
		}
		if signature.Variadic() && !c.Ellipsis.IsValid() && index == signature.Params().Len()-1 {
			if len(operands) == index {
				operands = append(operands, Text{Kind: TextDeps})
			}
			operands[index].Of = append(operands[index].Of, value)
		} else {
			operands = append(operands, value)
		}
	})
	if signature.Variadic() && !c.Ellipsis.IsValid() && len(operands) < signature.Params().Len() {
		operands = append(operands, Text{Kind: TextDeps})
	}
	return operands
}

func (s *Sink) callText(c *ast.CallExpr, seen *textWalk) Text {
	if bounded, exhausted := s.textBound(c, seen); exhausted {
		return bounded
	}
	if t, ok := s.info.Types[c.Fun]; ok && t.IsType() && len(c.Args) == 1 {
		if held := s.info.TypeOf(c.Args[0]); held != nil && stringCollection(held) {
			return s.collectionSource(c.Args[0], seen)
		}
		return s.text(c.Args[0], seen)
	}
	fn := calledFunc(s.info, c)
	switch {
	case fn == nil || fn.Pkg() == nil:
		other := Text{Kind: TextOther, Name: "the call " + types.ExprString(c.Fun)}
		if !seen.active[c] {
			seen.active[c] = true
			defer delete(seen.active, c)
			var signature *types.Signature
			if held := s.info.TypeOf(c.Fun); held != nil {
				signature, _ = held.Underlying().(*types.Signature)
			}
			if signature != nil {
				other.Of = s.callOperands(c, signature, seen)
				if fn == nil && !s.info.Types[c.Fun].IsBuiltin() && textFunction(s.info.TypeOf(c.Fun)) {
					other.Of = append(other.Of, s.functionText(c.Fun, seen))
				}
			} else {
				for _, argument := range c.Args {
					other.Of = append(other.Of, s.argumentText(argument, seen))
				}
			}
			for _, argument := range c.Args {
				if held := s.info.TypeOf(argument); held != nil && stringCollection(held) {
					if variable := collectionAlias(s.info, argument); variable != nil && s.collectionOwner.Path != "" {
						other.Obligations = append(other.Obligations, s.collectionObligation(variable))
					}
				}
			}
		}
		return other
	case report.InModule(fn.Pkg().Path()):
		if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
			return Text{Kind: TextOther, Name: "the interface call " + types.ExprString(c.Fun)}
		}
		return Text{Kind: TextCall, Name: TextName(fn), Of: s.callOperands(c, fn.Signature(), seen)}
	}
	name := fn.Pkg().Path() + "." + fn.Name()
	if name == "cmp.Or" {
		alternatives := Text{Kind: TextAll}
		s.declarationOperands(c, fn.Signature(), func(index int, argument ast.Expr, result int) {
			if result >= 0 {
				unread := Text{Kind: TextOther, Name: "a cmp.Or operand whose result the census cannot follow", Unpinned: true}
				if call, ok := ast.Unparen(argument).(*ast.CallExpr); ok {
					alternatives.Of = append(alternatives.Of, s.resultText(call, result, unread, seen))
				} else {
					alternatives.Of = append(alternatives.Of, unread)
				}
			} else if c.Ellipsis.IsValid() {
				if literal, ok := ast.Unparen(argument).(*ast.CompositeLit); ok {
					for _, element := range literal.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							element = pair.Value
						}
						alternatives.Of = append(alternatives.Of, s.argumentText(element, seen))
					}
				} else {
					alternatives.Of = append(alternatives.Of, s.collectionSource(argument, seen), zeroText(s.info.TypeOf(c)))
				}
			} else {
				alternatives.Of = append(alternatives.Of, s.argumentText(argument, seen))
			}
		})
		if len(alternatives.Of) == 0 {
			return zeroText(s.info.TypeOf(c))
		}
		return alternatives
	}
	if !slices.Contains(pureTextFunctions, name) || fn.Signature().Recv() != nil {
		other := Text{Kind: TextOther, Name: "the call " + types.ExprString(c.Fun)}
		other.Of = s.callOperands(c, fn.Signature(), seen)
		if receiver := s.callReceiver(c); receiver != nil {
			other.Of = append(other.Of, s.argumentText(receiver, seen))
		}
		return other
	}
	pure := Text{Kind: TextPure, Name: name}
	arguments := c.Args
	if name == "fmt.Sprintf" && (len(arguments) == 0 || s.info.Types[arguments[0]].Value == nil) {
		return Text{Kind: TextOther, Name: "fmt.Sprintf with a format that is no constant"}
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
		return Text{Kind: TextOther, Name: "a call of " + name + " that spreads a slice"}
	}
	for _, argument := range arguments {
		pure.Of = append(pure.Of, s.text(argument, seen))
	}
	return pure
}

func (s *Sink) argumentText(expression ast.Expr, seen *textWalk) Text {
	if textResultType(s.info.TypeOf(expression)) {
		return s.text(expression, seen)
	}
	if textOperand(s.info.TypeOf(expression)) {
		if elements, ok := s.SpreadElements(expression); ok {
			dependencies := Text{Kind: TextDeps}
			for _, element := range elements {
				dependencies.Of = append(dependencies.Of, s.collectionSource(element, seen))
			}
			if variable := s.localOf(expression); variable != nil {
				if s.collectionEffects == nil || s.collectionOwner.Path == "" {
					return Text{Kind: TextOther, Name: "a spread collection whose storage the census cannot pin", Unpinned: true}
				}
				dependencies.Obligations = []CollectionObligation{s.collectionObligation(variable)}
			}
			return dependencies
		}
	}
	if ident, ok := ast.Unparen(expression).(*ast.Ident); ok {
		if variable, ok := s.info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
			return s.text(expression, seen)
		}
	}
	if call, ok := ast.Unparen(expression).(*ast.CallExpr); ok && len(call.Args) == 1 && s.info.Types[call.Fun].IsType() {
		if held := s.info.TypeOf(call.Args[0]); held != nil && stringCollection(held) {
			return s.collectionSource(call.Args[0], seen)
		}
		return s.argumentText(call.Args[0], seen)
	}
	return s.opaqueText(expression, seen)
}

func (s *Sink) functionText(expression ast.Expr, seen *textWalk) Text {
	if bounded, exhausted := s.textBound(expression, seen); exhausted {
		return bounded
	}
	unread := Text{Kind: TextOther, Name: "the function value " + types.ExprString(expression) +
		", whose returned text the census cannot follow", Unpinned: true}
	if variable := s.objectVar(expression); packageLevel(variable) {
		if variable.Pkg() != nil && report.InModule(variable.Pkg().Path()) {
			return Text{Kind: TextDecl, Name: objectName(variable)}
		}
		return unread
	}
	if ident, ok := withoutInstance(expression).(*ast.Ident); ok {
		if variable, ok := s.info.Uses[ident].(*types.Var); ok {
			if index := slices.Index(s.params, variable); index >= 0 && s.unassigned(index) {
				return Text{Kind: TextParam, Value: index}
			}
			if variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End() || seen.vars[variable] {
				return unread
			}
			seen.vars[variable] = true
			defer delete(seen.vars, variable)
			held := s.assignmentsOf(variable)
			if held.unread || len(held.values) != 1 || held.values[0].value == nil {
				return unread
			}
			return s.functionText(held.values[0].value, seen)
		}
	}
	literal, fn := s.FuncValue(expression)
	if literal != nil {
		signature, _ := s.info.TypeOf(literal).(*types.Signature)
		if signature == nil || !textFunction(signature) {
			return unread
		}
		if len(literal.Body.List) != 1 {
			return unread
		}
		if _, ok := literal.Body.List[0].(*ast.ReturnStmt); !ok {
			return unread
		}
		nested := s.literalSink(literal)
		returned := nested.textResultUnder(0, seen)
		if len(returned) == 0 {
			return unread
		}
		text := Text{Kind: TextDeps}
		for _, result := range returned {
			text.Of = append(text.Of, s.bindLiteralTextUnder(literal, result, seen))
		}
		return text
	}
	if fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) && fn.Signature().Recv() == nil && textFunction(fn.Signature()) {
		return Text{Kind: TextCall, Name: TextName(fn)}
	}
	return unread
}

func (s *Sink) resultText(c *ast.CallExpr, index int, unread Text, seen *textWalk) Text {
	if bounded, exhausted := s.textBound(c, seen); exhausted {
		return bounded
	}
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
		return unread
	}
	results := fn.Signature().Results()
	if index < 0 || index >= results.Len() {
		return unread
	}
	supported := textResultType(results.At(index).Type())
	if !supported {
		concrete := s.info.TypeOf(c)
		if tuple, ok := concrete.(*types.Tuple); ok {
			concrete = tuple.At(index).Type()
		}
		if !textResultType(concrete) {
			return unread
		}
	}
	called := s.callText(c, seen)
	if called.Kind != TextCall {
		if hardText(called) {
			return called
		}
		return unread
	}
	if results.Len() > 1 {
		called.Result = index + 1
	}
	if !supported || results.Len() > 1 && s.unfollowedResult(fn) {
		return Text{Kind: TextOther, Name: "the result of " + types.ExprString(c.Fun) +
			", whose declaration result the census cannot follow", Of: []Text{called}, Unpinned: true}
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

// TextReturns is the text of the function's first string result, or its first integer or
// collection result when it has no string result, with the conditions at each return.
func (s *Sink) TextReturns() []Text {
	if index := primaryTextResult(s.results); index >= 0 {
		return s.textResult(index)
	}
	return nil
}

func primaryTextResult(results []*types.Var) int {
	for _, accepts := range []func(types.Type) bool{isString, isInt, stringCollection} {
		if index := slices.IndexFunc(results, func(result *types.Var) bool { return accepts(result.Type()) }); index >= 0 {
			return index
		}
	}
	return -1
}

func textResultType(t types.Type) bool {
	return t != nil && (isString(t) || isInt(t) || stringCollection(t))
}

func textFunction(t types.Type) bool {
	if t == nil {
		return false
	}
	signature, ok := t.Underlying().(*types.Signature)
	return ok && signature.Results().Len() == 1 && textResultType(signature.Results().At(0).Type())
}

func textOperand(t types.Type) bool {
	if textResultType(t) {
		return true
	}
	if t != nil {
		switch held := t.Underlying().(type) {
		case *types.Interface:
			return held.NumMethods() == 0
		case *types.Slice:
			return textResultType(held.Elem())
		}
	}
	return false
}

func nestedTextCollection(t types.Type) bool {
	if t == nil {
		return false
	}
	held, ok := t.Underlying().(*types.Slice)
	return ok && stringCollection(held.Elem())
}

func (s *Sink) textResult(index int) []Text {
	return s.textResultUnder(index, nil)
}

func (s *Sink) textResultUnder(index int, walk *textWalk) []Text {
	var texts []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			text := Text{Kind: TextOther, Name: "a return whose result the census cannot follow", Unpinned: true}
			seen := walk
			if seen == nil {
				seen = newTextWalk()
			}
			switch {
			case len(x.Results) == len(s.results):
				expression := x.Results[index]
				if stringCollection(s.results[index].Type()) {
					text = s.collectionSource(expression, seen)
				} else {
					text = s.text(expression, seen)
				}
			case len(x.Results) == 1:
				if call, ok := ast.Unparen(x.Results[0]).(*ast.CallExpr); ok {
					text = s.resultText(call, index, text, seen)
				}
			case len(x.Results) == 0 && s.results[index].Name() != "":
				variable := s.results[index]
				ident := &ast.Ident{Name: variable.Name(), NamePos: x.Pos()}
				if stringCollection(variable.Type()) {
					text = s.collectionVariable(ident, variable, seen)
				} else {
					text = s.objectText(ident, variable, seen, text)
				}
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

// TextCalls is each call of the body, including its function literals, of a module function
// with a string, integer, string collection or text-returning function parameter, in the named body's lexical frame.
func (s *Sink) TextCalls() []Text {
	var calls []Text
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			nested := s.literalSink(x)
			for _, called := range nested.TextCalls() {
				calls = append(calls, s.bindLiteralText(x, called))
			}
			return false
		case *ast.CallExpr:
			fn := calledFunc(s.info, x)
			if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || !textParameters(fn.Signature()) {
				return true
			}
			if called := s.callText(x, newTextWalk()); called.Kind == TextCall {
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
		if stringCollection(param.Type()) || textFunction(param.Type()) {
			return true
		}
		if tail, ok := param.Type().Underlying().(*types.Slice); ok && signature.Variadic() && stringCollection(tail.Elem()) {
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
				sink := b.collectionSink(x.Body, fn.Signature(), b.collectionDeclarationRef(file, x), b.collectionEffect)
				recorded := TextFunc{Name: TextName(fn), Calls: sink.TextCalls(), Built: sink.Built(), Sent: sink.SentTexts(b.pos),
					PinSent: sink.pinSentTexts(), Names: NamedDeclarations(info, x.Body, fn.Signature())}
				if len(sink.results) > 1 {
					recorded.Results = make([][]Text, len(sink.results))
					for index, result := range sink.results {
						if textResultType(result.Type()) {
							recorded.Results[index] = sink.textResult(index)
						}
					}
					if index := primaryTextResult(sink.results); index >= 0 {
						recorded.Returns = recorded.Results[index]
					}
				} else {
					recorded.Returns = sink.TextReturns()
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
	sink.ReadBodies(b.bodyOf)
	sink.ReadCollectionEffects(b.collectionEffect)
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
			if basic, ok := object.Type().Underlying().(*types.Basic); (!ok || basic.Info()&(types.IsString|types.IsInteger) == 0) &&
				!stringCollection(object.Type()) && !textFunction(object.Type()) {
				continue
			}
			text := zeroText(object.Type())
			if textFunction(object.Type()) {
				text = Text{Kind: TextOther, Name: "the function value " + objectName(object) + ", whose runtime supplier the declaration does not give"}
			}
			if held, ok := object.(*types.Const); ok {
				text = constText(held.Val())
			}
			var pieces []string
			if len(value.Values) == len(value.Names) {
				if stringCollection(object.Type()) {
					text = sink.collectionSource(value.Values[index], newTextWalk())
				} else {
					text = sink.Text(value.Values[index])
				}
				pieces = Pieces(value.Values[index])
			} else if len(value.Values) == 1 {
				text = Text{Kind: TextOther, Name: "a value of a call with more than one result",
					Unpinned: stringCollection(object.Type()) || textFunction(object.Type())}
				if call, ok := ast.Unparen(value.Values[0]).(*ast.CallExpr); ok {
					text = sink.resultText(call, index, text, newTextWalk())
				}
				pieces = Pieces(value.Values[0])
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

func (s *Sink) collectionSource(expression ast.Expr, seen *textWalk) Text {
	if bounded, exhausted := s.textBound(expression, seen); exhausted {
		return bounded
	}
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
		return s.collectionVariable(expression, variable, seen)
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
			return Text{Kind: TextOther, Name: "the string collection result of " + types.ExprString(x.Fun) +
				", whose result index the census cannot follow", Of: []Text{s.callText(x, seen)}, Unpinned: true}
		}
		if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "slices" && (fn.Name() == "Clone" || fn.Name() == "Clip") && len(x.Args) == 1 {
			return s.collectionSource(x.Args[0], seen)
		}
		return s.text(x, seen)
	default:
		return s.text(expression, seen)
	}
}

func (s *Sink) collectionVariable(expression ast.Expr, variable *types.Var, seen *textWalk) Text {
	text := Text{Kind: TextDeps}
	if seen.vars[variable] {
		return text
	}
	seen.vars[variable] = true
	defer delete(seen.vars, variable)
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
			pairedTextStores(visited, link)
			return true
		})
	}
	obligations := func() []CollectionObligation {
		if s.collectionEffects == nil || s.collectionOwner.Path == "" {
			return nil
		}
		obligation := s.collectionObligation(variable)
		for alias := range aliases {
			obligation.Modeled = append(obligation.Modeled, s.collectionObligation(alias).Storage)
		}
		slices.SortFunc(obligation.Modeled, func(a, b StoragePath) int { return strings.Compare(storagePathKey(a), storagePathKey(b)) })
		return []CollectionObligation{obligation}
	}
	add := func(value ast.Expr) {
		text.Of = append(text.Of, s.collectionSource(value, seen))
	}
	addResult := func(value ast.Expr, index int) {
		unread := Text{Kind: TextOther, Name: "a string collection result the census cannot follow", Unpinned: true}
		if call, ok := ast.Unparen(value).(*ast.CallExpr); ok {
			text.Of = append(text.Of, s.resultText(call, index, unread, seen))
		} else {
			text.Of = append(text.Of, unread)
		}
	}
	escape := func(target, value ast.Expr) {
		source := root(value)
		held := s.info.TypeOf(value)
		if !aliases[source] || held == nil {
			return
		}
		if _, basic := held.Underlying().(*types.Basic); basic {
			return
		}
		to := root(target)
		if to == nil || packageLevel(to) || !aliases[to] {
			text.Of = append(text.Of, Text{Kind: TextOther, Name: "the store of the local string collection " + variable.Name(),
				Unpinned: true, Of: []Text{s.collectionSource(value, seen)}, Obligations: obligations()})
		}
	}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		pairedTextStores(visited, escape)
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
					addResult(store.Rhs[0], index)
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
					addResult(store.Values[0], index)
				}
			}
		case *ast.CompositeLit:
			for _, element := range store.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					element = pair.Value
				}
				if aliases[root(element)] && collectionStorage(s.info.TypeOf(element)) {
					text.Obligations = obligations()
					if len(text.Obligations) == 0 {
						text.Of = append(text.Of, Text{Kind: TextOther, Name: "collection storage whose lexical owner the census cannot pin", Unpinned: true})
					}
				}
			}
		case *ast.SendStmt:
			if aliases[root(store.Value)] {
				text.Of = append(text.Of, Text{Kind: TextOther, Name: "the send of the local string collection " + variable.Name(), Unpinned: true})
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
					if (builtin.Name() == "copy" || builtin.Name() == "append") && len(store.Args) >= 2 && aliases[root(store.Args[0])] {
						for _, argument := range store.Args[1:] {
							add(argument)
						}
					}
					return true
				}
			}
			passed := slices.ContainsFunc(store.Args, func(argument ast.Expr) bool {
				return s.sharedCollectionOperand(store, argument, aliases)
			})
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
			if s.collectionReadOnlyCall(store, aliases, map[*types.Func]bool{}) {
				break
			}
			text.Of = append(text.Of, Text{Kind: TextOther, Name: "the call " + types.ExprString(store.Fun) +
				", which may change the local string collection " + variable.Name(), Unpinned: true, Of: []Text{s.mutationText(store, seen)}, Obligations: obligations()})
		case *ast.UnaryExpr:
			if store.Op == token.AND && aliases[root(store.X)] {
				text.Of = append(text.Of, Text{Kind: TextOther, Name: "the address of the local string collection " + variable.Name(), Unpinned: true})
			}
		}
		return true
	})
	if parameter && len(text.Of) == 1 {
		text.Of[0].Obligations = append(text.Of[0].Obligations, text.Obligations...)
		return text.Of[0]
	}
	return text
}

func (s *Sink) unfollowedResult(fn *types.Func) bool {
	if s.bodies != nil && s.bodies(fn) == nil {
		for _, object := range s.info.Defs {
			if object == fn {
				return true
			}
		}
	}
	return false
}

func (s *Sink) opaqueText(expression ast.Expr, seen *textWalk) Text {
	other := Text{Kind: TextOther, Name: "the value " + types.ExprString(expression)}
	scan := ast.Node(expression)
	var receiver ast.Expr
	if call, ok := ast.Unparen(expression).(*ast.CallExpr); ok {
		fn := calledFunc(s.info, call)
		if s.info.Types[call.Fun].IsType() || fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
			called := s.callText(call, seen)
			if called.Kind == TextOther {
				other.Of, other.Obligations, other.Unpinned = called.Of, called.Obligations, called.Unpinned
			} else {
				other.Of = []Text{called}
			}
			scan = call.Fun
			if selected, ok := withoutInstance(call.Fun).(*ast.SelectorExpr); ok {
				if selection := s.info.Selections[selected]; selection != nil && selection.Kind() == types.MethodExpr && len(call.Args) > 0 {
					receiver = call.Args[0]
				}
			}
		}
	}
	if held := s.info.TypeOf(expression); held != nil {
		if basic, ok := held.Underlying().(*types.Basic); ok && basic.Info()&types.IsBoolean != 0 {
			if value := s.info.Types[expression].Value; value != nil {
				return constText(value)
			}
			if ident, ok := ast.Unparen(expression).(*ast.Ident); ok {
				if variable, ok := s.info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
					return s.text(expression, seen)
				}
			}
		}
	}
	scanHard := func(root ast.Node) {
		ast.Inspect(root, func(visited ast.Node) bool {
			if _, literal := visited.(*ast.FuncLit); literal {
				return false
			}
			value, ok := visited.(ast.Expr)
			if !ok || value == expression || !textResultType(s.info.TypeOf(value)) {
				return true
			}
			var text Text
			if stringCollection(s.info.TypeOf(value)) {
				text = s.collectionSource(value, seen)
			} else {
				text = s.text(value, seen)
			}
			if hardText(text) {
				other.Of = append(other.Of, text)
			}
			return false
		})
	}
	scanHard(scan)
	if receiver != nil {
		scanHard(receiver)
	}
	return other
}

func hardText(text Text) bool {
	return text.Unpinned || len(text.Obligations) > 0 || slices.ContainsFunc(text.Of, hardText)
}

func (s *Sink) mutationText(call *ast.CallExpr, seen *textWalk) Text {
	var text Text
	fn := calledFunc(s.info, call)
	if seen.mutations[call] {
		if fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
			text = Text{Kind: TextCall, Name: TextName(fn)}
		} else {
			text = Text{Kind: TextOther, Name: "the call " + types.ExprString(call.Fun)}
		}
	} else {
		seen.mutations[call] = true
		text = s.callText(call, seen)
	}
	return Text{Kind: TextDeps, ProofOnly: true, Of: []Text{text}}
}

func pairedTextStores(node ast.Node, store func(ast.Expr, ast.Expr)) {
	switch x := node.(type) {
	case *ast.AssignStmt:
		if len(x.Lhs) == len(x.Rhs) {
			for index, target := range x.Lhs {
				store(target, x.Rhs[index])
			}
		}
	case *ast.ValueSpec:
		if len(x.Names) == len(x.Values) {
			for index, target := range x.Names {
				store(target, x.Values[index])
			}
		}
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
				if source := info.TypeOf(x.Args[0]); source != nil {
					if basic, ok := source.Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
						return nil
					}
				}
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

func (s *Sink) sharedCollectionOperand(call *ast.CallExpr, argument ast.Expr, aliases map[*types.Var]bool) bool {
	shared := func(expression ast.Expr) bool {
		if !aliases[collectionAlias(s.info, expression)] {
			return false
		}
		if held := s.info.TypeOf(expression); held != nil {
			_, basic := held.Underlying().(*types.Basic)
			return !basic
		}
		return true
	}
	if shared(argument) {
		return true
	}
	if call.Ellipsis.IsValid() && argument == call.Args[len(call.Args)-1] {
		elements, ok := s.SpreadElements(argument)
		if ok {
			return slices.ContainsFunc(elements, shared)
		}
		if held := s.info.TypeOf(argument); held != nil {
			switch held := held.Underlying().(type) {
			case *types.Slice:
				return collectionStorage(held.Elem())
			case *types.Array:
				return collectionStorage(held.Elem())
			}
		}
		return true
	}
	return false
}

func (s *Sink) collectionReadOnlyCall(c *ast.CallExpr, aliases map[*types.Var]bool, entered map[*types.Func]bool) bool {
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	if selected, ok := withoutInstance(c.Fun).(*ast.SelectorExpr); ok && aliases[collectionAlias(s.info, selected.X)] {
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
	bound := true
	s.declarationOperands(c, fn.Signature(), func(index int, argument ast.Expr, result int) {
		if result >= 0 {
			bound = false
			return
		}
		if !s.sharedCollectionOperand(c, argument, aliases) {
			return
		}
		if index < 0 || index >= len(callee.params) {
			bound = false
			return
		}
		shared[callee.params[index]] = true
	})
	if !bound {
		return false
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
			pairedTextStores(visited, link)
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
			if slices.ContainsFunc(x.Args, func(argument ast.Expr) bool {
				return callee.sharedCollectionOperand(x, argument, shared)
			}) {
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
