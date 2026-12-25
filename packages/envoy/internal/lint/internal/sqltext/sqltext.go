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
	Files []File
	fold  *folder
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

// SetListEnd ends an UPDATE's SET list at the list's own depth: the FROM, WHERE or RETURNING after it.
var SetListEnd = regexp.MustCompile(`(?i)\b(?:from|where|returning)\b`)

var assignedColumn = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

// SplitOutside splits text at each comma outside strings, quoted names, comments and parentheses,
// as PostgreSQL reads a list, and stops at the list's end at its own depth: a match of stop, a
// closing parenthesis or a semicolon. It answers the items and the index it stopped at.
func SplitOutside(text string, stop *regexp.Regexp) ([]string, int) {
	ends := map[int]bool{}
	if stop != nil {
		for _, at := range stop.FindAllStringIndex(text, -1) {
			ends[at[0]] = true
		}
	}
	var parts []string
	depth, start := 0, 0
	for index := 0; index < len(text); index++ {
		if end, found, _ := TokenEnd(text, index); found {
			index = end - 1
			continue
		}
		switch char := text[index]; {
		case char == '(':
			depth++
		case char == ')' && depth > 0:
			depth--
		case depth > 0:
		case char == ')' || char == ';' || ends[index]:
			return append(parts, text[start:index]), index
		case char == ',':
			parts = append(parts, text[start:index])
			start = index + 1
		}
	}
	return append(parts, text[start:]), len(text)
}

// AssignedColumns names the columns an assignment's target sets, in lower case and unquoted: one
// column, or each column of a parenthesized row, read without the target's comments. It answers
// nil for a target it cannot read.
func AssignedColumns(target string) []string {
	target = strings.TrimSpace(WithoutComments(target))
	if strings.HasPrefix(target, "(") && strings.HasSuffix(target, ")") {
		target = target[1 : len(target)-1]
	}
	var columns []string
	for _, name := range strings.Split(target, ",") {
		name = strings.TrimSpace(name)
		if cut := strings.IndexAny(name, "[."); cut >= 0 {
			name = name[:cut]
		}
		name = strings.ToLower(strings.Trim(name, `"`))
		if !assignedColumn.MatchString(name) {
			return nil
		}
		columns = append(columns, name)
	}
	return columns
}

// WithoutComments answers text with each comment outside a string or a quoted name, -- to its
// line's end and /* to its matching */, nested as PostgreSQL nests them, replaced by one space.
func WithoutComments(text string) string {
	var kept strings.Builder
	start := 0
	for index := 0; index < len(text); index++ {
		end, found, comment := TokenEnd(text, index)
		if !found {
			continue
		}
		if comment {
			kept.WriteString(text[start:index])
			kept.WriteByte(' ')
			start = end
		}
		index = end - 1
	}
	if start == 0 {
		return text
	}
	kept.WriteString(text[start:])
	return kept.String()
}

// TokenEnd reads the token of SQL text that starts at text[at] as PostgreSQL's lexer does, where
// that token can hold a comma, a parenthesis, a quote or a comment's opener of its own: a string
// ('...', or E'...' with backslash escapes), a quoted name ("..."), a dollar-quoted string
// ($$...$$ or $tag$...$tag$, never a parameter such as $1) or a comment (-- or a nested /* */).
// It answers the index just after that token, whether one starts at text[at], and whether it is a
// comment. An unterminated token runs to the text's end.
func TokenEnd(text string, at int) (int, bool, bool) {
	if end, comment := commentEnd(text, at); comment {
		return end, true, true
	}
	switch text[at] {
	case '"':
		return closingQuote(text, at, false) + 1, true, false
	case '\'':
		escaped := at > 0 && (text[at-1] == 'e' || text[at-1] == 'E') && (at == 1 || !identifierByte(text[at-2]))
		return closingQuote(text, at, escaped) + 1, true, false
	case '$':
		if at > 0 && identifierByte(text[at-1]) {
			return 0, false, false
		}
		tag := at + 1
		for tag < len(text) && (text[tag] == '_' || text[tag] >= 0x80 || isLetter(text[tag]) || tag > at+1 && isDigit(text[tag])) {
			tag++
		}
		if tag == len(text) || text[tag] != '$' {
			return 0, false, false
		}
		delimiter := text[at : tag+1]
		if closing := strings.Index(text[tag+1:], delimiter); closing >= 0 {
			return tag + 1 + closing + len(delimiter), true, false
		}
		return len(text), true, false
	}
	return 0, false, false
}

func commentEnd(text string, at int) (int, bool) {
	switch {
	case strings.HasPrefix(text[at:], "--"):
		if newline := strings.IndexByte(text[at:], '\n'); newline >= 0 {
			return at + newline, true
		}
		return len(text), true
	case strings.HasPrefix(text[at:], "/*"):
		depth := 0
		for index := at; index < len(text)-1; index++ {
			switch text[index : index+2] {
			case "/*":
				depth++
				index++
			case "*/":
				depth--
				index++
				if depth == 0 {
					return index + 1, true
				}
			}
		}
		return len(text), true
	}
	return 0, false
}

func closingQuote(text string, open int, escaped bool) int {
	for index := open + 1; index < len(text); index++ {
		switch {
		case escaped && text[index] == '\\':
			index++
		case text[index] != text[open]:
		case index+1 < len(text) && text[index+1] == text[open]:
			index++
		default:
			return index
		}
	}
	return len(text) - 1
}

func identifierByte(char byte) bool {
	return char == '_' || char == '$' || char >= 0x80 || isLetter(char) || isDigit(char)
}

func isLetter(char byte) bool { return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' }

func isDigit(char byte) bool { return '0' <= char && char <= '9' }
