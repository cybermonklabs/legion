// Package capabilitycensus holds the capability route (POST /api/v2/me/capability-checks) to every
// rule a write it answers for runs. It covers each route a step can be planned for: each binding of
// the going catalogue's goingtools.WritesV2, and each mounted /api/v2 route other than a GET with a
// CLI binding (a GET binding plans a NO_DECLARATION gap). For each, every rule the walk reaches
// from the route's handler (inventory says what a rule and the walk are) must be reached from the
// judge declareCapabilityJudge names for that route, and every rule it reaches from routeLayers
// must be reached from judgeStep, and from the judge of the row of routeLayerTable whose wrap
// reaches it (layers.go); a covered route that no judge names, and a judge's route that is not
// covered, are reported too. Each rule a judge does not name at-call must have a state in the
// verdict matrix (matrix.go).
//
// The comparison is static, and per route, or per binding where the route's declared judge returns
// one of several judges from branches that the write tests the same way (bindings.go): each such
// judge is held to the rules of the branch of the write it answers for, and a binding stop
// (Census.BindingStops) leaves out of a binding's walk the functions another branch stores in the
// transition it hands a shared executor, as far as the census checks that each branch hands it a
// transition of its own (binding_stops.go). A predicate that a shared helper runs for some calls of
// a route counts for every call of it, and a rule the handler makes inline is reached from the
// handler alone, so it is reported until it moves into a predicate that the handler and the judge
// both call. A refusal is read where its status is written and where an error reaches a refusal
// writer (sink.go): a status the census cannot read, and an error it cannot follow to where it
// was made, is a refusal with an unread code. A read's not-found is a refusal too: each function
// that returns the error of a pgx read of one row, or hands it a writer itself, makes a 404 of the
// code the writers answer pgx.ErrNoRows with, which the judge reaches by calling the same read,
// or a site stop of Stops pins by function with its reason (a path target, or a body-named row
// readStepTargets judges). A value use of pgx.ErrNoRows, or of a package-level error of the module
// that holds it, is a 404 of its function in the same way, but where Stops names the function a
// read's own not-found (Census.NotFoundReads). An access predicate's not-found counts as a rule
// except where it is the read of a target readStepTargets judges, a site stop with that reason too.
//
// A refusal of an error is read by the writers' mappings (readMappings), so the census reads each
// mapping or reports it: a writer's branch whose test it cannot read, a 4xx mapping of an error
// declared outside the module that Stops does not name with its reason, and a unique violation a
// route's walk answers with a refusal whose constraint its test and Stops do not both name
// (mappings.go).
//
// The rule is judged in the pass of package api whose files hold its test files: that pass holds
// the package's non-test files, which the census reads from their syntax, and the verdict matrix's
// files. Every other package of the program is read from its summary (package program), which
// keeps what the census reads of each function of the module (program.CensusSite) and the codes
// apicode declares; the route table is package routes'. The package's plain pass reports nothing
// beyond table read faults and exports cmd/dispatch's served tables as an analysis fact.
//
// Stops, declared in internal/dispatch/api's ignored capability_census*.go files, is the census of
// where the rule stops, each entry with its reason; an entry that names a function the program
// does not hold, or a route the census does not cover, is reported at the package clause of the
// package it names, so a rename cannot leave one behind. Each entry holds
// only what its reason was written for: a site stop the refusals of its code its function makes,
// by their count, and a walk or a route stop the lines Census.Held pins for it, the refusals in and
// beneath the function it names and that function's callers among them. A stop whose holdings
// differ from its pins is reported, so a refusal or a caller added beneath a stop is a fault until
// a judge reaches it or the pins hold it. A walk or a route stop whose reason is that the refusals
// beneath it never reach the answer (Drops) holds besides only while its function's signature can
// carry no error out (drops), pins each panic and channel send of a value that can hold an error in
// its function's own body (leaves) and each write beneath it (writes.go), and counts each refusal
// its own body makes at a sink as a rule all the same, since a status it writes is the answer.
//
// After an edit of a table file alone, run //packages/envoy:code_rules_vet, or go vet with a fresh
// GOCACHE. go vet's cache key leaves those files out, so it can repeat the result from before the
// edit.
//
// Every walk but the pin walk of Census.DepsReads, which follows the functions main stores in the
// fields it wires in and reads beneath them (depsReadFaults), takes its edges from one iterator
// over the program's call sites (edges.go): what a call names, stores, passes and hooks, what a
// func value it calls or passes holds, the steps a
// setter it calls installs, the methods that render or unwrap a value it runs (an error's Error,
// of each type of the module the value can be, among them) or that a call outside the module
// runs on a value it is handed, and the function's literals. The judges' and the routes' walks
// leave out every method that renders or unwraps a value (program.Rendering), and the census
// reports each such method of the program that makes a refusal, naming the functions that make
// it, so none holds one those walks miss (renderingFaults). The installers' walks take only the
// rendering methods a call names itself, so the census holds every such method to doing no work a
// request can share (program.WorkOf): it starts no goroutine (a go statement, context.AfterFunc or
// sync.WaitGroup.Go), calls no shared runner (a singleflight group, sync.Once or a func value sent
// on a channel), stores no context outside its locals, and hands none to a call outside the module
// or one the census cannot resolve, a context package context makes from none aside, and reads no
// row (program.RowRead), in its own body or in a function it runs. The pass of each package of
// the module checks each such
// method's own body (renderingWorkFaults). The program's summaries keep each function that does
// such work, with each place it does it (program.Function's Works), so package api's pass walks,
// from each such method of its program, every function the method runs up to the next such
// method, and reports the work any of them does, naming the method and the function
// (renderingWorkBeneath).
// A call of a func type package context declares runs context's own code (program.ContextFunc).
// What a walk cannot follow reports at its place: on every walk (the judges', the routes', the pin
// walks beneath the stops among them, and the error writers', the read order's, the installers',
// their callers' and the walk beneath each rendering method), a call no summary site matches, a
// call of an interface method whose implementations the program cannot list, a call of a type
// parameter's method, a call through a func value the walk cannot follow and a func value passed
// that it cannot follow report at their place, as does an error type's own Is or As method whose
// form the census cannot read (unread.go), each with the walk that met it; a pinned entry is the
// only way past. A func value passed that the callee's own report names (it calls the parameter,
// or stores it) reports there alone.
//
// The census does not see, and these limits stand:
//   - Format, GoString, MarshalJSON, MarshalText, LogValue, Value and Scan stay out of the walks
//     when a call outside the module runs them, and the edge from a writer into an Error method
//     through a value converted to any (fmt.Sprint(any(err))) is not followed.
//   - A rendering method of a package outside package api's program is held to its own body alone.
//   - Two branches that test different parts of the same decoded body with the same method pair
//     count as one test, and a judge's branch is compared with a write's by what each reaches, not
//     by its path; a rule one judge runs on some of its own inline branches counts for all of them.
//   - A judge's deny dropped after a shared read shows as a moved pin and names no rule.
//   - READ-FIRST matches the read check by its name, not by its types.Func.
//   - Before a read check, a bare call to an admitted function that takes the response writer
//     counts as a refusal even when it returns a bool and its caller does not test that result.
//   - A context a rendering method hands out in a tuple or stores as any, a go statement in a
//     function literal of a package-level variable's value, a call through a struct field whose
//     func type is a type parameter, a func field set through a conversion of a struct from
//     another package, and a range or closure write to an ask transition.
//   - A verdict is of the stored rows the check read. An unsaved document edit that no stored row
//     shows yet (a live room appends it to doc_updates up to 50 ms after it takes it) is outside
//     the check, and a close can settle it first; a call that waits for another process, as the
//     results write waits a second for an owed block index, can answer otherwise.
//   - Dependency pins do not prove collection storage, aliases, receivers or initializer effects.
//     An unfollowed value is a named leaf that a BuiltReads reason must justify; tables without
//     leaf lists, including DepsReads and UnreadWrites, do not report those values.
//   - deriveRegistryLists builds registrySQL.credentialCompared and registrySQL.storedRewrites
//     from registered build constants without pinning each registration. The former escapes every
//     kind with store.QuoteLiterals; the latter requires registered kinds without a single quote.
//   - init builds standingKinds from the registered standing kinds without pinning each kind.
//     Every SQL use quotes the list with store.QuoteLiterals, so any kind remains a literal.
//
// The capability route itself writes nothing: the walk from its handler and from every judge
// reports each statement off its read-only transaction that is no read, each lock and each
// transaction's begin or end, each write that is no SQL and each call it cannot follow (writes.go).
package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports, in the test pass of package api, each rule a write the capability route
// answers for runs that the route's judge does not reach, each covered route no judge names, each
// fault of an at-call name or of a stop, each such rule with no state in the verdict matrix, and
// each write the capability route can make; in the pass of the server's main package, each fault
// of the module-wide checks in the packages the server links besides package api's program
// (servedPass); and in the pass of every package, each statement or call that breaks a fact of
// the code a stop's reason leans on (factFaults).
var Analyzer = analyzer(passTables)

func analyzer(read func(*analysis.Pass) (Census, error)) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "capabilitycensus",
		Doc: "reports, in the test pass of internal/dispatch/api, each rule a write the capability route answers for runs (a refusal of 403, 409, 410, " +
			"or of another 4xx over a stored row, reached from the route's handler or from routeLayers) that the route's judge (declareCapabilityJudge) " +
			"or judgeStep does not reach and no stop of Stops names, each covered route no judge names, each fault of an at-call name " +
			"(ruleAtCallOf) or a stop, each such rule with no state in a capabilityMatrixStates literal, and each write the capability route's handler " +
			"or a judge can make; in the pass of cmd/dispatch, each fault of the module-wide checks in the packages the server links besides " +
			"package api's program; and in the pass of every package, each statement or call that breaks a fact of the code a stop's reason leans on. " +
			"Reads the package's ignored " + tableFiles + " files via pass.IgnoredFiles and pass.ReadFile",
		Requires:  []*analysis.Analyzer{program.Analyzer, routes.Analyzer, sqltext.Analyzer},
		FactTypes: []analysis.Fact{new(sharedWorkFact), new(servedTablesFact)},
		Run:       func(pass *analysis.Pass) (any, error) { return nil, judgePass(pass, read) },
	}
}

type checker struct {
	*reader
	files, tests []*ast.File
	read         *routes.Result
	atCallRules  map[*ast.CallExpr][]*node
	written      *writeTables
}

type finding struct {
	at             token.Pos
	site           report.Site
	check, subject string
	message        string
}

const (
	checkRule   = "rule"
	checkHeld   = "held"
	checkStop   = "stop"
	checkRoute  = "route"
	checkAtCall = "atcall"
	checkDrops  = "drops"
	checkMatrix = "matrix"
	checkInput  = "input"
	checkUnread = "unread"
	checkMap    = "mapping"
	checkCarry  = "carry"
)

func judgePass(pass *analysis.Pass, read func(*analysis.Pass) (Census, error)) error {
	table, err := read(pass)
	if err != nil {
		report.Absence(pass, token.NoPos, "%s: %s: %v", checkInput, strings.TrimPrefix(pass.Pkg.Path(), report.ModulePath+"/"), err)
		return nil
	}
	factFaults(pass, table)
	scopedEscapes(pass, table)
	shared := sharedWorkFaults(pass, table)
	renderingWorkFaults(pass)
	switch pass.Pkg.Path() {
	case serverPath:
		if !servedHere(pass) {
			return nil
		}
		served, err := importServedTables(pass)
		if err != nil {
			report.Absence(pass, token.NoPos, "%s: %s: %v", checkInput, strings.TrimPrefix(serverPath, report.ModulePath+"/"), err)
			return nil
		}
		return servedPass(pass, served)
	case apiPath:
	default:
		return nil
	}
	var files, tests []*ast.File
	for _, file := range pass.Files {
		if _, ok := report.SiteOf(pass, file.Package); !ok {
			continue
		}
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = append(tests, file)
		} else {
			files = append(files, file)
		}
	}
	if len(tests) == 0 {
		return exportServedTables(pass, table)
	}
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	c := &checker{
		reader: newReader(pass, result.Program(), files, table),
		files:  files, tests: tests,
		read: pass.ResultOf[routes.Analyzer].(*routes.Result),
	}
	findings, held := c.judge(table, shared)
	c.report(findings)
	if path := os.Getenv(heldOutVar); path != "" {
		return os.WriteFile(path, []byte(heldGoFile(held.text())), 0o644)
	}
	return nil
}

const heldOutVar = "CAPABILITY_CENSUS_HELD_OUT"

func (c *checker) judge(table Census, shared []sharedFact) ([]finding, holdings) {
	var findings []finding
	findings = append(findings, c.problems...)
	resolved, faults := c.stops(table)
	findings = append(findings, faults...)
	findings = append(findings, c.sinkFaults()...)
	rows, unread := c.rows()
	findings = append(findings, unread...)
	judges, faults := c.judges()
	findings = append(findings, faults...)
	findings = append(findings, c.readAtCalls(table.AtCalls, table.AtCallReasons)...)
	r := &run{c: c, stops: resolved, beneath: map[*node][]beneathRead{}, walks: map[string]*walk{}, convertedStops: map[*node][]string{},
		carry: newCarrying(table)}
	r.readUnread(table)
	if table.RowIndependent != nil {
		found, faults := c.readFirst(table.RowIndependent)
		findings = append(findings, faults...)
		r.readFirst = found
	}
	layers := c.apiNode(routeLayersName)
	if layers == nil {
		findings = append(findings, finding{check: checkInput, subject: routeLayersName,
			message: "the census finds no routeLayers, whose wrappers every route's request meets: point it at the function that applies them"})
	}
	step := c.apiNode(judgeStepName)
	if step == nil {
		findings = append(findings, finding{check: checkInput, subject: judgeStepName,
			message: "the census finds no judgeStep, which judges a step as routeLayers' wrappers judge a request: point it at the function that does"})
	}
	r.readStartup(rows, layers)
	r.beneath = map[*node][]beneathRead{}
	inventory := r.inventory(rows, layers, table.Admission)
	findings = append(findings, r.scopedSetterFaults()...)
	findings = append(findings, r.admissionFaults(table.Admission)...)
	handlers := map[string]*node{}
	for _, each := range rows {
		handlers[each.name] = each.handler
	}
	reaches, faults := r.judgeReach(judges, step, handlers)
	findings = append(findings, faults...)
	findings = append(findings, r.unknown(inventory)...)
	findings = append(findings, r.mappingFaults(table)...)
	findings = append(findings, r.sameReadFaults(table.SameRead, reaches)...)
	held, faults := r.holdings(table)
	findings = append(findings, faults...)
	findings = append(findings, r.writerReadFaults(table.WriterReads)...)
	findings = append(findings, r.drops(table)...)
	findings = append(findings, r.census(rows, inventory, reaches, judges, table.BindingStops)...)
	findings = append(findings, r.layerFaults(reaches[""].layers)...)
	findings = append(findings, r.carryFaults()...)
	findings = append(findings, c.matrix(inventory, reaches)...)
	findings = append(findings, c.writes(r, table, judges)...)
	if len(table.RequestStrips) > 0 {
		findings = append(findings, c.scopedSharedWork(table, shared)...)
	}
	findings = append(findings, r.renderingFaults(table.Renderings)...)
	findings = append(findings, r.renderingWorkBeneath()...)
	r.readOrderReach()
	findings = append(findings, r.edgeFaults(table.Unfollowed)...)
	findings = append(findings, r.unreadFaults()...)
	return findings, held
}

func (c *checker) apiNode(name string) *node {
	for _, n := range c.named[name] {
		if n.api {
			return n
		}
	}
	return nil
}

func (c *checker) stops(table Census) (stops, []finding) {
	var faults []finding
	for _, name := range append(append(slices.Sorted(maps.Keys(table.StatusAnswerers)), fixedWriters...), program.AccessPredicates...) {
		if len(c.named[name]) == 0 && !c.declaredElsewhere(name) {
			faults = append(faults, c.staleAt(name, checkInput, "a function the census reads a refusal by, is gone: point the census at its replacement"))
		}
	}
	faults = append(faults, c.staleServeHTTP(table)...)
	walk := map[string]string{}
	for _, name := range c.errorWriters {
		walk[name] = "it answers an error made elsewhere, whose maker the census counts"
	}
	for _, name := range fixedWriters {
		if len(c.named[name]) > 0 {
			walk[name] = "it writes one refusal of its own on every call, so its caller makes the refusal"
		}
	}
	writers := slices.Sorted(maps.Keys(walk))
	dropped := map[string]bool{}
	for name, stop := range table.Walk {
		walk[name] = stop.Reason
		dropped[name] = stop.Kind == Drops
	}
	site := map[string]map[string]string{}
	for name, codes := range table.Sites {
		site[name] = make(map[string]string, len(codes))
		for key, stop := range codes {
			site[name][key] = stop.Reason
			for _, n := range c.named[name] {
				faults = append(faults, c.miscounted(n, key, stop.Count)...)
			}
		}
	}
	faults = append(faults, c.staleOneRow(table.OneRow)...)
	faults = append(faults, c.staleBuilt(table.Built)...)
	faults = append(faults, c.staleSameRead(table.SameRead)...)
	faults = append(faults, c.staleSiteCode(table.Sites)...)
	faults = append(faults, c.literalStops(table)...)
	faults = append(faults, c.staleFacts(table)...)
	faults = append(faults, c.packageFaults(table)...)
	return stops{walk: walk, site: site, route: table.Routes, writers: writers, dropped: dropped}, faults
}

func (c *checker) staleOneRow(oneRow map[string]map[string]OneRowStop) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(oneRow)) {
		pins := map[string]program.StatementPin{}
		var held []string
		for _, pin := range c.rowPins(name) {
			pins[pin.Hash] = pin
			if pin.OneRow {
				held = append(held, pin.Hash)
			}
		}
		fault := func(message string) {
			if named := c.named[name]; len(named) > 0 {
				faults = append(faults, c.findingAt(named[0], checkStop, message))
				return
			}
			faults = append(faults, c.staleAt(name, checkStop, message))
		}
		for _, hash := range slices.Sorted(maps.Keys(oneRow[name])) {
			pin, ok := pins[hash]
			switch {
			case ok && !pin.OneRow:
				fault("its one-row stop pins the statement " + hash + ", which a one-row stop cannot hold: only a SELECT, or an INSERT ... RETURNING of one " +
					"VALUES row with no ON CONFLICT, answers its row whatever the stored rows hold: answer the read from the judge, or hold it with a same-read " +
					"stop (Stops in internal/dispatch/api/capability_census*.go) where an earlier read of the judge finds its row")
			case !ok:
				fault("its one-row stop pins the statement " + hash + ", which no read of one row in it runs; the statements of its reads a one-row stop can pin " +
					"(a SELECT, or an INSERT ... RETURNING of one VALUES row with no ON CONFLICT) hash to " + orNone(held) + ": read the statement again and pin its hash " +
					"(Stops in internal/dispatch/api/capability_census*.go) where the stop's reason holds for it, or take the stop off")
			case pin.Insert != oneRow[name][hash].Insert:
				fault(fmt.Sprintf("its one-row stop of the statement %s names the table %q, and the statement inserts into %q: name the table it inserts into "+
					"(Stops in internal/dispatch/api/capability_census*.go), whose triggers and rules the stop's reason leans on, and none for a SELECT", hash, oneRow[name][hash].Insert, pin.Insert))
			}
		}
	}
	return faults
}

func (c *checker) rowPins(name string) []program.StatementPin {
	var pins []program.StatementPin
	for _, n := range c.named[name] {
		pins = append(pins, c.rowStatements(n)...)
	}
	return pins
}

func (r *reader) rowStatements(n *node) []program.StatementPin {
	switch {
	case n.api:
		return r.sinkOf(n).RowStatements()
	case n.fn != nil:
		var pins []program.StatementPin
		for _, each := range n.fn.Function.RowStatements {
			pins = append(pins, program.StatementPin{Hash: n.fn.Package.Strings[each.Hash], Insert: n.fn.Package.Strings[each.Insert], OneRow: each.OneRow})
		}
		return pins
	}
	return nil
}

func pinHashes(pins []program.StatementPin) []string {
	var held []string
	for _, pin := range pins {
		held = append(held, pin.Hash)
	}
	return held
}

func (c *checker) miscounted(n *node, key string, count int) []finding {
	made := n.madeOf(key)
	if made == count && count > 0 {
		return nil
	}
	named := key
	if key == "" {
		named = unreadable.String()
	}
	advice := uncountedAdvice
	if made <= count {
		advice = overcountedAdvice
	}
	what := "its refusals of " + named
	if n.lit != nil {
		what = "the refusals of " + named + " in " + n.name
	}
	return []finding{c.findingAt(n, checkStop, "the site stop of "+what+" counts "+strconv.Itoa(count)+", and it makes "+strconv.Itoa(made)+": "+advice)}
}

const (
	uncountedAdvice = "a site stop holds only the refusals it counts, so make each one it does not hold a rule the route's judge reaches (call the predicate that decides it " +
		"from the judge, or name it at-call with ruleAtCallOf), or count it in the stop (Stops in internal/dispatch/api/capability_census*.go) where the stop's reason holds for it too"
	overcountedAdvice = "set the stop's count (Stops in internal/dispatch/api/capability_census*.go) to the refusals it still makes, or take the stop off where it makes none"
)

func (n *node) madeOf(key string) int {
	var places []token.Pos
	made := 0
	for _, refusal := range n.refusals {
		if !slices.ContainsFunc(refusal.codes, func(each code) bool { return each.key() == key }) {
			continue
		}
		if refusal.at.IsValid() {
			if slices.Contains(places, refusal.at) {
				continue
			}
			places = append(places, refusal.at)
		}
		made++
	}
	return made
}

func (c *checker) declaredElsewhere(name string) bool {
	pkg, member, ok := strings.Cut(name, ".")
	if !ok || pkg == c.pass.Pkg.Name() {
		return false
	}
	return slices.ContainsFunc(c.importedNamed(pkg), func(imported *types.Package) bool { return imported.Scope().Lookup(member) != nil })
}

func (c *checker) importedNamed(pkg string) []*types.Package {
	var named []*types.Package
	seen := map[string]bool{}
	var search func(imports []*types.Package)
	search = func(imports []*types.Package) {
		for _, imported := range imports {
			if seen[imported.Path()] {
				continue
			}
			seen[imported.Path()] = true
			if imported.Name() == pkg {
				named = append(named, imported)
			}
			search(imported.Imports())
		}
	}
	search(c.pass.Pkg.Imports())
	return named
}

func (c *checker) staleAt(name, check, message string) finding {
	function := name
	if where, ok := literalIn(name); ok {
		if declaring := c.named[where]; len(declaring) > 0 {
			found := c.findingAt(declaring[0], check, message)
			found.subject = name
			return found
		}
		function = where
	}
	pkg, _, _ := strings.Cut(function, ".")
	if pkg != "" && pkg != c.pass.Pkg.Name() {
		for _, held := range c.prog.Packages {
			if held.Name == pkg {
				return finding{site: held.Site(held.Clause), check: check, subject: name, message: message}
			}
		}
	}
	return finding{check: check, subject: name, message: message}
}

func (c *checker) findingAt(n *node, check, message string) finding {
	found := finding{check: check, subject: n.function(), message: message}
	switch {
	case n.api:
		found.at = n.at
	case n.fn != nil:
		found.site = n.fn.Package.Site(n.fn.Function.At)
	}
	return found
}

func (n *node) function() string {
	if n.declaring != nil {
		return n.declaring.name
	}
	if where, ok := literalIn(n.name); ok {
		return where
	}
	return n.name
}

func (c *checker) report(findings []finding) {
	seen := map[finding]bool{}
	for _, each := range findings {
		if seen[each] {
			continue
		}
		seen[each] = true
		message := each.check + ": " + each.subject + ": " + each.message
		switch {
		case each.at.IsValid():
			report.Reportf(c.pass, each.at, "%s", message)
		case each.site != report.Site{}:
			program.Report(c.pass, each.site, "%s", message)
		default:
			report.Absence(c.pass, token.NoPos, "%s", message)
		}
	}
}

type row struct {
	name    string
	at      token.Pos
	handler *node
}

type judge struct {
	node *node
	at   token.Pos
}

func (c *checker) rows() ([]row, []finding) {
	var findings []finding
	for unread := range c.read.Table.Unread(routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldVersions, routes.FieldTestHook, routes.FieldOfINFRA979) {
		if unread.Field == "" {
			findings = append(findings, finding{at: unread.Pos(), check: checkRoute, subject: unreadRoutes,
				message: "the route reader cannot read a declaration of package api (" + unread.Why + "), so the census cannot tell whether a step can be planned for the route or what serves it"})
			continue
		}
		findings = append(findings, finding{at: unread.Pos(), check: checkRoute, subject: unreadRoutes,
			message: "the route reader cannot read the " + unread.Field + " of a route of package api (" + unread.Why + "), so the census cannot tell whether a step can be planned for the route or what serves it"})
	}
	covered := map[string]routes.Binding{}
	bindings, faults := c.bindings()
	findings = append(findings, faults...)
	for _, each := range bindings {
		if _, held := covered[each.Route]; !held {
			covered[each.Route] = each
		}
	}
	commands := map[*routes.Declaration]bool{}
	for _, declared := range c.read.Declared {
		value, named := declared.Fields["CLI"]
		if !named {
			continue
		}
		literal, ok := ast.Unparen(value).(*ast.CompositeLit)
		if !ok {
			findings = append(findings, finding{at: value.Pos(), check: checkRoute, subject: unreadRoutes,
				message: "the census cannot read this route's CLI bindings: write them as a []cliBinding literal, so it can tell whether a step can be planned for the route"})
			continue
		}
		commands[declared.Declaration] = len(literal.Elts) > 0
	}
	handlers := map[*routes.Declaration]*node{}
	calls := map[*routes.Declaration]token.Pos{}
	for _, declared := range c.read.Declared {
		calls[declared.Declaration] = declared.Call.Pos()
		if declared.Handler != nil {
			handlers[declared.Declaration] = c.nodeOf(declared.Handler)
		}
	}
	var rows []row
	read := map[string]bool{}
	for _, route := range c.read.Table.Routes() {
		name := route.Name()
		if route.Method != "GET" && strings.HasPrefix(route.Pattern, "/api/v2/") && commands[route.Declaration] {
			if _, held := covered[name]; !held {
				covered[name] = routes.Binding{Route: name, At: calls[route.Declaration]}
			}
		}
	}
	for _, route := range c.read.Table.Routes() {
		name := route.Name()
		if _, held := covered[name]; !held || read[name] {
			continue
		}
		read[name] = true
		handler := handlers[route.Declaration]
		if handler == nil {
			findings = append(findings, finding{at: calls[route.Declaration], check: checkRoute, subject: name, message: "the census cannot read its handler, which a step can be planned for"})
		}
		rows = append(rows, row{name: name, at: calls[route.Declaration], handler: handler})
	}
	for _, name := range slices.Sorted(maps.Keys(covered)) {
		if !read[name] {
			binding := covered[name]
			findings = append(findings, finding{at: binding.At, site: binding.Site, check: checkRoute, subject: name, message: "the census reads no row off the route table for it, which a step can be planned for"})
		}
	}
	return rows, findings
}

func (c *checker) bindings() ([]routes.Binding, []finding) {
	table := c.read.Table.Bindings
	if table == nil {
		return nil, []finding{{check: checkInput, subject: goingRoutesName,
			message: "the census finds no goingtools.WritesV2 mappings, so it cannot tell the routes a step can be planned for"}}
	}
	faults := make([]finding, 0, len(table.Faults))
	for _, each := range table.Faults {
		faults = append(faults, finding{at: each.At, site: each.Site, check: checkInput, subject: goingRoutesName,
			message: "the census cannot read " + each.What + ", so it cannot tell the routes a step can be planned for"})
	}
	return table.Rows, faults
}

func (c *checker) judges() (map[string]judge, []finding) {
	declared, unread := routes.ReadJudges(c.pass, c.files)
	judges := make(map[string]judge, len(declared))
	for _, each := range declared {
		judges[each.Route] = judge{node: c.nodeOf(each.Judge), at: each.At}
	}
	faults := make([]finding, 0, len(unread))
	for _, each := range unread {
		faults = append(faults, finding{at: each.At, check: checkInput, subject: judgeDeclarationName, message: judgeFaultMessage(each)})
	}
	return judges, faults
}

func judgeFaultMessage(fault routes.JudgeFault) string {
	switch fault.Kind {
	case routes.JudgeArguments:
		return "declareCapabilityJudge takes a route and a judge, then the route's options"
	case routes.JudgeRoute:
		return "declareCapabilityJudge names a route the census cannot read: write it as a string"
	case routes.JudgeFunc:
		return "declareCapabilityJudge names for " + fault.Route + " a judge the census cannot read: name it as (*server).<judge>"
	case routes.JudgeSecond:
		return "declareCapabilityJudge names a second judge for " + fault.Route
	default:
		return "declareCapabilityJudge gives " + fault.Route + " an option the census cannot read: write judgeReadsTargets, or readsBodyTargets((*server).<read>)"
	}
}

func (c *checker) bodyReads() []*node {
	declared, _ := routes.ReadJudges(c.pass, c.files)
	var reads []*node
	for _, each := range declared {
		if each.BodyTargets == nil {
			continue
		}
		if read := c.nodeOf(each.BodyTargets); !slices.Contains(reads, read) {
			reads = append(reads, read)
		}
	}
	return reads
}
