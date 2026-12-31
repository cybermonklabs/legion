//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func requireHeapAtMost(t testing.TB, reads apitest.RequestReads, what, relation string, limit int) {
	t.Helper()
	for _, plan := range reads.Plans() {
		if read := plan.Reads.Heap(relation); read > limit {
			t.Errorf("%s read %d heap rows of %s on its %s, more than its page of %d", what, read, relation, plan.Name, limit)
		}
	}
}

func heapFigures(reads apitest.RequestReads, relations ...string) string {
	var plans []string
	for _, plan := range reads.Plans() {
		var figures []string
		for _, relation := range relations {
			figures = append(figures, fmt.Sprintf("%d of %s", plan.Reads.Heap(relation), relation))
		}
		plans = append(plans, plan.Name+": "+strings.Join(figures, ", "))
	}
	return "heap rows read, " + strings.Join(plans, "; ")
}

// TestTheRowsReadMeasureCountsRowsAFilterDiscarded holds the measure to the rows a scan read, not
// the rows it answered, on two plans whose answer and reads differ: a lookup of an issue mark no
// row matches, written so its scan reads person-0's 10,000 issue marks and its filter discards
// every one, read through the recorder and the measure as a page's statements are, which counts
// every row the scan read and so fails a page's bound; and a nested loop whose inner Index Only
// Scan runs 10 loops over rows written after the corpus's vacuum, each of which it fetches from
// the heap, whose fetches EXPLAIN prints as one total and the measure counts once, the 10 rows the
// loops answered, not times the loops.
func TestTheRowsReadMeasureCountsRowsAFilterDiscarded(t *testing.T) {
	t.Parallel()
	database, corpus := apitest.ListPagesTemplate.Open(t)
	ctx := context.Background()
	person := corpus.People[0]

	t.Run("a lookup whose filter discards every row it read", func(t *testing.T) {
		sent := &storetest.SentStatements{}
		recorded := storetest.SentStore(t, database, sent)
		const lookup = `select issue_key from user_issue_state where login = $1 and seq < $2`
		rows, err := recorded.Pool.Query(ctx, lookup, person.Login, int64(0))
		if err != nil {
			t.Fatalf("run the lookup: %v", err)
		}
		answered := 0
		for rows.Next() {
			answered++
		}
		rows.Close()
		if err := rows.Err(); err != nil || answered != 0 {
			t.Fatalf("the lookup answered %d rows (%v), want none: it names a mark no row has", answered, err)
		}
		var statements []storetest.SentStatement
		for _, statement := range sent.Statements() {
			if statement.SQL == lookup {
				statements = append(statements, statement)
			}
		}
		if len(statements) != 1 {
			t.Fatalf("the recorder holds %d runs of the lookup, want 1", len(statements))
		}
		reads := apitest.MeasureRequest(t, database, statements)
		reads.Log(t, "the lookup of a mark no row has")
		var tableRows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from user_issue_state`).Scan(&tableRows); err != nil {
			t.Fatalf("count the issue marks: %v", err)
		}
		for _, plan := range reads.Plans() {
			read := plan.Reads["user_issue_state"]
			if read == nil {
				t.Fatalf("the %s read no row of user_issue_state (%s)", plan.Name, reads)
			}
			want := len(person.IssueMarks)
			if read.SeqScan {
				want = tableRows
			}
			if got := plan.Reads.Heap("user_issue_state"); got != want {
				t.Errorf("the %s counts %d heap rows of user_issue_state, want the %d its scan read and discarded (%s)", plan.Name, got, want, reads)
			}
		}
		explaintest.RequireControlFails(t, "the lookup of a mark no row has", "the control",
			"a scan that read person-0's 10,000 marks from one that read none", json.RawMessage(`{}`), func(tb testing.TB) {
				requireHeapAtMost(tb, reads, "the lookup", "user_issue_state", 50)
			})
	})

	t.Run("each command of one text", func(t *testing.T) {
		sent := &storetest.SentStatements{}
		recorded := storetest.SentStore(t, database, sent)
		text := `select 'one;two' /* three;four */ where ';' <> ''; -- five;six
			select issue_key from user_issue_state where login = '` + person.Login + `' and seq < 0::bigint;`
		if _, err := recorded.Pool.Exec(ctx, text); err != nil {
			t.Fatalf("run a text of two commands: %v", err)
		}
		var statements []storetest.SentStatement
		for _, statement := range sent.Statements() {
			if statement.SQL == text {
				statements = append(statements, statement)
			}
		}
		if len(statements) != 1 {
			t.Fatalf("the recorder holds %d runs of the text, want 1", len(statements))
		}
		reads := apitest.MeasureRequest(t, database, statements)
		if len(reads.Statements) != 2 || reads.Statements[0].Skipped != "" || reads.Statements[1].Skipped != "" {
			t.Fatalf("the measure holds %+v, want the text's two commands, both measured", reads.Statements)
		}
		for _, plan := range reads.Plans() {
			if got := plan.Reads.Heap("user_issue_state"); got < len(person.IssueMarks) {
				t.Errorf("the %s counts %d heap rows of user_issue_state, want the %d or more that the text's second command read", plan.Name, got, len(person.IssueMarks))
			}
		}
	})

	t.Run("an index-only scan's heap fetches over ten loops", func(t *testing.T) {
		const reader = "control-reader"
		sessions := []string{}
		for _, session := range corpus.Sessions[:10] {
			sessions = append(sessions, session.SessionID)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into user_agent_pin (login, session_id, pinned_at)
			select $1::text, session, now() from unnest($2::text[]) session
		`, reader, sessions); err != nil {
			t.Fatalf("write ten pins after the corpus's vacuum: %v", err)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, `
			select p.session_id from unnest($1::text[]) s(id)
			cross join lateral (
				select session_id from user_agent_pin where login = $2 and session_id = s.id limit 1
			) p
		`, []string{
			"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local enable_seqscan = off",
			"set local enable_bitmapscan = off", "set local enable_indexscan = off",
		}, sessions, reader)
		t.Logf("the nested loop's plan:\n%s", explaintest.Outline(t, plan))
		var inner *explaintest.Node
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Type == "Index Only Scan" && node.Relation == "user_agent_pin" {
				inner = &node
			}
		}
		if inner == nil || inner.Loops != 10 || inner.HeapFetches == 0 {
			t.Fatalf("the plan holds no Index Only Scan of user_agent_pin run 10 times with heap fetches (%+v):\n%s", inner, explaintest.Outline(t, plan))
		}
		reads := apitest.PlanReads{}
		apitest.CountReads(t, plan, reads)
		returned := int(math.Round(inner.Rows * inner.Loops))
		got := reads.Heap("user_agent_pin")
		t.Logf("the inner scan ran %v loops, answered %d rows and fetched %v from the heap: the measure counts %d heap rows", inner.Loops, returned, inner.HeapFetches, got)
		if got != returned || got != int(inner.HeapFetches) || returned != len(sessions) {
			t.Fatalf("the measure counts %d heap rows of user_agent_pin, want the %v heap fetches EXPLAIN printed, once: the %d rows the 10 loops answered", got, inner.HeapFetches, returned)
		}
		if timesLoops := int(inner.HeapFetches * inner.Loops); timesLoops == got {
			t.Fatalf("the heap fetches times the loops (%d) is the count itself, so the control cannot tell the two apart", timesLoops)
		}
	})
}
