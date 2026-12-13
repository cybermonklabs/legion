package sourcetest

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const maxSQLFlowStates = 64

type SQLDispatch struct {
	SQLCandidate
	Consumer string
	Truth    int8
}

type sqlFlowValue struct {
	text      string
	consumer  string
	known     bool
	truth     int8
	err       error
	kind      token.Token
	choices   []sqlFlowValue
	tuple     []sqlFlowValue
	forwarded bool
	object    types.Object
	fields    map[string]sqlFlowValue
	sequence  bool
	length    int
	nilness   int8
}

type sqlFlowState struct {
	values map[string]sqlFlowValue
	ended  bool
}

type sqlStringEvaluator struct {
	constants map[string]string
	builders  map[string]StringBuilder
	inputs    map[string]bool
	info      *types.Info
	active    map[string]bool
}

type sqlFlowContext struct {
	evaluator *sqlStringEvaluator
	initial   map[string]sqlFlowValue
	results   []string
	rows      [][]sqlFlowValue
	states    []map[string]sqlFlowValue
	err       error
}

func sqlFlowChoices(value sqlFlowValue) []sqlFlowValue {
	if len(value.choices) > 0 {
		return value.choices
	}
	return []sqlFlowValue{value}
}

func sqlFlowChoiceValue(values []sqlFlowValue) sqlFlowValue {
	if len(values) == 0 {
		return sqlFlowValue{err: fmt.Errorf("SQL helper has no resolved return")}
	}
	if len(values) == 1 {
		return values[0]
	}
	seen := map[string]bool{}
	out := make([]sqlFlowValue, 0, len(values))
	for _, value := range values {
		key := sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": value}})
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	if len(out) > maxSQLFlowStates {
		return sqlFlowValue{err: fmt.Errorf("exceeded %d SQL helper alternatives", maxSQLFlowStates)}
	}
	if len(out) == 1 {
		return out[0]
	}
	return sqlFlowValue{choices: out}
}

func (e *sqlStringEvaluator) expressionList(expressions []ast.Expr, pkg string, values map[string]sqlFlowValue) [][]sqlFlowValue {
	rows := [][]sqlFlowValue{{}}
	for _, expression := range expressions {
		var next [][]sqlFlowValue
		for _, choice := range sqlFlowChoices(e.evaluate(expression, pkg, values)) {
			for _, row := range rows {
				next = append(next, append(slices.Clone(row), choice))
				if len(next) > maxSQLFlowStates {
					return [][]sqlFlowValue{{{err: fmt.Errorf("exceeded %d SQL expression alternatives", maxSQLFlowStates)}}}
				}
			}
		}
		rows = next
	}
	if len(expressions) == 1 {
		for index, row := range rows {
			if len(row[0].tuple) > 0 {
				rows[index] = row[0].tuple
			}
		}
	}
	return rows
}

func packageSQLField(expression *ast.SelectorExpr, pkg string, values map[string]sqlFlowValue, info *types.Info) string {
	var fields []string
	var root ast.Expr = expression
	for {
		field, ok := root.(*ast.SelectorExpr)
		if !ok {
			break
		}
		if info != nil {
			selection := info.Selections[field]
			if selection == nil || selection.Kind() != types.FieldVal {
				return ""
			}
		}
		fields = append(fields, field.Sel.Name)
		root = ast.Unparen(field.X)
	}
	name, ok := root.(*ast.Ident)
	if !ok {
		return ""
	}
	if _, local := values[name.Name]; local {
		return ""
	}
	if info != nil {
		variable, ok := info.ObjectOf(name).(*types.Var)
		if !ok || variable.Pkg() == nil || variable.Pkg().Name() != pkg || variable.Parent() != variable.Pkg().Scope() {
			return ""
		}
	}
	slices.Reverse(fields)
	return pkg + "." + name.Name + "." + strings.Join(fields, ".")
}

func (e *sqlStringEvaluator) evaluate(expression ast.Expr, pkg string, values map[string]sqlFlowValue) sqlFlowValue {
	expression = ast.Unparen(expression)
	if identifier, ok := expression.(*ast.Ident); ok {
		if value, present := values[identifier.Name]; present {
			if value.object != nil && e.info != nil && e.info.ObjectOf(identifier) != value.object {
				return sqlFlowValue{err: fmt.Errorf("unresolved shadowed SQL value %s", identifier.Name)}
			}
			return value
		}
		if identifier.Name == "nil" && (e.info == nil || e.info.ObjectOf(identifier) == types.Universe.Lookup("nil")) {
			return sqlFlowValue{nilness: -1}
		}
		if identifier.Name == "true" {
			return sqlFlowValue{truth: 1}
		}
		if identifier.Name == "false" {
			return sqlFlowValue{truth: -1}
		}
		packageValue := true
		if e.info != nil {
			if object := e.info.Uses[identifier]; object != nil && object.Pkg() != nil && object.Parent() != object.Pkg().Scope() {
				if _, variable := object.(*types.Var); variable {
					return sqlFlowValue{err: fmt.Errorf("unresolved string expression %s", identifier.Name)}
				}
				packageValue = false
			}
		} else if text, known := e.constants[ExpressionKey(pkg, expression)]; known {
			return sqlFlowValue{text: text, known: true}
		}
		if packageValue {
			if text, known := e.constants[pkg+"."+identifier.Name]; known {
				return sqlFlowValue{text: text, consumer: pkg + "." + identifier.Name, known: true}
			}
		}
	}
	if text, known := e.constants[ExpressionKey(pkg, expression)]; known {
		return sqlFlowValue{text: text, known: true}
	}
	if e.info != nil {
		if value := e.info.Types[expression].Value; value != nil {
			switch value.Kind() {
			case constant.String:
				return sqlFlowValue{text: constant.StringVal(value), known: true}
			case constant.Int:
				return sqlFlowValue{text: value.ExactString(), known: true, kind: token.INT}
			case constant.Bool:
				truth := int8(-1)
				if constant.BoolVal(value) {
					truth = 1
				}
				return sqlFlowValue{truth: truth}
			}
		}
	}
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind == token.INT {
			number, err := strconv.ParseInt(node.Value, 0, 64)
			return sqlFlowValue{text: strconv.FormatInt(number, 10), known: err == nil, kind: token.INT, err: err}
		}
		if text, known := LiteralText(node, pkg, e.constants); known {
			return sqlFlowValue{text: text, known: true}
		}
	case *ast.SelectorExpr:
		if e.info != nil && e.info.Selections[node] != nil {
			receiver := e.evaluate(node.X, pkg, values)
			if value, found := receiver.fields[node.Sel.Name]; found {
				value.err = errors.Join(receiver.err, value.err)
				return value
			}
		}
		// Only an explicitly supplied, producer-proved field gets a consumer identity.
		if key := packageSQLField(node, pkg, values, e.info); key != "" {
			if text, known := e.constants[key]; known {
				return sqlFlowValue{text: text, consumer: key, known: true}
			}
		}
		if qualifier, ok := node.X.(*ast.Ident); ok {
			if e.info != nil {
				if _, qualified := e.info.Uses[qualifier].(*types.PkgName); !qualified {
					break
				}
			}
			if _, local := values[qualifier.Name]; !local {
				if text, known := LiteralText(node, pkg, e.constants); known {
					return sqlFlowValue{text: text, known: true}
				}
			}
		}
	case *ast.UnaryExpr:
		if node.Op == token.AND {
			return sqlFlowValue{nilness: 1, err: fmt.Errorf("unresolved SQL address %s", types.ExprString(node))}
		}
		if node.Op == token.NOT {
			var choices []sqlFlowValue
			for _, value := range sqlFlowChoices(e.evaluate(node.X, pkg, values)) {
				choices = append(choices, sqlFlowValue{truth: -value.truth, err: value.err})
			}
			return sqlFlowChoiceValue(choices)
		}
	case *ast.BinaryExpr:
		var choices []sqlFlowValue
		leftChoices := sqlFlowChoices(e.evaluate(node.X, pkg, values))
		rightChoices := sqlFlowChoices(e.evaluate(node.Y, pkg, values))
		for _, left := range leftChoices {
			for _, right := range rightChoices {
				value := sqlFlowValue{err: errors.Join(left.err, right.err)}
				switch node.Op {
				case token.LAND:
					if left.truth < 0 || right.truth < 0 {
						value.truth = -1
					} else if left.truth > 0 && right.truth > 0 {
						value.truth = 1
					}
				case token.LOR:
					if left.truth > 0 || right.truth > 0 {
						value.truth = 1
					} else if left.truth < 0 && right.truth < 0 {
						value.truth = -1
					}
				case token.EQL, token.NEQ:
					if left.nilness != 0 && right.nilness != 0 {
						value.truth = -1
						if (left.nilness == right.nilness) == (node.Op == token.EQL) {
							value.truth = 1
						}
					}
					if left.known && right.known || left.truth != 0 && right.truth != 0 {
						equal := left.text == right.text && left.truth == right.truth
						if node.Op == token.NEQ {
							equal = !equal
						}
						value.truth = -1
						if equal {
							value.truth = 1
						}
					}
				case token.ADD:
					value.text = left.text + right.text
					value.known = left.known && right.known
					if left.kind == token.INT || right.kind == token.INT {
						value = sqlIntegerBinary(node.Op, left, right)
					} else if strings.TrimSpace(left.text) == "" {
						value.consumer = right.consumer
					} else if strings.TrimSpace(right.text) == "" {
						value.consumer = left.consumer
					}
				case token.SUB, token.MUL, token.QUO, token.REM:
					value = sqlIntegerBinary(node.Op, left, right)
				default:
					value.err = fmt.Errorf("unresolved string expression %s", types.ExprString(node))
				}
				choices = append(choices, value)
				if len(choices) > maxSQLFlowStates {
					return sqlFlowValue{err: fmt.Errorf("exceeded %d SQL expression alternatives", maxSQLFlowStates)}
				}
			}
		}
		return sqlFlowChoiceValue(choices)
	case *ast.CompositeLit:
		if e.info != nil {
			if initial, ok := queryArgsZero(e.info.TypeOf(node)); ok {
				for _, element := range node.Elts {
					field, ok := element.(*ast.KeyValueExpr)
					if !ok {
						return sqlFlowValue{err: fmt.Errorf("unresolved positional SQL receiver %s", types.ExprString(node))}
					}
					name, ok := field.Key.(*ast.Ident)
					if !ok {
						return sqlFlowValue{err: fmt.Errorf("unresolved SQL receiver field %s", types.ExprString(field.Key))}
					}
					initial.fields[name.Name] = e.evaluate(field.Value, pkg, values)
				}
				return initial
			}
			if _, ok := e.info.TypeOf(node).(*types.Slice); ok {
				for _, element := range node.Elts {
					if _, keyed := element.(*ast.KeyValueExpr); keyed {
						return sqlFlowValue{err: fmt.Errorf("unresolved sparse bound SQL arguments %s", types.ExprString(node))}
					}
				}
				return sqlFlowValue{sequence: true, length: len(node.Elts)}
			}
		}
	case *ast.CallExpr:
		if value, cached := values[sqlFlowCallKey(node)]; cached {
			return value
		}
		if e.info != nil && e.info.Types[node.Fun].IsType() && len(node.Args) == 1 {
			target, ok := e.info.TypeOf(node).Underlying().(*types.Basic)
			source, sourceOK := e.info.TypeOf(node.Args[0]).Underlying().(*types.Basic)
			if ok && sourceOK && target.Info()&types.IsString != 0 && source.Info()&types.IsString != 0 {
				return e.evaluate(node.Args[0], pkg, values)
			}
			if ok && sourceOK && target.Kind() == types.Int64 && source.Info()&types.IsInteger != 0 {
				value := e.evaluate(node.Args[0], pkg, values)
				if value.kind == token.INT && value.known {
					if _, err := strconv.ParseInt(value.text, 10, 64); err == nil {
						return value
					}
				}
			}
		}
		if identifier, ok := node.Fun.(*ast.Ident); ok && e.info != nil {
			if builtin, ok := e.info.Uses[identifier].(*types.Builtin); ok {
				switch builtin.Name() {
				case "len":
					if len(node.Args) == 1 {
						sequence := e.evaluate(node.Args[0], pkg, values)
						if sequence.sequence && sequence.err == nil {
							return sqlFlowValue{text: strconv.Itoa(sequence.length), known: true, kind: token.INT}
						}
					}
				case "append":
					// Elements stay bound data; reading an element as SQL is still unresolved.
					if len(node.Args) > 0 {
						sequence := e.evaluate(node.Args[0], pkg, values)
						if sequence.sequence && sequence.err == nil {
							if node.Ellipsis.IsValid() {
								if len(node.Args) != 2 {
									break
								}
								appended := e.evaluate(node.Args[1], pkg, values)
								if !appended.sequence || appended.err != nil {
									break
								}
								sequence.length += appended.length
							} else {
								sequence.length += len(node.Args) - 1
							}
							return sequence
						}
					}
				}
			}
		}
		if truth, known := e.inputs[SQLCallName(node, pkg, e.info)]; known {
			value := sqlFlowValue{truth: -1}
			if truth {
				value.truth = 1
			}
			return value
		}
		key := SQLCallName(node, pkg, e.info)
		if identifier, ok := node.Fun.(*ast.Ident); ok {
			if _, shadowed := values[identifier.Name]; shadowed {
				key = ""
			}
		}
		if selector, ok := node.Fun.(*ast.SelectorExpr); ok && (e.info == nil || e.info.Selections[selector] == nil) {
			if qualifier, ok := selector.X.(*ast.Ident); ok {
				if _, shadowed := values[qualifier.Name]; shadowed {
					key = ""
				}
			}
		}
		if key != "" {
			if text, known := e.constants[CallKey(pkg, node)]; known {
				return sqlFlowValue{text: text, known: true}
			}
		}
		var choices []sqlFlowValue
		for _, arguments := range e.expressionList(node.Args, pkg, values) {
			if value, known := e.boundCall(node, key, pkg, arguments); known {
				choices = append(choices, value)
				continue
			}
			if key == "strings.Join" && len(node.Args) == 2 && len(arguments) == 2 {
				if list, ok := node.Args[0].(*ast.CompositeLit); ok {
					for _, items := range e.expressionList(list.Elts, pkg, values) {
						parts := make([]string, len(items))
						value := sqlFlowValue{known: arguments[1].known, err: arguments[1].err}
						for index, item := range items {
							parts[index] = item.text
							value.known = value.known && item.known
							value.err = errors.Join(value.err, item.err)
						}
						value.text = strings.Join(parts, arguments[1].text)
						choices = append(choices, value)
					}
					continue
				}
			}
			builder, known := e.builders[key]
			if !known || builder.mutable != nil || len(arguments) != len(builder.parameters) || e.active[key] {
				choices = append(choices, sqlFlowValue{text: literalsWithin(node), err: fmt.Errorf("unresolved string expression %s", types.ExprString(node))})
				continue
			}
			bound := make(map[string]sqlFlowValue, len(builder.parameters)+len(builder.results))
			if builder.receiver != "" {
				selector, ok := node.Fun.(*ast.SelectorExpr)
				if !ok || e.info == nil || e.info.Selections[selector] == nil || e.info.Selections[selector].Kind() != types.MethodVal {
					choices = append(choices, sqlFlowValue{err: fmt.Errorf("unresolved SQL helper receiver %s", types.ExprString(node.Fun))})
					continue
				}
				receiver := e.evaluate(selector.X, pkg, values)
				receiver.object = nil
				bound[builder.receiver] = receiver
			}
			for index, argument := range arguments {
				argument.object = nil
				bound[builder.parameters[index]] = argument
			}
			for _, name := range builder.results {
				if name != "" {
					bound[name] = sqlFlowValue{known: true}
				}
			}
			context := &sqlFlowContext{evaluator: e, initial: bound, results: builder.results}
			e.active[key] = true
			sqlFlow(builder.body, builder.pkg, e.constants, e.builders, e.inputs, e.info, nil, "", false, false, nil, context)
			delete(e.active, key)
			if context.err != nil {
				choices = append(choices, sqlFlowValue{err: context.err})
			}
			for _, row := range context.rows {
				if len(row) == 1 {
					choices = append(choices, row[0])
				} else {
					choices = append(choices, sqlFlowValue{tuple: row})
				}
			}
		}
		return sqlFlowChoiceValue(choices)
	}
	return sqlFlowValue{text: literalsWithin(expression), err: fmt.Errorf("unresolved string expression %s", types.ExprString(expression))}
}

func sqlIntegerBinary(operator token.Token, left, right sqlFlowValue) sqlFlowValue {
	value := sqlFlowValue{kind: token.INT, err: errors.Join(left.err, right.err)}
	if !left.known || !right.known || left.kind != token.INT || right.kind != token.INT {
		value.err = errors.Join(value.err, fmt.Errorf("unresolved integer SQL expression"))
		return value
	}
	a, errA := strconv.ParseInt(left.text, 10, 64)
	b, errB := strconv.ParseInt(right.text, 10, 64)
	if errA != nil || errB != nil {
		value.err = errors.Join(value.err, errA, errB)
		return value
	}
	var result int64
	exact := true
	switch operator {
	case token.ADD, token.SUB, token.MUL:
		result, exact = constant.Int64Val(constant.BinaryOp(constant.MakeInt64(a), operator, constant.MakeInt64(b)))
	case token.QUO:
		exact = b != 0 && !(a == -1<<63 && b == -1)
		if exact {
			result = a / b
		}
	case token.REM:
		exact = b != 0
		if exact {
			result = a % b
		}
	}
	if !exact {
		value.err = errors.Join(value.err, fmt.Errorf("integer SQL expression overflows or divides by zero"))
		return value
	}
	value.text, value.known = strconv.FormatInt(result, 10), true
	return value
}

func (e *sqlStringEvaluator) boundCall(call *ast.CallExpr, key, pkg string, arguments []sqlFlowValue) (sqlFlowValue, bool) {
	bound := &ast.CallExpr{Fun: call.Fun}
	value := sqlFlowValue{known: true}
	for _, argument := range arguments {
		value.err = errors.Join(value.err, argument.err)
		value.known = value.known && argument.known
		if !argument.known || argument.err != nil || len(argument.tuple) > 0 {
			bound = nil
			continue
		}
		if bound != nil {
			literal := &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(argument.text)}
			if argument.kind == token.INT {
				literal.Kind, literal.Value = token.INT, argument.text
			}
			bound.Args = append(bound.Args, literal)
		}
	}
	if bound != nil && strings.Count(key, ".") == 1 {
		if text, known := e.constants[CallKey(pkg, bound)]; known {
			return sqlFlowValue{text: text, known: true}, true
		}
		if dot := strings.LastIndexByte(key, '.'); dot >= 0 {
			bound.Fun = ast.NewIdent(key[dot+1:])
			if text, known := e.constants[CallKey(key[:dot], bound)]; known {
				return sqlFlowValue{text: text, known: true}, true
			}
		}
	}
	switch key {
	case "fmt.Sprintf":
		if len(arguments) > 0 {
			args := make([]any, len(arguments)-1)
			for index, argument := range arguments[1:] {
				if argument.kind == token.INT && argument.known {
					number, err := strconv.ParseInt(argument.text, 10, 64)
					value.err = errors.Join(value.err, err)
					args[index] = number
				} else {
					args[index] = argument.text
				}
			}
			value.text = fmt.Sprintf(arguments[0].text, args...)
			return value, true
		}
	case "strings.ReplaceAll":
		if len(arguments) == 3 {
			value.text = strings.ReplaceAll(arguments[0].text, arguments[1].text, arguments[2].text)
			return value, true
		}
	case "strconv.Itoa":
		if e.info != nil {
			selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				break
			}
			function, ok := e.info.Uses[selector.Sel].(*types.Func)
			if !ok || function.Pkg() == nil || function.Pkg().Path() != "strconv" {
				break
			}
		}
		if len(arguments) == 1 && arguments[0].kind == token.INT && arguments[0].known {
			value.text = arguments[0].text
			return value, true
		}
	}
	return sqlFlowValue{}, false
}

func sqlFuncName(function *types.Func) string {
	if function == nil || function.Pkg() == nil {
		return ""
	}
	name := function.Pkg().Name() + "."
	if receiver := function.Signature().Recv(); receiver != nil {
		kind := receiver.Type()
		if pointer, ok := kind.(*types.Pointer); ok {
			kind = pointer.Elem()
		}
		if named, ok := kind.(*types.Named); ok {
			name += named.Obj().Name() + "."
		} else {
			return ""
		}
	}
	return name + function.Name()
}

// SQLCallName uses the declaration, not a receiver variable's spelling, to identify a gate.
func SQLCallName(call *ast.CallExpr, pkg string, info *types.Info) string {
	if info == nil {
		return stringBuilderKey(call.Fun, pkg)
	}
	var object types.Object
	switch function := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		object = info.Uses[function]
	case *ast.SelectorExpr:
		if selection := info.Selections[function]; selection != nil {
			object = selection.Obj()
		} else {
			object = info.Uses[function.Sel]
		}
	}
	function, ok := object.(*types.Func)
	if !ok {
		return ""
	}
	return sqlFuncName(function)
}

func queryArgsType(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "github.com/sjawhar/envoy/internal/dispatch/refs" || named.Obj().Name() != "queryArgs" {
		return false
	}
	record, ok := named.Underlying().(*types.Struct)
	if !ok || record.NumFields() != 2 || record.Field(0).Name() != "values" || record.Field(1).Name() != "seen" {
		return false
	}
	sequence, ok := record.Field(0).Type().(*types.Slice)
	if !ok {
		return false
	}
	element, ok := sequence.Elem().Underlying().(*types.Interface)
	seen, stringField := record.Field(1).Type().Underlying().(*types.Basic)
	return ok && element.Empty() && stringField && seen.Kind() == types.String
}

func queryArgsZero(t types.Type) (sqlFlowValue, bool) {
	if !queryArgsType(t) {
		return sqlFlowValue{}, false
	}
	return sqlFlowValue{fields: map[string]sqlFlowValue{
		"values": {sequence: true},
		"seen":   {known: true},
	}}, true
}

func sqlFlowCallKey(call *ast.CallExpr) string {
	return "\x00call:" + strconv.Itoa(int(call.Pos()))
}

func (e *sqlStringEvaluator) mutableBuilder(call *ast.CallExpr, pkg string) (StringBuilder, bool) {
	builder, found := e.builders[SQLCallName(call, pkg, e.info)]
	if !found || builder.mutable == nil || e.info == nil {
		return StringBuilder{}, false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return StringBuilder{}, false
	}
	selection := e.info.Selections[selector]
	if selection == nil || selection.Kind() != types.MethodVal {
		return StringBuilder{}, false
	}
	function, ok := selection.Obj().(*types.Func)
	if !ok || function.Pos() != builder.mutable.Name.Pos() || function.Pkg() == nil || function.Pkg().Path() != "github.com/sjawhar/envoy/internal/dispatch/refs" {
		return StringBuilder{}, false
	}
	receiver, ok := function.Signature().Recv().Type().(*types.Pointer)
	return builder, ok && queryArgsType(receiver.Elem())
}

func unchangedSQLParameter(body *ast.BlockStmt, name string) bool {
	unchanged := true
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				if identifier, ok := left.(*ast.Ident); ok && identifier.Name == name {
					unchanged = false
				}
			}
		case *ast.UnaryExpr:
			if identifier, ok := ast.Unparen(node.X).(*ast.Ident); ok && node.Op == token.AND && identifier.Name == name {
				unchanged = false
			}
		}
		return unchanged
	})
	return unchanged
}

func refineSQLNil(expression ast.Expr, values map[string]sqlFlowValue, truth bool, info *types.Info) {
	comparison, ok := ast.Unparen(expression).(*ast.BinaryExpr)
	if !ok || comparison.Op != token.EQL && comparison.Op != token.NEQ {
		return
	}
	left, leftName := ast.Unparen(comparison.X).(*ast.Ident)
	right, rightName := ast.Unparen(comparison.Y).(*ast.Ident)
	if !leftName || !rightName {
		return
	}
	if left.Name == "nil" {
		left, right = right, left
	}
	if right.Name != "nil" || left.Name == "nil" || info == nil || info.ObjectOf(right) != types.Universe.Lookup("nil") {
		return
	}
	value := values[left.Name]
	value.nilness = 1
	if truth == (comparison.Op == token.EQL) {
		value.nilness = -1
	}
	values[left.Name] = value
}

func (e *sqlStringEvaluator) mutableCall(call *ast.CallExpr, builder StringBuilder, pkg string, state sqlFlowState) []sqlFlowState {
	selector := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	name, direct := ast.Unparen(selector.X).(*ast.Ident)
	receiver := e.evaluate(selector.X, pkg, state.values)
	key := SQLCallName(call, pkg, e.info)
	fail := func(err error) []sqlFlowState {
		state.values[sqlFlowCallKey(call)] = sqlFlowValue{err: err}
		if direct {
			value := state.values[name.Name]
			value.err = err
			state.values[name.Name] = value
		}
		return []sqlFlowState{state}
	}
	if !direct || receiver.fields == nil || receiver.err != nil || e.active[key] {
		return fail(errors.Join(receiver.err, fmt.Errorf("SQL receiver %s must be an unescaped local queryArgs", types.ExprString(selector.X))))
	}
	var states []sqlFlowState
	for _, arguments := range e.expressionList(call.Args, pkg, state.values) {
		if len(arguments) != len(builder.parameters) {
			return fail(fmt.Errorf("unresolved SQL method arguments %s", types.ExprString(call)))
		}
		bound := map[string]sqlFlowValue{}
		receiver.object = nil
		bound[builder.receiver] = receiver
		for index, argument := range arguments {
			argument.object = nil
			bound[builder.parameters[index]] = argument
		}
		context := &sqlFlowContext{evaluator: e, initial: bound, results: builder.results}
		e.active[key] = true
		sqlFlow(builder.body, builder.pkg, e.constants, e.builders, e.inputs, e.info, nil, "", false, false, nil, context)
		delete(e.active, key)
		if context.err != nil || len(context.rows) == 0 {
			return fail(errors.Join(context.err, fmt.Errorf("unresolved SQL method return %s", types.ExprString(call))))
		}
		for index, row := range context.rows {
			if len(row) != 1 {
				return fail(fmt.Errorf("unresolved multi-value SQL method %s", types.ExprString(call)))
			}
			next := sqlFlowState{values: maps.Clone(state.values)}
			value := context.states[index][builder.receiver]
			value.object = state.values[name.Name].object
			next.values[name.Name] = value
			row[0].err = errors.Join(row[0].err, value.err)
			next.values[sqlFlowCallKey(call)] = row[0]
			for argument, parameter := range builder.parameters {
				identifier, ok := ast.Unparen(call.Args[argument]).(*ast.Ident)
				assumption := context.states[index][parameter].nilness
				if ok && assumption != 0 && unchangedSQLParameter(builder.body, parameter) {
					value := next.values[identifier.Name]
					value.nilness = assumption
					next.values[identifier.Name] = value
				}
			}
			states = append(states, next)
		}
	}
	return dedupFlowStates(states)
}

func (e *sqlStringEvaluator) prepare(node ast.Node, pkg string, states []sqlFlowState, mutable bool) []sqlFlowState {
	if node == nil {
		return states
	}
	invalidate := func(identifier *ast.Ident, reason string) {
		for _, state := range states {
			value := state.values[identifier.Name]
			if value.fields != nil && (value.object == nil || e.info != nil && e.info.ObjectOf(identifier) == value.object) {
				value.err = fmt.Errorf("SQL receiver %s %s", identifier.Name, reason)
				state.values[identifier.Name] = value
			}
		}
	}
	switch node := node.(type) {
	case *ast.FuncLit:
		ast.Inspect(node.Body, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok {
				invalidate(identifier, "escapes into a closure")
			}
			return true
		})
		return states
	case *ast.Ident:
		invalidate(node, "escapes by alias")
		return states
	case *ast.SelectorExpr:
		if identifier, ok := ast.Unparen(node.X).(*ast.Ident); ok {
			for _, state := range states {
				if state.values[identifier.Name].fields != nil {
					if e.info != nil {
						if selection := e.info.Selections[node]; selection != nil && selection.Kind() == types.MethodVal {
							invalidate(identifier, "escapes as a method value")
						}
					}
					return states
				}
			}
		}
	case *ast.UnaryExpr:
		if node.Op == token.AND {
			ast.Inspect(node.X, func(node ast.Node) bool {
				if identifier, ok := node.(*ast.Ident); ok {
					invalidate(identifier, "escapes by address")
				}
				return true
			})
			return states
		}
	case *ast.BinaryExpr:
		if node.Op == token.LAND || node.Op == token.LOR {
			states = e.prepare(node.X, pkg, states, false)
			return e.prepare(node.Y, pkg, states, false)
		}
	case *ast.CallExpr:
		selector, method := ast.Unparen(node.Fun).(*ast.SelectorExpr)
		var receiver *ast.Ident
		if method {
			receiver, _ = ast.Unparen(selector.X).(*ast.Ident)
		}
		builder, supported := e.mutableBuilder(node, pkg)
		tracked := supported
		if receiver != nil {
			for _, state := range states {
				tracked = tracked || state.values[receiver.Name].fields != nil
			}
		}
		if !tracked {
			states = e.prepare(node.Fun, pkg, states, mutable)
		}
		for _, argument := range node.Args {
			states = e.prepare(argument, pkg, states, mutable)
		}
		if tracked {
			var next []sqlFlowState
			for _, state := range states {
				if supported && mutable {
					next = append(next, e.mutableCall(node, builder, pkg, state)...)
				} else {
					err := fmt.Errorf("unresolved SQL receiver call %s", types.ExprString(node))
					state.values[sqlFlowCallKey(node)] = sqlFlowValue{err: err}
					if receiver != nil {
						value := state.values[receiver.Name]
						value.err = err
						state.values[receiver.Name] = value
					}
					next = append(next, state)
				}
			}
			if len(next) > maxSQLFlowStates {
				err := fmt.Errorf("exceeded %d SQL receiver alternatives", maxSQLFlowStates)
				state := states[0]
				for name, value := range state.values {
					if value.fields != nil {
						value.err = err
						state.values[name] = value
					}
				}
				state.values[sqlFlowCallKey(node)] = sqlFlowValue{err: err}
				return []sqlFlowState{state}
			}
			return dedupFlowStates(next)
		}
		return states
	}
	ast.Inspect(node, func(child ast.Node) bool {
		if child == node {
			return true
		}
		if child != nil {
			states = e.prepare(child, pkg, states, mutable)
		}
		return false
	})
	return states
}

func isFlowTrackedType(t types.Type) bool {
	if t == nil {
		return true
	}
	if queryArgsType(t) {
		return true
	}
	basic, ok := t.Underlying().(*types.Basic)
	if !ok {
		return false
	}
	return basic.Info()&(types.IsString|types.IsBoolean|types.IsInteger) != 0
}

// SQLForwardingExecutors discovers unmodified SQL parameters, including captures by transaction
// callbacks. The caller checks their text; each callback's other executions remain local checks.
func SQLForwardingExecutors(sources []Source, info *types.Info) (map[string]int, map[*ast.BlockStmt]string) {
	if info == nil {
		return nil, nil
	}
	type candidate struct {
		name      string
		body      *ast.BlockStmt
		params    map[types.Object]int
		paramName map[int]string
		bound     map[types.Object]types.Object
		closures  []*ast.FuncLit
	}
	var functions []candidate
	for _, source := range sources {
		for _, declared := range source.File.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.Params == nil {
				continue
			}
			object, ok := info.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			key := sqlFuncName(object)
			if key == "" {
				continue
			}
			mutated := map[types.Object]bool{}
			bound := map[types.Object]types.Object{}
			var closures []*ast.FuncLit
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if closure, ok := node.(*ast.FuncLit); ok {
					closures = append(closures, closure)
				}
				if address, ok := node.(*ast.UnaryExpr); ok && address.Op == token.AND {
					if name, ok := ast.Unparen(address.X).(*ast.Ident); ok {
						mutated[info.ObjectOf(name)] = true
					}
				}
				assign, ok := node.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for _, left := range assign.Lhs {
					if ident, ok := left.(*ast.Ident); ok {
						mutated[info.ObjectOf(ident)] = true
					}
				}
				if len(assign.Rhs) == 1 && len(assign.Lhs) >= 1 {
					if call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr); ok && SQLCallName(call, "", info) == "asof.Bind" && len(call.Args) >= 1 {
						if lhs, ok := assign.Lhs[0].(*ast.Ident); ok {
							if arg, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok {
								bound[info.ObjectOf(lhs)] = info.ObjectOf(arg)
							}
						}
					}
				}
				return true
			})
			params := map[types.Object]int{}
			paramName := map[int]string{}
			position := 0
			for _, field := range fn.Type.Params.List {
				if len(field.Names) == 0 {
					position++
					continue
				}
				for _, name := range field.Names {
					if object, ok := info.Defs[name].(*types.Var); ok && !mutated[object] {
						if basic, ok := object.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
							params[object] = position
							paramName[position] = name.Name
						}
					}
					position++
				}
			}
			if len(params) == 0 {
				continue
			}
			functions = append(functions, candidate{name: key, body: fn.Body, params: params, paramName: paramName, bound: bound, closures: closures})
		}
	}
	forwarders := map[string]int{}
	forwardedParams := map[*ast.BlockStmt]string{}
	ambiguous := map[string]bool{}
	for {
		changed := false
		for _, fn := range functions {
			if ambiguous[fn.name] {
				continue
			}
			found := -1
			conflict := false
			captured := map[*ast.BlockStmt]string{}
			ast.Inspect(fn.body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				index := sqlArgument(call, info, forwarders)
				if index < 0 {
					return true
				}
				ident, ok := ast.Unparen(call.Args[index]).(*ast.Ident)
				if !ok {
					return true
				}
				target := info.ObjectOf(ident)
				if origin, ok := fn.bound[target]; ok {
					target = origin
				}
				paramIdx, ok := fn.params[target]
				if !ok {
					return true
				}
				if found >= 0 && found != paramIdx {
					conflict = true
				}
				found = paramIdx
				for _, closure := range fn.closures {
					if closure.Body.Pos() <= call.Pos() && call.End() <= closure.Body.End() {
						captured[closure.Body] = fn.paramName[paramIdx]
					}
				}
				return true
			})
			if conflict {
				ambiguous[fn.name] = true
				delete(forwarders, fn.name)
				delete(forwardedParams, fn.body)
				for _, closure := range fn.closures {
					delete(forwardedParams, closure.Body)
				}
				changed = true
			} else if found >= 0 {
				if existing, ok := forwarders[fn.name]; !ok || existing != found {
					forwarders[fn.name] = found
					forwardedParams[fn.body] = fn.paramName[found]
					changed = true
				}
				for body, parameter := range captured {
					forwardedParams[body] = parameter
				}
			}
		}
		if !changed {
			break
		}
	}
	return forwarders, forwardedParams
}

func sqlFlowStateKey(state sqlFlowState) string {
	var builder strings.Builder
	if state.ended {
		builder.WriteByte('E')
	} else {
		builder.WriteByte('A')
	}
	names := make([]string, 0, len(state.values))
	for name := range state.values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		value := state.values[name]
		builder.WriteByte('\x00')
		builder.WriteString(name)
		builder.WriteByte('=')
		if value.known {
			builder.WriteByte('K')
		} else {
			builder.WriteByte('U')
		}
		builder.WriteByte(byte('1' + value.truth))
		builder.WriteString(strconv.Itoa(int(value.kind)))
		builder.WriteByte(byte('1' + value.nilness))
		if value.object != nil {
			builder.WriteString(fmt.Sprintf("O%d:%s", value.object.Pos(), value.object.Name()))
		}
		if value.sequence {
			builder.WriteString("L" + strconv.Itoa(value.length))
		}
		if value.fields != nil {
			builder.WriteString("R" + sqlFlowStateKey(sqlFlowState{values: value.fields}))
		}
		if value.forwarded {
			builder.WriteByte('F')
		}
		for _, choice := range value.choices {
			builder.WriteByte('C')
			builder.WriteString(sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": choice}}))
		}
		for _, part := range value.tuple {
			builder.WriteByte('T')
			builder.WriteString(sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": part}}))
		}
		builder.WriteString(value.consumer)
		builder.WriteByte('\x01')
		builder.WriteString(value.text)
		builder.WriteByte('\x02')
		if value.err != nil {
			builder.WriteString(value.err.Error())
		}
	}
	return builder.String()
}

func dedupFlowStates(states []sqlFlowState) []sqlFlowState {
	if len(states) <= 1 {
		return states
	}
	seen := make(map[string]bool, len(states))
	out := make([]sqlFlowState, 0, len(states))
	for _, state := range states {
		key := sqlFlowStateKey(state)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, state)
	}
	return out
}

func boundSQLFlowStates(states []sqlFlowState) []sqlFlowState {
	states = dedupFlowStates(states)
	if len(states) <= maxSQLFlowStates {
		return states
	}
	merged := sqlFlowState{values: maps.Clone(states[0].values)}
	for _, state := range states[1:] {
		for name := range state.values {
			if _, present := merged.values[name]; !present {
				merged.values[name] = sqlFlowValue{err: fmt.Errorf("exceeded %d alternatives for SQL value %s", maxSQLFlowStates, name)}
			}
		}
		for name, value := range merged.values {
			other, present := state.values[name]
			if present && sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": value}}) ==
				sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": other}}) {
				continue
			}
			merged.values[name] = sqlFlowValue{
				object: value.object,
				err:    fmt.Errorf("exceeded %d alternatives for SQL value %s", maxSQLFlowStates, name),
			}
		}
	}
	return []sqlFlowState{merged}
}

// SQLDispatches follows assignments and branches before a query is sent. Identical SQL text
// alone cannot transfer an inherited-reader permission to a different consumer or sending path.
func SQLDispatches(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, inputs map[string]bool, info *types.Info) []SQLDispatch {
	dispatches, _ := sqlFlow(body, pkg, constants, builders, inputs, info, nil, "", false, false, nil)
	return dispatches
}

// SQLReturns keeps a gate's selected source attached to its return value instead of granting
// permission to every string that a downstream builder can produce.
func SQLReturns(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, inputs map[string]bool, info *types.Info) []SQLDispatch {
	_, returned := sqlFlow(body, pkg, constants, builders, inputs, info, nil, "", true, false, nil)
	return returned
}

func initialSQLValues(body *ast.BlockStmt, info *types.Info, initial map[string]string) (map[string]sqlFlowValue, error) {
	values := make(map[string]sqlFlowValue, len(initial))
	if len(initial) == 0 {
		return values, nil
	}
	if info == nil {
		return nil, fmt.Errorf("initial SQL parameters require type information")
	}
	ast.Inspect(body, func(node ast.Node) bool {
		identifier, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		text, supplied := initial[identifier.Name]
		variable, ok := info.Uses[identifier].(*types.Var)
		if !supplied || !ok || variable.Parent() == nil || variable.Pos() >= body.Lbrace || variable.Parent().End() != body.End() {
			return true
		}
		basic, ok := variable.Type().Underlying().(*types.Basic)
		if ok && basic.Info()&types.IsString != 0 {
			values[identifier.Name] = sqlFlowValue{text: text, known: true, object: variable}
		}
		return true
	})
	for name := range initial {
		if _, found := values[name]; !found {
			return nil, fmt.Errorf("initial SQL value %s is not a string parameter of this body", name)
		}
	}
	return values, nil
}

// SQLCandidatesWithFlow keeps caller tuples separate so a column from one invocation cannot
// acquire the relation or forwarding permission of another.
func SQLCandidatesWithFlow(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, info *types.Info, forwarders map[string]int, forwardedParam string, initial ...map[string]string) []SQLCandidate {
	if len(initial) == 0 {
		initial = []map[string]string{nil}
	}
	var dispatches []SQLDispatch
	for _, tuple := range initial {
		values, err := initialSQLValues(body, info, tuple)
		if err != nil {
			dispatches = append(dispatches, SQLDispatch{SQLCandidate: SQLCandidate{Err: err}})
			continue
		}
		resolved, _ := sqlFlow(body, pkg, constants, builders, nil, info, forwarders, forwardedParam, false, false, values)
		dispatches = append(dispatches, resolved...)
	}
	seen := make(map[string]bool, len(dispatches))
	candidates := make([]SQLCandidate, 0, len(dispatches))
	for _, dispatch := range dispatches {
		errText := ""
		if dispatch.Err != nil {
			errText = dispatch.Err.Error()
		}
		callPos := token.NoPos
		if dispatch.Call != nil {
			callPos = dispatch.Call.Pos()
		}
		key := fmt.Sprintf("%d\x00%s\x00%s", callPos, dispatch.SQL, errText)
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, dispatch.SQLCandidate)
	}
	return candidates
}

func restoreSQLScope(before map[string]sqlFlowValue, states []sqlFlowState, statements []ast.Stmt) []sqlFlowState {
	var names []string
	for _, statement := range statements {
		switch statement := statement.(type) {
		case *ast.AssignStmt:
			if statement.Tok == token.DEFINE {
				for _, left := range statement.Lhs {
					if name, ok := left.(*ast.Ident); ok {
						names = append(names, name.Name)
					}
				}
			}
		case *ast.DeclStmt:
			if declaration, ok := statement.Decl.(*ast.GenDecl); ok {
				for _, spec := range declaration.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range value.Names {
							names = append(names, name.Name)
						}
					}
				}
			}
		}
	}
	for _, state := range states {
		for _, name := range names {
			if value, present := before[name]; present {
				state.values[name] = value
			} else {
				delete(state.values, name)
			}
		}
	}
	return states
}

func invalidateSQLAddresses(node ast.Node, values map[string]sqlFlowValue) {
	ast.Inspect(node, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		if address, ok := node.(*ast.UnaryExpr); ok && address.Op == token.AND {
			if name, ok := ast.Unparen(address.X).(*ast.Ident); ok {
				if _, tracked := values[name.Name]; tracked {
					values[name.Name] = sqlFlowValue{err: fmt.Errorf("SQL value %s escapes by address", name.Name)}
				}
			}
		}
		return true
	})
}

func sqlFlow(
	body *ast.BlockStmt,
	pkg string,
	constants map[string]string,
	builders map[string]StringBuilder,
	inputs map[string]bool,
	info *types.Info,
	forwarders map[string]int,
	forwardedParam string,
	collectReturns bool,
	includeStandalone bool,
	initialValues map[string]sqlFlowValue,
	contexts ...*sqlFlowContext,
) ([]SQLDispatch, []SQLDispatch) {
	var dispatches, returned []SQLDispatch
	evaluator := &sqlStringEvaluator{constants: constants, builders: builders, inputs: inputs, info: info, active: map[string]bool{}}
	var context *sqlFlowContext
	if len(contexts) > 0 {
		context = contexts[0]
		evaluator = context.evaluator
	}
	evaluate := evaluator.evaluate

	dispatchIndex := func(call *ast.CallExpr) int {
		if index := sqlArgument(call, info, forwarders); index >= 0 {
			return index
		}
		if info == nil {
			if function, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch function.Sel.Name {
				case "Query", "QueryRow", "Exec":
					if len(call.Args) >= 2 {
						return 1
					}
				}
			}
		}
		return -1
	}

	var walkExpr func(ast.Node, sqlFlowState, bool)
	walkExpr = func(node ast.Node, state sqlFlowState, standalone bool) {
		if context != nil {
			return
		}
		ast.Inspect(node, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if index := dispatchIndex(call); index >= 0 {
					arg := call.Args[index]
					forwarded := false
					// Transitive forwarder discovery must not erase an unresolved caller argument.
					if ident, ok := ast.Unparen(arg).(*ast.Ident); ok && state.values[ident.Name].forwarded && sqlArgument(call, info) == index {
						forwarded = true
					}
					if !forwarded {
						for _, value := range sqlFlowChoices(evaluate(arg, pkg, state.values)) {
							if !value.known && value.err == nil {
								value.err = fmt.Errorf("unresolved executable SQL argument %s", types.ExprString(arg))
							}
							dispatches = append(dispatches, SQLDispatch{
								SQLCandidate: SQLCandidate{
									SQL:  value.text,
									Err:  value.err,
									Call: call,
									Arg:  arg,
								},
								Consumer: value.consumer,
							})
						}
					}
					walkExpr(arg, state, false)
					walkExpr(call.Fun, state, false)
					for argument, value := range call.Args {
						if argument != index {
							walkExpr(value, state, false)
						}
					}
					return false
				}
			}
			if !standalone {
				return true
			}
			expression, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			switch expression := ast.Unparen(expression).(type) {
			case *ast.BasicLit, *ast.Ident:
			case *ast.CallExpr:
				_, supplied := constants[CallKey(pkg, expression)]
				_, builder := builders[stringBuilderKey(expression.Fun, pkg)]
				if !supplied && !builder {
					return true
				}
			case *ast.SelectorExpr:
				if _, qualified := expression.X.(*ast.Ident); !qualified {
					return true
				}
			case *ast.BinaryExpr:
				if expression.Op != token.ADD {
					return true
				}
			default:
				return true
			}
			descend := false
			for _, value := range sqlFlowChoices(evaluate(expression, pkg, state.values)) {
				normalized := SQLWhitespace.ReplaceAllString(strings.ToLower(value.text), " ")
				if !SQLStart.MatchString(normalized) {
					descend = descend || !value.known
					continue
				}
				dispatches = append(dispatches, SQLDispatch{
					SQLCandidate: SQLCandidate{
						SQL: value.text,
						Err: value.err,
						Arg: expression,
					},
					Consumer: value.consumer,
				})
			}
			return descend
		})
	}

	var statement func(ast.Stmt, sqlFlowState) []sqlFlowState
	var block func([]ast.Stmt, []sqlFlowState) []sqlFlowState
	block = func(statements []ast.Stmt, states []sqlFlowState) []sqlFlowState {
		for _, next := range statements {
			var advanced []sqlFlowState
			for _, state := range states {
				if state.ended {
					continue
				}
				advanced = append(advanced, statement(next, state)...)
			}
			// A bound on unrelated locals must not hide a later fixed execution.
			// Differing values fail closed only if the SQL depends on them.
			states = boundSQLFlowStates(advanced)
		}
		return states
	}
	var applyStatement func(ast.Stmt, sqlFlowState) []sqlFlowState
	statement = func(next ast.Stmt, state sqlFlowState) []sqlFlowState {
		states := []sqlFlowState{state}
		switch next := next.(type) {
		case *ast.AssignStmt:
			for _, expression := range next.Rhs {
				states = evaluator.prepare(expression, pkg, states, true)
			}
		case *ast.ReturnStmt:
			states = evaluator.prepare(next, pkg, states, true)
		case *ast.ExprStmt:
			states = evaluator.prepare(next.X, pkg, states, true)
		case *ast.BlockStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.DeclStmt:
		default:
			states = evaluator.prepare(next, pkg, states, false)
		}
		var advanced []sqlFlowState
		for _, state := range states {
			advanced = append(advanced, applyStatement(next, state)...)
		}
		return dedupFlowStates(advanced)
	}
	applyStatement = func(next ast.Stmt, state sqlFlowState) []sqlFlowState {
		switch next := next.(type) {
		case *ast.BlockStmt:
			before := maps.Clone(state.values)
			states := block(next.List, []sqlFlowState{state})
			return restoreSQLScope(before, states, next.List)
		case *ast.AssignStmt:
			for index, value := range next.Rhs {
				blank := index < len(next.Lhs)
				if blank {
					if ident, ok := next.Lhs[index].(*ast.Ident); !ok || ident.Name != "_" {
						blank = false
					}
				}
				walkExpr(value, state, includeStandalone && blank)
				invalidateSQLAddresses(value, state.values)
			}
			if info != nil {
				tracked := false
				for _, left := range next.Lhs {
					if name, ok := left.(*ast.Ident); ok && name.Name != "_" {
						if isFlowTrackedType(info.TypeOf(left)) {
							tracked = true
						} else {
							delete(state.values, name.Name)
						}
					}
					if field, ok := left.(*ast.SelectorExpr); ok {
						if name, ok := field.X.(*ast.Ident); ok && state.values[name.Name].fields != nil {
							tracked = true
						}
					}
				}
				if !tracked {
					return []sqlFlowState{state}
				}
			}
			expressions := next.Rhs
			if next.Tok == token.ADD_ASSIGN && len(next.Lhs) == 1 && len(next.Rhs) == 1 {
				expressions = []ast.Expr{&ast.BinaryExpr{X: next.Lhs[0], Op: token.ADD, Y: next.Rhs[0]}}
			} else if next.Tok != token.DEFINE && next.Tok != token.ASSIGN {
				for _, left := range next.Lhs {
					if name, ok := left.(*ast.Ident); ok && name.Name != "_" {
						state.values[name.Name] = sqlFlowValue{err: fmt.Errorf("unsupported SQL assignment to %s", name.Name)}
					}
				}
				return []sqlFlowState{state}
			}
			var states []sqlFlowState
			for _, row := range evaluator.expressionList(expressions, pkg, state.values) {
				bound := sqlFlowState{values: maps.Clone(state.values)}
				for index, left := range next.Lhs {
					if field, ok := left.(*ast.SelectorExpr); ok {
						if name, ok := field.X.(*ast.Ident); ok && state.values[name.Name].fields != nil {
							receiver := state.values[name.Name]
							receiver.fields = maps.Clone(receiver.fields)
							value := sqlFlowValue{err: fmt.Errorf("unresolved SQL receiver field %s", types.ExprString(field))}
							if len(row) == len(next.Lhs) && next.Tok == token.ASSIGN {
								value = row[index]
								value.object = nil
							}
							receiver.fields[field.Sel.Name] = value
							bound.values[name.Name] = receiver
						}
						continue
					}
					name, ok := left.(*ast.Ident)
					if !ok || name.Name == "_" {
						continue
					}
					if info != nil && !isFlowTrackedType(info.TypeOf(left)) {
						delete(bound.values, name.Name)
						continue
					}
					value := sqlFlowValue{err: fmt.Errorf("unresolved multi-value SQL assignment to %s", name.Name)}
					if len(row) == len(next.Lhs) {
						value = row[index]
					} else if len(row) == 1 && row[0].err != nil {
						value.err = row[0].err
					}
					if index == 0 && len(next.Rhs) == 1 && forwardedParam != "" {
						if call, ok := ast.Unparen(next.Rhs[0]).(*ast.CallExpr); ok && SQLCallName(call, pkg, info) == "asof.Bind" && len(call.Args) > 0 {
							if arg, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok && state.values[arg.Name].forwarded {
								value.forwarded = true
							}
						}
					}
					value.object = nil
					if info != nil {
						value.object = info.ObjectOf(name)
					}
					bound.values[name.Name] = value
				}
				states = append(states, bound)
			}
			return dedupFlowStates(states)
		case *ast.IfStmt:
			before := maps.Clone(state.values)
			states := []sqlFlowState{state}
			if next.Init != nil {
				states = statement(next.Init, state)
			}
			states = evaluator.prepare(next.Cond, pkg, states, true)
			var branches []sqlFlowState
			for _, state := range states {
				if state.ended {
					continue
				}
				walkExpr(next.Cond, state, false)
				condition := evaluate(next.Cond, pkg, state.values).truth
				if condition >= 0 {
					branch := sqlFlowState{values: maps.Clone(state.values)}
					refineSQLNil(next.Cond, branch.values, true, info)
					branches = append(branches, statement(next.Body, branch)...)
				}
				if condition <= 0 {
					other := sqlFlowState{values: maps.Clone(state.values)}
					refineSQLNil(next.Cond, other.values, false, info)
					if next.Else == nil {
						branches = append(branches, other)
					} else {
						branches = append(branches, statement(next.Else, other)...)
					}
				}
			}
			return restoreSQLScope(before, dedupFlowStates(branches), []ast.Stmt{next.Init})
		case *ast.SwitchStmt:
			before := maps.Clone(state.values)
			states := []sqlFlowState{state}
			if next.Init != nil {
				states = statement(next.Init, state)
			}
			var branches []sqlFlowState
			var fallback []ast.Stmt
			for _, item := range next.Body.List {
				clause := item.(*ast.CaseClause)
				if clause.List == nil {
					fallback = clause.Body
					continue
				}
				var unmatched []sqlFlowState
				for _, state := range states {
					if state.ended {
						continue
					}
					condition := int8(-1)
					for _, choice := range clause.List {
						walkExpr(choice, state, false)
						value := evaluate(choice, pkg, state.values)
						truth := value.truth
						if next.Tag != nil {
							tag := evaluate(next.Tag, pkg, state.values)
							truth = 0
							if tag.known && value.known {
								truth = -1
								if tag.text == value.text {
									truth = 1
								}
							}
						}
						if truth > 0 {
							condition = 1
							break
						}
						if truth == 0 {
							condition = 0
						}
					}
					if condition >= 0 {
						branches = append(branches, statement(&ast.BlockStmt{List: clause.Body}, sqlFlowState{values: maps.Clone(state.values)})...)
					}
					if condition <= 0 {
						unmatched = append(unmatched, state)
					}
				}
				states = unmatched
			}
			if fallback == nil {
				branches = append(branches, states...)
			} else {
				for _, state := range states {
					branches = append(branches, statement(&ast.BlockStmt{List: fallback}, state)...)
				}
			}
			return restoreSQLScope(before, dedupFlowStates(branches), []ast.Stmt{next.Init})
		case *ast.ReturnStmt:
			walkExpr(next, state, includeStandalone)
			if context != nil {
				rows := evaluator.expressionList(next.Results, pkg, state.values)
				if len(next.Results) == 0 {
					row := make([]sqlFlowValue, len(context.results))
					for index, name := range context.results {
						row[index] = state.values[name]
					}
					rows = [][]sqlFlowValue{row}
				}
				for _, row := range rows {
					if len(row) != len(context.results) {
						context.err = fmt.Errorf("unresolved SQL helper return with %d values, want %d", len(row), len(context.results))
					} else {
						context.rows = append(context.rows, row)
						context.states = append(context.states, maps.Clone(state.values))
					}
				}
			} else if collectReturns && len(next.Results) > 0 {
				for _, value := range sqlFlowChoices(evaluate(next.Results[0], pkg, state.values)) {
					returned = append(returned, SQLDispatch{
						SQLCandidate: SQLCandidate{SQL: value.text, Err: value.err},
						Consumer:     value.consumer,
						Truth:        value.truth,
					})
				}
			}
			state.ended = true
		case *ast.ExprStmt, *ast.DeferStmt, *ast.GoStmt:
			walkExpr(next, state, includeStandalone)
			invalidateSQLAddresses(next, state.values)
			if context != nil {
				switch next.(type) {
				case *ast.DeferStmt, *ast.GoStmt:
					context.err = fmt.Errorf("unsupported deferred or concurrent SQL helper effect")
				}
			}
		case *ast.DeclStmt:
			states := []sqlFlowState{state}
			if declaration, ok := next.Decl.(*ast.GenDecl); ok {
				for _, spec := range declaration.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					if len(value.Values) > 0 {
						left := make([]ast.Expr, len(value.Names))
						for index, name := range value.Names {
							left[index] = name
						}
						var bound []sqlFlowState
						for _, state := range states {
							bound = append(bound, statement(&ast.AssignStmt{Lhs: left, Tok: token.DEFINE, Rhs: value.Values}, state)...)
						}
						states = bound
					} else {
						for _, state := range states {
							for _, name := range value.Names {
								if name.Name == "_" {
									continue
								}
								initial := sqlFlowValue{err: fmt.Errorf("unresolved SQL value %s", name.Name)}
								if typ, ok := value.Type.(*ast.Ident); ok {
									switch typ.Name {
									case "string":
										initial = sqlFlowValue{known: true}
									case "bool":
										initial = sqlFlowValue{truth: -1}
									case "int":
										initial = sqlFlowValue{text: "0", known: true, kind: token.INT}
									}
								}
								if info != nil {
									if receiver, ok := queryArgsZero(info.TypeOf(name)); ok {
										initial = receiver
									}
									initial.object = info.ObjectOf(name)
								}
								state.values[name.Name] = initial
							}
						}
					}
				}
			}
			return states
		default:
			if context != nil {
				context.err = fmt.Errorf("unsupported SQL helper control flow %T", next)
			}
			ast.Inspect(next, func(node ast.Node) bool {
				if _, closure := node.(*ast.FuncLit); closure {
					return false
				}
				if assignment, ok := node.(*ast.AssignStmt); ok {
					for _, left := range assignment.Lhs {
						if name, ok := left.(*ast.Ident); ok && name.Name != "_" {
							if info == nil || isFlowTrackedType(info.TypeOf(left)) {
								state.values[name.Name] = sqlFlowValue{err: fmt.Errorf("SQL value %s is modified by unsupported control flow", name.Name)}
							}
						}
						if field, ok := left.(*ast.SelectorExpr); ok {
							if name, ok := field.X.(*ast.Ident); ok && state.values[name.Name].fields != nil {
								value := state.values[name.Name]
								value.err = fmt.Errorf("SQL receiver %s is modified by unsupported control flow", name.Name)
								state.values[name.Name] = value
							}
						}
					}
				}
				return true
			})
			walkExpr(next, state, includeStandalone)
			invalidateSQLAddresses(next, state.values)
		}
		return []sqlFlowState{state}
	}
	initial := sqlFlowState{values: map[string]sqlFlowValue{}}
	if initialValues != nil {
		initial.values = maps.Clone(initialValues)
	}
	if context != nil {
		initial.values = maps.Clone(context.initial)
	}
	if forwardedParam != "" {
		if _, bound := initial.values[forwardedParam]; !bound {
			initial.values[forwardedParam] = sqlFlowValue{forwarded: true}
		}
	}
	if context == nil {
		for name, value := range inputs {
			truth := int8(-1)
			if value {
				truth = 1
			}
			initial.values[name] = sqlFlowValue{truth: truth}
		}
	}
	block(body.List, []sqlFlowState{initial})
	return dispatches, returned
}
