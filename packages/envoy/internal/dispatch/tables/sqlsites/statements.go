package sqlsites

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/types/typeutil"
)

// StatementSite identifies one declaration or execution independently of lint findings.
// Kind is declaration, inline or execution; Status is static, unresolved or unsupported.
// Static SQL is complete statement text; Class is constant metadata, not an inferred class.
type StatementSite struct {
	Module   string
	Position token.Position
	Holder   tables.Holder
	Name     string
	SQL      string
	Class    string
	Kind     string
	Status   string
	Detail   string
}

type pieceFact struct {
	symbol       string
	positions    []pieceSpan
	dependencies []string
}

type pieceSpan struct {
	start token.Position
	end   int
}

func (s *Scanner) collectPieceFacts(fset *token.FileSet, declarations *tables.Declarations) {
	for _, source := range declarations.SQLPieceFacts() {
		fact := pieceFact{symbol: source.Symbol, dependencies: source.Dependencies}
		for _, expr := range source.Expressions {
			fact.positions = append(fact.positions, pieceSpan{
				start: s.position(fset, expr.Start), end: s.position(fset, expr.End).Offset,
			})
		}
		s.pieceFacts = append(s.pieceFacts, fact)
	}
}

// FinishInventory resolves cross-package construction uses after all packages are scanned.
// Execution sites remain static; values also passed as complete dynamic SQL are not excluded.
func (s *Scanner) FinishInventory(inventory []StatementSite) {
	bySymbol := map[string][]pieceFact{}
	for _, fact := range s.pieceFacts {
		bySymbol[fact.symbol] = append(bySymbol[fact.symbol], fact)
	}
	executed := map[string]bool{}
	for _, key := range s.executedSQL {
		executed[key] = true
	}
	pieces := map[pieceSpan]bool{}
	seen := map[string]bool{}
	queue := []string{""}
	for len(queue) > 0 {
		key := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, fact := range bySymbol[key] {
			if !executed[key] {
				for _, position := range fact.positions {
					pieces[position] = true
				}
			}
			queue = append(queue, fact.dependencies...)
		}
	}
	for i := range inventory {
		site := &inventory[i]
		span, candidate := s.pieceCandidates[site.Position]
		if !candidate {
			continue
		}
		if pieces[span] {
			site.Status = "unsupported"
			site.Detail = "string supplies a construction piece or source-text pattern rather than complete SQL"
		} else {
			site.Status, site.Detail = "static", ""
		}
	}
}

func (s *Scanner) position(fset *token.FileSet, pos token.Pos) token.Position {
	position := fset.PositionFor(pos, false)
	if name, err := filepath.Rel(s.root, position.Filename); err == nil {
		position.Filename = filepath.ToSlash(name)
	}
	return position
}

func (s *Scanner) inventory(fset *token.FileSet, result *ScanResult, file scopedFile, holder tables.Holder, pos token.Pos, kind, sql, status, detail string) {
	result.Inventory = append(result.Inventory, StatementSite{
		Module: file.owner, Position: s.position(fset, pos), Holder: holder,
		SQL: sql, Kind: kind, Status: status, Detail: detail,
	})
}

func (s *Scanner) untyped(fset *token.FileSet, result *ScanResult, file scopedFile, holder tables.Holder, pos token.Pos, detail string) {
	if !s.untypedRule || !file.store {
		return
	}
	s.add(fset, result, pos, tables.BaselineKey{Rule: "untyped", Holder: holder}, nil, fmt.Sprintf("module %q: %s", file.owner, detail))
}

func typedConstructor(info *types.Info, call *ast.CallExpr) bool {
	fn, _ := typeutil.Callee(info, call).(*types.Func)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != storePath {
		return false
	}
	return fn.Signature().Recv() == nil && (fn.Name() == "NewStatement" || fn.Name() == "NewFragment") ||
		fn.Name() == "Compose" && fn.Signature().Recv() != nil && qualifiedType(fn.Signature().Recv().Type()) == (typeName{storePath, "Statement"})
}

func (s *Scanner) typedStatement(fset *token.FileSet, info *types.Info, declarations *tables.Declarations, result *ScanResult, file scopedFile, holder tables.Holder, expr ast.Expr, pos token.Pos, kind string) {
	declaration, ok := declarations.Resolve(expr)
	if !ok {
		s.inventory(fset, result, file, holder, pos, kind, "", "unresolved", "execution cannot unpack a Statement slice statically")
		s.untyped(fset, result, file, holder, pos, "execution needs individually declared store.Statement values")
		return
	}
	if declaration.Kind == "Fragment" {
		if kind != "declaration" {
			s.untyped(fset, result, file, holder, pos, "Fragment must be declared at package scope")
		}
		return
	}
	if kind == "declaration" {
		declaration.Declared = true
	}
	result.Inventory = append(result.Inventory, StatementSite{
		Module: file.owner, Position: s.position(fset, pos), Holder: holder,
		Name: declaration.Name, SQL: declaration.SQL, Class: declaration.Class,
		Kind: kind, Status: declaration.Status, Detail: declaration.Detail,
	})
	if declaration.Status != "static" {
		if kind == "declaration" && declaration.Template {
			if !file.store {
				s.check(fset, file, holder, pos, &sqlDetails{}, result)
			}
			return
		}
		s.untyped(fset, result, file, holder, pos, declaration.Detail)
		if !file.store {
			s.check(fset, file, holder, pos, &sqlDetails{}, result)
		}
		return
	}
	if !declaration.Declared {
		s.untyped(fset, result, file, holder, pos, "Statement execution needs a package-level declaration")
	}
	details := parseSQL(declaration.SQL, s.functions)
	result.SQLSites++
	s.check(fset, file, holder, pos, details, result)
	for _, fragment := range declaration.Fragments {
		if details.unlocatedTarget {
			s.untyped(fset, result, file, holder, pos, fmt.Sprintf("fragment %q cannot prove a constant write target in this statement", fragment.Name))
			return
		}
		for _, target := range details.targets {
			if fragment.Start < target.end && fragment.End > target.start {
				s.untyped(fset, result, file, holder, pos, fmt.Sprintf("fragment %q supplies a write target; declare the target in Statement SQL", fragment.Name))
				return
			}
		}
	}
}

func executionReceiver(info *types.Info, call *ast.CallExpr) ast.Expr {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr {
		if len(call.Args) > 0 {
			return call.Args[0]
		}
		return nil
	}
	return sel.X
}

func generatedQueries(typ types.Type) bool {
	if typ == nil {
		return false
	}
	typ = types.Unalias(typ)
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(ptr.Elem())
	}
	named, ok := typ.(*types.Named)
	if !ok || named.Obj().Name() != "Queries" {
		return false
	}
	structure, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range structure.NumFields() {
		field := structure.Field(i)
		if field.Name() != "db" {
			continue
		}
		methods := types.NewMethodSet(field.Type())
		for j := range methods.Len() {
			fn, _ := methods.At(j).Obj().(*types.Func)
			if _, ok := Execution(fn, field.Type()); ok {
				return true
			}
		}
	}
	return false
}

func generatedBinding(info *types.Info, call *ast.CallExpr) (ast.Expr, bool) {
	fn, _ := typeutil.Callee(info, call).(*types.Func)
	if fn == nil {
		return nil, false
	}
	sig := fn.Signature()
	index := 0
	switch {
	case fn.Name() == "New" && sig.Recv() == nil && sig.Results().Len() == 1 && generatedQueries(sig.Results().At(0).Type()):
	case fn.Name() == "WithTx" && sig.Recv() != nil && generatedQueries(sig.Recv().Type()):
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr {
				index++
			}
		}
	default:
		return nil, false
	}
	if index >= len(call.Args) {
		return nil, false
	}
	return call.Args[index], true
}

func inlineSQLKind(expr ast.Expr) string {
	switch ast.Unparen(expr).(type) {
	case *ast.Ident, *ast.SelectorExpr:
		return "execution"
	default:
		return "inline"
	}
}

func sqlExpressionText(info *types.Info, expr ast.Expr) string {
	if text, ok := constantText(info, expr); ok {
		return text
	}
	if binary, ok := ast.Unparen(expr).(*ast.BinaryExpr); ok && binary.Op == token.ADD {
		return sqlExpressionText(info, binary.X) + sqlExpressionText(info, binary.Y)
	}
	return "{{" + types.ExprString(expr) + "}}"
}

func sqlBuilderExpression(info *types.Info, expr ast.Expr, isSQL func(string) bool) (string, bool) {
	if !tables.StringConstruction(info, expr) {
		return "", false
	}
	if _, constant := constantText(info, expr); constant {
		return "", false
	}
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		part, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		if value, constant := constantText(info, part); constant {
			found = found || isSQL(value)
			return false
		}
		if !tables.StringConstruction(info, part) {
			return false
		}
		return true
	})
	return sqlExpressionText(info, expr), found
}

func sqlTargetEnd(text string, start int) int {
	end := start
	quoted := false
	for end < len(text) {
		c := text[end]
		if c == '"' {
			if quoted && end+1 < len(text) && text[end+1] == '"' {
				end += 2
				continue
			}
			quoted = !quoted
		} else if !quoted && !strings.ContainsRune("._$", rune(c)) && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 128) {
			break
		}
		end++
	}
	return end
}

func expressionObject(info *types.Info, expr ast.Expr) types.Object {
	if expr == nil {
		return nil
	}
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		return info.ObjectOf(id)
	}
	return nil
}

func methodIdentity(fn *types.Func) (typeName, string) {
	if fn == nil || fn.Signature().Recv() == nil {
		return typeName{}, ""
	}
	return qualifiedType(fn.Signature().Recv().Type()), fn.Name()
}

func statementSQLOf(info *types.Info, expr ast.Expr, object types.Object) bool {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || expressionObject(info, sel.X) != object {
		return false
	}
	selection := info.Selections[sel]
	return selection != nil && selection.Kind() == types.FieldVal && selection.Obj().Name() == "sql" &&
		qualifiedType(selection.Recv()) == (typeName{storePath, "Statement"})
}

func generatedStatementLookup(info *types.Info, root ast.Node, expr ast.Expr, enclosing *types.Func) bool {
	object := expressionObject(info, expr)
	if object == nil {
		return false
	}
	found := false
	ast.Inspect(root, func(node ast.Node) bool {
		assignment, ok := node.(*ast.AssignStmt)
		if !ok || len(assignment.Lhs) == 0 || expressionObject(info, assignment.Lhs[0]) != object || len(assignment.Rhs) != 1 {
			return true
		}
		call, ok := ast.Unparen(assignment.Rhs[0]).(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		callee, _ := typeutil.Callee(info, call).(*types.Func)
		receiver, name := methodIdentity(callee)
		if receiver == (typeName{storePath, "Generated"}) && name == "statement" &&
			expressionObject(info, executionReceiver(info, call)) == enclosing.Signature().Recv() &&
			expressionObject(info, call.Args[0]) == enclosing.Signature().Params().At(1) {
			found = true
		}
		return true
	})
	return found
}

func typedForwarding(info *types.Info, root ast.Node, enclosing *types.Func, call *ast.CallExpr, argument ExecutionArgument) (ast.Expr, bool) {
	outerType, outerName := methodIdentity(enclosing)
	if outerType.pkg != storePath {
		return nil, false
	}
	callee, _ := typeutil.Callee(info, call).(*types.Func)
	innerType, innerName := methodIdentity(callee)
	var input ast.Expr
	if argument.Kind == ReceiverStatementArgument {
		input = executionReceiver(info, call)
	} else if argument.Index >= 0 && argument.Index < len(call.Args) {
		input = call.Args[argument.Index]
	}
	if input == nil {
		return nil, false
	}
	outer := enclosing.Signature()
	switch outerType.name {
	case "Statement":
		if outerName == "QueueWrite" && innerType == (typeName{storePath, "WriteBatch"}) && innerName == "Queue" &&
			statementSQLOf(info, input, outer.Recv()) {
			return input, true
		}
		if expressionObject(info, input) != outer.Recv() {
			return nil, false
		}
		switch outerName {
		case "ExecLockWait":
			return input, innerType == (typeName{storePath, "Statement"}) && innerName == "ExecLockWaitTag"
		case "ExecLockWaitTag", "QueueLockWait":
			return input, innerType == (typeName{storePath, "Batch"}) && innerName == "Queue"
		case "QueueWriteLockWait":
			return input, innerType == (typeName{storePath, "Statement"}) && innerName == "QueueWrite"
		}
	case "Batch":
		if outerName == "Queue" && innerType == (typeName{pgxPath, "Batch"}) && innerName == "Queue" &&
			outer.Params().Len() > 0 && statementSQLOf(info, input, outer.Params().At(0)) {
			return input, true
		}
	case "Generated":
		if (outerName == "Exec" || outerName == "Query" || outerName == "QueryRow") && outer.Params().Len() > 1 &&
			innerType == (typeName{storePath, "Statement"}) && innerName == outerName && generatedStatementLookup(info, root, input, enclosing) {
			return input, true
		}
	}
	return nil, false
}
