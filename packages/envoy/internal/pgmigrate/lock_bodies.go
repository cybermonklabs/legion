package pgmigrate

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type lockBody struct {
	statements     []statement
	dynamic        bool
	timeoutUnknown bool
	timeoutCaught  []bool
}

func parseLockBody(definition string) (lockBody, error) {
	return guardedParse(definition, func() (lockBody, error) {
		data, err := pgquery.ParsePlPgSqlToJSON(definition)
		if err != nil {
			return lockBody{}, err
		}
		original, err := lockBodyTree([]byte(data))
		if err != nil {
			return lockBody{}, err
		}
		normalized, err := lockBodyScopeSource(definition)
		if err != nil {
			return lockBody{}, err
		}
		scopeData, err := pgquery.ParsePlPgSqlToJSON(normalized)
		if err != nil {
			return lockBody{}, err
		}
		scopes, err := lockBodyTree([]byte(scopeData))
		if err != nil {
			return lockBody{}, err
		}
		if err := lockBodySourceLines(original, scopes); err != nil {
			return lockBody{}, err
		}
		return readLockBodyTree(original)
	})
}

func lockBodyScopeSource(definition string) (string, error) {
	tree, err := parseTree(definition)
	if err != nil {
		return "", err
	}
	if len(tree.GetStmts()) != 1 {
		return "", fmt.Errorf("PL/pgSQL definition is not one function")
	}
	function := tree.GetStmts()[0].GetStmt().GetCreateFunctionStmt()
	if function == nil {
		return "", fmt.Errorf("PL/pgSQL definition is not a function")
	}
	_, body := functionOptions(function.GetOptions())
	start, end := -1, len(definition)
	for _, item := range function.GetOptions() {
		if option := item.GetDefElem(); option.GetDefname() == "as" {
			start = int(option.GetLocation())
		}
	}
	if start < 0 || start >= len(definition) {
		return "", fmt.Errorf("PL/pgSQL definition has no body location")
	}
	for _, item := range function.GetOptions() {
		if at := int(item.GetDefElem().GetLocation()); at > start && at < end {
			end = at
		}
	}
	var normalized strings.Builder
	at := 0
	if err := scanSQL(body, func(token sqlToken) error {
		switch token.kind {
		case sqlWord, sqlQuotedIdentifier, sqlParam:
			normalized.WriteString(body[at:token.start])
			normalized.WriteByte('\n')
			at = token.start
		}
		return nil
	}); err != nil {
		return "", err
	}
	normalized.WriteString(body[at:])
	source := normalized.String()
	tag := "$lock_scope$"
	for strings.Contains(source, tag) {
		tag = "$" + tag[1:len(tag)-1] + "_$"
	}
	return definition[:start] + "AS " + tag + source + tag + " " + definition[end:], nil
}

func lockBodySourceLines(original, normalized any) error {
	switch node := original.(type) {
	case []any:
		other, ok := normalized.([]any)
		if !ok || len(node) != len(other) {
			return fmt.Errorf("PL/pgSQL scope parse changed an array")
		}
		for i, child := range node {
			if err := lockBodySourceLines(child, other[i]); err != nil {
				return err
			}
		}
	case map[string]any:
		other, ok := normalized.(map[string]any)
		if !ok || len(node) != len(other) {
			return fmt.Errorf("PL/pgSQL scope parse changed an object")
		}
		for key, child := range node {
			value, exists := other[key]
			if !exists {
				return fmt.Errorf("PL/pgSQL scope parse lost %s", key)
			}
			if key == "lineno" {
				node[key] = value
			} else if err := lockBodySourceLines(child, value); err != nil {
				return err
			}
		}
	}
	return nil
}

type bodyVariable struct {
	name, datatype string
	line           int
}

type bodyDeclaration struct {
	variable   bodyVariable
	definition map[string]any
}

type lockBodyReader struct {
	result    lockBody
	variables map[string]string
	blocks    map[int][]bodyDeclaration
	catches   bool
}

func lockBodyTree(data []byte) (any, error) {
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, fmt.Errorf("decode PL/pgSQL body: %w", err)
	}
	if _, ok := tree.([]any); !ok {
		return nil, fmt.Errorf("PL/pgSQL output is not an array of functions")
	}
	return tree, nil
}

func readLockBodyTree(tree any) (lockBody, error) {
	reader := lockBodyReader{}
	if err := reader.visit(tree); err != nil {
		return lockBody{}, err
	}
	return reader.result, nil
}

func bodyLine(node map[string]any) int {
	line, _ := node["lineno"].(float64)
	return int(line)
}

func bodyVariableOf(value any) (bodyVariable, map[string]any, bool) {
	node, _ := value.(map[string]any)
	variable, ok := node["PLpgSQL_var"].(map[string]any)
	if !ok {
		return bodyVariable{}, nil, false
	}
	name, _ := variable["refname"].(string)
	datatype, _ := variable["datatype"].(map[string]any)
	definition, _ := datatype["PLpgSQL_type"].(map[string]any)
	typname, _ := definition["typname"].(string)
	return bodyVariable{name: name, datatype: typname, line: bodyLine(variable)}, variable, true
}

func (r *lockBodyReader) declarations(function map[string]any) {
	var lines []int
	loops := map[int]bool{}
	var collect func(any)
	collect = func(value any) {
		switch node := value.(type) {
		case []any:
			for _, item := range node {
				collect(item)
			}
		case map[string]any:
			if block, ok := node["PLpgSQL_stmt_block"].(map[string]any); ok && bodyLine(block) != 0 {
				lines = append(lines, bodyLine(block))
			}
			if loop, ok := node["PLpgSQL_stmt_fori"].(map[string]any); ok {
				if variable, _, ok := bodyVariableOf(loop["var"]); ok {
					loops[variable.line] = true
				}
			}
			for _, key := range slices.Sorted(maps.Keys(node)) {
				collect(node[key])
			}
		}
	}
	collect(function["action"])
	slices.Sort(lines)
	r.blocks = map[int][]bodyDeclaration{}
	datums, _ := function["datums"].([]any)
	for _, datum := range datums {
		variable, definition, ok := bodyVariableOf(datum)
		if !ok || variable.line == 0 || loops[variable.line] {
			continue
		}
		at, _ := slices.BinarySearch(lines, variable.line)
		if at < len(lines) {
			r.blocks[lines[at]] = append(r.blocks[lines[at]], bodyDeclaration{variable, definition})
		}
	}
}

func bodyQualifiedVariable(label, name string) string {
	return "\x00" + label + "\x00" + name
}

func (r *lockBodyReader) scope(label string, visit func() error) error {
	outer := r.variables
	r.variables = maps.Clone(outer)
	if r.variables == nil {
		r.variables = map[string]string{}
	}
	if label != "" {
		prefix := bodyQualifiedVariable(label, "")
		for name := range r.variables {
			if strings.HasPrefix(name, prefix) {
				delete(r.variables, name)
			}
		}
	}
	defer func() { r.variables = outer }()
	return visit()
}

func (r *lockBodyReader) variable(label string, variable bodyVariable) {
	r.variables = maps.Clone(r.variables)
	r.variables[variable.name] = variable.datatype
	if label != "" {
		r.variables[bodyQualifiedVariable(label, variable.name)] = variable.datatype
	}
}

func (r *lockBodyReader) block(block map[string]any) error {
	label, _ := block["label"].(string)
	return r.scope(label, func() error {
		for _, declaration := range r.blocks[bodyLine(block)] {
			first := len(r.result.statements)
			if err := r.visit(declaration.definition["default_val"]); err != nil {
				return err
			}
			for i := first; i < len(r.result.statements); i++ {
				r.result.statements[i].target = declaration.variable.datatype
			}
			r.variable(label, declaration.variable)
			if err := r.underHandlers(true, func() error {
				return r.visit(declaration.definition["cursor_explicit_expr"])
			}); err != nil {
				return err
			}
		}
		if err := r.underHandlers(!timeoutsEscape(block["exceptions"]), func() error {
			return r.visit(block["body"])
		}); err != nil {
			return err
		}
		return r.visit(block["exceptions"])
	})
}

func (r *lockBodyReader) integerLoop(loop map[string]any) error {
	for _, key := range []string{"lower", "upper", "step"} {
		if err := r.visit(loop[key]); err != nil {
			return err
		}
	}
	label, _ := loop["label"].(string)
	variable, _, _ := bodyVariableOf(loop["var"])
	variable.datatype = "pg_catalog.int4"
	return r.scope(label, func() error {
		r.variable(label, variable)
		return r.visit(loop["body"])
	})
}

func (r *lockBodyReader) visit(value any) error {
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if err := r.visit(item); err != nil {
				return err
			}
		}
	case map[string]any:
		if function, ok := node["PLpgSQL_function"].(map[string]any); ok {
			r.declarations(function)
			return r.scope("", func() error { return r.visit(function["action"]) })
		}
		if block, ok := node["PLpgSQL_stmt_block"].(map[string]any); ok {
			return r.block(block)
		}
		if loop, ok := node["PLpgSQL_stmt_fori"].(map[string]any); ok {
			return r.integerLoop(loop)
		}
		if open, ok := node["PLpgSQL_stmt_open"].(map[string]any); ok {
			return r.underHandlers(true, func() error { return r.visit(open) })
		}
		if _, _, ok := bodyVariableOf(node); ok {
			return nil
		}
		for _, key := range slices.Sorted(maps.Keys(node)) {
			child := node[key]
			if key == "PLpgSQL_stmt_dynexecute" || key == "PLpgSQL_stmt_dynfors" || key == "dynquery" && child != nil {
				r.result.dynamic, r.result.timeoutUnknown = true, true
				continue
			}
			if key == "PLpgSQL_expr" {
				if err := r.expression(child); err != nil {
					return err
				}
				continue
			}
			if err := r.visit(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *lockBodyReader) expression(value any) error {
	expression, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("PLpgSQL_expr is not an object")
	}
	query, _ := expression["query"].(string)
	if query == "" {
		return nil
	}
	mode, _ := expression["parseMode"].(float64)
	query, err := lockBodySQL(query, int(mode))
	if err != nil {
		return err
	}
	statements, ok := parseStatements(query)
	if !ok {
		return fmt.Errorf("cannot parse PL/pgSQL expression (mode %v): %s", mode, firstLine(query))
	}
	for i, s := range statements {
		statements[i].locals, statements[i].assignment = r.variables, mode >= 3
		walk(s.tree.ProtoReflect(), func(message protoreflect.Message) {
			reference, ok := message.Interface().(*pg_query.ColumnRef)
			if !ok || len(reference.GetFields()) != 2 {
				return
			}
			label := reference.GetFields()[0].GetString_()
			name := reference.GetFields()[1].GetString_()
			if label == nil || name == nil {
				return
			}
			qualified := bodyQualifiedVariable(label.GetSval(), name.GetSval())
			if _, exists := r.variables[qualified]; exists {
				reference.Fields = []*pg_query.Node{{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: qualified}}}}
			}
		})
		if _, changes := timeoutChange(s); changes || s.names.setConfig {
			r.result.timeoutUnknown = true
		}
	}
	for range statements {
		r.result.timeoutCaught = append(r.result.timeoutCaught, r.catches)
	}
	r.result.statements = append(r.result.statements, statements...)
	return nil
}

func lockBodySQL(query string, mode int) (string, error) {
	switch mode {
	case 0:
		return query, nil
	case 2:
		return "SELECT " + query, nil
	case 3, 4, 5:
		start, end, depth := -1, -1, 0
		_ = scanSQL(query, func(token sqlToken) error {
			if start >= 0 || token.kind != sqlOther {
				return nil
			}
			switch query[token.start:token.end] {
			case "(", "[":
				depth++
			case ")", "]":
				depth--
			case ":=", "=":
				if depth == 0 {
					start, end = token.start, token.end
				}
			}
			return nil
		})
		if start < 0 {
			return "", fmt.Errorf("missing assignment delimiter in PL/pgSQL expression")
		}
		return "SELECT " + query[:start] + ", " + query[end:], nil
	default:
		return "", fmt.Errorf("unrecognized PL/pgSQL expression parse mode %d", mode)
	}
}

func (w *relationWalk) bodyType(datatype string) (uint32, error) {
	if at := len(datatype) - len("%type"); at > 0 && strings.EqualFold(datatype[at:], "%type") {
		parts, ok := relationIdentifier(strings.TrimSpace(datatype[:at]))
		if !ok || len(parts) < 2 {
			return 0, nil
		}
		relation, err := w.resolveRelation(identifierName(parts[:len(parts)-1]))
		if err != nil {
			return 0, err
		}
		columns, err := w.relationColumns(relation)
		if err != nil {
			return 0, err
		}
		for _, column := range columns {
			if column.name == parts[len(parts)-1] {
				return column.typeID, nil
			}
		}
		return 0, nil
	}
	parsed, ok := parseStatements("select null::" + datatype)
	if !ok || len(parsed) != 1 || len(parsed[0].tree.GetSelectStmt().GetTargetList()) != 1 {
		return 0, nil
	}
	return w.columnTypeID(parsed[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal().GetTypeCast().GetTypeName())
}

func (w *relationWalk) plpgsql(definition string, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	body, err := parseLockBody(definition)
	if err != nil {
		return w.fallback(entry, bound, "unreadable "+source+": "+err.Error())
	}
	if body.dynamic {
		if err := w.fallback(entry, bound, "dynamic EXECUTE in "+source); err != nil {
			return err
		}
	}
	if body.timeoutUnknown {
		*bound = unknownLockTimeout("lock_timeout can change in " + source)
	}
	parameters, caught := w.expressionBindings, w.timeoutCaught
	defer func() { w.expressionBindings, w.timeoutCaught = parameters, caught }()
	types := map[string]uint32{}
	for i, s := range body.statements {
		w.timeoutCaught = caught || body.timeoutCaught[i]
		w.expressionBindings = make(map[string]uint32, len(parameters)+len(s.locals))
		maps.Copy(w.expressionBindings, parameters)
		for name, datatype := range s.locals {
			typeID, resolved := types[datatype]
			if !resolved {
				if typeID, err = w.bodyType(datatype); err != nil {
					return err
				}
				types[datatype] = typeID
			}
			w.expressionBindings[name] = typeID
		}
		if err := w.statement(s, entry, bound, true); err != nil {
			return err
		}
	}
	if body.timeoutUnknown || body.dynamic {
		*bound = unknownLockTimeout("lock_timeout can change in " + source)
	}
	return nil
}
