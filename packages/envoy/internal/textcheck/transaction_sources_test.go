package textcheck

//ci:reads packages/envoy/**/*.go TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory and TestEachTransactionTheDispatchServerOpensHasAWholeTransactionBound run go list -deps ./cmd/dispatch from packages/envoy (../..) and parse each non-test Go file of every package of this module it lists, and internal/dispatch/store/transaction_watch_test.go and transaction_observer_test.go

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
)

// connectionSource is one entry of transactionSources: a function of Dispatch's server program
// whose body opens connections to Postgres.
type connectionSource struct {
	// watched is the text the function's body holds that gives the connections it opens the
	// transaction watch (store.transactionWatch), which writes R3's lines: the call that installs
	// it on the shared pool's configuration, or the read of that configuration a copy starts
	// from. Empty for a source whose transactions R3 leaves out, which reason says.
	watched string
	// what names the connections the function opens.
	what string
	// reason says why R3 leaves the source's transactions out, where watched is empty.
	reason string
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
// so it sees every transaction opened on it, an implicit one included. A source the server runs
// either installs it or copies the configuration that holds it; every other source is a
// subcommand's or the migration runner's, which R3 leaves out.
var transactionSources = map[string]connectionSource{
	"internal/dispatch/store.openStore": {
		watched: "watch.install(config.ConnConfig)",
		what: "the shared pool, whose configuration every other pool of the server copies: the serving process's " +
			"(store.OpenServer) carries the watch, and store.Open's, the seed's and the operator commands', carries none",
	},
	"internal/dispatch/store.(*Pool).openSeparateLocked": {
		watched: "p.pool.Config()",
		what: "the separate pools (Rooms, RoomAppends, Leases, Outbox, Compaction, TextTrees, Horizon, the health probe's, " +
			"the transaction observer's) and the listener pool that Listener and Dedicated hijack their connections from, " +
			"each a copy of the shared pool's configuration",
	},
	"internal/dispatch/processes.Register": {
		watched: "pool.Config()",
		what:    "the server process registry's pool, a copy of the shared pool's configuration",
	},
	"internal/dispatch/store.censusOf": {
		what:   "the connection of envoy-dispatch census (store.Census), configured by store.ConnConfig",
		reason: "a standalone operator command's, which the serving process never opens",
	},
	"internal/dispatch/store.CheckVersions": {
		what:   "the connection of envoy-dispatch versions, configured by store.ConnConfig",
		reason: "a standalone operator command's, which the serving process never opens",
	},
	"internal/dispatch/store.Connect": {
		what:   "the connection of the operator passes that hold one (merge-window-tail, delivery-audit, census --store)",
		reason: "a standalone operator command's, which the serving process never opens",
	},
	"cmd/dispatch.readDecisionsCensus": {
		what:   "the decisions census's snapshot of envoy-dispatch census",
		reason: "a standalone operator command's, which the serving process never opens",
	},
	"internal/pgmigrate.(Locking).watchExec": {
		what:   "the migration runner's lock watch",
		reason: "the migration runner's, which R3 leaves out",
	},
}

// transactionWays is every way a transaction opens on a connection of the server, each with the
// function of internal/dispatch/store/transaction_watch_test.go that opens one that way in each case
// of R3's tests there, which run every way through each of them (transactionWatchCases). The
// observer's own reads are their own way, which TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves
// opens on its connection.
var transactionWays = map[string]string{
	"Pool.Begin":   "beginOnPool",
	"Pool.BeginTx": "beginTxOnPool",
	"Begin on a connection held from Pool.Acquire":   "beginOnAcquired",
	"Begin on the rooms pool (Pool.Rooms)":           "beginOnRooms",
	"Begin on a connection of Pool.Dedicated":        "beginOnDedicated",
	"a batch that queues begin (the room appends')":  "queueBeginOnRoomAppends",
	"a statement sent with no begin (Pool.Exec)":     "execAlone",
	"a query sent with no begin (Pool.Query)":        "queryAlone",
	"a batch sent with no begin (Pool.SendBatch)":    "sendBatchAlone",
	"a copy sent with no begin (Pool.CopyFrom)":      "copyAlone",
	"a read at a cut (pool_cut.go, pgx's pool)":      "execAtACut",
	"a transaction the migration runner opens, left": "beginUnderTheMigrationRunner",
	"the transaction observer's own read":            "TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
}

// transactionWatchCases is each case of R3's tests: each test of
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
	"TestAnUnreadResponseThatEndsUnseenNearTheThresholdIsIncompleteCoverage",
	"TestAFailedObservationIsACoverageRecordAndNeverAPass",
	"TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves",
	"TestTheObserverReadsItsOwnLoginsBackendsWithoutAStatisticsGrant",
	"TestTheServerStoreWritesItsLifecycleAndShortWorkPasses",
}

// transactionTests are the store's test files that declare transactionWays' openers and
// transactionWatchCases.
var transactionTests = []string{"internal/dispatch/store/transaction_watch_test.go", "internal/dispatch/store/transaction_observer_test.go"}

// transactionBound is one entry of transactionBounds: the transactions of one kind of connection
// of the server and what bounds each one's whole length, not one statement's.
type transactionBound struct {
	// what names the connections.
	what string
	// source is the key of the function in transactionSources that opens them.
	source string
	// function is the key, as transactionSources keys a function, of the function whose body
	// installs the bound, and text the text there that installs it. Both are empty where nothing
	// bounds the whole transaction at 5 s or less yet.
	function, text string
	// why says how the bound holds the whole transaction within 5 s, or what bounds there are
	// today where none does.
	why string
}

// transactionBounds is, for each source of transactionSources that R3 covers, every kind of
// connection it opens and the bound on each transaction's whole length there (R2). An entry with
// no bound is the work R2 still owes: a statement's own bound does not bound a transaction of
// several statements and the waits between them.
var transactionBounds = []transactionBound{
	{
		what:     "the transaction observer's connection",
		source:   "internal/dispatch/store.(*Pool).openSeparateLocked",
		function: "internal/dispatch/store.configureObserver",
		text:     `RuntimeParams["statement_timeout"] = observerTimeout`,
		why: "each read is one implicit transaction of three statements sent at once, each ended by the server at " +
			"statement_timeout (1 s), so a read holds a transaction 3 s at most",
	},
	{
		what:   "the shared pool's connections",
		source: "internal/dispatch/store.openStore",
		why: "none at the head: each caller bounds its own statements, some above 5 s (search's SearchStatementBound, " +
			"embedqueue.CoverageStatementTimeout); R2's enforcement is not installed",
	},
	{
		what:   "the separate pools' connections (rooms, room appends, leases, outbox, compaction, text trees, horizon, health) and the listener pool's",
		source: "internal/dispatch/store.(*Pool).openSeparateLocked",
		why:    "none at the head: each caller bounds its own statements or its context; R2's enforcement is not installed",
	},
	{
		what:   "the server process registry's connection",
		source: "internal/dispatch/processes.Register",
		why:    "none at the head: each heartbeat is one statement under its caller's context; R2's enforcement is not installed",
	},
}

// serverFunctions is the source text of every function of each non-test Go file of Dispatch's
// server program (go list -deps ./cmd/dispatch), keyed as transactionSources keys a function, and
// the key of each that opens a connection to Postgres (fileFunctions).
func serverFunctions(t *testing.T) (map[string][]string, map[string][]string) {
	t.Helper()
	form := `{{with .Module}}{{if and .Main (eq .Path "` + envoyModule + `")}}{{$.ImportPath}}{{"\t"}}{{$.Dir}}{{range $.GoFiles}}{{"\t"}}{{.}}{{end}}{{"\n"}}{{end}}{{end}}`
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", form, "./cmd/dispatch")
	list.Dir = envoyRoot
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps ./cmd/dispatch: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps ./cmd/dispatch: %v", err)
	}
	functions, opening := map[string][]string{}, map[string][]string{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Split(strings.TrimRight(line, "\n"), "\t")
		if len(fields) < 2 {
			continue
		}
		pkg := strings.TrimPrefix(strings.TrimPrefix(fields[0], envoyModule), "/")
		for _, name := range fields[2:] {
			all, sources, err := fileFunctions(filepath.Join(fields[1], name), pkg)
			if err != nil {
				t.Fatal(err)
			}
			for key, body := range all {
				functions[key] = append(functions[key], body)
			}
			for key, body := range sources {
				opening[key] = append(opening[key], body)
			}
		}
	}
	return functions, opening
}

// Every connection Dispatch's server opens is in the inventory of R3, the log of each transaction
// open longer than 5 s (transactionSources): each function of the server program whose body opens
// a pool or a connection of its own is listed, and each listed one opens one. A listed source R3
// covers holds the text that gives its connections the transaction watch; one it leaves out says
// why. Each way a transaction opens is opened by a function of the store's R3 tests, and each case
// of those tests is there (transactionWays, transactionWatchCases). A pool or a connection added
// without an entry fails here, naming its function, and so does an entry whose function no longer
// opens one or no longer holds the watch.
func TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory(t *testing.T) {
	t.Parallel()
	_, found := serverFunctions(t)
	var faults []string
	for key, bodies := range found {
		source, listed := transactionSources[key]
		switch {
		case !listed:
			faults = append(faults, fmt.Sprintf("%s opens a connection to Postgres and is not in transactionSources: name what it opens, and the text that gives it the transaction watch or why R3 leaves it out", key))
		case source.watched == "" && source.reason == "":
			faults = append(faults, fmt.Sprintf("%s names neither the text that gives its connections the transaction watch nor why R3 leaves them out", key))
		case source.watched != "" && !slices.ContainsFunc(bodies, func(body string) bool { return strings.Contains(body, source.watched) }):
			faults = append(faults, fmt.Sprintf("%s (%s) does not hold %q, which gives its connections the transaction watch", key, source.what, source.watched))
		}
	}
	for key := range transactionSources {
		if _, ok := found[key]; !ok {
			faults = append(faults, fmt.Sprintf("%s is in transactionSources and opens no connection to Postgres in the server program: remove it", key))
		}
	}
	declared := map[string]bool{}
	for _, file := range transactionTests {
		functions, err := declaredFunctions(filepath.Join(envoyRoot, file))
		if err != nil {
			faults = append(faults, fmt.Sprintf("no store test opens a transaction each way R3 covers: %v", err))
		}
		for name := range functions {
			declared[name] = true
		}
	}
	for way, opener := range transactionWays {
		if !declared[opener] {
			faults = append(faults, fmt.Sprintf("the way %q names %s, which no file of %v declares", way, opener, transactionTests))
		}
	}
	for _, test := range transactionWatchCases {
		if !declared[test] {
			faults = append(faults, fmt.Sprintf("no file of %v declares %s", transactionTests, test))
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d faults in the inventory of R3's transaction log:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// Each transaction Dispatch's server opens on a connection R3 covers has a bound of 5 s or less on
// its whole length, not on one statement's (R2): every source of transactionSources that R3
// covers has an entry in transactionBounds, every entry names its source, and each entry names
// the function and the text there that install its bound. An entry with none fails, naming what
// bounds there are today, and so does a bound whose text its function no longer holds. It fails at
// this head for each kind of connection R2's enforcement does not yet bound.
func TestEachTransactionTheDispatchServerOpensHasAWholeTransactionBound(t *testing.T) {
	t.Parallel()
	functions, _ := serverFunctions(t)
	var faults []string
	bounded := map[string]bool{}
	for _, bound := range transactionBounds {
		bounded[bound.source] = true
		source, ok := transactionSources[bound.source]
		switch {
		case !ok || source.watched == "":
			faults = append(faults, fmt.Sprintf("%s names %s, which is no source of transactionSources that R3 covers", bound.what, bound.source))
		case bound.text == "":
			faults = append(faults, fmt.Sprintf("%s (%s) has no bound of 5 s or less on a whole transaction: %s", bound.what, bound.source, bound.why))
		case !slices.ContainsFunc(functions[bound.function], func(body string) bool { return strings.Contains(body, bound.text) }):
			faults = append(faults, fmt.Sprintf("%s: %s does not hold %q, the bound it names", bound.what, bound.function, bound.text))
		}
	}
	for key, source := range transactionSources {
		if source.watched != "" && !bounded[key] {
			faults = append(faults, fmt.Sprintf("%s (%s) has no entry in transactionBounds", key, source.what))
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		t.Fatalf("%d transactions of the server with no whole-transaction bound of 5 s or less (R2):\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// connectionConstructors names, by the import path of their package, the functions that open a
// connection to Postgres.
var connectionConstructors = map[string][]string{
	"github.com/jackc/pgx/v5/pgxpool": {"New", "NewWithConfig"},
	"github.com/jackc/pgx/v5":         {"Connect", "ConnectConfig"},
	"github.com/jackc/pgx/v5/pgconn":  {"Connect", "ConnectConfig", "ConnectWithOptions"},
}

// fileFunctions answers, for the Go file path of package pkg, the source text of every function,
// and of each whose body calls a function of connectionConstructors, each keyed as
// transactionSources keys it. A call outside any function is keyed by the file.
func fileFunctions(path, pkg string) (map[string]string, map[string]string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, text, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	constructors := map[string][]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, nil, err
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
	all, sources := map[string]string{}, map[string]string{}
	for _, decl := range file.Decls {
		body := string(text[files.Position(decl.Pos()).Offset:files.Position(decl.End()).Offset])
		function, ok := decl.(*ast.FuncDecl)
		if !ok {
			if len(constructors) > 0 && opens(decl) {
				sources[pkg+"."+filepath.Base(path)] = body
			}
			continue
		}
		key := pkg + "." + functionName(function)
		all[key] = body
		if len(constructors) > 0 && opens(function) {
			sources[key] = body
		}
	}
	return all, sources, nil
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
