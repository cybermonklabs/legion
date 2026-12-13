package textcheck

//ci:reads packages/envoy/**/*.go TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory runs go list -deps ./cmd/dispatch from packages/envoy (../..) and parses each non-test Go file of every package of this module it lists, and internal/dispatch/store/transaction_watch_test.go and transaction_observer_test.go

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// connectionSource is one entry of transactionSources: a function of Dispatch's server program
// whose body opens connections to Postgres.
type connectionSource struct {
	// watched is the text the function's body holds that gives the connections it opens the
	// transaction watch (store.transactionWatch), which writes the transaction log's lines: the
	// call that installs it on the shared pool's configuration, or the read of that configuration
	// a copy starts from. Empty for a source whose transactions the log leaves out, which reason
	// says.
	watched string
	// what names the connections the function opens.
	what string
	// reason says why the transaction log leaves the source's transactions out, where watched is
	// empty.
	reason string
	// bound names the bound the function's whole transactions keep, or explicitly says none and
	// why.
	bound transactionBound
}

// transactionSources is the inventory of every function of Dispatch's server program, cmd/dispatch
// and each package of this module that it imports (go list -deps), whose body opens a connection
// to Postgres: a pool (pgxpool.New, pgxpool.NewWithConfig) or a connection of its own
// (pgx.Connect, pgx.ConnectConfig, pgconn.Connect, pgconn.ConnectConfig,
// pgconn.ConnectWithOptions). It is keyed by the function's package, as a path in this module, and
// its name, a method's with its receiver. A connection taken from a pool, or hijacked out of one
// (Pool.Listener, Pool.Dedicated, a lease pass's detach), is the pool's, so it is no source here.
//
// The transaction watch is a pgx tracer on a connection's configuration: it sees every
// statement, batch and copy sent on the connection, a transaction's begin and its end among them,
// so it sees every transaction opened on it, an implicit one included. A source the server runs,
// and the store of each subcommand that writes (store.OpenServer), either installs it or copies the
// configuration that holds it; every other source is a subcommand's that writes nothing or the
// migration runner's, which the transaction log leaves out.
var transactionSources = map[string]connectionSource{
	"internal/dispatch/store.openWith": {
		watched: "watch.install(config.ConnConfig)",
		what: "the shared pool, whose configuration every other pool of the server copies: the serving process's " +
			"and each writing operator command's (store.OpenServer: the migrating subcommands through " +
			"openMigratedWithoutBlockSchema, premortem-convert, redeliver-webhooks, lens-kind-add) carry the watch, " +
			"and store.Open's, the seed's and that of the operator commands that write nothing (stored-order, which " +
			"reads in read-only transactions, and the decisions step's --dry-run, which rolls back each transaction " +
			"it opens), carries none",
		bound: callerTransactionBound,
	},
	"internal/dispatch/store.(*Pool).openSeparateLocked": {
		watched: "p.pool.Config()",
		what: "the separate pools (Rooms, RoomAppends, Leases, Outbox, Compaction, TextTrees, Horizon, the health probe's, " +
			"the transaction observer's) and the listener pool that Listener and Dedicated hijack their connections from, " +
			"each a copy of the shared pool's configuration",
		bound: callerTransactionBound,
	},
	"internal/dispatch/processes.Register": {
		watched: "pool.Config()",
		what:    "the server process registry's pool, a copy of the shared pool's configuration",
		bound:   transactionBound{text: "none", why: "each heartbeat is one statement under its caller's context; the registry installs no whole-transaction timeout"},
	},
	"internal/dispatch/store.CheckVersions": {
		what:   "the connection of envoy-dispatch versions, configured by store.ConnConfig",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"internal/dispatch/store.Connect": {
		what:   "the connection of the operator passes that hold one (merge-window-tail, delivery-audit, census --store)",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"cmd/dispatch.readDecisionsCensus": {
		what:   "the decisions census's snapshot of envoy-dispatch census",
		reason: "a standalone operator command's, which the serving process never opens",
		bound:  operatorTransactionBound,
	},
	"internal/pgmigrate.(Locking).watchExec": {
		what:   "the migration runner's lock watch",
		reason: "the migration runner's, which the transaction log leaves out",
		bound:  transactionBound{text: "none", why: "the migration runner is excluded; its watch and holder diagnosis have their own call deadlines, not one whole-transaction bound"},
	},
}

// transactionWay is a way of opening a transaction, the store test function that opens one that
// way, and the bound its whole transaction keeps, or explicitly none and why.
type transactionWay struct {
	opener string
	bound  transactionBound
}

// transactionWays is every way a transaction opens on a connection of the server, each with the
// function of internal/dispatch/store/transaction_watch_test.go that opens one that way in each
// case of the transaction log's tests there, which run every way through each of them
// (transactionWatchCases). The observer's own reads are their own way, which
// TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves opens on its connection: each
// such connection reads its backend's start once as it connects, before the watch follows it, and
// an own read left open when pgx closes the connection ends only once a read on a replacement
// connection finds that backend gone (TestAFatalObserverConnectionRecoversWithoutPoisoningLaterCoverage).
// A batch's first statement can set a setting for the batch's one transaction alone, as the store's
// TryWrite sets lock_timeout and each of the Inbox's count slices sets plan_cache_mode
// (api.inboxCountPlanMode): that is a batch sent with no begin, no way of its own.
var transactionWays = map[string]transactionWay{
	"Pool.Begin":        {opener: "beginOnPool", bound: callerTransactionBound},
	"Pool.BeginTx":      {opener: "beginTxOnPool", bound: callerTransactionBound},
	"Pool.BeginHolding": {opener: "beginHoldingOnPool", bound: callerTransactionBound},
	"Begin on a connection held from Pool.Acquire":  {opener: "beginOnAcquired", bound: callerTransactionBound},
	"Begin on the rooms pool (Pool.Rooms)":          {opener: "beginOnRooms", bound: callerTransactionBound},
	"Begin on a connection of Pool.Dedicated":       {opener: "beginOnDedicated", bound: callerTransactionBound},
	"a batch that queues begin (the room appends')": {opener: "queueBeginOnRoomAppends", bound: callerTransactionBound},
	"a statement sent with no begin (Pool.Exec)":    {opener: "execAlone", bound: callerTransactionBound},
	"a query sent with no begin (Pool.Query)":       {opener: "queryAlone", bound: callerTransactionBound},
	"a batch sent with no begin (Pool.SendBatch)":   {opener: "sendBatchAlone", bound: callerTransactionBound},
	"a copy sent with no begin (Pool.CopyFrom)":     {opener: "copyAlone", bound: callerTransactionBound},
	"a read at a cut (pool_cut.go, pgx's pool)":     {opener: "execAtACut", bound: callerTransactionBound},
	"a transaction the migration runner opens, left": {
		opener: "beginUnderTheMigrationRunner",
		bound:  transactionBound{text: "none", why: "the migration runner is excluded; migrations may take longer than 5 s and bound their own statements and lock waits"},
	},
	"a concurrent index build (the search index build's), left out": {
		opener: "buildIndexConcurrently",
		bound: transactionBound{text: "none", why: "a concurrent index build is outside the transactions the log covers, as autovacuum and " +
			"the migration runner are: the search index build's CREATE INDEX CONCURRENTLY and its leftover's DROP INDEX " +
			"CONCURRENTLY run under withoutTransactionWatch (buildOutlivingContext) and take minutes at production's volume, " +
			"with lock_timeout at pgmigrate.IndexBuildLockTimeout, which bounds each lock wait, and statement_timeout and " +
			"transaction_timeout at 0 (pgmigrate's indexBuildSettings), so nothing bounds the whole build"},
	},
	"the transaction observer's own read": {
		opener: "TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
		bound: transactionBound{text: "none", why: "configureObserver sets a 1 s statement_timeout for each of a read's three statements, " +
			"and the backend-start read each own connection makes as it connects (watchedConn.identify) runs under the same setting and " +
			"observerReadTimeout; neither is a bound on a whole transaction or on a backend blocked writing to a stalled client, so a " +
			"closed own connection's open read stays incomplete until a read on a replacement connection finds that backend gone"},
	},
}

// transactionWatchCases is each case of the transaction log's tests: each test of
// internal/dispatch/store/transaction_watch_test.go that runs every way of transactionWays, and the
// cases of the observation contract beside them, in that file and in transaction_observer_test.go.
var transactionWatchCases = []string{
	"TestATransactionOpenPast5sThenCommittedLogsItsLineAndItsEnd",
	"TestATransactionOpenPast5sThenRolledBackLogsItsLineAndItsEnd",
	"TestATransactionThatEndsWithin5sLogsNothing",
	"TestATransactionStillOpenPast6sHasItsLineInTheLogBeforeItEnds",
	"TestATransactionOpenPast16sLogsALineEach5sUnderOneID",
	"TestAnUnreadImplicitResponseDoesNotBecomeALongTransaction",
	"TestABatchThatCommitsAndGoesOnLogsEachTransactionApart",
	"TestATransactionWhoseConnectionClosesLogsItsEndClosed",
	"TestATransactionWhoseStatementsShareOneMessageLogsEachTransactionApart",
	"TestAnUnreadResponseThatEndsBeforeTheLookBefore5sLogsNothing",
	"TestAnUnreadResponseThatEndsWhileTheObserverIsHeldIsSettledByStateChange",
	"TestTheObserverLooksBeforeAndAfterTheThreshold",
	"TestALateLookUsesItsEvidenceTimesNotItsDeadline",
	"TestAnEndBetweenTheThresholdLooksRemainsUnresolved",
	"TestAnIdleBackendsStateChangeSettlesAStraddleShort",
	"TestAnIdleBackendsStateChangePast5sLeavesTheStraddleUnresolved",
	"TestAnotherBackendsStateChangeDoesNotSettleAStraddle",
	"TestAnUnsettledReadIsIncompleteOnlyWhereItsBackendMayHoldA5sTransaction",
	"TestAPipelinedBeginGetsNoLaterBoundThanItsOwnSend",
	"TestAConnectionWithNoObservedIdleAnswerGetsNoClientBound",
	"TestAMismatchedBackendGetsNoClientBound",
	"TestTheObserverBatchesDueCandidatesWithinItsReadRate",
	"TestAFailedObservationIsACoverageRecordAndNeverAPass",
	"TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
	"TestARetiredOwnReadFinishesOnlyWhenItsBackendIdentityIsGone",
	"TestAnOwnReadErrorDoesNotProveItsBackendEnded",
	"TestAFatalObserverConnectionRecoversWithoutPoisoningLaterCoverage",
	"TestTheObserverReadsItsOwnLoginsBackendsWithoutAStatisticsGrant",
	"TestTheServerStoreWritesItsLifecycleAndShortWorkPasses",
}

// transactionTests are the store's test files that declare transactionWays' openers and
// transactionWatchCases.
var transactionTests = []string{"internal/dispatch/store/transaction_watch_test.go", "internal/dispatch/store/transaction_observer_test.go"}

// transactionBound records a bound on a whole transaction, not just a statement or a lock wait.
// text is either the source text that installs the bound or the literal "none". A bound names
// the function that holds that text. Every entry explains why it bounds the whole transaction,
// including its limits, or why no whole-transaction bound is installed.
type transactionBound struct {
	function, text, why string
}

// callerTransactionBound applies to connections and opening ways with no common whole-transaction
// deadline: path-specific work budgets do not bound every transaction that can run on them.
var callerTransactionBound = transactionBound{
	text: "none",
	why: "each caller bounds its own statements or context, some above 5 s (search's SearchStatementBound and " +
		"embedqueue.CoverageStatementTimeout); no common whole-transaction timeout is installed",
}

var operatorTransactionBound = transactionBound{
	text: "none",
	why:  "a standalone operator command's connection, never opened by the serving process; its caller chooses its deadlines",
}

// serverProgram is what the inventory reads of each non-test Go file of Dispatch's server program
// (go list -deps ./cmd/dispatch), keyed as transactionSources keys a function (fileFunctions).
type serverProgram struct {
	// functions is the source text of every function.
	functions map[string][]string
	// opening is the source text of each function that opens a connection to Postgres.
	opening map[string][]string
}

// readServerProgram reads the server program's non-test Go files (serverProgram).
func readServerProgram(t *testing.T) serverProgram {
	t.Helper()
	form := `{{with .Module}}{{if and .Main (eq .Path "` + envoyModule + `")}}{{$.ImportPath}}{{"\t"}}{{$.Dir}}{{range $.GoFiles}}{{"\t"}}{{.}}{{end}}{{"\n"}}{{end}}{{end}}`
	// Under Bazel envoyRoot is the runfiles copy, whose files are links, and go:embed refuses a
	// link, so go list runs in the checkout's copy (testcheckout.Path), as runGoList does.
	dir, err := testcheckout.Path(envoyRoot)
	if err != nil {
		t.Fatalf("find the checkout's copy of %s: %v", envoyRoot, err)
	}
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", form, "./cmd/dispatch")
	list.Dir = dir
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps ./cmd/dispatch: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps ./cmd/dispatch: %v", err)
	}
	program := serverProgram{functions: map[string][]string{}, opening: map[string][]string{}}
	for line := range strings.Lines(string(out)) {
		fields := strings.Split(strings.TrimRight(line, "\n"), "\t")
		if len(fields) < 2 {
			continue
		}
		pkg := strings.TrimPrefix(strings.TrimPrefix(fields[0], envoyModule), "/")
		for _, name := range fields[2:] {
			file, err := fileFunctions(filepath.Join(fields[1], name), pkg)
			if err != nil {
				t.Fatal(err)
			}
			for key, body := range file.functions {
				program.functions[key] = append(program.functions[key], body)
			}
			for key, body := range file.opening {
				program.opening[key] = append(program.opening[key], body)
			}
		}
	}
	return program
}

// Every connection Dispatch's server opens is in the inventory of the transaction log, the log of
// each transaction open longer than 5 s (transactionSources): each function of the server program
// whose body opens a pool or a connection of its own is listed, and each listed one opens one. A
// listed source the log covers holds the text that gives its connections the transaction watch;
// one it leaves out says why. Each way a transaction opens is opened by a function of the store's
// transaction log tests, and each case
// of those tests is there (transactionWays, transactionWatchCases). Each source and each way also
// states its whole-transaction bound, or none with why. A missing entry or bound text no longer
// held by its function fails; none does not fail. A pool or a connection added without an entry
// fails here, naming its function, and so does an entry whose function no longer opens one or no
// longer holds the watch.
func TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory(t *testing.T) {
	t.Parallel()
	program := readServerProgram(t)
	found := program.opening
	var faults []string
	for key, bodies := range found {
		source, listed := transactionSources[key]
		switch {
		case !listed:
			faults = append(faults, fmt.Sprintf("%s opens a connection to Postgres and is not in transactionSources: name what it opens, and the text that gives it the transaction watch or why the transaction log leaves it out", key))
		case source.watched == "" && source.reason == "":
			faults = append(faults, fmt.Sprintf("%s names neither the text that gives its connections the transaction watch nor why the transaction log leaves them out", key))
		case source.watched != "" && !slices.ContainsFunc(bodies, func(body string) bool { return strings.Contains(body, source.watched) }):
			faults = append(faults, fmt.Sprintf("%s (%s) does not hold %q, which gives its connections the transaction watch", key, source.what, source.watched))
		}
	}
	for key, source := range transactionSources {
		if _, ok := found[key]; !ok {
			faults = append(faults, fmt.Sprintf("%s is in transactionSources and opens no connection to Postgres in the server program: remove it", key))
		}
		if fault := boundFault(program, source.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("source %s: %s", key, fault))
		}
	}
	declared := map[string]bool{}
	for _, file := range transactionTests {
		functions, err := declaredFunctions(filepath.Join(envoyRoot, file))
		if err != nil {
			faults = append(faults, fmt.Sprintf("no store test opens a transaction each way the transaction log covers: %v", err))
		}
		for name := range functions {
			declared[name] = true
		}
	}
	for way, entry := range transactionWays {
		if !declared[entry.opener] {
			faults = append(faults, fmt.Sprintf("the way %q names %s, which no file of %v declares", way, entry.opener, transactionTests))
		}
		if fault := boundFault(program, entry.bound); fault != "" {
			faults = append(faults, fmt.Sprintf("way %q: %s", way, fault))
		}
	}
	for _, test := range transactionWatchCases {
		if !declared[test] {
			faults = append(faults, fmt.Sprintf("no file of %v declares %s", transactionTests, test))
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d faults in the inventory of the transaction log:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// boundFault checks that an inventory entry states its whole-transaction bound or explicitly
// says none, explains it, and still holds the source text it credits. It does not require a
// bound, or impose a 5 s condition.
func boundFault(program serverProgram, bound transactionBound) string {
	switch {
	case bound.text == "":
		return "has no whole-transaction bound entry: name its function and text, or none with why"
	case bound.why == "":
		return "does not explain its whole-transaction bound or why it has none"
	case bound.text == "none":
		if bound.function != "" {
			return "names a bound function but says its whole-transaction bound is none"
		}
	case bound.function == "":
		return fmt.Sprintf("names bound text %q without its function", bound.text)
	case !slices.ContainsFunc(program.functions[bound.function], func(body string) bool { return strings.Contains(body, bound.text) }):
		return fmt.Sprintf("%s does not hold %q, the whole-transaction bound it names", bound.function, bound.text)
	}
	return ""
}

func TestTransactionInventoryChecksBoundEntries(t *testing.T) {
	t.Parallel()
	program := serverProgram{functions: map[string][]string{"install": {"set whole_transaction_budget"}}}
	for _, row := range []struct {
		name  string
		bound transactionBound
		fault bool
	}{
		{name: "missing", fault: true},
		{name: "none with why", bound: transactionBound{text: "none", why: "no common whole-transaction deadline"}},
		{name: "none without why", bound: transactionBound{text: "none"}, fault: true},
		{name: "none with a function", bound: transactionBound{function: "install", text: "none", why: "contradictory"}, fault: true},
		{name: "installed bound", bound: transactionBound{function: "install", text: "set whole_transaction_budget", why: "bounds the whole transaction"}},
		{name: "missing bound function", bound: transactionBound{text: "set whole_transaction_budget", why: "bounds the whole transaction"}, fault: true},
		{name: "removed bound text", bound: transactionBound{function: "install", text: "removed budget", why: "bounds the whole transaction"}, fault: true},
		{name: "removed bound function", bound: transactionBound{function: "removed", text: "set whole_transaction_budget", why: "bounds the whole transaction"}, fault: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if fault := boundFault(program, row.bound); (fault != "") != row.fault {
				t.Errorf("boundFault(%+v) = %q, want fault %t", row.bound, fault, row.fault)
			}
		})
	}
}

// connectionConstructors names, by the import path of their package, the functions that open a
// connection to Postgres.
var connectionConstructors = map[string][]string{
	"github.com/jackc/pgx/v5/pgxpool": {"New", "NewWithConfig"},
	"github.com/jackc/pgx/v5":         {"Connect", "ConnectConfig"},
	"github.com/jackc/pgx/v5/pgconn":  {"Connect", "ConnectConfig", "ConnectWithOptions"},
}

// parsedFile is what fileFunctions reads of one Go file, each keyed as transactionSources keys a
// function, and a declaration outside any function by the file.
type parsedFile struct {
	// functions is the source text of every function.
	functions map[string]string
	// opening is the source text of each function, or declaration outside one, that calls a
	// function of connectionConstructors.
	opening map[string]string
}

// fileFunctions reads the Go file path of package pkg (parsedFile).
func fileFunctions(path, pkg string) (parsedFile, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return parsedFile{}, err
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, text, parser.SkipObjectResolution)
	if err != nil {
		return parsedFile{}, err
	}
	constructors := map[string][]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return parsedFile{}, err
		}
		names, ok := connectionConstructors[importPath]
		if !ok {
			continue
		}
		local := filepath.Base(importPath)
		if importPath == "github.com/jackc/pgx/v5" {
			local = "pgx"
		}
		if spec.Name != nil {
			local = spec.Name.Name
		}
		constructors[local] = names
	}
	opens := func(node ast.Node) bool {
		opened := false
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return !opened
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if ident, ok := selector.X.(*ast.Ident); ok && slices.Contains(constructors[ident.Name], selector.Sel.Name) {
				opened = true
			}
			return !opened
		})
		return opened
	}
	parsed := parsedFile{functions: map[string]string{}, opening: map[string]string{}}
	for _, decl := range file.Decls {
		body := string(text[files.Position(decl.Pos()).Offset:files.Position(decl.End()).Offset])
		key := pkg + "." + filepath.Base(path)
		function, isFunction := decl.(*ast.FuncDecl)
		if isFunction {
			key = pkg + "." + functionName(function)
			parsed.functions[key] = body
		}
		if len(constructors) > 0 && opens(decl) {
			parsed.opening[key] = body
		}
	}
	return parsed, nil
}

// functionName is function's name, a method's as (Receiver).Name or (*Receiver).Name.
func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	switch receiver := receiver.(type) {
	case *ast.StarExpr:
		if ident, ok := receiver.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")." + function.Name.Name
		}
	case *ast.Ident:
		return "(" + receiver.Name + ")." + function.Name.Name
	}
	return function.Name.Name
}

// declaredFunctions is the name of each function the Go file path declares.
func declaredFunctions(path string) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	declared := map[string]bool{}
	for _, decl := range file.Decls {
		if function, ok := decl.(*ast.FuncDecl); ok && function.Recv == nil {
			declared[function.Name.Name] = true
		}
	}
	return declared, nil
}
