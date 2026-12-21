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

// The mappings the census table names (Census.Mappings): each 4xx mapping an error writer makes of
// an error declared outside the module, and each unique violation a function on a route's walk
// answers with a refusal, which names the constraint it answers. A branch that maps by a test the
// census cannot read is a fault, as an unnamed mapping is: the census reads an error as a refusal
// only by the mappings it reads.

// uniqueViolation is Postgres's SQLSTATE of a unique violation, and pgErrorName the error type
// that carries it and the constraint it names.
const (
	uniqueViolation = "23505"
	pgErrorName     = pgxPath + "/pgconn.PgError"
)

// mappingRead is a 4xx mapping readMappings reads of an error declared outside the module: the
// function whose branch maps it, where, the error by "<path>.<name>", and the codes it answers.
type mappingRead struct {
	in    *node
	at    token.Pos
	err   string
	codes []code
}

// mappingUnread is a branch readMappings reads that answers codes for an error by tests it cannot
// read, as the source writes each.
type mappingUnread struct {
	in    *node
	at    token.Pos
	tests []string
	codes []code
}

// uniqueRead is a unique-violation test of a function on a route's walk whose branch answers a
// refusal: where, the constraints its condition names (none for one that names none), and the
// codes.
type uniqueRead struct {
	in          *node
	at          token.Pos
	constraints []string
	codes       []code
}

// mappingFaults are the faults of the mappings the census table names: each mapping of an error
// declared outside the module that no entry names, each branch that maps by a test the census
// cannot read, each unique violation whose test names no constraint or whose constraint no entry
// names, each entry that names no mapping the census reads; and each not-found read
// (Census.NotFoundReads) that names no function, or one that makes no value use of pgx.ErrNoRows.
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
					"it maps %s, declared outside the module, to %s, and the census table names no such mapping: name it in capabilitycensus.Stops' "+
						"Mappings with what makes the error and why the capability check's answer holds where the write meets it", read.err, each)})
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
					"comes from: test the constraint (ConstraintName == the constraint's name) and name the mapping in capabilitycensus.Stops' Mappings "+
					"by function, constraint and code", uniqueViolation, codesText(read.codes))})
			continue
		}
		for _, constraint := range read.constraints {
			for _, each := range sortedCodes(read.codes) {
				if !name(in, pgErrorName, constraint, each) {
					faults = append(faults, finding{at: read.at, check: checkMap, subject: in, message: fmt.Sprintf(
						"its unique-violation (%s) test of %s answers %s, and the census table names no such mapping: name it in capabilitycensus.Stops' "+
							"Mappings by function, constraint and code, with why no step meets that index where the capability check answers allowed", uniqueViolation, constraint, each)})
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

// entryFault is a finding of check about a census entry that names the function name: at its
// declaration where the program holds it, and otherwise at its package's clause.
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

// uniqueReads is each unique-violation test of a function of package api a route's walk or
// routeLayers' runs, whose branch answers a refusal: an if's condition or init, or a switch's case
// or tag, that holds the constant 23505 itself or through a helper of package api it calls.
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

// onWriteWalk reports whether a route's walk or routeLayers' runs n.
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

// testsUnique reports whether root holds the string constant 23505, or calls a helper of package
// api whose body does.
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

// constraintsOf is each constraint a conjunct of condition names: ConstraintName of a
// pgconn.PgError compared equal with a string constant.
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

// branchRefusals is each refusal code body, a branch of n's, answers: the codes it and the helpers
// it calls name (branchCodes), and the refusals its own statements make (madeIn).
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

// errorValue reports whether expression is an error and no nil.
func (r *reader) errorValue(expression ast.Expr) bool {
	value, ok := r.pass.TypesInfo.Types[expression]
	return ok && !value.IsNil() && value.Type != nil && isErrorType(value.Type)
}

// comparesError reports whether binary, an == or !=, compares an error with another value than
// nil.
func (r *reader) comparesError(binary *ast.BinaryExpr) bool {
	info := r.pass.TypesInfo
	if info.Types[binary.X].IsNil() || info.Types[binary.Y].IsNil() {
		return false
	}
	return r.errorValue(binary.X) || r.errorValue(binary.Y)
}

// callsValue reports whether c calls through a func value: a variable, a field, or a function
// literal called in place; not a conversion, a builtin or a method.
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

// answersBool reports whether a result of fn is a bool.
func answersBool(fn *types.Func) bool {
	results := fn.Signature().Results()
	for index := range results.Len() {
		if basic, ok := results.At(index).Type().Underlying().(*types.Basic); ok && basic.Kind() == types.Bool {
			return true
		}
	}
	return false
}

// typeParameter reports whether t is a type parameter or points to one.
func typeParameter(t types.Type) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	_, ok := t.(*types.TypeParam)
	return ok
}

// targetParams is the index of each parameter of helper, a function of package api, that its body
// tests an error against with errors.Is: what the error is tested for is the argument each call
// passes there.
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

// caseTests is what a case expression of a switch on tag tests an error for: on an error, the
// package-level error it names, and an unread test for any other value than nil; on any other
// tag, errorTests of the expression.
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

// switchesOnError reports whether a type switch switches on an error.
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

// calledText names what a call of a summary runs: its callee, or its function as the source
// writes it.
func calledText(site *program.CallSite) string {
	if site.Name != "" {
		return site.Name
	}
	return site.Call.Expr
}

// readsNotFound reports whether name, a package-level error n's body uses as a value, is
// pgx.ErrNoRows where the census table names n's function a read's own not-found
// (Census.NotFoundReads), and keeps that it is.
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

// holdsNoRows reports whether the package-level error name is pgx.ErrNoRows or holds it
// (readRefusalVars): its use as a value is a not-found, a stored row's rule wherever it is made.
func (r *reader) holdsNoRows(name string) bool {
	return name == notFoundName || r.noRowsHeld[name]
}

// declaredCodes is the codes of the refusals a package-level error's declared value holds, read
// off its package's summary, and whether one of them is pgx.ErrNoRows' or that of an error that
// holds it: a package-level error that makes a refusal or that a writer maps, itself, wrapped
// with %w or joined, and a built error of a type a writer maps.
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
