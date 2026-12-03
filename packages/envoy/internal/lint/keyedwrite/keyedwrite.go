// Package keyedwrite holds what KEY_COMMITTED rests on (markRequestKeyCommitted,
// internal/dispatch/api/request_keys.go): every write a keyed route makes commits in a
// transaction the shared pool opens, so the commit step marks the request's key committed with
// the write itself. A keyed route is a POST or a PATCH, and a PUT or a DELETE of a route the rules
// of /api/v2 bind, which leaves out the INFRA-979 tree's rows and the test hooks (keyedMethod). A
// write made as a bare pool statement commits on its own and marks nothing; the process dying
// after it, before the answer is kept, leaves a key a repeat takes over, and the write is made
// twice.
//
// The rule reads the server program as package program summarises it, in each root pass whose
// closure holds package api, and each keyed route's handler from api's route table (package
// routes). From each handler it follows everything the handler runs while its commit step is
// live: its own calls, a go statement's and a deferred one's, and every function it hands any
// call, a Go method's or time.AfterFunc's included, since a handler that waits for them runs them
// inside its request. Only work handed to the server's background tracker (a method or a field
// goDetached) runs after the handler's commit step has stopped, and Stops names, each with its
// reason, the functions whose work is no write of the request's. In every function it reaches, a
// write statement run on the shared pool itself or on any other pool or connection of
// PoolStatementReceivers is reported, and so is a CopyFrom or a SendBatch on one, a transaction
// begun on one of the others, which the commit step never joins, unless it is read-only, and a
// statement whose SQL the rule cannot read at all, since it cannot be told from a write. A
// statement's SQL is read as package sqltext folds it, through the caller that names it where its
// function takes it as a parameter, and a statement that calls a SQL function of
// WritingSQLFunctions counts as a write. Allowed names the bare writes a keyed route may make,
// each with its reason.
//
// The rule is held to what it must see, so it cannot pass by seeing nothing: every keyed route
// has a handler, the functions of Reached are reached, each of ReadsThroughAPool makes a bare pool
// statement, each of ReadThroughCallers that is reached has its SQL read through its callers, and
// a function literal of each of GoroutineWork, the work a handler starts on a goroutine of its
// own, is reached. An entry of a census whose function is gone is reported, at its package's
// clause; so is a stop that names the interface method it implements where no call of that method
// resolves to it any longer, at its declaration; and so is a route declaration whose method,
// pattern, handler, test-hook mark, versions or INFRA-979 mark the route reader cannot read.
package keyedwrite

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/copylockorder"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, every bare write a keyed
// route's handler reaches outside the transactions the commit mark hooks, and every census entry
// the rule no longer sees as it says.
var Analyzer = &analysis.Analyzer{
	Name:     "keyedwrite",
	Doc:      "reports a bare pool write, CopyFrom, SendBatch, unreadable statement or non-read-only transaction on another pool that a keyed route's handler reaches outside the shared pool's transactions, which the commit step that marks the request's key committed never joins, and a stale entry of keyedwrite's censuses",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run:      run,
}

// SharedPool is the shared pool's type: its transactions take the commit step a keyed request's
// context carries (store.WithBeforeCommit), and its bare statements do not.
const SharedPool = "github.com/sjawhar/envoy/internal/dispatch/store.Pool"

// PoolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool, so outside the commit step: the shared pool's own bare statements, and every
// pool or connection handed out beside it, whose transactions the step never joins either.
var PoolStatementReceivers = []string{
	SharedPool,
	"github.com/jackc/pgx/v5/pgxpool.Pool",
	"github.com/jackc/pgx/v5/pgxpool.Conn",
	"github.com/jackc/pgx/v5.Conn",
}

// Function is a function of the module: the file, relative to packages/envoy, whose package
// declares it, and its name there, "F" or "Recv.M".
type Function struct {
	File, Name string
}

// Exception is a function the rule treats apart, with the reason it may.
type Exception struct {
	Function
	Reason string
	// Implements is, for a method the rule stops at because of how the program calls the
	// interface it implements, that interface method: the file of the interface's package and
	// "Interface.Method". The entry is stale in a root whose closure holds both packages where no
	// call of that interface method resolves to the function. Zero for every other entry.
	Implements Function
}

// pool is the reason of each statement method of the shared pool in Stops.
const pool = "the pool itself: its statement methods are what the rule looks for at their call sites"

// Stops are the functions the rule does not follow, each with the reason what it runs is no write
// of the request's.
var Stops = []Exception{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). keyedWrites resolves a keyed
	// request's caller before its key is claimed and hands the handler that resolution
	// (resolvedCallerKey), so none of it runs under the key.
	{Function: Function{"internal/dispatch/api/server.go", "server.optionalActor"}, Reason: "the caller is resolved before the key is claimed"},
	// The pull requests GitHub names for a recorded result's commit, read and stored after that
	// result's own transaction committed and marked the request's key. The rows are keyed
	// (repo, number) and hold what GitHub says, so a repeat after a takeover writes exactly the
	// same rows; a failure is only logged, and the result is never undone for it.
	{Function: Function{"internal/dispatch/api/results.go", "server.readThroughPullRequests"}, Reason: "stores what GitHub says about a commit's pull requests, after the result marked its key"},
	// A document's newest version at a cut, read in one batch of one or two selects on the bare
	// pool (versionAtTheCut), only where the context carries a cut: by the text read
	// (documentText), which the answers of PATCH /api/v2/artifacts/{id} and of the /api/v2
	// uploads share through artifactRowsV2, by the block route and by the checks' read. At a cut
	// the store sends the batch in a read-only transaction of its own (store.Pool.SendBatch),
	// which refuses every write.
	{Function: Function{"internal/dispatch/api/document_as_of.go", "server.versionAtTheCut"}, Reason: "reads at a cut, which no keyed write's context carries"},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Exec"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Query"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.QueryRow"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.SendBatch"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.CopyFrom"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Begin"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.BeginTx"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.begin"}, Reason: pool},
	// The connection a test helper dials for each read (horizontest.Dialed), for a test whose
	// Dispatch runs as a process. It implements specresults.RowQueryer, so a root whose closure
	// holds a test that imports horizontest resolves the row write of specresults.Insert to its
	// QueryRow; but no server path passes it as one: the one server caller of specresults.Insert,
	// api's recordSpecCheckResult (internal/dispatch/api/spec_results.go), passes the transaction
	// s.begin opens.
	{
		Function:   Function{"internal/dispatch/horizontest/horizontest.go", "dialed.QueryRow"},
		Reason:     "a test helper's own connection, which no server path passes as a specresults.RowQueryer: the one server caller of specresults.Insert passes the transaction of s.begin(ctx)",
		Implements: Function{"internal/dispatch/specresults/specresults.go", "RowQueryer.QueryRow"},
	},
}

// Allowed are the bare writes a keyed route may make, each with the reason the request's key
// needs no mark from it.
var Allowed = []Exception{
	// The suggestions a write offered, recorded after that write's own transaction committed and
	// marked the key; a failure is only logged, and the write is never undone for it.
	{Function: Function{"internal/dispatch/api/suggestions.go", "server.persistSuggestions"}, Reason: "records what a committed write offered, after that write marked its key"},
	// The head rows of the pull requests whose links a committed issue write changed, left unread
	// after that write's transaction committed and marked the key (api's
	// leaveRelinkedHeadsUnread). It is idempotent, a failure is only logged, and a repeat after a
	// crash between the commit and it answers KEY_COMMITTED without the mark, which is the stated
	// process-death limit: the link then reaches the row at the pull request's next event.
	{Function: Function{"internal/dispatch/delivery/pull_request_heads.go", "Attributor.LeaveLinkedHeadsUnread"}, Reason: "leaves the changed links' head rows unread after the issue write committed and marked its key; idempotent, and a failure is only logged"},
	// The display tree of a text a committed write stored, written after that write's transaction
	// marked the key (api's storeDisplayTrees, docs' storeVersionTrees), and the trees a read made
	// for itself, written after its answer (api's displayTreeReader). Both end in the one
	// statement below. It is the reading of a text, keyed by the text itself and inserted
	// `on conflict do nothing`, so a repeat after a takeover writes nothing and a row never
	// written costs a reader one markdown parse; a failure is only logged, and no write is undone
	// for it.
	{Function: Function{"internal/dispatch/texttrees/texttrees.go", "Table.StoreModeTrees"}, Reason: "stores the reading of a text a committed write stored, idempotent and never undoing that write"},
	// The count of this process's queued conditional edits of one document, written again as the
	// edit leaves the queue (docs.Service.releaseConditionalEdit): bookkeeping of the queue, never
	// the request's own work, written without the queue lock on a detached context after the
	// edit. A failure is only logged, the other processes read the last count written until the
	// next, and an admission deletes the rows of every process that is no member, so a count a
	// crash left behind is cleared rather than replayed.
	{Function: Function{"internal/dispatch/docs/conditional_edit_queue.go", "Service.releaseConditionalEdit"}, Reason: "writes the queue's own count after the edit, which no key marks"},
}

// WritingSQLFunctions is every SQL function the migrations of internal/dispatch/store/migrations
// create whose body, as the latest migration to define it leaves it, writes a row: a write
// statement of its own, or a call of another such function. A statement that selects one writes
// as an insert does. The list is sorted, and api's
// TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList
// (internal/dispatch/api/keyed_write_guard_test.go) holds it to the migrations.
var WritingSQLFunctions = []string{
	"artifact_reviews_event_seq", "artifact_versions_document_search", "artifact_versions_issues_search",
	"asks_search_term_queue", "attribution_database_refusal", "block_grammar_owe",
	"comment_side_table_watermark", "comment_watermark_bump", "comments_search_term_queue",
	"comments_watermark", "dashboard_builds_last_live", "delivery_change_log",
	"delivery_change_log_pending", "delivery_changes_drain", "delivery_pull_requests_changed",
	"delivery_run_jobs_changed", "delivery_runs_changed", "delivery_session_groups_changed",
	"delivery_settings_changed", "document_block_versions_owe", "document_search_items_queue",
	"document_search_term_queue", "embeddings_enqueue", "embeddings_enqueue_ask",
	"embeddings_enqueue_comment", "embeddings_enqueue_document", "embeddings_enqueue_issue",
	"embeddings_enqueue_issue_spec", "embeddings_enqueue_message", "embeddings_enqueue_window",
	"events_session_title", "issue_facts_changed", "issue_filings_changed",
	"issues_search_items_queue", "issues_search_term_queue", "item_blocks_owe",
	"legion_observations_current", "messages_search_items_queue", "messages_search_term_queue",
	"projects_session_projects_swept", "pull_request_heads_older_read", "pull_request_heads_unread_write",
	"refs_forms_owe", "refs_forms_owe_deleted", "refs_forms_owe_deleted_ask_block_refs",
	"refs_forms_owe_deleted_block_refs", "refs_forms_owe_deleted_comment_block_refs", "refs_forms_owe_deleted_message_block_refs",
	"refs_forms_owe_version", "refs_grammar_owe", "refs_grammar_owe_ask_scope",
	"refs_grammar_owe_version", "search_items_queue_by_id", "sync_route_roster_session_projects",
	"user_agent_thread_dismissed_clear", "user_threads_ask", "user_threads_comment",
	"user_threads_message", "user_threads_record",
}

// Reached are functions behind the comment and send routes a keyed handler must reach: the
// writes those routes make.
var Reached = []Function{
	{"internal/dispatch/api/comment_create.go", "server.writeComment"},
	{"internal/dispatch/api/comment_delivery.go", "server.deliverResolvedCommentMention"},
	{"internal/dispatch/api/comment_delivery.go", "server.recordCommentDeliveryResolution"},
	{"internal/dispatch/api/messages.go", "server.createStoredMessage"},
	{"internal/dispatch/api/message_delivery.go", "server.recordPendingMessageDelivery"},
	{"internal/dispatch/architecture/importer.go", "Importer.touch"},
}

// ReadsThroughAPool are reached functions that read through a bare pool statement, which the
// rule must see.
var ReadsThroughAPool = []Function{
	{"internal/dispatch/api/message_delivery.go", "server.messageDeliveryRoute"},
}

// ReadThroughCallers are functions that take their statement's SQL as a parameter: where a keyed
// handler reaches one, the rule must read its SQL through its callers.
var ReadThroughCallers = []Function{
	{"internal/dispatch/docs/persistence.go", "Service.documentRooms"},
}

// GoroutineWork are functions that start a keyed handler's work on a goroutine of their own: the
// broadcast's resolution reads each session in an errgroup's Go callback, and a document room's
// failure is handled in a go statement. A function literal of each must be reached.
var GoroutineWork = []Function{
	{"internal/dispatch/api/broadcasts.go", "server.resolveBroadcastSessions"},
	{"internal/dispatch/docs/service.go", "Service.failRoomLocked"},
}

// detachedWork is the name of the server's background tracker's method (backgroundWork.goDetached),
// which runs what it is handed after the handler's commit step has ended.
const detachedWork = "goDetached"

// The patterns write the space between two words as \s+, so this package's own source folds to
// no statement a rule refuses; a statement's text has its whitespace collapsed, so \s+ matches
// the one space it holds.
var (
	// writeStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a
	// delete, a merge or a truncate, anywhere in the statement, a CTE's included.
	writeStatement = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|merge\s+into|truncate)\b|\bupdate\s+[a-z_."]+(?:\s+(?:as\s+)?[a-z_]+)?\s+set\b`)
	// writingCall matches a call of a SQL function of WritingSQLFunctions.
	writingCall = regexp.MustCompile(`\b(?:` + strings.Join(WritingSQLFunctions, "|") + `)\s*\(`)
)

// Writes reports whether statement, lower-cased with its whitespace collapsed, writes a row: a
// write statement anywhere in it, or a call of a SQL function that writes one, which a select runs
// as surely as an insert.
func Writes(statement string) bool {
	return writeStatement.MatchString(statement) || writingCall.MatchString(statement)
}

// apiPackage is the package whose route table names the keyed routes.
const apiPackage = routes.APIPackage

// unreadFields are the fields of a route declaration the rule reads a keyed route's mounts and
// handler from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979}

func run(pass *analysis.Pass) (any, error) {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return nil, nil
	}
	p := result.Program()
	if p.Package(apiPackage) == nil {
		return nil, nil
	}
	for _, unread := range result.Routes.Unreadable {
		program.Report(pass, unread.Site, "the route reader cannot read a declaration of package api (%s), so the rule cannot tell whether its route is keyed or what serves it", unread.Why)
	}
	for index := range result.Routes.Declarations {
		declaration := &result.Routes.Declarations[index]
		for _, unread := range declaration.Unread {
			if slices.Contains(unreadFields, unread.Field) {
				program.Report(pass, unread.Site, "the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell whether the route is keyed or what serves it", unread.Field, unread.Why)
			}
		}
	}
	g := &guard{
		program:  p,
		stops:    resolve(p, Stops),
		allowed:  resolve(p, Allowed),
		reached:  map[*program.Func]bool{},
		carriers: map[*program.Func]int{},
		pool:     map[*program.Func]int{},
	}
	for _, route := range result.Routes.Routes() {
		declaration := route.Declaration
		if !route.Keyed() || declaration.Unknown(routes.FieldHandler) {
			continue
		}
		handler := p.Handler(declaration)
		if handler == nil {
			program.Report(pass, declaration.Site, "the rule finds no handler %s for %s, a keyed route", declaration.Handler, route.Name())
			continue
		}
		g.walk(handler)
	}
	reached := g.reachedInOrder()
	g.report(pass, reached)
	g.reportCensus(pass, reached)
	return nil, nil
}

// resolve is each function of entries the closure keeps.
func resolve(p *program.Program, entries []Exception) map[*program.Func]bool {
	found := map[*program.Func]bool{}
	for _, entry := range entries {
		if fn, _ := p.Declaration(entry.File, entry.Name); fn != nil {
			found[fn] = true
		}
	}
	return found
}

// guard is what the rule reads off the program: every function the keyed handlers run while
// their commit step may be live.
type guard struct {
	program        *program.Program
	stops, allowed map[*program.Func]bool
	reached        map[*program.Func]bool
	// carriers is each reached function that runs a bare statement whose SQL is one of its own
	// parameters, by that parameter's index: its callers name the SQL, and are read instead.
	carriers map[*program.Func]int
	// pool counts each reached function's bare pool statements, write or not.
	pool map[*program.Func]int
}

// walk marks fn and everything it runs while its request's commit step is live reached.
func (g *guard) walk(fn *program.Func) {
	if g.reached[fn] || g.stops[fn] {
		return
	}
	g.reached[fn] = true
	for _, call := range fn.Calls {
		if detached(call) {
			continue
		}
		for _, callees := range [][]*program.Func{call.Named, call.Stored, call.Passed} {
			for _, callee := range callees {
				g.walk(callee)
			}
		}
	}
}

// detached reports whether call hands its work to the server's background tracker, a method or
// a field named goDetached, which runs it on a goroutine of its own after the handler's commit
// step has ended: the one way a keyed handler starts work that is not the request's.
func detached(call *program.CallSite) bool {
	switch {
	case call.Call.Names.Interface > 0:
		return strings.HasSuffix("."+call.Callee.Name, "."+detachedWork)
	case call.Call.Names.Func != 0:
		return strings.Contains(call.Callee.Name, ".") && strings.HasSuffix(call.Callee.Name, "."+detachedWork)
	case call.Call.Var > 0:
		return strings.HasSuffix(call.Call.Expr, "."+detachedWork)
	}
	return false
}

// report reports every reached function's own bare pool statements, then the SQL each caller of
// a carrier names; functions are the reached functions, in the program's order.
func (g *guard) report(pass *analysis.Pass, functions []*program.Func) {
	refuse := func(fn *program.Func, at program.Pos, why string, args ...any) {
		if g.allowed[fn] {
			return
		}
		program.Report(pass, fn.Package.Site(at), "a keyed route's handler reaches, in %s, %s. Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin): "+
			"its commit step marks the request's Idempotency-Key committed with the write, which is what answers a repeat after a crash KEY_COMMITTED rather than making the write a second time",
			fn.Name, fmt.Sprintf(why, args...))
	}
	judge := func(fn *program.Func, at program.Pos, text string, known bool, what string) {
		switch {
		case !known:
			refuse(fn, at, "a bare %s whose SQL the rule cannot read, so cannot tell from a write: name it with a constant", what)
		case Writes(text):
			refuse(fn, at, "a bare write: %s", text)
		}
	}
	for _, fn := range functions {
		for _, statement := range fn.Function.Pools {
			if !slices.Contains(PoolStatementReceivers, statement.Receiver) {
				continue
			}
			what := statement.Receiver + "." + statement.Method
			switch statement.Method {
			case "Begin", "BeginTx", "BeginFunc":
				if statement.Receiver != SharedPool && !statement.ReadOnly {
					refuse(fn, statement.At, "a transaction on %s, which the commit step never joins", statement.Receiver)
				}
			case "CopyFrom", "SendBatch":
				refuse(fn, statement.At, "%s, which writes outside a transaction", what)
			case "Exec", "Query", "QueryRow":
				if statement.SQL == nil {
					continue
				}
				g.pool[fn]++
				if statement.SQL.Param >= 0 {
					g.carriers[fn] = statement.SQL.Param
					continue
				}
				judge(fn, statement.At, statement.SQL.Text, statement.SQL.Known, what)
			}
		}
	}
	for _, fn := range functions {
		for _, call := range fn.Calls {
			for _, callees := range copylockorder.Callees(call) {
				for _, callee := range callees {
					index, carries := g.carriers[callee]
					switch {
					case !carries:
					case call.Call.Flags&program.ReadArgs == 0:
						refuse(fn, call.Call.At, "a call of %s, which runs the statement its argument %d names on a bare pool, and the program summary holds no argument of this call: teach package program to read it", callee.Name, index)
					case index < call.Call.Arity:
						argument := slices.IndexFunc(call.Call.Args, func(argument program.Arg) bool { return argument.Index == index })
						if argument < 0 {
							judge(fn, call.Call.At, "", false, "statement for "+callee.Name)
							continue
						}
						judge(fn, call.Call.At, call.Call.Args[argument].Text, call.Call.Args[argument].Known, "statement for "+callee.Name)
					}
				}
			}
		}
	}
}

// reachedInOrder is each reached function, in the program's order.
func (g *guard) reachedInOrder() []*program.Func {
	var functions []*program.Func
	for _, fn := range g.program.Functions {
		if g.reached[fn] {
			functions = append(functions, fn)
		}
	}
	return functions
}

// reportCensus reports each census entry the rule no longer sees as the entry says, in a root
// whose closure holds the entry's package; reached are the reached functions, in the program's
// order.
func (g *guard) reportCensus(pass *analysis.Pass, reached []*program.Func) {
	each := func(entries []Function, judge func(fn *program.Func, pkg *program.Package, entry Function)) {
		for _, entry := range entries {
			fn, pkg := g.program.Declaration(entry.File, entry.Name)
			if pkg == nil {
				continue
			}
			if fn == nil {
				program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which a census of keyedwrite names: point the entry at the function that does what it says now", pkg.Name, entry.Name)
				continue
			}
			judge(fn, pkg, entry)
		}
	}
	exceptions := func(entries []Exception) []Function {
		var functions []Function
		for _, entry := range entries {
			functions = append(functions, entry.Function)
		}
		return functions
	}
	each(slices.Concat(exceptions(Stops), exceptions(Allowed)), func(*program.Func, *program.Package, Function) {})
	for _, stop := range Stops {
		if stop.Implements == (Function{}) {
			continue
		}
		fn, pkg := g.program.Declaration(stop.File, stop.Name)
		iface := g.program.Package(program.PackageOf(stop.Implements.File))
		if fn == nil || iface == nil || g.implements(fn, program.Ref{Path: iface.Path, Name: stop.Implements.Name}) {
			continue
		}
		program.Report(pass, program.Stale(fn, pkg), "keyedwrite.Stops stops at %s as an implementation of %s.%s, and no call of that method in the program resolves to it: point the entry at the interface method it implements now, or delete the entry",
			fn.Name, iface.Name, stop.Implements.Name)
	}
	each(Reached, func(fn *program.Func, pkg *program.Package, _ Function) {
		if !g.reached[fn] {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not follow a keyed handler to %s (keyedwrite.Reached), so it would pass by seeing nothing there", fn.Name)
		}
	})
	each(ReadsThroughAPool, func(fn *program.Func, pkg *program.Package, _ Function) {
		if g.pool[fn] == 0 {
			program.Report(pass, program.Stale(fn, pkg), "the rule sees no bare pool statement in %s (keyedwrite.ReadsThroughAPool), which reads through one", fn.Name)
		}
	})
	each(ReadThroughCallers, func(fn *program.Func, pkg *program.Package, _ Function) {
		if _, carries := g.carriers[fn]; g.reached[fn] && !carries {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not read the SQL of %s through its callers (keyedwrite.ReadThroughCallers)", fn.Name)
		}
	})
	each(GoroutineWork, func(fn *program.Func, pkg *program.Package, _ Function) {
		if !slices.ContainsFunc(reached, func(literal *program.Func) bool { return literal.Function.Name == "" && literal.Declaring == fn }) {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not follow a keyed handler into the function %s runs on a goroutine of its own (keyedwrite.GoroutineWork)", fn.Name)
		}
	})
}

// implements is whether a call of the interface method method, by its interface's package path
// and "Interface.Method", resolves to fn in the program.
func (g *guard) implements(fn *program.Func, method program.Ref) bool {
	for _, caller := range g.program.Functions {
		for _, call := range caller.Calls {
			if call.Call.Names.Interface > 0 && call.Callee == method && slices.Contains(call.Named, fn) {
				return true
			}
		}
	}
	return false
}
