//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestPlannedProbeCostAt8000(t *testing.T)  { probePlannedCost(t, 8000, 8000) }
func TestPlannedProbeCostAt80000(t *testing.T) { probePlannedCost(t, 80000, 8000) }

func probePlannedCost(t *testing.T, big, other int) {
	ctx := t.Context()
	database := storetest.Open(t)
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	started := time.Now()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			conn.Release()
		}
	}()
	for _, statement := range []string{
		`set session_replication_role = replica`,
		`set statement_timeout = 0`,
		`alter table workflow_nodes disable trigger user`,
		`alter table workflow_tuples disable trigger user`,
		`alter table workflow_task_attempts disable trigger user`,
		fmt.Sprintf(`insert into projects (key, name, default_assignee, next_number) values ('BIG', 'Big', 'alice', %d), ('OTH', 'Other', 'alice', %d)`, big+1001, other+1001),
		fmt.Sprintf(`insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at, closed_at)
			select p.key || '-' || n, p.key, n, 'Issue ' || n || ' of the probe', case when n <= p.done then 'done' else 'todo' end,
				'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), at, at, case when n <= p.done then at end
			from (values ('BIG', %d), ('OTH', %d)) as p(key, done) cross join lateral generate_series(1, p.done + 1000) as n
			cross join lateral (select timestamptz '2026-01-01' + n * interval '1 minute' as at) a`, big, other),
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'plan', 'plan-' || key, 'plan', 'project', 'live', jsonb_build_object('generation', 1, 'source', 'default', 'tasks', '[]'::jsonb, 'note', repeat('x', 600)), created_at,
				'{"kind":"session","id":"legion-daemon:BIG"}'::jsonb, 0 from issues where number % 9 in (0, 1)`,
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'step', 'step-' || i.key || '-' || s, 'step', 'project', 'live',
				jsonb_build_object('generation', 1, 'kind', 'step', 'rating', case when i.number % 9 = 2 and i.number % 10 = 0 and s = 10 then 3 else 0 end, 'note', repeat('y', 500)), i.created_at,
				'{"kind":"session","id":"legion-daemon:BIG"}'::jsonb, 0 from issues i cross join generate_series(1, 10) as s where i.number % 9 in (0, 1, 2)`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'plan', 'plan-' || key, 'part_of', 'issue', key, created_at, '{}'::jsonb, 0 from issues where number % 9 in (0, 1)
			union all
			select 'step', 'step-' || i.key || '-' || s, 'part_of', 'issue', i.key, i.created_at, '{}'::jsonb, 0
			from issues i cross join generate_series(1, 10) as s where i.number % 9 in (0, 1, 2)`,
		`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select i.key, gen_random_uuid(), 'generated/step/' || s, 'generated/step/' || s, gen_random_uuid(), i.project_key, 'plan-' || i.key, 0, '{}'::jsonb, i.created_at
			from issues i cross join generate_series(1, 5) as s where i.number % 9 in (0, 2)`,
		`insert into projects (key, name, default_assignee, next_number, visibility) values ('HID', 'Hidden', 'alice', 1, 'private')`,
		`set session_replication_role = origin`,
		`reset statement_timeout`,
		`analyze`,
	} {
		begun := time.Now()
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%v: %.200s", err, statement)
		}
		t.Logf("%8s %.60s", time.Since(begun).Round(time.Millisecond), statement)
	}
	conn.Release()
	released = true
	t.Errorf("@@probe %d: seeded in %s", big, time.Since(started).Round(time.Millisecond))

	from := "2026-01-01T00:00:00Z"
	if err := database.Pool.QueryRow(ctx, `select to_char(max(closed_at) - interval '3 hours', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') from issues where project_key = 'BIG'`).Scan(&from); err != nil {
		t.Fatal(err)
	}
	median := func(target string) {
		var took []time.Duration
		var total int
		statements := 0
		for range 9 {
			rig.trace.Take()
			begun := time.Now()
			resp := rig.serve(t, "alice", target)
			took = append(took, time.Since(begun))
			if resp.Code != http.StatusOK {
				t.Errorf("@@probe %d: %s answers %d %.300s", big, target, resp.Code, resp.Body.String())
				return
			}
			sent, _ := rig.trace.Take()
			statements = 0
			var total2 struct{ Total int }
			total2 = apitest.DecodeBody[struct{ Total int }](t, resp)
			total = total2.Total
			inside := false
			for _, statement := range sent {
				text := strings.TrimSpace(statement.Sent)
				switch {
				case strings.HasPrefix(text, "begin"):
					inside = true
				case strings.HasPrefix(text, "commit"), strings.HasPrefix(text, "rollback"):
					inside = false
				case inside:
					statements++
				}
			}
		}
		slices.Sort(took)
		t.Errorf("@@probe %d: %6.1f ms median, %6.1f ms least, total %d, %d statements in its transaction: %s", big,
			float64(took[4].Microseconds())/1000, float64(took[0].Microseconds())/1000, total, statements, target)
	}
	const filter = "&planned_or_rated=true"
	for _, path := range []string{"/api/v2/projects/BIG/issues?", "/api/v2/issues?"} {
		for _, page := range []string{"limit=20", "limit=0"} {
			for _, rest := range []string{"&status=done&sort=-closed_at", "&status=done&sort=-closed_at&closed_from=" + from, ""} {
				median(path + page + rest)
				median(path + page + rest + filter)
			}
		}
	}
	median("/api/v2/issues?limit=20&status=done&sort=-closed_at&include=plan_facts" + filter)
	median("/api/v2/issues?limit=20&status=done&sort=-closed_at&continuation=true" + filter)
	median("/api/v2/projects/BIG/plans?limit=20" + filter)

	for _, target := range []string{
		"/api/v2/issues?limit=20&status=done&sort=-closed_at" + filter,
		"/api/v2/issues?limit=20&status=done&sort=-closed_at&closed_from=" + from + filter,
	} {
		answer := rig.get(t, "alice", target)
		for _, statement := range answer.statements {
			if strings.Contains(statement.Sql, "workflow_tuples") && strings.Contains(statement.Sql, "listed as materialized") {
				plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.Sql, nil, statement.Arguments...)
				t.Errorf("@@probe %d: plan of %s\n%s", big, target, explaintest.Outline(t, plan))
			}
		}
	}

	twoStatements := func(closedFrom *time.Time) {
		key := apitest.BuiltV2IssueListTexts(rig.served)["key_paged"]
		viewer := access.VisibilityArgument(model.Viewer{All: true, Open: true})
		var first, second []time.Duration
		kept := 0
		for range 9 {
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('work_mem', '32MB', true)`); err != nil {
					return err
				}
				begun := time.Now()
				keys, err := probeKeys(ctx, tx, closedFrom)
				if err != nil {
					return err
				}
				first, kept = append(first, time.Since(begun)), len(keys)
				begun = time.Now()
				rows, err := tx.Query(ctx, key, []string{}, []string{"done"}, "", (*time.Time)(nil), []string{}, false, []int16{}, false,
					(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, false, false, "", "", (*time.Time)(nil), viewer,
					"", false, (*string)(nil), false, []string(nil), false, keys, 21, 0)
				if err != nil {
					return err
				}
				for rows.Next() {
				}
				second = append(second, time.Since(begun))
				return rows.Err()
			}); err != nil {
				t.Errorf("@@probe %d: two statements: %v", big, err)
				return
			}
		}
		slices.Sort(first)
		slices.Sort(second)
		t.Errorf("@@probe %d: two statements over all projects (closed_from %v): %d keys in %.1f ms, then the by-key text in %.1f ms", big, closedFrom != nil, kept,
			float64(first[4].Microseconds())/1000, float64(second[4].Microseconds())/1000)
	}
	twoStatements(nil)
	at, err := time.Parse(time.RFC3339, from)
	if err != nil {
		t.Fatal(err)
	}
	twoStatements(&at)
}
