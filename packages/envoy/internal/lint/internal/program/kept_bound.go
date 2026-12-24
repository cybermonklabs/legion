package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (k *keepReader) bind(stmt ast.Node, lhs, rhs []ast.Expr, value ast.Expr, results []*keptResult) {
	targets := lhs
	if len(rhs) > 1 {
		at := slices.Index(rhs, value)
		if at < 0 || at >= len(lhs) {
			fail(results, "its result is used where no form carries it", DropOther)
			return
		}
		targets = lhs[at : at+1]
	}
	var pending []*types.Var
	byVar := map[*types.Var]*keptResult{}
	for _, result := range results {
		if result.read.Result >= len(targets) {
			fail([]*keptResult{result}, "its result is used where no form carries it", DropOther)
			continue
		}
		ident, ok := ast.Unparen(targets[result.read.Result]).(*ast.Ident)
		switch {
		case !ok:
			fail([]*keptResult{result}, "it is stored in a field, an element or a pointee", DropOther)
			continue
		case ident.Name == "_":
			fail([]*keptResult{result}, "it is bound to _", DropBlank)
			continue
		}
		variable := k.variable(ident)
		switch {
		case variable == nil || packageLevel(variable):
			fail([]*keptResult{result}, "it is stored in a package-level variable", DropOther)
			continue
		case !k.local(variable):
			fail([]*keptResult{result}, "it is stored in a variable a function literal captures", DropOther)
			continue
		}
		k.claimed[ident] = true
		result.bound = append(result.bound, variable)
		pending = append(pending, variable)
		byVar[variable] = result
	}
	if len(pending) == 0 {
		return
	}
	var primary *types.Var
	for _, variable := range pending {
		if result := byVar[variable]; result.last && types.Identical(result.typ, errorType) {
			primary = variable
		}
	}
	statement := stmt
	if spec, ok := stmt.(*ast.ValueSpec); ok {
		statement = k.parents[k.parents[spec]]
	}
	sequence, ok := k.following(statement)
	if !ok {
		fail(results, "the statement after it does not test it", DropOther)
		return
	}
	outcome := k.checks(sequence, pending, primary)
	for _, variable := range pending {
		result := byVar[variable]
		got := outcome[variable]
		if held := types.Identical(variable.Type(), errorType) || namedName(variable.Type()) == ruleAtCallType; len(pending) == 1 && held && (!got.ok || len(got.needs) > 0) {
			if needs, why := k.heldError(statement, variable); why == "" {
				result.read.Needs = append(result.read.Needs, needs...)
				continue
			} else if !got.ok {
				got.why = why
			}
		}
		if got.ok {
			result.read.Needs = append(result.read.Needs, got.needs...)
			continue
		}
		if TypeOfKept(variable.Type()) == KeptRefusal && namedName(variable.Type()) == ruleAtCallType {
			if why, held := k.held(statement, variable); held {
				continue
			} else if why != "" {
				got.why = why
			}
		}
		drop := DropOther
		if variable == primary && k.logged(sequence, variable) {
			drop = DropLogged
		}
		fail([]*keptResult{result}, got.why, drop)
	}
}

func (k *keepReader) following(stmt ast.Node) ([]ast.Stmt, bool) {
	parent := k.parents[stmt]
	switch p := parent.(type) {
	case *ast.IfStmt:
		if p.Init != stmt {
			return nil, false
		}
		rest, _ := k.following(p)
		return append([]ast.Stmt{p}, rest...), true
	case *ast.SwitchStmt:
		if p.Init != stmt {
			return nil, false
		}
		rest, _ := k.following(p)
		return append([]ast.Stmt{p}, rest...), true
	}
	var list []ast.Stmt
	switch p := parent.(type) {
	case *ast.BlockStmt:
		list = p.List
	case *ast.CaseClause:
		list = p.Body
	case *ast.CommClause:
		list = p.Body
	default:
		return nil, false
	}
	at := slices.IndexFunc(list, func(each ast.Stmt) bool { return each == stmt })
	if at < 0 {
		return nil, false
	}
	return list[at+1:], true
}

type resolution struct {
	ok    bool
	needs []NeedRead
	why   string
}

type checkClause struct {
	node ast.Node
	cond ast.Expr
	body []ast.Stmt
}

func (k *keepReader) checks(sequence []ast.Stmt, pending []*types.Var, primary *types.Var) map[*types.Var]resolution {
	outcome := map[*types.Var]resolution{}
	acc := map[*types.Var][]NeedRead{}
	open := slices.Clone(pending)
	stop := func(why string) {
		for _, variable := range open {
			outcome[variable] = resolution{why: why}
		}
		open = nil
	}
	for _, statement := range sequence {
		if len(open) == 0 {
			break
		}
		var clauses []checkClause
		switch s := statement.(type) {
		case *ast.IfStmt:
			for each := s; each != nil; {
				clauses = append(clauses, checkClause{node: each, cond: each.Cond, body: each.Body.List})
				switch next := each.Else.(type) {
				case *ast.IfStmt:
					if next.Init != nil {
						stop("the statement after it does not test it")
						break
					}
					each = next
					continue
				case *ast.BlockStmt:
					clauses = append(clauses, checkClause{node: next, body: next.List})
				}
				each = nil
			}
		case *ast.SwitchStmt:
			if s.Tag != nil {
				stop("the statement after it does not test it")
				break
			}
			var fallback *ast.CaseClause
			for _, each := range s.Body.List {
				c := each.(*ast.CaseClause)
				if c.List == nil {
					fallback = c
					continue
				}
				clauses = append(clauses, checkClause{node: c, cond: c.List[0], body: c.Body})
			}
			if fallback != nil {
				clauses = append(clauses, checkClause{node: fallback, body: fallback.Body})
			}
		case *ast.ReturnStmt:
			for _, variable := range slices.Clone(open) {
				if ok, needs := k.returned(s.Results, variable, nil); ok {
					outcome[variable] = resolution{ok: true, needs: append(slices.Clone(acc[variable]), needs...)}
					open = slices.DeleteFunc(open, func(each *types.Var) bool { return each == variable })
				}
			}
			stop("a return after it answers without it")
		default:
			stop("the statement after it does not test it")
		}
		if len(open) == 0 || len(clauses) == 0 {
			continue
		}
		settled := true
		var settledHere []*types.Var
		for _, clause := range clauses {
			if len(open) == 0 {
				break
			}
			site := k.clauses[clause.node]
			if ret, ok := k.finalReturn(clause.body, open); ok {
				tested := k.nilTest(leftmost(clause.cond), open)
				if tested != nil {
					k.claimTest(leftmost(clause.cond))
				}
				carriedTested := false
				var carriedNeeds []NeedRead
				if tested != nil && (tested == primary || !slices.Contains(open, primary)) {
					carriedTested, carriedNeeds = k.returned(ret.Results, tested, &site)
				}
				if carriedTested {
					outcome[tested] = resolution{ok: true, needs: append(slices.Clone(acc[tested]), carriedNeeds...)}
					settledHere = append(settledHere, tested)
					for _, other := range open {
						if other == tested {
							continue
						}
						if ok, needs := k.returned(ret.Results, other, &site); ok {
							outcome[other] = resolution{ok: true, needs: append(slices.Clone(acc[other]), needs...)}
							settledHere = append(settledHere, other)
						}
					}
					k.claimOrTests(clause.cond, settledHere)
				} else {
					for _, variable := range open {
						acc[variable] = append(acc[variable], site)
					}
					k.claimIn(clause.cond, open)
					k.claimIn(ret, open)
					if tested != nil {
						outcome[tested] = resolution{ok: true, needs: slices.Clone(acc[tested])}
						settledHere = append(settledHere, tested)
					}
				}
				if settled {
					open = slices.DeleteFunc(open, func(each *types.Var) bool { return slices.Contains(settledHere, each) })
					settledHere = nil
				}
				continue
			}
			if !k.exits(clause.body) && !k.uses(clause.cond, open) && !k.usesAll(clause.body, open) {
				settled = false
				continue
			}
			stop("a branch after it uses it and answers without it")
			break
		}
		if !settled {
			for _, variable := range settledHere {
				delete(outcome, variable)
			}
		}
	}
	for _, variable := range open {
		if _, ok := outcome[variable]; !ok {
			outcome[variable] = resolution{why: "the statement after it does not test it"}
		}
	}
	return outcome
}

func leftmost(cond ast.Expr) ast.Expr {
	for {
		binary, ok := ast.Unparen(cond).(*ast.BinaryExpr)
		if !ok || binary.Op != token.LOR {
			return ast.Unparen(cond)
		}
		cond = binary.X
	}
}

func (k *keepReader) claimOrTests(cond ast.Expr, carried []*types.Var) {
	for {
		binary, ok := ast.Unparen(cond).(*ast.BinaryExpr)
		if !ok || binary.Op != token.LOR {
			return
		}
		if k.nilTest(binary.Y, carried) != nil {
			k.claimTest(binary.Y)
		}
		cond = binary.X
	}
}

func (k *keepReader) heldError(statement ast.Node, variable *types.Var) ([]NeedRead, string) {
	open := []*types.Var{variable}
	rest, ok := k.heldAfter(statement)
	if !ok {
		return nil, "it is bound outside the statements of a block or a clause, where no check after it can hold it"
	}
	var claims []*ast.Ident
	if len(rest) > 0 {
		if at, ok := rest[0].(*ast.IfStmt); ok {
			if idents := k.failsAtOnce(at, variable); len(idents) > 0 {
				claims, rest = idents, rest[1:]
			}
		}
	}
	for held := statement; ; {
		for _, each := range rest {
			if check, ret := k.heldCheck(each, variable); check != nil {
				site := k.clauses[check]
				if carried, needs := k.returned(ret.Results, variable, &site); carried {
					k.claimTest(check.Cond)
					for _, ident := range claims {
						k.claimed[ident] = true
					}
					return needs, ""
				}
			}
			if k.uses(each, open) {
				if k.checkedWithin(each, variable) {
					return nil, "its check sits in a branch, so a path that skips the branch drops it"
				}
				return nil, "it is used or assigned before the check that returns it"
			}
			if why := k.leavesBefore(each); why != "" {
				return nil, why
			}
		}
		if held = k.heldEnclosing(held); held == nil {
			return nil, "no check `if " + variable.Name() + " != nil` that returns it follows it in its block, or in one that holds that block outside a loop"
		}
		rest, _ = k.heldAfter(held)
	}
}

func (k *keepReader) checkedWithin(statement ast.Stmt, variable *types.Var) bool {
	found := false
	ast.Inspect(statement, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case ast.Stmt:
			if check, _ := k.heldCheck(x, variable); check != nil && x != statement {
				found = true
			}
		}
		return !found
	})
	return found
}

func (k *keepReader) heldAfter(stmt ast.Node) ([]ast.Stmt, bool) {
	switch k.parents[stmt].(type) {
	case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
		return k.following(stmt)
	}
	return nil, false
}

func (k *keepReader) heldEnclosing(stmt ast.Node) ast.Node {
	switch list := k.parents[stmt].(type) {
	case *ast.CaseClause:
		switch outer := k.parents[k.parents[list]].(type) {
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			return outer
		}
	case *ast.BlockStmt:
		if list == k.body {
			return nil
		}
		switch outer := k.parents[list].(type) {
		case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
			return list
		case *ast.IfStmt:
			for {
				parent, ok := k.parents[outer].(*ast.IfStmt)
				if !ok || parent.Else != outer {
					return outer
				}
				outer = parent
			}
		}
	}
	return nil
}

func (k *keepReader) heldCheck(statement ast.Stmt, variable *types.Var) (*ast.IfStmt, *ast.ReturnStmt) {
	check, ok := statement.(*ast.IfStmt)
	if !ok || check.Init != nil || check.Else != nil || k.nilTest(check.Cond, []*types.Var{variable}) != variable {
		return nil, nil
	}
	ret, ok := k.finalReturn(check.Body.List, []*types.Var{variable})
	if !ok {
		return nil, nil
	}
	return check, ret
}

func (k *keepReader) failsAtOnce(at *ast.IfStmt, variable *types.Var) []*ast.Ident {
	assign, ok := at.Init.(*ast.AssignStmt)
	if !ok || at.Else != nil || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
		return nil
	}
	split, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
	if !ok {
		return nil
	}
	var bound []*types.Var
	for _, target := range assign.Lhs {
		if local := k.variable(target); local != nil && local != variable {
			bound = append(bound, local)
		}
	}
	failure := k.nilTest(at.Cond, bound)
	if failure == nil {
		return nil
	}
	ret, ok := k.finalReturn(at.Body.List, []*types.Var{failure})
	if !ok || !slices.ContainsFunc(ret.Results, func(result ast.Expr) bool { return k.variable(result) == failure }) {
		return nil
	}
	var idents []*ast.Ident
	named := true
	ast.Inspect(at, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && k.variable(ident) == variable {
			idents = append(idents, ident)
			named = named && slices.ContainsFunc(split.Args, func(argument ast.Expr) bool { return ast.Unparen(argument) == ident })
		}
		return true
	})
	if !named {
		return nil
	}
	return idents
}

func (k *keepReader) leavesBefore(statement ast.Stmt) string {
	why := ""
	loops, breaks := 0, 0
	var stack []ast.Node
	ast.Inspect(statement, func(visited ast.Node) bool {
		if visited == nil {
			switch stack[len(stack)-1].(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				loops--
				breaks--
			case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
				breaks--
			}
			stack = stack[:len(stack)-1]
			return true
		}
		if why != "" {
			return false
		}
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) == 0 || k.isNil(x.Results[len(x.Results)-1]) {
				why = "a return before its check answers no error"
			}
			return false
		case *ast.BranchStmt:
			if x.Tok == token.GOTO || x.Label != nil || x.Tok == token.BREAK && breaks == 0 || x.Tok == token.CONTINUE && loops == 0 {
				why = "a " + x.Tok.String() + " before its check can go past it"
			}
			return false
		case *ast.ForStmt, *ast.RangeStmt:
			loops++
			breaks++
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			breaks++
		}
		stack = append(stack, visited)
		return true
	})
	return why
}

func (k *keepReader) finalReturn(body []ast.Stmt, open []*types.Var) (*ast.ReturnStmt, bool) {
	if len(body) == 0 {
		return nil, false
	}
	ret, ok := body[len(body)-1].(*ast.ReturnStmt)
	if !ok || k.exits(body[:len(body)-1]) || k.usesAll(body[:len(body)-1], open) {
		return nil, false
	}
	return ret, true
}

func (k *keepReader) nilTest(test ast.Expr, open []*types.Var) *types.Var {
	var operand ast.Expr
	switch x := ast.Unparen(test).(type) {
	case *ast.BinaryExpr:
		if x.Op != token.NEQ {
			return nil
		}
		switch {
		case k.isNil(x.Y):
			operand = x.X
		case k.isNil(x.X):
			operand = x.Y
		}
	case *ast.UnaryExpr:
		call, ok := ast.Unparen(x.X).(*ast.CallExpr)
		if x.Op != token.NOT || !ok || len(call.Args) != 0 {
			return nil
		}
		selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "IsZero" {
			return nil
		}
		operand = selector.X
	}
	if operand == nil {
		return nil
	}
	if variable := k.variable(operand); variable != nil && slices.Contains(open, variable) {
		return variable
	}
	return nil
}

func (k *keepReader) isNil(expression ast.Expr) bool {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := k.info.Uses[ident].(*types.Nil)
	return isNil
}

func (k *keepReader) claimTest(test ast.Expr) {
	ast.Inspect(test, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && k.variable(ident) != nil {
			k.claimed[ident] = true
		}
		return true
	})
}

func (k *keepReader) claimIn(root ast.Node, open []*types.Var) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && slices.Contains(open, k.variable(ident)) {
			k.claimed[ident] = true
		}
		return true
	})
}

func (k *keepReader) returned(results []ast.Expr, variable *types.Var, site *NeedRead) (bool, []NeedRead) {
	for _, result := range results {
		var helpers []string
		var needs []NeedRead
		var idents []*ast.Ident
		if !k.carried(result, variable, &helpers, &needs, &idents) {
			continue
		}
		for _, ident := range idents {
			k.claimed[ident] = true
		}
		if len(helpers) > 0 {
			need := NeedRead{Helpers: helpers}
			if site != nil {
				need.Kind, need.Form, need.Ordinal = site.Kind, site.Form, site.Ordinal
			}
			needs = append(needs, need)
		}
		return true, needs
	}
	return false, nil
}

func (k *keepReader) carried(expression ast.Expr, variable *types.Var, helpers *[]string, needs *[]NeedRead, idents *[]*ast.Ident) bool {
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if k.variable(x) == variable {
			*idents = append(*idents, x)
			return true
		}
	case *ast.UnaryExpr:
		if _, literal := ast.Unparen(x.X).(*ast.CompositeLit); literal && x.Op == token.AND {
			return k.carried(x.X, variable, helpers, needs, idents)
		}
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, keyed := element.(*ast.KeyValueExpr); keyed {
				element = pair.Value
			}
			if k.carried(element, variable, helpers, needs, idents) {
				return true
			}
		}
	case *ast.CallExpr:
		fn := calledFunc(k.info, x)
		switch {
		case isFunc(fn, "fmt", "Errorf"):
			for _, argument := range x.Args[1:] {
				if k.wrapsAlone(x, argument) && k.carried(argument, variable, helpers, needs, idents) {
					return true
				}
			}
		case isFunc(fn, "errors", "Join"):
			for _, argument := range x.Args {
				if k.carried(argument, variable, helpers, needs, idents) {
					*needs = append(*needs, NeedRead{Kind: JoinSite, Form: "errors.Join", Ordinal: k.joins[x]})
					return true
				}
			}
		default:
			name := k.helperName(x)
			if name == "" || k.logCall(x) {
				return false
			}
			for _, argument := range x.Args {
				if k.carried(argument, variable, helpers, needs, idents) {
					*helpers = append(*helpers, name)
					return true
				}
			}
		}
	}
	return false
}

func (k *keepReader) exits(body []ast.Stmt) bool {
	exits := false
	for _, statement := range body {
		ast.Inspect(statement, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt, *ast.BranchStmt:
				exits = true
			case *ast.CallExpr:
				if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
					if _, builtin := k.info.Uses[ident].(*types.Builtin); builtin && ident.Name == "panic" {
						exits = true
					}
				}
			}
			return !exits
		})
	}
	return exits
}

func (k *keepReader) uses(root ast.Node, open []*types.Var) bool {
	if root == nil {
		return false
	}
	found := false
	ast.Inspect(root, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && slices.Contains(open, k.variable(ident)) {
			found = true
		}
		return !found
	})
	return found
}

func (k *keepReader) usesAll(body []ast.Stmt, open []*types.Var) bool {
	return slices.ContainsFunc(body, func(statement ast.Stmt) bool { return k.uses(statement, open) })
}

func (k *keepReader) held(stmt ast.Node, variable *types.Var) (string, bool) {
	why := ""
	var idents []*ast.Ident
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if x.Pos() < stmt.End() || why != "" {
				return true
			}
			found := false
			for _, result := range x.Results {
				if ident, ok := ast.Unparen(result).(*ast.Ident); ok && k.variable(ident) == variable {
					idents = append(idents, ident)
					found = true
				}
			}
			if !found && (len(x.Results) == 0 || k.isNil(x.Results[len(x.Results)-1])) {
				why = "a later return answers neither a refusal nor the at-call it holds"
			}
		}
		return true
	})
	if why != "" {
		return why, false
	}
	for _, ident := range idents {
		k.claimed[ident] = true
	}
	return "", true
}

func (k *keepReader) logged(sequence []ast.Stmt, variable *types.Var) bool {
	if len(sequence) == 0 {
		return false
	}
	statement, ok := sequence[0].(*ast.IfStmt)
	if !ok || statement.Else != nil || k.nilTest(statement.Cond, []*types.Var{variable}) != variable || k.exits(statement.Body.List) && !k.answersZero(statement.Body.List) {
		return false
	}
	for _, ident := range k.refs[variable] {
		if k.nested[ident] {
			return false
		}
		switch {
		case ident.Pos() < statement.Cond.Pos() && k.claimed[ident]:
		case ident.Pos() >= statement.Cond.Pos() && ident.Pos() < statement.Cond.End():
		case ident.Pos() >= statement.Body.Pos() && ident.Pos() < statement.Body.End():
			call, ok := k.parents[ident].(*ast.CallExpr)
			if !ok || !k.logCall(call) && !k.logValue(call) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var loggedErrorValues = []string{report.ModulePath + "/internal/dispatch/docs.LoggedError"}

func (k *keepReader) logValue(c *ast.CallExpr) bool {
	outer, ok := k.parents[c].(*ast.CallExpr)
	if !ok || !k.logCall(outer) || !slices.Contains(outer.Args, ast.Expr(c)) {
		return false
	}
	fn := calledFunc(k.info, c)
	return fn != nil && fn.Pkg() != nil && fn.Signature().Recv() == nil && slices.Contains(loggedErrorValues, fn.Pkg().Path()+"."+fn.Name())
}

func (k *keepReader) answersZero(body []ast.Stmt) bool {
	if len(body) == 0 || k.exits(body[:len(body)-1]) {
		return false
	}
	returned, ok := body[len(body)-1].(*ast.ReturnStmt)
	results := k.sig.Results()
	if !ok || len(returned.Results) != results.Len() {
		return false
	}
	for index, expression := range returned.Results {
		if HoldsError(results.At(index).Type()) || !k.zeroValue(expression) {
			return false
		}
	}
	return true
}

func (k *keepReader) zeroValue(expression ast.Expr) bool {
	if k.isNil(expression) {
		return true
	}
	value := k.info.Types[expression].Value
	return value != nil && ZeroConstant(value)
}

// ZeroConstant reports whether value is the zero value of its kind: false, the empty string, or a
// number equal to zero.
func ZeroConstant(value constant.Value) bool {
	switch value.Kind() {
	case constant.Bool:
		return !constant.BoolVal(value)
	case constant.String:
		return constant.StringVal(value) == ""
	case constant.Int, constant.Float, constant.Complex:
		return constant.Sign(value) == 0
	}
	return false
}
