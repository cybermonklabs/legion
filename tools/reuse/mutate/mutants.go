package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Mutant is one change to one byte span of one source file. Start and End are the span in the
// original file, After the text that replaces it, and Line, Column and Func name where the span
// begins. ID is `<file stem>:<line>:<column>:<operator>`.
type Mutant struct {
	ID       string
	File     string
	Stem     string
	Operator string
	Func     string
	Line     int
	Column   int
	Start    int
	End      int
	Before   string
	After    string
}

// Apply returns the mutated file, which differs from src at the mutant's span alone.
func (m Mutant) Apply(src []byte) []byte {
	mutated := make([]byte, 0, len(src)+len(m.After))
	mutated = append(mutated, src[:m.Start]...)
	mutated = append(mutated, m.After...)
	return append(mutated, src[m.End:]...)
}

// Target is a file the mutator changes, with the functions it leaves alone.
type Target struct {
	Path string
	Skip []string
}

// DecisionTargets are the files of the shipped decision the kill loop mutates.
var DecisionTargets = []Target{{Path: "reuse/decide.go"}, {Path: "reuse/record.go"}}

// HarnessTargets are the files of the enumeration harness that -mutate-harness mutates. Describe
// renders a message for a reader and decides nothing, so it is left alone.
var HarnessTargets = []Target{{Path: "reuse/proof/enum/gate.go", Skip: []string{"Describe"}}}

// Mutants returns every mutant of every target, ordered by file, then by position, then by
// operator, reading each file under root.
func Mutants(root string, targets []Target) ([]Mutant, error) {
	var all []Mutant
	for _, target := range targets {
		src, err := os.ReadFile(filepath.Join(root, target.Path))
		if err != nil {
			return nil, err
		}
		found, err := mutantsOf(target, src)
		if err != nil {
			return nil, err
		}
		all = append(all, found...)
	}
	ids := map[string]bool{}
	for _, m := range all {
		if ids[m.ID] {
			return nil, fmt.Errorf("two mutants share the id %s", m.ID)
		}
		ids[m.ID] = true
	}
	return all, nil
}

type source struct {
	stem  string
	path  string
	src   []byte
	fset  *token.FileSet
	file  *ast.File
	funcs []enclosing
}

type enclosing struct {
	name       string
	start, end int
}

func mutantsOf(target Target, src []byte) ([]Mutant, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, target.Path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	s := &source{
		stem: strings.TrimSuffix(filepath.Base(target.Path), ".go"),
		path: filepath.ToSlash(target.Path),
		src:  src,
		fset: fset,
		file: file,
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			s.funcs = append(s.funcs, enclosing{name: fn.Name.Name, start: s.offset(fn.Pos()), end: s.offset(fn.End())})
		}
	}
	var mutants []Mutant
	for _, found := range s.sites() {
		name := s.enclosingFunc(found.start)
		if slices.Contains(target.Skip, name) {
			continue
		}
		at := fset.Position(found.pos)
		mutants = append(mutants, Mutant{
			ID:       fmt.Sprintf("%s:%d:%d:%s", s.stem, at.Line, at.Column, found.operator),
			File:     s.path,
			Stem:     s.stem,
			Operator: found.operator,
			Func:     name,
			Line:     at.Line,
			Column:   at.Column,
			Start:    found.start,
			End:      found.end,
			Before:   string(src[found.start:found.end]),
			After:    found.after,
		})
	}
	slices.SortFunc(mutants, func(a, b Mutant) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return strings.Compare(a.Operator, b.Operator)
	})
	return mutants, nil
}

func (s *source) offset(pos token.Pos) int { return s.fset.Position(pos).Offset }

func (s *source) text(from, to token.Pos) string { return string(s.src[s.offset(from):s.offset(to)]) }

func (s *source) enclosingFunc(offset int) string {
	for _, fn := range s.funcs {
		if offset >= fn.start && offset < fn.end {
			return fn.name
		}
	}
	return "-"
}

type site struct {
	pos        token.Pos
	operator   string
	start, end int
	after      string
}

var comparisonSwaps = map[token.Token][]token.Token{
	token.EQL: {token.NEQ},
	token.NEQ: {token.EQL},
	token.LSS: {token.LEQ, token.GTR},
	token.LEQ: {token.LSS},
	token.GTR: {token.GEQ, token.LSS},
	token.GEQ: {token.GTR},
}

var comparisonNames = map[token.Token]string{
	token.EQL: "eq",
	token.NEQ: "ne",
	token.LSS: "lt",
	token.LEQ: "le",
	token.GTR: "gt",
	token.GEQ: "ge",
}

func (s *source) sites() []site {
	var found []site
	replace := func(pos token.Pos, operator string, from, to token.Pos, after string) {
		found = append(found, site{pos: pos, operator: operator, start: s.offset(from), end: s.offset(to), after: after})
	}
	conditions := func(cond ast.Expr) {
		replace(cond.Pos(), "cond-negate", cond.Pos(), cond.End(), "!("+s.text(cond.Pos(), cond.End())+")")
		replace(cond.Pos(), "cond-true", cond.Pos(), cond.End(), "true")
		replace(cond.Pos(), "cond-false", cond.Pos(), cond.End(), "false")
	}
	clauses := func(body *ast.BlockStmt) {
		for _, stmt := range body.List {
			clause, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			replace(clause.Pos(), "case-delete", clause.Pos(), clause.End(), "")
		}
	}
	loopOnce := func(body *ast.BlockStmt) {
		replace(body.Rbrace, "loop-once", body.Rbrace, body.Rbrace, "break\n")
	}
	ast.Inspect(s.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			width := token.Pos(len(n.Op.String()))
			for _, to := range comparisonSwaps[n.Op] {
				replace(n.OpPos, "cmp-swap-"+comparisonNames[to], n.OpPos, n.OpPos+width, to.String())
			}
			switch n.Op {
			case token.LAND:
				replace(n.OpPos, "logic-swap", n.OpPos, n.OpPos+width, token.LOR.String())
			case token.LOR:
				replace(n.OpPos, "logic-swap", n.OpPos, n.OpPos+width, token.LAND.String())
			}
		case *ast.UnaryExpr:
			if n.Op == token.NOT {
				replace(n.OpPos, "not-drop", n.OpPos, n.OpPos+1, "")
			}
		case *ast.Ident:
			switch n.Name {
			case "true":
				replace(n.Pos(), "bool-flip", n.Pos(), n.End(), "false")
			case "false":
				replace(n.Pos(), "bool-flip", n.Pos(), n.End(), "true")
			}
		case *ast.IfStmt:
			conditions(n.Cond)
		case *ast.SwitchStmt:
			if n.Tag == nil {
				for _, stmt := range n.Body.List {
					if clause, ok := stmt.(*ast.CaseClause); ok {
						for _, cond := range clause.List {
							conditions(cond)
						}
					}
				}
			}
			clauses(n.Body)
		case *ast.TypeSwitchStmt:
			clauses(n.Body)
		case *ast.RangeStmt:
			over := s.text(n.X.Pos(), n.X.End())
			replace(n.X.Pos(), "range-second", n.X.Pos(), n.X.End(), over+"[min(1, len("+over+")):]")
			loopOnce(n.Body)
		case *ast.ForStmt:
			loopOnce(n.Body)
		case *ast.ReturnStmt:
			replace(n.Pos(), "return-delete", n.Pos(), n.End(), "")
		}
		return true
	})
	return found
}

// Listing renders a mutant for -list: its id, its position, its operator, the function it is in,
// and the source text before and after the change.
func (m Mutant) Listing() string {
	return fmt.Sprintf("%s\t%s:%d:%d\t%s\t%s\t%q -> %q", m.ID, m.File, m.Line, m.Column, m.Operator, m.Func, m.Before, m.After)
}

// Where names the position of a mutant for a report line.
func (m Mutant) Where() string { return fmt.Sprintf("%s:%d:%d", m.File, m.Line, m.Column) }
