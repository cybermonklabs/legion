package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

type reader struct {
	prog     *program
	routes   []*route
	senders  map[string]*sender
	decoders map[string]bool
	helpers  []*helper
	sending  map[string]bool
	sets     map[types.Object][]ast.Expr
	uses     map[types.Object][]*ast.Ident
}

type frame struct {
	pkg   *packages.Package
	vars  map[types.Object]*value
	outer *frame
	types map[types.Object]types.Type
	depth int
}

func (f *frame) lookup(object types.Object) *value {
	for ; f != nil; f = f.outer {
		if bound := f.vars[object]; bound != nil {
			return bound
		}
	}
	return nil
}

type value struct {
	expr    ast.Expr
	frame   *frame
	added   []entry
	hole    *types.Var
	answer  *answer
	lit     string
	carried bool
}

func (v *value) beside(expr ast.Expr) *value { return &value{expr: expr, frame: v.frame} }

type entry struct {
	key   string
	value *value
}

type request struct {
	call     *ast.CallExpr
	frame    *frame
	sender   *sender
	name     string
	method   string
	target   *value
	args     map[string]*value
	order    []string
	required int
}

const anySuccess = 2

type answer struct {
	request *request
	decoded types.Type
}

type condition struct {
	hole  *types.Var
	value string
	same  bool
}

type state struct {
	frame      *frame
	conditions []condition
	requests   []*request
	result     *value
	ended      bool
	partial    bool
}

func (s *state) bind(object types.Object, v *value) {
	after := *s.frame
	after.vars = maps.Clone(s.frame.vars)
	after.vars[object] = v
	s.frame = &after
}

type fault string

func (f fault) Error() string { return string(f) }

func newReader(prog *program, in input) (*reader, error) {
	r := &reader{
		prog: prog, senders: map[string]*sender{}, decoders: map[string]bool{},
		sending: map[string]bool{}, sets: map[types.Object][]ast.Expr{}, uses: map[types.Object][]*ast.Ident{},
	}
	for _, text := range in.Routes {
		r.routes = append(r.routes, parseRoute(text))
	}
	for i := range in.Senders {
		key, err := r.keyOf(in, in.Senders[i].Func)
		if err != nil {
			return nil, err
		}
		f := r.prog.funcs[key]
		parameters := f.pkg.TypesInfo.Defs[f.decl.Name].(*types.Func).Signature().Params()
		if !slices.ContainsFunc(slices.Collect(parameters.Variables()), func(v *types.Var) bool { return v.Name() == in.Senders[i].Target }) {
			return nil, fmt.Errorf("%s takes no %s", in.Senders[i].Func, in.Senders[i].Target)
		}
		r.senders[key] = &in.Senders[i]
	}
	for _, name := range in.Decoders {
		key, err := r.keyOf(in, name)
		if err != nil {
			return nil, err
		}
		r.decoders[key] = true
	}
	r.index()
	var faults []error
	for _, name := range in.Helpers {
		key, err := r.keyOf(in, name)
		if err == nil {
			var h *helper
			h, err = r.readHelper(name, prog.funcs[key])
			r.helpers = append(r.helpers, h)
		}
		faults = append(faults, err)
	}
	return r, errors.Join(faults...)
}

func (r *reader) keyOf(in input, name string) (string, error) {
	short, rest, _ := strings.Cut(name, ".")
	path := in.Packages[short]
	keys := []string{path + "." + rest}
	if typ, method, ok := strings.Cut(rest, "."); ok {
		keys = []string{"(*" + path + "." + typ + ")." + method, "(" + path + "." + typ + ")." + method}
	}
	for _, key := range keys {
		if r.prog.funcs[key] != nil {
			return key, nil
		}
	}
	return "", fmt.Errorf("%s is no function of the packages that the input names", name)
}

func (r *reader) index() {
	calls := map[string][]string{}
	for key, f := range r.prog.funcs {
		info := f.pkg.TypesInfo
		ast.Inspect(f.decl, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if callee := calleeOf(info, call); callee != nil {
					calls[callee.FullName()] = append(calls[callee.FullName()], key)
				}
			}
			return true
		})
	}
	var spread func(string)
	spread = func(key string) {
		for _, caller := range calls[key] {
			if !r.sending[caller] {
				r.sending[caller] = true
				spread(caller)
			}
		}
	}
	for key := range r.senders {
		r.sending[key] = true
		spread(key)
	}
	read := map[*ast.File]bool{}
	for _, f := range r.prog.funcs {
		for _, file := range f.pkg.Syntax {
			if !read[file] {
				read[file] = true
				r.indexFile(file, f.pkg.TypesInfo)
			}
		}
	}
	for _, file := range r.prog.files {
		if !read[file.ast] {
			r.indexFile(file.ast, file.pkg.TypesInfo)
		}
	}
}

func (r *reader) indexFile(file *ast.File, info *types.Info) {
	set := func(target ast.Expr, by ast.Expr) {
		name := rootOf(target)
		if name == nil {
			return
		}
		if name != ast.Unparen(target) {
			by = nil
		}
		if object := info.ObjectOf(name); object != nil {
			r.sets[object] = append(r.sets[object], by)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if object := info.Uses[n]; object != nil {
				r.uses[object] = append(r.uses[object], n)
			}
		case *ast.AssignStmt:
			for i, target := range n.Lhs {
				var by ast.Expr
				if len(n.Lhs) == len(n.Rhs) && (n.Tok == token.ASSIGN || n.Tok == token.DEFINE) {
					by = n.Rhs[i]
				}
				set(target, by)
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				var by ast.Expr
				if len(n.Names) == len(n.Values) {
					by = n.Values[i]
				}
				set(name, by)
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{n.Key, n.Value} {
				if target != nil {
					set(target, nil)
				}
			}
		case *ast.IncDecStmt:
			set(n.X, nil)
		case *ast.Field:
			for _, name := range n.Names {
				set(name, nil)
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				set(n.X, nil)
				set(n.X, nil)
			}
		}
		return true
	})
}

func (r *reader) setOnce(object types.Object, info *types.Info) ast.Expr {
	sets := r.sets[object]
	if _, ok := object.(*types.Var); !ok || len(sets) != 1 || sets[0] == nil {
		return nil
	}
	steady := true
	ast.Inspect(sets[0], func(n ast.Node) bool {
		if name, ok := n.(*ast.Ident); ok {
			if held, ok := info.ObjectOf(name).(*types.Var); ok && !held.IsField() && len(r.sets[held]) > 1 {
				steady = false
			}
		}
		return steady
	})
	if !steady {
		return nil
	}
	return sets[0]
}

func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	callee, _ := typeutil.Callee(info, call).(*types.Func)
	if callee != nil {
		callee = callee.Origin()
	}
	return callee
}

func (r *reader) eval(expr ast.Expr, s *state) (*value, error) {
	expr = ast.Unparen(expr)
	info := s.frame.pkg.TypesInfo
	switch e := expr.(type) {
	case *ast.Ident:
		if bound := s.frame.lookup(info.ObjectOf(e)); bound != nil {
			return bound, nil
		}
	case *ast.CallExpr:
		return r.call(e, s)
	case *ast.FuncLit:
		return &value{expr: expr, frame: s.frame}, nil
	case *ast.SelectorExpr:
		if info.Selections[e] != nil {
			held, err := r.eval(e.X, s)
			if err != nil {
				return nil, err
			}
			if held.answer != nil {
				s.partial = true
				return &value{}, nil
			}
		}
	}
	if s.frame.depth > 0 && r.sends(expr, info) {
		return nil, fault("a request stands inside another expression")
	}
	return &value{expr: expr, frame: s.frame}, nil
}

func (r *reader) call(call *ast.CallExpr, s *state) (*value, error) {
	info := s.frame.pkg.TypesInfo
	plain := &value{expr: call, frame: s.frame}
	if info.Types[call.Fun].IsType() || info.Types[call.Fun].IsBuiltin() {
		return plain, nil
	}
	callee := calleeOf(info, call)
	var signature *types.Signature
	if callee != nil {
		signature = callee.Signature()
	} else if signature, _ = info.TypeOf(call.Fun).Underlying().(*types.Signature); signature == nil {
		return plain, nil
	}
	args := make([]*value, len(call.Args))
	takesAnswer := false
	for i, arg := range call.Args {
		held, err := r.eval(arg, s)
		if err != nil {
			return nil, err
		}
		args[i] = held
		takesAnswer = takesAnswer || held.answer != nil
	}
	refuse := func() (*value, error) {
		if takesAnswer {
			return nil, fault("the answer goes to " + r.calledName(info, call))
		}
		return plain, nil
	}
	if callee == nil {
		literal, outer := r.closure(call.Fun, s.frame)
		if literal == nil || !takesAnswer && !r.sends(literal.Body, info) {
			return refuse()
		}
		return r.follow(call, s, &frame{pkg: s.frame.pkg, outer: outer}, literal.Type, literal.Body, args)
	}
	key := callee.FullName()
	if sender := r.senders[key]; sender != nil {
		return r.send(call, s, sender, callee, args)
	}
	if r.decoders[key] {
		for _, arg := range args {
			if arg.answer != nil && arg.answer.decoded == nil {
				decoded := info.TypeOf(call)
				if parameter, ok := decoded.(*types.TypeParam); ok {
					if given := s.frame.types[parameter.Obj()]; given != nil {
						decoded = given
					}
				}
				return &value{answer: &answer{request: arg.answer.request, decoded: decoded}}, nil
			}
		}
		return refuse()
	}
	f := r.prog.funcs[key]
	if f == nil || !takesAnswer && !r.sending[key] || s.frame.depth > 6 || signature.Variadic() {
		return refuse()
	}
	inner := &frame{pkg: f.pkg, vars: map[types.Object]*value{}, types: map[types.Object]types.Type{}}
	if f.decl.Recv != nil && len(f.decl.Recv.List[0].Names) == 1 {
		chosen, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return refuse()
		}
		receiver, err := r.eval(chosen.X, s)
		if err != nil {
			return nil, err
		}
		inner.vars[f.pkg.TypesInfo.Defs[f.decl.Recv.List[0].Names[0]]] = receiver
	}
	if given := instanceOf(info, call.Fun); given != nil && f.decl.Type.TypeParams != nil {
		at := 0
		for _, field := range f.decl.Type.TypeParams.List {
			for _, name := range field.Names {
				inner.types[f.pkg.TypesInfo.Defs[name]] = given.At(at)
				at++
			}
		}
	}
	return r.follow(call, s, inner, f.decl.Type, f.decl.Body, args)
}

func instanceOf(info *types.Info, fun ast.Expr) *types.TypeList {
	switch f := ast.Unparen(fun).(type) {
	case *ast.IndexExpr:
		return instanceOf(info, f.X)
	case *ast.IndexListExpr:
		return instanceOf(info, f.X)
	case *ast.SelectorExpr:
		return info.Instances[f.Sel].TypeArgs
	case *ast.Ident:
		return info.Instances[f].TypeArgs
	}
	return nil
}

func (r *reader) closure(fun ast.Expr, f *frame) (*ast.FuncLit, *frame) {
	name, ok := ast.Unparen(fun).(*ast.Ident)
	if !ok {
		return nil, nil
	}
	set := r.setOnce(f.pkg.TypesInfo.ObjectOf(name), f.pkg.TypesInfo)
	literal, _ := set.(*ast.FuncLit)
	return literal, f
}

func (r *reader) follow(call *ast.CallExpr, s *state, inner *frame, typ *ast.FuncType, body *ast.BlockStmt, args []*value) (*value, error) {
	if inner.vars == nil {
		inner.vars = map[types.Object]*value{}
	}
	inner.depth = s.frame.depth + 1
	at := 0
	for _, field := range typ.Params.List {
		for _, name := range field.Names {
			if at < len(args) && name.Name != "_" {
				inner.vars[inner.pkg.TypesInfo.Defs[name]] = args[at]
			}
			at++
		}
		if len(field.Names) == 0 {
			at++
		}
	}
	if at != len(args) {
		return nil, fault("the arguments of " + r.calledName(s.frame.pkg.TypesInfo, call) + " are a list")
	}
	ends, err := r.exec(body.List, &state{frame: inner})
	if err != nil {
		return nil, err
	}
	if len(ends) != 1 || len(ends[0].conditions) > 0 {
		return nil, fault(r.calledName(s.frame.pkg.TypesInfo, call) + " chooses what it sends")
	}
	s.requests = append(s.requests, ends[0].requests...)
	s.partial = s.partial || ends[0].partial
	if ends[0].result == nil {
		return &value{}, nil
	}
	return ends[0].result, nil
}

func (r *reader) send(call *ast.CallExpr, s *state, by *sender, callee *types.Func, args []*value) (*value, error) {
	sent := &request{
		call: call, frame: s.frame, sender: by, name: r.shortName(callee), method: by.Sends, args: map[string]*value{},
	}
	if chosen, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && callee.Signature().Recv() != nil {
		receiver, err := r.eval(chosen.X, s)
		if err != nil {
			return nil, err
		}
		sent.args["receiver"] = receiver
		sent.order = append(sent.order, "receiver")
	}
	parameters := callee.Signature().Params()
	for i, arg := range args {
		name := parameters.At(min(i, parameters.Len()-1)).Name()
		switch name {
		case by.Target:
			sent.target = arg
		case by.Method:
			sent.method = r.stated(arg)
		default:
			if sent.args[name] == nil {
				sent.order = append(sent.order, name)
			}
			sent.args[name] = arg
		}
	}
	if sent.target == nil {
		return nil, fault("the arguments of " + sent.name + " are a list")
	}
	s.requests = append(s.requests, sent)
	results := callee.Signature().Results()
	if results.Len() == 1 && types.TypeString(results.At(0).Type(), nil) == "*net/http/httptest.ResponseRecorder" {
		return &value{answer: &answer{request: sent}}, nil
	}
	sent.required = anySuccess
	if results.Len() != 1 {
		return &value{}, nil
	}
	return &value{answer: &answer{request: sent, decoded: s.frame.pkg.TypesInfo.TypeOf(call)}}, nil
}

func (r *reader) stated(v *value) string {
	parts := r.pieces(v)
	if len(parts) == 1 && parts[0].value == nil {
		return parts[0].text
	}
	return ""
}

func (r *reader) shortName(f *types.Func) string {
	name := f.Name()
	if receiver := f.Signature().Recv(); receiver != nil {
		typ := receiver.Type()
		if pointer, ok := typ.(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		if named, ok := typ.(*types.Named); ok {
			name = named.Obj().Name() + "." + name
		}
	}
	if f.Pkg() == nil || strings.HasSuffix(f.Pkg().Name(), "_test") {
		return name
	}
	if short := r.prog.short[f.Pkg().Path()]; short != "" {
		return short + "." + name
	}
	return f.Pkg().Name() + "." + name
}

func (r *reader) calledName(info *types.Info, call *ast.CallExpr) string {
	callee := calleeOf(info, call)
	if callee == nil {
		return types.ExprString(call.Fun)
	}
	if f := r.prog.funcs[callee.FullName()]; f != nil && r.prog.short[f.pkg.PkgPath] == "" {
		return strings.TrimPrefix(r.shortName(callee), callee.Pkg().Name()+".")
	}
	return r.shortName(callee)
}

func (r *reader) sends(n ast.Node, info *types.Info) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			callee := calleeOf(info, call)
			found = found || callee != nil && r.sending[callee.FullName()]
			for _, arg := range call.Args {
				found = found || isHandler(info.TypeOf(arg))
			}
		}
		return !found
	})
	return found
}

func isHandler(t types.Type) bool {
	if t == nil {
		return false
	}
	method, _, _ := types.LookupFieldOrMethod(t, true, nil, "ServeHTTP")
	_, ok := method.(*types.Func)
	return ok
}
