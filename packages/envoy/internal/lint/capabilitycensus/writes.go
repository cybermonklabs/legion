package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// The walk of the capability route's writes holds, beside the trace test of package api
// (TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction), that POST
// /api/v2/me/capability-checks writes nothing. It starts at the route's handler and at every
// judge: judgeStep, each judge declareCapabilityJudge names and each read of a body's targets
// declareStepBodyTargets names. It follows every call, a go and a deferred one among them, the
// functions a call is handed and the literals a body declares, and it enters every census stop,
// since a stop excuses a refusal and not a write. A call through a value of a judge's type reaches
// every judge, and one of a body-target read's type every read.
//
// The route's transaction is the variable the handler's read-only BeginTx answers, followed down
// each call that hands it to a parameter. A statement sent there passes whatever it writes:
// read-only mode refuses a write, and the check's rollback discards a notify. Every other
// statement is judged by its SQL: a read (a select, a with ... select, values or table) passes; a
// write (keyedwrite.Writes) passes only at a site of the caller resolution's list
// (Census.Resolution) that the walk from the handler reaches and no judge does, with the table and
// the columns the list names; and any other statement, or one whose SQL the census cannot read,
// reports. A statement whose SQL is a parameter of its function is judged where each reached
// caller names it. Wherever it is sent, a statement reports that begins or ends a transaction,
// but the handler's own begin and a rollback of the route's transaction, or that takes a lock,
// notifies, moves a sequence or sets the session (writeLock), unless the list names its site.
//
// It reports besides each write that is no SQL: a method of docs.Service Census.DocsReads does not
// name, the docs ledger's Queue, a graphstore writer, a call outside the module that neither
// computes only its result (Census.ResultOnly) nor is an outbound read (Census.OutboundReads),
// and a call of a method or a func value of a field of package api's Deps that Census.Calls does
// not name; and each call it cannot follow: through a func value that holds no function the
// program names, of a method of the module's interface whose implementations the program cannot
// list, or of a parameter some reached caller hands no function. A function the walk passes as a
// read, or reports, is not entered.
//
// The same reader runs beneath each Drops stop, off any transaction, and reports nothing there:
// each write it finds, and each statement whose SQL it cannot read, is an item of the stop's
// holdings ("<function> writes <table>", "<function> writes unread"), since such a write can make
// a row that a later insert meets as 23505.

const (
	checkWrites = "writes"
	// capabilityRoute is the route whose handler the walk starts at, as the route table names it.
	capabilityRoute            = "POST /api/v2/me/capability-checks"
	bodyTargetsDeclarationName = "api.declareStepBodyTargets"
	// judgesVar and bodyTargetsVar are package api's maps of the declared judges and the declared
	// body-target reads: a call through a value of either's element type runs one of them.
	judgesVar      = "capabilityJudges"
	bodyTargetsVar = "stepBodyTargets"
	depsType       = "Deps"
	docsPath       = report.ModulePath + "/internal/dispatch/docs"
	graphstorePath = report.ModulePath + "/internal/dispatch/graphstore"
	pgxModule      = "github.com/jackc/pgx/v5"
)

// The patterns write the space between two words of SQL as \s+, so this package's own source
// folds to no statement a rule refuses; a statement's text has its whitespace collapsed.
var (
	// transactionControl is a statement that begins or ends a transaction or a part of one.
	transactionControl = regexp.MustCompile(`(?:^|;)\s*(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set\s+transaction)\b`)
	// writeLock is a statement that a read-only transaction still runs and that changes what
	// another transaction or the session sees: a lock of any kind, a notify, a sequence's move and
	// a setting of the session.
	writeLock = regexp.MustCompile(`\bpg_(?:try_)?advisory|\bowner_lock\b|\bfor\s+(?:no\s+key\s+)?update\b|\bfor\s+(?:key\s+)?share\b|(?:^|;)\s*(?:lock|notify)\b|\b(?:pg_notify|nextval|setval|set_config)\s*\(`)
	// readStatement is a statement that only reads.
	readStatement = regexp.MustCompile(`^\(*\s*(?:select|with|values|table)\b`)
	// writtenTable is the table each write of a statement writes.
	writtenTable = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+(?:only\s+)?([a-z_][a-z0-9_."]*)|\bupdate\s+(?:only\s+)?([a-z_][a-z0-9_."]*)(?:\s+(?:as\s+)?[a-z_]+)?\s+set\b`)
	// insertedColumns, updatedColumns and conflictColumns read the columns a single-table write
	// writes, as the trace test of package api reads them.
	insertedColumns = regexp.MustCompile(`^insert\s+into\s+(?:public\.)?(\w+)(?:\s+as\s+\w+)?\s*\(([^)]*)\)`)
	updatedColumns  = regexp.MustCompile(`^update\s+(?:public\.)?(\w+)(?:\s+as\s+\w+)?\s+set\s+(.*?)(?:\s+where\s+|\s+returning\s+|$)`)
	conflictColumns = regexp.MustCompile(`\s+do\s+update\s+set\s+(.*?)(?:\s+where\s+|\s+returning\s+|$)`)
	writingFunction = regexp.MustCompile(`\b(` + strings.Join(keyedwrite.WritingSQLFunctions, "|") + `)\s*\(`)
)

// statementMethods are the methods of a statement receiver the walk judges as statements, never
// entering them: a receiver outside the module, an interface, or one of program.DatabaseReceivers.
var statementMethods = []string{"Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginCurrent", "BeginTx", "BeginFunc", "Commit", "Rollback"}

// transactionMethods are the statement methods that begin or end a transaction, by what each does.
var transactionMethods = map[string]statementKind{"Begin": begins, "BeginCurrent": begins, "BeginTx": begins, "BeginFunc": begins, "Commit": commits, "Rollback": rollsBack}

// answerTypes are net/http's types through which a route reads its request and writes its answer:
// their methods change nothing another request reads.
var answerTypes = []string{"Request", "ResponseWriter", "Header"}

// statementKind is what a statement does. A batch's send (sendsBatch) is judged by the statements
// its batch queues, each at its Queue.
type statementKind int

const (
	sendsSQL statementKind = iota
	begins
	commits
	rollsBack
	copies
	sendsBatch
)

// Where a statement is sent, beside a parameter of its function: the route's transaction, or any
// other value.
const (
	onOther = -1
	onTx    = -2
)

// writeArg is what a reached call hands one parameter of the function it runs: the route's
// transaction, one of the caller's parameters it never assigns, or any other value, and, for a
// string, its text as package sqltext folds it, or, where the fold cannot read it, each constant
// it may hold (program.Sink.ConstantTexts).
type writeArg struct {
	tx    bool
	param int
	text  string
	known bool
	texts []string
}

// place is where a finding goes: a position of the pass's files, or a site of another package's.
type place struct {
	at   token.Pos
	site report.Site
}

// writeSite is one reached call of a function: its caller, where, and the call that hands the
// function its arguments, from shift on: an api caller's from its syntax (expr), any other's from
// its summary (site). passed marks a function handed as a value or declared as a literal, whose
// parameters no argument of the call places.
type writeSite struct {
	caller *node
	at     place
	expr   *ast.CallExpr
	site   *program.CallSite
	shift  int
	passed bool
}

// writeStatement is a statement a function the walk reached sends: its site (Census.Resolution's
// key), what it does, the parameter it is sent on (onTx, onOther), the parameter that holds its
// SQL or -1, and its SQL's text where that is no parameter, or each constant it may hold;
// admitted marks the handler's own begin.
type writeStatement struct {
	fn       *node
	at       place
	key      SiteKey
	kind     statementKind
	recv     int
	sql      int
	text     string
	known    bool
	texts    []string
	admitted bool
}

// paramCall is a call of a function's own parameter of a func type, at index.
type paramCall struct {
	fn    *node
	index int
	at    place
}

// heldCall is a call of an implementation the type gate holds: the callee, its call, and whether
// a judge's walk met it, which it keeps once entered.
type heldCall struct {
	callee  *node
	site    writeSite
	judging bool
}

// rowRead is a call of a row's Scan or of a method of a batch's results whose receiver comes
// from a statement the walk reads (rowOrigin), held until the walk has met every caller of the
// function whose parameter it is sent on: method is the statement's (QueryRow, Query, SendBatch),
// recv what it is sent on (onTx, onOther or a parameter of the calling function or of the one
// that declares it), judging whether a judge's walk met the call, and entered each callee the walk
// entered for it.
type rowRead struct {
	site    *program.CallSite
	call    writeSite
	method  string
	recv    sentOn
	judging bool
	entered map[*node]bool
}

// writesWalk is one walk of the reader: the capability route's, or the one beneath a Drops stop
// (drops), which holds no route transaction and makes items rather than findings.
type writesWalk struct {
	c     *checker
	table Census
	drops bool
	sql   *sqltext.Result
	// tx is the variable the handler's read-only BeginTx answers, and begin that call.
	tx    *types.Var
	begin *ast.CallExpr
	// judgeType and readType are the element types of judgesVar and bodyTargetsVar; judges and
	// reads the functions declared there.
	judgeType, readType types.Type
	judges, reads       []*node
	// reached is each function the walk ran, and judged each one a judge's walk ran.
	reached    map[*node]bool
	judged     map[*node]bool
	judging    bool
	sites      map[*node][]writeSite
	statements []writeStatement
	paramCalls []paramCall
	findings   []finding
	items      map[string]int
	resolved   map[int]bool
	called     map[SiteKey]bool
	// builtMet is each Census.BuiltReads entry the walk met at a statement it cannot read.
	builtMet map[SiteKey]bool
	// unkept is each call outside the module each function of the program no summary keeps runs
	// (program.Package.Unkept), by the function's package path and name there, once read.
	unkept map[program.Ref][]outsideCall
	// assignedVars is each package-level variable the program assigns or takes the address of
	// (program.Package.AssignedVars), once read.
	assignedVars map[string]bool
	// gate holds each call of an interface method until a type its callee implements it for is
	// admitted, as it holds the census's walks for an interface declared outside the module
	// (typeGate): a value reaches an interface, the module's own or another's, only by a conversion.
	gate typeGate[heldCall]
	// rowReads is each rowRead the walk met, which settleRowReads enters.
	rowReads []*rowRead
}

// writes is each finding of the walk of the capability route's writes, and of the entries of
// Census.Resolution, Census.Calls and Census.DocsReads it no longer meets. A program with no
// capability route holds nothing to walk.
func (c *checker) writes(r *run, table Census, judges map[string]judge) []finding {
	handler, findings := c.capabilityHandler()
	if handler == nil {
		return findings
	}
	w := c.newWritesWalk(r, table, false)
	layerTypes, faults := c.checkLayerTypes(table.CheckLayers, r)
	maps.Copy(w.gate.converted, layerTypes)
	findings = append(findings, faults...)
	w.tx, w.begin = c.routeTransaction(handler)
	if w.tx == nil {
		w.findings = append(w.findings, c.findingAt(handler, checkWrites, "the census finds no read-only BeginTx the handler's transaction is begun with, "+
			"so it cannot tell a statement on the check's transaction from one off it: begin it as tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, …})"))
	}
	reads, faults := c.bodyReads()
	findings = append(findings, faults...)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w.judges = append(w.judges, judges[route].node)
	}
	w.reads = reads
	w.judging = true
	w.visit(c.apiNode(judgeStepName))
	for _, origin := range append(slices.Clone(w.judges), w.reads...) {
		w.visit(origin)
	}
	w.judging = false
	w.visit(handler)
	w.settleRowReads()
	w.judgeStatements()
	w.judgeParamCalls()
	findings = append(findings, w.findings...)
	for index, entry := range table.Resolution {
		if !w.resolved[index] {
			findings = append(findings, c.staleAt(entry.Site.Function, checkWrites, "Census.Resolution names its "+entry.Site.Form+" "+strconv.Itoa(entry.Site.Ordinal)+
				", which the walk from the capability route's handler does not reach as a statement that writes "+entry.writes()+": point the entry at the statement it names"))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(table.Calls), compareSites) {
		if !w.called[key] {
			findings = append(findings, c.staleAt(key.Function, checkWrites, "Census.Calls names its call of a Deps field "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which the walk of the capability route's writes does not meet: point the entry at the call it names"))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(table.BuiltReads), compareSites) {
		if !w.builtMet[key] {
			findings = append(findings, c.staleAt(key.Function, checkWrites, "Census.BuiltReads names its statement "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which the walk of the capability route's writes does not meet as a statement whose SQL it cannot read: take the entry off, or point it at the statement it names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.DocsReads)) {
		if len(c.named[name]) == 0 && !c.declaredElsewhere(name) {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.DocsReads names a method of docs.Service the program does not hold: point the entry at the method it names"))
		}
	}
	return findings
}

// dropWrites is each write, and each statement whose SQL the census cannot read, that the reader
// finds beneath nodes, a Drops stop's functions, off any transaction: "<function> writes <table>"
// and "<function> writes unread", with its count.
func (c *checker) dropWrites(r *run, nodes []*node) map[string]int {
	w := c.newWritesWalk(r, Census{}, true)
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

// newWritesWalk is a walk of the writes of the capability route, or beneath a Drops stop (drops),
// under run r. Beneath a Drops stop, of a route any row of routeLayerTable may wrap, what the
// walk of routeLayers converts is admitted from the start; the capability route's own rows are
// Census.CheckLayers (checkLayerTypes).
func (c *checker) newWritesWalk(r *run, table Census, drops bool) *writesWalk {
	w := &writesWalk{
		c: c, table: table, drops: drops, sql: c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		reached: map[*node]bool{}, judged: map[*node]bool{}, sites: map[*node][]writeSite{},
		items: map[string]int{}, resolved: map[int]bool{}, called: map[SiteKey]bool{}, builtMet: map[SiteKey]bool{},
		gate: newTypeGate[heldCall](r),
	}
	if drops && r.layers != nil {
		maps.Copy(w.gate.converted, r.layers.converted)
	}
	if !drops {
		w.judgeType = c.mapElement(judgesVar)
		w.readType = c.mapElement(bodyTargetsVar)
	}
	return w
}

// checkLayerTypes is each type the wrappers of the rows of routeLayerTable that names names
// (Census.CheckLayers) convert, read from the walk from each row's wrap function, since those
// wrappers run on the capability route's request; and the finding of each name that is no row's
// wrap.
func (c *checker) checkLayerTypes(names []string, r *run) (map[string]bool, []finding) {
	wraps := map[string]*node{}
	for _, row := range c.layerTable.rows {
		if wrap := row.named["wrap"]; wrap != nil {
			wraps[wrap.name] = wrap
		}
	}
	converted := map[string]bool{}
	var findings []finding
	for _, name := range names {
		wrap := wraps[name]
		if wrap == nil {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.CheckLayers names "+name+", which is the wrap of no row of routeLayerTable: "+
				"name each row whose applies holds for the capability route by its wrap function"))
			continue
		}
		maps.Copy(converted, r.walkFrom("", wrap).converted)
	}
	return converted, findings
}

// mapElement is the element type of package api's package-level map name, nil where it has none.
func (c *checker) mapElement(name string) types.Type {
	variable, ok := c.pass.Pkg.Scope().Lookup(name).(*types.Var)
	if !ok {
		return nil
	}
	if held, ok := variable.Type().Underlying().(*types.Map); ok {
		return held.Elem()
	}
	return nil
}

// capabilityHandler is the handler the route table mounts the capability route with, nil where the
// table mounts no capability route; and the fault of a handler the census cannot read.
func (c *checker) capabilityHandler() (*node, []finding) {
	for _, route := range c.read.Table.Routes() {
		if route.Name() != capabilityRoute {
			continue
		}
		for _, declared := range c.read.Declared {
			if declared.Declaration == route.Declaration && declared.Handler != nil {
				if handler := c.nodeOf(declared.Handler); handler != nil && handler.api {
					return handler, nil
				}
			}
		}
		return nil, []finding{{check: checkWrites, subject: capabilityRoute, message: "the census cannot read the capability route's handler, whose writes it walks: declare it as a method of package api's server"}}
	}
	return nil, nil
}

// routeTransaction is the variable the handler's own read-only BeginTx answers, and that call.
func (c *checker) routeTransaction(handler *node) (*types.Var, *ast.CallExpr) {
	var tx *types.Var
	var begin *ast.CallExpr
	ast.Inspect(handler.body, func(visited ast.Node) bool {
		if _, literal := visited.(*ast.FuncLit); literal || tx != nil {
			return false
		}
		assign, ok := visited.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
			return true
		}
		call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := c.calledFunc(call)
		if fn == nil || (fn.Name() != "BeginTx" && fn.Name() != "Begin" && fn.Name() != "BeginCurrent") || !readOnly(call) {
			return true
		}
		ident, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}
		object := c.pass.TypesInfo.ObjectOf(ident)
		if variable, ok := object.(*types.Var); ok {
			tx, begin = variable, call
		}
		return false
	})
	return tx, begin
}

// readOnly reports whether a BeginTx call opens a read-only transaction: an argument names
// ReadOnly, as program's summary reads it.
func readOnly(call *ast.CallExpr) bool {
	read := false
	for _, argument := range call.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}

// bodyReads reads each declareStepBodyTargets("<METHOD> /api/v2<pattern>", (*server).<read>) call
// of package api's non-test files, and the faults of a call the census cannot read.
func (c *checker) bodyReads() ([]*node, []finding) {
	var reads []*node
	var faults []finding
	for _, file := range c.files {
		ast.Inspect(file, func(visited ast.Node) bool {
			call, ok := visited.(*ast.CallExpr)
			if !ok || c.calledName(call) != bodyTargetsDeclarationName {
				return true
			}
			if len(call.Args) != 2 {
				faults = append(faults, finding{at: call.Pos(), check: checkInput, subject: bodyTargetsDeclarationName, message: "declareStepBodyTargets takes a route and a read"})
				return true
			}
			read := c.functionValue(call.Args[1])
			if read == nil {
				faults = append(faults, finding{at: call.Pos(), check: checkInput, subject: bodyTargetsDeclarationName,
					message: "declareStepBodyTargets names a read the census cannot read: name it as (*server).<read>"})
				return true
			}
			if !slices.Contains(reads, read) {
				reads = append(reads, read)
			}
			return true
		})
	}
	return reads, faults
}

// visit runs n and walks what it runs, once the types n converts are admitted.
func (w *writesWalk) visit(n *node) {
	if n == nil || w.reached[n] {
		return
	}
	w.reached[n] = true
	if w.judging {
		w.judged[n] = true
	}
	w.gate.convert(w.c.convertedBy(n), w.release)
	switch {
	case n.api:
		w.readSyntax(n)
	case n.fn != nil:
		w.readSummary(n)
	}
}

// release enters held, a call the gate held, as the walk that met it.
func (w *writesWalk) release(held heldCall) {
	judging := w.judging
	w.judging = held.judging
	w.edge(held.callee, held.site)
	w.judging = judging
}

// edge records site, a reached call of callee, and walks callee: but a function Census.OutboundReads
// names, which the walk passes, and one Census.ResolutionCalls names, which it passes only on the
// walk from the handler, however the call reaches it.
func (w *writesWalk) edge(callee *node, site writeSite) {
	if callee == nil {
		return
	}
	if _, resolution := w.table.ResolutionCalls[callee.name]; resolution {
		if w.judging || w.judged[site.caller] {
			w.report(site.caller, site.at, "it calls "+callee.name+", which Census.ResolutionCalls admits only on the walk from the capability route's handler, the caller "+
				"resolution's own: a judge reaches it here, so move the call out of the judge's path")
		}
		return
	}
	if _, read := w.table.OutboundReads[callee.name]; read {
		return
	}
	w.sites[callee] = append(w.sites[callee], site)
	w.visit(callee)
}

// report is a finding of the walk at where in n, or, for the walk beneath a Drops stop, nothing.
func (w *writesWalk) report(n *node, where place, message string) {
	if w.drops {
		return
	}
	w.findings = append(w.findings, finding{at: where.at, site: where.site, check: checkWrites, subject: n.function(), message: message})
}

// placeOf is where pos of n's summary is.
func placeOf(n *node, pos program.Pos) place {
	return place{site: n.fn.Package.Site(pos)}
}

// readSyntax reads an api function from its syntax: each call its own body makes, a go and a
// deferred one among them, and each literal it declares.
func (w *writesWalk) readSyntax(n *node) {
	sites := map[report.Site][]*program.CallSite{}
	if n.fn != nil {
		for _, site := range n.fn.Calls {
			sites[site.Site()] = append(sites[site.Site()], site)
		}
	}
	forms := map[string]int{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			w.edge(w.c.byLit[x], writeSite{caller: n, at: place{at: x.Pos()}, passed: true})
			return false
		case *ast.CallExpr:
			w.readCall(n, x, w.siteAt(x, sites), forms)
		}
		return true
	})
}

// siteAt is the call the summary keeps at x's place, nil where it keeps none.
func (w *writesWalk) siteAt(x *ast.CallExpr, sites map[report.Site][]*program.CallSite) *program.CallSite {
	at, ok := report.SiteOf(w.c.pass, x.Pos())
	if !ok {
		return nil
	}
	name := ""
	if fn := w.c.calledFunc(x); fn != nil {
		name = w.c.siteName(fn)
	}
	for _, held := range sites[at] {
		if held.Name == name && held.Call.Arity == len(x.Args) {
			return held
		}
	}
	return nil
}

// readCall reads one call of an api function's body.
func (w *writesWalk) readCall(n *node, x *ast.CallExpr, site *program.CallSite, forms map[string]int) {
	info := w.c.pass.TypesInfo
	if value, ok := info.Types[x.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return
	}
	at := place{at: x.Pos()}
	fn := w.c.calledFunc(x)
	// ruleAtCallOf stores its rule in the answer for the write to call; the check never runs it.
	if fn == nil || funcName(fn) != ruleAtCallOfName {
		passed := writeSite{caller: n, at: at, expr: x, site: site, passed: true}
		for _, argument := range x.Args {
			if value := w.c.functionValue(argument); value != nil && value.lit == nil {
				w.edge(value, passed)
			}
		}
		if site != nil {
			for _, handed := range site.Handed {
				w.edge(w.c.nodes[handed], passed)
			}
		}
	}
	if field, form, ok := w.depsCall(x); ok {
		forms["deps "+form]++
		w.depsRule(n, x, field, SiteKey{Function: n.name, Form: form, Ordinal: forms["deps "+form]})
		return
	}
	if fn == nil {
		w.valueCall(n, x, site, at)
		return
	}
	if kind, sql, ok := statementCall(fn, x); ok {
		forms[fn.Name()]++
		w.syntaxStatement(n, x, fn, kind, sql, SiteKey{Function: n.name, Form: fn.Name(), Ordinal: forms[fn.Name()]})
		return
	}
	recv := fn.Signature().Recv()
	call := writeSite{caller: n, at: at, expr: x, site: site}
	switch {
	case !report.InModule(fn.Pkg().Path()):
		outside := outsideOf(fn)
		if len(x.Args) > 0 {
			if value := info.Types[x.Args[0]].Value; value != nil {
				outside.arg = value.ExactString()
			}
		}
		w.outside(n, at, outside, "")
		if site != nil {
			w.implementations(site, call)
		}
	case recv != nil && types.IsInterface(recv.Type()):
		w.moduleInterface(n, at, site, call, funcName(fn))
	case w.nonSQLWrite(n, at, funcName(fn), fn.Pkg().Path(), methodType(fn), fn.Name()):
	case w.outboundRead(funcName(fn)):
	default:
		callee := w.c.nodeOf(fn)
		if !callee.api && callee.fn == nil {
			name := funcName(fn)
			w.unkeptCalls(n, at, program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}, name)
		}
		w.edge(callee, call)
	}
}

// methodType is the name of the named type fn is a method of, "" for a function.
func methodType(fn *types.Func) string {
	if recv := fn.Signature().Recv(); recv != nil {
		if named := namedOf(recv.Type()); named != nil {
			return named.Obj().Name()
		}
	}
	return ""
}

// arg is what site hands the parameter index of the function it runs, and false where the call
// places no argument there.
func (w *writesWalk) arg(site writeSite, index int) (writeArg, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.argOf(site.caller, site.expr.Args[at]), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		arg := writeArg{param: -1}
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				arg.param = held.Param
				return arg, true
			}
		}
		for _, each := range site.site.Call.Args {
			if each.Index == at {
				arg.text, arg.known, arg.texts, arg.param = each.Text, each.Known, w.constants(each.Texts, each.TextVars), each.Param
			}
		}
		return arg, true
	}
	return writeArg{}, false
}

// argOf is what argument, an argument of a call n makes, hands its parameter.
func (w *writesWalk) argOf(n *node, argument ast.Expr) writeArg {
	arg := writeArg{param: -1}
	if ident, ok := ast.Unparen(argument).(*ast.Ident); ok {
		if variable, ok := w.c.pass.TypesInfo.Uses[ident].(*types.Var); ok {
			if w.tx != nil && variable == w.tx {
				arg.tx = true
				return arg
			}
			if index := slices.Index(n.params, variable); index >= 0 && !assigned(w.c.pass.TypesInfo, n.body, variable) {
				arg.param = index
				return arg
			}
		}
	}
	text, known := w.sql.Text(argument)
	arg.text, arg.known = sqltext.Collapse(text), known
	if !known && isStringType(w.c.pass.TypesInfo.TypeOf(argument)) {
		if texts, vars, ok := w.c.sinkOf(n).ConstantTexts(w.sql, argument); ok {
			for _, each := range texts {
				arg.texts = append(arg.texts, sqltext.Collapse(each))
			}
			arg.texts = w.constants(arg.texts, vars)
		}
	}
	return arg
}

// constants is texts, each constant a statement's SQL may hold (program.SQL.Texts), where each
// package-level variable of vars, which some of them come from, still holds its declared value,
// built of constants alone; nil where one does not: a function of the module assigns it or takes
// its address, init included, or a declaration takes its address (program.Package.AssignedVars),
// or its value takes what is no constant.
func (w *writesWalk) constants(texts, vars []string) []string {
	if len(vars) == 0 {
		return texts
	}
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	if w.assignedVars == nil {
		w.assignedVars = map[string]bool{}
		for _, pkg := range w.c.prog.Packages {
			for _, name := range pkg.AssignedVars {
				w.assignedVars[name] = true
			}
		}
	}
	for _, name := range vars {
		declared := w.c.code.decls[name]
		if declared == nil || w.assignedVars[name] || !constantText(w.c.code, declared.Value, map[string]bool{}) {
			return nil
		}
	}
	return texts
}

// constantText reports whether text, a declaration's value, is built of constants alone: literals,
// constants and package-level declarations whose own values are.
func constantText(code *builtCode, text program.Text, seen map[string]bool) bool {
	switch text.Kind {
	case program.TextConst:
		return true
	case program.TextAll:
		for _, each := range text.Of {
			if !constantText(code, each, seen) {
				return false
			}
		}
		return true
	case program.TextDecl:
		if seen[text.Name] {
			return true
		}
		seen[text.Name] = true
		declared := code.decls[text.Name]
		return declared != nil && constantText(code, declared.Value, seen)
	}
	return false
}

// assigned reports whether body assigns variable, or takes its address, anywhere.
func assigned(info *types.Info, body *ast.BlockStmt, variable *types.Var) bool {
	is := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	found := false
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(x.Lhs, is)
		case *ast.IncDecStmt:
			found = found || is(x.X)
		case *ast.UnaryExpr:
			found = found || x.Op == token.AND && is(x.X)
		case *ast.RangeStmt:
			found = found || x.Tok == token.ASSIGN && (x.Key != nil && is(x.Key) || x.Value != nil && is(x.Value))
		}
		return !found
	})
	return found
}

// implementations walks each function site runs: what it names, what its variable or field holds,
// but a Scan of a row no function hands on as a pgx.Row (rowCallee), and, for a call of an
// interface method, the method of a type the gate has not admitted.
func (w *writesWalk) implementations(site *program.CallSite, call writeSite) {
	if rowReadCall(site) {
		if method, recv, ok := w.c.rowOrigin(call.caller, call.expr, call.site, w.tx); ok {
			w.rowReads = append(w.rowReads, &rowRead{site: site, call: call, method: method, recv: recv, judging: w.judging, entered: map[*node]bool{}})
			return
		}
	}
	gated := len(site.Implementers) > 0
	for callee := range site.Runs() {
		node := w.c.nodes[callee]
		if node == nil || !w.c.rowCallee(site, node) {
			continue
		}
		held := heldCall{callee: node, site: shifted(node, call, site.Call.Arity), judging: w.judging}
		if gated {
			if types, ok := w.c.implementing(site, callee); ok && !w.gate.admits(types) {
				w.gate.hold(types, held)
				continue
			}
		}
		w.edge(held.callee, held.site)
	}
}

// settleRowReads enters, for each rowRead, the callees its statement lets it run: each one where
// some reading of the statement's receiver is no transaction of the check's, or the census cannot
// tell; where every reading is the check's transaction, those of a type a statement of that
// method on the transaction can answer (txAnswered). Entering meets more callers and more row
// reads, so it goes on until a pass enters nothing.
func (w *writesWalk) settleRowReads() {
	for changed := true; changed; {
		changed = false
		for _, read := range w.rowReads {
			var allowed map[string]bool
			if w.onTxAlone(read.recv.fn, read.recv.param, map[sentOn]bool{}) {
				allowed = w.gate.run.txAnswered(read.method)
			}
			for callee := range read.site.Runs() {
				node := w.c.nodes[callee]
				if node == nil || read.entered[node] || !w.c.rowCallee(read.site, node) {
					continue
				}
				types, typed := w.c.implementing(read.site, callee)
				if allowed != nil && typed && !slices.ContainsFunc(types, func(key string) bool { return allowed[key] }) {
					continue
				}
				read.entered[node], changed = true, true
				held := heldCall{callee: node, site: shifted(node, read.call, read.site.Call.Arity), judging: read.judging}
				if typed && !w.gate.admits(types) {
					w.gate.hold(types, held)
					continue
				}
				w.release(held)
			}
		}
	}
}

// onTxAlone reports whether every reading of recv, what a statement of fn is sent on, is the
// check's transaction: onTx, or a parameter each reached call of fn hands the transaction, or a
// parameter that is so in turn (sentArg). A passed callback counts only where its receiver's
// summary follows every use through calls or argument forwarding (passedOnTx).
func (w *writesWalk) onTxAlone(fn *node, recv int, seen map[sentOn]bool) bool {
	switch {
	case recv == onTx:
		return true
	case recv < 0:
		return false
	}
	if seen[sentOn{fn, recv}] {
		return true
	}
	seen[sentOn{fn, recv}] = true
	sites := w.sites[fn]
	if len(sites) == 0 {
		return false
	}
	for _, site := range sites {
		if site.passed {
			if !w.passedOnTx(fn, recv, site, seen) {
				return false
			}
			continue
		}
		sent, ok := w.sentArg(site, recv)
		if !ok || !w.onTxAlone(sent.fn, sent.param, seen) {
			return false
		}
	}
	return true
}

// sentArg is what site hands its callee's parameter index, as sentValue reads it in package api's
// syntax, and as the summary's Holds read it in any other; ok is false where the census reads no
// argument there.
func (w *writesWalk) sentArg(site writeSite, index int) (sentOn, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.c.sentValue(site.caller, site.expr.Args[at], w.tx), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				return sentOn{site.caller, held.Param}, true
			}
		}
		return sentOn{site.caller, onOther}, true
	}
	return sentOn{}, false
}

// shifted is call for callee, an api function call runs through a value: a method run through a
// method expression's value takes its receiver as the call's first argument.
func shifted(callee *node, call writeSite, arity int) writeSite {
	if callee.object != nil && callee.object.Signature().Recv() != nil && len(callee.params) == arity-1 {
		call.shift = 1
	}
	return call
}

// valueCall reads a call of an api function's body that names no function: a literal called in
// place, a call through a func value, and a method of the error interface.
func (w *writesWalk) valueCall(n *node, x *ast.CallExpr, site *program.CallSite, at place) {
	info := w.c.pass.TypesInfo
	fun := ast.Unparen(x.Fun)
	call := writeSite{caller: n, at: at, expr: x, site: site}
	if lit, ok := fun.(*ast.FuncLit); ok {
		w.edge(w.c.byLit[lit], call)
		return
	}
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection, ok := info.Selections[selector]; ok && selection.Kind() == types.MethodVal && selection.Obj().Pkg() == nil {
			if site != nil {
				w.implementations(site, call)
			}
			return
		}
	}
	value := info.TypeOf(x.Fun)
	switch {
	case value == nil:
	case w.judgeType != nil && types.Identical(value, w.judgeType):
		for _, judge := range w.judges {
			w.edge(judge, shifted(judge, call, len(x.Args)))
		}
		return
	case w.readType != nil && types.Identical(value, w.readType):
		for _, read := range w.reads {
			w.edge(read, shifted(read, call, len(x.Args)))
		}
		return
	}
	if named, ok := types.Unalias(value).(*types.Named); ok && named.Obj().Pkg() != nil && !report.InModule(named.Obj().Pkg().Path()) {
		w.outside(n, at, outsideCall{path: named.Obj().Pkg().Path(), recv: named.Obj().Name(), value: true}, "")
		return
	}
	if site != nil && (len(site.Named) > 0 || len(site.Stored) > 0) {
		w.implementations(site, call)
		return
	}
	if ident, ok := fun.(*ast.Ident); ok {
		if variable, ok := info.Uses[ident].(*types.Var); ok {
			if index := slices.Index(n.params, variable); index >= 0 && !assigned(info, n.body, variable) {
				w.paramCalls = append(w.paramCalls, paramCall{fn: n, index: index, at: at})
				return
			}
		}
	}
	w.report(n, at, "it calls "+types.ExprString(x.Fun)+", a func value that holds no function the census can name, so the walk of the capability route's writes "+
		"cannot follow it: call the function itself, or store only functions the program names in what it calls through")
}

// moduleInterface reads a call of a method name of an interface of the module: the walk runs each
// implementation the program lists, and reports a call whose implementations it cannot list, or
// that a type outside the module can implement.
func (w *writesWalk) moduleInterface(n *node, at place, site *program.CallSite, call writeSite, name string) {
	if site == nil || len(site.Named) == 0 {
		w.report(n, at, "it calls "+name+", a method of an interface of the module whose implementations the program cannot list, so the walk of the "+
			"capability route's writes cannot follow it: call a function the program holds")
		return
	}
	if site.Call.Names.Interface > 0 {
		key := site.Func.Package.Interfaces[site.Call.Names.Interface-1].Key
		if w.c.outsideInterface(key) {
			w.report(n, at, "it calls "+name+", a method of an interface a type outside the module can implement, so the walk of the capability route's "+
				"writes cannot tell what it runs: call a function the program holds")
		}
	}
	w.implementations(site, call)
}

// nonSQLWrite reports whether a call of name, path.recv.method, is a write that is no SQL, which
// it judges at the call and does not enter: a method of docs.Service, the ledger's Queue and a
// graphstore writer.
func (w *writesWalk) nonSQLWrite(n *node, at place, name, path, recv, method string) bool {
	switch {
	case path == docsPath && recv == "Service":
		if _, read := w.table.DocsReads[name]; !read {
			w.report(n, at, "it calls "+name+", a method of docs.Service that Census.DocsReads does not name as a read, so the capability route may write through it: "+
				"read through a method the list names, with why it writes nothing, or move the call out of the judge's path")
		}
		return true
	case path == docsPath && recv == "Ledger" && method == "Queue":
		w.report(n, at, "it calls "+name+", which queues a document write for the ledger's write phase: the capability route writes nothing, so move the call out of the judge's path")
		return true
	case path == graphstorePath && recv == "" && slices.Contains(graphstoretest.WriteFunctions(), method):
		w.report(n, at, "it calls "+name+", a graphstore writer: the capability route writes nothing, so move the call out of the judge's path")
		return true
	}
	return false
}

// outboundRead reports whether name, a function of the module, is an outbound read
// Census.OutboundReads names, which the walk passes and does not enter.
func (w *writesWalk) outboundRead(name string) bool {
	_, read := w.table.OutboundReads[name]
	return read
}

// unkeptCalls judges, at where in n, each call outside the module that ref, a function of another
// package no summary keeps, runs, which n's call of it runs through it (program.Package.Unkept);
// name is ref as the census names it. Such a function sends no statement and calls nothing the
// summaries keep, so the walk has nothing else to read of it.
func (w *writesWalk) unkeptCalls(n *node, where place, ref program.Ref, name string) {
	if w.unkept == nil {
		w.unkept = map[program.Ref][]outsideCall{}
		for _, pkg := range w.c.prog.Packages {
			for _, fn := range pkg.Unkept {
				for _, call := range fn.Calls {
					key := program.Ref{Path: pkg.Path, Name: fn.Name}
					w.unkept[key] = append(w.unkept[key], outsideIn(pkg, call))
				}
			}
		}
	}
	for _, call := range w.unkept[ref] {
		if _, _, statement := outsideStatement(call); statement {
			w.report(n, where, "it calls "+name+", which runs "+call.String()+", a statement the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it: send it from a function of the module with a constant")
			continue
		}
		w.outside(n, where, call, name)
	}
}

// depsCall reads x as a call of a method or a func value of a field of package api's Deps: the
// field, and the form its site is keyed by, the method's or the field's name.
func (w *writesWalk) depsCall(x *ast.CallExpr) (*types.Var, string, bool) {
	info := w.c.pass.TypesInfo
	selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	selection, ok := info.Selections[selector]
	if !ok {
		return nil, "", false
	}
	if field, ok := selection.Obj().(*types.Var); ok && selection.Kind() == types.FieldVal && w.depsField(field) {
		return field, field.Name(), true
	}
	if selection.Kind() != types.MethodVal {
		return nil, "", false
	}
	inner, ok := ast.Unparen(selector.X).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	held, ok := info.Selections[inner]
	if !ok || held.Kind() != types.FieldVal {
		return nil, "", false
	}
	field, ok := held.Obj().(*types.Var)
	if !ok || !w.depsField(field) {
		return nil, "", false
	}
	return field, selection.Obj().Name(), true
}

// depsField reports whether field is a field of package api's Deps.
func (w *writesWalk) depsField(field *types.Var) bool {
	name, ok := w.c.pass.Pkg.Scope().Lookup(depsType).(*types.TypeName)
	if !ok {
		return false
	}
	fields, ok := name.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range fields.NumFields() {
		if fields.Field(index) == field {
			return true
		}
	}
	return false
}

// depsRule judges a call of a Deps field at key: main wires each field in, so the program cannot
// tell what it runs, and only Census.Calls passes it, as a read or followed into implementations
// the program holds.
func (w *writesWalk) depsRule(n *node, x *ast.CallExpr, field *types.Var, key SiteKey) {
	at := place{at: x.Pos()}
	what := "Deps." + field.Name()
	if key.Form != field.Name() {
		what += "." + key.Form
	}
	entry, named := w.table.Calls[key]
	w.called[key] = named
	switch {
	case !named:
		w.report(n, at, "it calls "+what+", a field of Deps main wires in, which Census.Calls names neither a read nor followed into its implementations, "+
			"so the capability route may write through it: move the call out of the judge's path, or name it with why it writes nothing")
	case entry.Read:
	default:
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			if len(implementations) == 0 {
				w.report(n, at, "it calls "+what+", which Census.Calls follows into "+name+", a function outside package api's closure, so the walk cannot judge it: "+
					"name the call a read, with why it writes nothing, or move it out of the judge's path")
				continue
			}
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: at, expr: x})
			}
		}
	}
}

// statementCall reads x, a call of fn, as a statement: what it does, and the argument that holds
// its SQL (-1 for none). A statement method is one of a statement receiver, or a pgx function
// that begins a transaction, or the queue of a pgx batch, whose SQL its send sends.
func statementCall(fn *types.Func, x *ast.CallExpr) (statementKind, int, bool) {
	path := fn.Pkg().Path()
	recv := fn.Signature().Recv()
	if recv == nil {
		if strings.HasPrefix(path, pgxModule) && (fn.Name() == "BeginFunc" || fn.Name() == "BeginTxFunc") {
			return begins, -1, true
		}
		return 0, 0, false
	}
	if path == pgxModule && methodType(fn) == "Batch" && fn.Name() == "Queue" {
		return sendsSQL, 0, len(x.Args) > 0
	}
	if !slices.Contains(statementMethods, fn.Name()) || !statementReceiver(fn) {
		return 0, 0, false
	}
	params := fn.Signature().Params()
	if params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return 0, 0, false
	}
	switch fn.Name() {
	case "Exec", "Query", "QueryRow":
		if params.Len() < 2 || !isStringType(params.At(1).Type()) || len(x.Args) < 2 {
			return 0, 0, false
		}
		return sendsSQL, 1, true
	case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
		return begins, -1, true
	case "Commit":
		return commits, -1, true
	case "Rollback":
		return rollsBack, -1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return sendsBatch, -1, true
	}
	return 0, 0, false
}

// statementReceiver reports whether fn, a method, is a statement receiver's: one of a type
// outside the module, of an interface, or of program.DatabaseReceivers.
func statementReceiver(fn *types.Func) bool {
	recv := fn.Signature().Recv().Type()
	return !report.InModule(fn.Pkg().Path()) || types.IsInterface(recv) || slices.Contains(program.DatabaseReceivers, namedKey(recv))
}

func isStringType(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// syntaxStatement reads x, a statement an api function n sends, at key.
func (w *writesWalk) syntaxStatement(n *node, x *ast.CallExpr, fn *types.Func, kind statementKind, sql int, key SiteKey) {
	statement := writeStatement{fn: n, at: place{at: x.Pos()}, key: key, kind: kind, recv: onOther, sql: -1}
	if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Signature().Recv() != nil {
		receiver := w.argOf(n, selector.X)
		switch {
		case receiver.tx:
			statement.recv = onTx
		case receiver.param >= 0:
			statement.recv = receiver.param
		}
	}
	statement.admitted = kind == begins && x == w.begin
	if sql >= 0 {
		text := w.argOf(n, x.Args[sql])
		statement.sql = text.param
		statement.text, statement.known, statement.texts = text.text, text.known, text.texts
	}
	w.statements = append(w.statements, statement)
}

// readSummary reads a function of another package from its summary: each call it keeps, each
// statement it sends, each call outside the module it runs (program.Function.Outside), each
// graphstore writer it calls, and each literal its body holds.
func (w *writesWalk) readSummary(n *node) {
	fn := n.fn
	type held struct {
		at     program.Pos
		method string
		write  writeStatement
	}
	var statements []held
	statementAt := map[program.Pos]bool{}
	add := func(at program.Pos, method string, statement writeStatement) {
		statementAt[at] = true
		statements = append(statements, held{at: at, method: method, write: statement})
	}
	for _, pool := range fn.Function.Pools {
		if !slices.Contains(program.DatabaseReceivers, pool.Receiver) || !report.InModule(pool.Receiver[:strings.LastIndex(pool.Receiver, ".")]) {
			continue
		}
		statement := writeStatement{fn: n, at: placeOf(n, pool.At), recv: onOther, sql: -1}
		switch pool.Method {
		case "Exec", "Query", "QueryRow":
			if pool.SQL == nil {
				continue
			}
			statement.sql, statement.text, statement.known, statement.texts = pool.SQL.Param, pool.SQL.Text, pool.SQL.Known, w.constants(pool.SQL.Texts, pool.SQL.TextVars)
		case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
			statement.kind = begins
		case "CopyFrom":
			statement.kind = copies
		default:
			continue
		}
		add(pool.At, pool.Method, statement)
	}
	for _, sent := range fn.Function.Interfaces {
		method := fn.Package.Strings[sent.Method]
		statement := writeStatement{fn: n, at: placeOf(n, sent.At), recv: onOther, sql: sent.SQL.Param, text: sent.SQL.Text, known: sent.SQL.Known,
			texts: w.constants(sent.SQL.Texts, sent.SQL.TextVars)}
		if sent.Receiver >= 0 {
			statement.recv = sent.Receiver
		}
		add(sent.At, method[strings.LastIndex(method, ".")+1:], statement)
	}
	values := map[program.Pos]bool{}
	for _, call := range fn.Function.Outside {
		at := placeOf(n, call.At)
		outside := outsideIn(fn.Package, call)
		if call.Kind == program.OutsideValue {
			values[call.At] = true
		}
		via := ""
		if call.Via > 0 {
			ref := fn.Package.Refs[call.Via-1]
			via = ref.Path + "." + ref.Name
		}
		switch kind, sql, ok := outsideStatement(outside); {
		case !ok:
			w.outside(n, at, outside, via)
		case statementAt[call.At]:
		case kind == sendsSQL && (call.SQL == nil || via != ""):
			w.report(n, at, "it calls "+outside.String()+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it: send it from a function of the module with a constant")
		default:
			statement := writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: sql}
			if kind == sendsSQL {
				statement.sql, statement.text, statement.known, statement.texts = call.SQL.Param, call.SQL.Text, call.SQL.Known, w.constants(call.SQL.Texts, call.SQL.TextVars)
				if call.Receiver >= 0 {
					statement.recv = call.Receiver
				}
			}
			add(call.At, outside.name, statement)
		}
	}
	paramCalls := map[int]int{}
	for _, use := range fn.Function.Uses {
		for _, index := range use.Calls {
			paramCalls[index] = use.Param
		}
	}
	for index, site := range fn.Calls {
		at := placeOf(n, site.Call.At)
		call := writeSite{caller: n, at: at, site: site}
		for _, handed := range site.Handed {
			w.edge(w.c.nodes[handed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		for _, passed := range site.Passed {
			w.edge(w.c.nodes[passed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		method := site.Callee.Name[strings.LastIndex(site.Callee.Name, ".")+1:]
		recv := ""
		if before, _, isMethod := strings.Cut(site.Callee.Name, "."); isMethod {
			recv = before
		}
		module := report.InModule(site.Callee.Path)
		switch {
		case slices.Contains(statementMethods, method) && (!module || slices.Contains(program.DatabaseReceivers, site.Callee.Path+"."+recv)):
		case slices.Contains(statementMethods, method) && site.Call.Names.Interface > 0:
			if kind, ok := transactionMethods[method]; ok {
				add(site.Call.At, method, writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: -1})
			} else if !statementAt[site.Call.At] && method != "SendBatch" {
				w.report(n, at, "it calls "+site.Name+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the capability "+
					"route's writes cannot judge it: send it through an interface with no Commit, or on a pool")
			}
		case site.Call.Names.Interface > 0 && !module:
			w.implementations(site, call)
		case site.Call.Names.Interface > 0:
			w.moduleInterface(n, at, site, call, site.Name)
		case site.Call.Names.Func != 0:
			if !w.nonSQLWrite(n, at, site.Name, site.Callee.Path, recv, method) && !w.outboundRead(site.Name) {
				w.implementations(site, call)
			}
		case len(site.Stored) > 0 || len(site.Named) > 0:
			w.implementations(site, call)
		case values[site.Call.At]:
		default:
			if param, ok := paramCalls[index]; ok {
				w.paramCalls = append(w.paramCalls, paramCall{fn: n, index: param, at: at})
				continue
			}
			w.report(n, at, "it calls "+site.Call.Expr+", a func value that holds no function the program names, so the walk of the capability route's writes "+
				"cannot follow it: call the function itself, or store only functions the program names in what it calls through")
		}
	}
	slices.SortFunc(statements, func(x, y held) int {
		if x.at.Line != y.at.Line {
			return x.at.Line - y.at.Line
		}
		return x.at.Column - y.at.Column
	})
	forms := map[string]int{}
	for _, each := range statements {
		forms[each.method]++
		each.write.key = SiteKey{Function: n.name, Form: each.method, Ordinal: forms[each.method]}
		w.statements = append(w.statements, each.write)
	}
	for _, write := range fn.Function.StoreWrites {
		w.report(n, placeOf(n, write.At), "it calls graphstore's "+write.Name+", a graphstore writer: the capability route writes nothing, so move the call out of the judge's path")
	}
	for _, literal := range w.c.held[fn] {
		w.edge(w.c.nodes[literal], writeSite{caller: n, at: placeOf(n, literal.Function.At), passed: true})
	}
}

// outsideIn is call, a call outside the module pkg's summary keeps, as the walk names it.
func outsideIn(pkg *program.Package, call program.OutsideCall) outsideCall {
	ref := pkg.Refs[call.Callee]
	held := outsideCall{path: ref.Path, name: ref.Name}
	switch call.Kind {
	case program.OutsideValue:
		held.recv, held.name, held.value = ref.Name, "", true
	case program.OutsideMethod, program.OutsidePointerMethod, program.OutsideInterface:
		held.recv, held.name, _ = strings.Cut(ref.Name, ".")
		held.pointer = call.Kind == program.OutsidePointerMethod
		held.iface = call.Kind == program.OutsideInterface
	}
	return held
}

// outsideStatement reads call, a call outside the module, as a statement, as statementCall reads
// one from the syntax: what it does and the argument that holds its SQL. A QueuedQuery's Exec,
// Query and QueryRow send nothing: each registers the function that reads the result of the
// statement Batch.Queue queued, which the walk follows as a function handed to the call.
func outsideStatement(call outsideCall) (statementKind, int, bool) {
	switch {
	case !strings.HasPrefix(call.path, pgxModule) && !call.iface && call.recv == "":
		return 0, 0, false
	case call.recv == "" && (call.name == "BeginFunc" || call.name == "BeginTxFunc"):
		return begins, -1, strings.HasPrefix(call.path, pgxModule)
	case call.path == pgxModule && call.recv == "Batch" && call.name == "Queue":
		return sendsSQL, 0, true
	case call.path == pgxModule && call.recv == "QueuedQuery":
		return 0, 0, false
	case call.recv == "" || !slices.Contains(statementMethods, call.name):
		return 0, 0, false
	}
	switch call.name {
	case "Exec", "Query", "QueryRow":
		return sendsSQL, 1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return 0, 0, false
	}
	kind := transactionMethods[call.name]
	return kind, -1, true
}

// outsideCall is a call outside the module: of a function of path (name), of a method of its type
// recv (pointer marks a pointer receiver's, iface an interface's), or through a value of its func
// type recv (value); arg is its first argument where that is a constant, as go/constant writes it.
type outsideCall struct {
	path, recv, name, arg string
	pointer, iface, value bool
}

func outsideOf(fn *types.Func) outsideCall {
	call := outsideCall{path: fn.Pkg().Path(), name: fn.Name()}
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if pointer, ok := t.(*types.Pointer); ok {
			call.pointer, t = true, pointer.Elem()
		}
		call.iface = types.IsInterface(t)
		if named := namedOf(t); named != nil {
			call.recv = named.Obj().Name()
		}
	}
	return call
}

func (o outsideCall) String() string {
	name := o.path
	if o.recv != "" {
		name += "." + o.recv
	}
	if o.name != "" {
		name += "." + o.name
	}
	return name
}

// keys are the entries of Census.ResultOnly that name o: its package, its function, its type
// where o is a value method's, an interface method's or a call through a value, its method, and
// its function with its constant first argument ("runtime.GOMAXPROCS(0)").
func (o outsideCall) keys() []string {
	keys := []string{o.path, o.String()}
	if o.recv != "" && !o.pointer {
		keys = append(keys, o.path+"."+o.recv)
	}
	if o.arg != "" {
		keys = append(keys, o.String()+"("+o.arg+")")
	}
	return keys
}

// outside judges a call outside the module, at where in n, run through via where a function of the
// module the program does not keep runs it: pgx's calls other than its statements read what a
// statement answered, a route reads its request and writes its answer, and any other passes only
// where Census.ResultOnly names it, a call of the standard library alone, by itself or in the
// function that makes it ("<function> <call>"), a function literal's call counting as its
// declaring function's, Census.ThirdParty names it by its exact name, the walk then entering each
// implementation of the module its entry follows, or Census.OutboundReads does.
func (w *writesWalk) outside(n *node, where place, call outsideCall, via string) {
	scope := n.function()
	if via != "" {
		scope = via
	}
	named := func(key string) bool {
		_, plain := w.table.ResultOnly[key]
		_, scoped := w.table.ResultOnly[scope+" "+key]
		return plain || scoped
	}
	switch {
	case strings.HasPrefix(call.path, pgxModule):
		return
	case call.path == "net/http" && slices.Contains(answerTypes, call.recv):
		return
	case standardLibrary(call.path) && slices.ContainsFunc(call.keys(), named):
		return
	}
	if entry, read := w.table.ThirdParty[call.String()]; read {
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: where, passed: true})
			}
			if len(implementations) > 0 {
				continue
			}
			if refs := w.c.listedRefs(name); len(refs) > 0 {
				for _, ref := range refs {
					w.unkeptCalls(n, where, ref, name)
				}
				continue
			}
			w.report(n, where, "it calls "+call.String()+", which Census.ThirdParty follows into "+name+", a function outside package api's closure, so the walk "+
				"cannot judge what the call runs: name the implementation main hands it, or move the call out of the judge's path")
		}
		for _, name := range entry.FollowedInterfaces {
			for _, method := range w.moduleImplementations(name) {
				w.enterDeclared(n, where, method)
			}
		}
		return
	}
	if _, read := w.table.OutboundReads[call.String()]; read {
		return
	}
	through := ""
	if via != "" {
		through = " through " + via
	}
	w.report(n, where, "it calls "+call.String()+through+", outside the module, which Census.ResultOnly does not name as computing only its result nor "+
		"Census.ThirdParty or Census.OutboundReads as a read, so the capability route may write through it: move the call out of the judge's path, or name it with why it writes nothing")
}

// enterDeclared walks fn, a function of the module that n's call at where runs: its body where
// package api's syntax or a summary holds it, and otherwise what it runs outside the module, where
// its package's summary lists it as not kept (program.Package.Unkept, program.Package.Idle).
func (w *writesWalk) enterDeclared(n *node, where place, fn *types.Func) {
	callee := w.c.nodeOf(fn)
	if callee.api || callee.fn != nil {
		w.edge(callee, writeSite{caller: n, at: where, passed: true})
		return
	}
	name := funcName(fn)
	ref := program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}
	if !w.c.listed(ref) {
		w.report(n, where, "it runs "+name+", which no summary keeps or lists as not kept, so the walk cannot judge what it runs: "+
			"move the call out of the judge's path")
		return
	}
	w.unkeptCalls(n, where, ref, name)
}

// listedRefs is each function, or method, name names ("<package>.<function>",
// "<package>.<type>.<method>") that the summary of a package of that name lists as not kept. A
// summary, unlike the pass's export data, holds the methods of an unexported type.
func (c *checker) listedRefs(name string) []program.Ref {
	pkgName, member, ok := strings.Cut(name, ".")
	if !ok {
		return nil
	}
	var refs []program.Ref
	for _, pkg := range c.prog.Packages {
		if ref := (program.Ref{Path: pkg.Path, Name: member}); pkg.Name == pkgName && c.listed(ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// listed reports whether the summary of ref's package lists ref as not kept: in Unkept, with
// what it runs outside the module, or in Idle, running nothing.
func (c *checker) listed(ref program.Ref) bool {
	for _, pkg := range c.prog.Packages {
		if pkg.Path != ref.Path {
			continue
		}
		return slices.Contains(pkg.Idle, ref.Name) || slices.ContainsFunc(pkg.Unkept, func(fn program.UnkeptFunc) bool { return fn.Name == ref.Name })
	}
	return false
}

// moduleImplementations is each method, of each named type of a module package the pass imports,
// that the type uses to implement name ("<path>.<interface>"), an interface of another module: the
// methods it declares or takes from an embedded type of the module, never one an embedded
// interface or a type of another module answers, whose implementing value is a type of its own.
func (w *writesWalk) moduleImplementations(name string) []*types.Func {
	path, interfaceName := name[:strings.LastIndex(name, ".")], name[strings.LastIndex(name, ".")+1:]
	packages := map[string]*types.Package{}
	var gather func(pkg *types.Package)
	gather = func(pkg *types.Package) {
		if packages[pkg.Path()] != nil {
			return
		}
		packages[pkg.Path()] = pkg
		for _, imported := range pkg.Imports() {
			gather(imported)
		}
	}
	gather(w.c.pass.Pkg)
	var iface *types.Interface
	if pkg := packages[path]; pkg != nil {
		if declared, ok := pkg.Scope().Lookup(interfaceName).(*types.TypeName); ok {
			iface, _ = declared.Type().Underlying().(*types.Interface)
		}
	}
	if iface == nil {
		return nil
	}
	var methods []*types.Func
	for _, pkgPath := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[pkgPath]
		if !report.InModule(pkgPath) {
			continue
		}
		for _, typeName := range pkg.Scope().Names() {
			declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
			if !ok || types.IsInterface(declared.Type()) {
				continue
			}
			implementing := declared.Type()
			if !types.Implements(implementing, iface) {
				implementing = types.NewPointer(implementing)
				if !types.Implements(implementing, iface) {
					continue
				}
			}
			for method := range iface.Methods() {
				found, _, _ := types.LookupFieldOrMethod(implementing, true, pkg, method.Name())
				fn, ok := found.(*types.Func)
				if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || types.IsInterface(fn.Signature().Recv().Type()) {
					continue
				}
				methods = append(methods, fn)
			}
		}
	}
	return methods
}

// standardLibrary reports whether path, a package's path or a name under it, is the standard
// library's: a path of another module begins with a host, an element with a dot before a slash.
func standardLibrary(path string) bool {
	first, _, nested := strings.Cut(path, "/")
	return !nested || !strings.Contains(first, ".")
}

// judgeStatements judges each statement the walk reached, on each path that places it.
func (w *writesWalk) judgeStatements() {
	for _, statement := range w.statements {
		for _, reading := range w.readings(statement) {
			w.judgeStatement(statement, reading)
		}
	}
}

// reading is one path's reading of a statement: the function and the place its SQL is named at,
// whether it is sent on the route's transaction, and its SQL, or each constant it may hold.
type reading struct {
	fn    *node
	at    place
	onTx  bool
	text  string
	known bool
	texts []string
}

// readings is each reading of statement: its receiver and its SQL, where they are parameters of
// its function, followed up each reached call of the function, a parameter of the caller further
// up; a parameter no reached call places is sent off the transaction, and SQL no call places is
// unread.
func (w *writesWalk) readings(statement writeStatement) []reading {
	// texts is the constants the SQL may hold, one to a line, so the state stays comparable: a
	// collapsed text holds no line end.
	type state struct {
		fn, named *node
		recv, sql int
		text      string
		known     bool
		texts     string
		at        place
	}
	var out []reading
	end := func(s state) {
		var texts []string
		if s.texts != "" {
			texts = strings.Split(s.texts, "\n")
		}
		out = append(out, reading{fn: s.named, at: s.at, onTx: s.recv == onTx, text: s.text, known: s.known && s.sql < 0, texts: texts})
	}
	seen := map[state]bool{}
	queue := []state{{fn: statement.fn, named: statement.fn, recv: statement.recv, sql: statement.sql, text: statement.text, known: statement.known,
		texts: strings.Join(statement.texts, "\n"), at: statement.at}}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.recv < 0 && s.sql < 0 {
			end(s)
			continue
		}
		sites := w.sites[s.fn]
		if len(sites) == 0 {
			if s.recv >= 0 {
				s.recv = onOther
			}
			end(s)
			continue
		}
		for _, site := range sites {
			next := s
			next.fn = site.caller
			if site.passed {
				if next.recv >= 0 {
					next.recv = onOther
				}
				end(next)
				continue
			}
			if s.recv >= 0 {
				switch arg, ok := w.arg(site, s.recv); {
				case !ok:
					next.recv = onOther
				case arg.tx:
					next.recv = onTx
				case arg.param >= 0:
					next.recv = arg.param
				default:
					next.recv = onOther
				}
			}
			if s.sql >= 0 {
				arg, ok := w.arg(site, s.sql)
				next.named, next.at = site.caller, site.at
				switch {
				case !ok:
					next.sql, next.text, next.known, next.texts = -1, "", false, ""
				case arg.param >= 0:
					next.sql = arg.param
				default:
					next.sql, next.text, next.known, next.texts = -1, arg.text, arg.known, strings.Join(arg.texts, "\n")
				}
			}
			queue = append(queue, next)
		}
	}
	return out
}

// judgeStatement judges one reading of statement.
func (w *writesWalk) judgeStatement(statement writeStatement, at reading) {
	switch statement.kind {
	case sendsBatch:
		return
	case begins:
		if !statement.admitted && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it begins a transaction beside the capability route's own read-only one, whose commit can write: read on the check's transaction")
		}
		return
	case commits:
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it commits a transaction, which on the check's transaction would end its read-only mode and anywhere else writes: the capability route ends its transaction with a rollback alone")
		}
		return
	case rollsBack:
		if !at.onTx && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it rolls back a transaction other than the check's read-only one, which the capability route alone begins: read on the check's transaction")
		}
		return
	case copies:
		if w.drops {
			w.items[heldName(at.fn)+" writes copy"]++
			return
		}
		if !at.onTx {
			w.report(at.fn, at.at, "it copies rows into a table off the check's read-only transaction: the capability route writes nothing, so move the copy out of the judge's path")
		}
		return
	}
	switch {
	case at.known:
		w.judgeText(statement, at, uncommented(at.text))
	case len(at.texts) > 0:
		for _, text := range at.texts {
			w.judgeText(statement, at, uncommented(text))
		}
	case w.drops:
		w.items[heldName(at.fn)+" writes unread"]++
	default:
		w.unread(statement, at)
	}
}

// judgeText judges text, one SQL a reading of statement sends.
func (w *writesWalk) judgeText(statement writeStatement, at reading, text string) {
	switch {
	case w.drops:
		if keyedwrite.Writes(text) {
			for _, table := range writtenTables(text) {
				w.items[heldName(at.fn)+" writes "+table]++
			}
		}
	case transactionControl.MatchString(text):
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which begins or ends a transaction: a commit would end the check's read-only mode, and the capability route "+
				"begins and ends its own transaction alone")
		}
	case writeLock.MatchString(text):
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which takes a lock, notifies, moves a sequence or sets the session, as a read-only transaction "+
				"still lets it: a judge takes no lock and changes nothing another transaction sees")
		}
	case at.onTx:
	case keyedwrite.Writes(text):
		table, columns := writeColumns(text)
		if !w.admits(statement, at, table, columns) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", a write off the check's read-only transaction: the capability route writes nothing, so read on the check's "+
				"transaction, or move the write out of the judge's path; only the caller resolution's writes Census.Resolution names pass, reached from the handler alone")
		}
	case isRead(text):
	default:
		w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which is neither a read nor a write the census reads: the capability route reads alone")
	}
}

// unread judges a reading of statement whose SQL the census cannot read: only an entry of
// Census.BuiltReads passes it, while the code that builds its text hashes as the entry pins it, no
// leaf of that text is one no hash holds but those the entry names, no string literal of that
// code reads as a write, a lock or a transaction's begin or end, and no non-test file calls a
// function the entry holds uncalled.
func (w *writesWalk) unread(statement writeStatement, at reading) {
	const unread = "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write"
	entry, named := w.table.BuiltReads[statement.key]
	built := w.builder(statement, entry.Functions)
	if !named {
		advice := ": name the statement with a constant"
		if built.read && len(built.others) == 0 && len(built.writes) == 0 {
			advice += ", or name it in Census.BuiltReads with why each text it builds only reads, pinning the code that builds it, which hashes to " + built.hash
		}
		w.report(at.fn, at.at, unread+advice)
		return
	}
	w.builtMet[statement.key] = true
	others := slices.DeleteFunc(slices.Clone(built.others), func(other string) bool { return slices.Contains(entry.Leaves, other) })
	stale := slices.DeleteFunc(slices.Clone(entry.Leaves), func(leaf string) bool { return slices.Contains(built.others, leaf) })
	called := slices.DeleteFunc(slices.Clone(entry.Uncalled), func(name string) bool { return !w.c.code.called[name] })
	switch {
	case !built.read:
		w.report(at.fn, at.at, unread+", and the census holds no text of the code that builds it, so its entry of Census.BuiltReads cannot pin it: name the statement with a constant")
	case len(built.missing) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads pins the code of "+strings.Join(built.missing, ", ")+", which the census holds no text of: "+
			"name each function as program.TextName does")
	case len(others) > 0:
		w.report(at.fn, at.at, unread+", and its text takes "+strings.Join(others, "; ")+", which no hash of code holds, so its entry of Census.BuiltReads cannot pin it: "+
			"build the text from constants, package-level declarations and functions of the module alone")
	case len(stale) > 0:
		w.report(at.fn, at.at, "Census.BuiltReads names "+strings.Join(stale, "; ")+" among the leaves of its statement's text, which the text no longer takes: take them off the entry")
	case len(called) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads holds only while no non-test file calls "+strings.Join(called, ", ")+
			", which the program calls or takes as a value: call it from tests alone, or name the statement with a constant")
	case len(built.writes) > 0:
		w.report(at.fn, at.at, unread+", and the code that builds it holds "+strings.Join(built.writes, ", ")+", which reads as a write, a lock or a transaction's begin or end, "+
			"so its entry of Census.BuiltReads cannot pass it: send each text a statement of its own, built from constants")
	case built.hash != entry.Code:
		w.report(at.fn, at.at, "Census.BuiltReads pins the code that builds its statement as "+entry.Code+", and that code now hashes to "+built.hash+
			": read again each function and declaration the statement's text is built from, and pin its hash where the entry's reason holds for it, or take the entry off")
	}
}

// builtText is the code that builds a statement's text at run time, as Census.BuiltReads pins it:
// its hash (builtCode.closure), each leaf of the text no hash holds, and each string literal of
// that code that reads as a write, a lock or a transaction's begin or end, quoted; read is false
// where the census holds no text of the statement (program.TextFunc.Sent), and missing is each
// function an entry pins besides that the census holds no text of.
type builtText struct {
	read    bool
	hash    string
	others  []string
	writes  []string
	missing []string
}

// builder is the code that builds statement's text, with the code of each of functions besides.
func (w *writesWalk) builder(statement writeStatement, functions []string) builtText {
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	code := w.c.code
	fn := code.funcs[textName(statement.fn)]
	if fn == nil || statement.fn.fn == nil {
		return builtText{}
	}
	site := statement.at.site
	if statement.at.at.IsValid() {
		site, _ = report.SiteOf(w.c.pass, statement.at.at)
	}
	for _, sent := range fn.Sent {
		if statement.fn.fn.Package.Site(sent.At) != site {
			continue
		}
		lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
		built := builtText{read: true, others: code.follow(fn, sent.Text, lines)}
		for _, name := range functions {
			if pinned := code.funcs[name]; pinned != nil {
				lines["func "+pinned.Name+" "+pinned.Code] = true
			} else {
				built.missing = append(built.missing, name)
			}
		}
		built.hash = linesHash(lines)
		for line := range lines {
			kind, rest, _ := strings.Cut(line, " ")
			name, _, _ := strings.Cut(rest, " ")
			var pieces []string
			switch {
			case kind == "func" && code.funcs[name] != nil:
				pieces = code.funcs[name].Pieces
			case kind == "decl" && code.decls[name] != nil:
				pieces = code.decls[name].Pieces
			case kind == "map" && code.maps[name] != nil:
				pieces = code.maps[name].Pieces
			case kind == "field":
				for _, literal := range code.fields[name] {
					pieces = append(pieces, sqltext.Collapse(literal.Text))
				}
			}
			for _, piece := range pieces {
				if keyedwrite.Writes(piece) || writeLock.MatchString(piece) || transactionControl.MatchString(uncommented(piece)) {
					built.writes = append(built.writes, strconv.Quote(piece))
				}
			}
		}
		slices.Sort(built.writes)
		built.writes = slices.Compact(built.writes)
		return built
	}
	return builtText{}
}

// admits reports whether Census.Resolution admits statement on this reading: its site is an
// entry's, which the walk from the handler reaches and no judge's does, and what it writes is the
// entry's table and columns, or nothing for an entry of no table.
func (w *writesWalk) admits(statement writeStatement, at reading, table string, columns []string) bool {
	if w.drops {
		return false
	}
	for index, entry := range w.table.Resolution {
		if entry.Site != statement.key || entry.Table != table || !slices.Equal(entry.Columns, columns) {
			continue
		}
		if w.judged[statement.fn] || w.judged[at.fn] {
			// The judge's reach reports the statement; the entry is still the resolution's own
			// where the handler's walk reaches it too.
			w.resolved[index] = w.resolved[index] || w.fromHandler(at.fn, map[*node]bool{})
			return false
		}
		w.resolved[index] = true
		return true
	}
	return false
}

// fromHandler reports whether the walk from the handler reaches n other than through judgeStep, a
// judge or a body read, where the judges' walks begin. Those walks run first and the handler's
// enters no function they reached, so a function a judge reached is the handler's too where a call
// of it is in a function the handler's own walk reaches.
func (w *writesWalk) fromHandler(n *node, seen map[*node]bool) bool {
	if !w.judged[n] {
		return w.reached[n]
	}
	if seen[n] || n == w.c.apiNode(judgeStepName) || slices.Contains(w.judges, n) || slices.Contains(w.reads, n) {
		return false
	}
	seen[n] = true
	return slices.ContainsFunc(w.sites[n], func(site writeSite) bool { return w.fromHandler(site.caller, seen) })
}

func (entry ResolutionWrite) writes() string {
	if entry.Table == "" {
		return "nothing"
	}
	return entry.Table + " (" + strings.Join(entry.Columns, ", ") + ")"
}

// uncommented is text less the block comments it starts with. Only those are cut: no string
// literal can be open at the start of a statement, so a comment there runs to its own end, the
// comments nested in it included, as Postgres reads it. A comment anywhere else stays, and so
// does a line comment, whose end the collapsed text no longer holds.
func uncommented(text string) string {
	text = strings.TrimSpace(text)
	for strings.HasPrefix(text, "/*") {
		end := commentEnd(text)
		if end < 0 {
			break
		}
		text = strings.TrimSpace(text[end:])
	}
	return text
}

// commentEnd is the index just past the end of the block comment text starts with, -1 where it
// does not end.
func commentEnd(text string) int {
	depth := 0
	for index := 0; index+1 < len(text); index++ {
		switch text[index : index+2] {
		case "/*":
			depth++
			index++
		case "*/":
			depth--
			index++
			if depth == 0 {
				return index + 1
			}
		}
	}
	return -1
}

// isRead reports whether each statement of text only reads.
func isRead(text string) bool {
	for part := range strings.SplitSeq(text, ";") {
		if part = strings.TrimSpace(part); part != "" && !readStatement.MatchString(part) {
			return false
		}
	}
	return true
}

// writeColumns is the table a single-table insert or update of text writes and the columns it
// writes, sorted, as the trace test of package api reads them; none for any other write.
func writeColumns(text string) (string, []string) {
	var table string
	var columns []string
	if match := insertedColumns.FindStringSubmatch(text); match != nil {
		table = match[1]
		for column := range strings.SplitSeq(match[2], ",") {
			columns = append(columns, strings.TrimSpace(column))
		}
		if conflict := conflictColumns.FindStringSubmatch(text); conflict != nil {
			columns = append(columns, assignedColumns(conflict[1])...)
		}
	} else if match := updatedColumns.FindStringSubmatch(text); match != nil {
		table, columns = match[1], assignedColumns(match[2])
	} else {
		return "", nil
	}
	slices.Sort(columns)
	return table, slices.Compact(columns)
}

// assignedColumns is the column each assignment of a set list assigns, the list split at the
// commas outside parentheses.
func assignedColumns(list string) []string {
	var columns []string
	depth, start := 0, 0
	assign := func(assignment string) {
		column, _, _ := strings.Cut(strings.TrimSpace(assignment), "=")
		columns = append(columns, strings.TrimSpace(column))
	}
	for index, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				assign(list[start:index])
				start = index + 1
			}
		}
	}
	assign(list[start:])
	return columns
}

// writtenTables is each table a write of text writes, and each writing SQL function it calls.
func writtenTables(text string) []string {
	var tables []string
	for _, match := range writtenTable.FindAllStringSubmatch(text, -1) {
		table := match[1] + match[2]
		table = strings.TrimPrefix(strings.ReplaceAll(table, `"`, ""), "public.")
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	for _, match := range writingFunction.FindAllStringSubmatch(text, -1) {
		if call := match[1] + "()"; !slices.Contains(tables, call) {
			tables = append(tables, call)
		}
	}
	return tables
}

// judgeParamCalls reports each call of a parameter that a reached caller hands no function the
// walk follows.
func (w *writesWalk) judgeParamCalls() {
	for _, call := range w.paramCalls {
		sites := w.sites[call.fn]
		if len(sites) == 0 {
			w.report(call.fn, call.at, "it calls its parameter "+strconv.Itoa(call.index)+", which no call the walk of the capability route's writes reached hands it: "+
				"call the function itself")
			continue
		}
		for _, site := range sites {
			if !w.handsFunction(site, call.index, map[*node]bool{}) {
				w.report(call.fn, call.at, "it calls its parameter "+strconv.Itoa(call.index)+", which "+site.caller.function()+" hands it as no function the "+
					"walk of the capability route's writes can follow: hand it a function the program names")
			}
		}
	}
}

// handsFunction reports whether site hands the parameter index of the function it runs a function
// the walk follows: one named in place, one the variable or field it names holds, or the caller's
// own parameter, which each reached call of the caller hands one.
func (w *writesWalk) handsFunction(site writeSite, index int, seen map[*node]bool) bool {
	at := index + site.shift
	if site.passed || at < 0 {
		return false
	}
	if site.site != nil && slices.ContainsFunc(site.site.Arguments, func(argument program.Argument) bool { return argument.Index == at && len(argument.Funcs) > 0 }) {
		return true
	}
	if site.expr == nil || at >= len(site.expr.Args) {
		return false
	}
	if w.c.functionValue(site.expr.Args[at]) != nil {
		return true
	}
	arg := w.argOf(site.caller, site.expr.Args[at])
	if arg.param < 0 || seen[site.caller] {
		return false
	}
	seen[site.caller] = true
	callers := w.sites[site.caller]
	return len(callers) > 0 && !slices.ContainsFunc(callers, func(up writeSite) bool { return !w.handsFunction(up, arg.param, seen) })
}

// compareSites orders site keys by function, form and ordinal.
func compareSites(x, y SiteKey) int {
	if c := strings.Compare(x.Function, y.Function); c != 0 {
		return c
	}
	if c := strings.Compare(x.Form, y.Form); c != 0 {
		return c
	}
	return x.Ordinal - y.Ordinal
}
