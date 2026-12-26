package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

type branch struct{ statement, arm token.Pos }

type exit struct{ at, end token.Pos }

func followed(sites []candidate, lines []lineCall, written map[token.Pos]bool) {
	var open []candidate
	for _, line := range lines {
		for len(sites) > 0 && sites[0].pos < line.pos {
			open, sites = append(open, sites[0]), sites[1:]
		}
		var covered []candidate
		for _, s := range slices.Backward(open) {
			if exclusive(s.arms, line.arms) || !s.reaches(line.pos) || slices.ContainsFunc(covered, func(c candidate) bool { return !exclusive(s.arms, c.arms) }) {
				continue
			}
			covered = append(covered, s)
			written[s.pos] = true
		}
		open = slices.DeleteFunc(open, func(s candidate) bool { return written[s.pos] })
	}
}

func (s *candidate) reaches(pos token.Pos) bool {
	return !slices.ContainsFunc(s.exits, func(e exit) bool { return e.at < pos && pos <= e.end })
}

func exclusive(a, b []branch) bool {
	for _, x := range a {
		for _, y := range b {
			if x.statement == y.statement && x.arm != y.arm {
				return true
			}
		}
	}
	return false
}

func armsOf(path []ast.Node) []branch {
	var arms []branch
	for i := 1; i < len(path); i++ {
		switch statement := path[i-1].(type) {
		case *ast.IfStmt:
			if path[i] == statement.Body || path[i] == statement.Else {
				arms = append(arms, branch{statement.Pos(), path[i].Pos()})
			}
		case *ast.BlockStmt:
			switch path[i].(type) {
			case *ast.CaseClause, *ast.CommClause:
				arms = append(arms, branch{statement.Pos(), path[i].Pos()})
			}
		}
	}
	return arms
}

func exitsOf(info *types.Info, path []ast.Node) []exit {
	var exits []exit
	scope := path[0]
	for i := 1; i < len(path); i++ {
		var list []ast.Stmt
		switch holder := path[i-1].(type) {
		case *ast.FuncLit:
			scope = holder
		case *ast.BlockStmt:
			list = holder.List
		case *ast.CaseClause:
			list = holder.Body
		case *ast.CommClause:
			list = holder.Body
		}
		at := slices.IndexFunc(list, func(s ast.Stmt) bool { return s == path[i] })
		if at < 0 {
			continue
		}
		for _, s := range list[at:] {
			if leaves(info, s) {
				exits = append(exits, exit{s.End(), scope.End()})
				break
			}
			if jumps(s, false, false) {
				break
			}
		}
	}
	return exits
}

func leaves(info *types.Info, s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
			if name, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
				builtin, ok := info.Uses[name].(*types.Builtin)
				return ok && builtin.Name() == "panic"
			}
		}
	}
	return false
}

func jumps(s ast.Stmt, takesContinue, takesBreak bool) bool {
	found := false
	ast.Inspect(s, func(node ast.Node) bool {
		if found {
			return false
		}
		var body *ast.BlockStmt
		loop := false
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			found = node.Label != nil || node.Tok == token.GOTO || node.Tok == token.BREAK && !takesBreak || node.Tok == token.CONTINUE && !takesContinue
			return false
		case *ast.ForStmt:
			body, loop = node.Body, true
		case *ast.RangeStmt:
			body, loop = node.Body, true
		case *ast.SwitchStmt:
			body = node.Body
		case *ast.TypeSwitchStmt:
			body = node.Body
		case *ast.SelectStmt:
			body = node.Body
		default:
			return true
		}
		found = jumps(body, takesContinue || loop, true)
		return false
	})
	return found
}
