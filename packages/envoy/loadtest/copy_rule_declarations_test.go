package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const copyTargetOwnerRows = `
insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden project', 'fixture@example.invalid', 'private');
insert into issues (key, project_key, number, title, created_by, rank)
values ('HIDDEN-1', 'HIDDEN', 1, 'Hidden issue', '{"kind":"user","id":"fixture@example.invalid"}', '00000001');
insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
values ('10000000-0000-4000-8000-000000000003', 'HIDDEN-1', 'HIDDEN', 'spec', 'Hidden.md', 'doc', true, '{"kind":"user","id":"fixture@example.invalid"}');
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ('issue', 'FILL-1', 'issue', 'author', 'live', now(), '{"kind":"user","id":"fixture@example.invalid"}', 0)
on conflict (kind, id) do update set visibility = excluded.visibility;
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
select key, gen_random_uuid(), 1, 'task-1', 'implement', 0, 1, 'fixture-session', gen_random_uuid() from issues;
insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
select issue_key, run_id, launch, 'Task text', 'plan-of-' || issue_key, 1 from workflow_run_launches;
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
select issue_key, run_id, launch, 'Report', 'pass', '', '{}' from workflow_run_launches;
insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
select 'fixture', issue_key, 'digest', 'fixture-session', id, convert_to('{}', 'UTF8') from workflow_run_reports;
insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included, accepted_attempt, accepted_report)
select 'acme/app', 'reported', 'head', 'merge', true, run_id, id from workflow_run_reports;
insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
values ('acme/app', 'reported', 'head', 'merge', true);
insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
select a.issue_key, a.issue_key, a.id, 'check-1', 1, 'digest', 'verify', repeat(n::text, 40), 'pass', '{"kind":"user","id":"fixture@example.invalid"}'
from artifacts a cross join generate_series(1, 2) n where a.is_primary and a.issue_key is not null;
insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
select (array_agg(id order by commit_sha desc))[1], (array_agg(id order by commit_sha))[1], 'Fixture', '{}', '{}', '{"kind":"user","id":"fixture@example.invalid"}'
from check_results group by issue_key;
insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
select 'plan', 'plan-of-' || key, 'plan', 'project', 'live', now(), '{"kind":"user","id":"fixture@example.invalid"}', 0 from issues;
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
select 'plan', 'plan-of-' || key, 'part_of', 'issue', key, now(), '{"kind":"user","id":"fixture@example.invalid"}', 0 from issues;
insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id)
select 'plan-of-' || key, 1, '{}', '{}', 1 from issues;
insert into doc_room_state (artifact_id) select id from artifacts where issue_key is not null on conflict do nothing;
insert into doc_room_state (artifact_id, removed, removed_at) values ('10000000-0000-4000-8000-000000000404', true, now());`

var copyOpenInventory []string

func openTargetServer(t *testing.T) *store.Store {
	t.Helper()
	database := openFillCompatibilityDatabase(t, "f860341")
	applyNewerMigrations(t, database, "testdata/person-answers/*.up.sql")
	applyNewerMigrations(t, database, "testdata/target-server/*.up.sql")
	applyStepOrderMigrations(t, database)
	return database
}

// TestCopyRulesFitTheTargetServer holds copyRules to the schema of the target server, Dispatch
// 62.8.0 (4a975a39f108a781a84707f06cb64d76455ab0c6): the migrated database of an earlier build of
// it, with the tables and columns that its later migrations add. Every table and column has a
// class, and no rule names one that neither that server nor this branch's newest schema holds,
// except for the open entries of copyOpenInventory, which it holds to the letter. The scrub
// updates a row by its rule's PKCols, so those are the table's primary key, or the columns of a
// unique constraint where it has none. A row keyed by a pull request, and by no report or attempt
// of an issue, is kept once, since a replica owns no pull request. Each column that names a row,
// an event or a session is mapped for a replica, and the insert of a replica gives each column the
// server requires. A row is private through the report, the document, the check result or the plan
// it names, in a private project or on an issue its author alone reads, and a row that names none
// of them is not.
func TestCopyRulesFitTheTargetServer(t *testing.T) {
	t.Parallel()
	target := openTargetServer(t)
	meta, err := loadCopyTableMeta(t.Context(), target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("classes", func(t *testing.T) {
		branch := openStepOrderSchema(t)
		branchMeta, err := loadCopyTableMeta(t.Context(), branch.Pool)
		if err != nil {
			t.Fatal(err)
		}
		cols := map[string][]schemaColumn{}
		for _, schema := range []map[string]*copyTableMeta{meta, branchMeta} {
			for table, held := range schema {
				for _, c := range held.Columns {
					if !slices.ContainsFunc(cols[table], func(known schemaColumn) bool { return known.Name == c.Name }) {
						cols[table] = append(cols[table], schemaColumn{Table: table, Name: c.Name, UDTName: c.UDT, Generated: c.Generated})
					}
				}
			}
		}
		roots := copyPartitionRoots(t, target)
		maps.Copy(roots, copyPartitionRoots(t, branch))
		if failures := copyRuleInventoryFailures(slices.Sorted(maps.Keys(cols)), cols, roots, true); !slices.Equal(failures, copyOpenInventory) {
			t.Fatalf("copy rule inventory failures (%d):\n%s\nwant the open ones (%d):\n%s", len(failures), strings.Join(failures, "\n"),
				len(copyOpenInventory), strings.Join(copyOpenInventory, "\n"))
		}
	})
	t.Run("primary keys", func(t *testing.T) {
		rows, err := target.Pool.Query(t.Context(), `select c.relname::text, array_agg(a.attname::text order by a.attname)
			from pg_index x join pg_class c on c.oid = x.indrelid
			join pg_attribute a on a.attrelid = c.oid and a.attnum = any(x.indkey::int2[])
			where c.relnamespace = 'public'::regnamespace and x.indisunique and x.indpred is null and x.indexprs is null and x.indnkeyatts = x.indnatts
			group by c.relname, x.indexrelid having bool_and(a.attnotnull)`)
		if err != nil {
			t.Fatal(err)
		}
		unique := map[string][][]string{}
		var name string
		var columns []string
		if _, err := pgx.ForEachRow(rows, []any{&name, &columns}, func() error {
			unique[name] = append(unique[name], slices.Clone(columns))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, table := range slices.Sorted(maps.Keys(meta)) {
			named := slices.Sorted(slices.Values(copyRules[table].PKCols))
			key := slices.Sorted(slices.Values(meta[table].PK))
			keyed := slices.Equal(named, key) || len(key) == 0 && slices.ContainsFunc(unique[table], func(columns []string) bool { return slices.Equal(named, columns) })
			if len(named) > 0 && !keyed {
				t.Errorf("the copy rule of %s names the key %v, and the server's primary key is %v", table, named, key)
			}
		}
	})
	t.Run("pull requests", func(t *testing.T) {
		for _, table := range slices.Sorted(maps.Keys(meta)) {
			rule := copyRules[table]
			keyedBy := func(columns []string) bool {
				return slices.ContainsFunc(meta[table].PK, func(name string) bool { return slices.Contains(columns, name) })
			}
			numbered := slices.ContainsFunc(meta[table].PK, func(name string) bool { return strings.HasPrefix(meta[table].column(name).UDT, "int") })
			if rule.replicated() && keyedBy(rule.RepoCols) && numbered && !keyedBy(rule.UUIDCols) {
				t.Errorf("%s holds one row for a pull request, and each replica repeats it", table)
			}
		}
	})
	t.Run("references", func(t *testing.T) {
		mapped := 0
		for _, table := range slices.Sorted(maps.Keys(meta)) {
			rule := copyRules[table]
			if !rule.replicated() {
				continue
			}
			named := slices.Concat(rule.KeyCols, rule.UUIDCols, rule.IDCols, rule.ActorCols, rule.TopicCols, rule.TargetCols, rule.EventIDCols)
			for _, c := range meta[table].Columns {
				if c.Generated || !slices.Contains(named, c.Name) {
					continue
				}
				if expr, ok := columnExpr(table, rule, c); !ok || expr == "t."+quoteIdent(c.Name) {
					t.Errorf("%s.%s (%s) names a row, an event or a session, and each replica keeps its source's", table, c.Name, c.UDT)
					continue
				}
				mapped++
			}
		}
		if mapped == 0 {
			t.Fatal("no reference column was mapped, so the test reads nothing")
		}
	})
	t.Run("required columns", func(t *testing.T) {
		rows, err := target.Pool.Query(t.Context(), `select table_name::text, column_name::text from information_schema.columns
			where table_schema = 'public' and is_nullable = 'NO' and column_default is null and is_identity = 'NO' and is_generated = 'NEVER'
			order by 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		var table, column string
		if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error {
			rule := copyRules[table]
			if !rule.replicated() {
				return nil
			}
			if _, ok := columnExpr(table, rule, meta[table].column(column)); !ok {
				t.Errorf("%s.%s has no default, and the insert of a replica leaves it out", table, column)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("private owners", func(t *testing.T) {
		if _, err := target.Pool.Exec(t.Context(), copyTargetOwnerRows, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("write the owned rows: %v", err)
		}
		for _, c := range []struct{ table, issue string }{
			{"workflow_launch_task_texts", `select t.issue_key`},
			{"workflow_run_report_acceptances", `select r.issue_key from workflow_run_reports r where r.id = t.receipt_id`},
			{"workflow_merge_inclusions", `select r.issue_key from workflow_run_reports r where r.id = t.accepted_report`},
			{"doc_room_state", `select a.issue_key from artifacts a where a.id = t.artifact_id`},
			{"check_result_supersessions", `select r.issue_key from check_results r where r.id = t.later_result_id`},
			{"workflow_plan_cancellation_answers", `select o.to_id from workflow_tuples o where o.from_kind = t.plan_kind and o.from_id = t.plan_id and o.kind = 'part_of'`},
		} {
			where, err := scrubWhereClause(copyRules[c.table])
			if err != nil {
				t.Errorf("%s: %v", c.table, err)
				continue
			}
			rows, err := target.Pool.Query(t.Context(), fmt.Sprintf(`select coalesce((%s), 'no issue') from %s t where %s order by 1`,
				c.issue, quoteIdent(c.table), where), []string{"HIDDEN"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the private rows of %s: %v", c.table, err)
			}
			if want := []string{"FILL-1", "HIDDEN-1"}; !slices.Equal(got, want) {
				t.Errorf("the private rows of %s are those of %v, want those of %v", c.table, got, want)
			}
		}
	})
}

func copyPartitionRoots(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname::text, root.relname::text
		from pg_class c join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{}
	var partition, root string
	if _, err := pgx.ForEachRow(rows, []any{&partition, &root}, func() error {
		roots[partition] = root
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return roots
}

const copyTargetTeamIssueRows = `
insert into projects (key, name, default_assignee, visibility) values
	('HIDDEN', 'Hidden project', 'fixture@example.invalid', 'private'), ('TEAM', 'Team project', 'fixture@example.invalid', 'public');
insert into issues (key, project_key, number, title, created_by, rank)
select p.key || '-' || n, p.key, n, 'Fixture issue', '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0')
from projects p cross join generate_series(1, 2) n where p.key in ('HIDDEN', 'TEAM');
insert into workflow_task_slots (issue_key, task_key, task_id)
values ('FILL-1', 'default/build', 'build'), ('HIDDEN-1', 'default/build', 'build'), ('HIDDEN-2', 'default/build', 'build');
insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
select s.issue_key, s.task_key, s.task_id, gen_random_uuid(), team, 'plan', 1,
	jsonb_build_object('id', 'build', 'text', 'Quokka plan', 'team_issue', team || '-2', 'child_issue', team || '-1')
from workflow_task_slots s join (values ('FILL-1', 'TEAM'), ('HIDDEN-1', 'TEAM'), ('HIDDEN-2', 'HIDDEN')) of_team (issue_key, team) using (issue_key);`

// TestATaskAttemptNamesItsReplicasTeamIssue scrubs and multiplies by 3 three task attempts that the
// team of an issue runs: one of a public issue, one of a private issue, and one whose team is of the
// private project too. A launch's stop boundary is read from the events of its attempt's team issue
// (record_launch_team_lifecycle), so each replica's attempt names the team issue and the child issue
// of that replica, under the private project's new key. The private attempts keep both keys through
// the scrub, which replaces their prose.
func TestATaskAttemptNamesItsReplicasTeamIssue(t *testing.T) {
	t.Parallel()
	const table = "workflow_task_attempts"
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(ctx, copyTargetTeamIssueRows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the attempts of another issue's team: %v", err)
	}
	types, err := loadColumnTypes(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := scrubTableTextCols(ctx, target.Pool, table, copyRules[table], types[table], []string{"HIDDEN"}, 7, nil); err != nil {
		t.Fatalf("scrub the private attempts: %v", err)
	}
	ids, err := scrubPrivateIDs(ctx, target, []string{"HIDDEN"}, nil, 7, nil)
	if err != nil {
		t.Fatalf("rename the private project: %v", err)
	}
	hidden := ids.keys["HIDDEN"]
	if hidden == "" || hidden == "HIDDEN" {
		t.Fatalf("the scrub renamed the private project to %q, want a made-up key", hidden)
	}
	meta, err := loadCopyTableMeta(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: target.Pool, copyID: "team-issue"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: target, progress: progress, rec: &copyRecord{Multiple: 3}, meta: meta}
	if err := mp.maps(ctx, []string{table}); err != nil {
		t.Fatalf("map the replicas' keys: %v", err)
	}
	task, ok := columnExpr(table, copyRules[table], meta[table].column("task"))
	if !ok {
		t.Fatal("the insert of a replica leaves out the attempt's task")
	}
	for r, want := range []string{
		"FILL-1 TEAM-2 TEAM-1 true, HIDDEN-1 TEAM-2 TEAM-1 false, HIDDEN-2 HIDDEN-2 HIDDEN-1 false",
		"FILL-1 TEAM-4 TEAM-3 true, HIDDEN-1 TEAM-4 TEAM-3 false, HIDDEN-2 HIDDEN-4 HIDDEN-3 false",
		"FILL-1 TEAM-6 TEAM-5 true, HIDDEN-1 TEAM-6 TEAM-5 false, HIDDEN-2 HIDDEN-6 HIDDEN-5 false",
	} {
		want = strings.ReplaceAll(want, "HIDDEN", hidden)
		var got string
		if err := target.Pool.QueryRow(ctx, fmt.Sprintf(`select string_agg(concat_ws(' ', t.issue_key, c.task->>'team_issue', c.task->>'child_issue',
				(c.task->>'text' = 'Quokka plan')::text), ', ' order by t.issue_key)
			from %s t cross join lateral (select %s as task) c`, quoteIdent(table), task), r).Scan(&got); err != nil {
			t.Fatalf("read the attempts of replica %d: %v", r, err)
		}
		if got != want {
			t.Errorf("replica %d holds the attempts (issue, team issue, child issue, source's prose) %q, want %q", r, got, want)
		}
	}
}

const copyTargetCIFailureRows = `
insert into workflow_task_failure_rounds (issue_key, inputs, members, failed, reports)
select issue_key, '{}', '{}', '{}', '{}' from workflow_task_attempts where issue_key in ('FILL-1', 'HIDDEN-1');
insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial, job_name)
select a.issue_key, a.id, a.id, r.id, 'acme/app', 'abcdef01', '1', 1, 'billing party'
from workflow_task_attempts a join workflow_task_failure_rounds r using (issue_key);`

// TestAPrivateCIFailuresJobNameIsReplaced gives a public and a private issue a CI failure of a job
// that a person named. The copy replaces the job's name on the private issue and keeps the other.
func TestAPrivateCIFailuresJobNameIsReplaced(t *testing.T) {
	t.Parallel()
	const table = "workflow_task_ci_failures"
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(ctx, copyTargetTeamIssueRows+copyTargetCIFailureRows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the CI failures: %v", err)
	}
	types, err := loadColumnTypes(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if rule := copyRules[table]; len(rule.TextCols) > 0 {
		if err := scrubTableTextCols(ctx, target.Pool, table, rule, types[table], []string{"HIDDEN"}, 7, nil); err != nil {
			t.Fatalf("scrub the private failure: %v", err)
		}
	}
	var public, private string
	if err := target.Pool.QueryRow(ctx, `select max(job_name) filter (where issue_key = 'FILL-1'), max(job_name) filter (where issue_key = 'HIDDEN-1')
		from workflow_task_ci_failures`).Scan(&public, &private); err != nil {
		t.Fatal(err)
	}
	if public != "billing party" {
		t.Errorf("the public issue's job is named %q, want billing party", public)
	}
	if private == "" || strings.Contains(private, "billing") || strings.Contains(private, "party") {
		t.Errorf("the private issue's job is named %q, want made-up words", private)
	}
}

const copyTargetBranchRows = `
insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden project', 'fixture@example.invalid', 'private');
insert into issues (key, project_key, number, title, created_by, rank, repo)
values ('HIDDEN-1', 'HIDDEN', 1, 'Hidden issue', '{"kind":"user","id":"fixture@example.invalid"}', '00000001', 'hidden-org/app');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
select key, gen_random_uuid(), 1, 'task-1', 'implement', 0, 1, 'fixture-session', gen_random_uuid() from issues where key in ('FILL-1', 'HIDDEN-1');
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
select issue_key, run_id, launch, 'Report', 'pass', '', '{}' from workflow_run_launches where issue_key in ('FILL-1', 'HIDDEN-1');
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key) values
	('hidden-org/app', 1, 'abcdef01', 'hidden/one', 'quokkabase/quokkaline', 'open', 'HIDDEN-1'),
	('hidden-org/app', 2, 'abcdef02', 'hidden/two', 'quokkabase/quokkaline', 'open', null),
	('acme/app', 3, 'abcdef03', 'plain/topic', 'plain/line', 'open', 'FILL-1');
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values
	('hidden-org/app', 'quokkabase/quokkaline', 'abcdef04', '{}', now()), ('acme/app', 'plain/line', 'abcdef05', '{}', now());
insert into repository_default_branches (repo, default_branch, read_at) select repo, default_branch, read_at from merge_window_repositories;
insert into workflow_task_readiness_repositories (repo) values ('hidden-org/app');
insert into workflow_task_readiness_base_tips (repo, base_ref, observed_at) select repo, default_branch, read_at from merge_window_repositories;
insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
select h.issue_key, r.id, h.repo, h.number, h.base_ref, 'abcdef06', h.head_sha from pull_request_heads h join workflow_run_reports r using (issue_key);
insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_branch)
select repo, number, issue_key, 'default/build', base_ref from pull_request_heads where issue_key is not null;`

// TestAPrivateRepositorysBranchHasOneName names one branch of a private repository in each column
// that a rule declares to hold a branch (BranchCols), and in the repository's pull requests, one of
// which no issue owns. The copy gives the branch one made-up name in all of them, and the server's
// own trigger brings the old name back nowhere. A public repository's branch stays as it was.
func TestAPrivateRepositorysBranchHasOneName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(ctx, copyTargetBranchRows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the branches: %v", err)
	}
	repos, err := scrubPrivateRepositories(ctx, target, []string{"HIDDEN"}, 7, nil)
	if err != nil {
		t.Fatalf("rename the private repository: %v", err)
	}
	if len(repos) != 1 || repos[0].old != "hidden-org/app" {
		t.Fatalf("the copy renames the repositories %v, want hidden-org/app alone", repos)
	}
	if _, err := scrubPrivateIDs(ctx, target, []string{"HIDDEN"}, repos, 7, nil); err != nil {
		t.Fatalf("rename the private words: %v", err)
	}
	var name string
	if err := target.Pool.QueryRow(ctx, `select base_ref from pull_request_heads where repo = $1 and number = 1`, repos[0].new).Scan(&name); err != nil {
		t.Fatal(err)
	}
	var unmapped []string
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		for _, column := range slices.Sorted(maps.Keys(copyRules[table].BranchCols)) {
			held := func(repo string) []string {
				rows, err := target.Pool.Query(ctx, fmt.Sprintf(`select distinct %s from %s where %s = $1 order by 1`,
					quoteIdent(column), quoteIdent(table), quoteIdent(copyRules[table].BranchCols[column])), repo)
				if err != nil {
					t.Fatal(err)
				}
				branches, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the branches of %s.%s: %v", table, column, err)
				}
				return branches
			}
			if name == "quokkabase/quokkaline" || !slices.Equal(held(repos[0].new), []string{name}) {
				unmapped = append(unmapped, table+"."+column)
			}
			if got := held("acme/app"); !slices.Equal(got, []string{"plain/line"}) {
				t.Errorf("%s.%s names the public repository's branches %q, want plain/line alone", table, column, got)
			}
		}
	}
	if len(unmapped) > 0 {
		t.Fatalf("the copy has no branch map for %v: a private repository's branch needs one made-up name in them and in its pull requests", unmapped)
	}
}

// TestTheCopyRefusesARepositoryColumnItsTableLacks renames a repository column, as a server's
// migration can. The copy would neither find a private repository in the renamed column nor replace
// it there, so each step that reads the private repositories refuses and names the column its rule
// asks for.
func TestTheCopyRefusesARepositoryColumnItsTableLacks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	types, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	repositories := func() error {
		_, err := scrubPrivateRepositories(ctx, database, []string{}, 7, nil)
		return err
	}
	if _, err := database.Pool.Exec(ctx, `alter table repo_projects rename column repo to repository`); err != nil {
		t.Fatal(err)
	}
	for name, step := range map[string]func() error{
		"repositories": repositories,
		"paths":        func() error { return scrubPrivatePaths(ctx, database.Pool, types, []string{}, 7, nil) },
	} {
		if err := step(); err == nil || !strings.Contains(err.Error(), "[repo_projects.repo]") {
			t.Errorf("the %s step on a repo_projects without its column repo = %v, want a refusal naming repo_projects.repo alone", name, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `alter table repo_projects rename column repository to repo`); err != nil {
		t.Fatal(err)
	}
	if err := repositories(); err != nil {
		t.Errorf("the repositories step refuses the schema its rules name: %v", err)
	}
}

// TestPrivateCodeOwnersFilesAreCountedByLines counts the lines of the code owners files whose
// repositories the copy renamed, and of no other.
func TestPrivateCodeOwnersFilesAreCountedByLines(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values
		($1, 'abcdef01', 'CODEOWNERS', e'* @one\n/docs @two\n', '', now()),
		($2, 'abcdef02', 'CODEOWNERS', '* @one', '', now()),
		('private-org/app', 'abcdef03', 'CODEOWNERS', e'* @one\n/a @two\n/b @three\n', '', now())`,
		copyRepositoryImage(7, "hidden-org/app", 0), copyRepositoryImage(7, "hidden-org/tool", 0)); err != nil {
		t.Fatal(err)
	}
	got, err := privateCodeOwnerLines(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 2}; !slices.Equal(got, want) {
		t.Errorf("the private repositories' code owners files hold %v lines, want %v", got, want)
	}
}
