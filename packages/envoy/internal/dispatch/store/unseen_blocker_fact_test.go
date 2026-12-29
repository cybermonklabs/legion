package store_test

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheFactOfAnUnseenBlockerIsTheOneItsOwnerReads(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed the projects", `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	exec("seed the dependent", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'Waits', '{"kind":"user","id":"alice"}', 'V')`)
	names := map[string]string{}
	blocker := func(name, status, parent, closed string) string {
		t.Helper()
		number := len(names) + 1
		key := fmt.Sprintf("PRIV-%d", number)
		names[key] = name
		exec("seed "+name, `insert into issues (key, project_key, number, title, status, closed_at, parent_key, last_seq, created_by, rank)
			values ($1, 'PRIV', $2, $1, $3, case when $3 = 'done' then now() end, nullif($4, ''), 2, '{"kind":"user","id":"alice"}', 'V')`,
			key, number, status, parent)
		if closed != "" {
			exec("record the close of "+name, `insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, 1, 'issue.closed', '{"kind":"user","id":"alice"}', $2::jsonb, false)`, key, closed)
		}
		return key
	}
	closes := map[string]string{"no recorded close": "", "a close with no mark": `{}`}
	for _, disposition := range []string{model.IssueCloseVerified, model.IssueCloseOrdinary, model.IssueCloseCancelled} {
		closes["a close recorded "+disposition] = `{"close":{"disposition":"` + disposition + `"}}`
	}
	for _, status := range model.IssueStatuses {
		for closed, payload := range closes {
			for parent, whose := range map[string]string{"": "", "PUB-1": ", delegated by its dependent"} {
				blocker("a blocker in "+status+" with "+closed+whose, status, parent, payload)
			}
		}
	}
	slot := func(key string, merges any) {
		t.Helper()
		exec("seed a task of "+names[key], `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'spec#build@1', 'build', $2)`, key, merges)
	}
	pull := func(key, state, merge string) int {
		t.Helper()
		number := len(names)
		exec("seed a pull request of "+names[key], `insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha)
			values ('acme/widgets', $1, 'head', 'main', $2, $3, $4)`, number, state, key, merge)
		return number
	}
	undelivered := blocker("a blocker with an undelivered merge", "in_progress", "", "")
	slot(undelivered, true)
	unstamped := blocker("a blocker with an unstamped task", "in_progress", "", "")
	slot(unstamped, nil)
	unbound := blocker("a blocker with an open pull request of no task", "in_progress", "", "")
	pull(unbound, "open", "")
	delivered := blocker("a blocker whose merge is delivered", "in_progress", "", "")
	slot(delivered, true)
	number := pull(delivered, "merged", "merge")
	exec("bind the delivered pull request", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', $1, $2, 'spec#build@1')`, number, delivered)
	exec("record the protected merge", `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, 1, 'pull_request.finalized', '{"kind":"user","id":"alice"}', jsonb_build_object('repository', 'acme/widgets', 'number', $2::int,
			'state', 'merged', 'head', 'head', 'merge', 'merge', 'base', 'main', 'protected', true), false)`, delivered, number)

	request, err := store.OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	outsider := store.WithViewer(t.Context(), store.Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}})
	var seen int
	if err := request.QueryRow(outsider, `select count(*) from issues where project_key = 'PRIV'`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the outsider sees %d blockers, want none: %v", seen, err)
	}
	for _, counted := range []bool{false, true} {
		if counted {
			exec("count planned merges", `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
				language sql immutable parallel safe as $$ select true $$`)
		}
		var want, got map[string]map[string]any
		if err := database.Pool.QueryRow(t.Context(), `select jsonb_object_agg(t.key, `+store.IssueBlockerFact("t", "t_delivery", "'PUB-1'")+`)
			from issues t`+store.IssueBlockerDecisionJoin("t")+` where t.project_key = 'PRIV'`).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if err := request.QueryRow(outsider, `select jsonb_object_agg(l.key, public.dispatch_unseen_blocker_fact(l.key, 'PUB-1'))
			from (select 'PRIV-' || n as key from generate_series(1, $1::int) n) l`, len(names)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		for key, name := range names {
			if want[key] == nil || !maps.Equal(got[key], want[key]) {
				t.Errorf("planned merges counted: %t: the fact of %s is %v as an outsider, and %v as the owner", counted, name, got[key], want[key])
			}
		}
		if !counted {
			continue
		}
		for key, counts := range map[string][3]float64{undelivered: {1, 0, 1}, unstamped: {0, 0, 1}, unbound: {0, 0, 1}, delivered: {1, 1, 0}} {
			if fact := want[key]; fact["integrations"] != counts[0] || fact["qualified"] != counts[1] || fact["owed"] != counts[2] {
				t.Errorf("the owner reads %v of %s, want integrations, qualified and owed %v", fact, names[key], counts)
			}
		}
	}
}

func TestTheUnseenBlockerFactFunctionHoldsTheTextOfTheFact(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select prosrc from pg_proc where oid = 'public.dispatch_unseen_blocker_fact(text,text)'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	unspaced := func(sql string) string { return strings.Join(strings.Fields(sql), "") }
	want := unspaced(`select ` + store.IssueBlockerFact("i", "i_delivery", "dependent") + ` from issues i` + store.IssueBlockerDecisionJoin("i") + ` where i.key = blocker`)
	if got := strings.ReplaceAll(unspaced(body), "public.", ""); got != want {
		t.Errorf("a new migration must give dispatch_unseen_blocker_fact the present text of store.IssueBlockerFact and store.IssueBlockerDecisionJoin:\n got %s\nwant %s", got, want)
	}
}
