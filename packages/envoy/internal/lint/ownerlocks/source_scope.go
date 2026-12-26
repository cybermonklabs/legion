package ownerlocks

import (
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/analysis"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

func statementOwnerLocks(pass *analysis.Pass, statement sqltext.Statement) (update, row, known bool) {
	defer func() {
		if recover() != nil {
			known = false
		}
	}()
	text, complete := constantStatement(pass, statement)
	if !complete {
		return interpolatedOwnerLocks(pass, statement.Expr)
	}
	if update, row, known = selectOwnerLocks(text); known {
		return update, row, known
	}
	return performOwnerLocks(text)
}

type performFunction struct {
	Function struct {
		New    int               `json:"new_varno"`
		Old    int               `json:"old_varno"`
		Datums []json.RawMessage `json:"datums"`
		Action struct {
			Block struct {
				Line int                `json:"lineno"`
				Body []performStatement `json:"body"`
			} `json:"PLpgSQL_stmt_block"`
		} `json:"action"`
	} `json:"PLpgSQL_function"`
}

type performStatement struct {
	Perform *struct {
		Line int               `json:"lineno"`
		Expr performExpression `json:"expr"`
	} `json:"PLpgSQL_stmt_perform"`
	If *struct {
		Line int                `json:"lineno"`
		Cond performExpression  `json:"cond"`
		Then []performStatement `json:"then_body"`
	} `json:"PLpgSQL_stmt_if"`
	Raise *struct {
		Line    int    `json:"lineno"`
		Level   int    `json:"elog_level"`
		Message string `json:"message"`
		Options []struct {
			Option struct {
				Type int               `json:"opt_type"`
				Expr performExpression `json:"expr"`
			} `json:"PLpgSQL_raise_option"`
		} `json:"options"`
	} `json:"PLpgSQL_stmt_raise"`
	Return *struct{} `json:"PLpgSQL_stmt_return"`
}

type performExpression struct {
	Expression struct {
		Query string `json:"query"`
		Mode  int    `json:"parseMode"`
	} `json:"PLpgSQL_expr"`
}

const performDelimiter = "$ownerlocks_fragment$"

func performOwnerLocks(fragment string) (update, row, known bool) {
	if strings.ContainsAny(fragment, "%\x00") || strings.Contains(fragment, performDelimiter) || !unquotedPerform(fragment) {
		return false, false, false
	}
	parsed, err := pgquery.ParsePlPgSqlToJSON("create function ownerlocks_fragment() returns trigger language plpgsql as " +
		performDelimiter + "begin\n" + strings.TrimSuffix(strings.TrimSpace(fragment), ";") + ";\nend\n" + performDelimiter)
	if err != nil {
		return false, false, false
	}
	decoder := json.NewDecoder(strings.NewReader(parsed))
	decoder.DisallowUnknownFields()
	var functions []performFunction
	if err := decoder.Decode(&functions); err != nil || len(functions) != 1 {
		return false, false, false
	}
	body := functions[0].Function.Action.Block.Body
	if len(body) < 2 || body[len(body)-1].Return == nil {
		return false, false, false
	}
	known = performStatementLocks(body[:len(body)-1], &update, &row)
	return update, row, known
}

func unquotedPerform(fragment string) bool {
	scanned, err := pgquery.Scan(fragment)
	if err != nil || len(scanned.GetTokens()) == 0 {
		return false
	}
	for index, scan := range scanned.GetTokens() {
		text := sqltext.Collapse(fragment[scan.GetStart():scan.GetEnd()])
		if index == 0 && text != "perform" {
			return false
		}
		switch scan.GetToken() {
		case pg_query.Token_SCONST, pg_query.Token_USCONST, pg_query.Token_SQL_COMMENT, pg_query.Token_C_COMMENT:
			if rowLockClause.MatchString(text) || ownerLockTable.MatchString(text) {
				return false
			}
		}
	}
	return true
}

func performStatementLocks(statements []performStatement, update, row *bool) bool {
	for _, statement := range statements {
		switch {
		case statement.Perform != nil:
			if !statement.Perform.Expr.ownerLocks(update, row) {
				return false
			}
		case statement.If != nil:
			if !statement.If.Cond.ownerLocks(update, row) || !performStatementLocks(statement.If.Then, update, row) {
				return false
			}
		case statement.Raise != nil:
			for _, option := range statement.Raise.Options {
				if !option.Option.Expr.ownerLocks(update, row) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

const (
	performQueryMode      = 0
	performExpressionMode = 2
)

func (e performExpression) ownerLocks(update, row *bool) bool {
	text := e.Expression.Query
	switch e.Expression.Mode {
	case performQueryMode:
	case performExpressionMode:
		text = "select " + text
	default:
		return false
	}
	lockUpdate, lockRow, known := selectOwnerLocks(text)
	*update = *update || lockUpdate
	*row = *row || lockRow
	return known
}

const (
	opaqueColumn      = "ownerlocks'opaque_column"
	quotedColumn      = `"` + opaqueColumn + `"`
	maxFragmentValues = 64
	maxFragmentCalls  = 8
)

func interpolatedOwnerLocks(pass *analysis.Pass, expression ast.Expr) (update, row, known bool) {
	outer, ok := expression.(*ast.BinaryExpr)
	if !ok || outer.Op != token.ADD {
		return false, false, false
	}
	inner, ok := outer.X.(*ast.BinaryExpr)
	if !ok || inner.Op != token.ADD {
		return false, false, false
	}
	before, beforeOK := astread.StringValue(pass, inner.X)
	after, afterOK := astread.StringValue(pass, outer.Y)
	fragment, ok := inner.Y.(*ast.Ident)
	if !ok || !beforeOK || !afterOK || !strings.HasSuffix(before, "(") || !strings.HasPrefix(after, ")") {
		return false, false, false
	}
	values, ok := newFragmentReader(pass).local(fragment)
	if !ok {
		return false, false, false
	}
	for _, value := range values {
		if value == "" {
			value = "null"
		}
		text := before + value + after
		lockUpdate, lockRow, parsed := selectOwnerLocks(text)
		if !parsed || !onlyOpaqueColumns(text) {
			return false, false, false
		}
		update, row = update || lockUpdate, row || lockRow
	}
	return update, row, true
}

func onlyOpaqueColumns(text string) bool {
	tree, err := pgquery.Parse(text)
	return err == nil && opaqueColumns(tree.ProtoReflect()) == strings.Count(text, quotedColumn)
}

func opaqueColumns(message protoreflect.Message) int {
	if column, ok := message.Interface().(*pg_query.ColumnRef); ok {
		if fields := column.GetFields(); len(fields) == 1 && fields[0].GetString_().GetSval() == opaqueColumn {
			return 1
		}
		return 0
	}
	columns := 0
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			for i := range value.List().Len() {
				columns += opaqueColumns(value.List().Get(i).Message())
			}
		default:
			columns += opaqueColumns(value.Message())
		}
		return true
	})
	return columns
}

type fragmentState map[types.Object]string

type fragmentReader struct {
	pass      *analysis.Pass
	functions map[*types.Func]*ast.FuncDecl
}

func newFragmentReader(pass *analysis.Pass) fragmentReader {
	reader := fragmentReader{pass: pass, functions: map[*types.Func]*ast.FuncDecl{}}
	for _, file := range pass.Files {
		for _, declared := range file.Decls {
			if fn, ok := declared.(*ast.FuncDecl); ok && fn.Body != nil {
				if object, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func); ok {
					reader.functions[object] = fn
				}
			}
		}
	}
	return reader
}

func (r fragmentReader) local(name *ast.Ident) ([]string, bool) {
	variable, ok := r.pass.TypesInfo.ObjectOf(name).(*types.Var)
	if !ok || !localString(variable) {
		return nil, false
	}
	names := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && r.pass.TypesInfo.ObjectOf(ident) == variable
	}
	var call *ast.CallExpr
	result, writes := 0, 0
	for _, fn := range r.functions {
		if name.Pos() < fn.Body.Pos() || fn.Body.End() <= name.Pos() {
			continue
		}
		ast.Inspect(fn.Body, func(visited ast.Node) bool {
			switch node := visited.(type) {
			case *ast.AssignStmt:
				for index, target := range node.Lhs {
					if !names(target) {
						continue
					}
					writes++
					ident := ast.Unparen(target).(*ast.Ident)
					if node.Tok == token.DEFINE && r.pass.TypesInfo.Defs[ident] == variable && len(node.Rhs) == 1 && node.End() < name.Pos() {
						call, _ = node.Rhs[0].(*ast.CallExpr)
						result = index
					}
				}
			case *ast.RangeStmt:
				if names(node.Key) || names(node.Value) {
					writes++
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND && names(node.X) {
					writes++
				}
			}
			return true
		})
	}
	if writes != 1 || call == nil {
		return nil, false
	}
	return r.call(call, result, nil, 0)
}

func (r fragmentReader) call(call *ast.CallExpr, result int, caller fragmentState, depth int) ([]string, bool) {
	name, ok := call.Fun.(*ast.Ident)
	if !ok || depth >= maxFragmentCalls {
		return nil, false
	}
	function, ok := r.pass.TypesInfo.ObjectOf(name).(*types.Func)
	if !ok {
		return nil, false
	}
	fn, declared := r.functions[function]
	parameters, results := function.Signature().Params(), function.Signature().Results()
	if !declared || function.Signature().Variadic() || parameters.Len() != len(call.Args) ||
		result >= results.Len() || !plainString(results.At(result)) || !readableBody(fn.Body) {
		return nil, false
	}
	state := fragmentState{}
	for index, argument := range call.Args {
		if !plainString(parameters.At(index)) {
			continue
		}
		if value, known := r.text(argument, caller, depth); known {
			state[parameters.At(index)] = value
		}
	}
	open, values, known := r.block(fn.Body.List, []fragmentState{state}, result, depth)
	return values, known && len(open) == 0 && len(values) != 0
}

func plainString(object types.Object) bool {
	return types.Identical(object.Type(), types.Typ[types.String])
}

func localString(object types.Object) bool {
	variable, ok := object.(*types.Var)
	return ok && plainString(variable) && variable.Pkg() != nil && variable.Parent() != variable.Pkg().Scope()
}

func readableBody(body *ast.BlockStmt) bool {
	readable := true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch node := visited.(type) {
		case *ast.FuncLit:
			readable = false
		case *ast.UnaryExpr:
			readable = readable && node.Op != token.AND
		}
		return readable
	})
	return readable
}

func (r fragmentReader) block(statements []ast.Stmt, states []fragmentState, result, depth int) (open []fragmentState, values []string, known bool) {
	for _, statement := range statements {
		var next []fragmentState
		for _, state := range states {
			switch node := statement.(type) {
			case *ast.AssignStmt:
				assigned, ok := r.assign(node, state, depth)
				if !ok {
					return nil, nil, false
				}
				next = append(next, assigned)
			case *ast.IfStmt:
				after, returned, ok := r.branch(node, state, result, depth)
				if !ok {
					return nil, nil, false
				}
				next = append(next, after...)
				values = append(values, returned...)
			case *ast.ReturnStmt:
				if result >= len(node.Results) {
					return nil, nil, false
				}
				value, ok := r.text(node.Results[result], state, depth)
				if !ok {
					return nil, nil, false
				}
				values = append(values, value)
			default:
				return nil, nil, false
			}
		}
		if len(next)+len(values) > maxFragmentValues {
			return nil, nil, false
		}
		states = next
	}
	return states, values, true
}

func (r fragmentReader) branch(node *ast.IfStmt, state fragmentState, result, depth int) (open []fragmentState, values []string, known bool) {
	if node.Else != nil {
		return nil, nil, false
	}
	if node.Init != nil {
		assignment, ok := node.Init.(*ast.AssignStmt)
		if !ok {
			return nil, nil, false
		}
		if state, ok = r.assign(assignment, state, depth); !ok {
			return nil, nil, false
		}
	}
	taken, decided := r.condition(node.Cond, state, depth)
	if taken || !decided {
		if open, values, known = r.block(node.Body.List, []fragmentState{state}, result, depth); !known {
			return nil, nil, false
		}
	}
	if !taken || !decided {
		open = append(open, state)
	}
	return open, values, true
}

func (r fragmentReader) condition(expression ast.Expr, state fragmentState, depth int) (holds, decided bool) {
	node, ok := ast.Unparen(expression).(*ast.BinaryExpr)
	if !ok {
		return false, false
	}
	switch node.Op {
	case token.LOR:
		left, leftDecided := r.condition(node.X, state, depth)
		right, rightDecided := r.condition(node.Y, state, depth)
		return left || right, left || right || leftDecided && rightDecided
	case token.EQL, token.NEQ:
		left, leftKnown := r.text(node.X, state, depth)
		right, rightKnown := r.text(node.Y, state, depth)
		if leftKnown && rightKnown && !strings.Contains(left+right, opaqueColumn) {
			return (left == right) == (node.Op == token.EQL), true
		}
	}
	return false, false
}

func (r fragmentReader) assign(node *ast.AssignStmt, state fragmentState, depth int) (fragmentState, bool) {
	assigned := maps.Clone(state)
	for index, target := range node.Lhs {
		name, ok := target.(*ast.Ident)
		if !ok {
			return nil, false
		}
		object := r.pass.TypesInfo.ObjectOf(name)
		if object == nil || !plainString(object) {
			continue
		}
		if !localString(object) {
			return nil, false
		}
		if len(node.Lhs) != len(node.Rhs) {
			return nil, false
		}
		value, known := r.text(node.Rhs[index], state, depth)
		if !known {
			return nil, false
		}
		switch node.Tok {
		case token.DEFINE, token.ASSIGN:
		case token.ADD_ASSIGN:
			previous, known := state[object]
			if !known {
				return nil, false
			}
			value = previous + value
		default:
			return nil, false
		}
		assigned[object] = value
	}
	return assigned, true
}

func (r fragmentReader) text(expression ast.Expr, state fragmentState, depth int) (string, bool) {
	if text, constant := astread.StringValue(r.pass, expression); constant {
		return text, true
	}
	switch node := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object := r.pass.TypesInfo.ObjectOf(node)
		if !localString(object) {
			return "", false
		}
		text, known := state[object]
		return text, known
	case *ast.BinaryExpr:
		left, leftKnown := r.text(node.X, state, depth)
		right, rightKnown := r.text(node.Y, state, depth)
		return left + right, node.Op == token.ADD && leftKnown && rightKnown
	case *ast.CallExpr:
		if r.sanitizedIdentifier(node) {
			return quotedColumn, true
		}
		if values, known := r.call(node, 0, state, depth+1); known && len(values) == 1 {
			return values[0], true
		}
	}
	return "", false
}

func (r fragmentReader) sanitizedIdentifier(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	identifier, ok := selector.X.(*ast.CompositeLit)
	if !ok || len(identifier.Elts) != 1 {
		return false
	}
	method, ok := r.pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	return ok && method.FullName() == "(github.com/jackc/pgx/v5.Identifier).Sanitize"
}
