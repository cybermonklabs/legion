package keyedwrite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// The rule of the deleted TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks, in two roots
// that hold api, a main package and a test package: from the handlers of the keyed routes (a
// POST, a test hook's POST, a PUT of a row /api/v2 binds, a POST of a row /api/v2 alone serves),
// each bare write on the shared pool or another pool is reported where it is made, in the
// handler, in a function literal handed to a Go method or a go statement, through the caller that
// names the SQL of a function that takes it as a parameter, a select of a SQL function that
// writes, an unreadable statement, a CopyFrom, a SendBatch and a transaction begun on another
// pool; the plant of the deleted rule, in createStoredMessage, is reported. A function a main
// package stores in a variable a handler calls through is reported by the main package's pass
// alone, at its // want row. What the rule leaves is not: a stop, an allowed write, detached work,
// reads, a select of SQL functions that write nothing, the shared pool's transaction, a read-only
// one, the routes that are no keyed route (a GET, a PUT of /api/v1, a DELETE of the INFRA-979
// tree), and a store a test file makes. Nor is the row write of specresults.Insert, which the test
// package's root resolves to the QueryRow of horizontest's dialed connection, a stop that names
// the interface method it implements.
func TestEachBareWriteAKeyedHandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range []string{"cmd/tool", "internal/dispatch/apitest [internal/dispatch/apitest.test]"} {
		at := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/server.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		want = append(want,
			at(101, "api.server.putNote, a bare write: update notes set body = $2 where id = $1"),
			at(117, "api.server.createStoredMessage, a bare write: update issues set updated_at = now() where key = $1"),
			at(59, "the function literal at internal/dispatch/api/server.go:59 in api.server.postComment, a bare write: insert into reads (id) values ($1)"),
			at(60, "the function literal at internal/dispatch/api/server.go:60 in api.server.postComment, a bare write: delete from drafts where id = $1"),
			at(63, "api.server.postComment, a bare write: update rooms set seen = true"),
			at(65, "api.server.postComment, a bare write: select embeddings_enqueue($1, $2, $3)"),
			at(66, "api.server.postComment, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read, so cannot tell from a write"),
			at(67, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
			at(68, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
			at(71, "api.server.postComment, a transaction on github.com/jackc/pgx/v5/pgxpool.Pool, which the commit step never joins"),
			at(97, "api.server.reset, a bare write: truncate notes"),
		)
	}
	expect(t, reported(t, analysistest.TestData(), "github.com/sjawhar/envoy/cmd/tool", "github.com/sjawhar/envoy/internal/dispatch/apitest"), want...)
}

// The rows of the deleted control TestTheKeyedWriteGuardSeesWhatItGuards, and of the stale entries
// of the rule's censuses: writeComment renamed (the control's plant) and persistSuggestions, the
// shared pool's begin and horizontest's dialed QueryRow gone are reported at their package's
// clause; a function of keyedwrite.Reached no keyed handler reaches, one of ReadsThroughAPool
// that reads through no pool statement, one of GoroutineWork that starts nothing, and one of
// ReadThroughCallers whose SQL is no longer its callers' are reported at their declarations; and
// a route declaration whose method the route reader cannot read is reported at the method's
// value.
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "stale"), "github.com/sjawhar/envoy/cmd/tool"),
		"cmd/tool: internal/dispatch/api/api.go:35: keyedwrite: the route reader cannot read the Method of a route of package api",
		"cmd/tool: internal/dispatch/api/api.go:5: keyedwrite: the rule finds no function api.server.persistSuggestions, which a census of keyedwrite names",
		"cmd/tool: internal/dispatch/api/api.go:5: keyedwrite: the rule finds no function api.server.writeComment, which a census of keyedwrite names",
		"cmd/tool: internal/dispatch/api/api.go:62: keyedwrite: the rule does not follow a keyed handler to api.server.deliverResolvedCommentMention (keyedwrite.Reached)",
		"cmd/tool: internal/dispatch/api/api.go:70: keyedwrite: the rule sees no bare pool statement in api.server.messageDeliveryRoute (keyedwrite.ReadsThroughAPool)",
		"cmd/tool: internal/dispatch/api/api.go:72: keyedwrite: the rule does not follow a keyed handler into the function api.server.resolveBroadcastSessions runs on a goroutine of its own (keyedwrite.GoroutineWork)",
		"cmd/tool: internal/dispatch/docs/docs.go:13: keyedwrite: the rule does not read the SQL of docs.Service.documentRooms through its callers (keyedwrite.ReadThroughCallers)",
		"cmd/tool: internal/dispatch/horizontest/horizontest.go:3: keyedwrite: the rule finds no function horizontest.dialed.QueryRow, which a census of keyedwrite names",
		"cmd/tool: internal/dispatch/store/pool.go:2: keyedwrite: the rule finds no function store.Pool.begin, which a census of keyedwrite names",
	)
}

// A stop that names the interface method it implements is stale where no call of that method
// resolves to it: horizontest's dialed QueryRow returns no pgx.Row, so the call of
// specresults.RowQueryer.QueryRow in specresults.Insert resolves to it no longer, and the entry is
// reported at the method's declaration. The api of this testdata declares none of the functions
// the other censuses name, each of which is reported gone at api's clause; the row of this test is
// horizontest's.
func TestAStopThatNoLongerImplementsItsInterfaceIsReported(t *testing.T) {
	t.Parallel()
	got := reported(t, filepath.Join(analysistest.TestData(), "unimplemented"), "github.com/sjawhar/envoy/cmd/tool")
	got = slices.DeleteFunc(got, func(line string) bool { return !strings.Contains(line, "internal/dispatch/horizontest/") })
	expect(t, got,
		"cmd/tool: internal/dispatch/horizontest/horizontest.go:16: keyedwrite: keyedwrite.Stops stops at horizontest.dialed.QueryRow as an implementation of specresults.RowQueryer.QueryRow, and no call of that method in the program resolves to it",
	)
}

// The SQL functions the migrations define to write make a select of them a write, and a select of
// SQL functions that write nothing is none: the statements of the deleted control
// TestTheKeyedWriteGuardSeesWhatItGuards.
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
	entries := slices.Concat(keyedwrite.Reached, keyedwrite.ReadsThroughAPool, keyedwrite.ReadThroughCallers, keyedwrite.GoroutineWork)
	for _, exception := range slices.Concat(keyedwrite.Stops, keyedwrite.Allowed) {
		entries = append(entries, exception.Function)
		if exception.Implements != (keyedwrite.Function{}) {
			entries = append(entries, exception.Implements)
		}
	}
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(entry.File))); err != nil {
			t.Errorf("%s names %s, which is no file of the module: %v", entry.Name, entry.File, err)
		}
	}
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs the analyzer over patterns of dir, holding each // want row of a pass's own files
// as analysistest holds it, and returns each diagnostic a pass reports in a file of another
// package as "<pass>: <file>:<line>: <message>", the pass named by its package's ID and the file
// by its path in the module, each less the module's path, sorted.
func reported(t *testing.T, dir string, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, keyedwrite.Analyzer, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	var got, elsewhere []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		own := map[string]bool{}
		for _, file := range result.Pass.Files {
			own[result.Pass.Fset.File(file.Pos()).Name()] = true
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			if own[at.Filename] {
				continue
			}
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
			elsewhere = append(elsewhere, fmt.Sprintf(":%d:%d: unexpected diagnostic: %s", at.Line, at.Column, diagnostic.Message))
		}
	}
	// analysistest matches a diagnostic to the // want rows of the reporting pass's own files
	// alone, so it takes each of those for unexpected. Anything else it says is a fault.
	for _, complaint := range complaints.complaints {
		if !slices.ContainsFunc(elsewhere, func(suffix string) bool { return strings.HasSuffix(complaint, suffix) }) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	slices.Sort(got)
	return got
}

// expect holds got to want, line by line, each line of want the start of its line of got.
func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	matches := len(got) == len(want)
	for index := range want {
		if !matches {
			break
		}
		matches = strings.HasPrefix(got[index], want[index])
	}
	if !matches {
		t.Errorf("the roots report in other packages' files\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}
