package deliveryrank

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestTheOrderReadsEachOfItsIssuesOnce(t *testing.T) {
	const projects, perProject, ordered, waiting = 10, 1000, 600, 200
	db := storetest.Open(t)
	seed(t, db, fmt.Sprintf(`
		set local session_replication_role = replica;
		insert into projects (key, name, default_assignee)
		select 'P' || chr(64 + p), 'Project ' || p, 'alice' from generate_series(1, %[1]d) p;
		insert into issues (key, project_key, number, title, created_by, rank, status)
		select 'P' || chr(64 + p) || '-' || n, 'P' || chr(64 + p), n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), 'todo'
		from generate_series(1, %[1]d) p, generate_series(1, %[2]d) n order by md5(p || '-' || n);
		update issues set status = case when number <= %[3]d then 'in_progress' else 'done' end, closed_at = case when number > %[3]d then now() end;
		insert into issue_links (issue_key, kind, target_key)
		select 'PA-' || n, 'blocked_by', 'PA-' || (n + %[4]d) from generate_series(1, %[4]d) n`, projects, perProject, ordered, waiting))
	for _, statement := range []string{"reindex index issues_project_and_key", "analyze issues, issue_links, projects"} {
		if err := testdb.ExecSetupMaintenance(t.Context(), db.Pool, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var primary, project int64
	if err := db.Pool.QueryRow(t.Context(), `
		select pg_relation_size('issues_pkey'), pg_relation_size('issues_project_and_key')`).Scan(&primary, &project); err != nil {
		t.Fatal(err)
	}
	if primary <= project {
		t.Fatalf("the primary key has %d bytes and the index of project and key %d, want the primary key larger, so that the planner prefers the other one", primary, project)
	}
	tx := &explaintest.RecordedTx{Tx: snapshot(t, db)}
	order, err := ReadProjectOrder(t.Context(), tx, "PA")
	if err != nil || order.Unread != nil || len(order.Keys) != ordered {
		t.Fatalf("read the order: %d keys, unread %+v, error %v; want %d keys", len(order.Keys), order.Unread, err, ordered)
	}
	for _, read := range []struct{ name, marker string }{
		{"the issues that wait for the order's", "with recursive"},
		{"the inputs of the ranks", "subjects as"},
	} {
		t.Run(read.name, func(t *testing.T) {
			plan := explaintest.ExplainAfter(t, t.Context(), db.Pool, nil, tx.Holding(t, read.marker), "force_custom_plan", "json")
			byKey, subjects := 0, 0.0
			for _, node := range explaintest.Nodes(t, plan) {
				switch {
				case node.Index == "issues_pkey":
					byKey++
				case strings.HasPrefix(node.Index, "issues_"):
					t.Errorf("%s looks for the order's issues in every project", node)
				}
				if node.CTE == "subjects" {
					subjects += node.Rows * node.Loops
				}
			}
			if whole := explaintest.ScansWithoutIndexCondOf(t, plan, "issues"); len(whole) != 0 {
				t.Errorf("the read goes through every issue: %v", whole)
			}
			if byKey == 0 {
				t.Error("no scan finds an issue by its key")
			}
			if subjects > 3*ordered {
				t.Errorf("the read goes over its %d issues %.0f times, where %d of them wait", ordered, subjects/ordered, waiting)
			}
			if t.Failed() {
				explaintest.LogPlan(t, read.name, plan)
			}
		})
	}
}
