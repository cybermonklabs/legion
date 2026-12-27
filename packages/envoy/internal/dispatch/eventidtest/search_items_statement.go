package eventidtest

import (
	"encoding/json"
	"fmt"
	"strings"
)

func (w *sqlWalker) searchItemsStatement(value json.RawMessage) (bool, error) {
	switch w.routineName {
	case "dispatch_search_items":
		return searchItemsStatementCall(value), nil
	case "dispatch_search_condition_words":
		before, after, ok := searchItemsStatementWrapper(value)
		return ok && before == "select s.kind, s.item from (" && after == ") s", nil
	case "dispatch_search_builtin_candidates":
		before, after, ok := searchItemsStatementWrapper(value)
		if !ok || !strings.HasSuffix(before, "(") || !strings.HasPrefix(after, ")") {
			return false, nil
		}
		err := w.readNestedSQL(before + "select 1" + after)
		if isFatalParserError(err) {
			return false, err
		}
		return err == nil, nil
	}
	return false, nil
}

func searchItemsStatementWrapper(value json.RawMessage) (before, after string, ok bool) {
	left, suffix, ok := concatenation(value)
	if !ok {
		return "", "", false
	}
	prefix, call, ok := concatenation(left)
	if !ok || !searchItemsStatementCall(call) {
		return "", "", false
	}
	before, beforeLiteral := plainStringConstant(prefix)
	after, afterLiteral := plainStringConstant(suffix)
	return before, after, beforeLiteral && afterLiteral
}

func searchItemsStatementCall(raw json.RawMessage) bool {
	body, ok := namedNode(raw, "FuncCall")
	if !ok {
		return false
	}
	fields, _ := objectFields(body)
	if !functionIs(fields["funcname"], "public", "dispatch_search_items_statement") {
		return false
	}
	for field := range fields {
		switch field {
		case "funcname", "args", "funcformat", "location":
		default:
			return false
		}
	}
	args, _ := rawList(fields["args"])
	return len(args) == 4
}

func concatenation(raw json.RawMessage) (json.RawMessage, json.RawMessage, bool) {
	body, ok := namedNode(raw, "A_Expr")
	if !ok {
		return nil, nil, false
	}
	fields, _ := objectFields(body)
	return fields["lexpr"], fields["rexpr"], rawString(fields["kind"]) == "AEXPR_OP" && functionIs(fields["name"], "||")
}

// SearchItemsStatementDomain derives the finite mode and index domains from the installed
// dispatch_search_items_statement definition. It refuses a changed control flow that could
// return before mode validation or use an index outside its literal rejection guard.
func SearchItemsStatementDomain(definition string) ([]string, []string, error) {
	statements, err := parseStatements(definition)
	if err != nil {
		return nil, nil, err
	}
	if len(statements) != 1 {
		return nil, nil, fmt.Errorf("expected one search statement generator definition")
	}
	routine, ok := namedNode(statements[0].stmt, "CreateFunctionStmt")
	fields, _ := objectFields(routine)
	if !ok || !functionIs(fields["funcname"], "public", "dispatch_search_items_statement") {
		return nil, nil, fmt.Errorf("expected public.dispatch_search_items_statement")
	}
	language, bodies, _, ok := routineParts(fields["options"])
	if !ok || language != "plpgsql" || len(bodies) != 1 || holdsWholeName(strings.ToLower(bodies[0]), "alias") {
		return nil, nil, fmt.Errorf("search statement generator must have one PL/pgSQL body without aliases")
	}
	parameters, _ := rawList(fields["parameters"])
	for index, name := range []string{"mode", "index_name", "by_items", "by_ids"} {
		if len(parameters) != 4 {
			return nil, nil, fmt.Errorf("search statement generator must have four named inputs")
		}
		parameter, _ := namedNode(parameters[index], "FunctionParameter")
		parameterFields, _ := objectFields(parameter)
		if rawString(parameterFields["name"]) != name {
			return nil, nil, fmt.Errorf("search statement input %d must be %s", index+1, name)
		}
	}
	tree, err := parsePLpgSQLJSON(definition)
	if err != nil {
		return nil, nil, err
	}
	var functions []struct {
		Function struct {
			Datums []json.RawMessage `json:"datums"`
			Action json.RawMessage   `json:"action"`
		} `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal([]byte(tree), &functions); err != nil {
		return nil, nil, err
	}
	if len(functions) != 1 {
		return nil, nil, fmt.Errorf("expected one parsed search statement generator")
	}
	function := functions[0].Function
	names := map[string]bool{}
	for _, datum := range function.Datums {
		variable, ok := namedNode(datum, "PLpgSQL_var")
		variableFields, _ := objectFields(variable)
		name := rawString(variableFields["refname"])
		if !ok || name == "" || names[name] {
			return nil, nil, fmt.Errorf("search statement generator has an ambiguous or non-scalar variable")
		}
		names[name] = true
		if err := closedGeneratorExpressions(variableFields, false); err != nil {
			return nil, nil, err
		}
	}
	block, ok := namedNode(function.Action, "PLpgSQL_stmt_block")
	blockFields, _ := objectFields(block)
	body, _ := rawList(blockFields["body"])
	if !ok || len(blockFields["exceptions"]) > 0 || len(body) == 0 {
		return nil, nil, fmt.Errorf("search statement generator must have one block without exception handlers")
	}
	modes, err := rejectedDomain(body[0], "mode")
	if err != nil {
		return nil, nil, err
	}
	if len(modes) == 0 {
		return nil, nil, fmt.Errorf("search statement generator must first reject modes outside a literal domain")
	}
	var indexes []string
	if err := walkGeneratorStatements(body[1:], false, &indexes); err != nil {
		return nil, nil, err
	}
	if len(indexes) == 0 {
		return nil, nil, fmt.Errorf("search statement generator has no closed index domain")
	}
	return modes, indexes, nil
}

func rejectedDomain(raw json.RawMessage, parameter string) ([]string, error) {
	body, ok := namedNode(raw, "PLpgSQL_stmt_if")
	fields, _ := objectFields(body)
	then, _ := rawList(fields["then_body"])
	if !ok || len(fields["else_body"]) > 0 || len(fields["elsif_list"]) > 0 || len(then) != 1 {
		return nil, nil
	}
	raise, ok := namedNode(then[0], "PLpgSQL_stmt_raise")
	raiseFields, _ := objectFields(raise)
	if !ok || rawInt(raiseFields["elog_level"]) < 21 {
		return nil, nil
	}
	expression, _ := namedNode(fields["cond"], "PLpgSQL_expr")
	expressionFields, _ := objectFields(expression)
	value, ok, err := selectedValue(rawString(expressionFields["query"]))
	if err != nil || !ok {
		return nil, err
	}
	boolean, _ := namedNode(value, "BoolExpr")
	booleanFields, _ := objectFields(boolean)
	args, _ := rawList(booleanFields["args"])
	if rawString(booleanFields["boolop"]) != "OR_EXPR" || len(args) != 2 {
		return nil, nil
	}
	if err := closedGeneratorExpressions(fields["then_body"], false); err != nil {
		return nil, err
	}
	null, _ := namedNode(args[0], "NullTest")
	nullFields, _ := objectFields(null)
	if rawString(nullFields["nulltesttype"]) != "IS_NULL" || !singleColumn(nullFields["arg"], parameter) {
		return nil, nil
	}
	in, _ := namedNode(args[1], "A_Expr")
	inFields, _ := objectFields(in)
	if rawString(inFields["kind"]) != "AEXPR_IN" || !functionIs(inFields["name"], "<>") || !singleColumn(inFields["lexpr"], parameter) {
		return nil, nil
	}
	list, _ := namedNode(inFields["rexpr"], "List")
	listFields, _ := objectFields(list)
	items, _ := rawList(listFields["items"])
	values := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		value, ok := plainStringConstant(item)
		if !ok || seen[value] {
			return nil, nil
		}
		seen[value] = true
		values = append(values, value)
	}
	return values, nil
}

func singleColumn(raw json.RawMessage, name string) bool {
	names := columnNames(raw)
	return len(names) == 1 && names[0] == name
}

func walkGeneratorStatements(statements []json.RawMessage, indexGuarded bool, indexes *[]string) error {
	for index, statement := range statements {
		if domain, err := rejectedDomain(statement, "index_name"); err != nil {
			return err
		} else if len(domain) > 0 {
			if index != 0 || indexGuarded {
				return fmt.Errorf("index rejection guard must be first in its branch")
			}
			for _, value := range domain {
				found := false
				for _, previous := range *indexes {
					found = found || value == previous
				}
				if !found {
					*indexes = append(*indexes, value)
				}
			}
			indexGuarded = true
			continue
		}
		kind := nodeKind(statement)
		body, _ := namedNode(statement, kind)
		fields, _ := objectFields(body)
		switch kind {
		case "PLpgSQL_stmt_if":
			if err := closedGeneratorExpressions(fields["cond"], indexGuarded); err != nil {
				return err
			}
			then, _ := rawList(fields["then_body"])
			if err := walkGeneratorStatements(then, indexGuarded, indexes); err != nil {
				return err
			}
			elsifs, _ := rawList(fields["elsif_list"])
			for _, elsif := range elsifs {
				branch, _ := namedNode(elsif, "PLpgSQL_if_elsif")
				branchFields, _ := objectFields(branch)
				if err := closedGeneratorExpressions(branchFields["cond"], indexGuarded); err != nil {
					return err
				}
				stmts, _ := rawList(branchFields["stmts"])
				if err := walkGeneratorStatements(stmts, indexGuarded, indexes); err != nil {
					return err
				}
			}
			otherwise, _ := rawList(fields["else_body"])
			if err := walkGeneratorStatements(otherwise, indexGuarded, indexes); err != nil {
				return err
			}
		case "PLpgSQL_stmt_assign":
			expr, _ := namedNode(fields["expr"], "PLpgSQL_expr")
			exprFields, _ := objectFields(expr)
			target, value, found, err := splitAssignment(rawString(exprFields["query"]))
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("search statement assignment must use :=")
			}
			column, ok, err := selectedValue(target)
			if err != nil {
				return err
			}
			names := columnNames(column)
			if !ok || len(names) != 1 || names[0] == "mode" || names[0] == "index_name" || names[0] == "by_items" || names[0] == "by_ids" {
				return fmt.Errorf("search statement assignment changes an input or an unknown target")
			}
			if err := closedGeneratorExpression(value, indexGuarded); err != nil {
				return err
			}
		case "PLpgSQL_stmt_return":
			if len(fields["expr"]) > 0 {
				if err := closedGeneratorExpressions(fields["expr"], indexGuarded); err != nil {
					return err
				}
			}
		case "PLpgSQL_stmt_raise":
			if err := closedGeneratorExpressions(fields, indexGuarded); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unproven search statement control flow: %s", kind)
		}
	}
	return nil
}

func closedGeneratorExpressions(raw any, indexGuarded bool) error {
	var encoded json.RawMessage
	switch value := raw.(type) {
	case json.RawMessage:
		encoded = value
	default:
		var err error
		encoded, err = json.Marshal(value)
		if err != nil {
			return err
		}
	}
	if list, ok := rawList(encoded); ok {
		for _, value := range list {
			if err := closedGeneratorExpressions(value, indexGuarded); err != nil {
				return err
			}
		}
		return nil
	}
	fields, _ := objectFields(encoded)
	for key, value := range fields {
		if key == "PLpgSQL_expr" {
			expression, _ := objectFields(value)
			if err := closedGeneratorExpression(rawString(expression["query"]), indexGuarded); err != nil {
				return err
			}
		} else if err := closedGeneratorExpressions(value, indexGuarded); err != nil {
			return err
		}
	}
	return nil
}

func closedGeneratorExpression(expression string, indexGuarded bool) error {
	value, ok, err := selectedValue(expression)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("search statement expression is not one scalar value")
	}
	return closedGeneratorValue(value, indexGuarded)
}

func closedGeneratorValue(raw json.RawMessage, indexGuarded bool) error {
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			if err := closedGeneratorValue(value, indexGuarded); err != nil {
				return err
			}
		}
		return nil
	}
	fields, _ := objectFields(raw)
	for kind, body := range fields {
		if kind == "ColumnRef" {
			names := columnNames(raw)
			if len(names) != 1 || (!indexGuarded && names[0] == "index_name") {
				return fmt.Errorf("search statement references an index before validation or a qualified variable")
			}
		}
		if kind == "FuncCall" {
			call, _ := objectFields(body)
			allowed := functionIs(call["funcname"], "public", "dispatch_search_items_policy")
			for _, name := range []string{"format", "replace"} {
				allowed = allowed || functionIs(call["funcname"], name) || functionIs(call["funcname"], "pg_catalog", name)
			}
			if !allowed {
				return fmt.Errorf("search statement generator calls an unproven function")
			}
		}
		if len(kind) > 0 && kind[0] >= 'A' && kind[0] <= 'Z' {
			switch kind {
			case "ColumnRef", "FuncCall", "A_Expr", "A_Const", "BoolExpr", "NullTest", "CaseExpr", "CaseWhen", "String", "List":
			default:
				return fmt.Errorf("search statement generator uses an unproven expression: %s", kind)
			}
		}
		if err := closedGeneratorValue(body, indexGuarded); err != nil {
			return err
		}
	}
	return nil
}
