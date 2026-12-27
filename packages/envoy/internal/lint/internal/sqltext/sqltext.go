package sqltext

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:       "sqltext",
	Doc:        "folds the text of each string expression of a package of the module for the code rules that read SQL; it holds no rule and reports nothing",
	Run:        run,
	FactTypes:  []analysis.Fact{new(varText)},
	ResultType: reflect.TypeFor[*Result](),
}

type varText struct {
	Text string
}

func (*varText) AFact() {}

func (f *varText) String() string { return strconv.Quote(f.Text) }

type Result struct {
	Files    []File
	fold     *folder
	builders sync.Once
	sources  *textSources
}

type File struct {
	Syntax     *ast.File
	Name       string
	Test       bool
	statements func() []Statement
}

func (f File) Statements() []Statement {
	return f.statements()
}

type Statement struct {
	Expr     ast.Expr
	Function string
	Value    string
	Text     string
}

func (r *Result) Text(expression ast.Expr) (text string, ok bool) {
	return r.fold.text(expression)
}

// BuiltText follows local bindings and actual return values of functions in the package. Its text
// joins every alternative the expression may hold with semicolons, so it is an aggregate to search,
// not necessarily one executable query. As in Text, a concatenation drops a part known only at run
// time: a parameter, a field, or the result of a method or of another package. Unlike Text, it
// answers false beside the text where that part may hold the statement's verb: where it comes
// first, and anywhere in a statement that starts with "with". Cyclic, escaped or unsupported own
// bindings leave the aggregate unread. Exhausted step, alternative and byte budgets discard the
// aggregate and stop expansion.
func (r *Result) BuiltText(expression ast.Expr) (string, bool) {
	r.builders.Do(func() { r.sources = r.fold.textSources(r.Files) })
	evaluation := &textEvaluation{sources: r.sources, active: map[types.Object]bool{}, work: maxTextWork, bytes: maxTextBytes}
	value := evaluation.text(expression, nil)
	if value.unknown || !evaluation.retain(value.size+2*len(value.texts)) {
		return "", false
	}
	mayHideVerb := value.headless || value.gapped && slices.ContainsFunc(value.texts, withClause.MatchString)
	return strings.Join(value.texts, "; "), !mayHideVerb
}

func (r *Result) In(node ast.Node) []Statement {
	return r.fold.statementsIn(node, "", "")
}

var whitespace = regexp.MustCompile(`\s+`)

func Collapse(text string) string {
	return whitespace.ReplaceAllString(strings.ToLower(text), " ")
}

func TablePattern(table string) string {
	name := regexp.QuoteMeta(table)
	return `(?:"?public"?\.)?(?:"` + name + `"|` + name + `\b)`
}

type folder struct {
	pass *analysis.Pass
	vars map[*types.Var]string
}

func run(pass *analysis.Pass) (any, error) {
	fold := &folder{pass: pass, vars: map[*types.Var]string{}}
	result := &Result{fold: fold}
	if !inModule(pass.Pkg) {
		return result, nil
	}
	for _, file := range pass.Files {
		if name := pass.Fset.File(file.Pos()).Name(); strings.HasSuffix(name, ".go") {
			result.Files = append(result.Files, File{Syntax: file, Name: name, Test: strings.HasSuffix(name, "_test.go")})
		}
	}
	if err := fold.settle(result.Files); err != nil {
		return nil, err
	}
	for object, text := range fold.vars {
		if object.Exported() {
			pass.ExportObjectFact(object, &varText{Text: text})
		}
	}
	for index := range result.Files {
		syntax := result.Files[index].Syntax
		result.Files[index].statements = sync.OnceValue(func() []Statement { return fold.statementsOf(syntax) })
	}
	return result, nil
}

func inModule(pkg *types.Package) bool {
	return pkg != nil && report.InModule(pkg.Path())
}

func (f *folder) settle(files []File) error {
	type declaration struct {
		object *types.Var
		value  ast.Expr
	}
	var declarations []declaration
	for _, file := range files {
		for _, declared := range file.Syntax.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if object, ok := f.pass.TypesInfo.Defs[name].(*types.Var); ok && name.Name != "_" {
						declarations = append(declarations, declaration{object: object, value: value.Values[index]})
					}
				}
			}
		}
	}
	for range len(declarations) + 1 {
		resolved := make(map[*types.Var]string, len(f.vars))
		for _, declared := range declarations {
			if text, ok := f.text(declared.value); ok {
				resolved[declared.object] = text
			}
		}
		if maps.Equal(resolved, f.vars) {
			return nil
		}
		f.vars = resolved
	}
	return fmt.Errorf("sqltext: the package-level variables of %s did not settle in %d rounds", f.pass.Pkg.Path(), len(declarations)+1)
}

func (f *folder) statementsOf(file *ast.File) []Statement {
	var statements []Statement
	locate := func(node ast.Node, function, value string) {
		statements = append(statements, f.statementsIn(node, function, value)...)
	}
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			function := ""
			if fn, ok := declared.(*ast.FuncDecl); ok {
				function = astread.FuncName(fn)
			}
			locate(declared, function, "")
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				locate(spec, "", "")
				continue
			}
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
				locate(name, "", name.Name)
			}
			every := strings.Join(names, ", ")
			if values.Type != nil {
				locate(values.Type, "", every)
			}
			for index, value := range values.Values {
				if len(values.Values) == len(values.Names) {
					locate(value, "", names[index])
				} else {
					locate(value, "", every)
				}
			}
		}
	}
	return statements
}

func (f *folder) statementsIn(node ast.Node, function, value string) []Statement {
	var statements []Statement
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := f.text(expression)
		if !ok {
			return true
		}
		statements = append(statements, Statement{
			Expr:     expression,
			Function: function,
			Value:    value,
			Text:     Collapse(text),
		})
		return false
	})
	return statements
}

func (f *folder) text(expression ast.Expr) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return "", false
		}
		return text, true
	case *ast.Ident:
		return f.named(node)
	case *ast.SelectorExpr:
		if _, ok := node.X.(*ast.Ident); !ok {
			return "", false
		}
		return f.named(node.Sel)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := f.text(node.X)
		right, rightOK := f.text(node.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = " " + LiteralsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + LiteralsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

func (f *folder) named(name *ast.Ident) (string, bool) {
	switch object := f.pass.TypesInfo.ObjectOf(name).(type) {
	case *types.Const:
		if !packageLevel(object) || !inModule(object.Pkg()) || object.Val().Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(object.Val()), true
	case *types.Var:
		if !packageLevel(object) {
			return "", false
		}
		if object.Pkg() == f.pass.Pkg {
			text, ok := f.vars[object]
			return text, ok
		}
		var fact varText
		if f.pass.ImportObjectFact(object, &fact) {
			return fact.Text, true
		}
	}
	return "", false
}

func packageLevel(object types.Object) bool {
	return object.Pkg() != nil && object.Parent() == object.Pkg().Scope()
}

func LiteralsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}

const (
	maxAlternatives = 256
	maxTextWork     = 2048
	maxTextBytes    = 16 << 20
)

func isString(t types.Type) bool {
	return types.Identical(t, types.Typ[types.String])
}

type textSource struct {
	expr   ast.Expr
	result int
}

func sourceAt(values []ast.Expr, index, targets int) textSource {
	if len(values) == targets {
		return textSource{expr: values[index], result: -1}
	}
	return textSource{expr: values[0], result: index}
}

type textSources struct {
	fold      *folder
	values    map[*types.Var][]textSource
	constants map[*types.Const]ast.Expr
	declared  map[*types.Var]bool
	opaque    map[*types.Var]bool
	returns   map[*types.Func][]*ast.ReturnStmt
}

func (f *folder) textSources(files []File) *textSources {
	info := f.pass.TypesInfo
	s := &textSources{
		fold:      f,
		values:    map[*types.Var][]textSource{},
		constants: map[*types.Const]ast.Expr{},
		declared:  map[*types.Var]bool{},
		opaque:    map[*types.Var]bool{},
		returns:   map[*types.Func][]*ast.ReturnStmt{},
	}
	store := func(target ast.Expr, source textSource) {
		name, ok := ast.Unparen(target).(*ast.Ident)
		if !ok {
			return
		}
		variable, ok := info.ObjectOf(name).(*types.Var)
		if !ok || !isString(variable.Type()) {
			return
		}
		s.values[variable] = append(s.values[variable], source)
		s.declared[variable] = s.declared[variable] || info.Defs[name] != nil
	}
	opaque := func(target ast.Expr) {
		if name, ok := ast.Unparen(target).(*ast.Ident); ok {
			if variable, ok := info.ObjectOf(name).(*types.Var); ok {
				s.opaque[variable] = true
			}
		}
	}
	for _, file := range files {
		if file.Test {
			continue
		}
		comments := file.Syntax.Comments
		ast.Inspect(file.Syntax, func(visited ast.Node) bool {
			switch node := visited.(type) {
			case *ast.GenDecl:
				if node.Tok == token.CONST {
					for _, spec := range node.Specs {
						if len(spec.(*ast.ValueSpec).Values) == 0 {
							return false
						}
					}
					for _, spec := range node.Specs {
						declaration := spec.(*ast.ValueSpec)
						for index, name := range declaration.Names {
							if object, ok := info.Defs[name].(*types.Const); ok && !packageLevel(object) {
								s.constants[object] = declaration.Values[index]
							}
						}
					}
				}
			case *ast.FuncDecl:
				if object, ok := info.Defs[node.Name].(*types.Func); ok && node.Body != nil {
					s.returns[object] = returnsIn(node.Body)
				}
			case *ast.AssignStmt:
				for index, target := range node.Lhs {
					store(target, sourceAt(node.Rhs, index, len(node.Lhs)))
					if node.Tok == token.ADD_ASSIGN {
						opaque(target)
					}
				}
			case *ast.ValueSpec:
				embedded := false
				for len(comments) > 0 && comments[0].End() <= node.Pos() {
					for _, comment := range comments[0].List {
						if comment.Text == "//go:embed" || strings.HasPrefix(comment.Text, "//go:embed ") {
							embedded = true
						}
					}
					comments = comments[1:]
				}
				for index, name := range node.Names {
					if embedded {
						opaque(name)
					} else if len(node.Values) == 0 {
						store(name, textSource{expr: &ast.BasicLit{Kind: token.STRING, Value: `""`}, result: -1})
					} else {
						store(name, sourceAt(node.Values, index, len(node.Names)))
					}
				}
			case *ast.RangeStmt:
				opaque(node.Key)
				opaque(node.Value)
			case *ast.CaseClause:
				if variable, ok := info.Implicits[node].(*types.Var); ok {
					s.opaque[variable] = true
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND {
					opaque(node.X)
				}
			}
			return true
		})
	}
	return s
}

func returnsIn(body *ast.BlockStmt) []*ast.ReturnStmt {
	var returns []*ast.ReturnStmt
	ast.Inspect(body, func(node ast.Node) bool {
		if statement, ok := node.(*ast.ReturnStmt); ok {
			returns = append(returns, statement)
		}
		_, literal := node.(*ast.FuncLit)
		return !literal
	})
	return returns
}

type textValue struct {
	texts    []string
	size     int
	unknown  bool
	refused  bool
	headless bool
	gapped   bool
}

func (v textValue) dropsHead() bool { return v.unknown || v.headless }

func blank(text string) bool { return strings.TrimSpace(text) == "" }

var withClause = regexp.MustCompile(`(?i)^\s*with\b`)

var refusedText = textValue{unknown: true, refused: true}

type textEvaluation struct {
	sources *textSources
	active  map[types.Object]bool
	work    int
	bytes   int
}

func (e *textEvaluation) exhaust() textValue {
	e.work = 0
	return refusedText
}

func (e *textEvaluation) spend(work int) bool {
	if e.work <= work {
		e.work = 0
		return false
	}
	e.work -= work
	return true
}

func (e *textEvaluation) retain(size int) bool {
	if e.work == 0 || size > e.bytes {
		e.exhaust()
		return false
	}
	e.bytes -= size
	return true
}

func (e *textEvaluation) literal(text string) textValue {
	if !e.retain(len(text)) {
		return refusedText
	}
	return textValue{texts: []string{text}, size: len(text)}
}

func (e *textEvaluation) either(value, part textValue) textValue {
	if len(value.texts)+len(part.texts) > maxAlternatives || !e.spend(1+len(part.texts)) || !e.retain(part.size) {
		return e.exhaust()
	}
	return textValue{
		texts:    append(value.texts, part.texts...),
		size:     value.size + part.size,
		unknown:  value.unknown || part.unknown,
		refused:  value.refused || part.refused,
		headless: value.headless || part.headless,
		gapped:   value.gapped || part.gapped,
	}
}

func (e *textEvaluation) text(expression ast.Expr, parameters map[*types.Var]textValue) textValue {
	if !e.spend(1) {
		return refusedText
	}
	expression = ast.Unparen(expression)
	pass := e.sources.fold.pass
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return refusedText
		}
		if len(node.Value) > e.bytes {
			return e.exhaust()
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return refusedText
		}
		return e.literal(text)
	case *ast.Ident:
		if object, ok := pass.TypesInfo.ObjectOf(node).(*types.Const); ok {
			if object.Val().Kind() != constant.String {
				return refusedText
			}
			if packageLevel(object) {
				return e.literal(constant.StringVal(object.Val()))
			}
			source, found := e.sources.constants[object]
			if !found || e.active[object] {
				return refusedText
			}
			e.active[object] = true
			defer delete(e.active, object)
			return e.text(source, parameters)
		}
		if variable, ok := pass.TypesInfo.ObjectOf(node).(*types.Var); ok {
			if variable.Pkg() == pass.Pkg {
				return e.variable(variable, parameters)
			}
			if text, known := e.sources.fold.named(node); known {
				return e.literal(text)
			}
			return textValue{unknown: true}
		}
	case *ast.CallExpr:
		return e.result(node, 0, parameters)
	case *ast.BinaryExpr:
		return e.concatenation(node, parameters)
	case *ast.SelectorExpr:
		if object, ok := pass.TypesInfo.ObjectOf(node.Sel).(*types.Const); ok && object.Val().Kind() == constant.String {
			return e.literal(constant.StringVal(object.Val()))
		}
	}
	if text, known := e.sources.fold.text(expression); known {
		return e.literal(text)
	}
	if _, ok := expression.(*ast.SelectorExpr); ok {
		return textValue{unknown: true}
	}
	return refusedText
}

func (e *textEvaluation) variable(variable *types.Var, parameters map[*types.Var]textValue) textValue {
	if e.active[variable] {
		return refusedText
	}
	e.active[variable] = true
	defer delete(e.active, variable)
	value, bound := parameters[variable]
	value.texts = slices.Clip(value.texts)
	if !bound && !e.sources.declared[variable] {
		value.unknown = true
	}
	if e.sources.opaque[variable] {
		value.unknown, value.refused = true, true
	}
	for _, source := range e.sources.values[variable] {
		part := refusedText
		if source.result < 0 {
			part = e.text(source.expr, parameters)
		} else if call, ok := ast.Unparen(source.expr).(*ast.CallExpr); ok {
			part = e.result(call, source.result, parameters)
		}
		value = e.either(value, part)
		if e.work == 0 {
			return refusedText
		}
	}
	return value
}

func (e *textEvaluation) concatenation(node *ast.BinaryExpr, parameters map[*types.Var]textValue) textValue {
	if node.Op != token.ADD {
		return refusedText
	}
	left := e.text(node.X, parameters)
	if e.work == 0 {
		return refusedText
	}
	right := e.text(node.Y, parameters)
	if e.work == 0 {
		return refusedText
	}
	refused := left.refused || right.refused
	headless := left.dropsHead() || right.dropsHead() && slices.ContainsFunc(left.texts, blank)
	gapped := left.unknown || left.gapped || right.unknown || right.gapped
	if len(left.texts) == 0 && len(right.texts) == 0 {
		return textValue{unknown: true, refused: refused}
	}
	if left.unknown {
		left = e.partial(left, node.X)
	}
	if right.unknown {
		right = e.partial(right, node.Y)
	}
	if e.work == 0 {
		return refusedText
	}
	count := len(left.texts) * len(right.texts)
	size := left.size*len(right.texts) + right.size*len(left.texts)
	if count > maxAlternatives || !e.spend(count) || !e.retain(size) {
		return e.exhaust()
	}
	value := textValue{texts: make([]string, 0, count), size: size, unknown: refused, refused: refused, headless: headless, gapped: gapped}
	for _, before := range left.texts {
		for _, after := range right.texts {
			value.texts = append(value.texts, before+after)
		}
	}
	return value
}

func (e *textEvaluation) partial(value textValue, expression ast.Expr) textValue {
	var parts []string
	size := 2
	for node := range ast.Preorder(expression) {
		if !e.spend(1) {
			return refusedText
		}
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			continue
		}
		if len(literal.Value) > e.bytes {
			return e.exhaust()
		}
		text, err := strconv.Unquote(literal.Value)
		if err == nil {
			if !e.retain(len(text)) {
				return refusedText
			}
			if len(parts) > 0 {
				size++
			}
			size += len(text)
			parts = append(parts, text)
		}
	}
	if !e.retain(size) {
		return refusedText
	}
	return e.either(value, textValue{texts: []string{" " + strings.Join(parts, " ") + " "}, size: size})
}

func (e *textEvaluation) result(call *ast.CallExpr, index int, parameters map[*types.Var]textValue) textValue {
	if !e.spend(1) {
		return refusedText
	}
	var function *types.Func
	switch called := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return textValue{unknown: true}
	case *ast.Ident:
		function, _ = e.sources.fold.pass.TypesInfo.Uses[called].(*types.Func)
	}
	returns := e.sources.returns[function]
	if len(returns) == 0 || e.active[function] {
		return refusedText
	}
	signature := function.Signature()
	if signature.Variadic() || len(call.Args) != signature.Params().Len() || index >= signature.Results().Len() ||
		signature.Results().At(index).Name() != "" || !isString(signature.Results().At(index).Type()) {
		return refusedText
	}
	bound := make(map[*types.Var]textValue, len(parameters)+signature.Params().Len())
	for parameter, value := range parameters {
		if !e.spend(1) {
			return refusedText
		}
		bound[parameter] = value
	}
	for at, argument := range call.Args {
		if !e.spend(1) {
			return refusedText
		}
		if isString(signature.Params().At(at).Type()) {
			bound[signature.Params().At(at)] = e.text(argument, parameters)
			if e.work == 0 {
				return refusedText
			}
		}
	}
	e.active[function] = true
	defer delete(e.active, function)
	var value textValue
	for _, statement := range returns {
		part := refusedText
		if index < len(statement.Results) {
			part = e.text(statement.Results[index], bound)
		}
		value = e.either(value, part)
		if e.work == 0 {
			return refusedText
		}
	}
	return value
}
