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

// If this test fails because it is brittle, delete it.
func TestEachBareWriteAKeyedHandlerReachesIsReported(t *testing.T) {
	t.Setenv("GODEBUG", os.Getenv("GODEBUG")+",embedfollowsymlinks=1")
	var want []string
	for _, root := range []string{"cmd/tool", "internal/dispatch/apitest [internal/dispatch/apitest.test]"} {
		at := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/server.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		literal := func(line int, message string) string {
			return at(line, fmt.Sprintf("the function literal at internal/dispatch/api/server.go:%d in api.server.postComment, %s", line, message))
		}
		query := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:%d: keyedwrite: a keyed route's handler reaches, in api.runComputedQueries, %s", root, line, message)
		}
		batch := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:%d: keyedwrite: a keyed route's handler reaches, in api.server.batchQueries, %s", root, line, message)
		}
		option := func(line int, function string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:%d: keyedwrite: a keyed route's handler reaches, in api.%s, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write", root, line, function)
		}
		statement := func(line int, function, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:%d: keyedwrite: a keyed route's handler reaches, in api.%s, %s", root, line, function, message)
		}
		unread := func(line int, function, what string) string {
			return statement(line, function, "a bare github.com/sjawhar/envoy/internal/dispatch/"+what+" whose SQL the rule cannot read, so cannot tell from a write")
		}
		partial := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/partial_queries.go:%d: keyedwrite: a keyed route's handler reaches, in api.server.partialQueries, %s", root, line, message)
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
			at(170, "api.mentionSender.sendBatches, a bare write: delete from lanes where served = true"),
			at(173, "api.mentionSender.sendBatches, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			at(176, "api.mentionSender.sendBatches, github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			query(30, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(31, "a bare write:"),
			query(33, "a bare write:"),
			query(35, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(38, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(40, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(42, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(44, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(45, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(47, "a bare write:"),
			query(49, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(50, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(51, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(52, "a bare write:"),
			query(53, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(54, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(55, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(56, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(57, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(60, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(61, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(62, "a bare write:"),
			query(63, "a bare write:"),
			query(64, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(65, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			query(67, "a bare github.com/sjawhar/envoy/internal/dispatch/api.queryer.Query whose SQL the rule cannot read, so cannot tell from a write"),
			batch(330, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip whose SQL the rule cannot read, so cannot tell from a write"),
			batch(333, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(336, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(340, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(344, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(353, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(356, "github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip of a batch whose SQL the rule cannot read, so cannot tell from a write"),
			batch(373, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip whose SQL the rule cannot read, so cannot tell from a write"),
			batch(376, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip whose SQL the rule cannot read, so cannot tell from a write"),
			batch(379, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip whose SQL the rule cannot read, so cannot tell from a write"),
			option(410, "queueOptions"),
			option(414, "queueOptions"),
			option(430, "queueDependentOption"),
			option(437, "queueDependentOption"),
			fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:445: keyedwrite: a keyed route's handler reaches, in api.server.oweCIAttesters, a bare write: select check_states_owe_ci_attesters(array['p-1'])", root),
			fmt.Sprintf("%s: internal/dispatch/api/query_builders.go:448: keyedwrite: a keyed route's handler reaches, in api.server.oweCIAttesters, a bare write: select check_states_owe_ci_attesters(array['p-1'])", root),
			fmt.Sprintf("%s: internal/dispatch/api/formatted_queries.go:12: keyedwrite: a keyed route's handler reaches, in api.server.formattedQueries, a bare write: with picked as (select 1) update %%s set seen = true", root),
			statement(456, "server.refillSearch", "a bare write: update search_items_bm25_terms_fill set force = not force"),
			statement(458, "server.refillSearch", "a bare write: update search_items f2 set text = lower(f2.text)"),
			statement(460, "server.refillSearch", "a bare write: update only notes as n set seen = true"),
			statement(462, "server.refillSearch", `a bare write: update "public"."notes_2" set seen = true`),
			statement(464, "server.refillSearch", "a bare write: update set seen = true"),
			unread(474, "server.rewrittenQueries", "store.Pool.Exec"),
			unread(475, "server.rewrittenQueries", "store.Pool.Query"),
			unread(476, "server.rewrittenQueries", "store.Pool.QueryRow"),
			unread(477, "server.rewrittenQueries", "store.Pool.Query"),
			unread(478, "server.rewrittenQueries", "store.Pool.Query"),
			unread(480, "server.rewrittenQueries", "store.Pool.Query"),
			unread(482, "server.rewrittenQueries", "store.Pool.Query"),
			unread(498, "rewriteThrough", "api.queryer.Query"),
			unread(503, "rewriteWith", "store.Pool.Exec"),
			partial(26, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(28, "a bare write: update notes set seen = true where id = $1"),
			partial(30, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(32, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(33, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(39, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(46, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.SendBatchInOneTrip whose SQL the rule cannot read, so cannot tell from a write"),
			partial(48, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(50, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.Query whose SQL the rule cannot read, so cannot tell from a write"),
			partial(52, "a bare write: with incoming as (select 1) update notes set seen = true"),
		)
	}
	slices.Sort(want)
	got := linttest.Reported(t, analysistest.TestData(), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool", "github.com/sjawhar/envoy/internal/dispatch/apitest")
	linttest.Expect(t, slices.DeleteFunc(got, censusLine), want...)

	got = linttest.Reported(t, filepath.Join(analysistest.TestData(), "norewriter"), keyedwrite.Analyzer, linttest.Elsewhere, "github.com/sjawhar/envoy/cmd/tool")
	linttest.Expect(t, slices.DeleteFunc(got, censusLine),
		"cmd/tool: internal/dispatch/api/server.go:41: keyedwrite: a keyed route's handler reaches, in api.queryNotes, a bare write: delete from notes where owner = $1")
}

func censusLine(line string) bool {
	return strings.Contains(line, "a census of keyedwrite names") || strings.Contains(line, "(keyedwrite.")
}

// If this test fails because it is brittle, delete it.
func TestASelectOfAWritingSQLFunctionIsAWrite(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"select backlink_mark_links($1, $2)",
		"select backlink_mark_pending($1, $2)",
		"select comment_list_mark($1, $2, $3)",
		"select comment_list_mark_below($1)",
		"select comment_list_mark_document($1, $2)",
		"select comment_list_mark_scope($1)",
		"select embeddings_enqueue($1, $2, $3)",
		"select meaning_vectors_fill_batch($1)",
		"select meaning_vectors_queue_owner_if_source($1, $2)",
		"select meaning_vectors_repair_owner($1, $2)",
		"select meaning_vectors_sync($1, $2, $3)",
		"select meaning_vectors_sync_owner($1, $2)",
		"select search_coverage_issue_refresh($1)",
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
