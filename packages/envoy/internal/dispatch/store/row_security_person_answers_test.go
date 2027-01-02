//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestAnAnswerIsReadByTheReadersOfItsProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedPersonAnswerOwners(t, database)
	for _, reply := range []struct{ id, ask, person string }{
		{"7d1c0000-0000-4000-8000-0000000000e1", askOnIssue, "alice"},
		{"7d1c0000-0000-4000-8000-0000000000e2", askElsewhere, "bob"},
	} {
		facts.ExecItems(t, database.Pool, insertReply, reply.id, reply.ask, `{"kind":"user","id":"`+reply.person+`"}`)
	}
	const held = `select coalesce(string_agg(login || ' ' || project_key, ', ' order by login, project_key), '') from person_answers`
	contentWant(t, database, held, "alice PANS, bob PELSE")
	requireRead := func(what string, viewer Viewer, want string) {
		t.Helper()
		readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
			var got string
			if err := tx.QueryRow(t.Context(), held).Scan(&got); err != nil || got != want {
				t.Errorf("%s reads %q (%v), want %q", what, got, err, want)
			}
		})
	}
	requireRead("a full member while every project is public", Viewer{Person: "carol", Open: true}, "alice PANS, bob PELSE")
	changeRow(t, database, `update projects set visibility = 'private' where key = 'PELSE'`)
	requireRead("a full member who sees every project", Viewer{Person: "carol", Sees: []string{"PANS", "PELSE"}, Open: true}, "alice PANS, bob PELSE")
	requireRead("a person outside the private project", Viewer{Person: "alice", Sees: []string{"PANS"}, Open: true}, "alice PANS")
	requireRead("a limited member of the private project", Viewer{Person: "bob", Sees: []string{"PELSE"}}, "bob PELSE")
	requireRead("an agent of no person", Viewer{Session: "conversation", Sees: []string{"PELSE"}}, "bob PELSE")
	requireRead("nobody", Viewer{}, "")

	readAsTextSearcher(t, database, Viewer{Person: "alice", Sees: []string{"PANS"}, Open: true}, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `select set_config('enable_seqscan', 'off', true), set_config('enable_bitmapscan', 'off', true)`); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(t.Context(), `explain (costs off) select count(*) from person_answers where login = 'alice'`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if plan := strings.Join(lines, "\n"); !strings.Contains(plan, "Index Only Scan using person_answers_page on person_answers") {
			t.Errorf("the count of a person's answers does not read person_answers_page alone:\n%s", plan)
		}
	})
}
