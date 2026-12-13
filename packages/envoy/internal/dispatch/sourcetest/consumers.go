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

type SQLScalarOrigin struct {
	Expression string
	Position   token.Pos
	Producer   string
	Type       string
}

type SQLScalarHole struct {
	Domain        string
	Template      string
	TemplateStart int
	TemplateEnd   int
	Origins       []SQLScalarOrigin
}

type SQLSegment struct {
	Literal string
	Hole    *SQLScalarHole
}

type SQLFamily struct {
	Segments []SQLSegment
}

type sqlIntegerRange struct {
	low, high int64
	origins   []SQLScalarOrigin
}

func sqlValueSegments(value sqlFlowValue) []SQLSegment {
	if value.family != nil {
		return value.family.Segments
	}
	return []SQLSegment{{Literal: value.text}}
}

func sqlFamily(segments []SQLSegment) *SQLFamily {
	family := &SQLFamily{Segments: slices.Clone(segments)}
	offset := 0
	for index, segment := range family.Segments {
		if segment.Hole == nil {
			offset += len(segment.Literal)
			continue
		}
		hole := *segment.Hole
		hole.TemplateStart = offset
		offset += len(hole.Template)
		hole.TemplateEnd = offset
		family.Segments[index].Hole = &hole
	}
	return family
}

func (family *SQLFamily) template() string {
	var text strings.Builder
	for _, segment := range family.Segments {
		if segment.Hole == nil {
			text.WriteString(segment.Literal)
		} else {
			text.WriteString(segment.Hole.Template)
		}
	}
	return text.String()
}

// AnalysisSQL is a parser input, never a replacement for the emitted bytes or raw family.
// The lexer proves every hole's whole domain and complete SET value context before substitution.
func (candidate SQLCandidate) AnalysisSQL() (string, error) {
	if candidate.Err != nil {
		return "", candidate.Err
	}
	if candidate.Family == nil {
		return candidate.SQL, nil
	}
	if candidate.SQL != candidate.Family.template() {
		return "", fmt.Errorf("raw SQL template and scalar provenance disagree")
	}
	var masked strings.Builder
	var markers []string
	var holes []*SQLScalarHole
	for _, segment := range candidate.Family.Segments {
		if segment.Hole == nil {
			masked.WriteString(segment.Literal)
			continue
		}
		hole := segment.Hole
		if len(hole.Origins) == 0 || hole.Domain != "positive-decimal" && hole.Domain != "signed-decimal" {
			return "", fmt.Errorf("unproved SQL scalar domain in %s", candidate.SQL)
		}
		marker := "__sql_family_scalar_" + strconv.Itoa(len(markers)) + "__"
		for _, literal := range candidate.Family.Segments {
			if strings.Contains(literal.Literal, marker) {
				return "", fmt.Errorf("SQL scalar marker collides with literal source")
			}
		}
		markers = append(markers, marker)
		holes = append(holes, hole)
		masked.WriteString(marker)
	}
	if len(holes) == 0 {
		return "", fmt.Errorf("symbolic SQL family has no source-proved holes")
	}
	words, depths, err := sqlWords(masked.String())
	if err != nil {
		return "", fmt.Errorf("cannot lex symbolic SQL template %s: %w", candidate.SQL, err)
	}
	seen := make([]int, len(holes))
	start := 0
	for end := 0; end <= len(words); end++ {
		if end < len(words) && (words[end] != ";" || depths[end] != 0) {
			continue
		}
		statement := words[start:end]
		for index, marker := range markers {
			for slot, word := range statement {
				if !strings.Contains(word, marker) {
					continue
				}
				fixedSet := len(statement) == 5 && slot == 4 && statement[0] == "set" &&
					statement[1] == "local" && statement[2] == "statement_timeout" && statement[3] == "="
				bare := word == marker && holes[index].Domain == "positive-decimal"
				quoted := word == "'"+marker+"ms'" && strings.Contains(masked.String(), "'"+marker+"ms'")
				if !fixedSet || !bare && !quoted {
					return "", fmt.Errorf("SQL scalar is outside a fixed statement_timeout value: %s", candidate.SQL)
				}
				seen[index]++
			}
		}
		start = end + 1
	}
	for _, count := range seen {
		if count != 1 {
			return "", fmt.Errorf("SQL scalar does not occupy one complete value token: %s", candidate.SQL)
		}
	}
	var witness strings.Builder
	for _, segment := range candidate.Family.Segments {
		if segment.Hole == nil {
			witness.WriteString(segment.Literal)
		} else if segment.Hole.Domain == "positive-decimal" {
			witness.WriteByte('1')
		} else {
			witness.WriteString("-1")
		}
	}
	analysis := witness.String()
	if _, err := ParseSQL(analysis); err != nil {
		return "", fmt.Errorf("proved scalar family's analysis input does not parse: %w", err)
	}
	return analysis, nil
}

type sqlFlowValue struct {
	text        string
	consumer    string
	known       bool
	truth       int8
	err         error
	kind        token.Token
	choices     []sqlFlowValue
	tuple       []sqlFlowValue
	forwarded   bool
	object      types.Object
	fields      map[string]sqlFlowValue
	sequence    bool
	length      int
	nilness     int8
	elements    []sqlFlowValue
	entries     map[string]sqlFlowValue
	callable    *StringBuilder
	family      *SQLFamily
	integer     *sqlIntegerRange
	unknownType types.Type
	unknownExpr ast.Expr
	// A bound location is stable when no caller of the binding body writes it after the call.
	stable bool
}

type sqlFlowState struct {
	values  map[string]sqlFlowValue
	ended   bool
	control token.Token
}

type sqlHelperInvocation struct {
	name      string
	body      *ast.BlockStmt
	values    string
	active    string
	locations string
}

type sqlHelperResult struct {
	rows    [][]sqlFlowValue
	err     error
	formals []map[string]sqlFlowValue
}

type sqlStringEvaluator struct {
	constants map[string]string
	builders  map[string]StringBuilder
	inputs    map[string]bool
	info      *types.Info
	active    map[string]bool
	completed map[sqlHelperInvocation]sqlHelperResult
	kept      map[sqlKeptKey]sqlKept
	fresh     map[*ast.FuncDecl]bool
	owned     map[sqlOwnedKey]bool
	// Capturing after preparation would include the target's own escape.
	entry   ast.Node
	entries []sqlFlowState
	// A retained callback's captures are checked against the body that registers it.
	scope *ast.BlockStmt
}

type sqlKeptKey struct {
	declaration *ast.FuncDecl
	index       int
}

type sqlKept struct {
	kept, writes bool
}

type sqlOwnedKey struct {
	at       ast.Node
	variable *types.Var
}

type sqlKeepMode int8

const (
	// A pointer parameter: written only through, never replaced, never copied out.
	sqlKeepFormal sqlKeepMode = iota
	// A local its function returns: built fresh and kept by nothing else the function calls.
	sqlKeepResult
	// A caller's location once the call that binds it has run: only read from then on.
	sqlKeepOwner
)

// sqlLocation is a caller's local record a call can write: its receiver or a pointer argument.
type sqlLocation struct {
	formal, name string
	receiver     bool
	operand      *ast.Ident
	address      *ast.UnaryExpr
}

// sqlEffect is a call whose effects on its locations are interpreted from its declaration and
// copied back to those same locations, each with the return tuple of its own path.
type sqlEffect struct {
	builder   StringBuilder
	key       string
	body      *ast.BlockStmt
	locations []sqlLocation
	operands  map[ast.Expr]bool
	receiver  bool
	missing   ast.Expr
}

type sqlFlowContext struct {
	evaluator *sqlStringEvaluator
	initial   map[string]sqlFlowValue
	results   []string
	rows      [][]sqlFlowValue
	states    []map[string]sqlFlowValue
	err       error
	capture   ast.Node
	callee    *ast.FuncDecl
	bindings  []SQLInputs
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

func unresolvedSQLCallArity(call *ast.CallExpr, info *types.Info, arguments []sqlFlowValue) bool {
	expected := len(call.Args)
	if len(call.Args) == 1 {
		if info != nil {
			if tuple, ok := info.TypeOf(call.Args[0]).(*types.Tuple); ok {
				expected = tuple.Len()
			}
		} else if _, invocation := ast.Unparen(call.Args[0]).(*ast.CallExpr); invocation &&
			len(arguments) == 1 && arguments[0].err != nil {
			return true
		}
	}
	return info != nil && len(arguments) != expected || info == nil && len(arguments) < expected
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
					if value, tracked := e.unknownValue(identifier, object.Type()); tracked {
						return value
					}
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
		if packageValue {
			if value, found := e.packageValue(pkg+"."+identifier.Name, e.infoObject(identifier)); found {
				return value
			}
		}
		if function, ok := e.infoObject(identifier).(*types.Func); ok {
			if builder, found := e.builders[sqlFuncName(function)]; found && builder.mutable == nil {
				return sqlFlowValue{callable: &builder}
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
		// Only an explicitly supplied, producer-proved field gets a consumer identity.
		if key := packageSQLField(node, pkg, values, e.info); key != "" {
			if text, known := e.constants[key]; known {
				return sqlFlowValue{text: text, consumer: key, known: true}
			}
		}
		if e.info != nil && e.info.Selections[node] != nil {
			var choices []sqlFlowValue
			for _, receiver := range sqlFlowChoices(e.evaluate(node.X, pkg, values)) {
				if value, found := receiver.fields[node.Sel.Name]; found {
					value.err = errors.Join(receiver.err, value.err)
					choices = append(choices, value)
				} else if receiver.unknownType != nil && receiver.err == nil {
					if value, tracked := e.unknownValue(node, e.info.TypeOf(node)); tracked {
						choices = append(choices, value)
					} else {
						choices = append(choices, sqlFlowValue{err: fmt.Errorf("unresolved SQL field %s", types.ExprString(node))})
					}
				} else {
					choices = append(choices, sqlFlowValue{err: errors.Join(receiver.err, fmt.Errorf("unresolved SQL field %s", types.ExprString(node)))})
				}
			}
			return sqlFlowChoiceValue(choices)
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
				if value, found := e.packageValue(qualifier.Name+"."+node.Sel.Name, e.infoObject(node.Sel)); found {
					return value
				}
			}
		}
	case *ast.IndexExpr:
		var choices []sqlFlowValue
		for _, collection := range sqlFlowChoices(e.evaluate(node.X, pkg, values)) {
			index := e.evaluate(node.Index, pkg, values)
			if index.known && index.err == nil {
				if value, found := collection.entries[index.text]; found {
					value.err = errors.Join(collection.err, value.err)
					choices = append(choices, value)
					continue
				}
				if index.kind == token.INT {
					number, err := strconv.Atoi(index.text)
					if err == nil && number >= 0 && number < len(collection.elements) {
						value := collection.elements[number]
						value.err = errors.Join(collection.err, value.err)
						choices = append(choices, value)
						continue
					}
				}
			}
			choices = append(choices, sqlFlowValue{err: fmt.Errorf("unresolved SQL index %s", types.ExprString(node))})
		}
		return sqlFlowChoiceValue(choices)
	case *ast.UnaryExpr:
		if node.Op == token.AND {
			if literal, ok := ast.Unparen(node.X).(*ast.CompositeLit); ok {
				value := e.evaluate(literal, pkg, values)
				value.nilness = 1
				return value
			}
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
					if left.family != nil || right.family != nil {
						value.family = sqlFamily(append(slices.Clone(sqlValueSegments(left)), sqlValueSegments(right)...))
					}
					value.forwarded = left.forwarded && right.known && sqlHasNoStatement(right.text) ||
						right.forwarded && left.known && sqlHasNoStatement(left.text)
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
				if value.integer != nil {
					value = e.integerValue(node, "builtin arithmetic "+node.Op.String(), value.integer.low, value.integer.high, value)
				}
				choices = append(choices, value)
				if len(choices) > maxSQLFlowStates {
					return sqlFlowValue{err: fmt.Errorf("exceeded %d SQL expression alternatives", maxSQLFlowStates)}
				}
			}
		}
		return sqlFlowChoiceValue(choices)
	case *ast.FuncLit:
		if values == nil && pureStringBody(node.Body) {
			builder := StringBuilder{pkg: pkg, body: node.Body}
			for _, field := range node.Type.Params.List {
				for _, name := range field.Names {
					builder.parameters = append(builder.parameters, name.Name)
				}
			}
			if node.Type.Results != nil {
				for _, field := range node.Type.Results.List {
					if len(field.Names) == 0 {
						builder.results = append(builder.results, "")
					} else {
						for _, name := range field.Names {
							builder.results = append(builder.results, name.Name)
						}
					}
				}
			}
			return sqlFlowValue{callable: &builder}
		}
	case *ast.CompositeLit:
		if e.info != nil && e.info.TypeOf(node) != nil {
			switch kind := e.info.TypeOf(node).Underlying().(type) {
			case *types.Struct:
				initial := sqlZeroValue(e.info.TypeOf(node))
				for index, element := range node.Elts {
					name := ""
					expression := element
					if field, ok := element.(*ast.KeyValueExpr); ok {
						key, ok := field.Key.(*ast.Ident)
						if !ok {
							return sqlFlowValue{err: fmt.Errorf("unresolved SQL record key %s", types.ExprString(field.Key))}
						}
						name, expression = key.Name, field.Value
					} else if index < kind.NumFields() {
						name = kind.Field(index).Name()
					}
					if name == "" {
						return sqlFlowValue{err: fmt.Errorf("unresolved SQL record field %s", types.ExprString(element))}
					}
					initial.fields[name] = e.evaluate(expression, pkg, values)
				}
				return initial
			case *types.Slice, *types.Array:
				initial := sqlFlowValue{sequence: true, length: len(node.Elts)}
				for _, element := range node.Elts {
					if _, keyed := element.(*ast.KeyValueExpr); keyed {
						return sqlFlowValue{err: fmt.Errorf("unresolved sparse SQL sequence %s", types.ExprString(node))}
					}
					initial.elements = append(initial.elements, e.evaluate(element, pkg, values))
				}
				return initial
			case *types.Map:
				initial := sqlFlowValue{entries: map[string]sqlFlowValue{}}
				for _, element := range node.Elts {
					pair, ok := element.(*ast.KeyValueExpr)
					if !ok {
						return sqlFlowValue{err: fmt.Errorf("unresolved SQL map entry %s", types.ExprString(element))}
					}
					key := e.evaluate(pair.Key, pkg, values)
					if !key.known || key.err != nil {
						return sqlFlowValue{err: fmt.Errorf("unresolved SQL map key %s", types.ExprString(pair.Key))}
					}
					initial.entries[key.text] = e.evaluate(pair.Value, pkg, values)
				}
				return initial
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
				if low, high, proved := sqlIntegerBounds(value); proved {
					return e.integerValue(node, "builtin integer conversion", low, high, value)
				}
			}
		}
		if identifier, ok := node.Fun.(*ast.Ident); ok && e.info != nil {
			if builtin, ok := e.info.Uses[identifier].(*types.Builtin); ok {
				switch builtin.Name() {
				case "make":
					if len(node.Args) >= 2 {
						length := e.evaluate(node.Args[1], pkg, values)
						number, err := strconv.Atoi(length.text)
						if slice, ok := e.info.TypeOf(node).Underlying().(*types.Slice); ok && length.known && length.kind == token.INT && length.err == nil && err == nil && number >= 0 {
							value := sqlFlowValue{sequence: true, length: number}
							if number <= maxSQLFlowStates {
								value.elements = make([]sqlFlowValue, number)
								for index := range value.elements {
									value.elements[index] = sqlZeroValue(slice.Elem())
								}
							}
							return value
						}
					}
				case "min", "max":
					var selected sqlFlowValue
					complete := len(node.Args) > 0
					for index, argument := range node.Args {
						value := e.evaluate(argument, pkg, values)
						number, err := strconv.ParseInt(value.text, 10, 64)
						previous, _ := strconv.ParseInt(selected.text, 10, 64)
						complete = complete && value.known && value.kind == token.INT && value.err == nil && err == nil
						if index == 0 || builtin.Name() == "min" && number < previous || builtin.Name() == "max" && number > previous {
							selected = value
						}
					}
					if complete {
						return selected
					}
					var inputs []sqlFlowValue
					var low, high int64
					proved := len(node.Args) > 0
					for index, argument := range node.Args {
						value := e.evaluate(argument, pkg, values)
						a, b, known := sqlIntegerBounds(value)
						proved = proved && known
						inputs = append(inputs, value)
						if index == 0 {
							low, high = a, b
						} else if builtin.Name() == "max" {
							low, high = max(low, a), max(high, b)
						} else {
							low, high = min(low, a), min(high, b)
						}
					}
					if proved {
						return e.integerValue(node, "builtin "+builtin.Name(), low, high, inputs...)
					}
				case "len":
					if len(node.Args) == 1 {
						sequence := e.evaluate(node.Args[0], pkg, values)
						if sequence.sequence && sequence.err == nil {
							return sqlFlowValue{text: strconv.Itoa(sequence.length), known: true, kind: token.INT}
						}
					}
				case "append":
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
								sequence.elements = append(slices.Clone(sequence.elements), appended.elements...)
							} else {
								sequence.length += len(node.Args) - 1
								for _, argument := range node.Args[1:] {
									sequence.elements = append(slices.Clone(sequence.elements), e.evaluate(argument, pkg, values))
								}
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
			if value, known := e.boundCall(node, key, pkg, arguments, values); known {
				choices = append(choices, value)
				continue
			}
			if key == "strings.Join" && len(arguments) == 2 && arguments[0].sequence && (e.info == nil || e.standardCall(node, "strings", "Join")) {
				parts := make([]string, len(arguments[0].elements))
				value := sqlFlowValue{known: arguments[1].known, err: errors.Join(arguments[0].err, arguments[1].err)}
				if len(parts) != arguments[0].length {
					value.known = false
					value.err = errors.Join(value.err, fmt.Errorf("unresolved SQL sequence elements"))
				}
				for index, item := range arguments[0].elements {
					parts[index] = item.text
					value.known = value.known && item.known
					value.err = errors.Join(value.err, item.err)
				}
				value.text = strings.Join(parts, arguments[1].text)
				choices = append(choices, value)
				continue
			}
			builder, known := e.builders[key]
			if !known && key == "" {
				function := e.evaluate(node.Fun, pkg, values)
				if function.callable != nil {
					builder, known = *function.callable, true
					key = "\x00function:" + strconv.Itoa(int(builder.body.Pos()))
				}
			}
			if known && unresolvedSQLCallArity(node, e.info, arguments) {
				err := fmt.Errorf("unresolved string expression %s", types.ExprString(node))
				if len(arguments) == 1 && arguments[0].err != nil {
					err = arguments[0].err
				}
				choices = append(choices, sqlFlowValue{text: literalsWithin(node), err: err})
				continue
			}
			if known && builder.variadic && len(arguments) >= len(builder.parameters)-1 && !node.Ellipsis.IsValid() {
				start := len(builder.parameters) - 1
				tail := slices.Clone(arguments[start:])
				arguments = append(slices.Clone(arguments[:start]), sqlFlowValue{sequence: true, length: len(tail), elements: tail})
			}
			if known && builder.resolve != nil && len(arguments) == len(builder.parameters) {
				texts := make([]string, len(arguments))
				complete := true
				for index, argument := range arguments {
					complete = complete && argument.known && argument.kind != token.INT && argument.err == nil
					texts[index] = argument.text
				}
				if complete {
					choices = append(choices, sqlFlowValue{known: true, text: builder.resolve(texts...)})
					continue
				}
			}
			if !known || builder.unsupported || builder.mutable != nil || len(arguments) != len(builder.parameters) || e.active[key] {
				if !known && e.info != nil {
					if value, data := e.unknownValue(node, e.info.TypeOf(node)); data && value.unknownType != nil {
						choices = append(choices, value)
						continue
					}
				}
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
				if argument.integer != nil && index < len(node.Args) {
					argument = e.integerValue(node.Args[index], "binding "+key+"."+builder.parameters[index],
						argument.integer.low, argument.integer.high, argument)
				}
				argument.object = nil
				bound[builder.parameters[index]] = argument
			}
			for _, name := range builder.results {
				if name != "" {
					bound[name] = sqlFlowValue{known: true}
				}
			}
			// Recursion refusals depend on the active ancestry, not just the bound values.
			invocation := sqlHelperInvocation{
				name:   key,
				body:   builder.body,
				values: sqlFlowStateKey(sqlFlowState{values: bound}),
				active: strings.Join(slices.Sorted(maps.Keys(e.active)), "\x01"),
			}
			result, cached := e.completed[invocation]
			if !cached {
				context := &sqlFlowContext{evaluator: e, initial: bound, results: builder.results}
				e.active[key] = true
				sqlFlow(builder.body, builder.pkg, e.constants, e.builders, e.inputs, e.info, nil, "", false, false, nil, context)
				delete(e.active, key)
				result = sqlHelperResult{rows: context.rows, err: context.err}
				if e.completed == nil {
					e.completed = make(map[sqlHelperInvocation]sqlHelperResult)
				}
				e.completed[invocation] = result
			}
			if result.err != nil {
				choices = append(choices, sqlFlowValue{err: result.err})
			}
			for _, row := range result.rows {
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

func (e *sqlStringEvaluator) infoObject(identifier *ast.Ident) types.Object {
	if e.info == nil {
		return nil
	}
	return e.info.ObjectOf(identifier)
}

func (e *sqlStringEvaluator) packageValue(key string, object types.Object) (sqlFlowValue, bool) {
	builder, found := e.builders["\x00value:"+key]
	if !found || e.info == nil || object == nil || object.Pos() != builder.declaration.Pos() {
		return sqlFlowValue{}, false
	}
	activeKey := "\x00value:" + key
	if e.active[activeKey] {
		return sqlFlowValue{err: fmt.Errorf("recursive SQL value %s", key)}, true
	}
	e.active[activeKey] = true
	value := e.evaluate(builder.value, builder.pkg, nil)
	delete(e.active, activeKey)
	if builder.valueIndex >= 0 {
		var choices []sqlFlowValue
		for _, row := range sqlFlowChoices(value) {
			if builder.valueIndex < len(row.tuple) {
				choices = append(choices, row.tuple[builder.valueIndex])
			} else {
				choices = append(choices, sqlFlowValue{err: fmt.Errorf("unresolved initializer result %s", key)})
			}
		}
		value = sqlFlowChoiceValue(choices)
	}
	return value, true
}

func sqlZeroValue(t types.Type) sqlFlowValue {
	if t == nil {
		return sqlFlowValue{err: fmt.Errorf("unresolved SQL zero type")}
	}
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "strings" && named.Obj().Name() == "Builder" {
		return sqlFlowValue{fields: map[string]sqlFlowValue{"\x00text": {known: true}}}
	}
	switch kind := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case kind.Info()&types.IsString != 0:
			return sqlFlowValue{known: true}
		case kind.Info()&types.IsBoolean != 0:
			return sqlFlowValue{truth: -1}
		case kind.Info()&types.IsInteger != 0:
			return sqlFlowValue{known: true, text: "0", kind: token.INT}
		}
	case *types.Struct:
		value := sqlFlowValue{fields: make(map[string]sqlFlowValue, kind.NumFields())}
		for index := range kind.NumFields() {
			field := kind.Field(index)
			value.fields[field.Name()] = sqlZeroValue(field.Type())
		}
		return value
	case *types.Slice:
		return sqlFlowValue{sequence: true, nilness: -1}
	case *types.Pointer, *types.Interface, *types.Map, *types.Signature:
		return sqlFlowValue{nilness: -1}
	}
	return sqlFlowValue{err: fmt.Errorf("unresolved SQL zero type %s", t)}
}

func sqlIntegerBounds(value sqlFlowValue) (int64, int64, bool) {
	if value.err != nil || value.kind != token.INT {
		return 0, 0, false
	}
	if value.known {
		number, err := strconv.ParseInt(value.text, 10, 64)
		return number, number, err == nil
	}
	if value.integer != nil {
		return value.integer.low, value.integer.high, true
	}
	return 0, 0, false
}

func (e *sqlStringEvaluator) integerValue(expression ast.Expr, producer string, low, high int64, inputs ...sqlFlowValue) sqlFlowValue {
	value := sqlFlowValue{kind: token.INT, integer: &sqlIntegerRange{low: low, high: high}}
	for _, input := range inputs {
		value.err = errors.Join(value.err, input.err)
		if input.integer != nil {
			value.integer.origins = append(value.integer.origins, input.integer.origins...)
		}
	}
	kind := ""
	if e.info != nil && e.info.TypeOf(expression) != nil {
		kind = types.TypeString(e.info.TypeOf(expression), func(pkg *types.Package) string { return pkg.Path() })
	}
	value.integer.origins = append(value.integer.origins, SQLScalarOrigin{
		Expression: types.ExprString(expression), Position: expression.Pos(), Producer: producer, Type: kind,
	})
	return value
}

func (e *sqlStringEvaluator) unknownValue(expression ast.Expr, kind types.Type) (sqlFlowValue, bool) {
	if kind == nil {
		return sqlFlowValue{}, false
	}
	if basic, ok := kind.Underlying().(*types.Basic); ok && basic.Info()&types.IsInteger != 0 && basic.Info()&types.IsUnsigned == 0 {
		return e.integerValue(expression, "typed input", -1<<63, 1<<63-1), true
	}
	underlying := kind.Underlying()
	if pointer, ok := underlying.(*types.Pointer); ok {
		underlying = pointer.Elem().Underlying()
	}
	if _, record := underlying.(*types.Struct); record {
		return sqlFlowValue{unknownType: kind, unknownExpr: expression}, true
	}
	return sqlFlowValue{}, false
}

func (e *sqlStringEvaluator) standardCall(call *ast.CallExpr, path, name string) bool {
	if e.info == nil {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	function, ok := e.info.ObjectOf(selector.Sel).(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == path && function.Name() == name
}

func sqlRangeBinary(operator token.Token, left, right sqlFlowValue) *sqlIntegerRange {
	a, b, leftOK := sqlIntegerBounds(left)
	c, d, rightOK := sqlIntegerBounds(right)
	if !leftOK || !rightOK {
		return nil
	}
	rangeValue := &sqlIntegerRange{low: 1<<63 - 1, high: -1 << 63}
	rangeValue.origins = append(rangeValue.origins, left.integerOrigins()...)
	rangeValue.origins = append(rangeValue.origins, right.integerOrigins()...)
	for _, pair := range [][2]int64{{a, c}, {a, d}, {b, c}, {b, d}} {
		x, y := pair[0], pair[1]
		var number int64
		var exact bool
		switch operator {
		case token.ADD, token.SUB, token.MUL:
			number, exact = constant.Int64Val(constant.BinaryOp(constant.MakeInt64(x), operator, constant.MakeInt64(y)))
		case token.QUO:
			exact = !(c <= 0 && d >= 0) && !(x == -1<<63 && y == -1)
			if exact {
				number = x / y
			}
		}
		if !exact {
			rangeValue.low, rangeValue.high = -1<<63, 1<<63-1
			return rangeValue
		}
		rangeValue.low, rangeValue.high = min(rangeValue.low, number), max(rangeValue.high, number)
	}
	return rangeValue
}

func (value sqlFlowValue) integerOrigins() []SQLScalarOrigin {
	if value.integer == nil {
		return nil
	}
	return value.integer.origins
}

func (e *sqlStringEvaluator) formattedFamily(call *ast.CallExpr, arguments []sqlFlowValue) (sqlFlowValue, bool) {
	if e.info == nil || !e.standardCall(call, "fmt", "Sprintf") || call.Ellipsis.IsValid() ||
		len(arguments) == 0 || !arguments[0].known || arguments[0].err != nil {
		return sqlFlowValue{}, false
	}
	format := arguments[0].text
	var segments []SQLSegment
	start, argument := 0, 1
	symbolic := false
	for index := 0; index < len(format); index++ {
		if format[index] != '%' {
			continue
		}
		segments = append(segments, SQLSegment{Literal: format[start:index]})
		index++
		if index == len(format) {
			return sqlFlowValue{}, false
		}
		if format[index] == '%' {
			segments = append(segments, SQLSegment{Literal: "%"})
			start = index + 1
			continue
		}
		if format[index] != 'd' || argument >= len(arguments) || argument >= len(call.Args) ||
			!types.Identical(e.info.TypeOf(call.Args[argument]), types.Typ[types.Int64]) {
			return sqlFlowValue{}, false
		}
		value := arguments[argument]
		low, _, proved := sqlIntegerBounds(value)
		if !proved {
			return sqlFlowValue{}, false
		}
		if value.known {
			segments = append(segments, SQLSegment{Literal: value.text})
		} else if value.integer != nil {
			domain := "signed-decimal"
			if low > 0 {
				domain = "positive-decimal"
			}
			origins := append(slices.Clone(value.integer.origins), SQLScalarOrigin{
				Expression: types.ExprString(call), Position: call.Pos(), Producer: "fmt.Sprintf %d", Type: "int64",
			})
			segments = append(segments, SQLSegment{Hole: &SQLScalarHole{Domain: domain, Template: "%d", Origins: origins}})
			symbolic = true
		} else {
			return sqlFlowValue{}, false
		}
		argument++
		start = index + 1
	}
	if !symbolic || argument != len(arguments) {
		return sqlFlowValue{}, false
	}
	segments = append(segments, SQLSegment{Literal: format[start:]})
	family := sqlFamily(segments)
	return sqlFlowValue{text: family.template(), family: family}, true
}

func sqlIntegerBinary(operator token.Token, left, right sqlFlowValue) sqlFlowValue {
	value := sqlFlowValue{kind: token.INT, err: errors.Join(left.err, right.err)}
	if (!left.known || !right.known) && left.err == nil && right.err == nil {
		if interval := sqlRangeBinary(operator, left, right); interval != nil {
			value.integer = interval
			return value
		}
	}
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

func (e *sqlStringEvaluator) boundCall(call *ast.CallExpr, key, pkg string, arguments []sqlFlowValue, locals map[string]sqlFlowValue) (sqlFlowValue, bool) {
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
	if e.info != nil {
		switch key {
		case "strings.Builder.String", "strings.NewReplacer", "strings.Replacer.Replace", "strings.ReplaceAll":
			if !e.standardCall(call, "strings", key[strings.LastIndexByte(key, '.')+1:]) {
				return sqlFlowValue{err: fmt.Errorf("unresolved string producer %s", types.ExprString(call.Fun))}, true
			}
		}
	}
	switch key {
	case "strings.Builder.String":
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && len(arguments) == 0 {
			receiver := e.evaluate(selector.X, pkg, locals)
			if text, found := receiver.fields["\x00text"]; found {
				text.err = errors.Join(receiver.err, text.err)
				return text, true
			}
		}
	case "strings.NewReplacer":
		if len(arguments)%2 == 0 && value.known && value.err == nil {
			return sqlFlowValue{fields: map[string]sqlFlowValue{"\x00replacements": {sequence: true, length: len(arguments), elements: slices.Clone(arguments)}}}, true
		}
	case "strings.Replacer.Replace":
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && len(arguments) == 1 {
			receiver := e.evaluate(selector.X, pkg, locals)
			if pairs, found := receiver.fields["\x00replacements"]; found && receiver.err == nil && len(pairs.elements)%2 == 0 {
				replacements := make([]string, len(pairs.elements))
				for index, pair := range pairs.elements {
					replacements[index] = pair.text
				}
				value.text = strings.NewReplacer(replacements...).Replace(arguments[0].text)
				return value, true
			}
		}
	case "fmt.Errorf":
		if e.standardCall(call, "fmt", "Errorf") {
			return sqlFlowValue{nilness: 1}, true
		}
	case "errors.New":
		if e.standardCall(call, "errors", "New") {
			return sqlFlowValue{nilness: 1}, true
		}
	case "slices.Clone":
		if len(arguments) == 1 && (e.info == nil || e.standardCall(call, "slices", "Clone")) {
			return arguments[0], true
		}
	case "time.Time.Sub", "time.Since", "cmp.Or":
		path, name := "time", "Sub"
		if key == "time.Since" {
			name = "Since"
		} else if key == "cmp.Or" {
			path, name = "cmp", "Or"
		}
		if e.info != nil && e.info.TypeOf(call) != nil {
			kind, integer := e.info.TypeOf(call).Underlying().(*types.Basic)
			if integer && kind.Info()&types.IsInteger != 0 && kind.Info()&types.IsUnsigned == 0 && e.standardCall(call, path, name) {
				return e.integerValue(call, path+"."+name, -1<<63, 1<<63-1, arguments...), true
			}
		}
	case "time.Duration.Milliseconds":
		if e.info != nil && !e.standardCall(call, "time", "Milliseconds") {
			return sqlFlowValue{err: fmt.Errorf("unresolved duration conversion %s", types.ExprString(call.Fun))}, true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && len(arguments) == 0 {
			receiver := e.evaluate(selector.X, pkg, locals)
			if receiver.known && receiver.kind == token.INT && receiver.err == nil {
				number, err := strconv.ParseInt(receiver.text, 10, 64)
				if err == nil {
					return sqlFlowValue{known: true, kind: token.INT, text: strconv.FormatInt(number/1000000, 10)}, true
				}
			}
			if low, high, proved := sqlIntegerBounds(receiver); proved && e.standardCall(call, "time", "Milliseconds") {
				return e.integerValue(call, "time.Duration.Milliseconds", low/1000000, high/1000000, receiver), true
			}
		}
	case "strconv.FormatInt":
		if e.info != nil && !e.standardCall(call, "strconv", "FormatInt") {
			return sqlFlowValue{err: fmt.Errorf("unresolved integer formatter %s", types.ExprString(call.Fun))}, true
		}
		if len(arguments) == 2 && arguments[0].known && arguments[0].kind == token.INT && arguments[1].known && arguments[1].kind == token.INT {
			number, numberErr := strconv.ParseInt(arguments[0].text, 10, 64)
			base, baseErr := strconv.Atoi(arguments[1].text)
			if numberErr == nil && baseErr == nil && base >= 2 && base <= 36 {
				return sqlFlowValue{known: true, text: strconv.FormatInt(number, base)}, true
			}
		}
		if len(arguments) == 2 && arguments[1].known && arguments[1].kind == token.INT && arguments[1].text == "10" &&
			e.standardCall(call, "strconv", "FormatInt") {
			if low, _, proved := sqlIntegerBounds(arguments[0]); proved && arguments[0].integer != nil {
				domain := "signed-decimal"
				if low > 0 {
					domain = "positive-decimal"
				}
				origin := e.integerValue(call, "strconv.FormatInt base 10", low, arguments[0].integer.high, arguments[0])
				template := types.ExprString(call)
				family := sqlFamily([]SQLSegment{{Hole: &SQLScalarHole{Domain: domain, Template: template, Origins: origin.integer.origins}}})
				return sqlFlowValue{text: template, family: family}, true
			}
		}
	case "fmt.Sprintf":
		if e.info != nil && !e.standardCall(call, "fmt", "Sprintf") {
			return sqlFlowValue{err: fmt.Errorf("unresolved formatting producer %s", types.ExprString(call.Fun))}, true
		}
		if e.info != nil {
			for _, argument := range call.Args[1:] {
				if _, builtin := e.info.TypeOf(argument).(*types.Basic); !builtin {
					return sqlFlowValue{err: fmt.Errorf("formatting input %s has an opaque or custom type", types.ExprString(argument))}, true
				}
			}
		}
		if family, proved := e.formattedFamily(call, arguments); proved {
			return family, true
		}
		if len(arguments) > 0 && !value.known {
			return sqlFlowValue{text: arguments[0].text, err: errors.Join(value.err,
				fmt.Errorf("unresolved formatted SQL expression %s", types.ExprString(call)))}, true
		}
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

// sqlFlowBorrowKey marks an address operand whose record a call's effects were carried back to, so
// the statement does not also treat that address as an escape.
func sqlFlowBorrowKey(address *ast.UnaryExpr) string {
	return "\x00borrow:" + strconv.Itoa(int(address.Pos()))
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
	if !ok || function.Pos() != builder.mutable.Name.Pos() {
		return StringBuilder{}, false
	}
	receiver, ok := function.Signature().Recv().Type().(*types.Pointer)
	if !ok {
		return StringBuilder{}, false
	}
	_, record := receiver.Elem().Underlying().(*types.Struct)
	return builder, record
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

// effectCall interprets a call from its own declaration and copies each location's final value
// back to that same location, with the return tuple and parameter assumptions of the same callee
// path: one path's effects never combine with another path's return.
func (e *sqlStringEvaluator) effectCall(call *ast.CallExpr, effect sqlEffect, pkg string, state sqlFlowState) []sqlFlowState {
	fail := func(err error) []sqlFlowState {
		state.values[sqlFlowCallKey(call)] = sqlFlowValue{err: err}
		for _, location := range effect.locations {
			value := state.values[location.name]
			value.err = err
			state.values[location.name] = value
			if location.address != nil {
				state.values[sqlFlowBorrowKey(location.address)] = sqlFlowValue{known: true}
			}
		}
		return []sqlFlowState{state}
	}
	if effect.missing != nil {
		receiver := e.evaluate(effect.missing, pkg, state.values)
		return fail(errors.Join(receiver.err, fmt.Errorf("SQL receiver %s must be an unescaped local record", types.ExprString(effect.missing))))
	}
	var refused error
	formals := make([]string, len(effect.locations))
	for index, location := range effect.locations {
		formals[index] = location.formal
		value := e.evaluate(location.operand, pkg, state.values)
		if value.fields == nil || value.err != nil || e.active[effect.key] {
			var operand ast.Expr = location.operand
			if location.address != nil {
				operand = location.address
			}
			refused = errors.Join(refused, value.err, fmt.Errorf("SQL receiver %s must be an unescaped local record", types.ExprString(operand)))
		}
	}
	if refused != nil {
		return fail(refused)
	}
	builder := effect.builder
	var states []sqlFlowState
	for _, arguments := range e.expressionList(call.Args, pkg, state.values) {
		if unresolvedSQLCallArity(call, e.info, arguments) {
			return fail(fmt.Errorf("unresolved SQL method arguments %s", types.ExprString(call)))
		}
		if builder.variadic && !call.Ellipsis.IsValid() && len(arguments) >= len(builder.parameters)-1 {
			start := len(builder.parameters) - 1
			tail := slices.Clone(arguments[start:])
			arguments = append(slices.Clone(arguments[:start]), sqlFlowValue{sequence: true, length: len(tail), elements: tail})
		}
		if len(arguments) != len(builder.parameters) {
			return fail(fmt.Errorf("unresolved SQL method arguments %s", types.ExprString(call)))
		}
		bound := make(map[string]sqlFlowValue, len(arguments)+len(builder.results)+1)
		for index, argument := range arguments {
			argument.object = nil
			bound[builder.parameters[index]] = argument
		}
		if selector, method := ast.Unparen(call.Fun).(*ast.SelectorExpr); method && builder.receiver != "" && !effect.receiver {
			receiver := e.evaluate(selector.X, pkg, state.values)
			receiver.object = nil
			bound[builder.receiver] = receiver
		}
		for _, location := range effect.locations {
			value := e.evaluate(location.operand, pkg, state.values)
			value.object = nil
			bound[location.formal] = value
		}
		for _, name := range builder.results {
			if name != "" && builder.mutable == nil {
				bound[name] = sqlFlowValue{known: true}
			}
		}
		// A transfer is keyed apart from a rows-only helper result, which carries no locations.
		invocation := sqlHelperInvocation{
			name:      effect.key,
			body:      effect.body,
			values:    sqlFlowStateKey(sqlFlowState{values: bound}),
			active:    strings.Join(slices.Sorted(maps.Keys(e.active)), "\x01"),
			locations: strings.Join(formals, "\x01"),
		}
		result, cached := e.completed[invocation]
		if !cached {
			context := &sqlFlowContext{evaluator: e, initial: bound, results: builder.results}
			e.active[effect.key] = true
			sqlFlow(effect.body, builder.pkg, e.constants, e.builders, e.inputs, e.info, nil, "", false, false, nil, context)
			delete(e.active, effect.key)
			result = sqlHelperResult{rows: context.rows, err: context.err}
			for _, after := range context.states {
				final := make(map[string]sqlFlowValue, len(formals)+len(builder.parameters))
				for _, name := range append(slices.Clone(formals), builder.parameters...) {
					final[name] = after[name]
				}
				result.formals = append(result.formals, final)
			}
			if e.completed == nil {
				e.completed = make(map[sqlHelperInvocation]sqlHelperResult)
			}
			e.completed[invocation] = result
		}
		if result.err != nil || len(result.rows) == 0 {
			return fail(errors.Join(result.err, fmt.Errorf("unresolved SQL method return %s", types.ExprString(call))))
		}
		for index, row := range result.rows {
			if builder.mutable != nil && len(row) > 1 {
				return fail(fmt.Errorf("unresolved multi-value SQL method %s", types.ExprString(call)))
			}
			next := sqlFlowState{values: maps.Clone(state.values)}
			var receiverErr error
			for _, location := range effect.locations {
				value := result.formals[index][location.formal]
				prior := state.values[location.name]
				value.object, value.stable = prior.object, prior.stable
				next.values[location.name] = value
				if location.address != nil {
					next.values[sqlFlowBorrowKey(location.address)] = sqlFlowValue{known: true}
				}
				if location.receiver {
					receiverErr = value.err
				}
			}
			returned := sqlFlowValue{}
			if len(row) == 1 {
				returned = row[0]
				returned.err = errors.Join(returned.err, receiverErr)
			} else if len(row) > 1 {
				returned = sqlFlowValue{tuple: row}
			}
			next.values[sqlFlowCallKey(call)] = returned
			for argument, parameter := range builder.parameters {
				if argument >= len(call.Args) {
					break
				}
				identifier, ok := ast.Unparen(call.Args[argument]).(*ast.Ident)
				assumption := result.formals[index][parameter].nilness
				if ok && assumption != 0 && unchangedSQLParameter(effect.body, parameter) {
					assumed := next.values[identifier.Name]
					assumed.nilness = assumption
					next.values[identifier.Name] = assumed
				}
			}
			states = append(states, next)
		}
	}
	return dedupFlowStates(states)
}

// sqlEffectPlan names the local records a call can write whose effects its declaration can carry
// back: a mutable builder's receiver, or a receiver or pointer argument the callee keeps.
func (e *sqlStringEvaluator) sqlEffectPlan(call *ast.CallExpr, mutable StringBuilder, supported bool, states []sqlFlowState) (sqlEffect, bool) {
	if supported {
		selector := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		effect := sqlEffect{builder: mutable, key: SQLCallName(call, "", e.info), body: mutable.body}
		name, direct := ast.Unparen(selector.X).(*ast.Ident)
		if !direct {
			effect.missing = selector.X
			return effect, true
		}
		effect.locations = []sqlLocation{{formal: mutable.receiver, name: name.Name, receiver: true, operand: name}}
		effect.receiver = true
		return effect, true
	}
	builder, key, found := e.sqlDeclaration(call)
	if !found || builder.unsupported || builder.mutable != nil {
		return sqlEffect{}, false
	}
	if signature, ok := e.info.TypeOf(call.Fun).(*types.Signature); !ok || signature.Params().Len() != len(builder.parameters) {
		return sqlEffect{}, false
	}
	held := func(expression ast.Expr) (*ast.Ident, bool) {
		identifier, ok := expression.(*ast.Ident)
		if !ok {
			return nil, false
		}
		for _, state := range states {
			if value := state.values[identifier.Name]; value.fields != nil || value.err != nil {
				return identifier, true
			}
		}
		return nil, false
	}
	effect := sqlEffect{builder: builder, key: key, body: builder.function.Body, operands: map[ast.Expr]bool{}}
	if selector, method := ast.Unparen(call.Fun).(*ast.SelectorExpr); method && builder.receiver != "" {
		receiver := ast.Unparen(selector.X)
		selection := e.info.Selections[selector]
		if name, local := held(receiver); local && selection != nil && selection.Kind() == types.MethodVal &&
			sqlRecordType(e.info.TypeOf(receiver)) && sqlPointerReceiver(selection) {
			kept, writes := e.sqlFormalKept(call, -1)
			if !kept {
				return sqlEffect{}, false
			}
			if writes || len(builder.results) == 0 {
				effect.locations = append(effect.locations, sqlLocation{formal: builder.receiver, name: name.Name, receiver: true, operand: name})
				effect.receiver = true
			}
		}
	}
	fixed := len(builder.parameters)
	if builder.variadic {
		fixed--
	}
	for index, argument := range call.Args {
		if index >= fixed {
			break
		}
		operand := ast.Unparen(argument)
		address, addressed := operand.(*ast.UnaryExpr)
		if addressed {
			if address.Op != token.AND {
				continue
			}
			operand = ast.Unparen(address.X)
		}
		name, local := held(operand)
		kind := e.info.TypeOf(argument)
		if !local || kind == nil {
			continue
		}
		if _, pointer := kind.Underlying().(*types.Pointer); !pointer || !sqlRecordType(kind) {
			continue
		}
		if kept, _ := e.sqlFormalKept(call, index); !kept {
			return sqlEffect{}, false
		}
		effect.locations = append(effect.locations, sqlLocation{formal: builder.parameters[index], name: name.Name, operand: name, address: address})
		effect.operands[argument] = true
	}
	if len(effect.locations) == 0 {
		return sqlEffect{}, false
	}
	// Two formals over one location would each copy back their own view of it.
	for _, location := range effect.locations {
		object, uses := e.info.ObjectOf(location.operand), 0
		ast.Inspect(call, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && e.info.Uses[identifier] == object {
				uses++
			}
			return true
		})
		if uses != 1 {
			return sqlEffect{}, false
		}
	}
	return effect, true
}

func (e *sqlStringEvaluator) prepare(node ast.Node, pkg string, states []sqlFlowState, mutable bool) []sqlFlowState {
	if node == nil {
		return states
	}
	invalidate := func(identifier *ast.Ident, reason string) {
		for _, state := range states {
			value := state.values[identifier.Name]
			affectsRecord := reason != "escapes by alias" || e.info != nil && queryArgsType(e.info.TypeOf(identifier))
			if affectsRecord && value.fields != nil && (value.object == nil || e.info != nil && e.info.ObjectOf(identifier) == value.object) {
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
		if SQLCallName(node, pkg, e.info) == "strings.Builder.String" {
			return states
		}
		if SQLCallName(node, pkg, e.info) == "strings.Builder.WriteString" && len(node.Args) == 1 {
			selector, selected := node.Fun.(*ast.SelectorExpr)
			if selected {
				if name, direct := selector.X.(*ast.Ident); direct {
					var advanced []sqlFlowState
					for _, state := range states {
						for _, argument := range sqlFlowChoices(e.evaluate(node.Args[0], pkg, state.values)) {
							next := sqlFlowState{values: maps.Clone(state.values)}
							receiver := state.values[name.Name]
							receiver.fields = maps.Clone(receiver.fields)
							prior, found := receiver.fields["\x00text"]
							value := sqlFlowValue{
								text: prior.text + argument.text, known: found && prior.known && argument.known,
								err: errors.Join(receiver.err, prior.err, argument.err),
							}
							if !mutable {
								value.err = errors.Join(value.err, fmt.Errorf("SQL builder is modified by unsupported control flow"))
							}
							if receiver.fields == nil {
								receiver.fields = map[string]sqlFlowValue{}
							}
							receiver.fields["\x00text"] = value
							next.values[name.Name] = receiver
							advanced = append(advanced, next)
						}
					}
					return boundSQLFlowStates(advanced)
				}
			}
		}
		selector, method := ast.Unparen(node.Fun).(*ast.SelectorExpr)
		var receiver *ast.Ident
		if method {
			receiver, _ = ast.Unparen(selector.X).(*ast.Ident)
		}
		builder, supported := e.mutableBuilder(node, pkg)
		pureMethod := method && e.builders[SQLCallName(node, pkg, e.info)].body != nil && !supported
		tracked := supported
		if receiver != nil {
			for _, state := range states {
				if state.values[receiver.Name].fields != nil && e.info != nil {
					if selection := e.info.Selections[selector]; selection != nil {
						if signature, ok := selection.Obj().Type().(*types.Signature); ok && signature.Recv() != nil {
							_, pointer := signature.Recv().Type().(*types.Pointer)
							tracked = tracked || pointer && !pureMethod
						}
					}
				}
			}
		}
		effect, routed := e.sqlEffectPlan(node, builder, supported, states)
		routed = routed && (supported || !tracked || effect.receiver)
		if !routed {
			effect = sqlEffect{}
		}
		// The target's own escape belongs to the continuation, not its entry.
		if e.entry == node || e.entry != nil && (e.consumesEntry(node, states) || e.retainsEntry(node, states)) {
			e.entries = append(e.entries, e.prepareEntry(node, pkg, states, mutable, !tracked && !pureMethod && receiver == nil, effect.operands)...)
		}
		// An address keeps its proved transfer only for the call that just carried it back.
		for _, argument := range node.Args {
			if address, ok := ast.Unparen(argument).(*ast.UnaryExpr); ok && address.Op == token.AND {
				for _, state := range states {
					delete(state.values, sqlFlowBorrowKey(address))
				}
			}
		}
		if !tracked && !pureMethod && !effect.receiver {
			states = e.prepare(node.Fun, pkg, states, mutable)
		}
		for _, argument := range node.Args {
			if !effect.operands[argument] {
				states = e.prepare(argument, pkg, states, mutable)
			}
		}
		if routed || tracked {
			var next []sqlFlowState
			for _, state := range states {
				if routed && mutable {
					next = append(next, e.effectCall(node, effect, pkg, state)...)
				} else {
					err := fmt.Errorf("unresolved SQL receiver call %s", types.ExprString(node))
					state.values[sqlFlowCallKey(node)] = sqlFlowValue{err: err}
					if receiver != nil && !routed {
						value := state.values[receiver.Name]
						value.err = err
						state.values[receiver.Name] = value
					}
					for _, location := range effect.locations {
						value := state.values[location.name]
						value.err = err
						state.values[location.name] = value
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

// A callback its consumer invokes once, directly, before returning reads the state its call
// entered with; a callback the consumer can keep needs retainsEntry's proof instead.
func (e *sqlStringEvaluator) consumesEntry(call *ast.CallExpr, states []sqlFlowState) bool {
	closure, ok := e.entry.(*ast.FuncLit)
	if !ok || e.info == nil || call.Ellipsis.IsValid() {
		return false
	}
	index := slices.IndexFunc(call.Args, func(argument ast.Expr) bool { return ast.Unparen(argument) == closure })
	if index < 0 {
		return false
	}
	for position := -1; position < len(call.Args); position++ {
		operand := call.Fun
		if position >= 0 {
			operand = call.Args[position]
		}
		reaches := false
		if position != index {
			ast.Inspect(operand, func(node ast.Node) bool {
				if identifier, ok := node.(*ast.Ident); ok {
					for _, state := range states {
						value := state.values[identifier.Name]
						reaches = reaches || value.fields != nil || value.sequence || value.entries != nil
					}
				}
				return !reaches
			})
		}
		if reaches {
			return false
		}
	}
	builder, _, found := e.sqlDeclaration(call)
	if !found {
		return false
	}
	declaration := builder.function
	parameter := sqlParameter(declaration, index, e.info)
	if parameter == nil {
		return false
	}
	uses, invoked, jumps := 0, false, false
	ast.PreorderStack(declaration.Body, nil, func(node ast.Node, stack []ast.Node) bool {
		if branch, ok := node.(*ast.BranchStmt); ok && branch.Tok == token.GOTO {
			jumps = true
		}
		identifier, ok := node.(*ast.Ident)
		if !ok || e.info.Uses[identifier] != parameter {
			return true
		}
		uses++
		invocation, direct := stack[len(stack)-1].(*ast.CallExpr)
		invoked = direct && invocation.Fun == identifier
		for _, ancestor := range stack {
			switch ancestor.(type) {
			case *ast.FuncLit, *ast.ForStmt, *ast.RangeStmt, *ast.DeferStmt, *ast.GoStmt:
				invoked = false
			}
		}
		return true
	})
	return uses == 1 && invoked && !jumps
}

func (e *sqlStringEvaluator) prepareEntry(call *ast.CallExpr, pkg string, states []sqlFlowState, mutable, function bool, operands map[ast.Expr]bool) []sqlFlowState {
	entry := make([]sqlFlowState, len(states))
	for index, state := range states {
		entry[index] = sqlFlowState{values: maps.Clone(state.values), ended: state.ended, control: state.control}
	}
	if function {
		entry = e.prepare(call.Fun, pkg, entry, mutable)
	}
	for _, argument := range call.Args {
		if ast.Unparen(argument) != e.entry && !operands[argument] {
			entry = e.prepare(argument, pkg, entry, mutable)
		}
	}
	return entry
}

// sqlDeclaration is the declaration a call reaches, including one that returns nothing, provided it
// is the callee itself rather than a same-named function of another package.
func (e *sqlStringEvaluator) sqlDeclaration(call *ast.CallExpr) (StringBuilder, string, bool) {
	if e.info == nil {
		return StringBuilder{}, "", false
	}
	key := SQLCallName(call, "", e.info)
	builder, found := e.builders[key]
	if !found || builder.function == nil {
		builder, found = e.builders[sqlDeclarationKey(key)]
	}
	if key == "" || !found || builder.function == nil || builder.function.Body == nil {
		return StringBuilder{}, "", false
	}
	var callee types.Object
	switch function := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		callee = e.info.Uses[function]
	case *ast.SelectorExpr:
		if selection := e.info.Selections[function]; selection == nil {
			callee = e.info.Uses[function.Sel]
		} else if selection.Kind() == types.MethodVal {
			callee = selection.Obj()
		}
	}
	if callee == nil || e.info.Defs[builder.function.Name] != callee {
		return StringBuilder{}, "", false
	}
	return builder, key, true
}

// sqlParameter is the declared variable of a non-variadic parameter, or of the receiver at -1.
func sqlParameter(declaration *ast.FuncDecl, index int, info *types.Info) *types.Var {
	if index < 0 {
		if declaration.Recv == nil || len(declaration.Recv.List) != 1 || len(declaration.Recv.List[0].Names) != 1 {
			return nil
		}
		variable, _ := info.Defs[declaration.Recv.List[0].Names[0]].(*types.Var)
		return variable
	}
	position := 0
	for _, field := range declaration.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return nil
		}
		if len(field.Names) == 0 {
			position++
			continue
		}
		for _, name := range field.Names {
			if position == index {
				variable, _ := info.Defs[name].(*types.Var)
				return variable
			}
			position++
		}
	}
	return nil
}

func sqlRecordType(kind types.Type) bool {
	if kind == nil {
		return false
	}
	if pointer, ok := kind.Underlying().(*types.Pointer); ok {
		kind = pointer.Elem()
	}
	_, record := kind.Underlying().(*types.Struct)
	return record
}

func sqlPointerReceiver(selection *types.Selection) bool {
	if selection == nil {
		return false
	}
	signature, ok := selection.Obj().Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return false
	}
	_, pointer := signature.Recv().Type().(*types.Pointer)
	return pointer
}

func sqlBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	identifier, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	builtin, ok := info.Uses[identifier].(*types.Builtin)
	return ok && builtin.Name() == name
}

// sqlSharesReference reports whether a copy of a value of kind shares memory the flow follows. An
// interface's dynamic value never resolves to SQL text, so a slice of interfaces, such as bound
// arguments, shares nothing the flow reads as SQL.
func sqlSharesReference(kind types.Type) bool {
	if kind == nil {
		return true
	}
	if _, generic := kind.(*types.TypeParam); generic {
		return true
	}
	switch kind := kind.Underlying().(type) {
	case *types.Basic:
		return kind.Kind() == types.UnsafePointer
	case *types.Interface:
		return false
	case *types.Slice:
		_, opaque := kind.Elem().Underlying().(*types.Interface)
		return !opaque
	case *types.Array:
		return sqlSharesReference(kind.Elem())
	case *types.Struct:
		for index := range kind.NumFields() {
			if sqlSharesReference(kind.Field(index).Type()) {
				return true
			}
		}
		return false
	case *types.Tuple:
		for index := range kind.Len() {
			if sqlSharesReference(kind.At(index).Type()) {
				return true
			}
		}
		return false
	}
	return true
}

// sqlFormalKept reports whether a call's declaration keeps the parameter at index (the receiver at
// -1), and whether it can write it. A recursive declaration is not kept.
func (e *sqlStringEvaluator) sqlFormalKept(call *ast.CallExpr, index int) (bool, bool) {
	builder, _, found := e.sqlDeclaration(call)
	if !found || builder.unsupported {
		return false, false
	}
	key := sqlKeptKey{declaration: builder.function, index: index}
	if proof, done := e.kept[key]; done {
		return proof.kept, proof.writes
	}
	if e.kept == nil {
		e.kept = map[sqlKeptKey]sqlKept{}
	}
	e.kept[key] = sqlKept{}
	proof := sqlKept{}
	if variable := sqlParameter(builder.function, index, e.info); variable != nil {
		proof.kept, proof.writes = e.sqlLocationKept(builder.function.Body, variable, sqlKeepFormal, nil, nil)
	}
	e.kept[key] = proof
	return proof.kept, proof.writes
}

// sqlLocationKept reports whether every use of variable in body keeps the memory it holds where the
// flow follows it: read, written in a form the flow applies, or lent to a call that keeps its own
// parameter the same way; writes reports a use that can change it. As an owner, a use that can run
// once at has run may only read, and at may name the variable once, as the operand it binds.
func (e *sqlStringEvaluator) sqlLocationKept(body *ast.BlockStmt, variable *types.Var, mode sqlKeepMode, at, skip ast.Node) (kept, writes bool) {
	kept = true
	registered := false
	_, pointer := variable.Type().Underlying().(*types.Pointer)
	ast.PreorderStack(body, nil, func(node ast.Node, stack []ast.Node) bool {
		if !kept || node == skip {
			return false
		}
		if branch, ok := node.(*ast.BranchStmt); ok && branch.Tok == token.GOTO {
			kept = false
			return false
		}
		identifier, ok := node.(*ast.Ident)
		if !ok || e.info.ObjectOf(identifier) != variable {
			return true
		}
		later := false
		for _, ancestor := range stack {
			switch ancestor.(type) {
			case *ast.FuncLit, *ast.DeferStmt, *ast.GoStmt:
				later = true
			case *ast.ForStmt, *ast.RangeStmt:
				later = later || at != nil && ancestor.Pos() <= at.Pos() && at.End() <= ancestor.End()
			}
		}
		switch {
		case mode == sqlKeepOwner && at.Pos() <= identifier.Pos() && identifier.End() <= at.End():
			kept = !registered && skip == nil && sqlRegistration(identifier, stack, at)
			registered = true
		case mode != sqlKeepOwner && later:
			kept = false
		case e.sqlReadOnly(identifier, stack):
		case mode == sqlKeepOwner && (later || identifier.Pos() >= at.End()):
			kept = false
		default:
			kept = e.sqlKeptWrite(identifier, stack, variable, mode == sqlKeepResult, mode == sqlKeepFormal || pointer)
			writes = writes || kept
		}
		return false
	})
	return kept, writes
}

// sqlRegistration reports whether identifier is the operand at binds: its receiver, or a direct
// argument taken by address or not.
func sqlRegistration(identifier *ast.Ident, stack []ast.Node, at ast.Node) bool {
	call, ok := at.(*ast.CallExpr)
	if !ok || len(stack) == 0 {
		return false
	}
	switch parent := stack[len(stack)-1].(type) {
	case *ast.SelectorExpr:
		return parent.X == ast.Expr(identifier) && ast.Unparen(call.Fun) == ast.Expr(parent)
	case *ast.UnaryExpr:
		return parent.Op == token.AND && len(stack) > 1 && stack[len(stack)-2] == at && slices.Contains(call.Args, ast.Expr(parent))
	case *ast.CallExpr:
		return parent == call && slices.Contains(call.Args, ast.Expr(identifier))
	}
	return false
}

// sqlKeptWrite reports whether a use that is not a read is a write the flow applies to the variable
// itself from memory nothing else holds, or a loan to a call that keeps its parameter. fixed refuses
// replacing the variable, which for a pointer would leave the caller's location behind.
func (e *sqlStringEvaluator) sqlKeptWrite(identifier *ast.Ident, stack []ast.Node, variable *types.Var, returned, fixed bool) bool {
	parent := stack[len(stack)-1]
	if e.info.Defs[identifier] != nil {
		switch parent := parent.(type) {
		case *ast.ValueSpec:
			position := slices.Index(parent.Names, identifier)
			switch {
			case len(parent.Values) == 0:
				return true
			case len(parent.Values) == len(parent.Names):
				return e.sqlFresh(parent.Values[position], nil)
			case len(parent.Values) == 1:
				return e.sqlFresh(parent.Values[0], nil)
			}
		case *ast.AssignStmt:
			return e.sqlAssignedFresh(parent, identifier)
		case *ast.RangeStmt:
			return !sqlSharesReference(variable.Type())
		}
		return false
	}
	var grandparent ast.Node
	if len(stack) > 1 {
		grandparent = stack[len(stack)-2]
	}
	switch parent := parent.(type) {
	case *ast.AssignStmt:
		return !fixed && e.sqlAssignedFresh(parent, identifier)
	case *ast.ReturnStmt:
		return returned
	case *ast.SelectorExpr:
		if parent.X != ast.Expr(identifier) {
			return false
		}
		selection := e.info.Selections[parent]
		if selection != nil && selection.Kind() == types.FieldVal {
			assign, ok := grandparent.(*ast.AssignStmt)
			return ok && e.sqlAssignedFresh(assign, parent)
		}
		call, ok := grandparent.(*ast.CallExpr)
		if !ok || ast.Unparen(call.Fun) != ast.Expr(parent) {
			return false
		}
		kept, writes := e.sqlFormalKept(call, -1)
		return kept && (!writes || sqlPointerReceiver(selection))
	case *ast.IndexExpr:
		assign, ok := grandparent.(*ast.AssignStmt)
		return parent.X == ast.Expr(identifier) && ok && e.sqlAssignedFresh(assign, parent)
	case *ast.UnaryExpr:
		call, ok := grandparent.(*ast.CallExpr)
		return parent.Op == token.AND && ok && e.sqlArgumentKept(call, parent)
	case *ast.CallExpr:
		return e.sqlArgumentKept(parent, identifier)
	}
	return false
}

// sqlArgumentKept reports whether a call keeps the parameter an argument binds. A copy it receives
// must also stay unwritten, since its slices still share the caller's backing.
func (e *sqlStringEvaluator) sqlArgumentKept(call *ast.CallExpr, argument ast.Expr) bool {
	index := slices.Index(call.Args, argument)
	kind := e.info.TypeOf(argument)
	if index < 0 || kind == nil {
		return false
	}
	kept, writes := e.sqlFormalKept(call, index)
	_, pointer := kind.Underlying().(*types.Pointer)
	return kept && (pointer || !writes)
}

func (e *sqlStringEvaluator) sqlAssignedFresh(assign *ast.AssignStmt, target ast.Expr) bool {
	position := slices.Index(assign.Lhs, target)
	if position < 0 {
		return false
	}
	switch assign.Tok {
	case token.DEFINE, token.ASSIGN, token.ADD_ASSIGN:
	default:
		return false
	}
	if len(assign.Rhs) == len(assign.Lhs) {
		return e.sqlFresh(assign.Rhs[position], target)
	}
	return len(assign.Rhs) == 1 && e.sqlFresh(assign.Rhs[0], nil)
}

// sqlReadOnly reports whether one use of a variable only reads it: it writes nothing, takes no
// address, calls nothing that can write through it and copies out no memory it shares.
func (e *sqlStringEvaluator) sqlReadOnly(identifier *ast.Ident, stack []ast.Node) bool {
	var child ast.Expr = identifier
	index := len(stack) - 1
climb:
	for ; index >= 0; index-- {
		switch parent := stack[index].(type) {
		case *ast.ParenExpr:
		case *ast.StarExpr:
			if parent.X != child {
				break climb
			}
		case *ast.SelectorExpr:
			selection := e.info.Selections[parent]
			if parent.X != child || selection == nil || selection.Kind() != types.FieldVal {
				break climb
			}
		case *ast.IndexExpr:
			if parent.X != child {
				break climb
			}
		default:
			break climb
		}
		child = stack[index].(ast.Expr)
	}
	if index < 0 {
		return false
	}
	copied := !sqlSharesReference(e.info.TypeOf(child))
	switch parent := stack[index].(type) {
	case *ast.AssignStmt:
		return copied && !slices.Contains(parent.Lhs, child)
	case *ast.SelectorExpr:
		selection := e.info.Selections[parent]
		return copied && parent.X == child && selection != nil && selection.Kind() == types.MethodVal && !sqlPointerReceiver(selection)
	case *ast.CallExpr:
		if parent.Fun == child {
			return false
		}
		if name, ok := ast.Unparen(parent.Fun).(*ast.Ident); ok {
			if builtin, ok := e.info.Uses[name].(*types.Builtin); ok {
				switch builtin.Name() {
				case "len", "cap":
					return true
				case "min", "max":
					return copied
				case "append":
					return parent.Args[0] == child && index > 0 && sqlOwnAppend(stack[index-1], parent)
				}
				return false
			}
		}
		if parent.Ellipsis.IsValid() && parent.Args[len(parent.Args)-1] == child {
			kind := e.info.TypeOf(child)
			if kind == nil {
				return false
			}
			sequence, ok := kind.Underlying().(*types.Slice)
			return ok && !sqlSharesReference(sequence.Elem())
		}
		return copied
	case *ast.RangeStmt:
		if parent.X != child {
			return false
		}
		for _, bound := range []ast.Expr{parent.Key, parent.Value} {
			if name, named := bound.(*ast.Ident); bound == nil || named && name.Name == "_" {
				continue
			}
			if sqlSharesReference(e.info.TypeOf(bound)) {
				return false
			}
		}
		return true
	case *ast.BinaryExpr, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.ForStmt, *ast.ExprStmt:
		return true
	case *ast.UnaryExpr:
		return parent.Op != token.AND && parent.Op != token.ARROW
	case *ast.ReturnStmt, *ast.ValueSpec, *ast.CompositeLit, *ast.IndexExpr:
		return copied
	case *ast.KeyValueExpr:
		return parent.Key == child || copied
	}
	return false
}

// sqlOwnAppend reports whether node assigns call, an append, back to the slice it extends.
func sqlOwnAppend(node ast.Node, call *ast.CallExpr) bool {
	assign, ok := node.(*ast.AssignStmt)
	if !ok || len(assign.Lhs) != len(assign.Rhs) || len(call.Args) == 0 {
		return false
	}
	position := slices.Index(assign.Rhs, ast.Expr(call))
	return position >= 0 && types.ExprString(assign.Lhs[position]) == types.ExprString(call.Args[0])
}

// sqlFresh reports whether expression makes memory nothing else holds, so a record built from it
// shares no slice, map or pointer with another variable. target is the location it is assigned to,
// whose own slice an append may extend.
func (e *sqlStringEvaluator) sqlFresh(expression, target ast.Expr) bool {
	expression = ast.Unparen(expression)
	if !sqlSharesReference(e.info.TypeOf(expression)) {
		return true
	}
	switch node := expression.(type) {
	case *ast.Ident:
		return e.info.ObjectOf(node) == types.Universe.Lookup("nil")
	case *ast.CompositeLit:
		for _, element := range node.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if !e.sqlFresh(element, nil) {
				return false
			}
		}
		return true
	case *ast.UnaryExpr:
		literal, ok := ast.Unparen(node.X).(*ast.CompositeLit)
		return node.Op == token.AND && ok && e.sqlFresh(literal, nil)
	case *ast.CallExpr:
		if e.info.Types[node.Fun].IsType() {
			return len(node.Args) == 1 && e.sqlFresh(node.Args[0], nil)
		}
		if sqlBuiltin(e.info, node, "make") || sqlBuiltin(e.info, node, "new") {
			return true
		}
		if !sqlBuiltin(e.info, node, "append") {
			return e.sqlFreshResults(node)
		}
		if len(node.Args) == 0 || (target == nil || types.ExprString(node.Args[0]) != types.ExprString(target)) && !e.sqlFresh(node.Args[0], nil) {
			return false
		}
		for position, element := range node.Args[1:] {
			if node.Ellipsis.IsValid() && position == len(node.Args)-2 {
				kind := e.info.TypeOf(element)
				if kind == nil {
					return false
				}
				sequence, ok := kind.Underlying().(*types.Slice)
				if !ok || sqlSharesReference(sequence.Elem()) {
					return false
				}
				continue
			}
			if !e.sqlFresh(element, nil) {
				return false
			}
		}
		return true
	}
	return false
}

// sqlFreshResults reports whether every value a source-known callee returns is fresh: a fresh
// expression, or a local whose memory nothing else the callee calls or keeps can reach.
func (e *sqlStringEvaluator) sqlFreshResults(call *ast.CallExpr) bool {
	builder, _, found := e.sqlDeclaration(call)
	if !found || builder.unsupported {
		return false
	}
	declaration := builder.function
	if fresh, done := e.fresh[declaration]; done {
		return fresh
	}
	if e.fresh == nil {
		e.fresh = map[*ast.FuncDecl]bool{}
	}
	e.fresh[declaration] = false
	body := declaration.Body
	var named []*types.Var
	if results := declaration.Type.Results; results != nil {
		for _, field := range results.List {
			for _, name := range field.Names {
				if variable, ok := e.info.Defs[name].(*types.Var); ok {
					named = append(named, variable)
				}
			}
		}
	}
	owned := func(variable *types.Var) bool {
		if !sqlSharesReference(variable.Type()) {
			return true
		}
		if !slices.Contains(named, variable) && (variable.Pos() < body.Lbrace || variable.Pos() >= body.Rbrace) {
			return false
		}
		kept, _ := e.sqlLocationKept(body, variable, sqlKeepResult, nil, nil)
		return kept
	}
	fresh := true
	ast.Inspect(body, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure || !fresh {
			return false
		}
		returned, ok := node.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		if len(returned.Results) == 0 {
			for _, variable := range named {
				fresh = fresh && owned(variable)
			}
		}
		for _, result := range returned.Results {
			if identifier, ok := ast.Unparen(result).(*ast.Ident); ok {
				if variable, ok := e.info.Uses[identifier].(*types.Var); ok {
					fresh = fresh && owned(variable)
					continue
				}
			}
			fresh = fresh && e.sqlFresh(result, nil)
		}
		return false
	})
	e.fresh[declaration] = fresh
	return fresh
}

// A retained callback can run after its registering call returns, so its entry snapshot needs every
// later write to what it captures ruled out: by the callback itself, by the rest of the registering
// body, and by the callers that bound a captured parameter (stable). Registration is not execution:
// the snapshot is what the callback reads whenever it runs, if it runs at all.
func (e *sqlStringEvaluator) retainsEntry(call *ast.CallExpr, states []sqlFlowState) bool {
	closure, ok := e.entry.(*ast.FuncLit)
	if !ok || e.info == nil || e.scope == nil || call.Ellipsis.IsValid() {
		return false
	}
	index := slices.IndexFunc(call.Args, func(argument ast.Expr) bool { return ast.Unparen(argument) == closure })
	if index < 0 {
		return false
	}
	if _, consumed := e.sqlCallbackConsumer(call, index, map[*ast.FuncDecl]bool{}); !consumed {
		return false
	}
	captured := map[*types.Var]bool{}
	read := true
	ast.PreorderStack(closure.Body, nil, func(node ast.Node, stack []ast.Node) bool {
		identifier, ok := node.(*ast.Ident)
		if !read || !ok {
			return read
		}
		variable, ok := e.info.Uses[identifier].(*types.Var)
		if !ok || variable.IsField() || variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope() ||
			closure.Pos() <= variable.Pos() && variable.Pos() < closure.End() {
			return true
		}
		captured[variable] = true
		read = e.sqlReadOnly(identifier, stack)
		return read
	})
	if !read {
		return false
	}
	body := e.scope
	for variable := range captured {
		_, pointer := variable.Type().Underlying().(*types.Pointer)
		local := body.Lbrace <= variable.Pos() && variable.Pos() < body.Rbrace
		parameter := variable.Pos() < body.Lbrace && variable.Parent() != nil && variable.Parent().End() == body.End()
		if local && pointer || !local && !parameter {
			return false
		}
		if parameter && sqlSharesReference(variable.Type()) {
			for _, state := range states {
				if value := state.values[variable.Name()]; !value.stable || value.object != variable {
					return false
				}
			}
		}
		if kept, _ := e.sqlLocationKept(body, variable, sqlKeepOwner, call, closure); !kept {
			return false
		}
	}
	return true
}

// sqlCallbackConsumer reports whether a call's source-known callee only invokes the callback,
// forwards it to another such consumer, or stores it in a typed field or package variable.
// retained says some path stores it to run later or never, which makes no execution claim.
func (e *sqlStringEvaluator) sqlCallbackConsumer(call *ast.CallExpr, index int, active map[*ast.FuncDecl]bool) (retained, consumed bool) {
	builder, _, found := e.sqlDeclaration(call)
	if !found || index < 0 || active[builder.function] || call.Ellipsis.IsValid() {
		return false, false
	}
	parameter := sqlParameter(builder.function, index, e.info)
	if parameter == nil {
		return false, false
	}
	active[builder.function] = true
	defer delete(active, builder.function)
	consumed = true
	ast.PreorderStack(builder.function.Body, nil, func(node ast.Node, stack []ast.Node) bool {
		if !consumed {
			return false
		}
		if branch, ok := node.(*ast.BranchStmt); ok && branch.Tok == token.GOTO {
			consumed = false
			return false
		}
		identifier, ok := node.(*ast.Ident)
		if !ok || e.info.Uses[identifier] != parameter {
			return true
		}
		for _, ancestor := range stack {
			switch ancestor.(type) {
			case *ast.FuncLit, *ast.DeferStmt, *ast.GoStmt:
				consumed = false
				return false
			}
		}
		switch parent := stack[len(stack)-1].(type) {
		case *ast.CallExpr:
			switch {
			case parent.Fun == ast.Expr(identifier):
			case sqlBuiltin(e.info, parent, "append"):
				stored := len(stack) > 1 && parent.Args[0] != ast.Expr(identifier) && !parent.Ellipsis.IsValid() &&
					sqlOwnAppend(stack[len(stack)-2], parent) && e.sqlStore(parent.Args[0])
				retained, consumed = retained || stored, stored
			default:
				forwardRetained, forwarded := e.sqlCallbackConsumer(parent, slices.Index(parent.Args, ast.Expr(identifier)), active)
				retained, consumed = retained || forwardRetained, forwarded
			}
		case *ast.AssignStmt:
			position := slices.Index(parent.Rhs, ast.Expr(identifier))
			stored := parent.Tok == token.ASSIGN && len(parent.Lhs) == len(parent.Rhs) && position >= 0 && e.sqlStore(parent.Lhs[position])
			retained, consumed = retained || stored, stored
		default:
			consumed = false
		}
		return false
	})
	return retained, consumed
}

// sqlStore reports whether a callback stored in expression stays where source code names it: a
// field of a typed record or a package variable.
func (e *sqlStringEvaluator) sqlStore(expression ast.Expr) bool {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.SelectorExpr:
		if selection := e.info.Selections[expression]; selection != nil {
			return selection.Kind() == types.FieldVal
		}
		variable, ok := e.info.Uses[expression.Sel].(*types.Var)
		return ok && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
	case *ast.Ident:
		variable, ok := e.info.Uses[expression].(*types.Var)
		return ok && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
	}
	return false
}

// sqlBound marks a value a call binds stable when nothing that can run after the call, in this body
// or in the callers that bound it here, can change the memory it shares. A local record passed by
// address binds as that record.
func (e *sqlStringEvaluator) sqlBound(body *ast.BlockStmt, call *ast.CallExpr, operand ast.Expr, value sqlFlowValue, pkg string, values map[string]sqlFlowValue) sqlFlowValue {
	expression := ast.Unparen(operand)
	if address, ok := expression.(*ast.UnaryExpr); ok && address.Op == token.AND {
		if identifier, ok := ast.Unparen(address.X).(*ast.Ident); ok {
			if record := e.evaluate(identifier, pkg, values); record.fields != nil {
				value, expression = record, identifier
			}
		}
	}
	incoming := value.stable
	value.stable = false
	if !sqlSharesReference(e.info.TypeOf(expression)) {
		return value
	}
	identifier, ok := expression.(*ast.Ident)
	if !ok {
		value.stable = e.sqlFresh(expression, nil)
		return value
	}
	variable, ok := e.info.ObjectOf(identifier).(*types.Var)
	if !ok {
		return value
	}
	_, pointer := variable.Type().Underlying().(*types.Pointer)
	local := body.Lbrace <= variable.Pos() && variable.Pos() < body.Rbrace
	parameter := variable.Pos() < body.Lbrace && variable.Parent() != nil && variable.Parent().End() == body.End()
	if !(local && !pointer || parameter && incoming) {
		return value
	}
	key := sqlOwnedKey{at: call, variable: variable}
	stable, done := e.owned[key]
	if !done {
		stable, _ = e.sqlLocationKept(body, variable, sqlKeepOwner, call, nil)
		if e.owned == nil {
			e.owned = map[sqlOwnedKey]bool{}
		}
		e.owned[key] = stable
	}
	value.stable = stable
	return value
}

func isFlowTrackedType(t types.Type) bool {
	if t == nil {
		return true
	}
	switch kind := t.Underlying().(type) {
	case *types.Basic:
		return kind.Info()&(types.IsString|types.IsBoolean|types.IsInteger) != 0
	case *types.Struct, *types.Slice, *types.Array, *types.Map, *types.Pointer:
		return true
	case *types.Interface:
		return types.Implements(t, types.Universe.Lookup("error").Type().Underlying().(*types.Interface))
	}
	return false
}

func sqlHasNoStatement(text string) bool {
	tree, err := ParseSQL(text)
	return err == nil && len(tree.Stmts) == 0
}

func sqlForwardedObject(expression ast.Expr, info *types.Info) types.Object {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		return info.ObjectOf(expression)
	case *ast.BinaryExpr:
		if expression.Op == token.ADD {
			for _, pair := range [][2]ast.Expr{{expression.X, expression.Y}, {expression.Y, expression.X}} {
				if value := info.Types[pair[1]].Value; value != nil && value.Kind() == constant.String && sqlHasNoStatement(constant.StringVal(value)) {
					if object := sqlForwardedObject(pair[0], info); object != nil {
						return object
					}
				}
			}
		}
	}
	return nil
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
		factory   bool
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
			factory := false
			for result := range object.Signature().Results().Len() {
				_, callback := object.Signature().Results().At(result).Type().Underlying().(*types.Signature)
				factory = factory || callback
			}
			functions = append(functions, candidate{name: key, body: fn.Body, params: params, paramName: paramName, bound: bound, closures: closures, factory: factory})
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
				target := sqlForwardedObject(call.Args[index], info)
				if target == nil {
					return true
				}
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
				if fn.factory {
					forwarders["\x00factory:"+fn.name] = found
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

// Bound data must not impersonate a neighboring field or collection element.
// Nested values share one writer so framing does not allocate intermediate keys.
func sqlFlowStateKey(state sqlFlowState) string {
	var key sqlFlowKeyWriter
	key.WriteByte('S')
	key.flag(state.ended)
	key.number(int64(state.control))
	key.values(state.values)
	return key.String()
}

type sqlFlowKeyWriter struct {
	strings.Builder
	digits [20]byte
}

func (key *sqlFlowKeyWriter) flag(value bool) {
	if value {
		key.WriteByte(1)
	} else {
		key.WriteByte(0)
	}
}

func (key *sqlFlowKeyWriter) number(value int64) {
	key.Write(strconv.AppendInt(key.digits[:0], value, 10))
	key.WriteByte(':')
}

func (key *sqlFlowKeyWriter) text(value string) {
	key.number(int64(len(value)))
	key.WriteString(value)
}

func (key *sqlFlowKeyWriter) values(values map[string]sqlFlowValue) {
	key.WriteByte('M')
	key.flag(values != nil)
	key.number(int64(len(values)))
	if len(values) < 2 {
		for name, value := range values {
			key.text(name)
			key.value(&value)
		}
		return
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		value := values[name]
		key.text(name)
		key.value(&value)
	}
}

func (key *sqlFlowKeyWriter) list(values []sqlFlowValue) {
	key.WriteByte('L')
	key.flag(values != nil)
	key.number(int64(len(values)))
	for index := range values {
		key.value(&values[index])
	}
}

func (key *sqlFlowKeyWriter) origins(origins []SQLScalarOrigin) {
	key.WriteByte('O')
	key.flag(origins != nil)
	key.number(int64(len(origins)))
	for index := range origins {
		origin := &origins[index]
		key.text(origin.Expression)
		key.number(int64(origin.Position))
		key.text(origin.Producer)
		key.text(origin.Type)
	}
}

func (key *sqlFlowKeyWriter) value(value *sqlFlowValue) {
	key.WriteByte('V')
	key.flag(value.known)
	key.number(int64(value.truth))
	key.number(int64(value.kind))
	key.number(int64(value.nilness))
	key.flag(value.object != nil)
	if value.object != nil {
		key.number(int64(value.object.Pos()))
		key.text(value.object.Name())
	}
	key.flag(value.sequence)
	if value.sequence {
		key.number(int64(value.length))
	}
	key.values(value.fields)
	key.values(value.entries)
	key.flag(value.unknownType != nil)
	if value.unknownType != nil {
		key.text(types.TypeString(value.unknownType, func(pkg *types.Package) string { return pkg.Path() }))
		key.number(int64(value.unknownExpr.Pos()))
		key.text(types.ExprString(value.unknownExpr))
	}
	key.flag(value.integer != nil)
	if value.integer != nil {
		key.number(value.integer.low)
		key.number(value.integer.high)
		key.origins(value.integer.origins)
	}
	key.flag(value.family != nil)
	if value.family != nil {
		key.flag(value.family.Segments != nil)
		key.number(int64(len(value.family.Segments)))
		for index := range value.family.Segments {
			segment := &value.family.Segments[index]
			key.text(segment.Literal)
			key.flag(segment.Hole != nil)
			if segment.Hole != nil {
				key.text(segment.Hole.Domain)
				key.text(segment.Hole.Template)
				key.number(int64(segment.Hole.TemplateStart))
				key.number(int64(segment.Hole.TemplateEnd))
				key.origins(segment.Hole.Origins)
			}
		}
	}
	key.list(value.elements)
	key.flag(value.callable != nil)
	if value.callable != nil {
		key.number(int64(value.callable.body.Pos()))
	}
	key.flag(value.forwarded)
	key.flag(value.stable)
	key.list(value.choices)
	key.list(value.tuple)
	key.text(value.consumer)
	key.text(value.text)
	key.flag(value.err != nil)
	if value.err != nil {
		key.text(value.err.Error())
	}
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

// SQLInputs retains one caller's correlated values, including fields and bound-argument counts.
// Its contents can only come from the same source-flow reader as the executable statement.
type SQLInputs struct {
	values map[string]sqlFlowValue
}

// SQLCallInputsWithFlow binds a call's actual arguments at its sending point, not every string
// mentioned by its caller. Unknown data remains unknown when a callee reads it as SQL.
func SQLCallInputsWithFlow(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, info *types.Info, call *ast.CallExpr, callee *ast.FuncDecl, initial ...any) []SQLInputs {
	return sqlInputsWithFlow(body, pkg, constants, builders, info, call, callee, initial...)
}

// SQLCapturedInputsWithFlow keeps a closure's captured SQL attached to the state that creates it.
func SQLCapturedInputsWithFlow(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, info *types.Info, closure *ast.FuncLit, initial ...any) []SQLInputs {
	return sqlInputsWithFlow(body, pkg, constants, builders, info, closure, nil, initial...)
}

func sqlInputsWithFlow(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, info *types.Info, target ast.Node, callee *ast.FuncDecl, initial ...any) []SQLInputs {
	if len(initial) == 0 {
		initial = []any{nil}
	}
	var bindings []SQLInputs
	seenInitial, seenBindings := map[string]bool{}, map[string]bool{}
	appendBinding := func(binding SQLInputs) {
		key := sqlFlowStateKey(sqlFlowState{values: binding.values})
		if !seenBindings[key] {
			seenBindings[key] = true
			bindings = append(bindings, binding)
		}
	}
	for _, input := range initial {
		values, err := initialSQLValues(body, info, input)
		if err != nil {
			appendBinding(SQLInputs{values: map[string]sqlFlowValue{"\x00error": {err: err}}})
			continue
		}
		// Equivalent tuples otherwise multiply at every caller and closure capture edge.
		key := sqlFlowStateKey(sqlFlowState{values: values})
		if seenInitial[key] {
			continue
		}
		seenInitial[key] = true
		evaluator := &sqlStringEvaluator{constants: constants, builders: builders, info: info, active: map[string]bool{}}
		context := &sqlFlowContext{evaluator: evaluator, initial: values, capture: target, callee: callee}
		sqlFlow(body, pkg, constants, builders, nil, info, nil, "", false, false, nil, context)
		for _, binding := range context.bindings {
			appendBinding(binding)
		}
	}
	return bindings
}

func initialSQLValues(body *ast.BlockStmt, info *types.Info, input any) (map[string]sqlFlowValue, error) {
	if input == nil {
		return nil, nil
	}
	if bound, ok := input.(SQLInputs); ok {
		return maps.Clone(bound.values), nil
	}
	initial, ok := input.(map[string]string)
	if !ok {
		return nil, fmt.Errorf("unsupported initial SQL inputs %T", input)
	}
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
func SQLCandidatesWithFlow(body *ast.BlockStmt, pkg string, constants map[string]string, builders map[string]StringBuilder, info *types.Info, forwarders map[string]int, forwardedParam string, initial ...any) []SQLCandidate {
	if len(initial) == 0 {
		initial = []any{nil}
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
		familyKey := sqlFlowStateKey(sqlFlowState{values: map[string]sqlFlowValue{"": {family: dispatch.Family}}})
		key := fmt.Sprintf("%d\x00%s\x00%s\x00%s", callPos, dispatch.SQL, errText, familyKey)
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
			if _, borrowed := values[sqlFlowBorrowKey(address)]; borrowed {
				return true
			}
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

	bind := func(values map[string]sqlFlowValue) {
		if context.callee == nil {
			context.bindings = append(context.bindings, SQLInputs{values: values})
			return
		}
		call := context.capture.(*ast.CallExpr)
		var parameters []*ast.Ident
		variadic := false
		if params := context.callee.Type.Params; params != nil {
			for index, field := range params.List {
				if _, ellipsis := field.Type.(*ast.Ellipsis); ellipsis && index == len(params.List)-1 {
					variadic = true
				}
				if len(field.Names) == 0 {
					parameters = append(parameters, nil)
					continue
				}
				parameters = append(parameters, field.Names...)
			}
		}
		spread := false
		if info != nil && len(call.Args) == 1 {
			_, spread = info.TypeOf(call.Args[0]).(*types.Tuple)
		}
		for _, arguments := range evaluator.expressionList(call.Args, pkg, values) {
			bound := make(map[string]sqlFlowValue, len(parameters)+1)
			arity := unresolvedSQLCallArity(call, info, arguments)
			if arity {
				arityErr := fmt.Errorf("unresolved caller SQL argument arity")
				if len(arguments) == 1 && arguments[0].err != nil {
					arityErr = arguments[0].err
				}
				arguments = make([]sqlFlowValue, len(parameters))
				for index := range arguments {
					arguments[index].err = arityErr
				}
			} else if variadic && len(parameters) > 0 && !call.Ellipsis.IsValid() && len(arguments) >= len(parameters)-1 {
				start := len(parameters) - 1
				tail := slices.Clone(arguments[start:])
				arguments = append(slices.Clone(arguments[:start]), sqlFlowValue{sequence: true, length: len(tail), elements: tail})
			}
			for index, parameter := range parameters {
				if parameter == nil || parameter.Name == "_" {
					continue
				}
				value := sqlFlowValue{err: fmt.Errorf("missing caller SQL argument %s", parameter.Name)}
				if index < len(arguments) {
					value = arguments[index]
				}
				if info != nil && !arity && !spread && index < len(call.Args) && (!variadic || index < len(parameters)-1) {
					value = evaluator.sqlBound(body, call, call.Args[index], value, pkg, values)
				}
				if info != nil {
					value.object = info.Defs[parameter]
				}
				bound[parameter.Name] = value
			}
			if receiver := context.callee.Recv; receiver != nil && len(receiver.List) == 1 && len(receiver.List[0].Names) == 1 {
				if method, ok := call.Fun.(*ast.SelectorExpr); ok {
					value := evaluate(method.X, pkg, values)
					if info != nil {
						value = evaluator.sqlBound(body, call, method.X, value, pkg, values)
					}
					name := receiver.List[0].Names[0]
					if info != nil {
						value.object = info.Defs[name]
					}
					bound[name.Name] = value
				}
			}
			context.bindings = append(context.bindings, SQLInputs{values: bound})
		}
	}
	// A second binding would read the continuation, including the target's own escape.
	entered := false

	var walkExpr func(ast.Node, sqlFlowState, bool)
	walkExpr = func(node ast.Node, state sqlFlowState, standalone bool) {
		if context != nil && context.capture == nil {
			return
		}
		if context != nil {
			ast.Inspect(node, func(node ast.Node) bool {
				if node == context.capture {
					if entered {
						return false
					}
					if context.callee == nil {
						bind(maps.Clone(state.values))
					} else {
						bind(state.values)
					}
					return false
				}
				_, closure := node.(*ast.FuncLit)
				return !closure
			})
			return
		}
		ast.Inspect(node, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if index := dispatchIndex(call); index >= 0 {
					arg := call.Args[index]
					value := evaluate(arg, pkg, state.values)
					factoryIndex, factory := forwarders["\x00factory:"+SQLCallName(call, pkg, info)]
					executorIndex, executor := forwarders[SQLCallName(call, pkg, info)]
					native := sqlArgument(call, info) == index ||
						info != nil && executor && executorIndex == index && sqlDatabaseResults(info.TypeOf(call.Fun))
					forwarded := value.forwarded && (native || factory && factoryIndex == index)
					if !forwarded {
						for _, value := range sqlFlowChoices(evaluate(arg, pkg, state.values)) {
							if !value.known && value.family == nil && value.err == nil {
								value.err = fmt.Errorf("unresolved executable SQL argument %s", types.ExprString(arg))
							}
							dispatches = append(dispatches, SQLDispatch{
								SQLCandidate: SQLCandidate{
									SQL:    value.text,
									Err:    value.err,
									Call:   call,
									Arg:    arg,
									Family: value.family,
								},
								Consumer: value.consumer,
							})
							if candidate := &dispatches[len(dispatches)-1].SQLCandidate; candidate.Err == nil && candidate.Family != nil {
								_, candidate.Err = candidate.AnalysisSQL()
							}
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
						SQL:    value.text,
						Err:    value.err,
						Arg:    expression,
						Family: value.family,
					},
					Consumer: value.consumer,
				})
			}
			return descend
		})
	}

	prepareStatement := func(node ast.Node, states []sqlFlowState) ([]sqlFlowState, bool) {
		if context == nil || context.capture == nil {
			return evaluator.prepare(node, pkg, states, true), false
		}
		evaluator.entry, evaluator.entries, evaluator.scope = context.capture, nil, body
		states = evaluator.prepare(node, pkg, states, true)
		entries := evaluator.entries
		evaluator.entry, evaluator.entries, evaluator.scope = nil, nil, nil
		for _, entry := range entries {
			bind(entry.values)
		}
		return states, len(entries) > 0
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
				if state.control != token.ILLEGAL {
					advanced = append(advanced, state)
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
		bound := false
		switch next := next.(type) {
		case *ast.AssignStmt:
			for _, expression := range next.Rhs {
				var reached bool
				states, reached = prepareStatement(expression, states)
				bound = bound || reached
			}
		case *ast.ReturnStmt:
			states, bound = prepareStatement(next, states)
		case *ast.ExprStmt:
			states, bound = prepareStatement(next.X, states)
		case *ast.BlockStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.DeclStmt, *ast.RangeStmt:
		default:
			states = evaluator.prepare(next, pkg, states, false)
		}
		var advanced []sqlFlowState
		entered = bound
		for _, state := range states {
			advanced = append(advanced, applyStatement(next, state)...)
		}
		entered = false
		return dedupFlowStates(advanced)
	}
	unsupported := func(next ast.Stmt, state sqlFlowState) []sqlFlowState {
		prepared := evaluator.prepare(next, pkg, []sqlFlowState{state}, false)
		if len(prepared) > 0 {
			state = prepared[0]
		}
		ast.Inspect(next, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			if _, returned := node.(*ast.ReturnStmt); returned && context != nil && context.capture == nil {
				context.err = fmt.Errorf("SQL helper returns inside unsupported control flow %T", next)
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
		return []sqlFlowState{state}
	}
	applyStatement = func(next ast.Stmt, state sqlFlowState) []sqlFlowState {
		switch next := next.(type) {
		case *ast.RangeStmt:
			sequence := evaluate(next.X, pkg, state.values)
			if !sequence.sequence || sequence.err != nil || len(sequence.elements) != sequence.length {
				return unsupported(next, state)
			}
			before := maps.Clone(state.values)
			states := []sqlFlowState{state}
			var complete []sqlFlowState
			for index, element := range sequence.elements {
				var advanced []sqlFlowState
				for _, state := range states {
					if state.ended {
						continue
					}
					bound := sqlFlowState{values: maps.Clone(state.values)}
					for position, expression := range []ast.Expr{next.Key, next.Value} {
						name, ok := expression.(*ast.Ident)
						if !ok || name.Name == "_" {
							continue
						}
						value := element
						if position == 0 {
							value = sqlFlowValue{known: true, kind: token.INT, text: strconv.Itoa(index)}
						}
						value.object = nil
						if info != nil {
							value.object = info.ObjectOf(name)
						}
						bound.values[name.Name] = value
					}
					for _, result := range statement(next.Body, bound) {
						switch result.control {
						case token.BREAK:
							result.control = token.ILLEGAL
							complete = append(complete, result)
						case token.CONTINUE:
							result.control = token.ILLEGAL
							advanced = append(advanced, result)
						default:
							advanced = append(advanced, result)
						}
					}
				}
				states = boundSQLFlowStates(advanced)
			}
			states = append(states, complete...)
			if next.Tok == token.DEFINE {
				for _, state := range states {
					for _, expression := range []ast.Expr{next.Key, next.Value} {
						if name, ok := expression.(*ast.Ident); ok && name.Name != "_" {
							if prior, present := before[name.Name]; present {
								state.values[name.Name] = prior
							} else {
								delete(state.values, name.Name)
							}
						}
					}
				}
			}
			return states
		case *ast.BranchStmt:
			if next.Label != nil || next.Tok != token.BREAK && next.Tok != token.CONTINUE {
				return unsupported(next, state)
			}
			state.control = next.Tok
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
					if item, ok := left.(*ast.IndexExpr); ok {
						if name, ok := item.X.(*ast.Ident); ok && state.values[name.Name].sequence {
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
			rows := evaluator.expressionList(expressions, pkg, state.values)
			if len(next.Lhs) == 2 && len(next.Rhs) == 1 && info != nil {
				if index, ok := ast.Unparen(next.Rhs[0]).(*ast.IndexExpr); ok {
					if _, mapped := info.TypeOf(index.X).Underlying().(*types.Map); mapped {
						collection, key := evaluate(index.X, pkg, state.values), evaluate(index.Index, pkg, state.values)
						if collection.entries != nil && collection.err == nil && key.known && key.err == nil {
							value, present := collection.entries[key.text]
							held := int8(1)
							if !present {
								value, held = sqlZeroValue(info.TypeOf(index)), -1
							}
							rows = [][]sqlFlowValue{{value, {truth: held}}}
						}
					}
				}
			}
			for _, row := range rows {
				bound := sqlFlowState{values: maps.Clone(state.values)}
				for index, left := range next.Lhs {
					if item, ok := left.(*ast.IndexExpr); ok {
						if name, ok := item.X.(*ast.Ident); ok {
							sequence := state.values[name.Name]
							position := evaluate(item.Index, pkg, state.values)
							number, err := strconv.Atoi(position.text)
							if sequence.sequence && len(sequence.elements) == sequence.length && position.known && position.kind == token.INT &&
								position.err == nil && err == nil && number >= 0 && number < len(sequence.elements) && len(row) == len(next.Lhs) {
								sequence.elements = slices.Clone(sequence.elements)
								sequence.elements[number] = row[index]
							} else {
								sequence.err = fmt.Errorf("unresolved SQL sequence assignment %s", types.ExprString(item))
							}
							bound.values[name.Name] = sequence
						}
						continue
					}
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
			states, bound := prepareStatement(next.Cond, states)
			var branches []sqlFlowState
			for _, state := range states {
				if state.ended {
					continue
				}
				entered = bound
				walkExpr(next.Cond, state, false)
				entered = false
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
			if context != nil && context.capture == nil {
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
						SQLCandidate: SQLCandidate{SQL: value.text, Err: value.err, Family: value.family},
						Consumer:     value.consumer,
						Truth:        value.truth,
					})
				}
			}
			state.ended = true
		case *ast.ExprStmt, *ast.DeferStmt, *ast.GoStmt:
			walkExpr(next, state, includeStandalone)
			invalidateSQLAddresses(next, state.values)
			if context != nil && context.capture == nil {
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
									initial = sqlZeroValue(info.TypeOf(name))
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
			return unsupported(next, state)
		}
		return []sqlFlowState{state}
	}
	initial := sqlFlowState{values: maps.Clone(initialValues)}
	if context != nil {
		initial.values = maps.Clone(context.initial)
	}
	if initial.values == nil {
		initial.values = make(map[string]sqlFlowValue)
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
	states := block(body.List, []sqlFlowState{initial})
	if context != nil && context.capture == nil && len(context.results) == 0 {
		for _, state := range states {
			if !state.ended {
				context.rows = append(context.rows, nil)
				context.states = append(context.states, maps.Clone(state.values))
			}
		}
	}
	return dispatches, returned
}
