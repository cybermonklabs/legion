package program

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The summary's record of what each function hands a sink: its WritesStatus sites, where each
// result it returns comes from and the package-level variables it changes, the package's contexts,
// rows and sentinels, and the text a WritesStatus site and a returned result are written as.

// readStatus reads n's WritesStatus sites, where each result it returns that is an error, a code
// or a func value comes from, and the package-level variables it changes; recordCalls reads its
// calls' error and func arguments through the same sink.
func (b *builder) readStatus(n *node) {
	n.sink = NewSink(b.pass.TypesInfo, n.body, n.sig)
	n.sink.ReadBodies(b.bodyOf)
	n.statuses = n.sink.Sites()
	n.returns = n.sink.Returns()
	n.funcReturns = n.sink.FuncReturns()
	n.assigns = n.sink.Assigned()
}

// bodyOf is the body of fn, a declared function of the package; nil for any other.
func (b *builder) bodyOf(fn *types.Func) *ast.BlockStmt {
	if n := b.declared[fn]; n != nil {
		return n.body
	}
	return nil
}

// Assigned is each package-level variable the body, but its function literals, assigns, takes
// the address of, or stores through: a target, an operand of & or the receiver of a call of a
// pointer method on a variable that is no pointer, rooted at the variable through fields,
// elements, pointees, slices and type assertions. A variable of a package outside the module
// counts only where the body can hand it code of the module: through &, or by a value or a
// pointer method's argument that is neither nil nor Inert. So syscall.ForkLock.RLock() and
// `flagSnapshot = nil` change no such variable, and `http.DefaultTransport = f` does.
func (s *Sink) Assigned() []*types.Var {
	var assigned []*types.Var
	carries := func(value types.TypeAndValue) bool {
		return !value.IsNil() && (value.Type == nil || !Inert(value.Type))
	}
	add := func(expression ast.Expr, carried bool) {
		variable := s.rootVar(expression)
		if variable == nil || slices.Contains(assigned, variable) || !carried && !report.InModule(variable.Pkg().Path()) {
			return
		}
		assigned = append(assigned, variable)
	}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if len(x.Rhs) == len(x.Lhs) {
					add(target, carries(s.info.Types[x.Rhs[index]]))
					continue
				}
				tuple, _ := s.info.TypeOf(x.Rhs[0]).(*types.Tuple)
				add(target, tuple == nil || index >= tuple.Len() || carries(types.TypeAndValue{Type: tuple.At(index).Type()}))
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						add(target, carries(types.TypeAndValue{Type: s.info.TypeOf(target)}))
					}
				}
			}
		case *ast.IncDecStmt:
			add(x.X, false)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				add(x.X, true)
			}
		case *ast.CallExpr:
			selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if !ok {
				break
			}
			fn, ok := s.info.Uses[selector.Sel].(*types.Func)
			if !ok || fn.Signature().Recv() == nil {
				break
			}
			if _, pointer := fn.Signature().Recv().Type().(*types.Pointer); !pointer {
				break
			}
			if t := s.info.TypeOf(selector.X); t != nil {
				if _, isPointer := t.Underlying().(*types.Pointer); !isPointer {
					add(selector.X, slices.ContainsFunc(x.Args, func(argument ast.Expr) bool { return carries(s.info.Types[argument]) }))
				}
			}
		}
		return true
	})
	return assigned
}

// rootVar is the package-level variable expression reaches through fields, elements, pointees,
// slices and type assertions; nil where it roots at anything else.
func (s *Sink) rootVar(expression ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.Ident:
			if variable, ok := s.info.Uses[x].(*types.Var); ok && packageLevel(variable) {
				return variable
			}
			return nil
		case *ast.SelectorExpr:
			if variable, ok := s.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
				return variable
			}
			expression = x.X
		case *ast.IndexExpr:
			expression = x.X
		case *ast.IndexListExpr:
			expression = x.X
		case *ast.StarExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		case *ast.TypeAssertExpr:
			expression = x.X
		default:
			return nil
		}
	}
}

// recordContexts writes each type the package's files declare that implements context.Context
// with an Err of its own (declaresErr).
func (b *builder) recordContexts() {
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.TYPE {
				continue
			}
			for _, spec := range general.Specs {
				object, ok := b.pass.TypesInfo.Defs[spec.(*ast.TypeSpec).Name].(*types.TypeName)
				if ok && !types.IsInterface(object.Type()) && implementsContext(object.Type()) && declaresErr(object) {
					b.pkg.Contexts = append(b.pkg.Contexts, b.str(objectName(object)))
				}
			}
		}
	}
}

// recordRows writes each type of the module whose value the package's files hand on as a pgx.Row
// or a pgx.CollectableRow: as an argument, a result, a value assigned or declared, an element or
// a field of a composite literal, or the operand of a conversion.
func (b *builder) recordRows() {
	info := b.pass.TypesInfo
	recorded := map[string]bool{}
	hand := func(target types.Type, value ast.Expr) {
		if target == nil || !pgxType(target, "Row", "CollectableRow") {
			return
		}
		t := info.TypeOf(value)
		if pointer, ok := t.(*types.Pointer); ok {
			t = pointer.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
			return
		}
		if name := objectName(named.Obj()); !recorded[name] {
			recorded[name] = true
			b.pkg.Rows = append(b.pkg.Rows, b.str(name))
		}
	}
	var visit func(body ast.Node, results *types.Tuple)
	visit = func(body ast.Node, results *types.Tuple) {
		ast.Inspect(body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				if signature, ok := info.TypeOf(x).(*types.Signature); ok {
					visit(x.Body, signature.Results())
				}
				return false
			case *ast.CallExpr:
				if info.Types[x.Fun].IsType() && len(x.Args) == 1 {
					hand(info.TypeOf(x.Fun), x.Args[0])
					break
				}
				signature, ok := info.TypeOf(x.Fun).(*types.Signature)
				if !ok {
					break
				}
				for index, argument := range x.Args {
					switch params := signature.Params(); {
					case signature.Variadic() && index >= params.Len()-1 && !x.Ellipsis.IsValid():
						if slice, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
							hand(slice.Elem(), argument)
						}
					case index < params.Len():
						hand(params.At(index).Type(), argument)
					}
				}
			case *ast.ReturnStmt:
				if results != nil && len(x.Results) == results.Len() {
					for index, result := range x.Results {
						hand(results.At(index).Type(), result)
					}
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for index, target := range x.Lhs {
						hand(info.TypeOf(target), x.Rhs[index])
					}
				}
			case *ast.ValueSpec:
				if x.Type != nil {
					for _, value := range x.Values {
						hand(info.TypeOf(x.Type), value)
					}
				}
			case *ast.CompositeLit:
				switch u := info.TypeOf(x).Underlying().(type) {
				case *types.Struct:
					for index, element := range x.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := pair.Key.(*ast.Ident); ok {
								if field, ok := info.Uses[key].(*types.Var); ok {
									hand(field.Type(), pair.Value)
								}
							}
						} else if index < u.NumFields() {
							hand(u.Field(index).Type(), element)
						}
					}
				case *types.Slice:
					for _, element := range x.Elts {
						hand(u.Elem(), element)
					}
				}
			}
			return true
		})
	}
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			switch x := declared.(type) {
			case *ast.FuncDecl:
				if fn, ok := info.Defs[x.Name].(*types.Func); ok && x.Body != nil {
					visit(x.Body, fn.Signature().Results())
				}
			case *ast.GenDecl:
				visit(x, nil)
			}
		}
	}
}

// declaresErr reports whether the type object names declares an Err method itself, on the type or
// its pointer: a type that only embeds a context takes that context's Err, which answers
// context.Canceled or context.DeadlineExceeded.
func declaresErr(object *types.TypeName) bool {
	named, ok := object.Type().(*types.Named)
	if !ok {
		return false
	}
	for index := range named.NumMethods() {
		if named.Method(index).Name() == "Err" {
			return true
		}
	}
	return false
}

// implementsContext reports whether t or its pointer has context.Context's methods, by their
// names and the number of their parameters and results.
func implementsContext(t types.Type) bool {
	set := types.NewMethodSet(types.NewPointer(t))
	for name, arity := range map[string][2]int{"Deadline": {0, 2}, "Done": {0, 1}, "Err": {0, 1}, "Value": {1, 1}} {
		selection := set.Lookup(nil, name)
		if selection == nil {
			return false
		}
		signature := selection.Type().(*types.Signature)
		if signature.Params().Len() != arity[0] || signature.Results().Len() != arity[1] {
			return false
		}
	}
	return true
}

// recordSentinels writes each package-level variable of type error that the package's files
// declare with a value, and where that value comes from by the declaration alone.
func (b *builder) recordSentinels() {
	sink := NewSink(b.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Values) != len(value.Names) {
					continue
				}
				for index, name := range value.Names {
					variable, ok := b.pass.TypesInfo.Defs[name].(*types.Var)
					if !ok || !types.Identical(variable.Type(), errorType) {
						continue
					}
					b.pkg.Sentinels = append(b.pkg.Sentinels, Sentinel{Var: b.str(objectName(variable)), From: b.declaredReads(sink.Origins(value.Values[index]))})
				}
			}
		}
	}
}

// declaredReads writes origins read off a declaration, where a result of a call is unread, named
// by its call.
func (b *builder) declaredReads(origins []Origin) []Read {
	reads := make([]Read, len(origins))
	for index, origin := range origins {
		read := Read{Kind: origin.Kind, Value: origin.Value, Name: b.str(origin.Name), Result: origin.Result, Variadic: origin.Variadic, Ended: origin.Ended, Of: b.declaredReads(origin.Of)}
		switch origin.Kind {
		case ReadResult:
			read = Read{Kind: ReadUnread, Name: b.str("call " + types.ExprString(origin.Call.Fun))}
		case ReadFuncCall:
			read = Read{Kind: ReadUnread, Name: b.str(origin.Name)}
		}
		reads[index] = read
	}
	return reads
}

// recordStatus writes n's WritesStatus sites beside census, its other census sites, in the order of
// the body's source, and where each result it returns comes from, each name in Strings and each
// call by its place in n's recorded calls. A result whose every origin is nil is left out; an
// unread origin is kept by its name, which a Holds stop's holdings name (the capability census's
// "<function> returns <origin> <type>").
func (b *builder) recordStatus(n *node, census []CensusSite) ([]CensusSite, []Returned) {
	if len(n.statuses) > 0 {
		for _, site := range n.statuses {
			census = append(census, CensusSite{At: b.pos(site.At), Kind: WritesStatus, Name: b.str(site.Name), Status: b.reads(n, site.Reads)})
		}
		slices.SortStableFunc(census, func(x, y CensusSite) int {
			return cmp.Or(cmp.Compare(x.At.Line, y.At.Line), cmp.Compare(x.At.Column, y.At.Column))
		})
	}
	var returned []Returned
	for _, each := range n.returns {
		if slices.ContainsFunc(each.From, func(origin Origin) bool { return origin.Kind != ReadNil }) {
			returned = append(returned, Returned{Result: each.Result, From: b.reads(n, each.From)})
		}
	}
	return census, returned
}

// reads writes origins as the summary keeps them: a result of an error or a code read off a call
// the summary keeps none of is unread, named by its call, since nothing names the function the
// call runs.
func (b *builder) reads(n *node, origins []Origin) []Read {
	if len(origins) == 0 {
		return nil
	}
	reads := make([]Read, len(origins))
	for index, origin := range origins {
		read := Read{Kind: origin.Kind, Value: origin.Value, Name: b.str(origin.Name), Result: origin.Result, Variadic: origin.Variadic, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
		switch {
		case origin.Kind == ReadResult && (origin.Name == "" || strings.HasPrefix(origin.Name, InterfaceResult)):
			unread := Read{Kind: ReadUnread, Name: b.str("call " + types.ExprString(origin.Call.Fun))}
			if origin.Name != "" {
				unread = read.Of[0]
			}
			read = unread
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read = Read{Kind: ReadResult, Value: origin.Value, Name: b.str(origin.Name), Call: c.index + 1, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
				}
			}
			if holder, c := b.heldCall(n, origin.Call); c != nil {
				read = Read{Kind: ReadResult, Value: origin.Value, Name: b.str(origin.Name), Call: c.index + 1, In: holder.index + 1, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
			}
		case origin.Kind == ReadFunc:
			read = Read{Kind: ReadUnread, Name: b.str("function the summary keeps none of")}
			for _, t := range b.functionValue(origin.Expr) {
				switch value, ok := b.value(t); {
				case ok && value.Func != 0:
					read = Read{Kind: ReadFunc, Value: value.Func}
				case ok && value.Interface > 0 && value.Method >= 0:
					read = Read{Kind: ReadFunc, Value: value.Method, Interface: value.Interface}
				case !ok:
					read = Read{Kind: ReadInert, Name: b.str(b.inertName(t))}
				}
			}
		case origin.Kind == ReadArgument:
			if name, iface, typed := b.argumentType(origin.Expr, origin.Elements); typed {
				read.Name, read.Interface = name, iface
			}
		case origin.Kind == ReadCapture:
			read = b.capture(n, origin.Var, origin.Elements)
		case origin.Kind == ReadStored && origin.Var == nil:
			read = Read{Kind: ReadStored, Name: b.str(origin.Name)}
		case origin.Kind == ReadStored:
			read = Read{Kind: ReadUnread, Name: b.str("stored " + origin.Var.Name())}
			if key := b.keyer.Key(origin.Var.Origin()); key != "" {
				read = Read{Kind: ReadStored, Name: b.str(key)}
			}
		case origin.Kind == ReadFuncCall, origin.Kind == ReadOutside && origin.Call != nil:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
		case origin.Call != nil && origin.Kind == ReadCallback:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
			if read.Call == 0 && origin.Kind == ReadCallback {
				read.Kind, read.Name = ReadUnread, b.str("callback "+types.ExprString(origin.Call.Args[origin.Value]))
			}
		case origin.Kind == ReadHook:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
			if read.Call == 0 {
				read.Kind, read.Name = ReadUnread, b.str(fmt.Sprintf("hook %d of call %s", origin.Value, types.ExprString(origin.Call.Fun)))
			}
		}
		reads[index] = read
	}
	return reads
}

// heldCall is expression, a call one of the function literals n holds makes, as the summary keeps
// it, with that literal; nil where n's own body makes it, where no literal n holds makes it, and
// where the summary keeps neither the literal nor the call.
func (b *builder) heldCall(n *node, expression *ast.CallExpr) (*node, *call) {
	if n.body == nil || expression.Pos() < n.body.Pos() || expression.End() > n.body.End() {
		return nil, nil
	}
	for _, each := range b.nodes {
		if each == n || !each.recorded {
			continue
		}
		holder := each.within
		for holder != nil && holder != n {
			holder = holder.within
		}
		if holder == nil {
			continue
		}
		for _, c := range each.calls {
			if c.expr == expression && c.index >= 0 {
				return each, c
			}
		}
	}
	return nil, nil
}

// capture is variable, which the function literal n captures, read in the frame of the function
// that declares it: as a func value (Sink.Captured), with elements as the elements it holds
// (Sink.CapturedElements), or as an error (Sink.CapturedError), by its type; unread where that
// function is not kept, or where it cannot read the variable there.
func (b *builder) capture(n *node, variable *types.Var, elements bool) Read {
	unread := Read{Kind: ReadUnread, Name: b.str("capture " + variable.Name())}
	declaring := n.within
	for declaring != nil && !declares(declaring.body, declaring.sig, variable) {
		declaring = declaring.within
	}
	if declaring == nil || !declaring.recorded || declaring.sink == nil {
		return unread
	}
	var origins []Origin
	var ok bool
	switch _, isFunc := variable.Type().Underlying().(*types.Signature); {
	case elements:
		origins, ok = declaring.sink.CapturedElements(variable, n.at)
	case isFunc:
		origins, ok = declaring.sink.Captured(variable, n.at)
	default:
		origins, ok = declaring.sink.CapturedError(variable)
	}
	if !ok {
		return unread
	}
	return Read{Kind: ReadCapture, Value: declaring.index + 1, Of: b.reads(declaring, origins)}
}

// declares reports whether variable is a local of body or a parameter, a result or the receiver of
// sig.
func declares(body *ast.BlockStmt, sig *types.Signature, variable *types.Var) bool {
	if body != nil && body.Pos() <= variable.Pos() && variable.Pos() < body.End() {
		return true
	}
	if sig == nil {
		return false
	}
	return sig.Recv() == variable || slices.Contains(slices.Collect(sig.Params().Variables()), variable) ||
		slices.Contains(slices.Collect(sig.Results().Variables()), variable)
}

// Writing is what a WritesStatus site of the package says: "status <what it calls> <how it reads
// each status>", WriteHeader for a call of it (StatusSite), and for each argument that holds none,
// "-".
func (p *Package) Writing(site CensusSite) string {
	name := strings.Replace(p.Strings[site.Name], report.ModulePath+"/", "", 1)
	if name == "" {
		name = "WriteHeader"
	}
	text := "status " + name
	for _, read := range site.Status {
		text += " " + p.readText(read)
	}
	return text
}

// ReturnedText is where one result of a function of the package comes from: "returns <result>
// <each origin>", " or " between two.
func (p *Package) ReturnedText(returned Returned) string {
	from := make([]string, len(returned.From))
	for index, read := range returned.From {
		from[index] = p.readText(read)
	}
	return "returns " + strconv.Itoa(returned.Result) + " " + strings.Join(from, " or ")
}

func (p *Package) readText(read Read) string {
	name := strings.TrimPrefix(p.Strings[read.Name], report.ModulePath+"/")
	of := func() string {
		texts := make([]string, len(read.Of))
		for index, each := range read.Of {
			texts[index] = p.readText(each)
		}
		return strings.Join(texts, " ")
	}
	switch read.Kind {
	case ReadNone:
		return "-"
	case ReadConstant:
		return strconv.Itoa(read.Value)
	case ReadParam:
		return "param " + strconv.Itoa(read.Value)
	case ReadCode:
		return "code " + name
	case ReadCodeStatus:
		return "(status of " + of() + ")"
	case ReadResult:
		if read.Call > 0 {
			return fmt.Sprintf("(result %d of call %d)", read.Value, read.Call-1)
		}
		return fmt.Sprintf("(result %d of %s %s)", read.Value, name, of())
	case ReadEither:
		return "(either " + of() + ")"
	case ReadNil:
		return "nil"
	case ReadBuilt:
		return "built " + name
	case ReadVar:
		return "var " + name
	case ReadField:
		return "field " + name
	case ReadNotFound:
		if name != "" {
			return "notfound " + name
		}
		return "notfound"
	case ReadDatabase:
		return "database"
	case ReadRowParam:
		return "notfound row of param " + strconv.Itoa(read.Value)
	case ReadCallback:
		return fmt.Sprintf("(result %d of the function argument %d of call %d passes)", read.Result, read.Value, read.Call-1)
	case ReadHook:
		return fmt.Sprintf("(error of hook %d of call %d)", read.Value, read.Call-1)
	case ReadParamCall:
		return fmt.Sprintf("(result %d of a call of param %d)", read.Result, read.Value)
	case ReadFuncCall:
		return fmt.Sprintf("(result %d of a call of %s)", read.Result, of())
	case ReadFunc:
		if read.Interface > 0 {
			return fmt.Sprintf("method %d of interface %d", read.Value, read.Interface-1)
		}
		return "func " + strconv.Itoa(read.Value)
	case ReadCapture:
		return fmt.Sprintf("(capture in function %d of %s)", read.Value-1, of())
	case ReadStored:
		return "stored " + name
	case ReadVariadic:
		return "element of param " + strconv.Itoa(read.Value)
	case ReadOutside:
		switch {
		case read.Value == 1:
			return "inert " + name
		case len(read.Of) > 0:
			return "(outside " + name + " passing " + of() + ")"
		}
		return "outside " + name
	case ReadArgument:
		if len(read.Of) > 0 {
			return fmt.Sprintf("(argument %d %s)", read.Value, of())
		}
		return fmt.Sprintf("(argument %d %s)", read.Value, name)
	case ReadInert:
		return "inert"
	case ReadUnread:
		if name != "" {
			return "(unread " + name + ")"
		}
	}
	return "unread"
}
