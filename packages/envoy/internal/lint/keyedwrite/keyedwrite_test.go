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
		want = append(want,
			at(103, "api.server.putNote, a bare write: update notes set body = $2 where id = $1"),
			at(107, "api.server.patchNote, a bare write: update notes set title = $2 where id = $1"),
			at(111, "api.server.deleteNote, a bare write: delete from notes where id = $1"),
			at(135, "api.server.createStoredMessage, a bare write: update issues set updated_at = now() where key = $1"),
			at(149, "api.mentionSender.serve, a bare write: update lanes set served = true"),
			literal(56, "a bare write: insert into reads (id) values ($1)"),
			literal(57, "a bare write: delete from drafts where id = $1"),
			literal(73, "a bare write: delete from pending where id = $1"),
			literal(74, "a bare write: update timers set fired = true"),
			at(60, "api.server.postComment, a bare write: update rooms set seen = true"),
			at(62, "api.server.postComment, a bare write: select embeddings_enqueue($1, $2, $3)"),
			at(63, "api.server.postComment, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read, so cannot tell from a write"),
			at(64, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.CopyFrom, which writes outside a transaction"),
			at(65, "api.server.postComment, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatch, which writes outside a transaction"),
			at(68, "api.server.postComment, a transaction on github.com/jackc/pgx/v5/pgxpool.Pool, which the commit step never joins"),
			at(75, "api.server.postComment, a bare write: update conns set used = true"),
			at(76, "api.server.postComment, a bare write: update dials set used = true"),
			at(99, "api.server.reset, a bare write: truncate notes"),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:15: keyedwrite: a keyed route's handler reaches, in api.server.postSelection, a bare write: update selection_guard set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:33: keyedwrite: a keyed route's handler reaches, in api.carrierWrite, a bare write: update carrier_callback set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:45: keyedwrite: a keyed route's handler reaches, in api.server.postCarrierCalls, a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Exec whose SQL the rule cannot read", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:53: keyedwrite: a keyed route's handler reaches, in api.carrierTuple, a bare statement for api.server.tupleStatement whose SQL the rule cannot read", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:73: keyedwrite: a keyed route's handler reaches, in api.server.selfNamed, a bare write: update self_named set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:77: keyedwrite: a keyed route's handler reaches, in api.server.selfHeld, a bare write: update self_held set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/method_selections.go:93: keyedwrite: a keyed route's handler reaches, in api.genericStatement, a bare write: update generic_statement set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/raw_leases.go:14: keyedwrite: a keyed route's handler reaches, in api.server.postRawLease, a bare write: update raw_lease set written = true", root),
			fmt.Sprintf("%s: internal/dispatch/api/raw_leases.go:15: keyedwrite: a keyed route's handler reaches, in api.server.postRawLease, a transaction on github.com/sjawhar/envoy/internal/dispatch/store.RawLeasePool, which the commit step never joins", root),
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
func TestASelectOfAWritingSQLFunctionIsAWrite(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"select embeddings_enqueue($1, $2, $3)",
		"select user_threads_record($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		"with logged as (select delivery_change_log($1, null, null, null, null, null)) select 1 from logged",
		"select public.search_word_counts_add($1, $2, $3)",
	} {
		if !keyedwrite.Writes(statement) {
			t.Errorf("the rule does not read %q, a select of a SQL function that writes, as a write", statement)
		}
	}
	if statement := "select search_text($1), title_lexemes($2), public.search_word_counts_hold($3, $4, $5, $6, $7)"; keyedwrite.Writes(statement) {
		t.Errorf("the rule reads %q, a select of SQL functions that write nothing, as a write", statement)
	}
}
