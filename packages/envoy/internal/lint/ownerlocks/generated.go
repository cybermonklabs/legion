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
	generatedRowLock = regexp.MustCompile(`\bperform 1 from public\.%s \w+ where [^;]*?\bfor (update|no key update|share|key share)\b`)
	control          = regexp.MustCompile(`\bend if\b|\b(?:els)?if (.*?) then\b|\belse\b|\breturn\b|\bfor (?:update|key share)\b`)
	columnChange     = regexp.MustCompile(`\bnew\.%s is distinct from old\.%s|\bfalse\b`)
	keyChange        = regexp.MustCompile(keyChanged)
	stampReason      = regexp.MustCompile(keyChanged + `|` + sourceChanged + `|\btg_op = 'insert'|\bnew\.copied_[a-z_]+ is null\b|\b(?:replacing|copy_replacing|was_unfilled)\b`)
)

const (
	keyColumns    = "KeyColumns"
	columnsRead   = "columnsRead"
	keyChanged    = "<a key column changed>"
	sourceChanged = "<a source column changed>"
)

func (r *rule) guardFault(statement sqltext.Statement, update bool) string {
	if r.assigned == nil {
		r.assigned, r.declared = indexValues(r.pass.TypesInfo, r.files)
	}
	s := &speller{rule: r, spelled: map[types.Object]bool{}, sourced: map[types.Object]bool{}}
	text := sqltext.Collapse(s.format(statement.Expr))
	switch {
	case len(rowLockClause.FindAllString(text, -1)) != 1:
		return "a part spelled into its text takes another lock"
	case update && !guarded(text, keyChange):
		return "no change of a key column is tested ahead of its for update"
	case !update && !guarded(text, stampReason):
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
}

const unspelled = "%s"

func (s *speller) format(expression ast.Expr) string {
	text, _ := s.folded.Text(expression)
	for _, file := range s.files {
		if expression.Pos() < file.FileStart || expression.Pos() >= file.FileEnd {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			at := slices.Index(call.Args, expression)
			if at < 0 || !isFormat(typeutil.Callee(s.pass.TypesInfo, call)) {
				return true
			}
			values := make([]any, len(call.Args)-at-1)
			for index, argument := range call.Args[at+1:] {
				values[index] = s.spell(argument)
			}
			text = fmt.Sprintf(text, values...)
			return false
		})
	}
	return text
}

func isFormat(callee types.Object) bool {
	return callee != nil && callee.Pkg() != nil && callee.Pkg().Path() == "fmt" && (callee.Name() == "Sprintf" || callee.Name() == "Fprintf")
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
		values, local := s.assigned[object]
		if !local || values.ranged {
			return unspelled
		}
		if s.spelled[object] {
			return ""
		}
		s.spelled[object] = true
		defer delete(s.spelled, object)
		return s.spellAll(values.expressions)
	case *ast.CompositeLit:
		return s.spellAll(node.Elts)
	case *ast.CallExpr:
		return s.answer(node)
	}
	return unspelled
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
		declared, ok := s.declared[callee.Origin()]
		if !ok {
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
		text := s.spellAll(answers)
		if named, keyed := s.columns(call.Args...); named && only(sqltext.Collapse(text), columnChange) {
			if keyed {
				return keyChanged
			}
			return sourceChanged
		}
		return text
	}
	return unspelled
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
		name, ok := target.(*ast.Ident)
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
				take(target, given[0], false)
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
