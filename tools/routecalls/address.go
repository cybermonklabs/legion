package main

import (
	"go/ast"
	"go/constant"
	"go/types"
	"regexp"
	"slices"
	"strings"
)

type piece struct {
	text  string
	value *value
}

type address struct {
	path  [][]piece
	query []piece
	asks  bool
}

type route struct {
	method, path string
	parts        []string
}

func (r *route) String() string { return r.method + " " + r.path }

func parseRoute(text string) *route {
	method, path, _ := strings.Cut(text, " ")
	return &route{method: method, path: path, parts: strings.Split(path, "/")}
}

func (r *route) version() string { return r.parts[2] }

var verbs = regexp.MustCompile(`%[svd]`)

func (r *reader) pieces(v *value) []piece {
	if v.expr == nil || len(v.added) > 0 {
		return []piece{{value: v}}
	}
	expr, info := ast.Unparen(v.expr), v.frame.pkg.TypesInfo
	if held := info.Types[expr].Value; held != nil {
		if held.Kind() == constant.String {
			return []piece{{text: constant.StringVal(held)}}
		}
		return []piece{{text: held.ExactString()}}
	}
	switch expr := expr.(type) {
	case *ast.BinaryExpr:
		return joined(append(r.pieces(v.beside(expr.X)), r.pieces(v.beside(expr.Y))...))
	case *ast.Ident:
		object := info.ObjectOf(expr)
		if bound := v.frame.lookup(object); bound != nil {
			if bound == v {
				return []piece{{value: v}}
			}
			return r.pieces(bound)
		}
		if set := r.setOnce(object, info); set != nil {
			if parts := r.pieces(v.beside(set)); len(parts) != 1 || parts[0].value == nil {
				return carried(parts)
			}
		}
	case *ast.CallExpr:
		if callee := calleeOf(info, expr); callee == nil || callee.FullName() != "fmt.Sprintf" {
			break
		}
		format := info.Types[expr.Args[0]].Value
		if format == nil {
			break
		}
		text := constant.StringVal(format)
		places := verbs.FindAllStringIndex(text, -1)
		if len(places) != len(expr.Args)-1 || strings.Count(text, "%") != len(places) {
			break
		}
		var parts []piece
		end := 0
		for i, place := range places {
			parts = append(append(parts, piece{text: text[end:place[0]]}), r.pieces(v.beside(expr.Args[i+1]))...)
			end = place[1]
		}
		return joined(append(parts, piece{text: text[end:]}))
	}
	return []piece{{value: v.beside(expr)}}
}

func carried(parts []piece) []piece {
	marked := slices.Clone(parts)
	for i, part := range parts {
		if part.value != nil {
			held := *part.value
			held.carried = true
			marked[i].value = &held
		}
	}
	return marked
}

func joined(parts []piece) []piece {
	var whole []piece
	for _, part := range parts {
		if last := len(whole) - 1; part.value == nil && last >= 0 && whole[last].value == nil {
			whole[last].text += part.text
		} else if part.value != nil || part.text != "" {
			whole = append(whole, part)
		}
	}
	return whole
}

func cut(parts []piece) address {
	a := address{path: [][]piece{nil}}
	for _, part := range parts {
		if a.asks {
			a.query = append(a.query, part)
			continue
		}
		if part.value != nil {
			a.path[len(a.path)-1] = append(a.path[len(a.path)-1], part)
			continue
		}
		path, query, asks := strings.Cut(part.text, "?")
		for i, text := range strings.Split(path, "/") {
			if i > 0 {
				a.path = append(a.path, nil)
			}
			if text != "" {
				a.path[len(a.path)-1] = append(a.path[len(a.path)-1], piece{text: text})
			}
		}
		if a.asks = asks; asks && query != "" {
			a.query = append(a.query, piece{text: query})
		}
	}
	return a
}

type place struct {
	route  *route
	unsure bool
}

func (r *reader) placesOf(parts []piece) []place {
	if len(parts) > 1 && parts[0].value != nil && strings.HasPrefix(parts[1].text, "/api/") {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return nil
	}
	a := cut(parts)
	var places []place
	for _, route := range r.routes {
		if fits, unsure := route.fits(a.path); fits {
			places = append(places, place{route, unsure})
		}
	}
	return places
}

func (r *route) fits(path [][]piece) (fits, unsure bool) {
	if len(path) != len(r.parts) {
		return false, false
	}
	for i, part := range r.parts {
		segment := path[i]
		parameter := strings.HasPrefix(part, "{")
		switch {
		case len(segment) == 0:
			if part != "" {
				return false, false
			}
		case parameter:
			if segment[0].value == nil && strings.HasPrefix(segment[0].text, "{") {
				return false, false
			}
		case len(segment) == 1 && segment[0].value == nil:
			if segment[0].text != part {
				return false, false
			}
		case i == len(path)-1 && segment[0].text == part:
		case i == 2 && segment[0].value != nil:
			unsure = true
		default:
			return false, false
		}
	}
	return true, unsure
}

func (r *reader) endOf(parts []piece) string {
	if len(parts) > 1 && parts[0].value != nil {
		parts = parts[1:]
	}
	if len(parts) == 0 || !strings.HasPrefix(parts[0].text, "/") || strings.HasPrefix(parts[0].text, "/api/") {
		return ""
	}
	path := cut(parts).path
	for _, route := range r.routes {
		last := len(route.parts) - 1
		for last > 3 && !strings.HasPrefix(route.parts[last], "{") {
			last--
		}
		for _, from := range []int{3, last + 1} {
			tail := append([]string{""}, route.parts[min(from, len(route.parts)):]...)
			whole := &path
			if len(tail) < 2 || len(tail) != len(*whole) {
				continue
			}
			same := true
			for i, part := range tail {
				segment := (*whole)[i]
				stated := len(segment) == 1 && segment[0].value == nil
				same = same && (part == "" && len(segment) == 0 || strings.HasPrefix(part, "{") && len(segment) > 0 || stated && segment[0].text == part)
			}
			if same {
				return strings.Join(tail, "/")
			}
		}
	}
	return ""
}

func isString(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

type term struct {
	op, name string
	args     []*term
	value    *value
	hole     *types.Var
	entries  map[string]*term
}

func (r *reader) term(v *value) *term {
	if v.hole != nil {
		t := &term{op: "hole", hole: v.hole, value: v, entries: map[string]*term{}}
		for _, entry := range v.added {
			t.entries[constant.MakeString(entry.key).ExactString()] = r.term(entry.value)
		}
		return t
	}
	if v.expr == nil {
		return &term{op: "unknown", value: v}
	}
	expr, info := ast.Unparen(v.expr), v.frame.pkg.TypesInfo
	held := info.Types[expr]
	if held.Value != nil {
		return &term{op: "constant", name: held.Value.ExactString(), value: v}
	}
	if held.IsNil() {
		return &term{op: "nil", value: v}
	}
	of := func(op, name string, parts ...ast.Expr) *term {
		t := &term{op: op, name: name, value: v}
		for _, part := range parts {
			if part != nil {
				t.args = append(t.args, r.term(v.beside(part)))
			}
		}
		return t
	}
	switch expr := expr.(type) {
	case *ast.Ident:
		object := info.ObjectOf(expr)
		if bound := v.frame.lookup(object); bound != nil && bound != v {
			return r.term(bound)
		}
		return of("object", r.nameOf(object))
	case *ast.SelectorExpr:
		if chosen := info.Selections[expr]; chosen != nil {
			return of("field", chosen.Obj().Name(), expr.X)
		}
		return of("object", r.nameOf(info.ObjectOf(expr.Sel)))
	case *ast.CallExpr:
		return of("call", "", append([]ast.Expr{expr.Fun}, expr.Args...)...)
	case *ast.StarExpr:
		return of("star", "", expr.X)
	case *ast.UnaryExpr:
		return of("unary", expr.Op.String(), expr.X)
	case *ast.BinaryExpr:
		return of("binary", expr.Op.String(), expr.X, expr.Y)
	case *ast.IndexExpr:
		return of("index", "", expr.X, expr.Index)
	case *ast.CompositeLit:
		return r.literal(v, expr)
	}
	return of("other", r.prog.fset.Position(expr.Pos()).String())
}

func (r *reader) literal(v *value, literal *ast.CompositeLit) *term {
	info := v.frame.pkg.TypesInfo
	typ := info.TypeOf(literal)
	t := &term{op: "literal", name: types.TypeString(typ, nil), value: v}
	_, isMap := typ.Underlying().(*types.Map)
	entries := map[string]*term{}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			t.args = append(t.args, r.term(v.beside(element)))
			continue
		}
		if key := info.Types[pair.Key].Value; isMap && key != nil {
			entries[key.ExactString()] = r.term(v.beside(pair.Value))
			continue
		}
		key := &term{op: "field"}
		if isMap {
			key = r.term(v.beside(pair.Key))
		} else if name, ok := pair.Key.(*ast.Ident); ok {
			key.name = name.Name
		}
		t.args = append(t.args, key, r.term(v.beside(pair.Value)))
	}
	for _, entry := range v.added {
		entries[constant.MakeString(entry.key).ExactString()] = r.term(entry.value)
	}
	if isMap && len(t.args) == 0 {
		t.op, t.entries = "map", entries
		keys := make([]string, 0, len(entries))
		for key := range entries {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		t.name = strings.Join(keys, ",")
		for _, key := range keys {
			t.args = append(t.args, entries[key])
		}
	}
	return t
}

func (r *reader) nameOf(object types.Object) string {
	if object == nil {
		return "?"
	}
	if object.Pkg() == nil || object.Parent() == object.Pkg().Scope() {
		if object.Pkg() == nil {
			return object.Name()
		}
		return object.Pkg().Path() + "." + object.Name()
	}
	return object.Name() + "@" + r.prog.fset.Position(object.Pos()).String()
}
