package keyedwrite_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// If this test fails because it is brittle, delete it.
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
		recovered := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/recovery.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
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
			recovered(33, "the function literal at internal/dispatch/api/recovery.go:32 in api.server.createReply, a bare write: insert into replies (id) values ($1)"),
			recovered(44, "api.server.storeReply, a bare write: update replies set body = $2 where id = $1"),
			recovered(60, "api.server.storeNote, a bare write: insert into notes (id) values ($1)"),
			recovered(74, "api.server.storePin, a bare write: insert into pins (id) values ($1)"),
			fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:100: keyedwrite: the route reader cannot read the Handler of a route of package api (a Recovery the reader cannot read", root),
		)
	}
	slices.Sort(want)
	got := linttest.Reported(t, analysistest.TestData(), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool", "github.com/sjawhar/envoy/internal/dispatch/apitest")
	linttest.Expect(t, slices.DeleteFunc(got, censusLine), want...)
}

func censusLine(line string) bool {
	return strings.Contains(line, "a census of keyedwrite names") || strings.Contains(line, "(keyedwrite.")
}

// If this test fails because it is brittle, delete it.
func TestARegistryTakeIsJudgedAsEachRowsStatement(t *testing.T) {
	t.Parallel()
	at := func(file string, line int, message string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/%s:%d: keyedwrite: a keyed route's handler reaches, in %s", file, line, message)
	}
	embedded := []string{
		at("api/spec_terms.go", 17, "api.lockSpecTermsWriting, a bare write: insert into planted (id) values (1)"),
		at("api/spec_terms.go", 27, "api.lockLater, a bare write: delete from later where root = $1"),
	}
	reported := func(tree string) []string {
		got := linttest.Reported(t, filepath.Join(analysistest.TestData(), tree), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
		return slices.DeleteFunc(got, censusLine)
	}
	linttest.Expect(t, reported("registry"), embedded...)
	rows := slices.Concat(embedded, []string{
		at("store/advisorystore/advisorystore.go", 58, "advisorystore.Take.Scan, a registry take whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:28 writes: with locked as (select pg_advisory_xact_lock(1)) insert into planted (id) select 1 from locked"),
		at("store/advisorystore/advisorystore.go", 58, "advisorystore.Take.Scan, a registry take whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:29 the rule cannot read"),
	})
	slices.Sort(rows)
	linttest.Expect(t, reported("registryrows"), rows...)
	linttest.Expect(t, reported("carrier"))
	linttest.Expect(t, reported("carrierrows"),
		at("store/advisorystore/advisorystore.go", 47, "advisorystore.Take.Scan, a registry take whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:27 writes: delete from planted where id = $1"))
}

func TestARegistryUnlockIsJudgedAsEveryRowsRelease(t *testing.T) {
	t.Parallel()
	reported := func(tree string) []string {
		got := linttest.Reported(t, filepath.Join(analysistest.TestData(), tree), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
		return slices.DeleteFunc(got, censusLine)
	}
	at := func(line int, message string) string {
		return fmt.Sprintf("cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:%d: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.Try, %s", line, message)
	}
	linttest.Expect(t, reported("unlocks"))
	linttest.Expect(t, reported("unlockrows"),
		"cmd/tool: internal/dispatch/api/routes_table.go:31: keyedwrite: a keyed route's handler reaches, in api.server.unlock, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.QueryRow whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/api/routes_table.go:32: keyedwrite: a keyed route's handler reaches, in api.server.unlock, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.QueryRow whose SQL the rule cannot read",
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:102 writes: delete from shadowed where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:107 writes: delete from shadowed positional where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:19 writes: delete from planted where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:38 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:42 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:44 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:49 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:55 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:57 writes: delete from elided where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:61 writes: delete from aliased where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:65 writes: delete from derived where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:69 writes: delete from promoted where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:76 writes: delete from converted where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:78 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:80 writes: delete from twin where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:82 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:86 writes: delete from generic keyed where id = 1"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:92 the rule cannot read"),
		at(34, "a registry unlock whose row's statement at internal/dispatch/store/advisorystore/advisorystore.go:98 the rule cannot read"))
	linttest.Expect(t, reported("unlockmissing"),
		at(33, "a registry unlock whose rows the rule cannot read, since the registry holds no unlock statement"))
	linttest.Expect(t, reported("unlockargdecoy"),
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:110: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryPassed, a bare statement for advisorystore.sendIn whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:126: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryPair, a bare statement for advisorystore.Pair.Exec whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:46: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryMethodExpr, a bare statement for advisorystore.Unlock.send whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:58: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryPoolDecoy, a bare statement for advisorystore.poolDecoy.send whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:72: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryCallback, a bare statement for advisorystore.send whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:79: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryLookalike, a bare github.com/sjawhar/envoy/internal/dispatch/store/advisorystore.RowQuerier.QueryRow whose SQL the rule cannot read",
		"cmd/tool: internal/dispatch/store/advisorystore/advisorystore.go:90: keyedwrite: a keyed route's handler reaches, in advisorystore.Unlock.TryMethodCallback, a bare statement for advisorystore.send whose SQL the rule cannot read")
	linttest.Expect(t, reported("unlockcarrier"))
	carried := reported("unlockcarrierrows")
	var writing, unread, shifted bool
	for _, diagnostic := range carried {
		writing = writing || strings.Contains(diagnostic, "advisorystore.Unlock.Try, a registry unlock") &&
			strings.Contains(diagnostic, "writes: delete from planted where id = 1")
		unread = unread || strings.Contains(diagnostic, "advisorystore.Unlock.Try, a registry unlock") &&
			strings.Contains(diagnostic, "the rule cannot read")
		shifted = shifted || strings.Contains(diagnostic, "advisorystore.Unlock.TryMethodExpr") &&
			strings.Contains(diagnostic, "api.dialed.QueryRow whose SQL the rule cannot read")
	}
	if len(carried) != 3 || !writing || !unread || !shifted {
		t.Errorf("want the writing and unreadable registry rows and the shifted sender refused, got %q", carried)
	}
}

// If this test fails because it is brittle, delete it.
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
