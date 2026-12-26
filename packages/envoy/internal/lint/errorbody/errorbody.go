package errorbody

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports Dispatch JSON refusals built or written outside apirefusal",
	Run:  run,
}

const githubapiPackage = report.DispatchPrefix + "githubapi"

func run(pass *analysis.Pass) (any, error) {
	pkg := pass.Pkg.Path()
	if !report.DispatchProduction(pkg) {
		return nil, nil
	}
	var files []*ast.File
	builders := make(map[types.Object]bool)
	inline := make(map[*ast.FuncLit]bool)
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		files = append(files, file)
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !calls(pass, call, report.APIRefusalPackage, "WriteBody") && !calls(pass, call, report.APIPackage, "writeBody") || len(call.Args) == 0 {
				return true
			}
			switch build := ast.Unparen(call.Args[len(call.Args)-1]).(type) {
			case *ast.FuncLit:
				inline[build] = true
			case *ast.Ident:
				builders[pass.TypesInfo.Uses[build]] = true
			case *ast.SelectorExpr:
				builders[pass.TypesInfo.Uses[build.Sel]] = true
			}
			return true
		})
	}
	var bodyLiterals int
	proof := newStatuses(pass)
	for _, file := range files {
		for _, decl := range file.Decls {
			f, _ := decl.(*ast.FuncDecl)
			ast.PreorderStack(decl, nil, func(node ast.Node, stack []ast.Node) bool {
				if lit, ok := node.(*ast.CompositeLit); ok {
					named, _ := types.Unalias(pass.TypesInfo.TypeOf(lit)).(*types.Named)
					if named != nil {
						obj := named.Obj()
						path, name := obj.Pkg().Path(), obj.Name()
						switch {
						case path == report.APICodePackage && pkg != path && name == "Condition":
							report.Reportf(pass, lit.Pos(), "an apicode.Condition literal outside apicode: use a declared condition")
						case path == report.APIRefusalPackage && name == "ErrorBody", name == "errorBody":
							if pkg == report.APIRefusalPackage {
								bodyLiterals++
							} else if pkg != report.APIPackage || !routeBodyMarker(pass, lit, stack) {
								report.Reportf(pass, lit.Pos(), "an ErrorBody literal outside apirefusal: use the shared refusal writer")
							}
						}
					}
				}
				return true
			})
			if f != nil && f.Body != nil {
				checkWrites(pass, proof, f.Body, f, builders[pass.TypesInfo.Defs[f.Name]], inline)
			} else {
				checkWrites(pass, proof, decl, nil, false, inline)
			}
		}
	}
	if pkg == report.APIRefusalPackage && bodyLiterals != 1 && len(files) != 0 {
		report.Absence(pass, token.NoPos, "apirefusal holds %d ErrorBody literals, want exactly one", bodyLiterals)
	}
	return nil, nil
}

func calls(pass *analysis.Pass, call *ast.CallExpr, path, name string) bool {
	f := typeutil.Callee(pass.TypesInfo, call)
	return f != nil && f.Pkg() != nil && f.Pkg().Path() == path && f.Name() == name
}

func hasRefusalFields(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	for {
		p, ok := t.Underlying().(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	var code, message bool
	for i := range fields.NumFields() {
		if !fields.Field(i).Exported() {
			continue
		}
		name, _, _ := strings.Cut(reflect.StructTag(fields.Tag(i)).Get("json"), ",")
		code = code || name == "code"
		message = message || name == "error"
	}
	return code && message
}

func isRefusalMap(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	if _, ok := pass.TypesInfo.TypeOf(lit).Underlying().(*types.Map); !ok {
		return false
	}
	var code, message bool
	for _, element := range lit.Elts {
		kv := element.(*ast.KeyValueExpr)
		key, _ := astread.StringValue(pass, kv.Key)
		switch key {
		case "code":
			code = true
		case "error":
			message = true
		}
	}
	return code && message
}

const agentwirePackage = report.ModulePath + "/going/agentwire"

func socketRefusal(t types.Type) string {
	if t == nil {
		return ""
	}
	t = socketIndirect(t)
	if t == nil {
		return ""
	}
	if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == agentwirePackage && named.Obj().Name() == "Answer" {
		return "agentwire.Answer envelope"
	}
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return ""
	}
	if socketRefusalFields(t, fields) {
		return "a struct with code and message JSON fields"
	}
	if _, custom := socketMarshalerReceiver(t, true); custom {
		var code, message bool
		for _, field := range socketJSONFields(t, fields, false) {
			code = code || field.name == "code"
			message = message || field.name == "message"
		}
		if code && message {
			return "a struct with code and message JSON fields"
		}
	}
	return ""
}

func socketRefusalFields(t types.Type, fields *types.Struct) bool {
	var code, message int
	for i := range fields.NumFields() {
		name, _, embedded, included := socketJSONMember(fields, i)
		if !included {
			continue
		}
		if embedded != nil {
			var hasCode, hasMessage bool
			for _, field := range socketJSONFields(t, fields, true) {
				hasCode = hasCode || field.name == "code"
				hasMessage = hasMessage || field.name == "message"
			}
			return hasCode && hasMessage
		}
		if name == "code" {
			code++
		}
		if name == "message" {
			message++
		}
	}
	return code == 1 && message == 1
}

type socketJSONField struct {
	name     string
	index    []int
	tagged   bool
	typ      types.Type
	omitZero bool
}

type socketJSONStruct struct {
	typ    types.Type
	fields *types.Struct
	index  []int
	count  int
}

func socketJSONFields(rootType types.Type, root *types.Struct, selectedFields bool) []socketJSONField {
	current := []socketJSONStruct{{typ: rootType, fields: root, count: 1}}
	var next []socketJSONStruct
	var visited []types.Type
	var identity socketIdentityState
	var candidates []socketJSONField
	for len(current) > 0 {
		for _, parent := range current {
			fields := parent.fields
			if slices.ContainsFunc(visited, func(t types.Type) bool { return identity.match(t, parent.typ) == socketSame }) {
				continue
			}
			visited = append(visited, parent.typ)
			for i := range fields.NumFields() {
				member := fields.Field(i)
				name, tagged, embedded, included := socketJSONMember(fields, i)
				if !included {
					continue
				}
				if embedded != nil {
					embeddedType := types.Unalias(member.Type())
					if pointer, ok := embeddedType.Underlying().(*types.Pointer); ok {
						embeddedType = types.Unalias(pointer.Elem())
					}
					if slices.ContainsFunc(visited, func(t types.Type) bool { return identity.match(t, embeddedType) == socketSame }) {
						continue
					}
					queued := false
					for j := range next {
						if identity.match(next[j].typ, embeddedType) == socketSame {
							next[j].count++
							queued = true
							break
						}
					}
					if queued {
						continue
					}
					index := make([]int, len(parent.index)+1)
					copy(index, parent.index)
					index[len(parent.index)] = i
					next = append(next, socketJSONStruct{typ: embeddedType, fields: embedded, index: index, count: 1})
					continue
				}
				index := make([]int, len(parent.index)+1)
				copy(index, parent.index)
				index[len(parent.index)] = i
				field := socketJSONField{
					name: name, index: index, tagged: tagged, typ: member.Type(),
					omitZero: socketJSONOmitZero(fields.Tag(i)),
				}
				candidates = append(candidates, field)
				if parent.count > 1 {
					candidates = append(candidates, field)
				}
			}
		}
		current, next = next, current[:0]
	}
	if !selectedFields {
		return candidates
	}
	slices.SortFunc(candidates, func(a, b socketJSONField) int {
		if order := strings.Compare(a.name, b.name); order != 0 {
			return order
		}
		if order := len(a.index) - len(b.index); order != 0 {
			return order
		}
		if a.tagged != b.tagged {
			if a.tagged {
				return -1
			}
			return 1
		}
		return 0
	})
	selected := candidates[:0]
	for i := 0; i < len(candidates); {
		field := candidates[i]
		end := i + 1
		for end < len(candidates) && candidates[end].name == field.name {
			end++
		}
		if end == i+1 || len(field.index) != len(candidates[i+1].index) || field.tagged != candidates[i+1].tagged {
			selected = append(selected, field)
		}
		i = end
	}
	return selected
}

func socketJSONMember(fields *types.Struct, i int) (name string, tagged bool, embedded *types.Struct, included bool) {
	member := fields.Field(i)
	embedded = socketEmbeddedStruct(member)
	if !member.Exported() && embedded == nil {
		return "", false, nil, false
	}
	name, ignored := socketJSONTag(fields.Tag(i))
	if ignored {
		return "", false, nil, false
	}
	if embedded != nil && name == "" {
		return "", false, embedded, true
	}
	tagged = name != ""
	if name == "" {
		name = member.Name()
	}
	return name, tagged, nil, true
}

func socketJSONTag(raw string) (name string, ignored bool) {
	tag := reflect.StructTag(raw).Get("json")
	if tag == "-" {
		return "", true
	}
	name, _, _ = strings.Cut(tag, ",")
	for _, c := range name {
		if !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c) && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			return "", false
		}
	}
	return name, false
}

func socketEmbeddedStruct(member *types.Var) *types.Struct {
	if !member.Embedded() {
		return nil
	}
	t := types.Unalias(member.Type())
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = types.Unalias(pointer.Elem())
	}
	fields, _ := t.Underlying().(*types.Struct)
	return fields
}

func socketIndirect(t types.Type) types.Type {
	var seen [8]types.Type
	visited := seen[:0]
	for {
		t = types.Unalias(t)
		pointer, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return t
		}
		if _, named := t.(*types.Named); named {
			if slices.Contains(visited, t) {
				return nil
			}
			visited = append(visited, t)
		}
		t = pointer.Elem()
	}
}

func socketStruct(t types.Type) *types.Struct {
	t = socketIndirect(t)
	if t == nil {
		return nil
	}
	fields, _ := t.Underlying().(*types.Struct)
	return fields
}

func socketRefusalMutation(pass *analysis.Pass, field *ast.SelectorExpr) string {
	var indices [8]int
	root, shape, path := socketRefusalSelection(pass, field, indices[:0])
	if shape == "" {
		return ""
	}
	t := root
	for i, index := range path {
		fields := socketStruct(t)
		if fields == nil {
			break
		}
		if i == len(path)-1 {
			if name, _ := socketJSONTag(fields.Tag(index)); name == "sub" {
				return ""
			}
		}
		t = fields.Field(index).Type()
	}
	base := socketIndirect(root)
	if base == nil || socketJSONMutation(base, path, socketUnaddressable|socketAddressable) {
		return shape
	}
	return ""
}

func socketRefusalSelection(pass *analysis.Pass, expr ast.Expr, path []int) (types.Type, string, []int) {
	expr = ast.Unparen(expr)
	if pointer, ok := expr.(*ast.StarExpr); ok {
		return socketRefusalSelection(pass, pointer.X, path)
	}
	field, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return nil, "", path
	}
	selection := pass.TypesInfo.Selections[field]
	if selection == nil || selection.Kind() != types.FieldVal {
		return nil, "", path
	}
	root, shape, path := socketRefusalSelection(pass, field.X, path)
	if shape == "" {
		root = pass.TypesInfo.TypeOf(field.X)
		shape = socketRefusal(root)
	}
	if shape == "" {
		return nil, "", path
	}
	return root, shape, append(path, selection.Index()...)
}

type socketEncoding uint8

const (
	socketUnaddressable socketEncoding = 1 << iota
	socketAddressable
)

func socketJSONMutation(t types.Type, path []int, modes socketEncoding) bool {
	base := socketIndirect(t)
	if base == nil {
		return true
	}
	if _, pointer := types.Unalias(t).Underlying().(*types.Pointer); pointer {
		modes = socketAddressable
	}
	var defaults socketEncoding
	for _, mode := range [...]socketEncoding{socketUnaddressable, socketAddressable} {
		if modes&mode == 0 {
			continue
		}
		receiver, custom := socketMarshalerReceiver(base, mode == socketAddressable)
		if !custom {
			defaults |= mode
		} else if socketJSONPathOverlap(path, receiver) {
			return true
		}
	}
	if defaults == 0 {
		return false
	}
	fields, _ := base.Underlying().(*types.Struct)
	if fields == nil {
		return true
	}
	name, tagged, embedded, included := socketJSONMember(fields, path[0])
	if !included {
		return false
	}
	if embedded == nil {
		for i := range fields.NumFields() {
			if i == path[0] {
				continue
			}
			otherName, otherTagged, otherEmbedded, included := socketJSONMember(fields, i)
			if included && otherEmbedded == nil && otherName == name && (otherTagged || !tagged) {
				return false
			}
		}
		member := fields.Field(path[0]).Type()
		if len(path) > 1 && socketJSONOmitZero(fields.Tag(path[0])) && socketZeroMutation(member, path[1:]) {
			return true
		}
		return len(path) == 1 || socketJSONMutation(member, path[1:], defaults)
	}
	for _, field := range socketJSONFields(base, fields, true) {
		length := min(len(path), len(field.index))
		if !slices.Equal(path[:length], field.index[:length]) {
			continue
		}
		if len(path) <= len(field.index) {
			return true
		}
		if field.omitZero && socketZeroMutation(field.typ, path[len(field.index):]) {
			return true
		}
		return socketJSONMutation(field.typ, path[len(field.index):], socketPromotedEncoding(fields, field.index, defaults))
	}
	return false
}

func socketPromotedEncoding(fields *types.Struct, index []int, modes socketEncoding) socketEncoding {
	for _, i := range index[:len(index)-1] {
		member := fields.Field(i).Type()
		if _, pointer := types.Unalias(member).Underlying().(*types.Pointer); pointer {
			modes = socketAddressable
		}
		fields = socketStruct(member)
	}
	return modes
}

func socketJSONPathOverlap(path, receiver []int) bool {
	length := min(len(path), len(receiver))
	return slices.Equal(path[:length], receiver[:length])
}

func socketMarshalerReceiver(t types.Type, addressable bool) ([]int, bool) {
	for _, name := range [...]string{"MarshalJSON", "MarshalText"} {
		method, index, _ := types.LookupFieldOrMethod(t, addressable, nil, name)
		function, ok := method.(*types.Func)
		if !ok {
			continue
		}
		signature := function.Signature()
		if signature.TypeParams().Len() != 0 || signature.Params().Len() != 0 || signature.Results().Len() != 2 {
			continue
		}
		var identity socketIdentityState
		if identity.match(signature.Results().At(0).Type(), types.NewSlice(types.Typ[types.Byte])) == socketSame &&
			identity.match(signature.Results().At(1).Type(), types.Universe.Lookup("error").Type()) == socketSame {
			return index[:len(index)-1], true
		}
	}
	return nil, false
}

func socketJSONOmitZero(raw string) bool {
	_, options, _ := strings.Cut(reflect.StructTag(raw).Get("json"), ",")
	for options != "" {
		var option string
		option, options, _ = strings.Cut(options, ",")
		if option == "omitzero" {
			return true
		}
	}
	return false
}

func socketZeroMutation(t types.Type, path []int) bool {
	method, index, _ := types.LookupFieldOrMethod(t, true, nil, "IsZero")
	if function, ok := method.(*types.Func); ok {
		signature := function.Signature()
		var identity socketIdentityState
		if signature.TypeParams().Len() == 0 && signature.Params().Len() == 0 && signature.Results().Len() == 1 &&
			identity.match(signature.Results().At(0).Type(), types.Typ[types.Bool]) == socketSame {
			return socketJSONPathOverlap(path, index[:len(index)-1])
		}
	}
	for _, index := range path {
		fields, ok := types.Unalias(t).Underlying().(*types.Struct)
		if !ok {
			return false
		}
		t = fields.Field(index).Type()
	}
	return true
}

func socketRefusalMap(pass *analysis.Pass, literal *ast.CompositeLit) bool {
	if _, ok := pass.TypesInfo.TypeOf(literal).Underlying().(*types.Map); !ok {
		return false
	}
	var code, message bool
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, _ := astread.StringValue(pass, pair.Key)
		code = code || key == "code"
		message = message || key == "message"
	}
	return code && message
}

func reportSocketRefusal(pass *analysis.Pass, at token.Pos, shape string) {
	report.Reportf(pass, at, "%s outside apirefusal: use AgentError, AgentBody, AgentFrame or LiveError", shape)
}

type statuses struct {
	pass  *analysis.Pass
	decls map[*types.Func]*ast.FuncDecl
	open  map[types.Object]bool
}

func newStatuses(pass *analysis.Pass) *statuses {
	return &statuses{pass: pass, open: make(map[types.Object]bool)}
}

func (s *statuses) refusal(expr ast.Expr) bool {
	v := s.pass.TypesInfo.Types[expr].Value
	if v == nil {
		return !s.successOnly(expr)
	}
	status, ok := constant.Int64Val(constant.ToInt(v))
	return ok && status >= 400 && status < 600
}

func (s *statuses) successOnly(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if c := s.pass.TypesInfo.Types[expr].Value; c != nil {
		status, ok := constant.Int64Val(constant.ToInt(c))
		return ok && status >= 200 && status < 300
	}
	switch expr := expr.(type) {
	case *ast.Ident:
		v, ok := s.pass.TypesInfo.Uses[expr].(*types.Var)
		return ok && s.variable(v)
	case *ast.CallExpr:
		return s.returned(expr)
	}
	return false
}

func (s *statuses) variable(v *types.Var) bool {
	if v.IsField() || v.Pkg() == nil || v.Parent() == nil || v.Parent() == v.Pkg().Scope() || s.open[v] {
		return false
	}
	if _, basic := types.Unalias(v.Type()).(*types.Basic); !basic {
		return false
	}
	var scope ast.Decl
	for _, file := range s.pass.Files {
		for _, decl := range file.Decls {
			if decl.Pos() <= v.Pos() && v.Pos() < decl.End() {
				scope = decl
			}
		}
	}
	if scope == nil {
		return false
	}
	s.open[v] = true
	defer delete(s.open, v)
	declared, only := false, true
	names := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && s.pass.TypesInfo.ObjectOf(id) == v
	}
	ast.Inspect(scope, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if s.pass.TypesInfo.Defs[name] == v {
					declared = true
					only = only && len(node.Values) == len(node.Names) && s.successOnly(node.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if !names(lhs) {
					continue
				}
				if id, ok := lhs.(*ast.Ident); ok && node.Tok == token.DEFINE && s.pass.TypesInfo.Defs[id] == v {
					declared = true
				}
				only = only && (node.Tok == token.ASSIGN || node.Tok == token.DEFINE) && len(node.Lhs) == len(node.Rhs) && s.successOnly(node.Rhs[i])
			}
		case *ast.IncDecStmt:
			only = only && !names(node.X)
		case *ast.UnaryExpr:
			only = only && !(node.Op == token.AND && names(node.X))
		case *ast.RangeStmt:
			only = only && (node.Key == nil || !names(node.Key)) && (node.Value == nil || !names(node.Value))
		}
		return only
	})
	return declared && only
}

func (s *statuses) returned(call *ast.CallExpr) bool {
	fn := typeutil.StaticCallee(s.pass.TypesInfo, call)
	if fn == nil || fn.Pkg() != s.pass.Pkg {
		return false
	}
	fn = fn.Origin()
	results := fn.Signature().Results()
	if results.Len() != 1 || results.At(0).Name() != "" || s.open[fn] {
		return false
	}
	f := s.decl(fn)
	if f == nil || f.Body == nil {
		return false
	}
	s.open[fn] = true
	defer delete(s.open, fn)
	only := true
	ast.Inspect(f.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			only = only && len(node.Results) == 1 && s.successOnly(node.Results[0])
		}
		return only
	})
	return only
}

func (s *statuses) decl(fn *types.Func) *ast.FuncDecl {
	if s.decls == nil {
		s.decls = make(map[*types.Func]*ast.FuncDecl)
		for _, file := range s.pass.Files {
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok {
					if obj, ok := s.pass.TypesInfo.Defs[f.Name].(*types.Func); ok {
						s.decls[obj] = f
					}
				}
			}
		}
	}
	return s.decls[fn]
}

func routeBodyMarker(pass *analysis.Pass, literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(literal.Elts) != 0 || len(stack) < 2 {
		return false
	}
	field, ok := stack[len(stack)-1].(*ast.KeyValueExpr)
	if !ok || field.Value != literal {
		return false
	}
	key, ok := field.Key.(*ast.Ident)
	if !ok || key.Name != "Body" {
		return false
	}
	answer, ok := stack[len(stack)-2].(*ast.CompositeLit)
	if !ok {
		return false
	}
	typ, ok := pass.TypesInfo.TypeOf(answer).(*types.Named)
	if !ok || typ.Obj().Pkg() != pass.Pkg || typ.Obj().Name() != "routeAnswer" {
		return false
	}
	for _, node := range stack[:len(stack)-2] {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		name, ok := call.Fun.(*ast.Ident)
		if ok && name.Name == "declareRow" && pass.TypesInfo.Uses[name] == pass.Pkg.Scope().Lookup(name.Name) {
			return true
		}
	}
	return false
}
