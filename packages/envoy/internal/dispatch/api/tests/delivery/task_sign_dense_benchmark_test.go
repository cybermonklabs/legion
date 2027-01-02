//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	denseSignRuns           = 60_000
	denseSignEvents         = 2_107_020
	denseSignMerges         = 200_000
	denseSignMeasuredMerges = 4_000
	denseSignHiddenMerges   = 40
	denseSignPlanVersions   = 1_500
	denseSignTasks          = 50
)

func BenchmarkIssueTimeline60000Runs2107020Events200000Merges(b *testing.B) {
	q := seedSignScale(b)
	var version int
	if err := q.QueryRow(b.Context(), `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version < 180007 {
		b.Fatalf("need PostgreSQL 18.7 or later, got server_version_num=%d: %v", version, err)
	}
	seedSignGuardUnrelatedHistory(b, q)
	seedDenseSignHistory(b, q)
	checkDenseSignHistory(b, q)

	viewer := model.Viewer{Person: "alice", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"COST"}}
	request := storetest.Request(b, &store.Store{Pool: q}).Pool
	asOf := time.Now().UTC()
	tasks := denseSignInputTasks(b, q, asOf)
	for _, arm := range []struct {
		name string
		pool *store.Pool
		role string
	}{
		{"request", request, store.RequestRole},
		{"owner", q, ""},
	} {
		b.Run(arm.name, func(b *testing.B) {
			actor := model.Actor{Kind: "user", ID: viewer.Person, Viewer: &viewer}
			ctx := core.AdmitCaller(new(http.Request).WithContext(b.Context()), wirekit.ResolvedCaller{Actor: actor, Human: true}).Context()
			ctx = store.WithViewer(ctx, core.StoreViewerOf(viewer))
			ctx = store.WithOwnerRules(ctx, "GET /api/v2/issues/{key}", []store.OwnerRule{
				store.OwnerFiltersTimelinePulls, store.OwnerFindsTimelineReportEvents,
			})
			tx, err := arm.pool.Begin(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			var role, login string
			var eventRLS bool
			err = tx.QueryRow(ctx, `select current_user::text, session_user::text, row_security_active('public.events'::regclass)`).Scan(&role, &login, &eventRLS)
			wantRole := arm.role
			if wantRole == "" {
				wantRole = login
			}
			if err != nil || role != wantRole || eventRLS != (arm.role != "") {
				b.Fatalf("role=%s, event row security=%t, expected role %s: %v", role, eventRLS, wantRole, err)
			}
			read := func() {
				b.Helper()
				estimate, err := issues.ReadEstimateRatioForTest(ctx, tx, "COST", viewer, asOf)
				if err != nil || estimate == nil || estimate.Tasks != finishedWindowTasks {
					b.Fatalf("estimate %+v, want %d compared tasks: %v", estimate, finishedWindowTasks, err)
				}
				signs, err := readIssueTaskSigns(ctx, tx, viewer, "COST", "COST-2001", asOf, tasks)
				if err != nil || len(signs) != denseSignTasks {
					b.Fatalf("read %d task signs, want %d: %v", len(signs), denseSignTasks, err)
				}
				for i, sign := range signs {
					pull := tasks[i].Pulls[0]
					if len(sign.LargePulls) != 1 || sign.LargePulls[0].Repo != pull.Repo || sign.LargePulls[0].Number != pull.Number ||
						sign.SlowFirstRunHours == nil || *sign.SlowFirstRunHours != 5 {
						b.Fatalf("task %d signs %+v, want its large pull and five first-run hours", i, sign)
					}
				}
			}
			read()
			read()
			var times []time.Duration
			for b.Loop() {
				start := time.Now()
				read()
				times = append(times, time.Since(start))
			}
			slices.Sort(times)
			median := (times[(len(times)-1)/2] + times[len(times)/2]) / 2
			b.ReportMetric(float64(median.Nanoseconds()), "median-ns/op")
			b.ReportMetric(float64(times[len(times)-1].Nanoseconds()), "max-ns/op")
		})
	}
}

func seedDenseSignHistory(t testing.TB, q *store.Pool) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = '120s'; set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, fixture := range []struct{ name, sql string }{
			{"unrelated launches", `insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, project_key)
				select issue_key, id, 1, task_id, 'step', 1, 1, 'scale-unrelated', gen_random_uuid(), started_at + interval '2 hours', team_project
				from workflow_task_attempts where team_project like 'ZZLOAD%'`},
			{"private project", `update projects set visibility = 'private' where key = 'ZZLOAD1'`},
			{"stored issues on measured merges", `update pull_request_heads
				set issue_key = case when number > 9998 then 'ZZLOAD1-1'
					else 'COST-' || (((pull_repository_id - 1) * 200 + number - 9801) % 2000 + 1) end
				where repo like 'bench/repo-%' and state = 'merged' and file_counts is not null`},
			{"receipt scope", `update events set subject_project = 'COST', target_project_keys = '{}', target_owner_required = false, target_parties = '{}'
				where issue_key like 'COST-%' and type = 'workflow.report.accepted'`},
			{"other receipts for the same runs", `insert into events
				(issue_key, seq, type, actor, payload, notify, created_at, subject_project, target_project_keys, target_owner_required, target_parties)
				select e.issue_key, 1000 + n, e.type, e.actor,
					jsonb_build_object('receipt', gen_random_uuid(), 'run', e.payload->>'run', 'scale_receipt_decoy', true),
					false, e.created_at - interval '1 hour', 'COST', '{}', false, '{}'
				from events e join workflow_task_attempts a on a.issue_key = e.issue_key and a.id = (e.payload->>'run')::uuid
				cross join generate_series(1,64) n
				where e.type = 'workflow.report.accepted' and a.team_project = 'COST' and a.task_key = 'work'`},
			{"unrelated GitHub links", `insert into issue_external_links (issue_key, url, kind, project_key)
				select key, 'https://github.com/scale-decoy/' || lower(project_key) || '/pull/' || number, 'url', project_key
				from issues where project_key like 'ZZLOAD%'`},
			{"links to modeled heads", `insert into issue_external_links (issue_key, url, kind, project_key)
				select 'COST-2001', 'https://github.com/' || repo || '/pull/' || number, 'url', 'COST'
				from pull_request_heads where repo like 'bench/repo-%' and number in (10000,10001)`},
			{"current task slots", `insert into workflow_task_slots (issue_key, task_key, task_id)
				select 'COST-2001', task, task from generate_series(1,50) n
				cross join lateral (values ('scale-work-' || n), ('scale-check-' || n)) k(task)`},
			{"current attempts", `insert into workflow_task_attempts
				(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
				select issue_key, task_key, task_id, gen_random_uuid(), 'COST', 'plan', 1,
					jsonb_build_object('role', case when task_key like 'scale-work-%' then 'implementer' else 'reviewer' end), now()
				from workflow_task_slots where issue_key = 'COST-2001' and task_key like 'scale-%'`},
			{"current check associations", `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
				select c.issue_key, c.id, w.id, true
				from workflow_task_attempts c join workflow_task_attempts w
					on w.issue_key = c.issue_key and w.task_key = 'scale-work-' || split_part(c.task_key, '-', 3)
				where c.issue_key = 'COST-2001' and c.task_key like 'scale-check-%'`},
		} {
			tag, err := tx.Exec(ctx, fixture.sql)
			if err != nil {
				return fmt.Errorf("seed %s: %w", fixture.name, err)
			}
			if tag.RowsAffected() == 0 {
				return fmt.Errorf("seed %s: no rows", fixture.name)
			}
		}
		for first := 1; first <= 30; first += 3 {
			if _, err := tx.Exec(ctx, `insert into events
				(issue_key, seq, type, actor, payload, notify, created_at, subject_project, target_project_keys, target_owner_required, target_parties)
				select i.key, n, 'scale.fixture', '{"kind":"user","id":"alice"}', '{}', false, i.created_at, i.project_key, '{}', false, '{}'
				from issues i cross join generate_series(1,34) n
				where i.project_key = any(array(select 'ZZLOAD' || p from generate_series($1::int,$2::int) p))`, first, first+2); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const plan = ":::plan_task{#work size=\"60\"}\nBuild the widget.\n:::\n\n" +
		":::plan_task{#check size=\"60\"}\nReview the widget.\n:::\n"
	signExec(t, q, `with plans as (
		insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by, created_at)
		select i.key, i.project_key, 'plan-md', 'plan.md', 'doc', case when i.number % 4 = 0 then null else 'plan' end,
			'{"kind":"user","id":"alice"}', i.created_at
		from issues i where i.project_key = 'COST' and i.status = 'done'
		returning id, created_at
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select id, 1, $1, created_at from plans`, plan)
	for _, table := range []string{"projects", "issues", "events", "issue_external_links", "workflow_run_launches", "workflow_task_slots", "workflow_task_attempts", "workflow_task_attempt_inputs", "artifacts", "artifact_versions"} {
		signExec(t, q, "analyze "+table)
	}
}

func checkDenseSignHistory(t testing.TB, q *store.Pool) {
	t.Helper()
	for _, fixture := range []struct {
		name, sql string
		count     int
	}{
		{"unrelated runs", `select count(*) from workflow_run_launches where issue_key like 'ZZLOAD%'`, denseSignRuns},
		{"events", `select count(*) from events`, denseSignEvents},
		{"unrelated GitHub links", `select count(*) from issue_external_links where issue_key like 'ZZLOAD%'`, 60_030},
		{"merges", `select count(*) from pull_request_heads where repo like 'bench/repo-%' and state = 'merged'`, denseSignMerges},
		{"measured merges with stored issues", `select count(*) from pull_request_heads where state = 'merged' and file_counts is not null and issue_key is not null`, denseSignMeasuredMerges},
		{"measured merges with hidden issues", `select count(*) from pull_request_heads where state = 'merged' and file_counts is not null and issue_key = 'ZZLOAD1-1'`, denseSignHiddenMerges},
		{"plan versions", `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = 'COST' and a.slug = 'plan-md'`, denseSignPlanVersions},
		{"current check associations", `select count(*) from workflow_task_attempt_inputs where issue_key = 'COST-2001' and attests`, denseSignTasks},
	} {
		var count int
		if err := q.QueryRow(t.Context(), fixture.sql).Scan(&count); err != nil || count != fixture.count {
			t.Fatalf("fixture %s: counted %d, want %d: %v", fixture.name, count, fixture.count, err)
		}
	}
}

func denseSignInputTasks(t testing.TB, q *store.Pool, asOf time.Time) []core.TaskForSigns {
	t.Helper()
	tasks := signScaleTasks(asOf)
	rows, err := q.Query(t.Context(), `select w.id::text, c.id::text from generate_series(1,$1::int) n
		join workflow_task_attempts w on w.issue_key = 'COST-2001' and w.task_key = 'scale-work-' || n
		join workflow_task_attempts c on c.issue_key = w.issue_key and c.task_key = 'scale-check-' || n order by n`, denseSignTasks)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Work, Check string }])
	if err != nil || len(ids) != denseSignTasks || len(tasks) != denseSignTasks {
		t.Fatalf("current task inputs: %d pairs, %d tasks, want %d: %v", len(ids), len(tasks), denseSignTasks, err)
	}
	for i, pair := range ids {
		tasks[i].Runs[0].ID = pair.Work
		tasks[i].Runs = append(tasks[i].Runs, core.TaskSignRun{ID: pair.Check, Role: "review", StartedAt: &asOf})
	}
	return tasks
}
