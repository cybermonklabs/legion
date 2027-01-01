package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

type change struct {
	helper *helper
	given  map[*types.Var]*value
	typed  bool
	call   *ast.CallExpr
	at     token.Pos
}

func (r *reader) fits(h *helper, way *state, sent *request) (given map[*types.Var]*value, near int, why string) {
	given = map[*types.Var]*value{}
	from := way.requests[0]
	if from.method != sent.method || !r.sameAddress(from, sent, given) {
		return nil, 0, "no helper sends this request"
	}
	if from.sender != sent.sender {
		return nil, 1, h.name + " sends with " + from.name
	}
	for _, name := range from.order {
		if !r.unify(r.term(from.args[name]), r.term(sent.args[name]), sent.args[name], given) {
			return nil, 2, h.name + " sends another " + name
		}
	}
	for _, c := range way.conditions {
		chosen := given[c.hole]
		if chosen == nil {
			text, err := strconv.Unquote(c.value)
			if !c.same || err != nil {
				return nil, 3, h.name + " chooses by " + c.hole.Name()
			}
			given[c.hole] = &value{lit: strconv.Quote(text)}
			continue
		}
		held := r.term(chosen)
		if chosen.lit == "" && held.op != "constant" {
			return nil, 3, h.name + " chooses by " + c.hole.Name() + ", which is not a constant here"
		}
		if (held.name == c.value || chosen.lit == c.value) != c.same {
			return nil, 2, h.name + " sends another request for this " + c.hole.Name()
		}
	}
	parameters := h.f.pkg.TypesInfo.Defs[h.f.decl.Name].(*types.Func).Signature().Params()
	for i := range parameters.Len() {
		parameter := parameters.At(i)
		chosen := given[parameter]
		if chosen == nil {
			return nil, 3, h.name + " needs " + parameter.Name() + ", which the request does not show"
		}
		if chosen.lit == "" && !r.takes(parameter.Type(), chosen) {
			return nil, 3, h.name + " takes another type of " + parameter.Name()
		}
	}
	return given, 4, ""
}

func (r *reader) takes(parameter types.Type, v *value) bool {
	info := v.frame.pkg.TypesInfo
	held := info.TypeOf(v.expr)
	if held == nil {
		return false
	}
	if types.AssignableTo(held, parameter) || types.TypeString(held, nil) == types.TypeString(parameter, nil) {
		return true
	}
	return isMapOfAny(parameter) && isStringMapLiteral(info, v.expr)
}

func isMapOfAny(t types.Type) bool { return types.TypeString(t, nil) == "map[string]any" }

func isStringMapLiteral(info *types.Info, expr ast.Expr) bool {
	literal, ok := ast.Unparen(expr).(*ast.CompositeLit)
	return ok && types.TypeString(info.TypeOf(literal), nil) == "map[string]string"
}

func (r *reader) sameAddress(from, sent *request, given map[*types.Var]*value) bool {
	a, b := cut(r.pieces(from.target)), cut(r.pieces(sent.target))
	if len(a.path) != len(b.path) || a.asks != b.asks {
		return false
	}
	for i := range a.path {
		if !r.samePieces(a.path[i], b.path[i], given) {
			return false
		}
	}
	return r.samePieces(a.query, b.query, given)
}

func (r *reader) samePieces(a, b []piece, given map[*types.Var]*value) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		switch {
		case a[i].value == nil:
			if b[i].value != nil || a[i].text != b[i].text {
				return false
			}
		case b[i].value != nil:
			if !r.unify(r.term(a[i].value), r.term(b[i].value), b[i].value, given) {
				return false
			}
		case a[i].value.hole == nil || given[a[i].value.hole] != nil:
			return false
		case isString(a[i].value.hole.Type()):
			given[a[i].value.hole] = &value{lit: strconv.Quote(b[i].text)}
		default:
			if _, err := strconv.Atoi(b[i].text); err != nil {
				return false
			}
			given[a[i].value.hole] = &value{lit: b[i].text}
		}
	}
	return true
}

func (r *reader) unify(from, sent *term, v *value, given map[*types.Var]*value) bool {
	if from.op == "hole" {
		if held := given[from.hole]; held != nil {
			return held.lit == "" && r.unify(r.term(held), sent, v, given)
		}
		if sent.op == "unknown" {
			return false
		}
		for key, entry := range from.entries {
			if held := sent.entries[key]; sent.op != "map" || held == nil || !r.unify(entry, held, held.value, given) {
				return false
			}
		}
		given[from.hole] = v
		return true
	}
	if from.op != sent.op || from.name != sent.name || len(from.args) != len(sent.args) || from.op == "unknown" {
		return false
	}
	for i := range from.args {
		if !r.unify(from.args[i], sent.args[i], sent.args[i].value, given) {
			return false
		}
	}
	return true
}

func (r *reader) choose(s *site) (*change, string) {
	nearest, why := -1, ""
	miss := func(near int, reason string) {
		if near > nearest {
			nearest, why = near, reason
		}
	}
	var raw *change
	for _, h := range r.helpers {
		for _, way := range h.ways {
			given, near, reason := r.fits(h, way, s.request)
			if given == nil {
				miss(near, reason)
				continue
			}
			result := way.result
			if result != nil && result.answer != nil && result.answer.decoded == nil {
				if raw == nil && s.request.frame.depth == 0 {
					raw = &change{helper: h, given: given, call: s.request.call, at: s.request.call.Pos()}
				}
				continue
			}
			if required := way.requests[0].required; required != s.request.required && s.request.required != anySuccess || !success(required) {
				miss(5, fmt.Sprintf("%s requires status %d, and the test %d", h.name, required, s.request.required))
				continue
			}
			if len(s.decodes) > 0 {
				if result == nil || result.answer == nil {
					miss(5, h.name+" does not give the answer")
					continue
				}
				if other := r.otherType(s, result.answer.decoded); other != "" {
					miss(5, h.name+" gives no "+other)
					continue
				}
			} else if s.whole == nil {
				miss(5, h.name+" gives the whole answer, and the test takes a part from a wrapper")
				continue
			}
			return &change{helper: h, given: given, typed: true, at: s.pos}, ""
		}
	}
	if raw != nil {
		return raw, ""
	}
	return nil, why
}

func (r *reader) otherType(s *site, gives types.Type) string {
	w := &walk{r: r, file: s.file, info: s.file.pkg.TypesInfo, parents: s.parents()}
	for _, decode := range s.decodes {
		typ := w.info.TypeOf(decode)
		if types.TypeString(typ, nil) == types.TypeString(gives, nil) {
			continue
		}
		short := types.TypeString(typ, func(p *types.Package) string { return p.Name() })
		parent, _ := w.up(decode)
		switch p := parent.(type) {
		case *ast.SelectorExpr:
			if !sameField(typ, gives, p.Sel.Name) {
				return short
			}
		case *ast.AssignStmt:
			if len(p.Lhs) != 1 {
				return short
			}
			name, ok := p.Lhs[0].(*ast.Ident)
			if !ok || len(r.sets[w.info.ObjectOf(name)]) != 1 {
				return short
			}
			for _, use := range r.uses[w.info.ObjectOf(name)] {
				if chosen, ok := w.parents[use].(*ast.SelectorExpr); !ok || !sameField(typ, gives, chosen.Sel.Name) {
					return short
				}
			}
		default:
			return short
		}
	}
	return ""
}

func sameField(a, b types.Type, name string) bool {
	find := func(t types.Type) (string, string) {
		fields, ok := t.Underlying().(*types.Struct)
		if !ok {
			return "", ""
		}
		for i := range fields.NumFields() {
			if fields.Field(i).Name() == name {
				json, _, _ := strings.Cut(reflect.StructTag(fields.Tag(i)).Get("json"), ",")
				return types.TypeString(fields.Field(i).Type(), nil), json
			}
		}
		return "", ""
	}
	typeA, jsonA := find(a)
	typeB, jsonB := find(b)
	return typeA != "" && typeA == typeB && jsonA == jsonB
}

func (s *site) parents() map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(s.about, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return parents
}

func (r *reader) move(sites []*site, leave []string) (map[string][]byte, error) {
	changed := map[string][]byte{}
	for _, file := range r.prog.files {
		var own []*site
		for _, s := range sites {
			if s.file != file || s.kind != setup {
				continue
			}
			if slices.Contains(leave, file.name) {
				s.reason = "the input leaves this file"
				continue
			}
			if s.about == nil {
				s.reason = "it stands outside a function"
				continue
			}
			if s.change, s.reason = r.choose(s); s.change == nil {
				continue
			}
			if _, err := newWriter(r, file, nil).call(s.change); err != nil {
				s.change, s.reason = nil, err.Error()
				continue
			}
			own = append(own, s)
		}
		for len(own) > 0 {
			w := newWriter(r, file, own)
			text, lost, err := w.write()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", file.name, err)
			}
			if lost != nil {
				own = slices.DeleteFunc(own, func(s *site) bool { return s == lost })
				lost.change = nil
				continue
			}
			for _, s := range own {
				s.helper = s.change.helper.name
			}
			changed[file.path] = text
			break
		}
	}
	return changed, nil
}
