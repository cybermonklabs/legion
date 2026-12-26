package ownerlocks

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var (
	generatedRowLock = regexp.MustCompile(`\b(?:perform 1 from (?:\(select t\.\* from )?|with source_rows as materialized \( ?select %s from )(?:public\.)?%s [^;]*?\bfor (update|no key update|share|key share)\b`)
	control          = regexp.MustCompile(`\bend if\b|\b(?:els)?if (.*?) then\b|\belse\b|\breturn\b|\bfor (?:(?:no key )?update|key share)\b`)
	columnChange     = regexp.MustCompile(`\bnew\.%s is distinct from old\.%s|\bfalse\b`)
	keyChange        = regexp.MustCompile(keyChanged)
	keyChangeOrNew   = regexp.MustCompile(keyChanged + `|\btg_op = 'insert'`)
	stampReason      = regexp.MustCompile(keyChanged + `|` + sourceChanged + `|` + copyPending + `|\btg_op = 'insert'|\bnew\.copied_[a-z_]+ is null\b|\b(?:replacing|copy_replacing|was_unfilled)\b`)
	pendingCopy      = regexp.MustCompile(` and \(%s\.copied_project_keys is null or array_position\(%s\.copied_project_keys, null\) is not null\)$`)
)

const (
	keyColumns       = "KeyColumns"
	columnsRead      = "columnsRead"
	keyOrder         = "propagationOrder"
	everyProjectCopy = "everyProjectCopyPending"
	keyChanged       = "<a key column changed>"
	sourceChanged    = "<a source column changed>"
	copyPending      = "<a copied key is pending>"
)

func (r *rule) indexSource() {
	if r.assigned == nil {
		r.assigned, r.declared = indexValues(r.pass.TypesInfo, r.files)
		r.passed = indexArguments(r.pass.TypesInfo, r.files, r.declared)
	}
}

func (r *rule) guardFault(statement sqltext.Statement, update, propagation bool) string {
	r.indexSource()
	s := &speller{rule: r, spelled: map[types.Object]bool{}, sourced: map[types.Object]bool{}, answering: map[*types.Func]bool{}}
	text := sqltext.Collapse(s.format(statement.Expr))
	switch {
	case len(rowLockClause.FindAllString(text, -1)) != 1:
		return "a part spelled into its text takes another lock"
	case propagation && !guarded(text, keyChangeOrNew):
		return "it is not taken only for an insert or a change of a key column"
	case propagation && !s.inKeyOrder(statement.Expr):
		return "its rows are not taken in the table's KeyOrder"
	case !propagation && update && !guarded(text, keyChange):
		return "no change of a key column is tested ahead of its for update"
	case !propagation && !update && !guarded(text, stampReason):
		return "its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet"
	}
	return ""
}

func guarded(text string, reasons *regexp.Regexp) bool {
	type branch struct{ outer, refuses, leaves bool }
	var branches []branch
	seen := false
	for _, match := range control.FindAllStringSubmatch(text, -1) {
		word, condition := match[0], match[1]
		if strings.HasPrefix(word, "for ") {
			return seen
		}
		if strings.HasPrefix(word, "if ") {
			refused, negated := strings.CutPrefix(condition, "not ")
			branches = append(branches, branch{outer: seen, refuses: negated && only(refused, reasons)})
			seen = seen || only(condition, reasons)
			continue
		}
		if len(branches) == 0 {
			continue
		}
		inner := &branches[len(branches)-1]
		switch word {
		case "return":
			inner.leaves = true
		case "end if":
			seen = inner.outer || inner.refuses && inner.leaves
			branches = branches[:len(branches)-1]
		default:
			seen = inner.outer || only(condition, reasons)
			inner.refuses = false
		}
	}
	return false
}

func only(condition string, reasons *regexp.Regexp) bool {
	if !reasons.MatchString(condition) {
		return false
	}
	rest := strings.NewReplacer("(", " ", ")", " ").Replace(reasons.ReplaceAllString(condition, " "))
	return !slices.ContainsFunc(strings.Fields(rest), func(word string) bool { return word != "or" })
}

type speller struct {
	*rule
	spelled, sourced map[types.Object]bool
	answering        map[*types.Func]bool
}

const unspelled = "%s"

func (s *speller) format(expression ast.Expr) string {
	text, _ := s.folded.Text(expression)
	arguments, formatted := s.arguments(expression)
	if !formatted {
		return text
	}
	values := make([]any, len(arguments))
	for index, argument := range arguments {
		values[index] = s.spell(argument)
	}
	return fmt.Sprintf(text, values...)
}

func (s *speller) arguments(expression ast.Expr) (arguments []ast.Expr, formatted bool) {
	for _, file := range s.files {
		if expression.Pos() < file.FileStart || expression.Pos() >= file.FileEnd {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return !formatted
			}
			at := slices.Index(call.Args, expression)
			if at < 0 || !isFormat(typeutil.Callee(s.pass.TypesInfo, call)) {
				return !formatted
			}
			arguments, formatted = call.Args[at+1:], true
			return false
		})
	}
	return arguments, formatted
}

func isFormat(callee types.Object) bool {
	return callee != nil && callee.Pkg() != nil && callee.Pkg().Path() == "fmt" && (callee.Name() == "Sprintf" || callee.Name() == "Fprintf")
}

func (s *speller) inKeyOrder(expression ast.Expr) bool {
	text, _ := s.folded.Text(expression)
	arguments, _ := s.arguments(expression)
	table := strings.Count(text[:max(strings.LastIndex(text, "public.%s"), 0)], "%s")
	if table == 0 || len(arguments) <= table {
		return false
	}
	order, ok := ast.Unparen(arguments[len(arguments)-1]).(*ast.Ident)
	if !ok {
		return false
	}
	object := s.pass.TypesInfo.ObjectOf(order)
	_, isParameter := s.passed[object]
	held := s.assigned[object]
	return !isParameter && !held.ranged && len(held.expressions) > 0 && !slices.ContainsFunc(held.expressions, func(value ast.Expr) bool {
		call, ok := ast.Unparen(value).(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		callee, ok := typeutil.Callee(s.pass.TypesInfo, call).(*types.Func)
		return !ok || callee.Pkg() != s.pass.Pkg || callee.Name() != keyOrder || types.ExprString(call.Args[0]) != types.ExprString(arguments[table])
	})
}

func (s *speller) spell(expression ast.Expr) string {
	expression = ast.Unparen(expression)
	if chain, ok := expression.(*ast.BinaryExpr); ok && chain.Op == token.ADD {
		return s.spell(chain.X) + s.spell(chain.Y)
	}
	if text, ok := s.folded.Text(expression); ok {
		return text
	}
	switch node := expression.(type) {
	case *ast.Ident:
		object := s.pass.TypesInfo.ObjectOf(node)
		held, known := s.valuesOf(object)
		if !known || held.ranged {
			return unspelled
		}
		if s.spelled[object] {
			return ""
		}
		s.spelled[object] = true
		defer delete(s.spelled, object)
		return s.spellAll(held.expressions)
	case *ast.CompositeLit:
		return s.spellAll(node.Elts)
	case *ast.CallExpr:
		return s.answer(node)
	}
	return unspelled
}

func (s *speller) valuesOf(object types.Object) (values, bool) {
	held, known := s.assigned[object]
	given, isParameter := s.passed[object]
	if !isParameter {
		return held, known
	}
	if len(s.answering) > 0 || len(given.expressions) == 0 {
		return values{}, false
	}
	return values{expressions: slices.Concat(given.expressions, held.expressions), ranged: given.ranged || held.ranged}, true
}

func (s *speller) spellAll(expressions []ast.Expr) string {
	texts := make([]string, len(expressions))
	for index, expression := range expressions {
		texts[index] = s.spell(expression)
	}
	return strings.Join(texts, " ")
}

func (s *speller) answer(call *ast.CallExpr) string {
	switch callee := typeutil.Callee(s.pass.TypesInfo, call).(type) {
	case *types.Builtin:
		if callee.Name() == "append" {
			return s.spellAll(call.Args)
		}
		return ""
	case *types.Func:
		if callee.Pkg() != nil && (callee.Pkg().Path() == "strings" || callee.Pkg().Path() == "slices") {
			return s.spellAll(call.Args)
		}
		function := callee.Origin()
		declared, ok := s.declared[function]
		if !ok || s.answering[function] {
			return unspelled
		}
		var answers []ast.Expr
		ast.Inspect(declared.Body, func(node ast.Node) bool {
			if answer, ok := node.(*ast.ReturnStmt); ok && len(answer.Results) > 0 {
				answers = append(answers, answer.Results[0])
			}
			_, literal := node.(*ast.FuncLit)
			return !literal
		})
		s.answering[function] = true
		text := s.spellAll(answers)
		delete(s.answering, function)
		if named, keyed := s.columns(call.Args...); named && only(sqltext.Collapse(text), columnChange) {
			if keyed {
				return keyChanged
			}
			return sourceChanged
		}
		if function.Name() == everyProjectCopy && s.ofTheNewRow(call) && pendingCopy.MatchString(sqltext.Collapse(text)) {
			return copyPending
		}
		return text
	}
	return unspelled
}

func (s *speller) ofTheNewRow(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	row, ok := s.folded.Text(call.Args[len(call.Args)-1])
	return ok && row == "new"
}

func (s *speller) columns(expressions ...ast.Expr) (named, keyed bool) {
	named = true
	for _, expression := range expressions {
		namedHere, keyedHere := s.columnsOf(expression)
		named, keyed = named && namedHere, keyed || keyedHere
	}
	return named, keyed
}

func (s *speller) columnsOf(expression ast.Expr) (named, keyed bool) {
	switch node := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object := s.pass.TypesInfo.ObjectOf(node)
		if s.sourced[object] {
			return true, false
		}
		values, local := s.assigned[object]
		if !local {
			return false, false
		}
		s.sourced[object] = true
		defer delete(s.sourced, object)
		return s.columns(values.expressions...)
	case *ast.CallExpr:
		switch callee := typeutil.Callee(s.pass.TypesInfo, node).(type) {
		case *types.Builtin:
			if callee.Name() == "append" {
				return s.columns(node.Args...)
			}
		case *types.Func:
			switch {
			case callee.Pkg() == s.pass.Pkg && callee.Name() == keyColumns:
				return true, true
			case callee.Pkg() == s.pass.Pkg && callee.Name() == columnsRead:
				return true, false
			case callee.Pkg() != nil && callee.Pkg().Path() == "slices":
				return s.columns(node.Args...)
			}
		}
	}
	return false, false
}

type values struct {
	expressions []ast.Expr
	ranged      bool
}

func indexValues(info *types.Info, files map[string]*ast.File) (map[types.Object]values, map[*types.Func]*ast.FuncDecl) {
	assigned, declared := map[types.Object]values{}, map[*types.Func]*ast.FuncDecl{}
	take := func(target ast.Expr, value ast.Expr, ranged bool) {
		for {
			index, ok := target.(*ast.IndexExpr)
			if !ok {
				break
			}
			target = index.X
		}
		name, ok := ast.Unparen(target).(*ast.Ident)
		if !ok || name.Name == "_" {
			return
		}
		object := info.ObjectOf(name)
		held := assigned[object]
		held.ranged = held.ranged || ranged
		if value != nil {
			held.expressions = append(held.expressions, value)
		}
		assigned[object] = held
	}
	takeAll := func(targets, given []ast.Expr) {
		for index, target := range targets {
			switch {
			case len(given) == 0:
				take(target, nil, false)
			case len(given) == len(targets):
				take(target, given[index], false)
			default:
				take(target, given[0], index > 0)
			}
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				takeAll(node.Lhs, node.Rhs)
			case *ast.ValueSpec:
				targets := make([]ast.Expr, len(node.Names))
				for index, name := range node.Names {
					targets[index] = name
				}
				takeAll(targets, node.Values)
			case *ast.RangeStmt:
				for _, target := range []ast.Expr{node.Key, node.Value} {
					if target != nil {
						take(target, node.X, true)
					}
				}
			case *ast.FuncDecl:
				if function, ok := info.Defs[node.Name].(*types.Func); ok && node.Body != nil {
					declared[function] = node
				}
			}
			return true
		})
	}
	return assigned, declared
}

func indexArguments(info *types.Info, files map[string]*ast.File, declared map[*types.Func]*ast.FuncDecl) map[types.Object]values {
	passed := map[types.Object]values{}
	give := func(function *types.Func, given []ast.Expr, known bool) {
		parameters := function.Signature().Params()
		known = known && !function.Signature().Variadic() && len(given) == parameters.Len()
		for index := range parameters.Len() {
			held := passed[parameters.At(index)]
			if known {
				held.expressions = append(held.expressions, given[index])
			} else {
				held.ranged = true
			}
			passed[parameters.At(index)] = held
		}
	}
	for function := range declared {
		if function.Exported() {
			give(function, nil, false)
			continue
		}
		for index := range function.Signature().Params().Len() {
			passed[function.Signature().Params().At(index)] = values{}
		}
	}
	called := map[*ast.Ident]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				var name *ast.Ident
				switch fun := ast.Unparen(node.Fun).(type) {
				case *ast.Ident:
					name = fun
				case *ast.SelectorExpr:
					name = fun.Sel
				default:
					return true
				}
				if function, ok := info.Uses[name].(*types.Func); ok && declared[function.Origin()] != nil {
					called[name] = true
					give(function.Origin(), node.Args, true)
				}
			case *ast.Ident:
				if function, ok := info.Uses[node].(*types.Func); ok && declared[function.Origin()] != nil && !called[node] {
					give(function.Origin(), nil, false)
				}
			}
			return true
		})
	}
	return passed
}
