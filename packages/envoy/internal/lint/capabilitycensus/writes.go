package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// The walk of the capability route's writes holds, beside the trace test of package api
// (TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction), that POST
// /api/v2/me/capability-checks writes nothing. It starts at the route's handler and at every
// judge: judgeStep, each judge declareCapabilityJudge names and each read of a body's targets
// its readsBodyTargets option gives. It follows every call, a go and a deferred one among them,
// the functions a call is handed and the literals a body declares, and it enters every census
// stop, since a stop excuses a refusal and not a write. A call through a value of a judge's type
// reaches every judge, and one of a body-target read's type every read.
//
// The route's transaction is the variable the handler's read-only BeginTx answers, followed down
// each call that hands it to a parameter. Wherever it is sent, a statement reports that calls a
// function but a built-in readOnlyBuiltins names or a function of the migrations whose SQL the
// census proves only reads (readOnlyFunctions, provenCall), since a call can change what
// outlives its transaction, as pg_current_xact_id's
// assignment of a transaction id or setseed's seed does. A statement sent on the route's
// transaction passes where each of its statements reads, or is one read-only mode refuses whatever
// it names: DDL, a select into among it, of a temporary table too (statementReads). Any other
// statement reports: a write, since Postgres runs it there where its table is temporary, which a
// name with no schema is once the session has made one; and a set, a prepare, a listen and the
// like, which can change what the check's later statements read or outlive the check on its
// connection. So does a copy of pgx, whose table the census does not read. A statement sent
// elsewhere, on the pool or on a transaction of its own, is judged by its SQL: a read (a select, a
// with ... select, values or table that holds no write and no into) passes; a write
// (keyedwrite.Writes) passes only at a site of the caller resolution's list (Census.Resolution)
// that the walk from the handler reaches and no judge does, with the table and the columns the list
// names; and any other statement, or one whose SQL the census cannot read, reports. A statement
// whose SQL is a parameter of its function is judged where each reached caller names it. Wherever
// it is sent, a statement reports that begins or ends a transaction, but the handler's own begin
// and a rollback of the route's transaction, or that takes a lock, notifies, moves a sequence or
// sets the session (statementReads, lockingFunction), unless the list names its site; and so does
// one whose functions the census cannot read (readSQL). A statement's functions are those
// Postgres's scanner reads it as calling, each by its name past any schema, quoted or not.
//
// It reports besides each write that is no SQL: a method of docs.Service Census.DocsReads does not
// name, the docs ledger's Queue, a graphstore writer, a call of pgx that is neither a statement nor
// a read pgxReads names, a call outside the module that neither computes only its result
// (Census.ResultOnly) nor is an outbound read (Census.OutboundReads), and a call of a method or a
// func value of a field of package api's Deps that Census.Calls does not name. A call outside the
// module that the walk passes runs every exported method of each value of the module it is handed,
// or the methods methodsRun narrows it to (runHanded), and pgx runs at a statement those
// statementRuns and argumentRuns name, so the walk enters each such method of the program
// (runList). It
// reads a call through a func value, of a parameter among them, and a call of a
// method of an interface of the module as the census's walks read it (run.shapeOf,
// walk.paramCallees, reader.unlisted): a call that reading cannot follow reports on this walk
// too, in its words, since this walk enters the stops the reach walks do not; one through a
// parameter whose argument names no function reports as on every walk (unread:). A function the
// value can be, or a method a value of the interface can run, that
// no summary keeps is judged by what its package's summary lists it as running outside the module
// (program.Package.Unkept), since an outside call is a write the census reads; and a function
// outside the module the value can be, as a call of it. An interface of the module the program
// makes no value of is one only main wires in, which this walk reads nothing of, so it reports. A
// function the walk passes as a read, or reports, is not entered.
//
// The same reader runs beneath each Drops stop, off any transaction, and reports nothing there:
// each write it finds, and each statement whose SQL it cannot read, is an item of the stop's
// holdings ("<function> writes <table>", "<function> writes unread"), since such a write can make
// a row that a later insert meets as 23505. There it reads a parameter at the calls it came
// through, as on the capability route's walk, so a helper beneath the stop runs only what the
// stop's own path hands it, and a parameter of a route stop's own function at the calls its
// route's walk makes (walk.cameFrom); it follows a call of a Deps field as any other call, since
// Census.Calls judges only the capability route's own; and a statement whose table its code
// builds at run time writes a table it cannot read (runtimeTable).

const (
	checkWrites = "writes"
	// capabilityRoute is the route whose handler the walk starts at, as the route table names it.
	capabilityRoute = "POST /api/v2/me/capability-checks"
	// judgeFuncType and bodyReadType are package api's types of a judge and of a read of a body's
	// targets: a call through a value of either runs each one declareCapabilityJudge gives.
	judgeFuncType  = "capabilityJudge"
	bodyReadType   = "stepBodyTargetRead"
	depsType       = "Deps"
	docsPath       = report.ModulePath + "/internal/dispatch/docs"
	graphstorePath = report.ModulePath + "/internal/dispatch/graphstore"
	pgtypePath     = pgxModule + "/pgtype"
	// cutEnd ends the read-only transaction the pool opens under a cut, which Census.AtCut may
	// name only while no cut reaches the capability route's context (asOfReadFault), and
	// asOfAnswers the kind of a row's Read that asOfGate runs at a cut.
	cutEnd      = "store.endRead"
	asOfAnswers = "asOfAnswers"
)

// lockingFunctions are the functions a read-only transaction still runs that take or free a lock,
// notify, move a sequence or set the session: Postgres's advisory lock functions, the migrations'
// owner_lock, which takes them, pg_notify, nextval, setval and set_config. A statement the scanner
// reads as calling one reports (lockingFunction).
var lockingFunctions = []string{
	"nextval", "owner_lock", "pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_unlock", "pg_advisory_unlock_all",
	"pg_advisory_unlock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared", "pg_notify", "pg_try_advisory_lock",
	"pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared", "set_config", "setval",
}

// statementMethods are the methods of a statement receiver the walk judges as statements, never
// entering them: a receiver outside the module, an interface, or one of program.DatabaseReceivers.
var statementMethods = []string{"Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginCurrent", "BeginTx", "BeginFunc", "Commit", "Rollback"}

// transactionMethods are the statement methods that begin or end a transaction, by what each does.
var transactionMethods = map[string]statementKind{"Begin": begins, "BeginCurrent": begins, "BeginTx": begins, "BeginFunc": begins, "Commit": commits, "Rollback": rollsBack}

// answerTypes are net/http's types through which a route reads its request and writes its answer:
// their methods change nothing another request reads.
var answerTypes = []string{"Request", "ResponseWriter", "Header"}

// pgxReads are the calls of pgx, beside its statements, that the walk passes, each by its exact
// name, as Census.ThirdParty names a function or a method, never a package or a type, and read
// against pgxVersion: each reads what a statement answered, an error or a command tag a statement
// answered, or computes only its result, running on the values it is handed only what methodsRun
// names for it. Any other call of pgx can send what no statement method shows or change the
// session, such as a connection's ExecParams, Prepare or LargeObjects, or a pool's Reset, so it
// reports.
var pgxReads = []string{
	pgxModule + ".Rows.Next", pgxModule + ".Rows.Scan", pgxModule + ".Rows.Values", pgxModule + ".Rows.RawValues", pgxModule + ".Rows.Err",
	pgxModule + ".Rows.Close", pgxModule + ".Rows.CommandTag", pgxModule + ".Rows.FieldDescriptions",
	pgxModule + ".Row.Scan",
	pgxModule + ".CollectableRow.Scan", pgxModule + ".CollectableRow.Values", pgxModule + ".CollectableRow.RawValues",
	pgxModule + ".CollectableRow.FieldDescriptions",
	pgxModule + ".BatchResults.Exec", pgxModule + ".BatchResults.Query", pgxModule + ".BatchResults.QueryRow", pgxModule + ".BatchResults.Close",
	// A queued query's Exec, Query and QueryRow register the function that reads its result, and a
	// batch's Len counts what it queued.
	pgxModule + ".QueuedQuery.Exec", pgxModule + ".QueuedQuery.Query", pgxModule + ".QueuedQuery.QueryRow", pgxModule + ".Batch.Len",
	pgxModule + ".CollectRows", pgxModule + ".CollectOneRow", pgxModule + ".CollectExactlyOneRow", pgxModule + ".AppendRows", pgxModule + ".ForEachRow",
	pgxModule + ".RowTo", pgxModule + ".RowToAddrOf", pgxModule + ".RowToMap", pgxModule + ".RowToStructByName", pgxModule + ".RowToStructByNameLax",
	pgxModule + ".RowToStructByPos", pgxModule + ".RowToAddrOfStructByName", pgxModule + ".RowToAddrOfStructByNameLax", pgxModule + ".RowToAddrOfStructByPos",
	pgxModule + ".Identifier.Sanitize",
	pgxModule + "/pgconn.CommandTag.RowsAffected", pgxModule + "/pgconn.CommandTag.String", pgxModule + "/pgconn.CommandTag.Insert",
	pgxModule + "/pgconn.CommandTag.Update", pgxModule + "/pgconn.CommandTag.Delete", pgxModule + "/pgconn.CommandTag.Select",
	pgxModule + "/pgconn.PgError.Error", pgxModule + "/pgconn.PgError.SQLState", pgxModule + "/pgconn.SafeToRetry", pgxModule + "/pgconn.Timeout",
}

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
// parameters no argument of the call places, and byValue a method the call reaches through a value
// whose type the census reads only from conversions: a call outside the module runs it on a value
// it is handed (runHanded, runList), or a call of an interface's method dispatches to it.
type writeSite struct {
	caller          *node
	at              place
	expr            *ast.CallExpr
	site            *program.CallSite
	shift           int
	passed, byValue bool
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

// writeUse is a call c of n's, at site, through a parameter index of a function the walk came into:
// each edge into that function runs what its call passes there (walk.argumentAt).
type writeUse struct {
	n     *node
	c     *call
	site  writeSite
	index int
	arity int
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

// walkMode is which of the reader's four walks a writesWalk is.
type walkMode int

const (
	// routeWalk is the capability route's walk, which reports what it finds.
	routeWalk walkMode = iota
	// dropsWalk is the walk beneath a Drops stop (dropWrites), which holds no route transaction
	// and makes an item of each write and each statement whose SQL it cannot read, in place of a
	// finding.
	dropsWalk
	// valueWalk is the walk beneath an entry of Census.ValueMethods (valueWrites): a dropsWalk
	// that also makes an item of each call outside the module it does not pass, of each call that
	// runs the methods of a value it is handed (runList) and of each call of an entry, and enters
	// none of those methods.
	valueWalk
	// tablesWalk is the walk of what a later call reads and of what a write sends before it
	// (laterAtCall): it enters every stop, and keeps what the capability route's walk would report
	// as a finding, which tablesOf reads with each statement's tables (statementTables).
	tablesWalk
)

// writesWalk is one walk of the reader, of the four its mode names.
type writesWalk struct {
	c     *checker
	table Census
	mode  walkMode
	sql   *sqltext.Result
	// tx is the variable the handler's read-only BeginTx answers, and begin that call.
	tx    *types.Var
	begin *ast.CallExpr
	// judgeType and readType are package api's types capabilityJudge and stepBodyTargetRead;
	// judges and reads the functions of those types declareCapabilityJudge gives.
	judgeType, readType types.Type
	judges, reads       []*node
	// reached is each function the walk ran, and judged each one a judge's walk ran.
	reached    map[*node]bool
	judged     map[*node]bool
	judging    bool
	sites      map[*node][]writeSite
	statements []writeStatement
	findings   []finding
	items      map[string]int
	resolved   map[int]bool
	called     map[SiteKey]bool
	// builtMet is each Census.BuiltReads entry the walk met at a statement it cannot read.
	builtMet map[SiteKey]bool
	// unkept is each call outside the module each function of the program no summary keeps runs
	// (program.Package.Unkept), and idle each such function that runs none (program.Package.Idle),
	// by the function's package path and name there, once read.
	unkept map[program.Ref][]outsideCall
	idle   map[program.Ref]bool
	// assignedVars is each package-level variable the program assigns or takes the address of
	// (program.Package.AssignedVars), once read.
	assignedVars map[string]bool
	// gate holds each call of an interface method until a type its callee implements it for is
	// admitted, as it holds the census's walks for an interface declared outside the module
	// (typeGate): a value reaches an interface, the module's own or another's, only by a conversion.
	gate typeGate[heldCall]
	// rowReads is each rowRead the walk met, which settleRowReads enters.
	rowReads []*rowRead
	// reach holds, for the readings the census's walks share (walk.paramCallees,
	// walk.argumentAt), each edge the walk came into a function through, and uses each call
	// through a parameter of such a function the walk met.
	reach *walk
	uses  map[*node][]writeUse
	// ran is each key of methodsRun, and each of statementKey and argumentsKey, whose methods the
	// walk entered (runList), and "handed <call>" for each call whose item runHanded made beneath an
	// entry of Census.ValueMethods; and scanned what Postgres's scanner reads of each text the walk
	// judged (readSQL).
	ran     map[string]bool
	scanned map[string]sqlRead
	// valueMet is each entry of Census.ValueMethods the walk reached through a value, which it
	// passes there.
	valueMet map[string]bool
	// handed is each method of a type of the module, "<type key>.<method>", the walk entered as one
	// a call outside the module runs of a value it is handed (runHanded); forwards is each call
	// outside the module a function makes that hands a parameter of that function, run again at
	// each call of it the walk meets later (forward).
	handed   map[string]bool
	forwards map[*node][]forwardUse
	// windowed is a function whose own body a tablesWalk walks only between from and to.
	windowed *node
	from, to token.Pos
}

// writeTables is what every walk of the writes under one checker reads alike, built at its first
// (newWritesWalk): through the interface of each runMethod of a runSpec (resolveRuns), and
// runFaults the fault of each that does not resolve; converted each type of the module a
// declaration of the production closure converts to an interface or gives as a type argument
// (convertedTypes), the types a value handed as an interface can have; and, once read each, the
// method names of a type (methodNames), its exported methods as the pass's packages hold it
// (exportedMethods), and the types of converted whose method set holds an interface's methods
// (typesHolding).
type writeTables struct {
	through   map[runMethod]types.Type
	runFaults []finding
	converted []string
	names     map[string]map[string]bool
	exported  map[string][]*types.Func
	holding   map[string][]string
}

// writes is each finding of the walk of the capability route's writes, of the entries of
// Census.Resolution, Census.Calls and Census.DocsReads it no longer meets, and of each method of
// methodsRun, statementRuns and argumentRuns whose interface does not resolve (resolveRuns). A
// program with no capability route holds nothing to walk.
func (c *checker) writes(r *run, table Census, judges map[string]judge) []finding {
	handler, findings := c.capabilityHandler()
	if handler == nil {
		return findings
	}
	w := c.newWritesWalk(r, table, routeWalk)
	findings = append(findings, c.written.runFaults...)
	layerTypes, faults := c.checkLayerTypes(table.CheckLayers, r)
	maps.Copy(w.gate.converted, layerTypes)
	findings = append(findings, faults...)
	findings = append(findings, c.asOfReadFault(table)...)
	w.tx, w.begin = c.routeTransaction(handler)
	if w.tx == nil {
		w.findings = append(w.findings, c.findingAt(handler, checkWrites, "the census finds no read-only BeginTx the handler's transaction is begun with, "+
			"so it cannot tell a statement on the check's transaction from one off it: begin it as tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, …})"))
	}
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w.judges = append(w.judges, judges[route].node)
	}
	w.reads = c.bodyReads()
	w.judging = true
	w.visit(c.apiNode(judgeStepName))
	for _, origin := range append(slices.Clone(w.judges), w.reads...) {
		w.visit(origin)
	}
	w.judging = false
	w.visit(handler)
	w.settleRowReads()
	w.judgeStatements()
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
	for _, name := range slices.Sorted(maps.Keys(table.AtCut)) {
		if len(c.named[name]) == 0 && !c.declaredElsewhere(name) {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.AtCut names a function the program does not hold: point the entry at the function it names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.ValueMethods)) {
		switch {
		case len(c.named[name]) == 0:
			findings = append(findings, c.staleAt(name, checkWrites, "Census.ValueMethods names a method the program does not hold: point the entry at the method it names"))
		case !w.valueMet[name]:
			findings = append(findings, c.staleAt(name, checkWrites, "Census.ValueMethods names "+name+", which the walk of the capability route's writes reaches "+
				"through no value, neither a call of the standard library that runs it on a value it is handed nor a call of an interface's method: take the entry off"))
		}
	}
	return findings
}

// dropWrites is each write, and each statement whose SQL the census cannot read, that the reader
// finds beneath nodes, a Drops stop's functions, off any transaction: "<function> writes <table>"
// and "<function> writes unread", with its count. route is the walk from the handler of a route
// stop's route, whose calls into nodes are what their parameters are read at (walk.cameFrom); nil
// for a walk stop.
func (c *checker) dropWrites(r *run, nodes []*node, route *walk) map[string]int {
	w := c.newWritesWalk(r, Census{}, dropsWalk)
	w.reach.cameFrom(route, nodes)
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

// valueWrites is what an entry of Census.ValueMethods holds: beneath nodes, its method's, each
// write and each statement whose SQL the census cannot read, off any transaction, as beneath a
// Drops stop (dropWrites), and each call outside the module the walk does not pass,
// "<function> calls <call>".
func (c *checker) valueWrites(r *run, table Census, nodes []*node) map[string]int {
	w := c.newWritesWalk(r, table, valueWalk)
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

// valueMethodKey begins the stop of an entry of Census.ValueMethods in Census.Held's lines.
const valueMethodKey = "value "

// valueHoldings adds to held what each entry of Census.ValueMethods holds (valueWrites), under
// "value <name>", takes its lines out of pinned, and is the fault of each entry whose holdings
// differ from those Census.Held pins for it.
func (r *run) valueHoldings(table Census, pinned, held holdings) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(table.ValueMethods)) {
		nodes := r.c.named[name]
		if len(nodes) == 0 {
			continue
		}
		key := valueMethodKey + name
		items := r.c.valueWrites(r, table, nodes)
		held[key] = items
		was := pinned[key]
		delete(pinned, key)
		if !maps.Equal(items, was) {
			faults = append(faults, r.c.findingAt(nodes[0], checkHeld, "the entry of Census.ValueMethods of "+name+" holds "+differing(was, items)+"; beneath it now "+
				differing(items, was)+". It holds only what Census.Held pins for it (capabilitycensus's stops_held.txt): pin a write or a call beneath it only where "+
				"the entry's reason holds for it; "+heldOutVar+"=<path> writes the lines the census finds"))
		}
	}
	return faults
}

// newWritesWalk is a walk of the writes under run r, of mode, which reads the checker's
// writeTables, built at its first walk. Beneath a Drops stop or an entry of Census.ValueMethods, of
// a route any row of routeLayerTable may wrap, what the walk of routeLayers converts is admitted
// from the start; the capability route's own rows are Census.CheckLayers (checkLayerTypes).
func (c *checker) newWritesWalk(r *run, table Census, mode walkMode) *writesWalk {
	if c.written == nil {
		through, faults := c.resolveRuns()
		c.written = &writeTables{through: through, runFaults: faults, converted: c.convertedTypes(), names: map[string]map[string]bool{},
			exported: map[string][]*types.Func{}, holding: map[string][]string{}}
	}
	w := &writesWalk{
		c: c, table: table, mode: mode, sql: c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		reached: map[*node]bool{}, judged: map[*node]bool{}, sites: map[*node][]writeSite{},
		items: map[string]int{}, resolved: map[int]bool{}, called: map[SiteKey]bool{}, builtMet: map[SiteKey]bool{},
		gate: newTypeGate[heldCall](r), reach: r.walkFrom(""), uses: map[*node][]writeUse{}, ran: map[string]bool{}, scanned: map[string]sqlRead{},
		valueMet: map[string]bool{}, handed: map[string]bool{}, forwards: map[*node][]forwardUse{},
	}
	if mode != routeWalk && r.layers != nil {
		maps.Copy(w.gate.converted, r.layers.converted)
	}
	if mode == routeWalk {
		w.judgeType = c.apiType(judgeFuncType)
		w.readType = c.apiType(bodyReadType)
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

// apiType is the type package api declares as name, nil where it declares none.
func (c *checker) apiType(name string) types.Type {
	declared, ok := c.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return nil
	}
	return declared.Type()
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

// asOfReadFault is the fault of Census.AtCut's entry of cutEnd where the capability route's row
// declares Read with AsOf set to asOfAnswers, the one kind asOfGate runs at a cut, or a Read the
// census cannot read as a literal; nil where the table names no such entry, or the row declares no
// Read, or a Read of any other kind.
func (c *checker) asOfReadFault(table Census) []finding {
	if _, named := table.AtCut[cutEnd]; !named {
		return nil
	}
	const holds = "Census.AtCut names " + cutEnd + " as run only under a cut, which holds only while no cut reaches the capability route's context"
	for _, route := range c.read.Table.Routes() {
		if route.Name() != capabilityRoute {
			continue
		}
		for _, declared := range c.read.Declared {
			read, set := declared.Fields["Read"]
			if declared.Declaration != route.Declaration || !set {
				continue
			}
			unread := c.staleAt(cutEnd, checkWrites, holds+", and the census cannot read the route's Read as a readEntry literal of a constant AsOf: write it as one")
			literal, ok := ast.Unparen(read).(*ast.CompositeLit)
			if !ok {
				return []finding{unread}
			}
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					return []finding{unread}
				}
				if key, isIdent := field.Key.(*ast.Ident); !isIdent || key.Name != "AsOf" {
					continue
				}
				value := c.pass.TypesInfo.Types[field.Value].Value
				if value == nil {
					return []finding{unread}
				}
				if kind, ok := c.pass.Pkg.Scope().Lookup(asOfAnswers).(*types.Const); ok && value.ExactString() == kind.Val().ExactString() {
					return []finding{c.staleAt(cutEnd, checkWrites, holds+", and the route's row declares an as-of read (Read.AsOf "+types.ExprString(field.Value)+
						"), which asOfGate runs at a cut: take the entry off")}
				}
			}
		}
	}
	return nil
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

// typesPackage is the package at path among the pass's own and its imports, theirs included; nil
// where none is.
func (c *checker) typesPackage(path string) *types.Package {
	if c.pass.Pkg.Path() == path {
		return c.pass.Pkg
	}
	seen := map[string]bool{}
	var search func(imports []*types.Package) *types.Package
	search = func(imports []*types.Package) *types.Package {
		for _, imported := range imports {
			if seen[imported.Path()] {
				continue
			}
			seen[imported.Path()] = true
			if imported.Path() == path {
				return imported
			}
			if found := search(imported.Imports()); found != nil {
				return found
			}
		}
		return nil
	}
	return search(c.pass.Pkg.Imports())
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

// sqlRelations is what Postgres's parser reads of the relations a statement's text writes and
// reads (relationsOf). parsed is whether the parser reads the text. writes is each relation an
// insert, an update, a delete, a merge or a truncate writes, as relationName names it, and each
// writing SQL function the text calls ("<name>()"); unnamed is whether such a write names no
// relation. reads is each relation the text names (a RangeVar), a write's own among them, less the
// common table expressions it defines. table and columns are the one table a lone insert or update
// that writes nothing else writes, and the columns it writes, sorted, as the trace test of package
// api reads them; "" for any other text.
type sqlRelations struct {
	parsed, unnamed bool
	writes, reads   []string
	table           string
	columns         []string
}

// relations is what Postgres's parser reads of text, a statement's collapsed text, once for each
// text under the checker (relationsOf).
func (w *writesWalk) relations(text string) sqlRelations {
	if w.c.parsed == nil {
		w.c.parsed = map[string]sqlRelations{}
	}
	read, ok := w.c.parsed[text]
	if !ok {
		read = relationsOf(text)
		w.c.parsed[text] = read
	}
	return read
}

// relationsOf reads text with Postgres's parser, from its typed tree (sqlRelations).
func relationsOf(text string) (read sqlRelations) {
	if !utf8.ValidString(text) {
		return sqlRelations{}
	}
	defer func() {
		if recover() != nil {
			read = sqlRelations{}
		}
	}()
	tree, err := pgquery.Parse(text)
	if err != nil {
		return sqlRelations{}
	}
	read.parsed = true
	var named, ctes []string
	write := func(relation *pg_query.RangeVar) {
		if relation.GetRelname() == "" {
			read.unnamed = true
		} else if name := relationName(relation); !slices.Contains(read.writes, name) {
			read.writes = append(read.writes, name)
		}
	}
	var visit func(message protoreflect.Message)
	visit = func(message protoreflect.Message) {
		switch x := message.Interface().(type) {
		case *pg_query.RangeVar:
			if name := relationName(x); !slices.Contains(named, name) {
				named = append(named, name)
			}
		case *pg_query.CommonTableExpr:
			ctes = append(ctes, x.GetCtename())
		case *pg_query.InsertStmt:
			write(x.GetRelation())
		case *pg_query.UpdateStmt:
			write(x.GetRelation())
		case *pg_query.DeleteStmt:
			write(x.GetRelation())
		case *pg_query.MergeStmt:
			write(x.GetRelation())
		case *pg_query.TruncateStmt:
			for _, relation := range x.GetRelations() {
				write(relation.GetRangeVar())
			}
		case *pg_query.FuncCall:
			names := x.GetFuncname()
			if len(names) == 0 {
				break
			}
			if call := names[len(names)-1].GetString_().GetSval(); slices.Contains(keyedwrite.WritingSQLFunctions, call) && !slices.Contains(read.writes, call+"()") {
				read.writes = append(read.writes, call+"()")
			}
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message())
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.ProtoReflect())
	read.reads = slices.DeleteFunc(named, func(name string) bool { return slices.Contains(ctes, name) })
	read.table, read.columns = loneWrite(tree, read)
	return read
}

// relationName is relation's name as the census names a table: with its schema before it, but the
// schema public.
func relationName(relation *pg_query.RangeVar) string {
	if schema := relation.GetSchemaname(); schema != "" && schema != "public" {
		return schema + "." + relation.GetRelname()
	}
	return relation.GetRelname()
}

// loneWrite is the table read's one write writes and the columns it writes, sorted, where tree is
// one insert, with the columns it lists and those its on conflict's update sets, or one update,
// with those it sets; "" for any other tree.
func loneWrite(tree *pg_query.ParseResult, read sqlRelations) (string, []string) {
	if len(tree.GetStmts()) != 1 || read.unnamed || len(read.writes) != 1 {
		return "", nil
	}
	statement := tree.GetStmts()[0].GetStmt()
	var targets []*pg_query.Node
	switch {
	case statement.GetInsertStmt() != nil:
		insert := statement.GetInsertStmt()
		targets = append(slices.Clone(insert.GetCols()), insert.GetOnConflictClause().GetTargetList()...)
	case statement.GetUpdateStmt() != nil:
		targets = statement.GetUpdateStmt().GetTargetList()
	default:
		return "", nil
	}
	columns := make([]string, 0, len(targets))
	for _, target := range targets {
		columns = append(columns, target.GetResTarget().GetName())
	}
	slices.Sort(columns)
	return read.writes[0], slices.Compact(columns)
}

// scannedWrite reports whether Postgres's scanner reads in text, whose parse the census cannot
// read, a keyword of a statement that writes a table (writeKeywords, truncate); an update of a
// locking clause or an on conflict among them, which it cannot tell apart without the parse.
func scannedWrite(text string) (writes bool) {
	defer func() {
		if recover() != nil {
			writes = false
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(scanned.GetTokens(), func(token *pg_query.ScanToken) bool {
		return slices.Contains(writeKeywords, token.GetToken()) || token.GetToken() == pg_query.Token_TRUNCATE
	})
}
