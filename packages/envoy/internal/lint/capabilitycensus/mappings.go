package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

const (
	uniqueViolation = "23505"
	pgErrorName     = pgxPath + "/pgconn.PgError"
)

type mappingRead struct {
	in    *node
	at    token.Pos
	err   string
	codes []code
}

type mappingUnread struct {
	in    *node
	at    token.Pos
	tests []string
	codes []code
}

type uniqueRead struct {
	in          *node
	at          token.Pos
	constraints []string
	codes       []code
}

func (r *run) mappingFaults(table Census) []finding {
	c := r.c
	var faults []finding
	matched := make([]bool, len(table.Mappings))
	name := func(in, err, constraint string, each code) bool {
		index := slices.IndexFunc(table.Mappings, func(entry Mapping) bool {
			return entry.In == in && entry.Err == err && entry.Code == each.key() && (constraint == "" || entry.Constraint == constraint)
		})
		if index >= 0 {
			matched[index] = true
		}
		return index >= 0
	}
	for _, read := range c.mappingReads {
		for _, each := range sortedCodes(read.codes) {
			if !name(read.in.function(), read.err, "", each) {
				faults = append(faults, finding{at: read.at, check: checkMap, subject: read.in.function(), message: fmt.Sprintf(
					"it maps %s, declared outside the module, to %s, and the census table names no such mapping: name it in Census.Mappings "+
						"(Stops in internal/dispatch/api/capability_census*.go) with what makes the error and why the capability check's answer holds where the write meets it", read.err, each)})
			}
		}
	}
	for _, unread := range c.mappingUnread {
		faults = append(faults, finding{at: unread.at, check: checkMap, subject: unread.in.function(), message: fmt.Sprintf(
			"its branch answers %s for an error by a test the census cannot read (%s): test the error with errors.Is against a package-level "+
				"error or errors.As into a named type, in the writer or in a helper of the module at most two calls deep", codesText(unread.codes), strings.Join(unread.tests, "; "))})
	}
	for _, read := range r.uniqueReads() {
		in := read.in.function()
		if len(read.constraints) == 0 {
			for _, each := range read.codes {
				name(in, pgErrorName, "", each)
			}
			faults = append(faults, finding{at: read.at, check: checkMap, subject: in, message: fmt.Sprintf(
				"its unique-violation (%s) test answers %s and names no constraint, so it admits every unique index behind the statements its error "+
					"comes from: test the constraint (ConstraintName == the constraint's name) and name the mapping in Census.Mappings (Stops in internal/dispatch/api/capability_census*.go) "+
					"by function, constraint and code", uniqueViolation, codesText(read.codes))})
			continue
		}
		for _, constraint := range read.constraints {
			for _, each := range sortedCodes(read.codes) {
				if !name(in, pgErrorName, constraint, each) {
					faults = append(faults, finding{at: read.at, check: checkMap, subject: in, message: fmt.Sprintf(
						"its unique-violation (%s) test of %s answers %s, and the census table names no such mapping: name it in Census.Mappings "+
							"(Stops in internal/dispatch/api/capability_census*.go) by function, constraint and code, with why no step meets that index where the capability check answers allowed", uniqueViolation, constraint, each)})
				}
			}
		}
	}
	for index, entry := range table.Mappings {
		if matched[index] {
			continue
		}
		message := fmt.Sprintf("the census table names its mapping of %s to %s, which the census does not read: drop the entry, or point it at the mapping", entry.Err, entry.Code)
		if entry.Constraint != "" {
			message = fmt.Sprintf("the census table names its unique violation of %s answered %s, which the census does not read on a route's walk: drop the entry, or point it at the test",
				entry.Constraint, entry.Code)
		}
		faults = append(faults, c.entryFault(entry.In, checkMap, message))
	}
	for _, function := range slices.Sorted(maps.Keys(table.NotFoundReads)) {
		switch {
		case len(c.named[function]) == 0:
			faults = append(faults, c.staleAt(function, checkStop, "the census table names it a read's own not-found, and it names no function: point it at the function whose read it is"))
		case !slices.ContainsFunc(c.named[function], func(n *node) bool { return c.noRowsRead[n] }):
			faults = append(faults, c.entryFault(function, checkStop, "the census table names it a read's own not-found, and it makes no value use of pgx.ErrNoRows: drop the entry"))
		}
	}
	return faults
}

func (c *checker) entryFault(name, check, message string) finding {
	if n := c.apiNode(name); n != nil {
		return c.findingAt(n, check, message)
	}
	if nodes := c.named[name]; len(nodes) > 0 {
		return c.findingAt(nodes[0], check, message)
	}
	return c.staleAt(name, check, message)
}

func codesText(codes []code) string {
	var texts []string
	for _, each := range sortedCodes(codes) {
		texts = append(texts, each.String())
	}
	return strings.Join(texts, ", ")
}

func (r *run) uniqueReads() []uniqueRead {
	c := r.c
	var reads []uniqueRead
	add := func(n *node, at token.Pos, constraints []string, body ast.Node) {
		if codes := c.branchRefusals(n, body); len(codes) > 0 {
			reads = append(reads, uniqueRead{in: n, at: at, constraints: constraints, codes: codes})
		}
	}
	for _, n := range c.all {
		if !n.api || n.body == nil || !r.onWriteWalk(n) {
			continue
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.IfStmt:
				if c.testsUnique(x.Cond, map[*node]bool{}) || c.testsUnique(x.Init, map[*node]bool{}) {
					add(n, x.Pos(), c.constraintsOf(x.Cond), x.Body)
				}
			case *ast.SwitchStmt:
				for _, each := range x.Body.List {
					clause := each.(*ast.CaseClause)
					body := &ast.BlockStmt{List: clause.Body}
					for _, expression := range clause.List {
						switch {
						case x.Tag == nil && c.testsUnique(expression, map[*node]bool{}):
							add(n, clause.Pos(), c.constraintsOf(expression), body)
						case x.Tag != nil && (c.testsUnique(expression, map[*node]bool{}) || c.testsUnique(x.Tag, map[*node]bool{})):
							add(n, clause.Pos(), nil, body)
						}
					}
				}
			}
			return true
		})
	}
	return reads
}

func (r *run) onWriteWalk(n *node) bool {
	if r.layers != nil && r.layers.visited[n] {
		return true
	}
	for _, w := range r.walks {
		if w.visited[n] {
			return true
		}
	}
	return false
}

func (c *checker) testsUnique(root ast.Node, seen map[*node]bool) bool {
	if root == nil {
		return false
	}
	info := c.pass.TypesInfo
	found := false
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case ast.Expr:
			if value := info.Types[x].Value; value != nil && value.Kind() == constant.String && constant.StringVal(value) == uniqueViolation {
				found = true
			}
			if call, ok := x.(*ast.CallExpr); ok && !found {
				if helper := c.helper(call); helper != nil && helper.api && helper.body != nil && !seen[helper] {
					seen[helper] = true
					found = c.testsUnique(helper.body, seen)
				}
			}
		}
		return !found
	})
	return found
}

func (c *checker) constraintsOf(condition ast.Expr) []string {
	info := c.pass.TypesInfo
	var constraints []string
	var conjuncts func(ast.Expr)
	conjuncts = func(expression ast.Expr) {
		binary, ok := ast.Unparen(expression).(*ast.BinaryExpr)
		if !ok {
			return
		}
		if binary.Op == token.LAND {
			conjuncts(binary.X)
			conjuncts(binary.Y)
			return
		}
		if binary.Op != token.EQL {
			return
		}
		for _, pair := range [][2]ast.Expr{{binary.X, binary.Y}, {binary.Y, binary.X}} {
			selector, ok := ast.Unparen(pair[0]).(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "ConstraintName" || namedKey(info.TypeOf(selector.X)) != pgErrorName {
				continue
			}
			if value := info.Types[pair[1]].Value; value != nil && value.Kind() == constant.String {
				constraints = append(constraints, constant.StringVal(value))
			}
		}
	}
	conjuncts(condition)
	return constraints
}

func (c *checker) branchRefusals(n *node, body ast.Node) []code {
	var codes []code
	for _, each := range c.branchCodes(n, body, 0, map[*node]bool{}) {
		if each.refuses() {
			codes = unionCodes(codes, []code{each})
		}
	}
	for _, refusal := range c.madeIn(n, body) {
		for _, each := range refusal.codes {
			if each.refuses() {
				codes = unionCodes(codes, []code{each})
			}
		}
	}
	return codes
}

func (r *reader) errorValue(expression ast.Expr) bool {
	value, ok := r.pass.TypesInfo.Types[expression]
	return ok && !value.IsNil() && value.Type != nil && isErrorType(value.Type)
}

func (r *reader) comparesError(binary *ast.BinaryExpr) bool {
	info := r.pass.TypesInfo
	if info.Types[binary.X].IsNil() || info.Types[binary.Y].IsNil() {
		return false
	}
	return r.errorValue(binary.X) || r.errorValue(binary.Y)
}

func (r *reader) callsValue(c *ast.CallExpr) bool {
	info := r.pass.TypesInfo
	value, ok := info.Types[c.Fun]
	if !ok || value.IsType() || value.IsBuiltin() {
		return false
	}
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := info.Selections[selector]; ok && selection.Kind() != types.FieldVal {
			return false
		}
	}
	return true
}

func answersBool(fn *types.Func) bool {
	results := fn.Signature().Results()
	for index := range results.Len() {
		if basic, ok := results.At(index).Type().Underlying().(*types.Basic); ok && basic.Kind() == types.Bool {
			return true
		}
	}
	return false
}

func typeParameter(t types.Type) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	_, ok := t.(*types.TypeParam)
	return ok
}

func (r *reader) targetParams(helper *node) []int {
	if !helper.api || helper.body == nil {
		return nil
	}
	var indexes []int
	ast.Inspect(helper.body, func(visited ast.Node) bool {
		c, ok := visited.(*ast.CallExpr)
		if !ok || len(c.Args) != 2 {
			return true
		}
		if fn := r.calledFunc(c); fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" {
			if index := slices.Index(helper.params, r.objectVar(c.Args[1])); index >= 0 && !slices.Contains(indexes, index) {
				indexes = append(indexes, index)
			}
		}
		return true
	})
	return indexes
}

func (r *reader) caseTests(tag, expression ast.Expr) []tested {
	if !r.errorValue(tag) {
		return r.errorTests(expression, 0, nil)
	}
	if variable := r.objectVar(expression); packageLevel(variable) && isErrorType(variable.Type()) {
		return []tested{{name: objectKey(variable)}}
	}
	if r.pass.TypesInfo.Types[expression].IsNil() {
		return nil
	}
	return []tested{{unread: "a case " + types.ExprString(expression) + " of a switch on " + types.ExprString(tag)}}
}

func (r *reader) switchesOnError(x *ast.TypeSwitchStmt) bool {
	var assert ast.Expr
	switch assign := x.Assign.(type) {
	case *ast.ExprStmt:
		assert = assign.X
	case *ast.AssignStmt:
		if len(assign.Rhs) == 1 {
			assert = assign.Rhs[0]
		}
	}
	if assertion, ok := ast.Unparen(assert).(*ast.TypeAssertExpr); ok {
		return r.errorValue(assertion.X)
	}
	return false
}

func calledText(site *program.CallSite) string {
	if site.Name != "" {
		return site.Name
	}
	return site.Call.Expr
}

func (r *reader) readsNotFound(n *node, name string) bool {
	if n == nil || name != notFoundName {
		return false
	}
	if _, named := r.notFoundReads[n.function()]; !named {
		return false
	}
	r.noRowsRead[n] = true
	return true
}

func (r *reader) holdsNoRows(name string) bool {
	return name == notFoundName || r.noRowsHeld[name]
}

func (r *reader) declaredCodes(pkg *program.Package, reads []program.Read) ([]code, bool) {
	var codes []code
	noRows := false
	for _, read := range reads {
		var held []code
		switch read.Kind {
		case program.ReadVar:
			name := pkg.Strings[read.Name]
			held = r.refusalVars[name]
			noRows = noRows || len(held) > 0 && r.holdsNoRows(name)
		case program.ReadBuilt:
			held = r.mappedTypes[pkg.Strings[read.Name]]
		case program.ReadEither:
			var either bool
			held, either = r.declaredCodes(pkg, read.Of)
			noRows = noRows || either
		}
		for _, each := range held {
			if each.refuses() {
				codes = unionCodes(codes, []code{each})
			}
		}
	}
	return codes, noRows
}
