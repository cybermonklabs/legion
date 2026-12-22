package program

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// FieldLiteral is how one composite literal of the package sets a string field of a struct type
// of the module, Field "<path>.<type>.<field>": to the constant Text (Constant), or to a value
// built at run time. A literal that gives the field no value sets it to "".
type FieldLiteral struct {
	Field    string
	Text     string
	Constant bool
}

// TextMap is a package-level map variable of the package whose elements are strings: Name,
// "<path>.<name>"; Code, the hash of its declaration; Constant, whether its declared value is a
// composite literal whose every key and element is a constant; each string literal of that value
// (Pieces); and, where Constant, each element's value, once, sorted (Values).
type TextMap struct {
	Name, Code string
	Constant   bool
	Pieces     []string
	Values     []string
}

// fieldKey is the string field x selects, "<path>.<type>.<field>", where a struct type of the
// module declares it itself.
func fieldKey(info *types.Info, x *ast.SelectorExpr) (string, bool) {
	selection, ok := info.Selections[x]
	if !ok || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 || !isString(selection.Obj().Type()) {
		return "", false
	}
	return structField(selection.Recv(), selection.Obj().Name())
}

// structField is field of t, a named struct type of the module or a pointer to one, as fieldKey
// names it.
func structField(t types.Type, field string) (string, bool) {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return "", false
	}
	named = named.Origin()
	return named.Obj().Pkg().Path() + "." + named.Obj().Name() + "." + field, true
}

// mapElement is the package-level map variable, "<path>.<name>", whose element x reads, where it
// is a variable of the module whose elements are strings.
func mapElement(info *types.Info, x *ast.IndexExpr) (string, bool) {
	variable := textMap(info, x.X)
	if variable == nil {
		return "", false
	}
	return objectName(variable), true
}

// textMap is the package-level map variable of the module expression names, nil where it names no
// such variable whose elements are strings.
func textMap(info *types.Info, expression ast.Expr) *types.Var {
	var ident *ast.Ident
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		ident = x
	case *ast.SelectorExpr:
		if _, selected := info.Selections[x]; selected {
			return nil
		}
		ident = x.Sel
	default:
		return nil
	}
	variable, ok := info.Uses[ident].(*types.Var)
	if !ok || !packageLevel(variable) || !report.InModule(variable.Pkg().Path()) {
		return nil
	}
	if held, ok := variable.Type().Underlying().(*types.Map); !ok || !isString(held.Elem()) {
		return nil
	}
	return variable
}

// recordFieldsAndMaps writes, from the package's files, Package.FieldLiterals and
// Package.FieldStores: how each composite literal sets each string field of a struct type of the
// module, and each such field an assignment, an increment, a range or an address taken stores
// into; and Package.Maps and Package.MapWrites: each package-level map of the package whose
// elements are strings, and each such map of the module the files use other than to read an
// element, to range over it or to take its length.
func (b *builder) recordFieldsAndMaps() {
	info := b.pass.TypesInfo
	literals := map[FieldLiteral]bool{}
	stores := map[string]bool{}
	writes := map[string]bool{}
	store := func(target ast.Expr) {
		switch x := ast.Unparen(target).(type) {
		case *ast.SelectorExpr:
			if key, ok := fieldKey(info, x); ok {
				stores[key] = true
			}
		case *ast.IndexExpr:
			if variable := textMap(info, x.X); variable != nil {
				writes[objectName(variable)] = true
			}
		}
	}
	for _, file := range b.sources {
		read := map[*ast.Ident]bool{}
		readOf := func(expression ast.Expr) {
			if textMap(info, expression) == nil {
				return
			}
			switch x := ast.Unparen(expression).(type) {
			case *ast.Ident:
				read[x] = true
			case *ast.SelectorExpr:
				read[x.Sel] = true
			}
		}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.CompositeLit:
				recordLiteralFields(info, x, literals)
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					store(target)
				}
			case *ast.IncDecStmt:
				store(x.X)
			case *ast.RangeStmt:
				if x.Tok == token.ASSIGN {
					if x.Key != nil {
						store(x.Key)
					}
					if x.Value != nil {
						store(x.Value)
					}
				}
				readOf(x.X)
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					store(x.X)
				}
			case *ast.IndexExpr:
				readOf(x.X)
			case *ast.CallExpr:
				if fun, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && len(x.Args) == 1 {
					if builtin, ok := info.Uses[fun].(*types.Builtin); ok && builtin.Name() == "len" {
						readOf(x.Args[0])
					}
				}
			case *ast.GenDecl:
				if x.Tok == token.VAR {
					b.recordTextMaps(x)
				}
			}
			return true
		})
		ast.Inspect(file, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok && !read[ident] {
				if variable := textMap(info, ident); variable != nil {
					writes[objectName(variable)] = true
				}
			}
			return true
		})
	}
	b.pkg.FieldLiterals = slices.SortedFunc(maps.Keys(literals), func(x, y FieldLiteral) int {
		return cmp.Or(strings.Compare(x.Field, y.Field), strings.Compare(x.Text, y.Text), boolOrder(x.Constant, y.Constant))
	})
	b.pkg.FieldStores = slices.Sorted(maps.Keys(stores))
	b.pkg.MapWrites = slices.Sorted(maps.Keys(writes))
}

func boolOrder(x, y bool) int {
	switch {
	case x == y:
		return 0
	case x:
		return 1
	}
	return -1
}

// recordLiteralFields adds to literals how x, a composite literal of a struct type of the module,
// sets each of its string fields.
func recordLiteralFields(info *types.Info, x *ast.CompositeLit, literals map[FieldLiteral]bool) {
	t := info.TypeOf(x)
	if t == nil {
		return
	}
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	keyed := len(x.Elts) > 0
	if keyed {
		_, keyed = x.Elts[0].(*ast.KeyValueExpr)
	}
	for index := range fields.NumFields() {
		field := fields.Field(index)
		if !isString(field.Type()) {
			continue
		}
		key, ok := structField(t, field.Name())
		if !ok {
			return
		}
		var value ast.Expr
		switch {
		case keyed:
			for _, element := range x.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if name, ok := pair.Key.(*ast.Ident); ok && name.Name == field.Name() {
						value = pair.Value
					}
				}
			}
		case index < len(x.Elts):
			value = x.Elts[index]
		}
		held := FieldLiteral{Field: key, Constant: true}
		if value != nil {
			if text := info.Types[value].Value; text != nil && text.Kind() == constant.String {
				held.Text = constant.StringVal(text)
			} else {
				held.Constant = false
			}
		}
		literals[held] = true
	}
}

// recordTextMaps adds to Package.Maps each package-level map of declared, a var declaration of the
// package, whose elements are strings.
func (b *builder) recordTextMaps(declared *ast.GenDecl) {
	info := b.pass.TypesInfo
	for _, spec := range declared.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		code := codeHash(b.pass.Fset, &ast.GenDecl{Tok: declared.Tok, Specs: []ast.Spec{&ast.ValueSpec{Names: value.Names, Type: value.Type, Values: value.Values}}})
		for index, name := range value.Names {
			variable, ok := info.Defs[name].(*types.Var)
			if !ok || !packageLevel(variable) {
				continue
			}
			if held, ok := variable.Type().Underlying().(*types.Map); !ok || !isString(held.Elem()) {
				continue
			}
			held := TextMap{Name: objectName(variable), Code: code}
			if len(value.Values) == len(value.Names) {
				held.Constant = constantMapLiteral(info, value.Values[index])
				held.Pieces = Pieces(value.Values[index])
				if held.Constant {
					held.Values = mapValues(info, value.Values[index])
				}
			}
			b.pkg.Maps = append(b.pkg.Maps, held)
		}
	}
}

// constantMapLiteral reports whether value is a composite literal whose every key and element is
// a constant.
func constantMapLiteral(info *types.Info, value ast.Expr) bool {
	literal, ok := ast.Unparen(value).(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok || info.Types[pair.Key].Value == nil || info.Types[pair.Value].Value == nil {
			return false
		}
	}
	return true
}

// mapValues is the value of each element of value, a composite literal whose every element is a
// constant (constantMapLiteral), once, sorted.
func mapValues(info *types.Info, value ast.Expr) []string {
	var values []string
	for _, element := range ast.Unparen(value).(*ast.CompositeLit).Elts {
		if text := info.Types[element.(*ast.KeyValueExpr).Value].Value; text.Kind() == constant.String {
			values = append(values, constant.StringVal(text))
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

// recordCalledExported writes Package.CalledExported: each exported function and method of the
// module the package's files call, by TextName, once.
func (b *builder) recordCalledExported() {
	held := map[string]bool{}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			if x, ok := visited.(*ast.CallExpr); ok {
				if fn := calledFunc(b.pass.TypesInfo, x); fn != nil && fn.Exported() && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) {
					held[TextName(fn)] = true
				}
			}
			return true
		})
	}
	b.pkg.CalledExported = slices.Sorted(maps.Keys(held))
}
