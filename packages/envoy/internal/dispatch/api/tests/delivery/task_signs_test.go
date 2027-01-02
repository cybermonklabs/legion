//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func readIssueTaskSigns(ctx context.Context, q store.Queryer, viewer model.Viewer, project, issue string, asOf time.Time, tasks []core.TaskForSigns) ([]core.TaskSigns, error) {
	facts, err := core.ReadIssueTaskSignFacts(ctx, q, issue, tasks)
	if err != nil {
		return nil, err
	}
	return core.ReadIssueTaskSignModels(ctx, q, viewer, project, asOf, tasks, facts)
}

func signExec(t testing.TB, q *store.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestTimelineReportAcceptanceUsesTheRequestRoleForEventDates(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	signExec(t, db.Pool, `insert into projects (key, name, default_assignee, visibility)
		values ('PUB', 'Public', 'alice', 'public'), ('HID', 'Hidden', 'alice', 'private')`)
	signExec(t, db.Pool, `insert into issues (key, project_key, number, title, rank, created_by)
		select key || '-1', key, 1, name, 'Z1', '{"kind":"user","id":"alice"}' from projects where key in ('PUB','HID')`)
	keys := []core.WorkflowReportClockKey{
		{Issue: "PUB-1", Run: uuid.NewString(), Receipt: uuid.NewString()},
		{Issue: "HID-1", Run: uuid.NewString(), Receipt: uuid.NewString()},
	}
	acceptedAt := time.Now().UTC().Truncate(time.Microsecond)
	for i, key := range keys {
		signExec(t, db.Pool, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, 1, 'workflow.report.accepted', '{"kind":"user","id":"alice"}',
				jsonb_build_object('receipt', $2::text, 'run', $3::text), false, $4)`,
			key.Issue, key.Receipt, key.Run, acceptedAt.Add(time.Duration(i)*time.Hour))
	}
	control, err := core.ReadWorkflowReportAcceptanceTimes(t.Context(), db.Pool, keys)
	if err != nil || len(control) != 2 {
		t.Fatalf("owner control must read both stored dates, got %v, %v", control, err)
	}
	watched, statements := storetest.WithOwnRequestStatements(t.Context())
	viewer := store.WithViewer(watched, store.Viewer{Person: "bob", Open: true, Sees: []string{"PUB"}})
	request := storetest.Request(t, db)
	if err := request.Pool.InSnapshot(viewer, func(tx pgx.Tx) error {
		dates, err := core.ReadWorkflowReportAcceptanceTimes(viewer, tx, keys)
		if err != nil {
			return err
		}
		if len(dates) != 1 || !dates[keys[0].Receipt].Equal(acceptedAt) {
			t.Errorf("request saw %v, want only the public date %v", dates, acceptedAt)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(statements.Texts(), func(sql string) bool { return strings.Contains(sql, "min(visible.created_at)") }) {
		t.Fatal("the date lookup must run as the request role")
	}
	if server, judges := storetest.ServerLosesLeakyIndexConditions(t, db.Pool); judges {
		if faults := statements.LostIndexes(t); len(faults) != 0 {
			t.Errorf("the date lookup loses an index on PostgreSQL %s: %v", server, faults)
		}
	}
}

func signHistory(t *testing.T, q *store.Pool, repo string, count int, flat bool) {
	t.Helper()
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select $1, n, repeat('a',40), 'main', 'merged', now() - interval '28 days' + n * interval '1 minute',
			now() - interval '28 days' + n * interval '1 minute'
				+ (case when $3 then 1 else (n-1)%50+1 end) * interval '1 hour',
			array[60,40,(n-1)%50+1]::bigint[], repeat('a',40), 'main'
		from generate_series(1, $2::integer) n`, repo, count, flat)
}

func TestIssueTaskSignsPullRequests(t *testing.T) {
	t.Parallel()
	q := storetest.Open(t).Pool
	for _, h := range []struct {
		repo  string
		count int
		flat  bool
	}{
		{"sample/growing", 200, false}, {"sample/flat", 200, true}, {"sample/small", 10, false}, {"sample/hidden", 200, false},
		{"sample/moved", 200, false}, {"sample/spelling", 49, false},
		{"sample/ordered", 200, false}, {"sample/reused", 200, false},
	} {
		signHistory(t, q, h.repo, h.count, h.flat)
	}
	signExec(t, q, `update pull_request_heads set pull_repository_id = 11 where repo = 'sample/reused'`)
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select upper(repo), number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref
		from pull_request_heads where (repo, number) in (('sample/growing', 200), ('sample/spelling', 1))
		on conflict (lower(repo), number) do nothing`)
	requireSignCanonicalSpellings(t, q, "sample/growing", 200, 1)
	requireSignCanonicalSpellings(t, q, "sample/spelling", 1, 1)
	signExec(t, q, `update pull_request_heads set merged_at = pull_created_at + (merged_at - pull_created_at) * 10
		where repo = 'sample/ordered'`)
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'sample/ordered', n + 200, repeat('a',40), 'main', 'merged', now() - interval '27 days 20 hours',
			now() - interval '27 days 19 hours', array[60,40,(n-1)%50+1]::bigint[], repeat('a',40), 'main'
		from generate_series(1,200) n`)
	signExec(t, q, `insert into projects (key, name, visibility, default_repo, default_assignee) values
		('SEEN', 'Readable', 'public', 'sample/growing', 'alice'), ('HID', 'Private', 'private', 'sample/hidden', 'alice')`)
	signExec(t, q, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('SEEN-1', 'SEEN', 1, 'Readable', 'Z1', '{"kind":"user","id":"alice"}'),
		('HID-1', 'HID', 1, 'Private', 'Z1', '{"kind":"user","id":"alice"}')`)
	viewer := model.Viewer{Person: "member@example.test", Open: true, AnyPrivate: true, Sees: []string{"SEEN"}}
	cases := []struct {
		name, repo, state, title string
		files                    *int
		want                     float64
	}{
		{"large", "sample/growing", "open", "Visible", new(51), 2},
		{"different repository", "sample/flat", "open", "Visible", new(51), 0},
		{"merged", "sample/growing", "merged", "Visible", nil, 0},
		{"too little history", "sample/small", "open", "Visible", new(51), 0},
		{"hidden pull", "sample/growing", "open", "HID-1 private", new(51), 0},
		{"hidden repository", "sample/hidden", "open", "Visible", new(51), 0},
		{"missing size", "sample/growing", "open", "Visible", nil, 0},
		{"few lines many files", "sample/growing", "open", "Visible", new(510), 2},
		{"window read before retarget", "sample/growing", "open", "Visible", new(51), 0},
		{"advanced base", "sample/moved", "open", "Visible", new(51), 2},
		{"one merge with two spellings", "sample/spelling", "open", "Visible", new(51), 0},
		{"head writer observed the current pair", "sample/growing", "open", "Visible", nil, 2},
		{"old writer moved head", "sample/growing", "open", "Visible", nil, 0},
		{"old writer retargeted base", "sample/growing", "open", "Visible", nil, 0},
		{"ordered by merge time", "sample/ordered", "open", "Visible", new(51), 2},
		{"newer window read", "sample/growing", "open", "Visible", new(1), 0},
		{"newer head read", "sample/growing", "open", "Visible", new(1), 2},
		{"reused repository name", "sample/reused", "open", "Visible", new(51), 0},
		{"renamed repository restarts history", "sample/renamed", "open", "Visible", new(51), 0},
		{"same name and repository identity", "sample/reused", "open", "Visible", new(51), 2},
		{"stale open head merged under another name", "sample/reused", "open", "Visible", new(51), 0},
	}
	var tasks []core.TaskForSigns
	for i, c := range cases {
		number := 501 + i
		tasks = append(tasks, core.TaskForSigns{Pulls: []delivery.PullRequestKey{{Repo: c.repo, Number: number}}})
		signExec(t, q, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, base_ref)
			values ($1, $2, repeat('a',40), $3, 'SEEN-1', $4, 'main')`, c.repo, number, c.state, c.title)
		if c.files != nil {
			lines := 100
			if c.name == "few lines many files" {
				lines = 10
			}
			signExec(t, q, `insert into pull_request_window_files
				(repo, number, head_sha, base_ref, files, unread, read_at, additions, deletions, changed_files)
				values ($1, $2, repeat('a',40), 'main', '{}', '', now(), $3, 0, $4)`, c.repo, number, lines, c.files)
		}
		switch c.name {
		case "merged":
			signExec(t, q, `update pull_request_heads set pull_created_at = now() - interval '28 days 51 hours',
				merged_at = now() - interval '28 days', file_counts = '{60,40,51}',
				file_counts_head_sha = head_sha, file_counts_base_ref = base_ref where repo = $1 and number = $2`, c.repo, number)
		case "window read before retarget":
			signExec(t, q, `update pull_request_heads set base_ref = 'stable' where repo = $1 and number = $2`, c.repo, number)
		case "reused repository name", "renamed repository restarts history", "same name and repository identity",
			"stale open head merged under another name":
			id := 11
			if c.name == "reused repository name" {
				id = 22
			}
			signExec(t, q, `update pull_request_heads set pull_repository_id = $3, pull_request_id = number
				where repo = $1 and number = $2`, c.repo, number, id)
			if c.name == "stale open head merged under another name" {
				signExec(t, q, `insert into pull_request_heads
					(repo, number, state, head_sha, pull_repository_id, pull_request_id)
					values ('sample/renamed', $1, 'merged', repeat('a',40), $2, $3)`, number, id, number)
			}
		case "head writer observed the current pair", "old writer moved head", "old writer retargeted base", "newer window read", "newer head read":
			hours := -1
			if c.name == "newer head read" {
				hours = 1
			}
			signExec(t, q, `update pull_request_heads set file_counts = '{60,40,51}',
				file_counts_head_sha = head_sha, file_counts_base_ref = base_ref,
				file_counts_read_at = now() + $3::integer * interval '1 hour' where repo = $1 and number = $2`, c.repo, number, hours)
			if c.name == "old writer moved head" {
				signExec(t, q, `update pull_request_heads set head_sha = repeat('b',40) where repo = $1 and number = $2`, c.repo, number)
			}
			if c.name == "old writer retargeted base" {
				signExec(t, q, `update pull_request_heads set base_ref = 'stable' where repo = $1 and number = $2`, c.repo, number)
			}
		}
	}
	signExec(t, q, `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at, base_moved_at)
		values ('sample/moved', 'main', repeat('b',40), '{}', now(), now() + interval '1 second')`)
	got, err := readIssueTaskSigns(t.Context(), q, viewer, "SEEN", "", time.Now(), tasks)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(tasks) {
		t.Fatalf("sign rows = %d, want %d", len(got), len(tasks))
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pulls := got[i].LargePulls
			if c.want == 0 {
				if len(pulls) != 0 {
					t.Errorf("large pull signs = %+v, want none", pulls)
				}
				return
			}
			if len(pulls) != 1 || pulls[0].Repo != c.repo || pulls[0].Number != 501+i || math.Abs(pulls[0].Ratio-c.want) > 1e-9 {
				t.Errorf("large pull signs = %+v, want %s#%d ratio %g", pulls, c.repo, 501+i, c.want)
			}
		})
	}
	for _, c := range []struct {
		name     string
		replace  []string
		task     int
		wantSign bool
	}{
		{"use the growing repository for every fit", []string{"from sized s join models m using (repo, repository_id)", "from sized s join models m on m.repo = 'sample/growing'"}, 1, true},
		{"omit file counts", []string{" * h.file_counts[3]", "", " * f.changed_files", "", " * d.changed_files", ""}, 0, false},
		{"sign a merged pull request", []string{") h on h.state = 'open'", ") h on true"}, 2, true},
		{"accept counts without the observed pair", []string{
			"where (h.file_counts_head_sha, h.file_counts_base_ref) = (h.head_sha, h.base_ref)", "where true",
		}, 12, true},
		{"order by creation time", []string{"p.merged_at desc", "p.pull_created_at desc"}, 14, false},
		{"ignore the repository ID in history", []string{"coalesce(p.pull_repository_id, 0) = s.repository_id and ", ""}, 17, true},
		{"ignore the current repository name in history", []string{"lower(p.repo) = s.repo and ", ""}, 18, true},
		{"ignore merges under another name", []string{"merged.state = 'merged'", "false"}, 20, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mutant := &signQueryControl{Queryer: q, replace: c.replace}
			bad, err := readIssueTaskSigns(t.Context(), mutant, viewer, "SEEN", "", time.Now(), tasks)
			if err != nil {
				t.Fatal(err)
			}
			if mutant.changed != 1 || (len(bad[c.task].LargePulls) > 0) != c.wantSign {
				t.Fatalf("control changed %d statements, signs = %+v, want presence %v", mutant.changed, bad[c.task].LargePulls, c.wantSign)
			}
			t.Logf("control rejected by case %q, which requires sign presence %v", cases[c.task].name, !c.wantSign)
		})
	}
}

type signQueryControl struct {
	store.Queryer
	replace []string
	changed int
}

func (q *signQueryControl) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, q.Queryer, rule, func(owner store.Queryer) error {
		original := q.Queryer
		q.Queryer = owner
		defer func() { q.Queryer = original }()
		return read(q)
	})
}

func (q *signQueryControl) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "regr_slope") {
		for i := 0; i < len(q.replace); i += 2 {
			if !strings.Contains(sql, q.replace[i]) {
				return nil, fmt.Errorf("size SQL did not contain control fragment %q", q.replace[i])
			}
		}
		edited := strings.NewReplacer(q.replace...).Replace(sql)
		if edited != sql {
			q.changed++
		}
		sql = edited
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestIssueTaskSignsSlowFirstRun(t *testing.T) {
	t.Parallel()
	q := storetest.Open(t).Pool
	asOf := time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)
	for _, p := range []struct {
		key   string
		count int
	}{{"ENOUGH", 50}, {"SHORT", 49}} {
		signExec(t, q, `insert into projects (key, name, visibility, default_assignee) values ($1, $1, 'public', 'alice')`, p.key)
		signExec(t, q, `insert into issues (key, project_key, number, title, status, closed_at, rank, created_by)
			select $1 || '-' || n, $1, n, 'Finished task', 'done', $3::timestamptz - interval '1 day',
				'Z' || n, '{"kind":"user","id":"alice"}'
			from generate_series(1,$2::integer) n`, p.key, p.count, asOf)
		signExec(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
			select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
				jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', v.place,
					'role', v.role, 'type', v.role_type, 'started_at', i.closed_at + v.start_hour * interval '1 hour',
					'ended_at', i.closed_at + (v.end_hour - case when v.place = 1 and i.number <= 33 then 1 else 0 end)
						* interval '1 hour', 'result', 'passed'),
				i.closed_at, '{"kind":"session","id":"legion-daemon:ENOUGH"}', 0
			from issues i cross join (values (1,'builder','implementation',-9,-5),
				(2,'security-reviewer','review',-4,-3),(3,'implementer','implementation',-3,-1)) v(place,role,role_type,start_hour,end_hour)
			where project_key = $1 and i.number < 50`, p.key)
		signExec(t, q, `insert into workflow_tuples
			(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
			from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
			where n.kind = 'step' and i.project_key = $1`, p.key)
		var linked int
		if err := q.QueryRow(t.Context(), `select count(*) from workflow_step_order o
			join issues i on o.issue = i.key where i.project_key = $1`, p.key).Scan(&linked); err != nil || linked != 3*49 {
			t.Fatalf("fixture linked %d historical runs, want %d: %v", linked, 3*49, err)
		}
	}
	work, check := uuid.NewString(), uuid.NewString()
	signExec(t, q, `insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select i.key, task, task, case when task = 'work' then i.closed_at end
		from issues i cross join unnest(array['work','check']) task where i.key = 'ENOUGH-50'`)
	signExec(t, q, `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select i.key, v.id::uuid, v.task, v.task, gen_random_uuid(), i.project_key, 'plan', 1,
			jsonb_build_object('role', v.role, 'type', 'planning',
				'launch_role_types', jsonb_build_object('1', v.role_type)), i.closed_at - v.hours * interval '1 hour'
		from issues i cross join (values ($1::text, 'work', 'builder', 'implementation', 9),
			($2::text, 'check', 'security-reviewer', 'review', 4)) v(id,task,role,role_type,hours)
		where i.key = 'ENOUGH-50'`, work, check)
	signExec(t, q, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
		values ('ENOUGH-50', $1::uuid, $2::uuid, true)`, check, work)
	signExec(t, q, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select issue_key, id, 1, task_id, 'step', 1, 1, 'test-session', gen_random_uuid()
		from workflow_task_attempts where issue_key = 'ENOUGH-50'`)
	signExec(t, q, `with receipt as (
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		values ('ENOUGH-50', $1::uuid, 1, '', '', '', '{}') returning id, issue_key, run_id
	) insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select r.issue_key, 1, 'workflow.report.accepted', '{"kind":"user","id":"alice"}',
			jsonb_build_object('receipt', r.id, 'run', r.run_id), false, i.closed_at - interval '5 hours'
		from receipt r join issues i on i.key = r.issue_key`, work)
	run := func(role string, start time.Time, end *time.Time) core.TaskSignRun {
		return core.TaskSignRun{Role: role, StartedAt: &start, EndedAt: end}
	}
	for _, c := range []struct {
		name, project string
		minutes       int
		open, want    bool
	}{
		{"below", "ENOUGH", 225, false, false}, {"at", "ENOUGH", 240, false, false}, {"above", "ENOUGH", 300, false, true},
		{"open below", "ENOUGH", 225, true, false}, {"open above", "ENOUGH", 300, true, true}, {"too few finished", "SHORT", 300, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var task core.TaskForSigns
			elapsed := time.Duration(c.minutes) * time.Minute
			if c.open {
				task.Runs = []core.TaskSignRun{run("implement", asOf.Add(-elapsed), nil)}
			} else {
				checked := asOf.Add(-time.Hour)
				part := checked.Add(-2 * time.Hour)
				task.Runs = []core.TaskSignRun{
					run("implement", checked.Add(-elapsed-time.Hour), new(part.Add(-time.Hour))),
					run("implement", part, &checked), run("test", checked, &asOf),
					run("review", asOf, &asOf), run("implement", checked.Add(time.Minute), &asOf),
				}
			}
			got, err := readIssueTaskSigns(t.Context(), q, model.Viewer{Open: true}, c.project, "", asOf, []core.TaskForSigns{task})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 {
				t.Fatalf("sign rows = %d, want 1", len(got))
			}
			v := got[0].SlowFirstRunHours
			if c.want && (v == nil || *v != elapsed.Hours()) || !c.want && v != nil {
				t.Errorf("slow sign = %v, want present %v after %d minutes", v, c.want, c.minutes)
			}
		})
	}
	t.Run("separate native check caps the displayed duration", func(t *testing.T) {
		checked := asOf.Add(-time.Hour)
		first := run("implement", checked.Add(-5*time.Hour), new(checked.Add(-time.Minute)))
		first.ID = work
		review := run("review", checked, &asOf)
		review.ID = check
		got, err := readIssueTaskSigns(t.Context(), q, *model.ServerViewer, "ENOUGH", "ENOUGH-50", asOf, []core.TaskForSigns{
			{Runs: []core.TaskSignRun{first, run("implement", checked.Add(time.Minute), &asOf)}},
			{Runs: []core.TaskSignRun{review}},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := (5*time.Hour - time.Minute).Hours()
		if got[0].SlowFirstRunHours == nil || *got[0].SlowFirstRunHours != want {
			t.Fatalf("slow sign = %v, want %g hours before the linked check", got[0].SlowFirstRunHours, want)
		}
	})
	for _, imported := range []struct{ name, without string }{
		{"positional copy keeps the native check linked", ""},
		{"positional copy without an end takes the end of its attempt", "ended_at,result"},
	} {
		t.Run(imported.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := q.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `with copied as (
			insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
			select 'step', $1, 'step', 'live', 'project',
				jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', 1,
					'role', 'builder', 'type', 'implementation', 'result', 'passed',
					'started_at', i.closed_at - interval '9 hours', 'ended_at', i.closed_at - interval '5 hours') - string_to_array($2, ','),
				i.closed_at, '{"kind":"session","id":"legion-daemon:ENOUGH"}', 0
			from issues i where i.key = 'ENOUGH-50' returning *
		) insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, 'part_of', 'issue', 'ENOUGH-50', made_at, made_by, 0 from copied`, work, imported.without); err != nil {
				t.Fatal(err)
			}
			got, err := readIssueTaskSigns(ctx, tx, *model.ServerViewer, "ENOUGH", "", asOf, []core.TaskForSigns{
				{Runs: []core.TaskSignRun{run("implement", asOf.Add(-5*time.Hour), nil)}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got[0].SlowFirstRunHours == nil || *got[0].SlowFirstRunHours != 5 {
				t.Fatalf("the positional copy lost the 50th comparison: %+v", got[0])
			}
		})
	}
	t.Run("a later start without a session keeps the run", func(t *testing.T) {
		tx, err := q.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			select issue_key, run_id, 2, task, kind, place, 2, '', gen_random_uuid()
			from workflow_run_launches where issue_key = 'ENOUGH-50' and run_id = $1::uuid`, check); err != nil {
			t.Fatal(err)
		}
		got, err := readIssueTaskSigns(t.Context(), tx, *model.ServerViewer, "ENOUGH", "", asOf, []core.TaskForSigns{
			{Runs: []core.TaskSignRun{run("implement", asOf.Add(-5*time.Hour), nil)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got[0].SlowFirstRunHours == nil || *got[0].SlowFirstRunHours != 5 {
			t.Fatalf("the review lost its first start: %+v", got[0])
		}
	})
	t.Run("closed slot of an open issue does not supply the fiftieth sample", func(t *testing.T) {
		signExec(t, q, `update issues set status = 'open', closed_at = null where key = 'ENOUGH-50'`)
		if windowSlowFirstRun(t, q, *model.ServerViewer, "ENOUGH", asOf, 5) {
			t.Fatal("the closed slot of an open issue supplied the fiftieth sample")
		}
		signExec(t, q, `update issues set status = 'done', closed_at =
			(select closed_at from workflow_task_slots where issue_key = 'ENOUGH-50' and task_key = 'work')
			where key = 'ENOUGH-50'`)
	})
	t.Run("unbound review does not qualify the fiftieth sample", func(t *testing.T) {
		signExec(t, q, `update workflow_run_launches set session = '' where issue_key = 'ENOUGH-50' and run_id = $1::uuid`, check)
		got, err := readIssueTaskSigns(t.Context(), q, *model.ServerViewer, "ENOUGH", "", asOf, []core.TaskForSigns{
			{Runs: []core.TaskSignRun{run("implement", asOf.Add(-5*time.Hour), nil)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got[0].SlowFirstRunHours != nil {
			t.Fatalf("unbound historical review supplied a sample: %+v", got[0])
		}
	})
}

func seedSignScale(t testing.TB) *store.Pool {
	t.Helper()
	q := storetest.Open(t).Pool
	ctx := t.Context()
	seed, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	if _, err := seed.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_repository_id, pull_request_id, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'bench/repo-' || r, n, repeat('a',40), 'main', 'merged', r, r * 100000 + n, merged - files * interval '1 hour', merged,
			case when n > 9800 then array[60,40,files]::bigint[] end,
			case when n > 9800 then repeat('a',40) end, case when n > 9800 then 'main'::text end
		from generate_series(1,20) r cross join generate_series(1,10000) n
		cross join lateral (select now() - interval '1 week' + n * interval '1 second', (n-1)%50+1) p(merged, files)`); err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_repository_id, pull_request_id, file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'bench/repo-' || r, 10001, repeat('a',40), 'main', 'open', r, r * 100000 + 10001, '{60,40,51}', repeat('a',40), 'main'
		from generate_series(1,20) r`)
	signExec(t, q, `analyze pull_request_heads`)
	seedSignBenchmarkFinishedTasks(t, q)
	var total, repos, counted int
	if err := q.QueryRow(ctx, `select count(*), count(distinct repo), count(file_counts)
		from pull_request_heads where state = 'merged' and pull_created_at is not null and merged_at is not null`).
		Scan(&total, &repos, &counted); err != nil || total != 200000 || repos != 20 || counted != 4000 {
		t.Fatalf("fixture: %d merges, %d repositories, %d counts, error %v", total, repos, counted, err)
	}
	return q
}

func addSignScaleSpellings(t testing.TB, q *store.Pool) {
	t.Helper()
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_repository_id, pull_request_id, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref)
		select upper(repo), number, head_sha, base_ref, state, pull_repository_id, pull_request_id, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref
		from pull_request_heads where repo like 'bench/repo-%' and number = 10000
		on conflict (lower(repo), number) do nothing`)
	requireSignCanonicalSpellings(t, q, "bench/repo-%", 10000, 20)
}

func requireSignCanonicalSpellings(t testing.TB, q *store.Pool, repoPattern string, number, want int) {
	t.Helper()
	var total, canonical int
	if err := q.QueryRow(t.Context(), `select count(*), count(*) filter (where repo = lower(repo))
		from pull_request_heads where lower(repo) like $1 and number = $2 and state = 'merged'`, repoPattern, number).
		Scan(&total, &canonical); err != nil || total != want || canonical != want {
		t.Fatalf("fixture for %s#%d: %d rows (%d canonical), want %d canonical rows, error %v", repoPattern, number, total, canonical, want, err)
	}
}

func signScaleTasks(asOf time.Time) []core.TaskForSigns {
	tasks := make([]core.TaskForSigns, 50)
	for i := range tasks {
		tasks[i].Pulls = []delivery.PullRequestKey{{Repo: fmt.Sprintf("bench/repo-%d", i%20+1), Number: 10001}}
		tasks[i].Runs = []core.TaskSignRun{{Role: "implement", StartedAt: new(asOf.Add(-5 * time.Hour))}}
	}
	return tasks
}

func readSignScale(t testing.TB, q *store.Pool) (*explaintest.RecordedTx, []core.TaskForSigns, time.Time) {
	t.Helper()
	ctx := t.Context()
	asOf := time.Now()
	tasks := signScaleTasks(asOf)
	tx, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	recorded := &explaintest.RecordedTx{Tx: tx}
	got, err := readIssueTaskSigns(ctx, recorded, *model.ServerViewer, "COST", "COST-2001", asOf, tasks)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(tasks) {
		t.Fatalf("read %d signs for %d tasks", len(got), len(tasks))
	}
	for i, sign := range got {
		if len(sign.LargePulls) != 1 || sign.SlowFirstRunHours == nil || *sign.SlowFirstRunHours != 5 {
			t.Fatalf("task %d signs = %+v, want a large pull and a five-hour first run", i, sign)
		}
	}
	return recorded, tasks, asOf
}

func TestIssueTaskSignsHistoryReadsAreBounded(t *testing.T) {
	q := seedSignScale(t)
	seedSignGuardUnrelatedHistory(t, q)
	const issueProbes = min(finishedWindowIssues, finishedWindowTasks+1)
	const runsPerIssue = 2
	const candidateRuns = issueProbes * runsPerIssue
	const selectedRuns = finishedWindowTasks * runsPerIssue
	const projectedNativeRuns = 2 * finishedWindowTasks
	historyBounds := map[string]float64{
		"issues":                 issueProbes,
		"workflow_task_attempts": candidateRuns + selectedRuns + projectedNativeRuns,
		"workflow_task_slots":    candidateRuns + selectedRuns + projectedNativeRuns,
		"workflow_step_order":    candidateRuns + selectedRuns,
		"workflow_nodes":         candidateRuns + selectedRuns + projectedNativeRuns,
		"workflow_run_launches":  candidateRuns + projectedNativeRuns,
	}
	for _, scenario := range []string{"only recent counts", "case-folded alias attempts"} {
		if scenario == "case-folded alias attempts" {
			addSignScaleSpellings(t, q)
		}
		t.Run(scenario, func(t *testing.T) {
			recorded, _, _ := readSignScale(t, q)
			const pullHeadReadBound = 20 * (1 + 200)
			requireSignPlanWork(t, q, recorded.Holding(t, "regr_slope"), map[string]float64{"pull_request_heads": pullHeadReadBound}, "pull_request_heads")
			requireSignPlanWork(t, q, recorded.Holding(t, "l.ended_at as ended, r.id::text as receipt"), historyBounds,
				"issues", "workflow_task_attempts", "workflow_task_slots", "workflow_step_order", "workflow_nodes", "workflow_run_launches")
			for _, fragment := range []string{"e.payload->>'receipt' = w.receipt", "min(visible.created_at)"} {
				requireSignPlanWork(t, q, recorded.Holding(t, fragment), map[string]float64{"events": projectedNativeRuns}, "events")
			}
		})
	}

	signExec(t, q, `update events e set created_at = e.created_at + interval '2 hours'
		from issues i, workflow_run_reports r, workflow_task_attempts a
		where i.project_key = 'COST' and i.number > 1750 and r.issue_key = i.key and r.run_id = a.id
			and a.task_key = 'work' and e.issue_key = i.key and e.payload->>'receipt' = r.id::text`)
	signExec(t, q, `update workflow_nodes n set attributes = jsonb_set(attributes, '{ended_at}',
		to_jsonb((attributes->>'ended_at')::timestamptz + interval '2 hours'))
		from issues i where i.project_key = 'COST' and i.number > 1750 and n.kind = 'step'
			and n.attributes->>'issue' = i.key and n.attributes->>'role' = 'implementer'`)
	asOf := time.Now()
	got, err := readIssueTaskSigns(t.Context(), q, *model.ServerViewer, "COST", "COST-2001", asOf, []core.TaskForSigns{
		{Runs: []core.TaskSignRun{{Role: "implement", StartedAt: new(asOf.Add(-210 * time.Minute))}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].SlowFirstRunHours != nil {
		t.Errorf("3.5-hour run was marked slow against the newest finished tasks, which took four hours")
	}
}

func requireSignPlanWork(t *testing.T, q *store.Pool, statement explaintest.Statement, limits map[string]float64, indexedRelations ...string) {
	t.Helper()
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), q, statement, mode, "json")
		total := make(map[string]float64)
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Node.Loops > 0 && scan.Node.Type == "Seq Scan" && slices.Contains(indexedRelations, scan.Relation) {
				t.Errorf("%s scanned the whole %s table:\n%s", mode, scan.Relation, explaintest.Outline(t, plan))
			}
			total[scan.Relation] += scan.RowsRead
		}
		for relation, limit := range limits {
			t.Logf("%s examined %.0f rows of %s", mode, total[relation], relation)
			if total[relation] == 0 || total[relation] > limit {
				t.Errorf("%s read %.0f rows of %s, want a nonempty read of at most %.0f rows:\n%s",
					mode, total[relation], relation, limit, explaintest.Outline(t, plan))
			}
		}
	}
}

func TestIssueTaskSignsHistoryBoundsSparseAndHiddenProjects(t *testing.T) {
	q := seedSignWindowProject(t)
	t.Run("recent issues have no tasks", func(t *testing.T) {
		checkSignProjectWindowWork(t, q, *model.ServerViewer, 0)
	})
	t.Run("recent tasks belong to a hidden team", func(t *testing.T) {
		seedSignWindowSlots(t, q, true)
		var hidden int
		if err := q.QueryRow(t.Context(), `select count(distinct issue_key)
			from workflow_task_attempts where team_project = 'HIDE'`).Scan(&hidden); err != nil || hidden != 9850 {
			t.Fatalf("fixture has %d recent issues with hidden tasks, want 9850: %v", hidden, err)
		}
		outsider := model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"HIST"}}
		checkSignProjectWindowWork(t, q, outsider, 0)
	})
	t.Run("recent closed slots in open issues do not displace the visible samples", func(t *testing.T) {
		signExec(t, q, `update issues set status = 'open', closed_at = null where project_key = 'HIST' and number > 150`)
		checkSignProjectWindowWork(t, q, *model.ServerViewer, 150)
	})
}

func seedSignWindowProject(t *testing.T) *store.Pool {
	t.Helper()
	q := storetest.Open(t).Pool
	signExec(t, q, `insert into projects (key, name, visibility, default_assignee)
		values ('HIST', 'History', 'public', 'alice'), ('HIDE', 'Private team', 'private', 'alice')`)
	signWindowFixtureExec(t, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select 'HIST-' || n, 'HIST', n, 'Closed issue', 'done', made + interval '14 hours', made, 'Z' || n,
			'{"kind":"user","id":"alice"}'
		from generate_series(1,10000) n
		cross join lateral (select now() - interval '1 week' + n * interval '1 second') c(made)`)
	seedSignWindowSlots(t, q, false)
	signExec(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', v.place,
				'role', v.role, 'started_at', i.created_at + v.starts * interval '1 hour',
				'ended_at', i.created_at + v.ends * interval '1 hour', 'result', 'passed'),
			i.closed_at, '{"kind":"session","id":"legion-daemon:HIST"}', 0
		from issues i cross join (values (1,'implementer',1,3),(2,'reviewer',4,5)) v(place,role,starts,ends)
		where i.project_key = 'HIST' and i.number between 101 and 150`)
	signExec(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = 'HIST'`)
	var total, withTasks int
	if err := q.QueryRow(t.Context(), `select count(*), count(*) filter (where
		exists (select from workflow_task_slots s where s.issue_key = i.key)
		or exists (select from workflow_step_order o where o.issue = i.key))
		from issues i where i.project_key = 'HIST' and i.status = 'done'`).Scan(&total, &withTasks); err != nil || total != 10000 || withTasks != 150 {
		t.Fatalf("fixture has %d done issues and %d with tasks, want 10000 and 150: %v", total, withTasks, err)
	}
	return q
}

func signWindowFixtureExec(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedSignWindowSlots(t *testing.T, q *store.Pool, hidden bool) {
	t.Helper()
	signWindowFixtureExec(t, q, `with slots as (
		insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select i.key, 'work', 'work', case when i.number <= 50 or $1 then i.closed_at end
		from issues i where i.project_key = 'HIST' and (not $1 and i.number <= 100 or $1 and i.number > 150)
		returning issue_key, task_key, task_id
	), attempts as (
		insert into workflow_task_attempts
			(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, s.task_key, s.task_id, gen_random_uuid(), case when $1 then 'HIDE' else 'HIST' end,
			'plan', 1, jsonb_build_object('role', v.role), i.created_at + v.starts * interval '1 hour'
		from slots s join issues i on i.key = s.issue_key
		cross join (values ('implementer',1),('reviewer',4)) v(role,starts)
		returning issue_key, id, task_id, started_at, task
	)
	insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
	select issue_key, id, 1, task_id, 'step', case when task->>'role' = 'implementer' then 1 else 2 end,
		1, 'fixture', gen_random_uuid(), started_at + interval '2 hours' from attempts`, hidden)
}

func checkSignProjectWindowWork(t *testing.T, q *store.Pool, viewer model.Viewer, wantTasks int) {
	t.Helper()
	for _, table := range []string{"issues", "workflow_task_slots", "workflow_task_attempts", "workflow_run_launches", "workflow_step_order", "workflow_nodes"} {
		signExec(t, q, "analyze "+table)
	}
	tx, err := q.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	recorded := &explaintest.RecordedTx{Tx: tx}
	asOf := time.Now()
	window, err := core.ReadFinishedTaskWindow(t.Context(), tx, viewer, "HIST", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != wantTasks {
		t.Errorf("found %d finished tasks, want %d", len(window), wantTasks)
	}
	for i, task := range window {
		if task.IssueKey != fmt.Sprintf("HIST-%d", 150-i) || task.TaskKey != "work" || task.FinishedAt.IsZero() {
			t.Errorf("unexpected task %d in the visible window: %+v", i, task)
		}
	}
	got, err := readIssueTaskSigns(t.Context(), recorded, viewer, "HIST", "", asOf,
		[]core.TaskForSigns{{Runs: []core.TaskSignRun{{Role: "implement", StartedAt: new(asOf.Add(-5 * time.Hour))}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d signs, want one", len(got))
	}
	slow := got[0].SlowFirstRunHours
	if wantTasks == 0 && slow != nil || wantTasks > 0 && (slow == nil || *slow != 5) {
		t.Errorf("with %d comparison tasks, the slow sign was %v", wantTasks, slow)
	}
	limits := map[string]float64{"issues": finishedWindowIssues}
	requireSignPlanWork(t, q, recorded.Holding(t, "l.ended_at as ended, r.id::text as receipt"), limits)
}

func TestIssueTaskSignsHistorySkipsGeneratedRetros(t *testing.T) {
	q := storetest.Open(t).Pool
	seedSignBenchmarkFinishedTasks(t, q)
	asOf := time.Now()
	tasks := []core.TaskForSigns{{Runs: []core.TaskSignRun{{Role: "implement", StartedAt: new(asOf.Add(-5 * time.Hour))}}}}
	check := func() {
		t.Helper()
		signs, err := readIssueTaskSigns(t.Context(), q, *model.ServerViewer, "COST", "COST-2001", asOf, tasks)
		if err != nil {
			t.Fatal(err)
		}
		if len(signs) != 1 || signs[0].SlowFirstRunHours == nil || *signs[0].SlowFirstRunHours != 5 {
			t.Fatalf("signs = %+v, want the five-hour first run to be slow", signs)
		}
	}
	check()
	const retroTask = "generated/retro/1/default/work"
	signExec(t, q, `with slots as (
		insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select key, $1 || n, $1 || n, $2::timestamptz - interval '1 hour'
		from issues cross join generate_series(1, 200) n where key = 'COST-2000'
		returning issue_key, task_key, task_id
	), attempts as (
		insert into workflow_task_attempts
			(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select issue_key, task_key, task_id, gen_random_uuid(), 'COST', 'plan', 1,
			jsonb_build_object('role', $3::text), $2::timestamptz - interval '2 hours'
		from slots returning issue_key, id, task_id
	)
	insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
	select issue_key, id, 1, task_id, $3, 0, 1, 'benchmark', gen_random_uuid(), $2::timestamptz - interval '1 hour'
	from attempts`, retroTask, asOf, workflowstore.StepKindRetro)
	var newer int
	if err := q.QueryRow(t.Context(), `select count(*) from workflow_task_slots
		where task_key like $1 and closed_at > (select max(closed_at) from workflow_task_slots where task_key = 'work')`,
		retroTask+"%").Scan(&newer); err != nil || newer != 200 {
		t.Fatalf("%d retros finished after the work tasks, want 200: %v", newer, err)
	}
	check()
}

func BenchmarkIssueTaskSignsRepositoryRead(b *testing.B) {
	q := seedSignScale(b)
	for _, scenario := range []string{"only_recent_counts", "case_folded_alias_attempts"} {
		if scenario == "case_folded_alias_attempts" {
			addSignScaleSpellings(b, q)
		}
		b.Run(scenario, func(b *testing.B) {
			recorded, tasks, asOf := readSignScale(b, q)
			for _, fragment := range []string{
				"regr_slope", "l.ended_at as ended, r.id::text as receipt", "e.payload->>'receipt' = w.receipt", "min(visible.created_at)",
			} {
				plan := explaintest.ExplainBuffered(b, b.Context(), q, recorded.Holding(b, fragment), "force_custom_plan", "text")
				b.Logf("%s:\n%s", fragment, plan)
			}
			for b.Loop() {
				if _, err := readIssueTaskSigns(b.Context(), recorded.Tx, *model.ServerViewer, "COST", "COST-2001", asOf, tasks); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestIssueTaskSignsCountChecksAgainstTheirWork(t *testing.T) {
	t.Parallel()
	q := storetest.Open(t).Pool
	signExec(t, q, `insert into projects (key, name, default_assignee) values ('SIG', 'Signs', 'alice')`)
	signExec(t, q, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('SIG-1', 'SIG', 1, 'Work', 'Z1', '{"kind":"user","id":"alice"}')`)
	left, redo, right, checker := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Now()
	signExec(t, q, `insert into workflow_task_slots (issue_key, task_key, task_id)
		select 'SIG-1', task, task from unnest(array['left','right','check']) task`)
	signExec(t, q, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		select 'SIG-1', id::uuid, task, task, gen_random_uuid(), 'SIG', 'plan', 1, jsonb_build_object('id', task)
		from unnest($1::text[], array['left','left','right','check']) as records(id, task)`, []string{left, redo, right, checker})
	signExec(t, q, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
		values ('SIG-1', $1::uuid, $2::uuid, true), ('SIG-1', $1::uuid, $3::uuid, true),
			('SIG-1', $1::uuid, $4::uuid, true)`, checker, left, redo, right)
	linked := core.TaskSignRun{ID: checker, Role: "review", Result: "failed", StartedAt: &at, FailedTargets: []string{left, redo}}
	tasks := []core.TaskForSigns{
		{Runs: []core.TaskSignRun{{ID: left, Role: "implement"}, {ID: redo, Role: "implement"}, {ID: "local-test", Role: "test", Result: "failed"}, {ID: "local-review", Role: "review", Result: "failed"}}},
		{Runs: []core.TaskSignRun{{ID: right, Role: "implement"}}},
		{Runs: []core.TaskSignRun{linked, linked}},
		{Runs: []core.TaskSignRun{{ID: "unlinked", Role: "test", Result: "failed"}}},
	}
	got, err := core.ReadIssueTaskSignFacts(t.Context(), q, "SIG-1", tasks)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{3, 0, 0, 1} {
		if count := got.SentBack(i); count != want {
			t.Errorf("task %d sent back %d times, want %d", i, count, want)
		}
	}
}

func TestIssueTaskSignsCapsExtremePullRatios(t *testing.T) {
	t.Parallel()
	q := storetest.Open(t).Pool
	signExec(t, q, `insert into projects (key, name, default_assignee) values ('RANGE', 'Range', 'alice')`)
	signExec(t, q, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('RANGE-1', 'RANGE', 1, 'Work', 'Z1', '{"kind":"user","id":"alice"}')`)
	signExec(t, q, `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select 'sample/steep', n, repeat('a',40), 'main', 'merged',
			now() - interval '1 day' - case when n = 50 then interval '10000 hours' else interval '6 minutes' end,
			now() - interval '1 day',
			array[case when n = 50 then 101 else 100 end,0,1]::bigint[], repeat('a',40), 'main'
		from generate_series(1,50) n`)
	var tasks []core.TaskForSigns
	for i, lines := range []int{1000, 50} {
		number := 500 + i
		signExec(t, q, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref)
			values ('sample/steep', $1, repeat('a',40), 'open', 'RANGE-1', 'main')`, number)
		signExec(t, q, `insert into pull_request_window_files
			(repo, number, head_sha, base_ref, files, unread, read_at, additions, deletions, changed_files)
			values ('sample/steep', $1, repeat('a',40), 'main', '{}', '', now(), $2, 0, 1)`, number, lines)
		tasks = append(tasks, core.TaskForSigns{Pulls: []delivery.PullRequestKey{{Repo: "sample/steep", Number: number}}})
	}
	got, err := readIssueTaskSigns(t.Context(), q, *model.ServerViewer, "RANGE", "RANGE-1", time.Now(), tasks)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].LargePulls) != 1 || math.Abs(math.Log(got[0].LargePulls[0].Ratio)-700) > 1e-12 {
		t.Errorf("large pull signs = %v, want one capped at exp(700)", got[0].LargePulls)
	}
	if len(got[1].LargePulls) != 0 {
		t.Errorf("small pull signs = %v, want none", got[1].LargePulls)
	}
}

func seedSignBenchmarkFinishedTasks(t testing.TB, q *store.Pool) {
	t.Helper()
	signExec(t, q, `insert into projects (key, name, default_assignee) values ('COST', 'Timeline cost', 'alice')`)
	signExec(t, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select 'COST-' || n, 'COST', n, 'Finished work',
			case when n % 4 = 2 then 'in_progress' else 'done' end,
			case when n % 4 <> 2 then created + interval '12 hours' end, created,
			'Z' || n, '{"kind":"user","id":"alice"}'
		from generate_series(1,2000) n
		cross join lateral (select now() - interval '1 day' - (2000 - n) * interval '1 minute') c(created)`)
	signExec(t, q, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('COST-2001', 'COST', 2001, 'Current issue', 'Z2001', '{"kind":"user","id":"alice"}')`)
	signExec(t, q, `insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select i.key, task, task, case when task = 'work' and i.number % 4 = 2 then i.created_at + interval '12 hours' end
		from issues i cross join unnest(array['work','check']) task
		where i.project_key = 'COST' and i.number % 2 = 0`)
	signExec(t, q, `insert into workflow_task_attempts
		(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, s.task_key, s.task_id, gen_random_uuid(), 'COST', 'plan', 1,
			jsonb_build_object('role', case when s.task_key = 'work' then 'implementer' else 'reviewer' end),
			i.created_at + case when s.task_key = 'work' then interval '4 hours' else interval '8 hours' end
		from workflow_task_slots s join issues i on i.key = s.issue_key where i.project_key = 'COST'`)
	signExec(t, q, `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select a.issue_key, a.id, 1, a.task_id, 'step', 1, 1, 'benchmark', gen_random_uuid()
		from workflow_task_attempts a where a.team_project = 'COST'`)
	signExec(t, q, `with receipts as (
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		select issue_key, id, 1, 'Finished the run', 'pass', '', '{}' from workflow_task_attempts where team_project = 'COST'
		returning id, issue_key, run_id
	) insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select r.issue_key, row_number() over (partition by r.issue_key order by r.run_id), 'workflow.report.accepted',
			'{"kind":"user","id":"alice"}', jsonb_build_object('receipt', r.id, 'run', r.run_id), false,
			a.started_at + case when a.task_key = 'work' then interval '3 hours' else interval '1 hour' end
		from receipts r join workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.run_id)`)
	signExec(t, q, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
		select check_run.issue_key, check_run.id, work_run.id, true
		from workflow_task_attempts check_run join workflow_task_attempts work_run using (issue_key)
		where check_run.team_project = 'COST' and check_run.task_key = 'check' and work_run.task_key = 'work'`)
	signExec(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', v.place,
				'role', v.role, 'started_at', i.created_at + v.starts * interval '1 hour',
				'ended_at', i.created_at + v.ends * interval '1 hour', 'result', 'passed'),
			i.closed_at, '{"kind":"session","id":"legion-daemon:COST"}', 0
		from issues i cross join (values (1,'implementer',4,7),(2,'reviewer',8,9)) v(place,role,starts,ends)
		where i.project_key = 'COST' and i.status = 'done' and i.number % 2 = 1`)
	signExec(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = 'COST'`)
	var native, positional, receipts int
	if err := q.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_slots where task_key = 'work'),
		(select count(*) from workflow_step_order where task = 'work'),
		(select count(*) from events where type = 'workflow.report.accepted')`).
		Scan(&native, &positional, &receipts); err != nil || native != 1000 || positional != 2000 || receipts != 2000 {
		t.Fatalf("fixture: %d native tasks, %d positional steps, %d accepted reports, error %v", native, positional, receipts, err)
	}
	for _, table := range []string{"issues", "workflow_task_slots", "workflow_task_attempts", "workflow_run_reports", "workflow_run_launches",
		"workflow_task_attempt_inputs", "workflow_nodes", "workflow_step_order", "events"} {
		signExec(t, q, "analyze "+table)
	}
}
