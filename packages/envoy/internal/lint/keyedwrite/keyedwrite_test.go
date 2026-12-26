package keyedwrite_test

import (
	"fmt"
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
		ownerAt := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/owner_reads.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		ownerLiteral := func(line int, message string) string {
			return ownerAt(line, fmt.Sprintf("the function literal at internal/dispatch/api/owner_reads.go:%d in api.server.ownerOperations, %s", line-1, message))
		}
		expressionAt := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/sql_expressions.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		capturedAt := func(line, literal int, function, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/captured_receivers.go:%d: keyedwrite: a keyed route's handler reaches, in the function literal at internal/dispatch/api/captured_receivers.go:%d in api.%s, %s", root, line, literal, function, message)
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
			ownerLiteral(18, "a bare write: update issues set title = $1"),
			ownerLiteral(21, "a bare write: select embeddings_enqueue($1, $2, $3)"),
			ownerLiteral(24, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			ownerLiteral(27, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Queryer.QueryRow whose SQL the rule cannot read, so cannot tell from a write"),
			ownerAt(30, "api.server.ownerOperations, a bare write: delete from issues where key = $1"),
			ownerAt(31, "api.server.ownerOperations, a bare statement for store.OwnerQuery whose SQL the rule cannot read, so cannot tell from a write"),
			ownerAt(33, "api.server.ownerOperations, a bare write: update issues set title = $1 returning key"),
			ownerAt(34, "api.server.ownerOperations, a bare statement for store.OwnerQueryRow whose SQL the rule cannot read, so cannot tell from a write"),
			ownerAt(35, "api.server.ownerOperations, github.com/jackc/pgx/v5/pgxpool.Pool.SendBatch, which writes outside a transaction"),
			expressionAt(66, "api.server.closedBranchWrite, a bare write: with changed as (delete from notes returning id) select id from changed"),
			expressionAt(71, "api.server.closedFunctionWrite, a bare write: select embeddings_enqueue($1, $2, $3)"),
			expressionAt(79, "api.server.unknownBranchSQL, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			expressionAt(84, "api.server.unknownConcatenatedSQL, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			expressionAt(90, "api.server.addressedSQL, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			expressionAt(101, "api.server.shadowedSQL, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			expressionAt(123, "the function literal at internal/dispatch/api/sql_expressions.go:122 in api.server.unknownTableRead, a bare github.com/sjawhar/envoy/internal/dispatch/store.Queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			expressionAt(144, "api.server.tupleWriteControls, a bare write: delete from notes"),
			expressionAt(149, "api.server.tupleWriteControls, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			capturedAt(23, 22, "capturedPoolWrite", "a bare write: with changed as (update notes set seen = true returning id) select id from changed"),
			capturedAt(30, 29, "reassignedCapture", "a bare write: update notes set seen = true"),
			capturedAt(37, 36, "addressedCapture", "a bare write: delete from notes"),
			capturedAt(59, 58, "storedCapture", "a bare write: update notes set seen = true"),
		)
		want = append(want, callModelLines(root)...)
	}
	slices.Sort(want)
	got := linttest.Reported(t, analysistest.TestData(), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool", "github.com/sjawhar/envoy/internal/dispatch/apitest")
	linttest.Expect(t, slices.DeleteFunc(got, censusLine), want...)
}

func censusLine(line string) bool {
	return strings.Contains(line, "a census of keyedwrite names") || strings.Contains(line, "(keyedwrite.")
}

// If this test fails because it is brittle, delete it.
func TestASelectOfAWritingSQLFunctionIsAWrite(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"select embeddings_enqueue($1, $2, $3)",
		"select check_states_owe_ci_attesters($1)",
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

func callModelLines(root string) []string {
	at := func(line int, function, message string) string {
		return fmt.Sprintf("%s: internal/dispatch/api/call_model.go:%d: keyedwrite: a keyed route's handler reaches, in %s, %s", root, line, function, message)
	}
	literal := func(line, declared int, message string) string {
		return at(line, fmt.Sprintf("the function literal at internal/dispatch/api/call_model.go:%d in api.server.callModel", declared), message)
	}
	return []string{
		literal(23, 22, "a bare write: update notes set owner = 'changed'"),
		literal(26, 25, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
		literal(30, 28, "a bare write: update notes set replaced = true"),
		at(34, "api.server.callModel", "a bare write: delete from notes"),
		at(35, "api.server.callModel", "a bare statement for api.capturedStatement whose SQL the rule cannot read, so cannot tell from a write"),
		at(38, "api.server.callModel", "a bare write: insert into notes (id) values (1)"),
		at(39, "api.server.callModel", "a bare statement for api.ownerStatement whose SQL the rule cannot read, so cannot tell from a write"),
		literal(44, 43, "a bare write: truncate notes"),
		at(47, "api.server.callModel", "a bare write: delete from notes"),
		at(48, "api.server.callModel", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
		at(49, "api.server.callModel", "a bare write: update notes set built = true ; select id from notes"),
		literal(53, 52, "a bare write: update notes set ordinary = true"),
		at(55, "api.server.callModel", "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
		literal(62, 61, "a bare write: delete from notes where ( )"),
		at(73, "the function literal at internal/dispatch/api/call_model.go:73 in api.replacedCapture", "a bare write: update notes set captured = true"),
		fmt.Sprintf("%s: internal/dispatch/store/owner_rules.go:38: keyedwrite: a keyed route's handler reaches, in store.WriteAsOwner, a bare write: update notes set concrete = true", root),
		fmt.Sprintf("%s: internal/dispatch/store/request_pool.go:10: keyedwrite: a keyed route's handler reaches, in store.beginOn, a transaction on github.com/jackc/pgx/v5/pgxpool.Pool, which the commit step never joins", root),
		fmt.Sprintf("%s: internal/dispatch/store/request_pool.go:14: keyedwrite: a keyed route's handler reaches, in store.Pool.sendViewed, github.com/jackc/pgx/v5/pgxpool.Pool.SendBatch, which writes outside a transaction", root),
	}
}
