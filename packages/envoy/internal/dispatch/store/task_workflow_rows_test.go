package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func taskWorkflowKeyCases() []rowSecurityKeyCase {
	mutable := []string{
		"workflow_task_slots", "workflow_task_attempts", "workflow_task_failure_rounds",
		"workflow_task_ci_failures", "workflow_task_waits", "workflow_people_waits", "workflow_task_attempt_keys",
	}
	inserted := []string{
		"workflow_launch_task_texts",
		"workflow_task_attempt_inputs", "workflow_task_take_requests", "workflow_task_defects",
		"workflow_task_imports", "workflow_task_import_continuations", "workflow_run_report_refusals",
	}
	verifyIssues := func(tables []string) func(*testing.T, *Store, string) {
		return func(t *testing.T, database *Store, phase string) {
			want := "SEEDA,SEEDB"
			if phase == "moved" {
				want = "SEEDB"
			}
			for _, table := range tables {
				contentWant(t, database, "select string_agg(distinct project_key, ',' order by project_key) from public."+table, want)
			}
			if phase == "seed" {
				contentWant(t, database, `select string_agg(issue_key, ',' order by issue_key) from workflow_review_checks_owed`, "SEEDA-1,SEEDB-2")
			}
		}
	}
	moveIssues := func(tables []string) func(*testing.T, *Store) {
		return func(t *testing.T, database *Store) {
			dropRowConstraints(t, database)
			for _, table := range tables {
				if table == "workflow_task_attempt_keys" {
					continue
				}
				contentExec(t, database, "delete from public."+table+" where issue_key = 'SEEDB-2'")
				contentExec(t, database, "update public."+table+" set issue_key = 'SEEDB-2' where issue_key = 'SEEDA-1'")
			}
		}
	}
	return []rowSecurityKeyCase{
		{
			Name: "task-issue-rows", Tables: mutable, Seed: seedTaskWorkflowIssueRows,
			Move:          moveIssues(mutable),
			WriteOldNever: map[string]string{"workflow_task_attempt_keys": "its trigger writes a row again only once an attempt gets another name, plan or team, and no writer gives it one"},
			WriteOld: func(t *testing.T, database *Store) {
				contentExec(t, database, `
					update workflow_task_slots set readiness_revision = readiness_revision + 1;
					update workflow_task_attempts set task = jsonb_set(task, '{revoked_by_fold}', 'true');
					update workflow_task_failure_rounds set released = members;
					update workflow_task_ci_failures set fix = source;
					update workflow_task_waits set ended_at = clock_timestamp();
					update workflow_people_waits set acknowledged_event = 2`)
			},
			Verify: verifyIssues(mutable),
		},
		{
			Name: "inserted-task-issue-rows", Tables: inserted, Seed: seedTaskWorkflowIssueRows,
			Move:                  moveIssues(inserted),
			WriteOldNotApplicable: "The writers in task_custody.go, task_rounds.go, task_import.go and workflow_reports.go insert these records; no production UPDATE of an existing row was found.",
			Verify:                verifyIssues(inserted),
		},
		{
			Name: "report-acceptance-parent", Tables: []string{"workflow_run_report_acceptances"},
			Seed: func(t *testing.T, database *Store) {
				seedTaskWorkflowIssueRows(t, database)
				contentExec(t, database, `insert into workflow_run_launches
					(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					values ('SEEDB-2', md5('moved attempt')::uuid, 2, 'task', 'implementer', 0, 1, 'worker', md5('second binding')::uuid)`)
				contentExec(t, database, `insert into workflow_run_report_acceptances
					(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
					values ('worker', 'accepted', 'digest', 'worker', md5('receipt SEEDA-1')::uuid, '{}'::bytea)`)
			},
			Move: func(t *testing.T, database *Store) {
				contentExec(t, database, `update workflow_run_report_acceptances set receipt_id = md5('receipt SEEDB-2')::uuid`)
				contentWant(t, database, `select project_key from workflow_run_report_acceptances`, "SEEDB")
				contentExec(t, database, `update workflow_run_report_acceptances set receipt_id = md5('receipt SEEDA-1')::uuid`)
				contentWant(t, database, `select project_key from workflow_run_report_acceptances`, "SEEDA")
				contentExec(t, database, `update workflow_run_reports
					set issue_key = 'SEEDB-2', run_id = md5('moved attempt')::uuid, launch = 2
					where id = md5('receipt SEEDA-1')::uuid`)
			},
			WriteOldNotApplicable: "keepAcceptance inserts a retained answer; no production writer updates it. The Move deliberately exercises the schema-permitted parent replacement, not a production report move.",
			Verify: func(t *testing.T, database *Store, phase string) {
				want := "SEEDA"
				if phase == "moved" {
					want = "SEEDB"
				}
				contentWant(t, database, `select project_key from workflow_run_report_acceptances`, want)
			},
		},
		{
			Name: "plan-cancellation-answer-parent", Tables: []string{"workflow_plan_cancellation_answers"},
			Seed: func(t *testing.T, database *Store) {
				seedTaskWorkflowProjects(t, database)
				contentExec(t, database, `insert into workflow_nodes
					(kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('plan', 'task-plan', 'plan', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
				contentExec(t, database, `insert into workflow_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('plan', 'task-plan', 'part_of', 'issue', 'SEEDA-1', now(), '{"kind":"user","id":"carol"}', 0)`)
				contentExec(t, database, `insert into workflow_plan_cancellation_answers
					(plan_id, plan_version, request_body, answer, event_id)
					values ('task-plan', 1, '{}', '{}', 1)`)
				contentExec(t, database, `insert into workflow_nodes
					(kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('plan', 'other-task-plan', 'plan', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
				contentExec(t, database, `insert into workflow_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('plan', 'other-task-plan', 'part_of', 'issue', 'SEEDB-2', now(), '{"kind":"user","id":"carol"}', 0)`)
			},
			Move: func(t *testing.T, database *Store) {
				contentExec(t, database, `update workflow_plan_cancellation_answers set plan_id = 'other-task-plan'`)
				contentWant(t, database, `select project_key from workflow_plan_cancellation_answers`, "SEEDB")
				contentExec(t, database, `update workflow_plan_cancellation_answers set plan_id = 'task-plan'`)
				contentWant(t, database, `select project_key from workflow_plan_cancellation_answers`, "SEEDA")
				contentExec(t, database, `insert into workflow_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('plan', 'task-plan', 'part_of', 'issue', 'SEEDB-2', now(), '{"kind":"user","id":"carol"}', 0)`)
			},
			WriteOldNotApplicable: "plans.go inserts a new answer for a plan version and does not update a retained answer.",
			Verify: func(t *testing.T, database *Store, phase string) {
				want := "SEEDA"
				if phase == "moved" {
					want = "SEEDB"
				}
				contentWant(t, database, `select project_key from workflow_plan_cancellation_answers`, want)
				contentWant(t, database, `select plan_kind from workflow_plan_cancellation_answers`, "plan")
			},
		},
		{
			Name: "project-repository-identity", Tables: []string{"project_repository_ids"},
			Seed: func(t *testing.T, database *Store) {
				seedTaskWorkflowProjects(t, database)
				contentExec(t, database, `insert into project_repository_ids (project, repo) values ('SEEDA', 'acme/tasks')`)
				contentExec(t, database, `insert into repository_default_branches (repo, default_branch, read_at) values ('acme/tasks', 'main', now())`)
			},
			MoveNotApplicable: "project is the original non-null row identity; the writer only fills a missing repository_id.",
			WriteOld: func(t *testing.T, database *Store) {
				contentExec(t, database, `update project_repository_ids set repository_id = 1 where repository_id is null`)
			},
			Verify: func(t *testing.T, database *Store, _ string) {
				contentWant(t, database, `select project from project_repository_ids`, "SEEDA")
				contentWant(t, database, `select target_project_keys::text || ':' || source_rule_required::text from repository_default_branches`, "{}:true")
			},
		},
		taskWorkflowRepositoryKeyCase("workflow_task_pull_requests"),
		taskWorkflowRepositoryKeyCase("workflow_task_carried_heads"),
		taskWorkflowRepositoryKeyCase("workflow_task_readiness_repositories"),
	}
}

func seedTaskWorkflowProjects(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name, default_assignee)
		values ('SEEDA', 'seed alpha', 'carol'), ('SEEDB', 'seed beta', 'carol')`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by, repo)
		values ('SEEDA-1', 'SEEDA', 1, 'source', '00000000000000000001', '{"kind":"user","id":"carol"}', 'acme/tasks'),
			('SEEDB-2', 'SEEDB', 2, 'target', '00000000000000000002', '{"kind":"user","id":"carol"}', 'acme/tasks')`)
}

func seedTaskWorkflowIssueRows(t *testing.T, database *Store) {
	t.Helper()
	seedTaskWorkflowProjects(t, database)
	contentExec(t, database, `
		insert into workflow_task_slots (issue_key, task_key, task_id)
		select key, 'default/task', 'task' from issues;
		insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		select i.key, md5(prefix || i.key)::uuid, 'default/task', 'task', md5('team ' || i.key)::uuid,
			i.project_key, 'plan ' || i.key, 1, '{"role":"reviewer"}'::jsonb
		from issues i cross join (values ('attempt '), ('fix ')) held(prefix);
		update workflow_task_slots set attempt = md5('attempt ' || issue_key)::uuid;
		insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
		select key, md5('fix ' || key)::uuid, md5('attempt ' || key)::uuid, false from issues;
		insert into workflow_task_take_requests
			(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt)
		select key, md5('take ' || key)::uuid, 'default/task', md5('team ' || key)::uuid,
			project_key, 1, md5('attempt ' || key)::uuid from issues;
		insert into workflow_task_failure_rounds (issue_key, id, inputs, members, failed, reports)
		select key, md5('round ' || key)::uuid, array[md5('attempt ' || key)::uuid],
			array[md5('attempt ' || key)::uuid], array[md5('attempt ' || key)::uuid],
			array[md5('receipt ' || key)::uuid] from issues;
		insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial)
		select key, md5('attempt ' || key)::uuid, md5('fix ' || key)::uuid, md5('round ' || key)::uuid,
			'acme/tasks', repeat('a', 40), 'unit', 1 from issues;
		insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		select key, md5('attempt ' || key)::uuid, 1, 'task', 'reviewer', 0, 1,
			'worker', md5('binding ' || key)::uuid, jsonb_build_object('repository', 'acme/tasks', 'revision', repeat('a', 40)) from issues;
		insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
		select issue_key, run_id, launch, 'the task', 'plan ' || issue_key, 1 from workflow_run_launches;
		insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
		select md5('receipt ' || key)::uuid, key, md5('attempt ' || key)::uuid, 1,
			'done', 'pass', repeat('a', 40), '{}', 'waiting' from issues;
		insert into workflow_task_defects (issue_key, attempt, receipt)
		select key, md5('attempt ' || key)::uuid, md5('receipt ' || key)::uuid from issues;
		insert into workflow_task_imports (issue_key, import_id, contents)
		select key, md5('import ' || key)::uuid, '{}' from issues;
		insert into workflow_task_import_continuations (issue_key, run_id, contents)
		select key, md5('attempt ' || key)::uuid, '{}' from issues;
		insert into workflow_task_waits (issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at)
		select key, md5('wait ' || key)::uuid, md5('attempt ' || key)::uuid, 1,
			'worker', 'a response', now() + interval '1 minute', now() from issues;
		insert into workflow_people_waits (issue_key, id, ask_id, ask_revision, declaration_event)
		select key, md5('people wait ' || key)::uuid, md5('ask ' || key)::uuid, 1, 1 from issues;
		insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		select key, 'refused', 'digest', key, md5('attempt ' || key)::uuid, 1,
			'worker', 409, 'refused', 'a retained refusal' from issues`)
}

func taskWorkflowRepositoryKeyCase(table string) rowSecurityKeyCase {
	fixture := rowSecurityKeyCase{
		Name: "task-repository-" + table, Tables: []string{table},
		Seed: func(t *testing.T, database *Store) {
			seedTaskWorkflowIssueRows(t, database)
			storePullRequest(t, database, "acme/tasks", 7, "SEEDA-1", false)
			contentExec(t, database, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
				values ('acme/tasks', 7, 'SEEDA-1', 'default/task')`)
			contentExec(t, database, `insert into workflow_task_carried_heads
				(issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
				values ('SEEDA-1', md5('receipt SEEDA-1')::uuid, 'acme/tasks', 7, 'main', repeat('b', 40), repeat('a', 40))`)
			contentExec(t, database, `insert into repository_default_branches (repo, default_branch, read_at)
				values ('acme/tasks', 'main', now())`)
			contentExec(t, database, `insert into workflow_task_readiness_repositories (repo) values ('acme/tasks')`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "{}:true:false"
			if table == "workflow_task_pull_requests" || table == "workflow_task_carried_heads" {
				want = "{SEEDA}:false:false"
				if phase == "moved" {
					want = "{SEEDA,SEEDB}:false:false"
				}
			}
			contentWant(t, database, "select target_project_keys::text || ':' || source_rule_required::text || ':' || words_unread::text from public."+table, want)
		},
	}
	if table == "workflow_task_pull_requests" || table == "workflow_task_carried_heads" {
		fixture.Move = func(t *testing.T, database *Store) {
			contentExec(t, database, `insert into issue_external_links (issue_key, url, kind)
				values ('SEEDB-2', 'https://github.com/acme/tasks/pull/7', 'url')`)
			settleItems(t, database)
		}
	} else {
		fixture.MoveNotApplicable = "These rows name no pull request and keep empty targets and a required source rule; project visibility and repository naming change the policy's answer without changing these stored keys."
	}
	switch table {
	case "workflow_task_carried_heads":
		fixture.WriteOld = func(t *testing.T, database *Store) {
			contentExec(t, database, `update workflow_task_carried_heads set joined_withdrawn = true`)
		}
	case "repository_default_branches":
		fixture.WriteOld = func(t *testing.T, database *Store) {
			contentExec(t, database, `update repository_default_branches set read_at = read_at + interval '1 second'`)
		}
	case "workflow_task_pull_requests":
		fixture.WriteOldNotApplicable = "bindTaskPull inserts a permanent binding with ON CONFLICT DO NOTHING; no production UPDATE of a binding was found."
	case "workflow_task_readiness_repositories":
		fixture.WriteOldNotApplicable = "ConfigureTaskReadinessRepositories deletes absent repositories and inserts missing ones; it never updates an existing row."
	}
	return fixture
}

func TestATaskRowNeedsItsParents(t *testing.T) {
	t.Parallel()
	for _, fixture := range taskWorkflowKeyCases() {
		t.Run(fixture.Name, func(t *testing.T) {
			database := openTestStore(t)
			for _, name := range fixture.Tables {
				if !RowSecurityClasses[name].installed() {
					t.Fatalf("%s has no installed key class", name)
				}
			}
			fixture.Seed(t, database)
			requireRowSecurityExpectedKeys(t, database, fixture.Tables)
			fixture.Verify(t, database, "seed")
			if fixture.Move != nil {
				fixture.Move(t, database)
				requireRowSecurityExpectedKeys(t, database, fixture.Tables)
				fixture.Verify(t, database, "moved")
			}
		})
	}
	t.Run("missing parents", func(t *testing.T) {
		database := openTestStore(t)
		seedTaskWorkflowIssueRows(t, database)
		for _, tc := range []struct{ table, statement string }{
			{"workflow_task_slots", `insert into workflow_task_slots (issue_key, task_key, task_id) values ('MISSING-1', 'bad', 'bad')`},
			{"workflow_run_report_acceptances", `insert into workflow_run_report_acceptances
    (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
    values ('worker', 'bad', 'digest', 'worker', '00000000-0000-4000-8000-999999999999', '{}'::bytea)`},
			{"workflow_plan_cancellation_answers", `insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id)
    values ('missing-plan', 1, '{}', '{}', 1)`},
		} {
			if _, err := database.Pool.Exec(t.Context(), tc.statement); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
				t.Errorf("%s without its parent: %v, want SQLSTATE 23503", tc.table, err)
			}
		}
		dropRowConstraints(t, database)
		for _, table := range []string{
			"workflow_launch_task_texts", "workflow_task_attempt_keys",
			"workflow_task_slots", "workflow_task_attempts", "workflow_task_attempt_inputs", "workflow_task_take_requests",
			"workflow_task_failure_rounds", "workflow_task_ci_failures", "workflow_task_defects", "workflow_task_imports",
			"workflow_task_import_continuations", "workflow_task_waits", "workflow_people_waits", "workflow_run_report_refusals",
		} {
			installStamps(t, database, table)
			contentExec(t, database, "delete from "+table+" where issue_key = 'SEEDB-2'")
			contentExec(t, database, "update "+table+" set issue_key = 'MISSING-1'")
			contentWant(t, database, "select string_agg(distinct project_key, ',') from "+table, "!")
		}
		installStamps(t, database, "workflow_run_report_acceptances")
		contentExec(t, database, `insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
			values ('worker', 'missing', 'digest', 'worker', '00000000-0000-4000-8000-999999999999', '{}'::bytea)`)
		contentWant(t, database, `select project_key from workflow_run_report_acceptances`, "!")
		installStamps(t, database, "workflow_plan_cancellation_answers")
		contentExec(t, database, `insert into workflow_plan_cancellation_answers
			(plan_id, plan_version, request_body, answer, event_id) values ('missing-plan', 1, '{}', '{}', 1)`)
		contentWant(t, database, `select project_key from workflow_plan_cancellation_answers`, "!")
	})
}

func TestEveryTaskWorkflowKeyCanBeSelectedForAFill(t *testing.T) {
	t.Parallel()
	var keyed, ruled []string
	for _, fixture := range taskWorkflowKeyCases() {
		for _, name := range fixture.Tables {
			table := RowSecurityClasses[name]
			if table.installed() && table.Keyed() && !table.View {
				keyed = append(keyed, name)
			}
			if table.SourceRule {
				ruled = append(ruled, name)
			}
		}
	}
	slices.Sort(keyed)
	slices.Sort(ruled)
	want := []string{"project_repository_ids", "repository_default_branches", "workflow_launch_task_texts", "workflow_people_waits", "workflow_plan_cancellation_answers", "workflow_run_report_acceptances", "workflow_run_report_refusals", "workflow_task_attempt_inputs", "workflow_task_attempt_keys", "workflow_task_attempts", "workflow_task_carried_heads", "workflow_task_ci_failures", "workflow_task_defects", "workflow_task_failure_rounds", "workflow_task_import_continuations", "workflow_task_imports", "workflow_task_pull_requests", "workflow_task_readiness_repositories", "workflow_task_slots", "workflow_task_take_requests", "workflow_task_waits"}
	if !slices.Equal(keyed, want) {
		t.Errorf("fill-eligible tables %v, want %v", keyed, want)
	}
	if !slices.Equal(ruled, []string{"repository_default_branches", "workflow_task_carried_heads", "workflow_task_pull_requests", "workflow_task_readiness_repositories"}) {
		t.Errorf("source-rule fill tables %v", ruled)
	}
}

func TestTaskWorkflowRepositoryFixturesHoldTheirSubjects(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.OpenRepositories, storedrowstest.ClosedRepositories)
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{"workflow_task_pull_requests", "workflow_task_carried_heads", "repository_default_branches", "workflow_task_readiness_repositories"}
	for _, table := range tables {
		rows, err := database.Pool.Query(t.Context(), storedrowstest.NumbersSQL(table))
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		var name string
		var number int
		if _, err := pgx.ForEachRow(rows, []any{&name, &number}, func() error {
			got = append(got, number)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if want := world.Held(table); len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s holds subjects %v, want %v", table, got, want)
		}
	}
	requireRowSecurityExpectedKeys(t, database, tables)
}

func proveTaskWorkflowRestampOrder(t *testing.T, ordered bool) {
	t.Helper()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	fixture := taskWorkflowRepositoryKeyCase("workflow_task_carried_heads")
	fixture.Seed(t, database)
	contentExec(t, database, `insert into workflow_task_carried_heads
		(issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
		values ('SEEDA-1', md5('receipt SEEDA-1')::uuid, 'acme/tasks', 7, 'main', repeat('b', 40), repeat('0', 40))`)
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes["workflow_task_carried_heads"]
	table.OrdersRestamp = ordered
	classes["workflow_task_carried_heads"] = table
	installPropagation(t, database, classes)
	hold := `select from workflow_task_carried_heads where head_sha = repeat($1, 40) for no key update`
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, hold, "0"); err != nil {
		t.Fatal(err)
	}
	mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
		"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
		if _, err := mover.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	moved := startRowSecurityStatement(t, ctx, mover, `insert into issue_external_links (issue_key, url, kind)
		values ('SEEDB-2', 'https://github.com/acme/tasks/pull/7', 'url');
		select public.settle_pull_request_item_claim_marks('acme/tasks', 7)`)
	if err, early := awaitBlockedBy(t, database, holderPID, moverPID, moved); early {
		t.Fatalf("the claim change did not wait for the first carried head: %v", err)
	}
	_, holderErr := holder.Exec(ctx, hold, "a")
	if holderErr == nil {
		holderErr = holder.Commit(ctx)
	} else if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	moveErr := testwait.Receive(t, "the claim change after the carried-head holder ends", moved)
	if moveErr == nil {
		moveErr = mover.Commit(ctx)
	}
	if !ordered {
		if !ReadSQLState(holderErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(moveErr).Is(pgerrcode.DeadlockDetected) {
			t.Fatalf("the two did not deadlock: the holder %v, the claim change %v", holderErr, moveErr)
		}
		return
	}
	if holderErr != nil || moveErr != nil {
		t.Fatalf("the two cannot both finish: the holder %v, the claim change %v", holderErr, moveErr)
	}
	contentWant(t, database, `select string_agg(target_project_keys::text, ',' order by head_sha) from workflow_task_carried_heads`, "{SEEDA,SEEDB},{SEEDA,SEEDB}")
}
