package routes

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const GoingPackage = report.ModulePath + "/internal/dispatch/goingtools"

// GoingBindings carries catalogue discovery to API and served-program passes.
type GoingBindings struct {
	Rows   []Binding
	Faults []BindingFault
}

func (*GoingBindings) AFact() {}

// ReadGoingBindings follows the value WritesV2 returns, including the field-write overlay.
// An unrecognized producer leaves the catalogue unread rather than treating it as empty.
func ReadGoingBindings(pass *analysis.Pass) ([]Binding, []BindingFault) {
	fault := func(at token.Pos, what string) ([]Binding, []BindingFault) {
		return nil, []BindingFault{{At: at, What: what}}
	}
	var writes, legacy *ast.FuncDecl
	var files []*ast.File
	for _, file := range pass.Files {
		if isTest := pass.Fset.File(file.Pos()); isTest != nil && strings.HasSuffix(isTest.Name(), "_test.go") {
			continue
		}
		files = append(files, file)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			switch fn.Name.Name {
			case "WritesV2":
				writes = fn
			case "legacyWritesV2":
				legacy = fn
			}
		}
	}
	if writes == nil || writes.Body == nil || len(writes.Body.List) != 1 || !returnsName(writes.Body.List[0], "writeRoutesV2") {
		return fault(token.NoPos, "the value returned by goingtools.WritesV2")
	}
	value := astread.Value(files, "writeRoutesV2")
	if value == nil {
		return fault(writes.Pos(), "goingtools.writeRoutesV2")
	}
	if literal, ok := ast.Unparen(value).(*ast.CompositeLit); ok {
		return ReadBindings(pass, literal)
	}
	call, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !named(call.Fun, "legacyWritesV2") || !legacyOverlay(pass, legacy) {
		return fault(value.Pos(), "the composition of goingtools.writeRoutesV2")
	}
	literal, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit)
	if !ok {
		return fault(call.Args[0].Pos(), "the base rows of goingtools.writeRoutesV2")
	}
	bindings, faults := ReadBindings(pass, literal)
	fields := astread.Value(files, "fieldWrites")
	if fields == nil {
		return bindings, append(faults, BindingFault{What: "goingtools.fieldWrites"})
	}
	fieldTable, ok := ast.Unparen(fields).(*ast.CompositeLit)
	if !ok {
		return bindings, append(faults, BindingFault{At: fields.Pos(), What: "the rows of goingtools.fieldWrites"})
	}
	for _, element := range fieldTable.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			faults = append(faults, BindingFault{At: element.Pos(), What: "an entry of goingtools.fieldWrites"})
			continue
		}
		tool, keyRead := astread.StringValue(pass, pair.Key)
		write, writeRead := ast.Unparen(pair.Value).(*ast.CompositeLit)
		if !keyRead || !writeRead {
			faults = append(faults, BindingFault{At: element.Pos(), What: "a tool or its field-write declaration"})
			continue
		}
		var rows ast.Expr
		for _, field := range write.Elts {
			keyed, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if named(keyed.Key, "routes") {
				rows = keyed.Value
			}
		}
		if rows == nil {
			faults = append(faults, BindingFault{At: write.Pos(), What: "the routes of " + tool})
			continue
		}
		admitted, read := legacyRowsAdmitted(rows)
		if !read {
			faults = append(faults, BindingFault{At: rows.Pos(), What: "the legacy admission of " + tool})
			continue
		}
		if !admitted {
			continue
		}
		overlay := &ast.CompositeLit{Elts: []ast.Expr{&ast.KeyValueExpr{Key: pair.Key, Value: rows}}}
		more, unread := ReadBindings(pass, overlay)
		bindings = slices.DeleteFunc(bindings, func(binding Binding) bool { return binding.Tool == tool })
		bindings = append(bindings, more...)
		faults = append(faults, unread...)
	}
	return bindings, faults
}

func named(expr ast.Expr, name string) bool {
	if expr == nil {
		return false
	}
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && ident.Name == name
}

func returnsName(stmt ast.Stmt, name string) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	return ok && len(ret.Results) == 1 && named(ret.Results[0], name)
}

func selectorOf(expr ast.Expr, receiver, field string) bool {
	if expr == nil {
		return false
	}
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	return ok && named(selector.X, receiver) && selector.Sel.Name == field
}

func legacyOverlay(pass *analysis.Pass, fn *ast.FuncDecl) bool {
	if fn == nil || fn.Body == nil || len(fn.Body.List) != 2 || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) != 1 {
		return false
	}
	table := fn.Type.Params.List[0].Names[0].Name
	loop, ok := fn.Body.List[0].(*ast.RangeStmt)
	if !ok || loop.Tok != token.DEFINE || !named(loop.X, "fieldWrites") || len(loop.Body.List) != 1 || !returnsName(fn.Body.List[1], table) {
		return false
	}
	key, keyOK := loop.Key.(*ast.Ident)
	write, writeOK := loop.Value.(*ast.Ident)
	if !keyOK || !writeOK {
		return false
	}
	branch, ok := loop.Body.List[0].(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || len(branch.Body.List) != 1 {
		return false
	}
	negated, ok := ast.Unparen(branch.Cond).(*ast.UnaryExpr)
	if !ok || negated.Op != token.NOT {
		return false
	}
	contains, ok := ast.Unparen(negated.X).(*ast.CallExpr)
	if !ok || len(contains.Args) != 2 || !selectorOf(contains.Args[0], write.Name, "routes") {
		return false
	}
	called := funcValue(pass, contains.Fun)
	if called == nil || called.Pkg() == nil || called.Pkg().Path() != "slices" || called.Name() != "ContainsFunc" {
		return false
	}
	predicate, ok := ast.Unparen(contains.Args[1]).(*ast.FuncLit)
	if !ok || predicate.Type.Params == nil || len(predicate.Type.Params.List) != 1 || len(predicate.Type.Params.List[0].Names) != 1 || len(predicate.Body.List) != 1 {
		return false
	}
	ret, ok := predicate.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	comparison, ok := ast.Unparen(ret.Results[0]).(*ast.BinaryExpr)
	if !ok || comparison.Op != token.NEQ || !integerZero(pass, comparison.Y) {
		return false
	}
	length, ok := ast.Unparen(comparison.X).(*ast.CallExpr)
	if !ok || !named(length.Fun, "len") || len(length.Args) != 1 || !selectorOf(length.Args[0], predicate.Type.Params.List[0].Names[0].Name, "BodyArguments") {
		return false
	}
	if _, ok := pass.TypesInfo.Uses[ast.Unparen(length.Fun).(*ast.Ident)].(*types.Builtin); !ok {
		return false
	}
	assign, ok := branch.Body.List[0].(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !selectorOf(assign.Rhs[0], write.Name, "routes") {
		return false
	}
	index, ok := ast.Unparen(assign.Lhs[0]).(*ast.IndexExpr)
	return ok && named(index.X, table) && named(index.Index, key.Name)
}

func integerZero(pass *analysis.Pass, expr ast.Expr) bool {
	value := pass.TypesInfo.Types[expr].Value
	return value != nil && value.ExactString() == "0"
}

func legacyRowsAdmitted(expr ast.Expr) (bool, bool) {
	if named(expr, "nil") {
		return true, true
	}
	rows, ok := ast.Unparen(expr).(*ast.CompositeLit)
	if !ok {
		return false, false
	}
	for _, element := range rows.Elts {
		row, ok := ast.Unparen(element).(*ast.CompositeLit)
		if !ok {
			return false, false
		}
		for _, field := range row.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				return false, false
			}
			if !named(pair.Key, "BodyArguments") || named(pair.Value, "nil") {
				continue
			}
			arguments, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
			if !ok {
				return false, false
			}
			if len(arguments.Elts) > 0 {
				return false, true
			}
		}
	}
	return true, true
}

func importedGoingBindings(pass *analysis.Pass) *GoingBindings {
	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() == GoingPackage {
			fact := new(GoingBindings)
			if pass.ImportPackageFact(imported, fact) {
				return fact
			}
		}
	}
	return &GoingBindings{Faults: []BindingFault{{What: "goingtools.WritesV2 and its mapping declarations"}}}
}
