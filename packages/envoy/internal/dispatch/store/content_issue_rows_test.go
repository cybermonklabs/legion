package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func contentIssueChildrenKeyCase() rowSecurityKeyCase {
	tables := []string{"issue_external_links", "issue_role_holder_revisions", "issue_role_holders", "issue_role_session_holders", "issue_task_progress_rules"}
	return rowSecurityKeyCase{
		Name:              "issue-links-roles-and-task-stamps",
		Tables:            tables,
		MoveNotApplicable: "No request changes an issue's project, so a row below an issue keeps the project it was written with.",
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-1', 'https://example.test/old-writer', 'url')`)
			contentExec(t, database, `insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'implementer', 'legacy-worker')`)
			if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local legion.role_holders_by_session = 'on'`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `with published as (
					insert into issue_role_session_holders (issue_key, role, session, claim, works_step, daemon_proven)
					values ('KEYCASE-1', 'reviewer', 'modern-worker', 'modern-claim', true, true)
				) insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'reviewer', 'modern-worker')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			contentExec(t, database, `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('KEYCASE-1', 1, 'paragraph-task-markers-v1')`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `delete from issue_external_links where issue_key = 'KEYCASE-1'`)
			contentExec(t, database, `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-1', 'https://example.test/old-writer-updated', 'url')`)
			contentExec(t, database, `delete from issue_role_holders where issue_key = 'KEYCASE-1'`)
			contentExec(t, database, `insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'implementer', 'replacement-worker')`)
			contentExec(t, database, `insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'reviewer', 'modern-worker')`)
			contentExec(t, database, `update issue_role_session_holders set claim = 'modern-claim', works_step = true, daemon_proven = true where session = 'modern-worker'`)
			contentExec(t, database, `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('KEYCASE-1', 2, 'paragraph-task-markers-v1') on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			for _, table := range tables {
				contentWant(t, database, "select string_agg(distinct project_key, ',') from "+pgx.Identifier{"public", table}.Sanitize(), "SEEDA")
			}
			contentWant(t, database, `select claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where session = 'modern-worker'`, "modern-claim:true:true")
			legacy := "legacy-worker"
			if phase == "old-write" {
				legacy = "replacement-worker"
			}
			contentWant(t, database, `select session from issue_role_holders where role = 'implementer'`, legacy)
			contentWant(t, database, `select session || ':' || daemon_proven::text from issue_role_session_holders where role = 'implementer'`, legacy+":false")
		},
	}
}

func contentIssueTargetsKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:   "filing-fact-and-dependency-targets",
		Tables: []string{"issue_facts", "issue_filings", "issue_links"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
				('KEYCASE-3', 'GAMMA', 3, 'filing root', '00000000000000000003', '{"kind":"user","id":"carol"}'),
				('KEYCASE-4', 'BETA', 4, 'filer issue', '00000000000000000004', '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key) values ('ALPHA', 'KEYCASE-1', 'KEYCASE-3')`)
			contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key) values ('ALPHA', 'KEYCASE-1', '2026-01-02', 'implementer', 'KEYCASE-4', 'out_of_tree', 'KEYCASE-3')`)
			contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-2', 'blocked_by', 'KEYCASE-1')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key) values ('ALPHA', 'KEYCASE-1', 'KEYCASE-4') on conflict (project_key, issue_key) do update set root_key = excluded.root_key`)
			contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key) values ('ALPHA', 'KEYCASE-1', '2026-01-02', 'implementer', 'KEYCASE-2', 'out_of_tree', 'KEYCASE-4') on conflict (issue_key) do update set filer_issue = excluded.filer_issue, root_key = excluded.root_key`)
			contentExec(t, database, `delete from issue_links where issue_key = 'KEYCASE-2'`)
			contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-2', 'blocked_by', 'KEYCASE-3')`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key, work_hours, written_build) values ('ALPHA', 'KEYCASE-1', 'KEYCASE-3', 2, 'older-build') on conflict (project_key, issue_key) do update set work_hours = excluded.work_hours, written_build = excluded.written_build`)
			contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key, written_build) values ('ALPHA', 'KEYCASE-1', '2026-01-03', 'implementer', 'KEYCASE-4', 'out_of_tree', 'KEYCASE-3', 'older-build') on conflict (issue_key) do update set filed_at = excluded.filed_at, written_build = excluded.written_build`)
			contentExec(t, database, `delete from issue_links where issue_key = 'KEYCASE-2'`)
			contentExec(t, database, `insert into issue_links (issue_key, kind, target_key, created_at) values ('KEYCASE-2', 'blocked_by', 'KEYCASE-1', '2026-01-03')`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			facts, filings, target := "{GAMMA,SEEDA}", "{BETA,GAMMA,SEEDA}", "SEEDA"
			if phase == "moved" {
				facts, filings, target = "{BETA,SEEDA}", "{BETA,SEEDA,SEEDB}", "GAMMA"
			}
			contentWant(t, database, `select project_key || ':' || target_project_keys::text from issue_facts`, "ALPHA:"+facts)
			contentWant(t, database, `select project_key || ':' || target_project_keys::text from issue_filings`, "ALPHA:"+filings)
			contentWant(t, database, `select project_key || ':' || target_project_key from issue_links`, "SEEDB:"+target)
		},
	}
}

func TestFilingsKeepTheirFilerProjectAndProtectEveryNamedIssue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := contentIssueTargetsKeyCase()
	fixture.Seed(t, database)
	for _, row := range []struct {
		projects string
		want     int
	}{
		{"ALPHA,BETA,GAMMA,SEEDA", 1},
		{"BETA,GAMMA,SEEDA", 0},
		{"ALPHA,BETA,GAMMA", 0},
		{"ALPHA,GAMMA,SEEDA", 0},
		{"ALPHA,BETA,SEEDA", 0},
	} {
		t.Run(row.projects, func(t *testing.T) {
			var count int
			err := contentIssueRequest(t.Context(), database, row.projects, func(tx pgx.Tx) error {
				return tx.QueryRow(t.Context(), `select count(*) from issue_filings where project_key = 'ALPHA'`).Scan(&count)
			})
			if err != nil || count != row.want {
				t.Fatalf("reader of %s sees %d filings (%v), want %d", row.projects, count, err, row.want)
			}
		})
	}
	contentExec(t, database, `update issue_filings set issue_key = 'KEYCASE-2', filer_issue = '', root_key = ''`)
	contentWant(t, database, `select project_key || ':' || target_project_keys::text from issue_filings`, "ALPHA:{SEEDB}")
}

func TestLegacyRoleMirrorRunsAsTheRequestRoleWithoutLosingProofRules(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	var definer bool
	if err := database.Pool.QueryRow(t.Context(), `select prosecdef from pg_proc where oid = 'public.role_holders_mirror()'::regprocedure`).Scan(&definer); err != nil || definer {
		t.Fatalf("role mirror security definer=%t (%v), want invoker", definer, err)
	}
	for _, statement := range []string{
		`insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'implementer', 'legacy-worker')`,
		`update issue_role_session_holders set claim = 'proved-claim', works_step = true, daemon_proven = true where issue_key = 'KEYCASE-1'`,
		`update issue_role_holders set role = 'reviewer' where issue_key = 'KEYCASE-1'`,
	} {
		if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	contentWant(t, database, `select project_key || ':' || role || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders`, "SEEDA:reviewer::false:false")
	if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `delete from issue_role_holders where issue_key = 'KEYCASE-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select count(*)::text from issue_role_session_holders`, "0")
	if err := contentIssueRequest(t.Context(), database, "SEEDB", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'implementer', 'hidden-worker')`)
		return err
	}); err == nil {
		t.Fatal("a request inserted a holder of an unseen issue")
	}
	contentWant(t, database, `select count(*)::text from issue_role_holders`, "0")
	contentWant(t, database, `select count(*)::text from issue_role_session_holders`, "0")
}

func TestOrphanTaskRulesStayUnplacedAndCannotVouchForAnIssue(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261229080210)
	ctx := t.Context()
	contentExec(t, database, `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('MISSING-1', 1, 'older-rule')`)
	contentExec(t, database, `update issue_task_progress_rules set counted_version = 2 where issue_key = 'MISSING-1'`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("install protection over an existing orphan: %v", err)
	}
	seedContentProjects(t, database)
	metadata := rowSecurityMetadataOf(t, "issue_task_progress_rules")
	for _, phase := range []struct {
		name, key string
		misplaced int
	}{{"migrated", "-", 1}, {"filled", NobodyTarget, 0}} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.name == "filled" {
				if err := database.FillKeys(ctx, discardLog); err != nil {
					t.Fatalf("fill stored keys without resolving the orphan: %v", err)
				}
			}
			contentWant(t, database, `select counted_version::text || ':' || rule || ':' || coalesce(project_key, '-') from issue_task_progress_rules where issue_key = 'MISSING-1'`, "2:older-rule:"+phase.key)
			contentWant(t, database, "select ("+metadata.Complete+")::text from issue_task_progress_rules", strconv.FormatBool(phase.misplaced == 0))
			contentWant(t, database, "select count(*)::text from issue_task_progress_rules t where ("+metadata.Complete+") is distinct from true or t.project_key is distinct from (select key_project_key from ("+metadata.ExpectedKeys+") expected)", strconv.Itoa(phase.misplaced))
			var keys []string
			if err := contentIssueRequest(ctx, database, "SEEDA,SEEDB", func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select coalesce(array_agg(issue_key), '{}') from issue_task_progress_rules`).Scan(&keys)
			}); err != nil || len(keys) != 0 {
				t.Fatalf("restricted reader sees orphan rules %v (%v), want none", keys, err)
			}
			contentWant(t, database, `select count(*)::text from issues i join issue_task_progress_rules r on r.issue_key = i.key`, "0")
		})
	}
	contentExec(t, database, `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('MISSING-2', 1, 'older-rule')`)
	contentWant(t, database, `select project_key from issue_task_progress_rules where issue_key = 'MISSING-2'`, NobodyTarget)
	var foreignKeys []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(conname::text), '{}') from pg_constraint where conrelid = 'issue_task_progress_rules'::regclass and contype = 'f'`).Scan(&foreignKeys); err != nil || len(foreignKeys) != 0 {
		t.Fatalf("task-rule parent constraints = %v (%v), want none", foreignKeys, err)
	}
}

func TestIssueLinksRequireBothEndpointsAndReplaceTheirTargetProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-1', 'blocked_by', 'KEYCASE-2')`)
	require := func(projects string, want []string) {
		t.Helper()
		var targets []string
		if err := contentIssueRequest(t.Context(), database, projects, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `select coalesce(array_agg(target_key), '{}') from issue_links`).Scan(&targets)
		}); err != nil || !slices.Equal(targets, want) {
			t.Fatalf("reader of %s sees targets %v (%v), want %v", projects, targets, err, want)
		}
	}
	require("SEEDA,SEEDB", []string{"KEYCASE-2"})
	require("SEEDA", []string{})
	require("SEEDB", []string{})
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-3', 'GAMMA', 3, 'replacement blocker', '00000000000000000003', '{"kind":"user","id":"carol"}')`)
	contentExec(t, database, `delete from issue_links where issue_key = 'KEYCASE-1' and kind = 'blocked_by' and target_key <> 'KEYCASE-3'`)
	contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-1', 'blocked_by', 'KEYCASE-3')`)
	contentWant(t, database, `select project_key || ':' || target_project_key from issue_links`, "SEEDA:GAMMA")
	require("SEEDA,SEEDB", []string{})
	require("GAMMA,SEEDA", []string{"KEYCASE-3"})
}

func TestExternalLinkRequestsKeepTheirServerCheckReadObligations(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	closeTheLaterTables(t, database, "check_states_owed")
	seedContentProjects(t, database)
	if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-1', 'https://github.com/example/one/pull/71', 'url')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireOwedOnce := func() {
		t.Helper()
		contentWant(t, database, `select string_agg(distinct issue_key, ',') from check_states_owed where issue_key = 'KEYCASE-1'`, "KEYCASE-1")
		contentExec(t, database, `delete from check_states_owed`)
	}
	requireOwedOnce()
	if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
		requireClosedToRequest(t, tx, "check_states_owed")
		_, err := tx.Exec(t.Context(), `delete from issue_external_links where issue_key = 'KEYCASE-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireOwedOnce()
}

func contentIssueRequest(ctx context.Context, database *Store, projects string, read func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: strings.Split(projects, ",")}); err != nil {
			return err
		}
		return read(tx)
	})
}

func asCredential(ctx context.Context, tx pgx.Tx, person, project string) error {
	var sees []string
	if err := tx.QueryRow(ctx, `select array_agg(key) from projects`).Scan(&sees); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		return err
	}
	return SetViewer(ctx, tx, Viewer{Person: person, HeldTo: project, Sees: sees, Open: true})
}

func contentCredentialWrite(t *testing.T, database *Store, person, project, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := asCredential(ctx, tx, person, project); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, statement, args...)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("changed %d rows, want one", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("write as %s with the credential of %q: %s: %v", person, project, statement, err)
	}
}

func TestIssueLinksRequireBothEndpointsWhenTargetLinkIsReplaced(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-1', 'blocked_by', 'KEYCASE-2')`)
	require := func(projects string, want []string) {
		t.Helper()
		var targets []string
		if err := contentIssueRequest(t.Context(), database, projects, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `select coalesce(array_agg(target_key), '{}') from issue_links`).Scan(&targets)
		}); err != nil || !slices.Equal(targets, want) {
			t.Fatalf("reader of %s sees targets %v (%v), want %v", projects, targets, err, want)
		}
	}
	require("SEEDA,SEEDB", []string{"KEYCASE-2"})
	require("SEEDA", []string{})
	require("SEEDB", []string{})
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-3', 'GAMMA', 3, 'replacement blocker', '00000000000000000003', '{"kind":"user","id":"carol"}')`)
	contentExec(t, database, `delete from issue_links where issue_key = 'KEYCASE-1' and kind = 'blocked_by' and target_key <> 'KEYCASE-3'`)
	contentExec(t, database, `insert into issue_links (issue_key, kind, target_key) values ('KEYCASE-1', 'blocked_by', 'KEYCASE-3')`)
	contentWant(t, database, `select project_key || ':' || target_project_key from issue_links`, "SEEDA:GAMMA")
	require("SEEDA,SEEDB", []string{})
	require("GAMMA,SEEDA", []string{"KEYCASE-3"})
}
