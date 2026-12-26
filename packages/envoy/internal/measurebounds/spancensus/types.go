package main

import (
	"go/ast"
	"go/token"
	"strings"
)

// maxDepth bounds each walk through types, fields, embedded structs and
// calls, so that a type or a declaration that leads back to itself ends.
const maxDepth = 12

func (pk *pkgIndex) typeOf(e ast.Expr, depth int) ast.Expr {
	if depth > maxDepth {
		return nil
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.StarExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return pk.typeOf(e.X, depth+1)
		}
	case *ast.CompositeLit:
		return e.Type
	case *ast.Ident:
		if e.Obj != nil {
			return pk.typeOfObj(e, depth+1)
		}
		if v, ok := pk.vars[e.Name]; ok {
			return pk.typeOfSpec(v.spec, v.i, depth+1)
		}
	case *ast.TypeAssertExpr:
		return e.Type
	case *ast.SelectorExpr:
		one, many := pk.fieldDecls(e, depth+1)
		if one != nil {
			return one.Type
		}
		var found ast.Expr
		for _, field := range many {
			n := baseName(field.Type)
			if n == "" || (found != nil && n != baseName(found)) {
				return nil
			}
			found = field.Type
		}
		return found
	case *ast.IndexExpr:
		return pk.elem(pk.typeOf(e.X, depth+1), 1)
	case *ast.CallExpr:
		return pk.resultType(e, 0, depth+1)
	}
	return nil
}

func (pk *pkgIndex) fieldDecls(sel *ast.SelectorExpr, depth int) (one *ast.Field, many []*ast.Field) {
	if pk.isPackage(sel.X) {
		return nil, nil
	}
	if t := pk.typeOf(sel.X, depth); t != nil {
		return pk.declaredField(pk.structOf(t), sel.Sel.Name, depth), nil
	}
	return nil, pk.fields[sel.Sel.Name]
}

func (pk *pkgIndex) declaredField(st *ast.StructType, name string, depth int) *ast.Field {
	if depth > maxDepth || st == nil {
		return nil
	}
	for _, field := range st.Fields.List {
		if declares(field, name) {
			return field
		}
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if found := pk.declaredField(pk.structOf(field.Type), name, depth+1); found != nil {
				return found
			}
		}
	}
	return nil
}

func declares(field *ast.Field, name string) bool {
	for _, nm := range field.Names {
		if nm.Name == name {
			return true
		}
	}
	return len(field.Names) == 0 && embeddedName(field.Type) == name
}

func embeddedName(t ast.Expr) string {
	name := baseName(t)
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

func (pk *pkgIndex) structOf(t ast.Expr) *ast.StructType {
	for {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.StructType:
			return x
		case *ast.Ident:
			ts := pk.types[x.Name]
			if x.Obj != nil {
				if decl, ok := x.Obj.Decl.(*ast.TypeSpec); ok {
					ts = decl
				}
			}
			if ts == nil {
				return nil
			}
			st, _ := ts.Type.(*ast.StructType)
			return st
		default:
			return nil
		}
	}
}

func (pk *pkgIndex) elem(t ast.Expr, i int) ast.Expr {
	for range 4 {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
			continue
		case *ast.StarExpr:
			t = x.X
			continue
		case *ast.Ident:
			if ts := pk.types[x.Name]; ts != nil {
				t = ts.Type
				continue
			}
		case *ast.ArrayType:
			if i == 1 {
				return x.Elt
			}
		case *ast.MapType:
			if i == 0 {
				return x.Key
			}
			return x.Value
		case *ast.ChanType:
			if i == 0 {
				return x.Value
			}
		}
		return nil
	}
	return nil
}

func (pk *pkgIndex) resultType(call *ast.CallExpr, i, depth int) ast.Expr {
	var d *funcDecl
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if (fn.Name == "new" || fn.Name == "make") && fn.Obj == nil && len(call.Args) >= 1 && i == 0 {
			return call.Args[0]
		}
		if _, ok := pk.types[fn.Name]; ok && i == 0 {
			return fn
		}
		var cands []*funcDecl
		for _, c := range pk.funcs[fn.Name] {
			if c.recv == "" {
				cands = append(cands, c)
			}
		}
		if len(cands) != 1 {
			return nil
		}
		d = cands[0]
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		d = pk.method(baseName(pk.typeOf(fn.X, depth+1)), fn.Sel.Name, depth+1)
	}
	if d == nil || d.fd.Type.Results == nil {
		return nil
	}
	k := 0
	for _, field := range d.fd.Type.Results.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		if i < k+n {
			return field.Type
		}
		k += n
	}
	return nil
}

func (pk *pkgIndex) typeOfObj(id *ast.Ident, depth int) ast.Expr {
	switch d := id.Obj.Decl.(type) {
	case *ast.Field:
		return d.Type
	case *ast.ValueSpec:
		for i, nm := range d.Names {
			if nm.Name == id.Name {
				return pk.typeOfSpec(d, i, depth)
			}
		}
	case *ast.AssignStmt:
		for i, l := range d.Lhs {
			li, ok := l.(*ast.Ident)
			if !ok || li.Name != id.Name {
				continue
			}
			if r, ok := d.Rhs[0].(*ast.UnaryExpr); ok && len(d.Rhs) == 1 && r.Op == token.RANGE {
				return pk.elem(pk.typeOf(r.X, depth), i)
			}
			if len(d.Lhs) == len(d.Rhs) {
				return pk.typeOf(d.Rhs[i], depth)
			}
			if len(d.Rhs) == 1 {
				return pk.valueType(d.Rhs[0], i, depth)
			}
			return nil
		}
	}
	return nil
}

func (pk *pkgIndex) typeOfSpec(s *ast.ValueSpec, i, depth int) ast.Expr {
	if s.Type != nil {
		return s.Type
	}
	if len(s.Values) == len(s.Names) {
		return pk.typeOf(s.Values[i], depth)
	}
	if len(s.Values) == 1 {
		return pk.valueType(s.Values[0], i, depth)
	}
	return nil
}

func (pk *pkgIndex) valueType(rhs ast.Expr, i, depth int) ast.Expr {
	switch r := rhs.(type) {
	case *ast.CallExpr:
		return pk.resultType(r, i, depth)
	case *ast.TypeAssertExpr:
		if i == 0 {
			return r.Type
		}
	}
	return nil
}

func (pk *pkgIndex) method(t, name string, depth int) *funcDecl {
	if depth > maxDepth || t == "" {
		return nil
	}
	for _, d := range pk.funcs[name] {
		if d.recv == t {
			return d
		}
	}
	ts := pk.types[t]
	if ts == nil {
		return nil
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if d := pk.method(baseName(field.Type), name, depth+1); d != nil {
				return d
			}
		}
	}
	return nil
}

type sourceExpr struct {
	f        *srcFile
	encl     ast.Node
	e        ast.Expr
	bindings map[*ast.Object]sourceExpr
}

func (s sourceExpr) with(e ast.Expr) sourceExpr {
	s.e = e
	return s
}

func (s sourceExpr) local(id *ast.Ident) (sourceExpr, bool) {
	if id.Obj == nil {
		return sourceExpr{}, false
	}
	entry, bound := s.bindings[id.Obj]
	if s.encl == nil {
		return entry, bound
	}
	copyValue := s.durationCopy(id)
	var value ast.Expr
	found, conditional := false, false
	var unknown, written token.Pos
	escaped := false
	nested := 0
	var stack []bool
	ast.Inspect(s.encl, func(n ast.Node) bool {
		if n == nil {
			if len(stack) > 0 {
				if stack[len(stack)-1] {
					nested--
				}
				stack = stack[:len(stack)-1]
			}
			return false
		}
		if n.Pos() >= id.Pos() && n != s.encl {
			return false
		}
		if literal, ok := n.(*ast.FuncLit); ok {
			escaped = escaped || sourceWrites(literal.Body, id, copyValue)
			return false
		}
		if assign, ok := n.(*ast.AssignStmt); ok && (assign.End() >= id.Pos() || bound && assign == id.Obj.Decl) {
			return false
		}
		if spec, ok := n.(*ast.ValueSpec); ok && spec.End() >= id.Pos() {
			return false
		}
		branch := false
		switch n.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			switch n.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				escaped = escaped || n.End() >= id.Pos() && sourceWrites(n, id, copyValue)
			}
			branch = true
			nested++
		}
		stack = append(stack, branch)
		if call, ok := n.(*ast.CallExpr); ok && call.End() < id.Pos() && !builtinAppend(call) {
			for _, arg := range call.Args {
				if a, ok := ast.Unparen(arg).(*ast.Ident); ok && a.Obj == id.Obj && !copyValue {
					unknown = max(unknown, call.End())
				}
			}
		}
		if address, ok := n.(*ast.UnaryExpr); ok && address.Op == token.AND {
			if name, ok := ast.Unparen(address.X).(*ast.Ident); ok && name.Obj == id.Obj {
				escaped = true
			}
		}
		if inc, ok := n.(*ast.IncDecStmt); ok {
			if name, ok := inc.X.(*ast.Ident); ok && name.Obj == id.Obj {
				unknown = max(unknown, inc.End())
			}
		}
		var lhs, rhs []ast.Expr
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
				for _, lhs := range x.Lhs {
					if name, ok := lhs.(*ast.Ident); ok && name.Obj == id.Obj {
						unknown = max(unknown, x.End())
					}
				}
				return true
			}
			lhs, rhs = x.Lhs, x.Rhs
		case *ast.ValueSpec:
			for _, name := range x.Names {
				lhs = append(lhs, name)
			}
			rhs = x.Values
		default:
			return true
		}
		for i, target := range lhs {
			name, ok := target.(*ast.Ident)
			if !ok || name.Obj != id.Obj {
				if index, ok := target.(*ast.IndexExpr); ok {
					if name, ok := index.X.(*ast.Ident); ok && name.Obj == id.Obj {
						unknown = max(unknown, n.End())
					}
				}
				continue
			}
			found = true
			conditional = nested > 0 || len(lhs) != len(rhs) && len(rhs) != 1
			value = nil
			written = n.End()
			if len(lhs) == len(rhs) {
				value = rhs[i]
			}
			if len(lhs) > 1 && len(rhs) == 1 && i != 0 {
				conditional = true
			}
			if len(rhs) == 1 && i == 0 {
				value = rhs[0]
			}
		}
		return true
	})
	if conditional || escaped || unknown > written {
		return sourceExpr{}, false
	}
	if !found {
		if bound {
			return entry, true
		}
		return sourceExpr{}, false
	}
	if value == nil {
		return sourceExpr{}, false
	}
	return s.with(value), true
}

func (s sourceExpr) durationCopy(id *ast.Ident) bool {
	var typ ast.Expr
	switch decl := id.Obj.Decl.(type) {
	case *ast.Field:
		typ = decl.Type
	case *ast.ValueSpec:
		typ = decl.Type
	}
	r, ok := ref(s.f, typ)
	return ok && r == (funcRef{"time", "Duration"})
}

func sourceWrites(node ast.Node, id *ast.Ident, copyValue bool) bool {
	written := false
	matches := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.ParenExpr:
				e = x.X
			case *ast.IndexExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			default:
				name, ok := e.(*ast.Ident)
				return ok && name.Obj == id.Obj
			}
		}
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if written {
			return false
		}
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				written = written || matches(lhs)
			}
		case *ast.IncDecStmt:
			written = matches(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				written = matches(n.Key) || matches(n.Value)
			}
		case *ast.UnaryExpr:
			written = n.Op == token.AND && matches(n.X)
		case *ast.CallExpr:
			if n.Pos() <= id.Pos() && n.End() >= id.End() || builtinAppend(n) {
				break
			}
			for _, arg := range n.Args {
				arg = ast.Unparen(arg)
				if _, direct := arg.(*ast.Ident); direct && copyValue {
					continue
				}
				written = written || matches(arg)
			}
		}
		return !written
	})
	return written
}

func bindSource(fd *funcDecl, call sourceExpr) sourceExpr {
	c, ok := call.e.(*ast.CallExpr)
	if !ok {
		return sourceExpr{}
	}
	bindings := map[*ast.Object]sourceExpr{}
	if fd.fd.Recv != nil {
		if sel, ok := unwrapCallee(c.Fun).(*ast.SelectorExpr); ok {
			for _, field := range fd.fd.Recv.List {
				for _, name := range field.Names {
					bindings[name.Obj] = call.with(sel.X)
				}
			}
		}
	}
	at := 0
	for _, field := range fd.fd.Type.Params.List {
		_, variadic := field.Type.(*ast.Ellipsis)
		for _, name := range field.Names {
			if variadic {
				var elements []ast.Expr
				if at < len(c.Args) {
					elements = c.Args[at:]
				}
				if len(elements) == 1 && c.Ellipsis.IsValid() {
					bindings[name.Obj] = call.with(elements[0])
				} else {
					bindings[name.Obj] = call.with(&ast.CompositeLit{Elts: elements})
				}
			} else if at < len(c.Args) {
				bindings[name.Obj] = call.with(c.Args[at])
			}
			at++
		}
	}
	return sourceExpr{f: fd.f, encl: fd.fd.Body, bindings: bindings}
}

func returnValues(fd *funcDecl) []ast.Expr {
	var first *ast.Ident
	if results := fd.fd.Type.Results; results != nil && len(results.List) > 0 && len(results.List[0].Names) > 0 {
		first = results.List[0].Names[0]
	}
	deferred := false
	ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			deferred = true
		}
		return true
	})
	var values []ast.Expr
	ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			var value ast.Expr
			if first != nil && deferred {
				values = append(values, nil)
				return false
			}
			if len(x.Results) > 0 {
				value = x.Results[0]
			} else if first != nil && first.Name != "_" {
				value = &ast.Ident{NamePos: x.Pos(), Name: first.Name, Obj: first.Obj}
			}
			values = append(values, value)
			return false
		}
		return true
	})
	return values
}

func builtinAppend(call *ast.CallExpr) bool {
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Obj == nil && id.Name == "append"
}
