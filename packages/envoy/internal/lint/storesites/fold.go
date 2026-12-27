package storesites

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/types/typeutil"

	register "github.com/sjawhar/envoy/internal/storesites"
)

type kind uint8

const (
	literal kind = iota
	param
	spread
	element
	unknown
)

type part struct {
	Kind  kind
	Text  string
	Param int
	Path  string
	Each  []part
}

type template []part

func exportTemplate(t template) []register.TemplatePart {
	if t == nil {
		return nil
	}
	out := make([]register.TemplatePart, len(t))
	for i, p := range t {
		k := register.TemplateUnknown
		switch p.Kind {
		case literal:
			k = register.TemplateLiteral
		case param:
			k = register.TemplateParameter
		case spread:
			k = register.TemplateSpread
		case element:
			k = register.TemplateElement
		}
		out[i] = register.TemplatePart{Kind: k, Text: p.Text, Parameter: p.Param, Path: p.Path, Each: exportTemplate(p.Each)}
	}
	return out
}

const maxAlternatives = 32

var unknownValue = []template{{{Kind: unknown}}}

func lit(text string) []template { return []template{{{Kind: literal, Text: text}}} }

func (t template) leading() (string, template) {
	var text strings.Builder
	for index, p := range t {
		if p.Kind != literal {
			return text.String(), t[index:]
		}
		text.WriteString(p.Text)
	}
	return text.String(), nil
}

func (t template) constant() (string, bool) {
	text, rest := t.leading()
	return text, len(rest) == 0
}

func (t template) unknowable() bool {
	for _, p := range t {
		if p.Kind == unknown || p.Kind == element {
			return true
		}
		if p.Kind == spread && template(p.Each).unknowable() {
			return true
		}
	}
	return false
}

func concat(a, b template) template {
	out := append(template(nil), a...)
	for _, p := range b {
		if last := len(out) - 1; p.Kind == literal && last >= 0 && out[last].Kind == literal {
			out[last].Text += p.Text
			continue
		}
		out = append(out, p)
	}
	return out
}

func cross(a, b []template) []template {
	if len(a)*len(b) > maxAlternatives {
		return unknownValue
	}
	var out []template
	for _, x := range a {
		for _, y := range b {
			out = append(out, concat(x, y))
		}
	}
	return out
}

func union(alternatives ...[]template) []template {
	var out []template
	for _, a := range alternatives {
		out = append(out, a...)
	}
	if len(out) > maxAlternatives {
		return unknownValue
	}
	return out
}

func prefixed(text string, values []template) []template { return cross(lit(text), values) }

type write struct {
	value  ast.Expr
	index  int
	add    bool
	field  string
	ranged ast.Expr
}

type scope struct {
	f        *finder
	body     ast.Node
	params   map[*types.Var]int
	writes   map[*types.Var][]write
	visiting map[*types.Var]bool
}

func newScope(f *finder, decl ast.Node, signature *types.Signature) *scope {
	s := &scope{f: f, body: decl, params: map[*types.Var]int{}, visiting: map[*types.Var]bool{}}
	if signature != nil {
		for index := range signature.Params().Len() {
			s.params[signature.Params().At(index)] = index
		}
	}
	return s
}

func (s *scope) info() *types.Info { return s.f.pass.TypesInfo }

func (s *scope) variable(id *ast.Ident) *types.Var {
	if v, ok := s.info().Defs[id].(*types.Var); ok {
		return v
	}
	v, _ := s.info().Uses[id].(*types.Var)
	return v
}

func (s *scope) collect() {
	if s.writes != nil {
		return
	}
	s.writes = map[*types.Var][]write{}
	ast.Inspect(s.body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for index, lhs := range n.Lhs {
				switch lhs := ast.Unparen(lhs).(type) {
				case *ast.Ident:
					v := s.variable(lhs)
					if v == nil {
						continue
					}
					w := write{value: n.Rhs[0], index: index, add: n.Tok == token.ADD_ASSIGN}
					if len(n.Rhs) == len(n.Lhs) {
						w.value, w.index = n.Rhs[index], -1
					}
					s.writes[v] = append(s.writes[v], w)
				case *ast.SelectorExpr:
					if x, ok := ast.Unparen(lhs.X).(*ast.Ident); ok && n.Tok == token.ASSIGN && len(n.Rhs) == len(n.Lhs) {
						if v := s.variable(x); v != nil {
							s.writes[v] = append(s.writes[v], write{value: n.Rhs[index], index: -1, field: lhs.Sel.Name})
						}
					}
				}
			}
		case *ast.ValueSpec:
			for index, name := range n.Names {
				v := s.variable(name)
				if v == nil {
					continue
				}
				switch {
				case len(n.Values) == len(n.Names):
					s.writes[v] = append(s.writes[v], write{value: n.Values[index], index: -1})
				case len(n.Values) == 1:
					s.writes[v] = append(s.writes[v], write{value: n.Values[0], index: index})
				default:
					s.writes[v] = append(s.writes[v], write{index: -1})
				}
			}
		case *ast.RangeStmt:
			if id, ok := n.Value.(*ast.Ident); ok {
				if v := s.variable(id); v != nil {
					s.writes[v] = append(s.writes[v], write{ranged: n.X, index: -1})
				}
			}
			if id, ok := n.Key.(*ast.Ident); ok {
				if v := s.variable(id); v != nil {
					s.writes[v] = append(s.writes[v], write{index: 1, value: n.X})
				}
			}
		}
		return true
	})
}

func (s *scope) fold(e ast.Expr) []template {
	e = ast.Unparen(e)
	if tv, ok := s.info().Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return lit(constant.StringVal(tv.Value))
	}
	switch e := e.(type) {
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return cross(s.fold(e.X), s.fold(e.Y))
		}
	case *ast.Ident:
		return s.foldVariable(e)
	case *ast.SelectorExpr:
		if selection, ok := s.info().Selections[e]; ok && selection.Kind() == types.FieldVal {
			return s.foldPath(e.X, []string{e.Sel.Name})
		}
	case *ast.CallExpr:
		return s.foldCall(e)
	}
	return unknownValue
}

func (s *scope) foldVariable(id *ast.Ident) []template {
	v := s.variable(id)
	if v == nil {
		return unknownValue
	}
	if index, ok := s.params[v]; ok {
		return []template{{{Kind: param, Param: index}}}
	}
	if v.Pkg() == nil || v.Parent() == nil || v.Parent() == v.Pkg().Scope() || s.visiting[v] {
		return unknownValue
	}
	s.visiting[v] = true
	defer delete(s.visiting, v)
	s.collect()
	var values, adds []template
	for _, w := range s.writes[v] {
		switch {
		case w.field != "":
		case w.ranged != nil:
			values = union(values, s.element(w.ranged))
		case w.add:
			adds = union(adds, s.added(w.value))
		case w.value == nil:
			values = union(values, lit(""))
		case w.index >= 0:
			values = union(values, s.callResult(w.value, w.index, nil))
		default:
			values = union(values, s.fold(w.value))
		}
	}
	if len(values) == 0 {
		return unknownValue
	}
	if len(adds) > 0 {
		values = cross(values, adds)
	}
	return values
}

func (s *scope) element(ranged ast.Expr) []template {
	if id, ok := ast.Unparen(ranged).(*ast.Ident); ok {
		if v := s.variable(id); v != nil {
			if index, ok := s.params[v]; ok {
				return []template{{{Kind: element, Param: index}}}
			}
		}
	}
	return unknownValue
}

func (s *scope) added(value ast.Expr) []template {
	var out []template
	for _, t := range s.fold(value) {
		index := -1
		for _, p := range t {
			if p.Kind == element {
				index = p.Param
			}
		}
		if index < 0 {
			return unknownValue
		}
		out = append(out, template{{Kind: spread, Param: index, Each: t}})
	}
	return out
}

func (s *scope) foldCall(call *ast.CallExpr) []template {
	if tv, ok := s.info().Types[call.Fun]; ok && tv.IsType() {
		if len(call.Args) == 1 {
			return s.fold(call.Args[0])
		}
		return unknownValue
	}
	fn, _ := typeutil.Callee(s.info(), call).(*types.Func)
	if fn == nil {
		return unknownValue
	}
	fn = fn.Origin()
	if fn.Name() == "Bucket" {
		receiver, args := s.operands(call)
		if prefix, ok := handleType(s.info().TypeOf(receiver)); ok && prefix == "KV_" && len(args) == 0 {
			return s.handleName(receiver)
		}
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf" {
		return s.sprintf(call)
	}
	if returns, ok := s.f.returnsOf(fn); ok {
		var out []template
		for _, t := range returns {
			out = union(out, s.instantiate(t, call, fn))
		}
		return out
	}
	return unknownValue
}

func (s *scope) sprintf(call *ast.CallExpr) []template {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return unknownValue
	}
	formats := s.fold(call.Args[0])
	if len(formats) != 1 {
		return unknownValue
	}
	format, ok := formats[0].constant()
	if !ok {
		return unknownValue
	}
	out := lit("")
	arg := 1
	for {
		at := strings.IndexByte(format, '%')
		if at < 0 {
			return cross(out, lit(format))
		}
		if at+1 >= len(format) || (format[at+1] != 's' && format[at+1] != 'v') || arg >= len(call.Args) {
			return unknownValue
		}
		out = cross(cross(out, lit(format[:at])), s.fold(call.Args[arg]))
		format, arg = format[at+2:], arg+1
	}
}

const maxPath = 4

func (s *scope) foldPath(e ast.Expr, path []string) []template {
	if len(path) == 0 {
		return s.fold(e)
	}
	if len(path) > maxPath {
		return unknownValue
	}
	e = ast.Unparen(e)
	if tv, ok := s.info().Types[e]; ok && tv.IsNil() {
		return nil
	}
	switch x := e.(type) {
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return s.foldPath(x.X, path)
		}
	case *ast.StarExpr:
		return s.foldPath(x.X, path)
	case *ast.SelectorExpr:
		if selection, ok := s.info().Selections[x]; ok && selection.Kind() == types.FieldVal {
			return s.foldPath(x.X, append([]string{x.Sel.Name}, path...))
		}
	case *ast.CompositeLit:
		for _, elt := range x.Elts {
			if pair, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := pair.Key.(*ast.Ident); ok && key.Name == path[0] {
					return s.foldPath(pair.Value, path[1:])
				}
			}
		}
		return nil
	case *ast.CallExpr:
		if fn, ok := typeutil.Callee(s.info(), x).(*types.Func); ok && len(path) == 1 && path[0] == "Subject" && fn.Pkg() != nil && fn.Pkg().Path() == natsGo && fn.Name() == "NewMsg" && len(x.Args) == 1 {
			return s.fold(x.Args[0])
		}
		return s.callResult(x, 0, path)
	case *ast.Ident:
		v := s.variable(x)
		if v == nil {
			break
		}
		if index, ok := s.params[v]; ok {
			return []template{{{Kind: param, Param: index, Path: strings.Join(path, ".")}}}
		}
		if v.Pkg() == nil || s.visiting[v] || v.Parent() == v.Pkg().Scope() {
			break
		}
		s.visiting[v] = true
		defer delete(s.visiting, v)
		s.collect()
		var out []template
		for _, w := range s.writes[v] {
			switch {
			case w.field == path[0]:
				out = union(out, s.foldPath(w.value, path[1:]))
			case w.field != "", w.index < 0 && w.value == nil && w.ranged == nil:
			case w.index >= 0 && w.ranged == nil:
				out = union(out, s.callResult(w.value, w.index, path))
			case w.ranged == nil && !w.add:
				out = union(out, s.foldPath(w.value, path))
			default:
				out = union(out, unknownValue)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return unknownValue
}

func (s *scope) callResult(e ast.Expr, index int, path []string) []template {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return unknownValue
	}
	if index == 0 && len(path) == 0 {
		return s.fold(call)
	}
	fn, ok := typeutil.Callee(s.info(), call).(*types.Func)
	if !ok {
		return unknownValue
	}
	fn = fn.Origin()
	results, ok := s.f.resultOf(fn, index, path)
	if !ok {
		return unknownValue
	}
	var out []template
	for _, t := range results {
		out = union(out, s.instantiate(t, call, fn))
	}
	return out
}

func (s *scope) handleName(e ast.Expr) []template {
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.Ident:
		v := s.variable(x)
		if v == nil {
			break
		}
		if index, ok := s.params[v]; ok {
			return []template{{{Kind: param, Param: index, Path: "handle"}}}
		}
		if v.Pkg() == nil || s.visiting[v] || v.Parent() == v.Pkg().Scope() {
			break
		}
		s.visiting[v] = true
		defer delete(s.visiting, v)
		s.collect()
		var out []template
		for _, w := range s.writes[v] {
			switch {
			case w.field != "" || w.add || w.ranged != nil || w.value == nil:
				out = union(out, unknownValue)
			case w.index > 0:
				out = union(out, unknownValue)
			case w.index == 0:
				if call, ok := ast.Unparen(w.value).(*ast.CallExpr); ok {
					out = union(out, s.handleOf(call))
				} else {
					out = union(out, unknownValue)
				}
			default:
				out = union(out, s.handleName(w.value))
			}
		}
		if len(out) > 0 {
			return out
		}
	case *ast.CallExpr:
		return s.handleOf(x)
	}
	return unknownValue
}

func (s *scope) handleOf(call *ast.CallExpr) []template {
	if fn, ok := typeutil.Callee(s.info(), call).(*types.Func); ok {
		if method, ok := s.f.methods[fn.Origin().FullName()]; ok {
			if _, handle := handleType(firstResult(fn)); handle {
				return s.named(method.Form, method.Arg, call)
			}
			return unknownValue
		}
	}
	var out []template
	for _, arg := range call.Args {
		literal, ok := ast.Unparen(arg).(*ast.FuncLit)
		if !ok {
			continue
		}
		ast.Inspect(literal.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				if len(n.Results) > 0 {
					out = union(out, s.handleName(n.Results[0]))
				}
			}
			return true
		})
	}
	if len(out) == 0 {
		return unknownValue
	}
	return out
}

func (s *scope) operands(call *ast.CallExpr) (receiver ast.Expr, args []ast.Expr) {
	selector, ok := calledExpr(call).(*ast.SelectorExpr)
	if !ok {
		return nil, call.Args
	}
	selection, ok := s.info().Selections[selector]
	if !ok {
		return nil, call.Args
	}
	if selection.Kind() == types.MethodExpr {
		return call.Args[0], call.Args[1:]
	}
	return selector.X, call.Args
}

func (s *scope) named(form register.Form, arg int, call *ast.CallExpr) []template {
	_, args := s.operands(call)
	if arg < 0 || arg >= len(args) {
		return unknownValue
	}
	switch form {
	case register.FormStream, register.FormBucket, register.FormObject:
		return s.fold(args[arg])
	case register.FormStreamConfig:
		return orUnknown(s.foldPath(args[arg], []string{"Name"}))
	case register.FormBucketConfig, register.FormObjectConfig:
		return orUnknown(s.foldPath(args[arg], []string{"Bucket"}))
	}
	return unknownValue
}

func (s *scope) stores(form register.Form, arg int, call *ast.CallExpr) []template {
	switch form {
	case register.FormBucket, register.FormBucketConfig:
		return prefixed("KV_", s.named(form, arg, call))
	case register.FormObject, register.FormObjectConfig:
		return prefixed("OBJ_", s.named(form, arg, call))
	case register.FormHandle, register.FormObjectGet:
		receiver, _ := s.operands(call)
		return s.handleStores(receiver)
	case register.FormNone, register.FormSubscribe:
		return lit("")
	}
	return s.named(form, arg, call)
}

func (s *scope) handleStores(receiver ast.Expr) []template {
	names := s.handleName(receiver)
	if prefix, _ := handleType(s.info().TypeOf(receiver)); prefix != "" {
		return prefixed(prefix, names)
	}
	return names
}

func (s *scope) instantiate(t template, call *ast.CallExpr, fn *types.Func) []template {
	signature := fn.Signature()
	out := lit("")
	for _, p := range t {
		switch p.Kind {
		case literal, unknown:
			out = cross(out, []template{{p}})
		case param:
			out = cross(out, s.argument(call, signature, p.Param, p.Path))
		case spread:
			out = cross(out, s.spread(call, signature, p))
		default:
			out = cross(out, unknownValue)
		}
	}
	return out
}

func (s *scope) argument(call *ast.CallExpr, signature *types.Signature, index int, path string) []template {
	_, args := s.operands(call)
	if index >= len(args) || (signature.Variadic() && index >= signature.Params().Len()-1) {
		return unknownValue
	}
	arg := args[index]
	switch path {
	case "":
		return orUnknown(s.fold(arg))
	case "handle":
		return s.handleName(arg)
	default:
		return orUnknown(s.foldPath(arg, strings.Split(path, ".")))
	}
}

func orUnknown(values []template) []template {
	if len(values) == 0 {
		return unknownValue
	}
	return values
}

func (s *scope) spread(call *ast.CallExpr, signature *types.Signature, p part) []template {
	receiver, args := s.operands(call)
	_, receiverInTuple := s.info().TypeOf(receiver).(*types.Tuple)
	if receiverInTuple || call.Ellipsis.IsValid() || !signature.Variadic() || p.Param != signature.Params().Len()-1 {
		return unknownValue
	}
	out := lit("")
	for index := p.Param; index < len(args); index++ {
		elements := s.fold(args[index])
		each := lit("")
		for _, q := range p.Each {
			if q.Kind == element {
				each = cross(each, elements)
				continue
			}
			each = cross(each, []template{{q}})
		}
		out = cross(out, each)
	}
	return out
}

func firstResult(fn *types.Func) types.Type {
	results := fn.Signature().Results()
	if results.Len() == 0 {
		return nil
	}
	return results.At(0).Type()
}

func handleType(t types.Type) (prefix string, ok bool) {
	named, isNamed := types.Unalias(t).(*types.Named)
	if !isNamed || named.Obj().Pkg() == nil {
		return "", false
	}
	switch path, name := named.Obj().Pkg().Path(), named.Obj().Name(); {
	case (path == natsGo || path == jetStream) && name == "KeyValue":
		return "KV_", true
	case (path == natsGo || path == jetStream) && name == "ObjectStore":
		return "OBJ_", true
	case path == jetStream && name == "Stream":
		return "", true
	}
	return "", false
}

func msgType(t types.Type) bool {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == natsGo && named.Obj().Name() == "Msg"
}
