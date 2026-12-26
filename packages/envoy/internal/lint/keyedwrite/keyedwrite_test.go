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
		recovered := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/recovery.go:%d: keyedwrite: a keyed route's handler reaches, in %s", root, line, message)
		}
		typed := func(line int, message string) string {
			return fmt.Sprintf("%s: internal/dispatch/api/typed.go:%d: keyedwrite: a keyed route's handler reaches, in api.server.typedNotes, %s", root, line, message)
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
			typed(26, "a bare write: update notes set typed = true where id = $1"),
			typed(27, "a bare write: update notes set typed = true where id = $1"),
			typed(28, "a bare write: update notes set typed = true where id = $1"),
			typed(29, "a bare write: update notes set typed = true where id = $1"),
			typed(30, "a bare write: update notes set typed = true where id = $1"),
			typed(31, "a bare github.com/sjawhar/envoy/internal/dispatch/store.Pool.ExecStatement whose SQL the rule cannot read, so cannot tell from a write"),
			typed(32, "a bare write: update notes set typed = true where id = $1"),
			typed(33, "a bare write: update notes set typed = true where id = $1"),
			fmt.Sprintf("%s: internal/dispatch/api/typed.go:47: keyedwrite: a keyed route's handler reaches, in api.placeTyped, a bare write: update notes set typed = true where id = $1", root),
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
