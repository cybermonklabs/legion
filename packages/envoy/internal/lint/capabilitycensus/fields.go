package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type fieldWrite struct {
	in     *node
	value  ast.Expr
	call   *ast.CallExpr
	result int
}

func (r *reader) readFieldWrites(files []*ast.File) {
	r.fieldWrites, r.fieldOpen, r.exportedFields = map[*types.Var][]fieldWrite{}, map[*types.Var]bool{}, exportedFields(r.pass.Pkg)
	info := r.pass.TypesInfo
	field := func(expression ast.Expr) *types.Var {
		selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		selection, ok := info.Selections[selector]
		if !ok || selection.Kind() != types.FieldVal {
			return nil
		}
		variable, _ := selection.Obj().(*types.Var)
		if variable == nil || variable.Pkg() != r.pass.Pkg || !types.Implements(variable.Type(), errorInterface) {
			return nil
		}
		return variable
	}
	var visit func(root ast.Node, in *node)
	visit = func(root ast.Node, in *node) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				visit(x.Body, r.byLit[x])
				return false
			case *ast.AssignStmt:
				for index, target := range x.Lhs {
					variable := field(target)
					switch {
					case variable == nil:
					case x.Tok != token.ASSIGN && x.Tok != token.DEFINE:
						r.fieldOpen[variable] = true
					case len(x.Lhs) == len(x.Rhs):
						r.fieldWrites[variable] = append(r.fieldWrites[variable], fieldWrite{in: in, value: x.Rhs[index]})
					default:
						c, ok := ast.Unparen(x.Rhs[0]).(*ast.CallExpr)
						if !ok || len(x.Rhs) != 1 {
							r.fieldOpen[variable] = true
							break
						}
						r.fieldWrites[variable] = append(r.fieldWrites[variable], fieldWrite{in: in, call: c, result: index})
					}
				}
			case *ast.CompositeLit:
				structure, ok := info.TypeOf(x).Underlying().(*types.Struct)
				if !ok {
					break
				}
				for index, element := range x.Elts {
					var variable *types.Var
					value := element
					if pair, keyed := element.(*ast.KeyValueExpr); keyed {
						key, _ := pair.Key.(*ast.Ident)
						if key == nil {
							continue
						}
						variable, _ = info.Uses[key].(*types.Var)
						value = pair.Value
					} else if index < structure.NumFields() {
						variable = structure.Field(index)
					}
					if variable != nil && variable.Pkg() == r.pass.Pkg && types.Implements(variable.Type(), errorInterface) {
						r.fieldWrites[variable] = append(r.fieldWrites[variable], fieldWrite{in: in, value: value})
					}
				}
			case *ast.UnaryExpr:
				if variable := field(x.X); variable != nil && x.Op == token.AND {
					r.fieldOpen[variable] = true
				}
			case *ast.RangeStmt:
				for _, each := range []ast.Expr{x.Key, x.Value} {
					if variable := field(each); variable != nil {
						r.fieldOpen[variable] = true
					}
				}
			}
			return true
		})
	}
	for _, file := range files {
		for _, declared := range file.Decls {
			switch decl := declared.(type) {
			case *ast.GenDecl:
				visit(decl, nil)
			case *ast.FuncDecl:
				if object, ok := info.Defs[decl.Name].(*types.Func); ok && decl.Body != nil {
					visit(decl.Body, r.byObject[object])
				}
			}
		}
	}
	r.readFieldValues()
}

type fieldValue struct {
	in       *node
	from, to token.Pos
}

func (v fieldValue) holds(at token.Pos) bool {
	return v.from <= at && at < v.to
}

func (r *reader) readFieldValues() {
	info := r.pass.TypesInfo
	for _, n := range r.all {
		if !n.api || n.body == nil {
			continue
		}
		skipped := map[ast.Expr]bool{}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					skipped[ast.Unparen(target)] = true
				}
			case *ast.BinaryExpr:
				if x.Op == token.EQL || x.Op == token.NEQ {
					skipped[ast.Unparen(x.X)], skipped[ast.Unparen(x.Y)] = true, true
				}
			case *ast.CallExpr:
				if fn := r.calledFunc(x); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As") {
					for _, argument := range x.Args {
						skipped[ast.Unparen(argument)] = true
					}
				}
			case *ast.SelectorExpr:
				selection, ok := info.Selections[x]
				if !ok || selection.Kind() != types.FieldVal || skipped[x] {
					break
				}
				variable, _ := selection.Obj().(*types.Var)
				if variable == nil || !r.fieldRead(variable) {
					break
				}
				for _, write := range r.fieldWrites[variable] {
					if write.in == nil || write.in == n {
						continue
					}
					var expression ast.Expr = write.call
					if write.call == nil {
						expression = write.value
					}
					value := fieldValue{in: write.in, from: expression.Pos(), to: expression.End()}
					if !slices.Contains(n.values, value) {
						n.values = append(n.values, value)
					}
				}
			}
			return true
		})
	}
}

func (r *reader) fieldRead(variable *types.Var) bool {
	if variable.Pkg() != r.pass.Pkg || r.fieldOpen[variable] || variable.Exported() && r.exportedFields[variable] {
		return false
	}
	for _, write := range r.fieldWrites[variable] {
		if write.in != nil && (r.walkStopped[write.in.name] || len(r.routeStopped[write.in.name]) > 0) {
			return false
		}
	}
	return true
}

func exportedFields(pkg *types.Package) map[*types.Var]bool {
	fields := map[*types.Var]bool{}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		object, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || !object.Exported() {
			continue
		}
		if structure, ok := object.Type().Underlying().(*types.Struct); ok {
			for index := range structure.NumFields() {
				fields[structure.Field(index)] = true
			}
		}
	}
	return fields
}

func (r *reader) fieldLeaves(n *node, v value, seen map[followKey]bool) []value {
	unread := []value{r.leaf(n, value{kind: program.ReadUnread, name: v.name, ended: v.ended, cut: v.cut})}
	if !r.fieldRead(v.field) {
		return unread
	}
	key := followKey{field: v.field}
	if seen[key] {
		return nil
	}
	seen[key] = true
	defer delete(seen, key)
	var leaves []value
	for _, write := range r.fieldWrites[v.field] {
		origins, read := r.writeOrigins(write)
		if !read {
			return unread
		}
		for _, origin := range origins {
			origin.ended, origin.cut = origin.ended || v.ended, unionRoutes(origin.cut, v.cut)
			got := []value{r.endLeaf(r.leaf(n, origin))}
			if write.in != nil {
				got = r.follow(write.in, origin, seen)
			}
			for _, each := range got {
				if each.forwarding() {
					return unread
				}
				leaves = append(leaves, each)
			}
		}
	}
	return leaves
}

func (r *reader) writeOrigins(write fieldWrite) ([]value, bool) {
	var values []value
	if write.in == nil {
		for _, origin := range program.NewSink(r.pass.TypesInfo, &ast.BlockStmt{}, nil).Origins(write.value) {
			if origin.Call != nil {
				return nil, false
			}
			values = append(values, r.origin(nil, origin))
		}
		return values, true
	}
	sink := r.sinkOf(write.in)
	var origins []program.Origin
	if write.call != nil {
		origins = sink.ResultOrigins(write.call, write.result)
	} else {
		origins = sink.Origins(write.value)
	}
	for _, origin := range origins {
		values = append(values, r.origin(write.in, origin))
	}
	return values, true
}
