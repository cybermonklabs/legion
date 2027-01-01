package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
)

type edit struct {
	from, to int
	text     func() (string, error)
	site     *site
}

type writer struct {
	r     *reader
	file  *testFile
	info  *types.Info
	sites []*site
	edits []*edit
	kept  [][2]int
	needs map[string]string
	names map[types.Object]bool
	here  token.Pos
}

func newWriter(r *reader, file *testFile, sites []*site) *writer {
	return &writer{
		r: r, file: file, info: file.pkg.TypesInfo, sites: sites, needs: map[string]string{}, names: map[types.Object]bool{},
	}
}

func (w *writer) at(pos token.Pos) int { return w.r.prog.fset.Position(pos).Offset }

func (w *writer) write() (text []byte, lost *site, err error) {
	for _, s := range w.sites {
		w.plan(s)
	}
	for {
		w.kept, w.needs, w.names = nil, map[string]string{}, map[types.Object]bool{}
		composed, err := w.compose(0, len(w.file.src), nil)
		if err != nil {
			return nil, nil, err
		}
		again := false
		for object, sets := range w.unused() {
			if name, ok := object.(*types.PkgName); ok {
				if w.needs[name.Imported().Path()] != "" {
					continue
				}
				for _, spec := range w.file.ast.Imports {
					if quoted, _ := strconv.Unquote(spec.Path.Value); quoted == name.Imported().Path() {
						w.drop(spec)
						again = true
					}
				}
				continue
			}
			if isString(object.Type()) && len(sets) == 1 && sets[0] != nil && !w.r.sends(sets[0], w.info) && w.dropSet(sets[0]) {
				again = true
				continue
			}
			s := w.taker(object)
			if s == nil {
				return nil, nil, fmt.Errorf("the move leaves %s unused", object.Name())
			}
			s.reason = "only its failure message uses " + object.Name()
			return nil, s, nil
		}
		if again {
			continue
		}
		text, err := w.finish(composed)
		return text, nil, err
	}
}

func (w *writer) finish(composed string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, w.file.path, composed, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	added := false
	for _, imported := range slices.Sorted(maps.Keys(w.needs)) {
		added = astutil.AddImport(fset, file, imported) || added
	}
	if !added {
		return format.Source([]byte(composed))
	}
	var out bytes.Buffer
	if err := format.Node(&out, fset, file); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (w *writer) unused() func(func(types.Object, []ast.Expr) bool) {
	kept := func(pos token.Pos) bool {
		at := w.at(pos)
		return slices.ContainsFunc(w.kept, func(k [2]int) bool { return k[0] <= at && at < k[1] })
	}
	var objects []types.Object
	for name, object := range w.info.Defs {
		if v, ok := object.(*types.Var); ok && v.Kind() == types.LocalVar && w.holds(name) {
			objects = append(objects, object)
		}
	}
	for _, spec := range w.file.ast.Imports {
		object := w.info.Implicits[spec]
		if spec.Name != nil {
			object = w.info.Defs[spec.Name]
		}
		if object != nil {
			objects = append(objects, object)
		}
	}
	slices.SortFunc(objects, func(a, b types.Object) int { return int(a.Pos() - b.Pos()) })
	return func(yield func(types.Object, []ast.Expr) bool) {
		for _, object := range objects {
			uses := w.r.uses[object]
			if len(uses) == 0 || w.names[object] || !kept(object.Pos()) || slices.ContainsFunc(uses, func(use *ast.Ident) bool { return kept(use.Pos()) }) {
				continue
			}
			if !yield(object, w.r.sets[object]) {
				return
			}
		}
	}
}

func (w *writer) holds(n ast.Node) bool {
	return w.file.ast.FileStart <= n.Pos() && n.Pos() < w.file.ast.FileEnd
}

func (w *writer) taker(object types.Object) *site {
	for _, use := range w.r.uses[object] {
		at := w.at(use.Pos())
		for _, e := range w.edits {
			if e.site != nil && e.from <= at && at < e.to {
				return e.site
			}
		}
	}
	return nil
}

func (w *writer) replace(from, to token.Pos, s *site, text func() (string, error)) {
	w.edits = append(w.edits, &edit{w.at(from), w.at(to), text, s})
}

func (w *writer) remove(from, to token.Pos, s *site) {
	start, end, src := w.at(from), w.at(to), w.file.src
	first, last := start, end
	for first > 0 && (src[first-1] == ' ' || src[first-1] == '\t') {
		first--
	}
	for last < len(src) && (src[last] == ' ' || src[last] == '\t') {
		last++
	}
	if (first == 0 || src[first-1] == '\n') && last < len(src) && src[last] == '\n' {
		start, end = first, last+1
	}
	w.edits = append(w.edits, &edit{start, end, func() (string, error) { return "", nil }, s})
}

func (w *writer) drop(n ast.Node) { w.remove(n.Pos(), n.End(), nil) }

func (w *writer) dropSet(by ast.Expr) bool {
	dropped := false
	ast.Inspect(w.file.ast, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 && n.Rhs[0] == by {
				w.drop(n)
				dropped = true
			}
		case *ast.DeclStmt:
			spec, ok := n.Decl.(*ast.GenDecl).Specs[0].(*ast.ValueSpec)
			if ok && len(n.Decl.(*ast.GenDecl).Specs) == 1 && len(spec.Values) == 1 && spec.Values[0] == by {
				w.drop(n)
				dropped = true
			}
		}
		return !dropped
	})
	return dropped
}

func (w *writer) plan(s *site) {
	call := func() (string, error) { return w.call(s.change) }
	if !s.change.typed {
		w.replace(s.change.call.Pos(), s.change.call.End(), s, call)
		return
	}
	for _, check := range s.checks {
		w.remove(check.Pos(), check.End(), s)
	}
	switch {
	case len(s.decodes) == 0:
		w.replace(s.whole.Pos(), s.whole.End(), s, call)
		return
	case s.holder == nil:
		w.replace(s.outer.Pos(), s.outer.End(), s, call)
		return
	}
	if name, set := w.onlyDecode(s); set != nil {
		w.remove(set.Pos(), set.End(), s)
		w.replace(s.holder.Pos(), s.holder.End(), s, func() (string, error) {
			w.kept = append(w.kept, [2]int{w.at(name.Pos()), w.at(name.End())})
			return name.Name, nil
		})
		w.replace(s.outer.Pos(), s.outer.End(), s, call)
		return
	}
	w.replace(s.outer.Pos(), s.outer.End(), s, call)
	for _, decode := range s.decodes {
		w.replace(decode.Pos(), decode.End(), s, func() (string, error) {
			w.names[w.info.ObjectOf(s.holder)] = true
			return s.holder.Name, nil
		})
	}
}

func (w *writer) onlyDecode(s *site) (*ast.Ident, *ast.AssignStmt) {
	if len(s.decodes) != 1 {
		return nil, nil
	}
	parents := s.parents()
	set, ok := parents[s.decodes[0]].(*ast.AssignStmt)
	if !ok || set.Tok != token.DEFINE || len(set.Lhs) != 1 || parents[set] != parents[s.whole] {
		return nil, nil
	}
	if _, ok := parents[set].(*ast.IfStmt); ok {
		return nil, nil
	}
	name := set.Lhs[0].(*ast.Ident)
	free := true
	ast.Inspect(s.about, func(n ast.Node) bool {
		if other, ok := n.(*ast.Ident); ok && other.Name == name.Name && s.whole.Pos() < other.Pos() && other.Pos() < set.Pos() {
			free = false
		}
		return free
	})
	if !free {
		return nil, nil
	}
	return name, set
}

func (w *writer) compose(from, to int, inside *edit) (string, error) {
	var own []*edit
	for _, e := range w.edits {
		if e == inside || e.from < from || e.to > to {
			continue
		}
		if !slices.ContainsFunc(w.edits, func(o *edit) bool {
			return o != e && o != inside && o.from >= from && o.to <= to && o.from <= e.from && e.to <= o.to && (o.to-o.from > e.to-e.from)
		}) {
			own = append(own, e)
		}
	}
	slices.SortFunc(own, func(a, b *edit) int { return a.from - b.from })
	var text strings.Builder
	at := from
	for _, e := range own {
		if e.from < at {
			return "", errors.New("two changes of one place")
		}
		w.kept = append(w.kept, [2]int{at, e.from})
		text.Write(w.file.src[at:e.from])
		part, err := e.text()
		if err != nil {
			return "", err
		}
		text.WriteString(part)
		at = e.to
	}
	w.kept = append(w.kept, [2]int{at, to})
	text.Write(w.file.src[at:to])
	return text.String(), nil
}

func (w *writer) call(c *change) (string, error) {
	outer := w.here
	w.here = c.at
	defer func() { w.here = outer }()
	parameters := c.helper.f.pkg.TypesInfo.Defs[c.helper.f.decl.Name].(*types.Func)
	var args []string
	for i := range parameters.Signature().Params().Len() {
		parameter := parameters.Signature().Params().At(i)
		text, err := w.text(c.given[parameter], parameter.Type())
		if err != nil {
			return "", fmt.Errorf("%s: %s: %w", c.helper.name, parameter.Name(), err)
		}
		args = append(args, text)
	}
	name, err := w.qualified(parameters)
	return name + "(" + strings.Join(args, ", ") + ")", err
}

func (w *writer) text(v *value, parameter types.Type) (string, error) {
	if v.lit != "" {
		return v.lit, nil
	}
	if v.frame.depth > 0 {
		return w.foreign(v)
	}
	if v.carried {
		if err := w.sameHere(v.expr); err != nil {
			return "", err
		}
	}
	text, err := w.compose(w.at(v.expr.Pos()), w.at(v.expr.End()), nil)
	if err != nil {
		return "", err
	}
	if isMapOfAny(parameter) && isStringMapLiteral(w.info, v.expr) {
		text = "map[string]any" + text[strings.Index(text, "{"):]
	}
	if len(v.added) == 0 {
		return text, nil
	}
	literal, ok := ast.Unparen(v.expr).(*ast.CompositeLit)
	if !ok {
		return "", errors.New("a function adds to a map that is no literal")
	}
	body := strings.TrimRight(strings.TrimSuffix(text, "}"), " \t\n")
	lines := len(body) < len(text)-1 && strings.HasSuffix(body, ",")
	if len(literal.Elts) > 0 && !lines {
		body += ", "
	}
	for i, entry := range v.added {
		given, err := w.text(entry.value, nil)
		if err != nil {
			return "", err
		}
		if i > 0 || lines {
			body += " "
		}
		body += strconv.Quote(entry.key) + ": " + given
		if lines || i < len(v.added)-1 {
			body += ","
		}
	}
	if lines {
		body += "\n"
	}
	return body + "}", nil
}

func (w *writer) sameHere(expr ast.Expr) error {
	var fault error
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if !w.info.Types[n.Fun].IsType() {
				fault = errors.New("a call gives it where the address is set")
			}
		case *ast.Ident:
			object, ok := w.info.Uses[n].(*types.Var)
			if !ok || object.IsField() {
				break
			}
			if _, found := w.file.pkg.Types.Scope().Innermost(w.here).LookupParent(n.Name, w.here); found != object {
				fault = fmt.Errorf("%s names another variable here", n.Name)
			}
		}
		return fault == nil
	})
	return fault
}

func (w *writer) foreign(v *value) (string, error) {
	info := v.frame.pkg.TypesInfo
	expr := ast.Unparen(v.expr)
	if held := info.Types[expr].Value; held != nil {
		if held.Kind() == constant.String {
			return strconv.Quote(constant.StringVal(held)), nil
		}
		return held.ExactString(), nil
	}
	if info.Types[expr].IsNil() {
		return "nil", nil
	}
	switch e := expr.(type) {
	case *ast.Ident:
		object := info.ObjectOf(e)
		if bound := v.frame.lookup(object); bound != nil && bound != v {
			if bound.expr == nil {
				break
			}
			return w.text(bound, nil)
		}
		return w.qualified(object)
	case *ast.SelectorExpr:
		if info.Selections[e] == nil {
			return w.qualified(info.ObjectOf(e.Sel))
		}
		held, err := w.foreign(v.beside(e.X))
		if err != nil {
			return "", err
		}
		if !e.Sel.IsExported() && v.frame.pkg.PkgPath != w.file.pkg.PkgPath {
			return "", fmt.Errorf("%s is not exported", e.Sel.Name)
		}
		return held + "." + e.Sel.Name, nil
	case *ast.CallExpr:
		if len(e.Args) > 0 {
			break
		}
		called, err := w.foreign(v.beside(e.Fun))
		return called + "()", err
	}
	return "", fmt.Errorf("%s has no name here", types.ExprString(expr))
}

func (w *writer) qualified(object types.Object) (string, error) {
	if object == nil || object.Pkg() == nil {
		return "", errors.New("a name of no package")
	}
	if object.Parent() != object.Pkg().Scope() {
		return "", fmt.Errorf("%s is a variable of another function", object.Name())
	}
	if object.Pkg().Path() == w.file.pkg.PkgPath {
		return object.Name(), nil
	}
	if !object.Exported() {
		return "", fmt.Errorf("%s is not exported", object.Name())
	}
	name := object.Pkg().Name()
	for _, spec := range w.file.ast.Imports {
		if quoted, _ := strconv.Unquote(spec.Path.Value); quoted == object.Pkg().Path() && spec.Name != nil {
			name = spec.Name.Name
		}
	}
	w.needs[object.Pkg().Path()] = name
	return name + "." + object.Name(), nil
}
