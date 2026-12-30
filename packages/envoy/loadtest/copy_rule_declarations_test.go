package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
select issue_key, run_id, launch, 'Report', 'pass', '', '{}' from workflow_run_launches;
insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
select 'fixture', issue_key, 'digest', 'fixture-session', id, convert_to('{}', 'UTF8') from workflow_run_reports;
insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included, accepted_attempt, accepted_report)
select 'acme/app', 'reported', 'head', 'merge', true, run_id, id from workflow_run_reports;
insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
values ('acme/app', 'reported', 'head', 'merge', true);
insert into doc_room_state (artifact_id) select id from artifacts where issue_key is not null on conflict do nothing;
insert into doc_room_state (artifact_id, removed, removed_at) values ('10000000-0000-4000-8000-000000000404', true, now());`

// TestCopyRulesFitTheTargetServer holds copyRules to the schema of the target server, restored from
// its own migrated database. Every table and column has a class, and no rule names one that neither
// that server nor this branch's newest schema holds. The scrub updates a row by its rule's PKCols,
// so those are the table's primary key. Each column that names a row, an event or a session is
// mapped for a replica, a branch aside, since every replica shares its repository's branches, and
// the insert of a replica gives each column the server requires. A row is private through the
// report or the document it names, in a private project or on an issue its author alone reads, and
// a row that names neither is not.
func TestCopyRulesFitTheTargetServer(t *testing.T) {
	t.Parallel()
	target := openFillCompatibilityDatabase(t, "f860341")
	meta, err := loadCopyTableMeta(t.Context(), target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("classes", func(t *testing.T) {
		branch := openPersonAnswersSchema(t)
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
		if failures := copyRuleInventoryFailures(slices.Sorted(maps.Keys(cols)), cols, roots, true); len(failures) > 0 {
			t.Fatalf("copy rule inventory failures (%d):\n%s", len(failures), strings.Join(failures, "\n"))
		}
	})
	t.Run("primary keys", func(t *testing.T) {
		for _, table := range slices.Sorted(maps.Keys(meta)) {
			named := slices.Sorted(slices.Values(copyRules[table].PKCols))
			if key := slices.Sorted(slices.Values(meta[table].PK)); len(named) > 0 && !slices.Equal(named, key) {
				t.Errorf("the copy rule of %s names the key %v, and the server's primary key is %v", table, named, key)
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
				if c.Generated || copyBranchColumn(table, c.Name) || !slices.Contains(named, c.Name) {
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
			{"workflow_run_report_acceptances", `select r.issue_key from workflow_run_reports r where r.id = t.receipt_id`},
			{"workflow_merge_inclusions", `select r.issue_key from workflow_run_reports r where r.id = t.accepted_report`},
			{"doc_room_state", `select a.issue_key from artifacts a where a.id = t.artifact_id`},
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
insert into workflow_task_slots (issue_key, task_key, task_id) values ('FILL-1', 'default/build', 'build'), ('HIDDEN-1', 'default/build', 'build');
insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
select issue_key, task_key, task_id, gen_random_uuid(), 'TEAM', 'plan', 1, '{"id":"build","text":"Quokka plan","team_issue":"TEAM-2","child_issue":"TEAM-1"}'
from workflow_task_slots where issue_key in ('FILL-1', 'HIDDEN-1');`

// TestATaskAttemptNamesItsReplicasTeamIssue scrubs and multiplies by 3 two task attempts that the
// team of another issue runs, one of a public issue and one of a private issue. A launch's stop
// boundary is read from the events of its attempt's team issue (record_launch_team_lifecycle), so
// each replica's attempt names the team issue and the child issue of that replica. The private
// attempt keeps both keys through the scrub, which replaces its prose.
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
		t.Fatalf("scrub the private attempt: %v", err)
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
		"FILL-1 TEAM-2 TEAM-1 true, HIDDEN-1 TEAM-2 TEAM-1 false",
		"FILL-1 TEAM-4 TEAM-3 true, HIDDEN-1 TEAM-4 TEAM-3 false",
		"FILL-1 TEAM-6 TEAM-5 true, HIDDEN-1 TEAM-6 TEAM-5 false",
	} {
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
