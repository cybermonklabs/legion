package summary

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"go/ast"
	"go/token"
	"go/types"
	"hash"
	"io"
	"reflect"
	"strconv"
)

type sink struct {
	h     hash.Hash
	refs  map[string]bool
	dyn   map[string]bool
	iface map[string]bool
}

func newSink() *sink {
	return &sink{h: sha256.New(), refs: map[string]bool{}, dyn: map[string]bool{}, iface: map[string]bool{}}
}

func (s *sink) write(parts ...string) {
	writeParts(s.h, parts)
}

func (s *sink) sum() string {
	return hex.EncodeToString(s.h.Sum(nil))[:32]
}

func writeParts(h hash.Hash, parts []string) {
	var n [8]byte
	for _, p := range parts {
		binary.LittleEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		_, _ = io.WriteString(h, p)
	}
}

func hashStrings(parts ...string) string {
	h := sha256.New()
	writeParts(h, parts)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

var (
	posType      = reflect.TypeFor[token.Pos]()
	commentsType = reflect.TypeFor[*ast.CommentGroup]()
	objectType   = reflect.TypeFor[*ast.Object]()
	scopeType    = reflect.TypeFor[*ast.Scope]()
)

type walker struct {
	info   *types.Info
	locals map[types.Object]int
	cur    *sink
	subs   map[ast.Node]*sink
}

func newWalker(info *types.Info, top *sink, subs map[ast.Node]*sink) *walker {
	return &walker{info: info, locals: map[types.Object]int{}, cur: top, subs: subs}
}

func (w *walker) node(n ast.Node) {
	if n == nil || reflect.ValueOf(n).IsNil() {
		w.cur.write("nil")
		return
	}
	if s := w.subs[n]; s != nil {
		w.cur.write("subtest")
		saved := w.cur
		w.cur = s
		w.visit(n)
		w.cur = saved
		return
	}
	w.visit(n)
}

func (w *walker) visit(n ast.Node) {
	switch n := n.(type) {
	case *ast.Ident:
		w.ident(n)
		return
	case *ast.ParenExpr:
		w.node(n.X)
		return
	case *ast.BasicLit:
		w.lit(n)
		return
	case *ast.SelectorExpr:
		if sel := w.info.Selections[n]; sel != nil {
			w.refType(sel.Recv())
		}
	case *ast.CompositeLit:
		if tv, ok := w.info.Types[n]; ok {
			w.refType(tv.Type)
		}
	case *ast.TypeAssertExpr:
		if n.Type != nil {
			w.asserted(w.info.Types[n.Type].Type)
		}
	case *ast.CaseClause:
		for _, e := range n.List {
			if tv, ok := w.info.Types[e]; ok && tv.IsType() {
				w.asserted(tv.Type)
			}
		}
	case *ast.CallExpr:
		w.cur.write("call", strconv.FormatBool(n.Ellipsis.IsValid()))
		if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
			if b, ok := w.info.Uses[id].(*types.Builtin); ok && b.Name() == "panic" {
				w.cur.dyn["Error"] = true
				w.cur.dyn["String"] = true
			}
		}
	case *ast.TypeSpec:
		w.cur.write("alias", strconv.FormatBool(n.Assign.IsValid()))
	}
	w.fields(reflect.ValueOf(n).Elem())
}

func (w *walker) fields(v reflect.Value) {
	t := v.Type()
	if t == posType || t == commentsType || t == objectType || t == scopeType {
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			w.cur.write("nil")
			return
		}
		if n, ok := v.Interface().(ast.Node); ok {
			w.node(n)
			return
		}
		w.fields(v.Elem())
	case reflect.Struct:
		w.cur.write(t.Name())
		for i := range v.NumField() {
			w.fields(v.Field(i))
		}
	case reflect.Slice:
		w.cur.write("[", strconv.Itoa(v.Len()))
		for i := range v.Len() {
			w.fields(v.Index(i))
		}
	case reflect.String:
		w.cur.write(v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		w.cur.write(strconv.FormatInt(v.Int(), 10))
	case reflect.Bool:
		w.cur.write(strconv.FormatBool(v.Bool()))
	}
}

func (w *walker) lit(l *ast.BasicLit) {
	if tv, ok := w.info.Types[l]; ok && tv.Value != nil {
		w.cur.write("lit", tv.Value.ExactString())
		return
	}
	w.cur.write("raw", l.Kind.String(), l.Value)
}

func (w *walker) ident(id *ast.Ident) {
	if id.Name == "_" {
		w.cur.write("_")
		return
	}
	obj := w.info.Defs[id]
	def := obj != nil
	if !def {
		obj = w.info.Uses[id]
	}
	if inst, ok := w.info.Instances[id]; ok {
		for i := range inst.TypeArgs.Len() {
			namedIn(inst.TypeArgs.At(i), func(ref string) {
				w.cur.refs[ref] = true
				w.cur.iface[ref] = true
			})
		}
	}
	switch o := obj.(type) {
	case nil:
		w.cur.write("I", id.Name)
		return
	case *types.PkgName:
		w.cur.write("P", o.Imported().Path())
		return
	case *types.Builtin, *types.Nil:
		w.cur.write("U", id.Name)
		return
	}
	if obj.Parent() == types.Universe {
		w.cur.write("U", id.Name)
		return
	}
	if obj.Pkg() == types.Unsafe {
		w.cur.write("U", "unsafe."+id.Name)
		return
	}
	if fn, ok := obj.(*types.Func); ok && fn.Signature().Recv() != nil {
		w.cur.write("M", id.Name)
		recv := fn.Signature().Recv().Type()
		if abstract(recv) {
			if !def {
				w.cur.dyn[MethodName(fn)] = true
			}
			w.refType(recv)
		} else if ref := ObjectID(fn); ref != "" {
			w.cur.refs[ref] = true
		}
		return
	}
	if v, ok := obj.(*types.Var); ok && v.IsField() {
		w.cur.write("F", id.Name)
		return
	}
	if ref := ObjectID(obj); ref != "" {
		w.cur.write("G", ref)
		w.cur.refs[ref] = true
		return
	}
	n, ok := w.locals[obj]
	if !ok {
		n = len(w.locals)
		w.locals[obj] = n
	}
	w.cur.write("L", strconv.Itoa(n))
}

func (w *walker) refType(t types.Type) {
	if named := namedOf(t); named != nil {
		if ref := ObjectID(named.Obj()); ref != "" {
			w.cur.refs[ref] = true
		}
	}
}

func (w *walker) asserted(t types.Type) {
	if t == nil {
		return
	}
	w.refType(t)
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return
	}
	for i := range iface.NumMethods() {
		w.cur.dyn[MethodName(iface.Method(i))] = true
	}
}

func abstract(t types.Type) bool {
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return true
	}
	return types.IsInterface(t)
}
