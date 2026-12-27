package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const (
	checkWrites     = "writes"
	capabilityRoute = "POST /api/v2/me/capability-checks"
	judgeFuncType   = "capabilityJudge"
	bodyReadType    = "stepBodyTargetRead"
	depsType        = "Deps"
	docsPath        = report.ModulePath + "/internal/dispatch/docs"
	graphstorePath  = report.ModulePath + "/internal/dispatch/graphstore"
	cutEnd          = "store.endRead"
	asOfAnswers     = "asOfAnswers"
	pgxModule       = pgxPath
	goldmarkModule  = "github.com/yuin/goldmark"
)

var lockingFunctions = []string{
	"nextval", "owner_lock", "pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_unlock", "pg_advisory_unlock_all",
	"pg_advisory_unlock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared", "pg_notify", "pg_try_advisory_lock",
	"pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared", "set_config", "setval",
}

var statementMethods = []string{"Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginCurrent", "BeginTx", "BeginFunc", "Commit", "Rollback"}

var transactionMethods = map[string]statementKind{"Begin": begins, "BeginCurrent": begins, "BeginTx": begins, "BeginFunc": begins, "Commit": commits, "Rollback": rollsBack}

var answerTypes = []string{"Request", "ResponseWriter", "Header"}

var pgxReads = []string{
	pgxModule + ".Rows.Next", pgxModule + ".Rows.Scan", pgxModule + ".Rows.Values", pgxModule + ".Rows.RawValues", pgxModule + ".Rows.Err",
	pgxModule + ".Rows.Close", pgxModule + ".Rows.CommandTag", pgxModule + ".Rows.FieldDescriptions",
	pgxModule + ".Row.Scan",
	pgxModule + ".CollectableRow.Scan", pgxModule + ".CollectableRow.Values", pgxModule + ".CollectableRow.RawValues",
	pgxModule + ".CollectableRow.FieldDescriptions",
	pgxModule + ".BatchResults.Exec", pgxModule + ".BatchResults.Query", pgxModule + ".BatchResults.QueryRow", pgxModule + ".BatchResults.Close",
	pgxModule + ".QueuedQuery.Exec", pgxModule + ".QueuedQuery.Query", pgxModule + ".QueuedQuery.QueryRow", pgxModule + ".Batch.Len",
	pgxModule + ".CollectRows", pgxModule + ".CollectOneRow", pgxModule + ".CollectExactlyOneRow", pgxModule + ".AppendRows", pgxModule + ".ForEachRow",
	pgxModule + ".RowTo", pgxModule + ".RowToAddrOf", pgxModule + ".RowToMap", pgxModule + ".RowToStructByName", pgxModule + ".RowToStructByNameLax",
	pgxModule + ".RowToStructByPos", pgxModule + ".RowToAddrOfStructByName", pgxModule + ".RowToAddrOfStructByNameLax", pgxModule + ".RowToAddrOfStructByPos",
	pgxModule + ".Identifier.Sanitize",
	pgxModule + "/pgconn.CommandTag.RowsAffected", pgxModule + "/pgconn.CommandTag.String", pgxModule + "/pgconn.CommandTag.Insert",
	pgxModule + "/pgconn.CommandTag.Update", pgxModule + "/pgconn.CommandTag.Delete", pgxModule + "/pgconn.CommandTag.Select",
	pgxModule + "/pgconn.PgError.Error", pgxModule + "/pgconn.PgError.SQLState", pgxModule + "/pgconn.SafeToRetry", pgxModule + "/pgconn.Timeout",
}

type statementKind int

const (
	sendsSQL statementKind = iota
	begins
	commits
	rollsBack
	copies
	sendsBatch
)

const (
	onOther = -1
	onTx    = -2
)

type writeArg struct {
	tx    bool
	param int
	text  string
	known bool
	texts []string
}

type place struct {
	at   token.Pos
	site report.Site
}

type writeSite struct {
	caller          *node
	at              place
	expr            *ast.CallExpr
	site            *program.CallSite
	shift           int
	passed, byValue bool
}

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

type writeUse struct {
	site  writeSite
	arity int
}

type heldCall struct {
	callee  *node
	site    writeSite
	judging bool
}

type rowRead struct {
	site    *program.CallSite
	call    writeSite
	method  string
	recv    sentOn
	judging bool
	entered map[*node]bool
}

type walkMode int

const (
	routeWalk walkMode = iota
	dropsWalk
	valueWalk
	tablesWalk
)

func (mode walkMode) reports() bool {
	return mode == routeWalk || mode == tablesWalk
}

func (mode walkMode) holds() bool {
	return mode == dropsWalk || mode == valueWalk
}

type writeFinding struct {
	finding
	fault string
}

type writesWalk struct {
	c                   *checker
	table               Census
	mode                walkMode
	sql                 *sqltext.Result
	tx                  *types.Var
	begin               *ast.CallExpr
	judgeType, readType types.Type
	judges, reads       []*node
	reached             map[*node]bool
	judged              map[*node]bool
	judging             bool
	sites               map[*node][]writeSite
	statements          []writeStatement
	findings            []writeFinding
	items               map[string]int
	resolved            map[int]bool
	called              map[SiteKey]bool
	builtMet            map[SiteKey]bool
	paramMet            map[string]bool
	unkept              map[program.Ref][]outsideCall
	idle                map[program.Ref]bool
	assignedVars        map[string]bool
	gate                typeGate[heldCall]
	rowReads            []*rowRead
	reach               *walk
	useSites            map[*call]writeUse
	ran                 map[string]bool
	scanned             map[string]sqlRead
	valueMet            map[string]bool
	handed              map[string]bool
	forwards            map[*node][]forwardUse
	windowed            *node
	from, to            token.Pos
}

type writeTables struct {
	through   map[runMethod]types.Type
	runFaults []finding
	converted []string
	methods   map[string]typeMethods
	holding   map[string][]string
	parsed    map[string]sqlRelations
}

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
		findings = append(findings, c.findingAt(handler, checkWrites, "the census finds no read-only BeginTx the handler's transaction is begun with, "+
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
	for _, found := range w.findings {
		findings = append(findings, found.finding)
	}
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
	for _, name := range slices.Sorted(maps.Keys(table.ParamSent)) {
		if !w.paramMet[name] {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.ParamSent names it, and the walk of the capability route's writes does not meet it "+
				"sending, through a func value it hands on, a statement whose SQL the program summary keeps no text of: take the entry off"))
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

func (c *checker) valueWrites(r *run, table Census, nodes []*node) map[string]int {
	w := c.newWritesWalk(r, table, valueWalk)
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

const valueMethodKey = "value "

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
				differing(items, was)+". It holds only what Census.Held pins for it (internal/dispatch/api/capability_census_held.go): pin a write or a call beneath it only where "+
				"the entry's reason holds for it; "+heldOutVar+"=<path> writes the file the census finds"))
		}
	}
	return faults
}

func (c *checker) newWritesWalk(r *run, table Census, mode walkMode) *writesWalk {
	if c.written == nil {
		through, faults := c.resolveRuns()
		c.written = &writeTables{through: through, runFaults: faults, converted: c.convertedTypes(), methods: map[string]typeMethods{},
			holding: map[string][]string{}, parsed: map[string]sqlRelations{}}
	}
	w := &writesWalk{
		c: c, table: table, mode: mode, sql: c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		reached: map[*node]bool{}, judged: map[*node]bool{}, sites: map[*node][]writeSite{},
		items: map[string]int{}, resolved: map[int]bool{}, called: map[SiteKey]bool{}, builtMet: map[SiteKey]bool{},
		gate: newTypeGate[heldCall](r), reach: r.walkFrom(""), useSites: map[*call]writeUse{}, ran: map[string]bool{}, scanned: map[string]sqlRead{},
		valueMet: map[string]bool{}, handed: map[string]bool{}, forwards: map[*node][]forwardUse{}, paramMet: map[string]bool{},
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

func (c *checker) apiType(name string) types.Type {
	declared, ok := c.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return nil
	}
	return declared.Type()
}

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

func compareSites(x, y SiteKey) int {
	if c := strings.Compare(x.Function, y.Function); c != 0 {
		return c
	}
	if c := strings.Compare(x.Form, y.Form); c != 0 {
		return c
	}
	return x.Ordinal - y.Ordinal
}
