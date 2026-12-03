// Package senderlocks holds the rule that the mention sender's claim model names every function
// that takes the sender's lock: the keys of mentionSenderLockSites, the census of
// internal/dispatch/api/comment_mention_lock_sites_test.go, are exactly the functions and methods
// of package api that call Lock on mentionSender.mu (internal/dispatch/api/comment_mention_sender.go),
// and park, whose Lock parkGate holds at its gate, is a lane's.
//
// The claim model (comment_mention_claim_model_test.go) reads a lock's caller off the stack by its
// function's name (cmCaller), and parkGate reads park's the same way (lockCaller, parkLockSite),
// so the census must name those functions as their frames name them. A lock the model does not
// know of makes it panic, and only in the claim model's own job, which the
// lane:envoy_go_claim_model label gates; this rule refuses the miss in every vet run instead. It
// reads each lock through any value of the sender's type, or through a local variable that holds
// the mutex, and refuses:
//
//   - a census key that no function taking the lock has, and a function taking it that the census
//     does not name;
//   - a lock whose frame the model reads under no function's name: one in a function literal
//     (its frame is funcN, or N inside another literal), in the body of a range over a function
//     (F-rangeN), in a generic function (F[...]), or deferred or started on a goroutine (the
//     compiler's wrapper frame);
//   - the mutex used anywhere the rule cannot follow it: handed to a call, its method taken as a
//     value, or any use but a Lock, an Unlock, a write of it, or a copy into a local variable;
//   - a census whose park is not a lane's.
//
// The census is a test file's, so the rule is judged in the pass of package api whose files hold
// its test files, and reads the package's non-test files as the source; the package's plain pass
// reports nothing.
package senderlocks

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each function of package api that takes the mention sender's lock and
// mentionSenderLockSites does not name, each name it holds that no such function has, each lock
// whose frame the claim model cannot name, each use of the mutex the rule cannot follow, and a
// park that is not a lane's.
var Analyzer = &analysis.Analyzer{
	Name: "senderlocks",
	Doc:  "reports a function of internal/dispatch/api that takes mentionSender.mu and mentionSenderLockSites does not name, a name of that census no such function has, a lock whose frame the claim model reads under no function's name, a use of the mutex the rule cannot follow, and a park that is not a lane's",
	Run:  run,
}

const (
	// apiPackage is the package whose source and test files the rule reads.
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	// census is the test file's variable that names the lock sites.
	census = "mentionSenderLockSites"
	// sender is the type whose mutex field, mutex, the census is of.
	sender = "mentionSender"
	mutex  = "mu"
	// parkSite is the test files' constant that names park's lock site, and laneSite the constant
	// of a lock site that only a lane goroutine calls.
	parkSite = "parkLockSite"
	laneSite = "lockSiteLane"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	var files []*ast.File
	var rows ast.Expr
	tests := false
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
			continue
		}
		tests = true
		if value := packageValue(file, census); value != nil {
			rows = value
		}
	}
	if !tests {
		return nil, nil
	}
	if rows == nil {
		report.Absence(pass, token.NoPos, "no test file of package api declares %s, so nothing holds the claim model's names of the sender's lock sites to the source", census)
		return nil, nil
	}
	listed, ok := censusEntries(pass, rows)
	if !ok {
		return nil, nil
	}
	senderMutex := senderMutexOf(pass.Pkg)
	if senderMutex == nil {
		report.Absence(pass, token.NoPos, "package api declares no %s with a %s field, so %s names the lock sites of no lock", sender, mutex, census)
		return nil, nil
	}
	judgeLaneOfPark(pass, rows, listed)

	reading := newSource(pass, files, senderMutex)
	sites := map[string]token.Pos{}
	var siteOrder []string
	for _, expr := range reading.exprs {
		if !reading.isMutex(expr) {
			continue
		}
		use := reading.usage(expr)
		switch {
		case use.escapes:
			report.Reportf(pass, expr.Pos(), "the sender's lock is used where the rule cannot follow it, so a Lock through it would take the lock under a frame the claim model does not know of: lock %s.%s itself, or through a local variable that holds it",
				sender, mutex)
		case use.lock != nil:
			name, unnamed := reading.frame(use.lock)
			if unnamed != "" {
				report.Reportf(pass, use.lock.Pos(), "%s", unnamed)
				continue
			}
			if _, seen := sites[name]; !seen {
				sites[name] = use.lock.Pos()
				siteOrder = append(siteOrder, name)
			}
		}
	}
	if len(sites) == 0 {
		report.Absence(pass, senderMutex.Pos(), "the rule finds no Lock of %s.%s, so %s names the lock sites of no lock it reads", sender, mutex, census)
	}
	for _, entry := range listed {
		if _, takes := sites[entry.name]; !takes {
			report.Reportf(pass, entry.at, "%s names %q, and no function of that name takes the sender's lock: drop the entry, or name the function that takes it now",
				census, entry.name)
		}
	}
	for _, name := range siteOrder {
		if !slices.ContainsFunc(listed, func(entry listedSite) bool { return entry.name == name }) {
			report.Reportf(pass, sites[name], "%q takes the sender's lock and %s does not name it: the claim model reads the lock's caller by its frame's name (cmCaller) and panics on a name it does not know, so add it with the goroutine that calls it",
				name, census)
		}
	}
	return nil, nil
}

// listedSite is one entry of the census: the function it names, where, and its lock site.
type listedSite struct {
	name  string
	at    token.Pos
	value ast.Expr
}

// censusEntries is each entry of the census, a map literal keyed by the functions' names. A
// census or an entry in a form the rule cannot read is reported where it is, never passed over,
// and ok is false when the census itself is such.
func censusEntries(pass *analysis.Pass, rows ast.Expr) (listed []listedSite, ok bool) {
	literal, ok := rows.(*ast.CompositeLit)
	if !ok {
		report.Reportf(pass, rows.Pos(), "%s is no composite literal, so the rule cannot read the functions it names", census)
		return nil, false
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a function's name and its lock site", census)
			continue
		}
		key := pass.TypesInfo.Types[pair.Key].Value
		if key == nil || key.Kind() != constant.String {
			report.Reportf(pass, pair.Key.Pos(), "an entry of %s whose key the rule cannot read as a string constant", census)
			continue
		}
		listed = append(listed, listedSite{name: constant.StringVal(key), at: pair.Key.Pos(), value: pair.Value})
	}
	return listed, true
}

// judgeLaneOfPark reports a census whose entry for park, the function parkLockSite names, is not
// lockSiteLane: parkGate holds park's Lock as a lane goroutine's.
func judgeLaneOfPark(pass *analysis.Pass, rows ast.Expr, listed []listedSite) {
	park, parkOK := pass.Pkg.Scope().Lookup(parkSite).(*types.Const)
	lane, laneOK := pass.Pkg.Scope().Lookup(laneSite).(*types.Const)
	if !parkOK || !laneOK || park.Val().Kind() != constant.String {
		report.Reportf(pass, rows.Pos(), "the test files of package api declare no string constant %s and constant %s, so the rule cannot read whose lock parkGate holds", parkSite, laneSite)
		return
	}
	name := constant.StringVal(park.Val())
	for _, entry := range listed {
		if entry.name != name {
			continue
		}
		value := pass.TypesInfo.Types[entry.value].Value
		if value == nil || value.Kind() != lane.Val().Kind() || !constant.Compare(value, token.EQL, lane.Val()) {
			report.Reportf(pass, entry.at, "parkGate holds the Lock of %q, which %s does not name as %s, a lane goroutine's", name, census, laneSite)
		}
		return
	}
	report.Reportf(pass, rows.Pos(), "parkGate holds the Lock of %q, which %s does not name as %s, a lane goroutine's", name, census, laneSite)
}

// senderMutexOf is the mu field of pkg's mentionSender, or nil.
func senderMutexOf(pkg *types.Package) *types.Var {
	named, ok := pkg.Scope().Lookup(sender).(*types.TypeName)
	if !ok {
		return nil
	}
	fields, ok := named.Type().Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for field := range fields.Fields() {
		if field.Name() == mutex {
			return field
		}
	}
	return nil
}

// packageValue is the value of the package-level variable name that file declares one name to
// one value, or nil.
func packageValue(file *ast.File, name string) ast.Expr {
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != len(value.Values) {
				continue
			}
			for index, declared := range value.Names {
				if declared.Name == name {
					return value.Values[index]
				}
			}
		}
	}
	return nil
}

// source is the package's non-test files as the rule reads them: each node's parent, every
// selector and identifier in source order, every function literal, and the local variables that
// hold the sender's mutex.
type source struct {
	info     *types.Info
	pkg      *types.Package
	mutex    *types.Var
	parents  map[ast.Node]ast.Node
	exprs    []ast.Expr
	literals []*ast.FuncLit
	aliases  map[types.Object]bool
}

func newSource(pass *analysis.Pass, files []*ast.File, senderMutex *types.Var) *source {
	s := &source{
		info:    pass.TypesInfo,
		pkg:     pass.Pkg,
		mutex:   senderMutex,
		parents: map[ast.Node]ast.Node{},
		aliases: map[types.Object]bool{},
	}
	for _, file := range files {
		var stack []ast.Node
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if len(stack) > 0 {
				s.parents[node] = stack[len(stack)-1]
			}
			stack = append(stack, node)
			switch node := node.(type) {
			case *ast.SelectorExpr:
				s.exprs = append(s.exprs, node)
			case *ast.Ident:
				s.exprs = append(s.exprs, node)
			case *ast.FuncLit:
				s.literals = append(s.literals, node)
			}
			return true
		})
	}
	for changed := true; changed; {
		changed = false
		for _, expr := range s.exprs {
			if alias := s.usage(expr).alias; s.isMutex(expr) && alias != nil && !s.aliases[alias] {
				s.aliases[alias], changed = true, true
			}
		}
	}
	return s
}

// local is the local variable expr names, an assignment's or declaration's left side, or nil.
func (s *source) local(expr ast.Expr) *types.Var {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	object := s.info.Defs[ident]
	if object == nil {
		object = s.info.Uses[ident]
	}
	variable, ok := object.(*types.Var)
	if !ok || variable.IsField() || variable.Parent() == nil || variable.Parent() == s.pkg.Scope() {
		return nil
	}
	return variable
}

// isMutex is whether expr is the sender's mutex: a selection of the field, or a local variable
// that holds it.
func (s *source) isMutex(expr ast.Expr) bool {
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		selection := s.info.Selections[expr]
		return selection != nil && selection.Obj() == s.mutex
	case *ast.Ident:
		return s.aliases[s.info.Uses[expr]]
	}
	return false
}

// use is what an expression of the sender's mutex is used for: the call that locks it, the local
// variable it is the value of, or, when escapes is false and neither is set, an Unlock or a write
// of the field or the variable.
type use struct {
	lock    *ast.CallExpr
	alias   *types.Var
	escapes bool
}

func (s *source) usage(expr ast.Expr) use {
	parent := s.parents[expr]
	for paren, ok := parent.(*ast.ParenExpr); ok; paren, ok = parent.(*ast.ParenExpr) {
		expr, parent = paren, s.parents[paren]
	}
	switch parent := parent.(type) {
	case *ast.SelectorExpr:
		call, called := s.parents[parent].(*ast.CallExpr)
		switch {
		case parent.X != expr || !called || call.Fun != parent:
		case parent.Sel.Name == "Lock":
			return use{lock: call}
		case parent.Sel.Name == "Unlock":
			return use{}
		}
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, expr) {
			return use{}
		}
		if index := slices.Index(parent.Rhs, expr); index >= 0 && len(parent.Lhs) == len(parent.Rhs) {
			if ident, ok := parent.Lhs[index].(*ast.Ident); ok && ident.Name == "_" {
				return use{}
			}
			if variable := s.local(parent.Lhs[index]); variable != nil {
				return use{alias: variable}
			}
		}
	case *ast.ValueSpec:
		if index := slices.Index(parent.Values, expr); index >= 0 && len(parent.Names) == len(parent.Values) {
			if variable := s.local(parent.Names[index]); variable != nil {
				return use{alias: variable}
			}
		}
	}
	return use{escapes: true}
}

// enclosing is the function literal or declaration node is in, nil at the package level.
func (s *source) enclosing(node ast.Node) ast.Node {
	for node = s.parents[node]; node != nil; node = s.parents[node] {
		switch node.(type) {
		case *ast.FuncLit, *ast.FuncDecl:
			return node
		}
	}
	return nil
}

// declared is the name of the declared function node is in.
func (s *source) declared(node ast.Node) string {
	for node = s.enclosing(node); node != nil; node = s.enclosing(node) {
		if function, ok := node.(*ast.FuncDecl); ok {
			return function.Name.Name
		}
	}
	return "a package-level declaration"
}

// literalFrame is the last part of the compiler's name for literal, which the model reads as its
// frame (cmCaller): funcN for the Nth literal of a declared function, N for the Nth of another
// literal, counted in source order.
func (s *source) literalFrame(literal *ast.FuncLit) string {
	owner, n := s.enclosing(literal), 0
	for _, other := range s.literals {
		if s.enclosing(other) == owner && other.Pos() <= literal.Pos() {
			n++
		}
	}
	if _, nested := owner.(*ast.FuncLit); nested {
		return strconv.Itoa(n)
	}
	return "func" + strconv.Itoa(n)
}

// frame is the declared function whose frame the model reads for a lock at call, or why it reads
// none.
func (s *source) frame(call *ast.CallExpr) (name, unnamed string) {
	switch s.parents[call].(type) {
	case *ast.DeferStmt:
		return "", "a deferred Lock in " + s.declared(call) + " runs in the compiler's wrapper frame (deferwrapN), which the claim model reads as no function's and panics on; lock in a statement of its own"
	case *ast.GoStmt:
		return "", "a Lock started on a goroutine in " + s.declared(call) + " runs in the compiler's wrapper frame (gowrapN), which the claim model reads as no function's and panics on; lock in a named function the goroutine calls"
	}
	child := ast.Node(call)
	for node := s.parents[call]; node != nil; child, node = node, s.parents[node] {
		switch node := node.(type) {
		case *ast.FuncLit:
			return "", "a function literal in " + s.declared(node) + " takes the sender's lock: the claim model reads its frame as " +
				s.literalFrame(node) + " (cmCaller), which names no function, and panics; take the lock in a named function"
		case *ast.RangeStmt:
			if child != node.Body {
				continue
			}
			switch over := s.info.TypeOf(node.X); {
			case over == nil || over.Underlying() == types.Typ[types.Invalid]:
				return "", "a range in " + s.declared(node) + " over a value whose type the rule cannot read takes the sender's lock " +
					"in its body, which runs as a function of its own when the range is over a function"
			case isSignature(over):
				return "", "a range over a function in " + s.declared(node) + " takes the sender's lock in its body, " +
					"which runs as a function of its own (" + s.declared(node) + "-rangeN); take the lock in a named function"
			}
		case *ast.FuncDecl:
			if node.Type.TypeParams.NumFields() > 0 {
				return "", "a generic function, " + node.Name.Name + ", takes the sender's lock: its frame is named " +
					node.Name.Name + "[...], which the claim model reads as ] (cmCaller), names no function, and panics; " +
					"take the lock in a function that is not generic"
			}
			return node.Name.Name, ""
		}
	}
	return "", "a Lock outside every function"
}

// isSignature is whether a value of type t is a function, which a range runs its body in as a
// function of its own.
func isSignature(t types.Type) bool {
	_, ok := t.Underlying().(*types.Signature)
	return ok
}
