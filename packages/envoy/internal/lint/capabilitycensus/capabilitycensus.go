// Package capabilitycensus holds the capability route (POST /api/v2/me/capability-checks) to every
// rule a write it answers for runs. It covers each route a step can be planned for: each binding of
// the going catalogue's goingToolRoutesV2, and each mounted /api/v2 route other than a GET with a
// CLI binding (a GET binding plans a NO_DECLARATION gap). For each, every rule the walk reaches
// from the route's handler (inventory says what a rule and the walk are) must be reached from the
// judge declareCapabilityJudge names for that route, and every rule it reaches from routeLayers
// must be reached from judgeStep, and from the judge of the row of routeLayerTable whose wrap
// reaches it (layers.go); a covered route that no judge names, and a judge's route that is not
// covered, are reported too. Each rule a judge does not name at-call must have a state in the
// verdict matrix (matrix.go).
//
// The comparison is per route and static. A predicate that a shared helper runs for some calls of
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
// apicode declares; the route table is package routes'. The package's plain pass reports nothing.
//
// Stops is the census of where the rule stops, each entry with its reason; an entry that names a
// function the program does not hold, or a route the census does not cover, is reported at the
// package clause of the package it names, so a rename cannot leave one behind. Each entry holds
// only the refusals it counts: a walk or a route stop those in and beneath the function it names,
// a site stop those of its code its function makes; one that holds another number is reported, so
// a refusal added beneath a stop is a fault until a judge reaches it or the stop counts it. A walk
// or a route stop whose reason is that the refusals beneath it never reach the answer (Drops)
// holds besides only while its function's signature can carry no error out (drops), pins each
// panic and channel send of a value that can hold an error in its function's own body (leaves)
// and each write beneath it (writes.go), and counts each refusal its own body makes at a sink as
// a rule all the same, since a status it writes is the answer.
//
// Nothing a walk cannot follow passes silently: on every walk, the pin walks beneath the stops
// among them, a call no summary site matches, a call of an interface method whose implementations
// the program cannot list, a call of a type parameter's method and a call through a func value the
// walk cannot follow report at their place, as does an error type's own Is or As method whose
// form the census cannot read (unread.go).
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

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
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
var Analyzer = newAnalyzer(Stops)

func newAnalyzer(table Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "capabilitycensus",
		Doc: "reports, in the test pass of internal/dispatch/api, each rule a write the capability route answers for runs (a refusal of 403, 409, 410, " +
			"or of another 4xx over a stored row, reached from the route's handler or from routeLayers) that the route's judge (declareCapabilityJudge) " +
			"or judgeStep does not reach and no stop of capabilitycensus.Stops names, each covered route no judge names, each fault of an at-call name " +
			"(ruleAtCallOf) or a stop, each such rule with no state in a capabilityMatrixStates literal, and each write the capability route's handler " +
			"or a judge can make; in the pass of cmd/dispatch, each fault of the module-wide checks in the packages the server links besides " +
			"package api's program; and in the pass of every package, each statement or call that breaks a fact of the code a stop's reason leans on",
		Requires: []*analysis.Analyzer{program.Analyzer, routes.Analyzer, sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, judgePass(pass, table) },
	}
}

// census is the reading of package api's test pass the rule judges; atCallRules are the rules each
// ruleAtCallOf call names (readAtCalls).
type checker struct {
	*reader
	files, tests []*ast.File
	read         *routes.Result
	atCallRules  map[*ast.CallExpr][]*node
}

// finding is one thing the rule reports: at a place of the pass's own files, or at site, a place
// of another package's file, or at the package clause where it names neither. Its report begins
// "<check>: <subject>: ", the check that found it and the function it is about (a literal's, the
// declared function that holds it), so a test can hold a report to its check and its function
// without its words.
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

func judgePass(pass *analysis.Pass, table Census) error {
	factFaults(pass, table)
	switch pass.Pkg.Path() {
	case serverPath:
		if slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") }) {
			return nil
		}
		return servedPass(pass)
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
		return nil
	}
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	c := &checker{
		reader: newReader(pass, result.Program(), files, table),
		files:  files, tests: tests,
		read: pass.ResultOf[routes.Analyzer].(*routes.Result),
	}
	findings, held := c.judge(table)
	c.report(findings)
	if path := os.Getenv(heldOutVar); path != "" {
		return os.WriteFile(path, []byte(held.text()), 0o644)
	}
	return nil
}

// heldOutVar names the file the census writes the holdings it finds to (Census.Held), for a
// maintainer to read against each stop's reason.
const heldOutVar = "CAPABILITY_CENSUS_HELD_OUT"

// judge is everything the rule finds under census, and what each stop holds.
func (c *checker) judge(table Census) ([]finding, holdings) {
	var findings []finding
	findings = append(findings, c.problems...)
	resolved, faults := c.stops(table)
	findings = append(findings, faults...)
	findings = append(findings, c.sinkFaults()...)
	rows, unread := c.rows()
	findings = append(findings, unread...)
	judges, faults := c.judges()
	findings = append(findings, faults...)
	findings = append(findings, c.readAtCalls(table.AtCalls)...)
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
	inventory := r.inventory(rows, layers)
	reaches, faults := r.judgeReach(judges, step)
	findings = append(findings, faults...)
	findings = append(findings, r.unknown(inventory)...)
	findings = append(findings, r.mappingFaults(table)...)
	findings = append(findings, r.sameReadFaults(table.SameRead, reaches)...)
	held, faults := r.holdings(table)
	findings = append(findings, faults...)
	findings = append(findings, r.drops(table)...)
	findings = append(findings, r.census(rows, inventory, reaches, judges)...)
	findings = append(findings, r.layerFaults(reaches[""].layers)...)
	findings = append(findings, r.carryFaults()...)
	findings = append(findings, c.matrix(inventory, reaches)...)
	findings = append(findings, c.writes(r, table, judges)...)
	findings = append(findings, r.unreadFaults()...)
	return findings, held
}

// apiNode is package api's declared function of name ("api.server.judgeStep").
func (c *checker) apiNode(name string) *node {
	for _, n := range c.named[name] {
		if n.api {
			return n
		}
	}
	return nil
}

// stops resolves census over the program: the error and fixed writers' walk stops, the table's
// walk stops, and each literal stop as a site stop of the one literal that makes its code, with the
// writers whose holdings Census.Held pins; and the faults of a form or a literal stop the program
// no longer holds, and of a site stop that counts none, or other than the refusals of its code its
// function or literal makes.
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
	for _, stop := range table.Literals {
		var named []*node
		for _, n := range c.all {
			if n.api && n.lit != nil && n.declaring != nil && n.declaring.name == stop.In && n.madeOf(stop.Code) > 0 {
				named = append(named, n)
			}
		}
		if len(named) != 1 {
			at := token.NoPos
			if in := c.apiNode(stop.In); in != nil {
				at = in.at
			}
			faults = append(faults, finding{at: at, check: checkStop, subject: stop.In, message: "the site stop of its function literal that makes " + stop.Code + " names " +
				strconv.Itoa(len(named)) + " literals, want 1: point it at the literal that makes it"})
			continue
		}
		if site[named[0].name] == nil {
			site[named[0].name] = map[string]string{}
		}
		site[named[0].name][stop.Code] = stop.Reason
		faults = append(faults, c.miscounted(named[0], stop.Code, stop.Count)...)
	}
	faults = append(faults, c.staleOneRow(table.OneRow)...)
	faults = append(faults, c.staleBuilt(table.Built)...)
	faults = append(faults, c.staleSameRead(table.SameRead)...)
	faults = append(faults, c.staleSiteCode(table.Sites)...)
	faults = append(faults, c.staleFacts(table)...)
	return stops{walk: walk, site: site, route: table.Routes, writers: writers, dropped: dropped}, faults
}

// staleOneRow is the fault of each one-row stop whose hash none of its function's statements a
// one-row stop can pin has (program.StatementPin's OneRow), and of each that names another table
// than its INSERT inserts into, at the function: a stop holds only the statement whose reading its
// reason gives, so an edit of the statement fails until it is read again.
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
					"stop (capabilitycensus.Stops) where an earlier read of the judge finds its row")
			case !ok:
				fault("its one-row stop pins the statement " + hash + ", which no read of one row in it runs; the statements of its reads a one-row stop can pin " +
					"(a SELECT, or an INSERT ... RETURNING of one VALUES row with no ON CONFLICT) hash to " + orNone(held) + ": read the statement again and pin its hash " +
					"(capabilitycensus.Stops) where the stop's reason holds for it, or take the stop off")
			case pin.Insert != oneRow[name][hash].Insert:
				fault(fmt.Sprintf("its one-row stop of the statement %s names the table %q, and the statement inserts into %q: name the table it inserts into "+
					"(capabilitycensus.Stops), whose triggers and rules the stop's reason leans on, and none for a SELECT", hash, oneRow[name][hash].Insert, pin.Insert))
			}
		}
	}
	return faults
}

// rowPins is each statement of the function name's reads of one row a stop can pin
// (program.StatementPin): an api function's read from its syntax, any other's from its summary
// (program.Function.RowStatements).
func (c *checker) rowPins(name string) []program.StatementPin {
	var pins []program.StatementPin
	for _, n := range c.named[name] {
		pins = append(pins, c.rowStatements(n)...)
	}
	return pins
}

// rowStatements is each statement of n's reads of one row a stop can pin: package api's read from
// its syntax, any other's from its summary.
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

// pinHashes is the hash of each of pins.
func pinHashes(pins []program.StatementPin) []string {
	var held []string
	for _, pin := range pins {
		held = append(held, pin.Hash)
	}
	return held
}

// miscounted is the fault of a site stop of n's refusals of key that counts count where n's own
// body makes another number of them, or that counts none: the walk drops every refusal of key n
// makes, so a stop that counts fewer would drop a refusal its reason was not written for.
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
		"from the judge, or name it at-call with ruleAtCallOf), or count it in the stop (capabilitycensus.Stops) where the stop's reason holds for it too"
	overcountedAdvice = "set the stop's count (capabilitycensus.Stops) to the refusals it still makes, or take the stop off where it makes none"
)

// madeOf is how many places of n's own body make a refusal of key: a call of a constructor that
// makes it on two paths is one place, and each refusal of a function read from its summary alone,
// which holds no position, is a place of its own.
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

// declaredElsewhere reports whether a function of another package the census names, such as an
// access predicate, is declared by a package of the pass's imports, though the program keeps none
// of it: one no write calls refuses nothing.
func (c *checker) declaredElsewhere(name string) bool {
	pkg, member, ok := strings.Cut(name, ".")
	if !ok || pkg == c.pass.Pkg.Name() {
		return false
	}
	return slices.ContainsFunc(c.importedNamed(pkg), func(imported *types.Package) bool { return imported.Scope().Lookup(member) != nil })
}

// importedNamed is each package of the pass's imports, theirs included, whose name is pkg.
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

// staleAt is a finding of check about a census entry that names name, a function by its package's
// name and its name there, at the clause of the package of that name the program holds, or at
// api's.
func (c *checker) staleAt(name, check, message string) finding {
	pkg, _, _ := strings.Cut(name, ".")
	if pkg != "" && pkg != c.pass.Pkg.Name() {
		for _, held := range c.prog.Packages {
			if held.Name == pkg {
				return finding{site: held.Site(held.Clause), check: check, subject: name, message: message}
			}
		}
	}
	return finding{check: check, subject: name, message: message}
}

// findingAt is a finding of check about n, at n's declaration.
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

// function is the declared function n is, or the one that holds n where n is a literal.
func (n *node) function() string {
	if n.declaring != nil {
		return n.declaring.name
	}
	if rest, ok := strings.CutPrefix(n.name, "the function literal at "); ok {
		if _, where, found := strings.Cut(rest, " in "); found {
			return where
		}
	}
	return n.name
}

// report reports each finding once, at its place.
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

// row is one covered route: its name, the declaration that mounts it and its handler.
type row struct {
	name    string
	at      token.Pos
	handler *node
}

// judge is the judge a declareCapabilityJudge call names for a route, and where it names it.
type judge struct {
	node *node
	at   token.Pos
}

// rows is the table's row of each route the census covers: each /api/v2 binding of
// goingToolRoutesV2, and each mounted non-GET /api/v2 route with a CLI binding; with the faults of
// a binding or a declaration the census cannot read.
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
	covered := map[string]token.Pos{}
	bindings, faults := c.bindings()
	findings = append(findings, faults...)
	for _, each := range bindings {
		if _, held := covered[each.route]; !held {
			covered[each.route] = each.at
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
				covered[name] = calls[route.Declaration]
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
			findings = append(findings, finding{at: covered[name], check: checkRoute, subject: name, message: "the census reads no row off the route table for it, which a step can be planned for"})
		}
	}
	return rows, findings
}

// binding is one /api/v2 row of goingToolRoutesV2: the tool, the route it writes, and where.
type binding struct {
	tool, route string
	at          token.Pos
}

// bindings reads goingToolRoutesV2, the going catalogue's /api/v2 rows, and the faults of a row
// the census cannot read.
func (c *checker) bindings() ([]binding, []finding) {
	value := astread.Value(c.files, "goingToolRoutesV2")
	if value == nil {
		return nil, []finding{{check: checkInput, subject: goingRoutesName, message: "the census finds no goingToolRoutesV2, the going catalogue's /api/v2 rows: point it at the table a step is planned from"}}
	}
	literal, ok := ast.Unparen(value).(*ast.CompositeLit)
	if !ok {
		return nil, []finding{{at: value.Pos(), check: checkInput, subject: goingRoutesName, message: "goingToolRoutesV2 is no composite literal, so the census cannot read the routes a step can be planned for"}}
	}
	var bindings []binding
	var faults []finding
	unread := func(at token.Pos, what string) {
		faults = append(faults, finding{at: at, check: checkInput, subject: goingRoutesName,
			message: "the census cannot read " + what + " of goingToolRoutesV2, so it cannot tell the routes a step can be planned for: write it as a literal"})
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			unread(element.Pos(), "an entry")
			continue
		}
		tool, ok := astread.StringValue(c.pass, pair.Key)
		if !ok {
			unread(pair.Key.Pos(), "a tool")
			continue
		}
		if ident, isNil := ast.Unparen(pair.Value).(*ast.Ident); isNil && ident.Name == "nil" {
			continue
		}
		rows, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
		if !ok {
			unread(pair.Value.Pos(), "the rows of "+tool)
			continue
		}
		for _, each := range rows.Elts {
			fields, ok := ast.Unparen(each).(*ast.CompositeLit)
			if !ok {
				unread(each.Pos(), "a row of "+tool)
				continue
			}
			var method, pattern string
			var methodRead, patternRead bool
			for _, field := range fields.Elts {
				keyed, ok := field.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch key, _ := keyed.Key.(*ast.Ident); {
				case key == nil:
				case key.Name == "Method":
					method, methodRead = astread.StringValue(c.pass, keyed.Value)
				case key.Name == "Pattern":
					pattern, patternRead = astread.StringValue(c.pass, keyed.Value)
				}
			}
			if !methodRead || !patternRead {
				unread(each.Pos(), "the method or the pattern of a row of "+tool)
				continue
			}
			bindings = append(bindings, binding{tool: tool, route: method + " " + pattern, at: each.Pos()})
		}
	}
	return bindings, faults
}

// judges reads each declareCapabilityJudge("<METHOD> /api/v2<pattern>", (*server).<judge>) call of
// package api's non-test files, and the faults of a call the census cannot read.
func (c *checker) judges() (map[string]judge, []finding) {
	judges := map[string]judge{}
	var faults []finding
	for _, file := range c.files {
		ast.Inspect(file, func(visited ast.Node) bool {
			call, ok := visited.(*ast.CallExpr)
			if !ok || c.calledName(call) != judgeDeclarationName {
				return true
			}
			fault := func(message string) {
				faults = append(faults, finding{at: call.Pos(), check: checkInput, subject: judgeDeclarationName, message: message})
			}
			if len(call.Args) != 2 {
				fault("declareCapabilityJudge takes a route and a judge")
				return true
			}
			route, readable := astread.StringValue(c.pass, call.Args[0])
			held := c.functionValue(call.Args[1])
			switch {
			case !readable:
				fault("declareCapabilityJudge names a route the census cannot read: write it as a string")
			case held == nil:
				fault("declareCapabilityJudge names for " + route + " a judge the census cannot read: name it as (*server).<judge>")
			case judges[route].node != nil:
				fault("declareCapabilityJudge names a second judge for " + route)
			default:
				judges[route] = judge{node: held, at: call.Pos()}
			}
			return true
		})
	}
	return judges, faults
}
