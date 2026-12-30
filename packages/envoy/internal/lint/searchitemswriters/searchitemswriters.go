// Package searchitemswriters holds the rule the search word counts rest on: every writer of
// search_items takes the search items lock (store's lockSearchItemsQuery) in its transaction before
// it writes, and none runs in a person's or an agent's write; a write of an item writes its row of
// search_items_queue instead, which the worker takes under that lock. The word counts
// (search_word_counts, kept by statement triggers on search_items and filled by a walk under the
// same lock) are exact only so (packages/envoy/ARCHITECTURE.md, Invariants).
//
// A write of search_items is a statement, as package sqltext folds it, that inserts into, deletes
// from, merges into, copies into, truncates or updates the table, wherever in the statement it
// sits (program.SearchItemsWriteStatement), or a pgx.Identifier that names it as the table a copy
// goes into (program.CopiesIntoSearchItems). The rule reads the non-test files of the module alone.
// It reads no write through a SQL function a migration defines, which no Go statement spells; no
// migration defines one that writes search_items.
//
// The lock is judged in the pass of each package. A function's writes run under the lock where its
// body, its function literals' included, names the store's constant lockSearchItemsQuery, or ends
// a call of a store function that takes the lock first, before its first write, or where it is
// unexported and every call of it in its package comes after its caller took the lock, or from a
// caller whose every call does, to any depth: the store's upsertSearchItems writes for the
// worker's batch and the fill's batch, each of which takes the lock first. A store function takes
// the lock first where its first statement calls the store's ExecLockWait with the constant as the
// statement it runs: the call as the statement, its one value, its one result or an if's init
// statement, so the function answers nothing before it holds the lock (the store's
// lockSearchItems). One whose ExecLockWait is on a branch or after another statement, or runs
// another statement, such as the BM25 fill's row lock or the lock's SQL spelled out, takes no lock
// its callers count. It reads the order the names and the calls come in, not transactions: that
// the lock and the write share one is the store's code to keep, which its own tests read. An
// exported function or method that writes takes the lock itself, since a caller outside its
// package cannot; so does a function no call of its package names, such as one only handed as a
// value, and a function literal that a package-level declaration holds. A constant of that name in
// another package, and the lock's SQL spelled out, are not the lock. Writers names the writers the
// rule must see write, so it cannot pass by seeing nothing, and the store's constant gone is
// reported too.
//
// LockExemptions names offline writers by file and function, with the reason they need no lock.
// It exempts only their own writes from the lock check, never a caller or a route that reaches
// them. An entry whose exact file and function no longer writes search_items is reported.
//
// The routes are judged in each root pass (a main package, a test package) whose closure holds
// package api, over the server program as package program summarises it: no route the server
// mounts with its test hooks in (package routes) reaches a write of search_items from its handler,
// through any call it makes, any function it hands a call and any goroutine it starts, as package
// program resolves each, but past the functions Stops names, each with why the writes past it run
// in no person's or agent's write. A stop whose function is gone, that no route reaches any more,
// or past which the rule sees no write of search_items, is reported.
package searchitemswriters

import (
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each unexempted write of search_items outside the search items lock, every write
// a route reaches, and each stale entry of Writers, Stops and LockExemptions.
var Analyzer = newAnalyzer(Census{Writers: Writers, Stops: Stops, LockExemptions: LockExemptions})

// Census is what the rule judges by: the module's own writers, route stops and lock exemptions.
type Census struct {
	Writers        []Function
	Stops          []Stop
	LockExemptions []LockExemption
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "searchitemswriters",
		Doc:      "reports an unexempted write of search_items outside the search items lock (store's lockSearchItemsQuery), a write a route's handler reaches past searchitemswriters.Stops, and a stale entry of searchitemswriters.Writers, searchitemswriters.Stops or searchitemswriters.LockExemptions",
		Requires: []*analysis.Analyzer{sqltext.Analyzer, program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			judgeLocks(pass, census.Writers, census.LockExemptions)
			judgeRoutes(pass, census.Stops)
			return nil, nil
		},
	}
}

// Function is a function of the module: the file, relative to packages/envoy, whose package
// declares it, and its name there, "F" or "Recv.M".
type Function struct {
	File, Name string
}

// Stop is a function the route walk does not follow, with why the writes past it run in no
// person's or agent's write.
type Stop struct {
	Function
	Reason string
}

// LockExemption permits one function to write without the lock, but never on a route's path.
type LockExemption struct {
	Function
	Reason string
}

// Writers are the writers of search_items the rule must see write: the worker's batch, which takes
// the lock itself, and the upsert that the worker's batch and the fill's batch call under it. If a
// rename or a refactor hid them from the rule, it would pass by seeing nothing.
var Writers = []Function{
	{"internal/dispatch/store/search_items_worker.go", "DrainSearchItemsQueueIn"},
	{"internal/dispatch/store/search_items.go", "upsertSearchItems"},
}

// LockExemptions names offline writers whose disjoint shards run without a serving process.
var LockExemptions = []LockExemption{
	{Function{"loadtest/copy_search_items.go", "copySearchShard.write"}, "offline copy writes disjoint key-range shards while search_items_word_counts_insert is paused; writeSearchTerms rebuilds counts before the copy is ready"},
}

// Stops are the functions the route walk does not follow.
var Stops = []Stop{
	// A search, a related-item check and the near-copy gate drain the queue first where the
	// process runs no worker (Deps.SearchItemsWorkerRuns false), which every server a test builds
	// is and no deployment is (cmd/dispatch sets it): the drain is the worker's own batch
	// (store.DrainSearchItemsQueue), under the lock, on a context of its own.
	{Function{"internal/dispatch/api/search_bm25.go", "server.drainSearchItemsBeforeSearch"}, "the worker's batch, run only where no worker runs, which no deployment is"},
}

const (
	// storePackage declares lockConstant, the statement of the search items lock, and lockWait,
	// the function the store runs a lock's statement through.
	storePackage = report.ModulePath + "/internal/dispatch/store"
	lockConstant = "lockSearchItemsQuery"
	lockWait     = "ExecLockWait"
)

// rule is what a writer the rule refuses is told: the rule, and why the word counts need it.
const rule = "Every writer of search_items takes the search items lock (store.lockSearchItemsQuery) in its transaction before it writes, and none runs in a person's or an agent's write: " +
	"a write of an item writes its row of search_items_queue, which the worker takes under that lock. " +
	"The word counts the term picker reads (search_word_counts, kept by triggers on search_items, filled by a walk under the same lock) are exact only so (packages/envoy/ARCHITECTURE.md, Invariants)"

// writer is one function the lock is judged in, with what its own body does: where it writes
// search_items, where it first holds the store's lock (names its constant, or ends a call of a
// function that takes it first), and each call of a function of its package, in source order.
type writer struct {
	// name is a declared function's name (astread.FuncName), or the name of the package-level
	// value whose declaration holds a function literal.
	name string
	// fn is the declared function; nil for a literal, which no call names.
	fn       *types.Func
	exported bool
	writes   []write
	lockAt   token.Pos
	calls    []call
}

// write is one write of search_items: where it is and what it writes.
type write struct {
	at        token.Pos
	statement string
}

// call is one call of a function of the writer's package, and where it is.
type call struct {
	callee *types.Func
	at     token.Pos
}

// callSite is one call of a function, by the writer whose body holds it.
type callSite struct {
	caller *writer
	at     token.Pos
}

// judgeLocks reports, in the pass of each package of the module, each function of its non-test
// files that writes search_items outside the search items lock, each entry of census in the
// package that the rule no longer sees write, and, in the store's pass, the lock's constant gone.
func judgeLocks(pass *analysis.Pass, census []Function, exemptions []LockExemption) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	var lock types.Object
	var wait *types.Func
	if pass.Pkg.Path() == storePackage {
		if constant, ok := pass.Pkg.Scope().Lookup(lockConstant).(*types.Const); ok {
			lock = constant
		}
		wait, _ = pass.Pkg.Scope().Lookup(lockWait).(*types.Func)
	}
	locksFirst := map[*types.Func]bool{}
	if lock != nil && wait != nil {
		for _, file := range folded.Files {
			if file.Test {
				continue
			}
			for _, declared := range file.Syntax.Decls {
				decl, ok := declared.(*ast.FuncDecl)
				if !ok || decl.Body == nil || len(decl.Body.List) == 0 || !takesTheLock(pass.TypesInfo, decl.Body.List[0], wait, lock) {
					continue
				}
				if fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
					locksFirst[fn] = true
				}
			}
		}
	}
	read := func(body ast.Node, name string, fn *types.Func, exported bool) *writer {
		w := &writer{name: name, fn: fn, exported: exported}
		holds := func(at token.Pos) {
			if !w.lockAt.IsValid() || at < w.lockAt {
				w.lockAt = at
			}
		}
		ast.Inspect(body, func(node ast.Node) bool {
			if c, ok := node.(*ast.CallExpr); ok {
				if callee := calledFunction(pass.TypesInfo, c); callee != nil && callee.Pkg() == pass.Pkg {
					w.calls = append(w.calls, call{callee: callee, at: c.Pos()})
					if locksFirst[callee] {
						holds(c.End())
					}
				}
			}
			if ident, ok := node.(*ast.Ident); ok && lock != nil && pass.TypesInfo.Uses[ident] == lock {
				holds(ident.Pos())
				return false
			}
			if program.CopiesIntoSearchItems(pass.TypesInfo, folded, node) {
				w.writes = append(w.writes, write{at: node.Pos(), statement: "a copy into search_items"})
				return false
			}
			expression, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := folded.Text(expression)
			if !ok {
				return true
			}
			if statement := sqltext.Collapse(text); program.SearchItemsWriteStatement.MatchString(statement) {
				w.writes = append(w.writes, write{at: expression.Pos(), statement: statement})
			}
			return false
		})
		return w
	}
	var writers []*writer
	files := map[string]*ast.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		if site, ok := report.SiteOf(pass, file.Syntax.Package); ok {
			files[site.Path] = file.Syntax
		}
		for _, declared := range file.Syntax.Decls {
			switch decl := declared.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					fn, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
					writers = append(writers, read(decl.Body, astread.FuncName(decl), fn, decl.Name.IsExported()))
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					values, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for index, value := range values.Values {
						name := values.Names[min(index, len(values.Names)-1)].Name
						ast.Inspect(value, func(node ast.Node) bool {
							literal, ok := node.(*ast.FuncLit)
							if !ok {
								return true
							}
							writers = append(writers, read(literal.Body, name, nil, false))
							return false
						})
					}
				}
			}
		}
	}
	if pass.Pkg.Path() == storePackage && lock == nil && len(files) > 0 {
		report.Absence(pass, token.NoPos, "store's %s, the statement of the lock every writer of search_items takes, is gone, so the rule sees no writer take it: point the rule at its replacement", lockConstant)
	}

	callers := map[*types.Func][]callSite{}
	for _, w := range writers {
		for _, c := range w.calls {
			callers[c.callee] = append(callers[c.callee], callSite{caller: w, at: c.at})
		}
	}
	// heldByCallers is whether every call of w runs under the lock; a writer still being read
	// further up the same chain of callers counts as not, so a cycle proves nothing.
	const reading, held, notHeld = 1, 2, 3
	state := map[*writer]int{}
	var heldByCallers func(w *writer) bool
	heldByCallers = func(w *writer) bool {
		switch state[w] {
		case held:
			return true
		case reading, notHeld:
			return false
		}
		state[w] = reading
		var sites []callSite
		if w.fn != nil {
			sites = callers[w.fn]
		}
		ok := w.fn != nil && !w.exported && len(sites) > 0
		for _, site := range sites {
			if !ok {
				break
			}
			if site.caller.lockAt.IsValid() && site.caller.lockAt < site.at {
				continue
			}
			ok = heldByCallers(site.caller)
		}
		state[w] = notHeld
		if ok {
			state[w] = held
		}
		return ok
	}
	seen := map[string]bool{}
	exempt := map[Function]bool{}
	for _, entry := range exemptions {
		exempt[entry.Function] = true
	}
	seenExempt := map[Function]bool{}
	for _, w := range writers {
		if len(w.writes) == 0 {
			continue
		}
		seen[w.name] = true
		if site, ok := report.SiteOf(pass, w.writes[0].at); ok {
			entry := Function{File: site.Path, Name: w.name}
			if exempt[entry] {
				seenExempt[entry] = true
				continue
			}
		}
		if w.lockAt.IsValid() && w.lockAt < w.writes[0].at {
			continue
		}
		if heldByCallers(w) {
			continue
		}
		report.Reportf(pass, w.writes[0].at, "%s writes search_items outside the search items lock: %q. %s. Take the lock first, in the store's own statement, or write a queue row instead",
			w.name, w.writes[0].statement, rule)
	}
	if len(files) == 0 {
		return
	}
	for _, entry := range census {
		if program.PackageOf(entry.File) != pass.Pkg.Path() || seen[entry.Name] {
			continue
		}
		function := entry.Name[strings.LastIndex(entry.Name, ".")+1:]
		report.Absence(pass, astread.DeclarationOf(files[entry.File], function), "searchitemswriters.Writers names %s, which the rule no longer sees write search_items: point the census at the writer that does now, or teach the rule to see it", entry.Name)
	}
	for _, entry := range exemptions {
		if program.PackageOf(entry.File) != pass.Pkg.Path() || seenExempt[entry.Function] {
			continue
		}
		function := entry.Name[strings.LastIndex(entry.Name, ".")+1:]
		report.Absence(pass, astread.DeclarationOf(files[entry.File], function), "searchitemswriters.LockExemptions names %s, which the rule no longer sees write search_items: point the census at the writer that does now, or remove the exemption", entry.Name)
	}
}

// takesTheLock is whether statement, as it runs, calls the store's wait (ExecLockWait) on the
// lock's constant before anything else of it: as the statement, its one value, its one result or
// the init statement of an if.
func takesTheLock(info *types.Info, statement ast.Stmt, wait *types.Func, lock types.Object) bool {
	var value ast.Expr
	switch s := statement.(type) {
	case *ast.ExprStmt:
		value = s.X
	case *ast.AssignStmt:
		if len(s.Rhs) == 1 {
			value = s.Rhs[0]
		}
	case *ast.ReturnStmt:
		if len(s.Results) == 1 {
			value = s.Results[0]
		}
	case *ast.IfStmt:
		return takesTheLock(info, s.Init, wait, lock)
	}
	c, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok || len(c.Args) < 3 || calledFunction(info, c) != wait {
		return false
	}
	query, ok := ast.Unparen(c.Args[2]).(*ast.Ident)
	return ok && info.Uses[query] == lock
}

// calledFunction is the function or method a call names, its generic origin, or nil for a call
// of a function value, a conversion or a builtin.
func calledFunction(info *types.Info, c *ast.CallExpr) *types.Func {
	fun := ast.Unparen(c.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	var object types.Object
	switch named := fun.(type) {
	case *ast.Ident:
		object = info.Uses[named]
	case *ast.SelectorExpr:
		object = info.Uses[named.Sel]
	}
	if fn, ok := object.(*types.Func); ok {
		return fn.Origin()
	}
	return nil
}

// reach is how the route walk first reached a function: the function that calls it or hands it on,
// nil for a route's handler, and the route.
type reach struct {
	from  *program.Func
	route string
}

// judgeRoutes reports, in each root pass whose closure holds package api, each write of
// search_items a route's handler reaches past stops, and each entry of stops the rule no longer
// sees as it says.
func judgeRoutes(pass *analysis.Pass, stops []Stop) {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return
	}
	p := result.Program()
	if p.Package(routes.APIPackage) == nil {
		return
	}
	program.ReportUnread(pass, result.Routes, "what serves the route", routes.FieldMethod, routes.FieldPattern, routes.FieldHandler)
	stopped := map[*program.Func]bool{}
	for _, stop := range stops {
		fn, pkg := p.Declaration(stop.File, stop.Name)
		switch {
		case pkg == nil:
		case fn == nil:
			program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which searchitemswriters.Stops names as a stop of the route walk: point the census at its replacement, or take it off",
				pkg.Name, stop.Name)
		default:
			stopped[fn] = true
		}
	}
	reached := map[*program.Func]reach{}
	met := map[*program.Func]bool{}
	var queue []*program.Func
	visit := func(fn, from *program.Func, route string) {
		if stopped[fn] {
			met[fn] = true
			return
		}
		if _, ok := reached[fn]; ok {
			return
		}
		reached[fn] = reach{from: from, route: route}
		queue = append(queue, fn)
	}
	for _, route := range result.Routes.Routes() {
		if handler := p.Handler(route.Declaration); handler != nil {
			visit(handler, nil, route.Name())
		}
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		for _, call := range fn.Calls {
			for callee := range callees(call) {
				visit(callee, fn, reached[fn].route)
			}
		}
	}
	for _, fn := range p.Functions {
		at, ok := reached[fn]
		if !ok {
			continue
		}
		for _, statement := range fn.Function.Statements {
			if statement.Kinds&program.SearchItemsWrite == 0 {
				continue
			}
			program.Report(pass, fn.Package.Site(statement.At), "%s writes search_items, and the route %s reaches it (%s). %s. "+
				"Write a queue row for the worker instead, or, where the write runs in no person's or agent's write, name the function past which it does in searchitemswriters.Stops with the reason",
				fn.Name, at.route, path(fn, reached), rule)
		}
	}
	for _, stop := range stops {
		fn, pkg := p.Declaration(stop.File, stop.Name)
		switch {
		case fn == nil:
		case !met[fn]:
			program.Report(pass, program.Stale(fn, pkg), "searchitemswriters.Stops names %s, which no route's handler reaches any more, so its reason (%s) holds of no route: take it off",
				fn.Name, stop.Reason)
		case !writesPast(fn):
			program.Report(pass, program.Stale(fn, pkg), "searchitemswriters.Stops names %s, past which the rule sees no write of search_items, so its reason (%s) stops nothing: take it off, or teach the rule to see the write it stops",
				fn.Name, stop.Reason)
		}
	}
}

// callees is each function a call runs or is handed: what it names or runs through a variable or
// field, each function passed to it, and each function the closure stores in a variable or field
// passed to it. A call of a go statement is one too, its goroutine started by the route.
func callees(call *program.CallSite) iter.Seq[*program.Func] {
	return func(yield func(*program.Func) bool) {
		for fn := range call.Targets() {
			if !yield(fn) {
				return
			}
		}
		for _, fn := range call.Handed {
			if !yield(fn) {
				return
			}
		}
	}
}

// path is the chain of calls by which the route walk reached fn, from the route's handler.
func path(fn *program.Func, reached map[*program.Func]reach) string {
	var chain []string
	for at := fn; at != nil; at = reached[at].from {
		chain = append(chain, at.Name)
	}
	slices.Reverse(chain)
	return strings.Join(chain, " -> ")
}

// writesPast is whether a walk from fn, through every call and every function handed on, with no
// stop, reaches a write of search_items.
func writesPast(fn *program.Func) bool {
	seen := map[*program.Func]bool{fn: true}
	queue := []*program.Func{fn}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		for _, statement := range at.Function.Statements {
			if statement.Kinds&program.SearchItemsWrite != 0 {
				return true
			}
		}
		for _, call := range at.Calls {
			for callee := range callees(call) {
				if !seen[callee] {
					seen[callee] = true
					queue = append(queue, callee)
				}
			}
		}
	}
	return false
}
