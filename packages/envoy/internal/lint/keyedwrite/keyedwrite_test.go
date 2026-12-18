package keyedwrite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// In two roots that hold api, a main package and a test package: from the handlers of the keyed
// routes (a POST, a test hook's POST, a PATCH, a PUT and a DELETE of rows /api/v2 binds, a POST of
// a row /api/v2 alone serves), each bare write on the shared pool or on another pool or connection
// (pgxpool's Pool and Conn, pgx's Conn) is reported where it is made: in the handler, in a
// function literal handed to a Go method of an errgroup or of a duty.Work other than the server's
// detached one, to a go statement, to a deferred call or to time.AfterFunc, through the caller
// that names the SQL of a function that takes it as a parameter, a select of a SQL function that
// writes, an unreadable statement, a CopyFrom, a SendBatch and a transaction begun on another
// pool; the plant, in createStoredMessage, is reported. A function a main package stores in a
// variable a handler calls through is reported by the main package's pass alone, at its // want
// row. What the rule leaves is not: a stop, an allowed write, the server's detached work, reads,
// a select of SQL functions that write nothing, the shared pool's transaction, a read-only one,
// the routes that are no keyed route (a GET, a PUT of /api/v1, a DELETE of the INFRA-979 tree, a
// test hook's PUT and DELETE), and a store a test file makes. Nor is the row write of
// specresults.Insert, which its one caller hands a transaction and which the test package's root
// also resolves to the QueryRow of horizontest's dialed connection, a stop that names the
// interface method it implements. The censuses' entries this tree does not hold are left out:
// TestAStaleEntryOfACensusIsReported holds them.
func TestEachBareWriteAKeyedHandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range []string{"cmd/tool", "internal/dispatch/apitest [internal/dispatch/apitest.test]"} {
		at := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/server.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		literal := func(line int, message string) string {
			return at(line, fmt.Sprintf("the function literal at internal/dispatch/api/server.go:%d in api.server.postComment, %s", line, message))
		}
		want = append(want,
			at(108, "api.server.putNote, a bare write: update notes set body = $2 where id = $1"),
			at(112, "api.server.patchNote, a bare write: update notes set title = $2 where id = $1"),
			at(116, "api.server.deleteNote, a bare write: delete from notes where id = $1"),
			at(140, "api.server.createStoredMessage, a bare write: update issues set updated_at = now() where key = $1"),
			at(154, "api.mentionSender.serve, a bare write: update lanes set served = true"),
			literal(61, "a bare write: insert into reads (id) values ($1)"),
			literal(62, "a bare write: delete from drafts where id = $1"),
			literal(78, "a bare write: delete from pending where id = $1"),
			literal(79, "a bare write: update timers set fired = true"),
			at(65, "api.server.postComment, a bare write: update rooms set seen = true"),
			at(67, "api.server.postComment, a bare write: select embeddings_enqueue($1, $2, $3)"),
			at(68, "api.server.postComment, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read, so cannot tell from a write"),
			at(69, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
			at(70, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
			at(73, "api.server.postComment, a transaction on github.com/jackc/pgx/v5/pgxpool.Pool, which the commit step never joins"),
			at(80, "api.server.postComment, a bare write: update conns set used = true"),
			at(81, "api.server.postComment, a bare write: update dials set used = true"),
			at(104, "api.server.reset, a bare write: truncate notes"),
		)
	}
	slices.Sort(want)
	got := linttest.Reported(t, analysistest.TestData(), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool", "github.com/sjawhar/envoy/internal/dispatch/apitest")
	linttest.Expect(t, slices.DeleteFunc(got, censusLine), want...)
}

// censusLine is whether line reports a census entry the rule no longer sees as it says.
func censusLine(line string) bool {
	return strings.Contains(line, "a census of keyedwrite names") || strings.Contains(line, "(keyedwrite.")
}

// From the keyed handlers of a root that holds api, a statement sent through an interface that
// may hold a pool is reported where a keyed path hands it the pool or a value the rule cannot
// place: the pool itself (loadMessage), the pool through a parameter of a caller (relay), a local,
// a parameter its function assigns, a struct that embeds the pool, a passed site (a function
// stored where the rule cannot follow it), and a function handed in a variable or instantiated to
// a call that runs it on the pool. SQL named for a parameter is read at the caller that names it,
// and through a caller that hands its own on; SQL a function assigns is unreadable where it is
// sent. A transaction, a struct that embeds one, a function handed to a call that runs it on its
// transaction, the owner locks a variable hands on to a call through a parameter on a
// transaction, an interface that has a Commit, a read and a batch are not. The censuses' entries
// this tree holds (loadMessage, writeNearCopyCheck, lockInboxReadOwners, writeMarksIn) are seen as
// they say; the other entries, gone here, are left out.
func TestAStatementSentThroughAnInterfaceIsJudgedOnEachKeyedPath(t *testing.T) {
	t.Parallel()
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "interfaces"), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	got = slices.DeleteFunc(got, func(line string) bool { return strings.Contains(line, "which a census of keyedwrite names") })
	at := func(file string, line int, message string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/api/%s:%d: keyedwrite: a keyed route's handler reaches, in %s", file, line, message)
	}
	want := []string{
		at("messages.go", 9, "api.server.loadMessage, a bare write: update messages set read_at = now() where id = $1"),
		at("shapes.go", 22, "api.server.postShapes, a bare write: update named set n = 1"),
		at("shapes.go", 25, "api.server.postShapes, a bare write: delete from forwarded"),
		at("shapes.go", 41, "api.record, a bare write: insert into relayed (id) values ($1)"),
		at("shapes.go", 47, "api.server.localReceiver, a bare write: delete from locals where id = $1"),
		at("shapes.go", 53, "api.reassigning, a bare write: update reassigned set n = n + 1"),
		at("shapes.go", 64, "api.writeWrapped, a bare write: update wrapped set n = 1"),
		at("shapes.go", 80, "api.rewrites, a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Exec whose SQL the rule cannot read"),
		at("shapes.go", 90, "api.lockAll, a bare write: update locks set n = n + 1"),
		at("shapes.go", 109, "api.lockViaVariable, a bare write: update rows set locked = false"),
		at("shapes.go", 113, "api.lockGeneric, a bare write: update generic set n = 1"),
	}
	slices.Sort(want)
	linttest.Expect(t, got, want...)
}

// The stale entries of the rule's censuses: writeComment renamed (the plant), persistSuggestions
// and mentionSender.serve, the shared pool's begin and horizontest's dialed QueryRow gone are
// reported at their package's clause; a function of keyedwrite.Reached no keyed handler reaches,
// one of ReadsThroughAPool that reads through no pool statement, one of ReadsThroughAnInterface
// and SentOnThePool that sends nothing through an interface, one of SentInATransaction a keyed
// path hands the pool, one of GoroutineWork that starts nothing, one of ReadThroughCallers whose
// SQL is no longer its callers', a caller of HandedInAVariable that hands its callee a function in
// place, and a function of CalledThroughAParameter the named function no longer calls are
// reported at their declarations; and a route declaration whose method, pattern, handler,
// test-hook mark, versions or INFRA-979 mark the route reader cannot read is reported at that
// field's value.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	api := func(line int, message string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/api/api.go:%d: keyedwrite: %s", line, message)
	}
	want := []string{
		api(54, "the route reader cannot read the Method of a route of package api"),
		api(56, "the route reader cannot read the Pattern of a route of package api"),
		api(58, "the route reader cannot read the Handler of a route of package api"),
		api(60, "the route reader cannot read the TestHook of a route of package api"),
		api(63, "the route reader cannot read the Versions of a route of package api"),
		api(67, "the route reader cannot read the OfINFRA979 of a route of package api"),
		api(8, "the rule finds no function api.mentionSender.serve, which a census of keyedwrite names"),
		api(8, "the rule finds no function api.server.persistSuggestions, which a census of keyedwrite names"),
		api(8, "the rule finds no function api.server.writeComment, which a census of keyedwrite names"),
		api(105, "the rule does not follow a keyed handler to api.server.deliverResolvedCommentMention (keyedwrite.Reached)"),
		api(113, "the rule sees no bare pool statement in api.server.messageDeliveryRoute (keyedwrite.ReadsThroughAPool)"),
		api(115, "the rule does not follow a keyed handler into the function api.server.resolveBroadcastSessions runs on a goroutine of its own (keyedwrite.GoroutineWork)"),
		api(117, "the rule sees no statement api.server.loadMessage sends through an interface that may hold a pool (keyedwrite.ReadsThroughAnInterface)"),
		api(117, "the rule finds no keyed path that hands the pool to each statement api.server.loadMessage sends through an interface (keyedwrite.SentOnThePool)"),
		api(119, "the rule finds a keyed path that hands a statement api.server.writeNearCopyCheck sends through an interface a pool or a value it cannot place"),
		api(123, "the rule does not take server.writeMarksIn as handing lockMarkThreads the function LockOwners through a variable (keyedwrite.HandedInAVariable)"),
		api(123, "the rule does not take server.writeMarksIn as handing lockMarkThreads the function LockOwnersShared through a variable (keyedwrite.HandedInAVariable)"),
		"cmd/tool: internal/dispatch/docs/docs.go:13: keyedwrite: the rule does not read the SQL of docs.Service.documentRooms through its callers (keyedwrite.ReadThroughCallers)",
		"cmd/tool: internal/dispatch/horizontest/horizontest.go:3: keyedwrite: the rule finds no function horizontest.dialed.QueryRow, which a census of keyedwrite names",
		"cmd/tool: internal/dispatch/store/pool.go:2: keyedwrite: the rule finds no function store.Pool.begin, which a census of keyedwrite names",
		"cmd/tool: internal/dispatch/store/pool.go:45: keyedwrite: the rule finds no reached call of store.LockOwnersShared in api.lockInboxReadOwners, which calls it through its parameter (keyedwrite.CalledThroughAParameter)",
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool"), want...)
}

// A stop that names the interface method it implements is stale where no call of that method
// resolves to it: horizontest's dialed QueryRow returns no pgx.Row, so the call of
// specresults.RowQueryer.QueryRow in specresults.Insert resolves to it no longer, and the entry is
// reported at the method's declaration. The api of this testdata declares none of the functions
// the other censuses name, each of which is reported gone at api's clause; the row of this test is
// horizontest's.
func TestAStopThatNoLongerImplementsItsInterfaceIsReported(t *testing.T) {
	t.Parallel()
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unimplemented"), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	got = slices.DeleteFunc(got, func(line string) bool { return !strings.Contains(line, "internal/dispatch/horizontest/") })
	linttest.Expect(t, got,
		"cmd/tool: internal/dispatch/horizontest/horizontest.go:16: keyedwrite: keyedwrite.Stops stops at horizontest.dialed.QueryRow as an implementation of specresults.RowQueryer.QueryRow, and no call of that method in the program resolves to it",
	)
}

// The SQL functions the migrations define to write make a select of them a write, and a select of
// SQL functions that write nothing is none.
func TestASelectOfAWritingSQLFunctionIsAWrite(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"select embeddings_enqueue($1, $2, $3)",
		"select user_threads_record($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		"with logged as (select delivery_change_log($1, null, null, null, null, null)) select 1 from logged",
	} {
		if !keyedwrite.Writes(statement) {
			t.Errorf("the rule does not read %q, a select of a SQL function that writes, as a write", statement)
		}
	}
	if statement := "select search_text($1), title_lexemes($2)"; keyedwrite.Writes(statement) {
		t.Errorf("the rule reads %q, a select of SQL functions that write nothing, as a write", statement)
	}
}

// Each function the censuses name is in a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than in no root at all.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	entries := slices.Concat(keyedwrite.Reached, keyedwrite.ReadsThroughAPool, keyedwrite.ReadsThroughAnInterface,
		keyedwrite.SentOnThePool, keyedwrite.SentInATransaction, keyedwrite.ReadThroughCallers, keyedwrite.GoroutineWork)
	for _, exception := range slices.Concat(keyedwrite.Stops, keyedwrite.Allowed) {
		entries = append(entries, exception.Function)
		if exception.Implements != (keyedwrite.Function{}) {
			entries = append(entries, exception.Implements)
		}
	}
	for _, call := range keyedwrite.CalledThroughAParameter {
		entries = append(entries, call.Function, call.Through)
	}
	for _, hand := range keyedwrite.HandedInAVariable {
		entries = append(entries, hand.Caller, hand.Callee)
		entries = append(entries, hand.Handed...)
	}
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(entry.File))); err != nil {
			t.Errorf("%s names %s, which is no file of the module: %v", entry.Name, entry.File, err)
		}
	}
}
