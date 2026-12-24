package routes

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type reader struct {
	pass   *analysis.Pass
	result *Result
	values map[*types.Var]ast.Expr
}

const declaredForm = "the reader knows a route as `var _ = declareRoute(routeDecl{…})` and `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, " +
	"the function's last statement its only return and no statement of it a defer, each literal's fields named"

func (r *reader) table() {
	var files []*ast.File
	for _, file := range r.pass.Files {
		name := r.pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, file)
		}
	}
	declare := map[string]*types.Func{}
	for _, name := range []string{"declareRoute", "declareRow"} {
		function, ok := r.pass.Pkg.Scope().Lookup(name).(*types.Func)
		if !ok {
			r.unreadable(token.NoPos, fmt.Sprintf("package api declares no function %s, so the reader finds none of the routes it would declare; %s", name, declaredForm))
			continue
		}
		declare[name] = function
	}
	for name, value := range astread.Vars(files) {
		if object, ok := r.pass.TypesInfo.Defs[name].(*types.Var); ok {
			r.values[object] = value
		}
	}
	for _, file := range files {
		atPackageLevel := map[*ast.CallExpr]bool{}
		for _, declaration := range file.Decls {
			if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.VAR {
				for _, spec := range general.Specs {
					for _, value := range spec.(*ast.ValueSpec).Values {
						if call, ok := ast.Unparen(value).(*ast.CallExpr); ok {
							atPackageLevel[call] = true
						}
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := ast.Unparen(call.Fun).(*ast.Ident)
			if !ok {
				return true
			}
			called := r.pass.TypesInfo.Uses[name]
			kind := ""
			for _, declared := range []string{"declareRoute", "declareRow"} {
				if function := declare[declared]; function != nil && called == function {
					kind = declared
				}
			}
			switch {
			case kind == "":
				return true
			case !atPackageLevel[call]:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s that is no package-level variable's value, which the server's registry holds only once the call runs; %s", kind, declaredForm))
			case len(call.Args) != 1:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s with %d arguments; %s", kind, len(call.Args), declaredForm))
			default:
				r.declaration(r.pass.Fset.File(file.Pos()).Name(), call, kind == "declareRow")
			}
			return true
		})
	}
	for index := range r.result.Declared {
		r.result.Declared[index].Declaration = &r.result.Table.Declarations[index]
	}
	for _, name := range []string{"routeDecl", "routeRow"} {
		r.coverFields(name)
	}
	judged, faults := ReadJudges(r.pass, files)
	for _, each := range judged {
		r.result.Table.Judges = append(r.result.Table.Judges, each.Judge.Origin().FullName())
		if each.BodyTargets != nil {
			r.result.Table.Judges = append(r.result.Table.Judges, each.BodyTargets.Origin().FullName())
		}
	}
	r.result.Table.JudgeUnread = len(faults) > 0
	r.result.Table.Bindings = importedGoingBindings(r.pass)
	for _, binding := range r.result.Table.Bindings.Rows {
		r.result.Table.Bound = append(r.result.Table.Bound, binding.Route)
	}
	r.result.Table.BoundUnread = len(r.result.Table.Bindings.Faults) > 0
}

// Binding is one route of the going catalogue: its tool, route name, and declaration.
type Binding struct {
	Tool, Route string
	At          token.Pos
	Site        report.Site
}

// BindingFault names a part of the going catalogue its reader cannot read.
type BindingFault struct {
	At   token.Pos
	What string
	Site report.Site
}

// ReadBindings reads literal into its tool bindings, with each part it cannot read.
// A tool whose rows are nil binds no route.
func ReadBindings(pass *analysis.Pass, literal *ast.CompositeLit) ([]Binding, []BindingFault) {
	var bindings []Binding
	var faults []BindingFault
	unread := func(at token.Pos, what string) {
		faults = append(faults, BindingFault{At: at, What: what})
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			unread(element.Pos(), "an entry")
			continue
		}
		tool, ok := astread.StringValue(pass, pair.Key)
		if !ok {
			unread(pair.Key.Pos(), "a tool")
			continue
		}
		if ident, isNil := ast.Unparen(pair.Value).(*ast.Ident); isNil && ident.Name == "nil" {
			continue
		}
		rows, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
		if !ok {
			unread(pair.Value.Pos(), "the rows of "+tool)
			continue
		}
		for _, each := range rows.Elts {
			fields, ok := ast.Unparen(each).(*ast.CompositeLit)
			if !ok {
				unread(each.Pos(), "a row of "+tool)
				continue
			}
			var method, pattern string
			var methodRead, patternRead bool
			for _, field := range fields.Elts {
				keyed, ok := field.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch key, _ := keyed.Key.(*ast.Ident); {
				case key == nil:
				case key.Name == "Method":
					method, methodRead = astread.StringValue(pass, keyed.Value)
				case key.Name == "Pattern":
					pattern, patternRead = astread.StringValue(pass, keyed.Value)
				}
			}
			if !methodRead || !patternRead {
				unread(each.Pos(), "the method or the pattern of a row of "+tool)
				continue
			}
			bindings = append(bindings, Binding{Tool: tool, Route: method + " " + pattern, At: each.Pos()})
		}
	}
	return bindings, faults
}

// Judged is what one declareCapabilityJudge call declares: the route it judges ("<METHOD>
// /api/v2<pattern>"), its judge, the read of a step's body-named targets its readsBodyTargets
// option gives (nil for none), and where.
type Judged struct {
	Route              string
	Judge, BodyTargets *types.Func
	At                 token.Pos
}

// JudgeFault is what ReadJudges cannot read of a declareCapabilityJudge call, or a second
// declaration of a route: what failed (Kind), the route the call names where the reader read one,
// and where.
type JudgeFault struct {
	At    token.Pos
	Kind  JudgeFaultKind
	Route string
}

// JudgeFaultKind is what failed in a JudgeFault.
type JudgeFaultKind int

const (
	// JudgeArguments is a call with fewer arguments than a route and a judge.
	JudgeArguments JudgeFaultKind = iota + 1
	// JudgeRoute is a route that is no string the reader can read.
	JudgeRoute
	// JudgeFunc is a judge that names no function or method in place.
	JudgeFunc
	// JudgeSecond is a second declaration of Route.
	JudgeSecond
	// JudgeOption is an option of Route that is neither judgeReadsTargets nor
	// readsBodyTargets((*server).<read>).
	JudgeOption
)

// ReadJudges reads each declareCapabilityJudge("<METHOD> /api/v2<pattern>", (*server).<judge>,
// <option>…) call of files, package api's non-test files, in source order, with each call or
// option it cannot read and each second declaration of a route. An option is judgeReadsTargets,
// which gives no function, or readsBodyTargets((*server).<read>); any other one is a fault, since
// it could give a read of a body's targets that no walk of the census would start from.
func ReadJudges(pass *analysis.Pass, files []*ast.File) ([]Judged, []JudgeFault) {
	scope := pass.Pkg.Scope()
	declare, _ := scope.Lookup("declareCapabilityJudge").(*types.Func)
	if declare == nil {
		return nil, nil
	}
	readsTargets := scope.Lookup("judgeReadsTargets")
	bodyTargets, _ := scope.Lookup("readsBodyTargets").(*types.Func)
	var judged []Judged
	var faults []JudgeFault
	declared := map[string]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || funcValue(pass, call.Fun) != declare {
				return true
			}
			fault := func(kind JudgeFaultKind, route string) {
				faults = append(faults, JudgeFault{At: call.Pos(), Kind: kind, Route: route})
			}
			if len(call.Args) < 2 {
				fault(JudgeArguments, "")
				return true
			}
			route, readable := astread.StringValue(pass, call.Args[0])
			judge := funcValue(pass, call.Args[1])
			switch {
			case !readable:
				fault(JudgeRoute, "")
				return true
			case judge == nil:
				fault(JudgeFunc, route)
				return true
			case declared[route]:
				fault(JudgeSecond, route)
				return true
			}
			declared[route] = true
			each := Judged{Route: route, Judge: judge, At: call.Pos()}
			for _, option := range call.Args[2:] {
				if named, ok := ast.Unparen(option).(*ast.Ident); ok && readsTargets != nil && pass.TypesInfo.Uses[named] == readsTargets {
					continue
				}
				var read *types.Func
				if given, ok := ast.Unparen(option).(*ast.CallExpr); ok && bodyTargets != nil && funcValue(pass, given.Fun) == bodyTargets && len(given.Args) == 1 {
					read = funcValue(pass, given.Args[0])
				}
				if read == nil {
					fault(JudgeOption, route)
					continue
				}
				each.BodyTargets = read
			}
			judged = append(judged, each)
			return true
		})
	}
	return judged, faults
}

func funcValue(pass *analysis.Pass, value ast.Expr) *types.Func {
	expression := ast.Unparen(value)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		expression = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expression = ast.Unparen(generic.X)
	}
	var named *ast.Ident
	switch e := expression.(type) {
	case *ast.Ident:
		named = e
	case *ast.SelectorExpr:
		named = e.Sel
	}
	fn, _ := pass.TypesInfo.Uses[named].(*types.Func)
	return fn
}

func (r *reader) coverFields(name string) {
	declared, ok := r.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return
	}
	shape, ok := declared.Type().Underlying().(*types.Struct)
	if !ok {
		return
	}
	for index := range shape.NumFields() {
		field := shape.Field(index)
		if _, unmodelled := Unmodelled[name][field.Name()]; unmodelled || slices.Contains(readFields[name], field.Name()) {
			continue
		}
		r.unreadable(field.Pos(), fmt.Sprintf("%s's field %s is one the route reader neither reads nor names in routes.Unmodelled: "+
			"read it into the declaration where it changes what a rule about routes reads of a route, as NoRequestKey decides whether register keys it, "+
			"or name it in routes.Unmodelled with why no such rule depends on it", name, field.Name()))
	}
}

func (r *reader) unreadable(at token.Pos, why string) {
	r.result.Table.Unreadable = append(r.result.Table.Unreadable, Unread{Site: r.site(at), Why: why, pos: at})
}

func (r *reader) site(at token.Pos) report.Site {
	site, _ := report.SiteOf(r.pass, at)
	return site
}

func (r *reader) literal(call *ast.CallExpr, row bool) *ast.CompositeLit {
	argument := ast.Unparen(call.Args[0])
	if row {
		function, ok := argument.(*ast.FuncLit)
		if !ok || len(function.Body.List) == 0 {
			return nil
		}
		returned, ok := function.Body.List[len(function.Body.List)-1].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 || !returnsOnly(function.Body, returned) {
			return nil
		}
		argument = ast.Unparen(returned.Results[0])
	}
	literal, ok := argument.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	want := "routeDecl"
	if row {
		want = "routeRow"
	}
	if named, ok := r.pass.TypesInfo.TypeOf(literal).(*types.Named); !ok || named.Obj().Pkg() != r.pass.Pkg || named.Obj().Name() != want {
		return nil
	}
	return literal
}

func returnsOnly(body *ast.BlockStmt, last *ast.ReturnStmt) bool {
	only := true
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			only = only && node == last
		case *ast.DeferStmt:
			only = false
		}
		return only
	})
	return only
}

func (r *reader) declaration(file string, call *ast.CallExpr, row bool) {
	literal := r.literal(call, row)
	if literal == nil {
		r.unreadable(call.Pos(), "a declaration whose argument the reader cannot read; "+declaredForm)
		return
	}
	fields, ok := keyed(literal)
	if !ok {
		r.unreadable(call.Pos(), "a declaration whose literal does not name each of its fields; "+declaredForm)
		return
	}
	read := &Declared{Declaration: &Declaration{Site: r.site(call.Pos()), Row: row}, Call: call, File: file, Fields: fields, Alternatives: r.alternatives(fields)}
	declaration := read.Declaration
	unread := func(field string, at ast.Node, why string) {
		pos := call.Pos()
		if at != nil {
			pos = at.Pos()
		}
		declaration.Unread = append(declaration.Unread, Unread{Site: r.site(pos), Field: field, Why: why, pos: pos})
	}

	if method, ok := fields[FieldMethod]; !ok {
		unread(FieldMethod, nil, "a declaration that names no Method")
	} else if declaration.Method, ok = r.httpMethod(method); !ok {
		unread(FieldMethod, method, "a Method that is no Method constant of net/http")
	}
	if pattern, ok := fields[FieldPattern]; !ok {
		unread(FieldPattern, nil, "a declaration that names no Pattern")
	} else if declaration.Pattern, ok = r.pattern(pattern); !ok {
		unread(FieldPattern, pattern, "a Pattern that is neither a string literal nor a string constant")
	}
	if handler, ok := fields[FieldHandler]; !ok {
		unread(FieldHandler, nil, "a declaration that names no Handler")
	} else if read.Handler = r.handler(handler); read.Handler == nil {
		unread(FieldHandler, handler, "a Handler that is no method of package api, as (*server).name or s.name writes one")
	} else {
		declaration.Handler = read.Handler.FullName()
	}
	if scopes, ok := fields[FieldOAuthScopes]; ok {
		if declaration.Scopes, ok = r.scopes(scopes); !ok {
			unread(FieldOAuthScopes, scopes, "OAuthScopes that are neither a literal of string constants nor a package-level variable holding one")
		}
	}

	var shape routeShape
	if value, ok := fields[FieldShape]; ok {
		if shape, ok = r.shape(value); !ok {
			unread(FieldShape, value, "a Shape that is no routeShape literal naming each field, whose Params and Request hold values of a type that is no interface and whose Multipart is a constant")
		}
	}

	if !row {
		if hook, ok := fields[FieldTestHook]; ok {
			if declaration.TestHook, ok = r.boolean(hook); !ok {
				unread(FieldTestHook, hook, "a TestHook that is no constant")
			}
		}
		read.Query, read.Request, declaration.Multipart = shape.params, shape.request, shape.multipart
	} else {
		if versions, ok := fields[FieldVersions]; ok {
			if declaration.OnlyV2, ok = r.onlyV2(versions); !ok {
				unread(FieldVersions, versions, "Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with")
			}
		}
		if marked, ok := fields[FieldOfINFRA979]; ok {
			if declaration.OfINFRA979, ok = r.boolean(marked); !ok {
				unread(FieldOfINFRA979, marked, "an OfINFRA979 that is no constant")
			}
		}
		if exempt, ok := fields[FieldNoRequestKey]; ok {
			if declaration.NoRequestKey, ok = r.boolean(exempt); !ok {
				unread(FieldNoRequestKey, exempt, "a NoRequestKey that is no constant")
			}
		}
		if query, ok := fields[FieldQuery]; ok {
			if read.Query, ok = r.typeOf(query); !ok {
				unread(FieldQuery, query, "a Query holding a value of an interface type, whose own type the reader cannot tell")
			}
		}
		var body types.Type
		bodyRead := true
		if value, ok := fields[FieldBody]; ok {
			var kind string
			var arms []Arm
			if kind, arms, body, bodyRead = r.body(value); bodyRead {
				declaration.BodyKind, declaration.Arms = kind, arms
			} else {
				unread(FieldBody, value, "a Body that is no requestBody literal naming each field, whose Kind is a constant, whose Type holds a value of a type that is no interface, "+
					"and whose Arms are a map literal, or a package-level variable holding one, of string constants to such values")
			}
		}
		if bodyRead {
			switch declaration.BodyKind {
			case "bodyJSON", "bodyUpload":
				read.Request, declaration.Multipart = body, declaration.BodyKind == "bodyUpload"
			default:
				read.Request, declaration.Multipart = shape.request, shape.multipart
			}
		}
	}
	if read.Query != nil {
		declaration.Query = types.TypeString(read.Query, nil)
	}
	if read.Request != nil {
		declaration.Request = types.TypeString(read.Request, nil)
	}
	r.result.Declared = append(r.result.Declared, *read)
	r.result.Table.Declarations = append(r.result.Table.Declarations, *declaration)
}

type routeShape struct {
	params, request types.Type
	multipart       bool
}

func (r *reader) shape(expression ast.Expr) (shape routeShape, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return shape, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return shape, false
	}
	if params, named := fields["Params"]; named {
		if shape.params, ok = r.typeOf(params); !ok {
			return shape, false
		}
	}
	if request, named := fields["Request"]; named {
		if shape.request, ok = r.typeOf(request); !ok {
			return shape, false
		}
	}
	if multipart, named := fields["Multipart"]; named {
		if shape.multipart, ok = r.boolean(multipart); !ok {
			return shape, false
		}
	}
	return shape, true
}

func keyed(literal *ast.CompositeLit) (map[string]ast.Expr, bool) {
	fields := make(map[string]ast.Expr, len(literal.Elts))
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil, false
		}
		key, ok := pair.Key.(*ast.Ident)
		if !ok {
			return nil, false
		}
		fields[key.Name] = pair.Value
	}
	return fields, true
}

func (r *reader) constantOf(expression ast.Expr) *types.Const {
	switch name := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object, _ := r.pass.TypesInfo.Uses[name].(*types.Const)
		return object
	case *ast.SelectorExpr:
		object, _ := r.pass.TypesInfo.Uses[name.Sel].(*types.Const)
		return object
	}
	return nil
}

func (r *reader) httpMethod(expression ast.Expr) (string, bool) {
	object := r.constantOf(expression)
	if object == nil || object.Pkg() == nil || object.Pkg().Path() != "net/http" || !strings.HasPrefix(object.Name(), "Method") || object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

func (r *reader) pattern(expression ast.Expr) (string, bool) {
	expression = ast.Unparen(expression)
	if literal, ok := expression.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		text, err := strconv.Unquote(literal.Value)
		return text, err == nil
	}
	if object := r.constantOf(expression); object != nil && object.Val().Kind() == constant.String {
		return constant.StringVal(object.Val()), true
	}
	return "", false
}

func (r *reader) handler(expression ast.Expr) *types.Func {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := r.pass.TypesInfo.Selections[selector]
	if selection == nil || (selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr) {
		return nil
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Pkg() != r.pass.Pkg {
		return nil
	}
	return method
}

func (r *reader) boolean(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(value), true
}

func (r *reader) onlyV2(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil {
		return false, false
	}
	only, ok := r.pass.Pkg.Scope().Lookup("onlyV2").(*types.Const)
	if !ok {
		return false, false
	}
	return constant.Compare(value, token.EQL, only.Val()), true
}

func (r *reader) typeOf(expression ast.Expr) (types.Type, bool) {
	held := r.pass.TypesInfo.TypeOf(expression)
	switch {
	case held == nil:
		return nil, false
	case types.Identical(held, types.Typ[types.UntypedNil]):
		return nil, true
	case types.IsInterface(held):
		return nil, false
	}
	return held, true
}

func (r *reader) literalValue(expression ast.Expr) (*ast.CompositeLit, bool) {
	expression = ast.Unparen(expression)
	if name, ok := expression.(*ast.Ident); ok {
		if object, ok := r.pass.TypesInfo.Uses[name].(*types.Var); ok {
			expression = ast.Unparen(r.values[object])
		}
	}
	literal, ok := expression.(*ast.CompositeLit)
	return literal, ok
}

// Alternatives is what a declaration's OAuthAlternative and its Authorities' Alternative fields
// name: the value of each the reader read, in the order of the fields, each package-level variable
// it took a literal of them from, and why it could read no further, "" where it read them all.
type Alternatives struct {
	Values  []constant.Value
	Through []*types.Var
	Unread  string
}

func (r *reader) alternatives(fields map[string]ast.Expr) Alternatives {
	var read Alternatives
	named := func(value ast.Expr, whose string) bool {
		held := r.pass.TypesInfo.Types[value].Value
		if held == nil {
			read.Unread = whose + " names an alternative that is no constant"
			return false
		}
		read.Values = append(read.Values, held)
		return true
	}
	if value, ok := fields["OAuthAlternative"]; ok && !named(value, "its OAuthAlternative") {
		return read
	}
	value, ok := fields["Authorities"]
	if !ok {
		return read
	}
	list, why := r.heldLiteral(value, &read.Through)
	if why != "" {
		read.Unread = "its Authorities " + why
		return read
	}
	for _, element := range list.Elts {
		authority, why := r.heldLiteral(element, &read.Through)
		if why != "" {
			read.Unread = "an authority of it " + why
			return read
		}
		keys, ok := keyed(authority)
		if !ok {
			read.Unread = "an authority of it names its fields by no key"
			return read
		}
		if value, ok := keys["Alternative"]; ok && !named(value, "an authority of it") {
			return read
		}
	}
	return read
}

func (r *reader) heldLiteral(expression ast.Expr, through *[]*types.Var) (*ast.CompositeLit, string) {
	seen := map[*types.Var]bool{}
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.CompositeLit:
			return x, ""
		case *ast.Ident:
			variable, _ := r.pass.TypesInfo.Uses[x].(*types.Var)
			if value, declared := r.values[variable]; declared && !seen[variable] {
				seen[variable] = true
				if !slices.Contains(*through, variable) {
					*through = append(*through, variable)
				}
				expression = value
				continue
			}
		}
		return nil, "is no composite literal, nor a package-level variable that holds one"
	}
}

func (r *reader) scopes(expression ast.Expr) ([]string, bool) {
	literal, ok := r.literalValue(expression)
	if !ok {
		return nil, false
	}
	scopes := make([]string, 0, len(literal.Elts))
	for _, element := range literal.Elts {
		value := r.pass.TypesInfo.Types[element].Value
		if value == nil || value.Kind() != constant.String {
			return nil, false
		}
		scopes = append(scopes, constant.StringVal(value))
	}
	return scopes, true
}

func (r *reader) body(expression ast.Expr) (kind string, arms []Arm, held types.Type, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return "", nil, nil, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return "", nil, nil, false
	}
	if value, named := fields["Kind"]; named {
		object := r.constantOf(value)
		if object == nil {
			return "", nil, nil, false
		}
		kind = object.Name()
	}
	if value, named := fields["Type"]; named {
		if held, ok = r.typeOf(value); !ok {
			return "", nil, nil, false
		}
	}
	if value, named := fields["Arms"]; named {
		listed, ok := r.literalValue(value)
		if !ok {
			return "", nil, nil, false
		}
		arms = make([]Arm, 0, len(listed.Elts))
		for _, element := range listed.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return "", nil, nil, false
			}
			key := r.pass.TypesInfo.Types[pair.Key].Value
			arm, ok := r.typeOf(pair.Value)
			if key == nil || key.Kind() != constant.String || !ok || arm == nil {
				return "", nil, nil, false
			}
			arms = append(arms, Arm{Value: constant.StringVal(key), Type: types.TypeString(arm, nil)})
		}
		slices.SortFunc(arms, func(a, b Arm) int { return strings.Compare(a.Value, b.Value) })
	}
	return kind, arms, held, true
}
