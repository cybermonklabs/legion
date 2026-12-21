package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
)

// censusSite is a CensusSite before record names it in Strings.
type censusSite struct {
	at   Pos
	kind CensusKind
	name string
}

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// readCensus reads what the capability census reads of n: each place its own body builds,
// converts to, uses or tests an error, names an API code, reads the stored rows or calls an access
// predicate, the shape of its signature, and, for an error type's own Is or As, what it matches.
func (b *builder) readCensus(n *node) {
	info := b.pass.TypesInfo
	add := func(at token.Pos, kind CensusKind, name string) {
		n.census = append(n.census, censusSite{at: b.pos(at), kind: kind, name: name})
	}
	compared := comparedIdents(n.body, info, b.calledFunction)
	asTargets := map[*ast.UnaryExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			if x.Type != nil {
				if name := errorTypeName(info.TypeOf(x.Type)); name != "" {
					add(x.Pos(), ErrorLiteral, name)
				}
			}
		case *ast.UnaryExpr:
			// The address of a local of a named error type is a value of that type made here, as a
			// literal of it is (Sink reads it so); errors.As's target is only written.
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && !asTargets[x] {
				if variable, ok := info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
					if name := errorTypeName(info.TypeOf(x)); name != "" {
						add(x.Pos(), ErrorLiteral, name)
					}
				}
			}
		case *ast.Ident:
			variable, ok := info.Uses[x].(*types.Var)
			if !ok || !packageLevel(variable) {
				break
			}
			if variable.Pkg().Path() == CodePackage {
				add(x.Pos(), NamesCode, objectName(variable))
			}
			if !compared[x] && types.Implements(variable.Type(), errorInterface) {
				add(x.Pos(), ErrorVar, objectName(variable))
			}
		case *ast.CallExpr:
			if called := b.calledFunction(x); called != nil && called.Pkg() != nil && called.Pkg().Path() == "errors" && called.Name() == "As" {
				for _, argument := range x.Args {
					if target, ok := ast.Unparen(argument).(*ast.UnaryExpr); ok {
						asTargets[target] = true
					}
				}
			}
			b.readCensusCall(x, add)
		}
		return true
	})
	b.readShape(n)
	if n.object == nil || !MatchMethod(n.object) {
		return
	}
	sentinels, asserted, read := Matches(info, n.object, n.body)
	if !read {
		add(n.at, MatchesUnread, namedName(n.object.Signature().Recv().Type()))
		return
	}
	for _, name := range sentinels {
		add(n.at, MatchesVar, name)
	}
	for _, name := range asserted {
		add(n.at, MatchesType, name)
	}
}

// readCensusCall reads one call: a conversion to an error type, an error tested, an access
// predicate called, a read of the stored rows.
func (b *builder) readCensusCall(c *ast.CallExpr, add func(token.Pos, CensusKind, string)) {
	info := b.pass.TypesInfo
	called := b.calledFunction(c)
	if called == nil {
		if value, ok := info.Types[c.Fun]; ok && value.IsType() {
			if name := errorTypeName(value.Type); name != "" {
				add(c.Pos(), ErrorConversion, name)
			}
		}
	}
	switch errorsTest(called) {
	case "As":
		if len(c.Args) == 2 {
			if target, ok := ast.Unparen(c.Args[1]).(*ast.UnaryExpr); ok {
				if variable := b.objectVar(target.X); variable != nil {
					if name := namedName(variable.Type()); name != "" {
						add(c.Pos(), TestsType, name)
					}
				}
			}
			return
		}
	case "Is":
		if len(c.Args) == 2 {
			if variable := b.objectVar(c.Args[1]); packageLevel(variable) {
				add(c.Pos(), TestsVar, objectName(variable))
			}
			return
		}
	}
	var arguments []ast.Expr
	switch generic := ast.Unparen(c.Fun).(type) {
	case *ast.IndexExpr:
		arguments = []ast.Expr{generic.Index}
	case *ast.IndexListExpr:
		arguments = generic.Indices
	}
	for _, argument := range arguments {
		if value, ok := info.Types[argument]; ok && value.IsType() {
			if name := namedName(value.Type); name != "" {
				add(c.Pos(), TestsType, name)
			}
		}
	}
	for _, argument := range c.Args {
		if variable := b.objectVar(argument); packageLevel(variable) && types.Implements(variable.Type(), errorInterface) {
			add(c.Pos(), TestsVar, objectName(variable))
		}
	}
	if called == nil || called.Pkg() == nil {
		return
	}
	if name := guardName(called); slices.Contains(AccessPredicates, name) {
		add(c.Pos(), CallsAccess, name)
	}
	if recv := called.Signature().Recv(); recv != nil && slices.Contains(readMethods, called.Name()) {
		params := called.Signature().Params()
		if name := namedName(recv.Type()); name != "" && params.Len() > 0 && types.TypeString(params.At(0).Type(), nil) == "context.Context" {
			add(c.Pos(), ReadsRows, name)
		}
	}
}

// readShape reads the shape of n's signature: a method that renders a value, the type an Unwrap of
// that shape unwraps, a writer or a code among its parameters.
func (b *builder) readShape(n *node) {
	if n.sig == nil {
		return
	}
	fn := &n.function
	for param := range n.sig.Params().Variables() {
		switch namedName(param.Type()) {
		case "net/http.ResponseWriter":
			fn.Shape |= TakesWriter
		case CodePackage + ".Code":
			fn.Shape |= TakesCode
		}
	}
	if n.object != nil && Rendering(n.object) {
		fn.Shape |= Renders
		if n.object.Name() == "Unwrap" {
			n.unwraps = namedName(n.object.Signature().Recv().Type())
		}
	}
}

// Rendering reports whether fn is a method that renders or unwraps a value (Renders): an error's
// Error, Unwrap, Is or As, or a String.
func Rendering(fn *types.Func) bool {
	sig := fn.Signature()
	if sig.Recv() == nil {
		return false
	}
	params, results := sig.Params(), sig.Results()
	switch fn.Name() {
	case "Error", "String":
		return params.Len() == 0 && results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.String])
	case "Unwrap":
		return params.Len() == 0 && results.Len() == 1
	case "Is", "As":
		return params.Len() == 1 && results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.Bool])
	}
	return false
}

// MatchMethod reports whether fn is an error type's own Is or As method, as errors.Is and
// errors.As call it: Is(error) bool or As(any) bool, of a type whose value or pointer is an error.
func MatchMethod(fn *types.Func) bool {
	sig := fn.Signature()
	if (fn.Name() != "Is" && fn.Name() != "As") || !Rendering(fn) || errorTypeName(sig.Recv().Type()) == "" {
		return false
	}
	param := sig.Params().At(0).Type()
	switch fn.Name() {
	case "Is":
		return types.Identical(param, types.Universe.Lookup("error").Type())
	case "As":
		iface, ok := param.Underlying().(*types.Interface)
		return ok && iface.Empty()
	}
	return false
}

// Matches is what fn, a MatchMethod with body, makes errors.Is or errors.As find a value of its
// type as: the package-level errors an Is compares its target with (sentinels), and the types an
// As asserts its target to point to (asserted). An Is is read where its body is one return of a
// condition built with || and && from target == <a package-level error>, a test of target against
// nil and parts that do not use target; an As where its every use of target asserts it to a
// pointer. read is false for any other form, whose matches the census cannot tell.
func Matches(info *types.Info, fn *types.Func, body *ast.BlockStmt) (sentinels, asserted []string, read bool) {
	target := fn.Signature().Params().At(0)
	uses := func(root ast.Node) bool {
		found := false
		ast.Inspect(root, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok && info.Uses[ident] == target {
				found = true
			}
			return !found
		})
		return found
	}
	if fn.Name() == "As" {
		asserting := map[*ast.Ident]bool{}
		read = true
		ast.Inspect(body, func(visited ast.Node) bool {
			assertion, ok := visited.(*ast.TypeAssertExpr)
			if !ok || assertion.Type == nil {
				return true
			}
			ident, isIdent := ast.Unparen(assertion.X).(*ast.Ident)
			pointer, isPointer := assertion.Type.(*ast.StarExpr)
			if !isIdent || info.Uses[ident] != target {
				return true
			}
			name := ""
			if isPointer {
				name = namedName(info.TypeOf(pointer.X))
			}
			if name == "" {
				read = false
				return true
			}
			asserting[ident] = true
			asserted = append(asserted, name)
			return true
		})
		ast.Inspect(body, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok && info.Uses[ident] == target && !asserting[ident] {
				read = false
			}
			return read
		})
		return nil, asserted, read
	}
	var match func(expression ast.Expr) bool
	match = func(expression ast.Expr) bool {
		expression = ast.Unparen(expression)
		if !uses(expression) {
			return true
		}
		binary, ok := expression.(*ast.BinaryExpr)
		if !ok {
			return false
		}
		switch binary.Op {
		case token.LOR, token.LAND:
			return match(binary.X) && match(binary.Y)
		case token.EQL, token.NEQ:
		default:
			return false
		}
		other := binary.Y
		if ident, ok := ast.Unparen(binary.Y).(*ast.Ident); ok && info.Uses[ident] == target {
			other = binary.X
		} else if ident, ok := ast.Unparen(binary.X).(*ast.Ident); !ok || info.Uses[ident] != target {
			return false
		}
		if _, isNil := info.Uses[identOf(other)].(*types.Nil); isNil {
			return true
		}
		variable, _ := info.Uses[identOf(other)].(*types.Var)
		if binary.Op != token.EQL || !packageLevel(variable) || !types.Implements(variable.Type(), errorInterface) {
			return false
		}
		sentinels = append(sentinels, objectName(variable))
		return true
	}
	if len(body.List) != 1 {
		return nil, nil, false
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 || !match(ret.Results[0]) {
		return nil, nil, false
	}
	return sentinels, nil, true
}

// identOf is the identifier expression is, or the name a qualified identifier selects; nil for
// any other expression.
func identOf(expression ast.Expr) *ast.Ident {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

// comparedIdents is each identifier of body, outside its literals, that an error comparison or test
// reads, or that fmt.Errorf prints and does not wrap, none of which uses the error as itself
// (ErrorVar): an operand of == or !=, a case of a switch, an argument of errors.Is or errors.As,
// and an argument of fmt.Errorf that no %w verb of its constant format takes.
func comparedIdents(body *ast.BlockStmt, info *types.Info, called func(*ast.CallExpr) *types.Func) map[*ast.Ident]bool {
	compared := map[*ast.Ident]bool{}
	mark := func(expression ast.Expr) {
		switch e := ast.Unparen(expression).(type) {
		case *ast.Ident:
			compared[e] = true
		case *ast.SelectorExpr:
			compared[e.Sel] = true
		}
	}
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				mark(x.X)
				mark(x.Y)
			}
		case *ast.CaseClause:
			for _, expression := range x.List {
				mark(expression)
			}
		case *ast.CallExpr:
			fn := called(x)
			if errorsTest(fn) != "" {
				for _, argument := range x.Args {
					mark(argument)
				}
			}
			for _, argument := range Printed(info, x, fn) {
				mark(argument)
			}
		}
		return true
	})
	return compared
}

// Printed is each argument of c, a call of fn, that fmt.Errorf formats and does not wrap: each
// that no %w verb of its constant format takes. A sentinel it prints is no use of the error.
func Printed(info *types.Info, c *ast.CallExpr, fn *types.Func) []ast.Expr {
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "fmt" || fn.Name() != "Errorf" || len(c.Args) == 0 || c.Ellipsis.IsValid() {
		return nil
	}
	format := info.Types[c.Args[0]].Value
	if format == nil || format.Kind() != constant.String {
		return nil
	}
	wrapped := wrapOperands(constant.StringVal(format))
	var printed []ast.Expr
	for index, argument := range c.Args[1:] {
		if !slices.Contains(wrapped, index) {
			printed = append(printed, argument)
		}
	}
	return printed
}

// errorsTest is "Is" or "As" for errors.Is or errors.As, and "" for any other function.
func errorsTest(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "errors" {
		return ""
	}
	switch fn.Name() {
	case "Is", "As":
		return fn.Name()
	}
	return ""
}

// objectVar is the variable an identifier or a selector's name denotes, nil for any other
// expression.
func (b *builder) objectVar(expression ast.Expr) *types.Var {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := b.pass.TypesInfo.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		variable, _ := b.pass.TypesInfo.Uses[e.Sel].(*types.Var)
		return variable
	}
	return nil
}

func packageLevel(variable *types.Var) bool {
	return variable != nil && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
}

// objectName names a package-level object by its package's path and its name.
func objectName(object types.Object) string {
	return object.Pkg().Path() + "." + object.Name()
}

// namedName names the named type t is, or points to, by its package's path and its name; "" for
// any other type.
func namedName(t types.Type) string {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return objectName(named.Origin().Obj())
}

// errorTypeName is namedName of t where the named type's value or its pointer is an error, and ""
// for any other type.
func errorTypeName(t types.Type) string {
	name := namedName(t)
	if name == "" {
		return ""
	}
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if types.Implements(t, errorInterface) || types.Implements(types.NewPointer(t), errorInterface) {
		return name
	}
	return ""
}

// recordCensus writes n's census sites, each name in Strings.
func (b *builder) recordCensus(n *node) []CensusSite {
	if len(n.census) == 0 {
		return nil
	}
	sites := make([]CensusSite, len(n.census))
	for index, site := range n.census {
		sites[index] = CensusSite{At: site.at, Kind: site.kind, Name: b.str(site.name)}
	}
	return sites
}

// recordCodes writes, in the summary of CodePackage, each package-level variable a call of a
// function of the package declares.
func (b *builder) recordCodes() {
	if b.pass.Pkg.Path() != CodePackage {
		return
	}
	info := b.pass.TypesInfo
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for index, name := range value.Names {
					if index >= len(value.Values) {
						continue
					}
					call, ok := ast.Unparen(value.Values[index]).(*ast.CallExpr)
					if !ok {
						continue
					}
					form, ok := call.Fun.(*ast.Ident)
					if !ok {
						continue
					}
					if _, declares := info.Uses[form].(*types.Func); !declares {
						continue
					}
					code := Code{At: b.pos(name.Pos()), Var: name.Name, Form: form.Name, Args: make([]string, len(call.Args))}
					for at, argument := range call.Args {
						code.Args[at] = constantText(info.Types[argument].Value)
					}
					b.pkg.Codes = append(b.pkg.Codes, code)
				}
			}
		}
	}
}

// constantText is a string constant's value or an integer constant's in decimal, "" for any other.
func constantText(value constant.Value) string {
	switch {
	case value == nil:
		return ""
	case value.Kind() == constant.String:
		return constant.StringVal(value)
	case value.Kind() == constant.Int:
		if number, exact := constant.Int64Val(value); exact {
			return strconv.FormatInt(number, 10)
		}
	}
	return ""
}
