package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestDeliveryRowSecurityMigrationMatchesRegistry(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name   string
		path   string
		render func() (string, error)
	}{
		{
			name:   "delivery-operational",
			path:   "migrations/20261226065701_delivery_operational_row_security.up.sql",
			render: func() (string, error) { return RowSecuritySettledDeliverySQL(deliveryMigrationRegistry) },
		},
		{
			name:   "repository-mapping",
			path:   "migrations/20261226065702_retained_repository_mapping_row_security.up.sql",
			render: func() (string, error) { return RowSecurityRepositoryMappingSQL(repositoryMappingMigrationRegistry) },
		},
	} {
		t.Run(stage.name, func(t *testing.T) {
			rendered, err := stage.render()
			if err != nil {
				t.Fatal(err)
			}
			matchContentMigration(t, stage.path, rendered)
		})
	}
}

func TestDeliveryRowSecurityRenderingIgnoresLaterActivation(t *testing.T) {
	original := cloneRowSecurityClasses(RowSecurityClasses)
	t.Cleanup(func() {
		clear(RowSecurityClasses)
		maps.Copy(RowSecurityClasses, original)
	})
	stages := []struct {
		name   string
		render func() (string, error)
	}{
		{"content", RowSecurityContentSQL},
		{"graph", RowSecurityGraphSQL},
		{"live", RowSecurityLiveSQL},
		{"delivery", func() (string, error) { return RowSecuritySettledDeliverySQL(deliveryMigrationRegistry) }},
		{"repository-mapping", func() (string, error) { return RowSecurityRepositoryMappingSQL(repositoryMappingMigrationRegistry) }},
	}
	render := func() []string {
		t.Helper()
		out := make([]string, len(stages))
		for index, stage := range stages {
			var err error
			out[index], err = stage.render()
			if err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	before := render()
	RegisterRowSecuritySurface(RowSecurityClasses, "relationships")
	after := render()
	for index, stage := range stages {
		if before[index] != after[index] {
			t.Errorf("later relationship activation changed the fixed %s migration", stage.name)
		}
	}
}

// laterActivatedRelations get their keys and policies from migrations of their own after the delivery stage, so the
// delivery registry holds them as activated and the stage's SQL names none of them.
var laterActivatedRelations = []string{
	"issue_folds", "issue_last_event", "issues_never_appended", "search_builtin_ranking", "search_word_counts",
	"search_word_projects", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports",
}

func TestDeliveryRowSecurityRendererActivatesOnlySettledRelations(t *testing.T) {
	t.Parallel()
	rendered, err := RowSecuritySettledDeliverySQL(deliveryMigrationRegistry)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range laterActivatedRelations {
		if strings.Contains(rendered, name) {
			t.Errorf("the delivery stage names %s, which a later migration activates", name)
		}
	}
	classes := cloneRowSecurityClasses(deliveryMigrationRegistry)
	activateDeliveryRowSecurity(classes)
	for name, table := range classes {
		if table.Surface == "relationships" {
			settled := slices.Contains(graphRowSecurityRelations, name) || slices.Contains(deliveryRowSecurityRelations, name) ||
				slices.Contains(laterActivatedRelations, name)
			if table.Activated != settled {
				t.Errorf("%s is activated=%t in the fixed delivery registry, want %t", name, table.Activated, settled)
			}
			continue
		}
		if before := deliveryMigrationRegistry[name]; table.Activated != before.Activated || table.Unkeyed != before.Unkeyed {
			t.Errorf("%s of surface %s changed stored-protection state: before=(activated=%t, unkeyed=%t), after=(activated=%t, unkeyed=%t)",
				name, table.Surface, before.Activated, before.Unkeyed, table.Activated, table.Unkeyed)
		}
	}
	for _, name := range deliveryRowSecurityRelations {
		if classes[name].Unkeyed || !classes[name].Activated {
			t.Errorf("%s holds no stored protection in the fixed delivery registry", name)
		}
	}
}

func TestDeliveryRowSecurityRelationsCarryCanonicalPolicies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	relationshipCatalog(t, database, deliveryRowSecurityRelations)
	for _, name := range deliveryRowSecurityRelations {
		if RowSecurityClasses[name].View {
			continue
		}
		t.Run(name, func(t *testing.T) {
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
			if err != nil {
				t.Fatal(err)
			}
			tx := relationshipProbeTransaction(t, database)
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			if err != nil {
				t.Fatal(err)
			}
			for _, difference := range differences {
				t.Error(difference)
			}
		})
	}
}

func TestDeliveryRowSecurityServerTablesRefuseRequestReadsAndWrites(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	names := []string{
		"delivery_changes_pending", "delivery_session_group_members", "delivery_session_groups", "delivery_settings",
		"merge_bot_judgements", "merge_bot_marks", "merge_bot_outcome_claims", "merge_bot_staging_claims",
		"merge_bot_staging_prefixes", "merge_bot_tree_claims", "merge_window_passes", "merge_window_queues",
		"pull_request_deploys", "pull_request_texts",
	}
	relationshipSeed(t, database, names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			relation := pgx.Identifier{"public", name}.Sanitize()
			var row []byte
			var first string
			var held bool
			if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(t),
				(select attname::text from pg_attribute where attrelid = $1::regclass and attnum > 0 and not attisdropped order by attnum limit 1),
				has_table_privilege('dispatch_app', $1, 'SELECT, INSERT, UPDATE, DELETE')
				from `+relation+` t limit 1`, "public."+name).Scan(&row, &first, &held); err != nil {
				t.Fatal(err)
			}
			if held {
				t.Error("the request role holds a right on a table that is closed to it")
			}
			for _, viewer := range []relationshipPolicyCase{
				{name: "full", person: "reader", open: true},
				{name: "limited", person: "party"},
				{name: "unset", unset: true},
			} {
				t.Run(viewer.name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					relationshipGrantRequestRights(t, tx, name)
					relationshipSetViewer(t, tx, viewer)
					var count int
					if err := tx.QueryRow(t.Context(), `select count(*) from `+relation).Scan(&count); err != nil || count != 0 {
						t.Fatalf("request read %d rows, want none: %v", count, err)
					}
					column := pgx.Identifier{first}.Sanitize()
					for _, statement := range []string{
						`update ` + relation + ` set ` + column + ` = ` + column,
						`delete from ` + relation,
					} {
						tag, err := tx.Exec(t.Context(), statement)
						if err != nil || tag.RowsAffected() != 0 {
							t.Fatalf("request write affected %d rows, want none: %v", tag.RowsAffected(), err)
						}
					}
					_, err := tx.Exec(t.Context(), `insert into `+relation+` overriding system value select * from jsonb_populate_record(null::`+relation+`, $1::jsonb)`, row)
					if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
						t.Fatalf("request insert answered %v, want SQLSTATE 42501", err)
					}
				})
			}
		})
	}
}

func TestDeliveryRowSecurityKeepsExistingLoginAccess(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	names := slices.DeleteFunc(slices.Clone(deliveryRowSecurityRelations), func(name string) bool { return RowSecurityClasses[name].View })
	relationshipSeed(t, database, names)
	parent := t
	for _, limited := range []bool{false, true} {
		name := "dump"
		if limited {
			name = "read"
		}
		t.Run(name, func(t *testing.T) {
			role := "delivery_" + name + "_" + randomDatabaseSuffix(t)
			quotedRole := pgx.Identifier{role}.Sanitize()
			graphRelationshipExec(t, database.Pool, `create role `+quotedRole+` nologin nosuperuser nobypassrls`)
			parent.Cleanup(func() { dropRoleAfterTestDatabase(parent, database, role) })
			graphRelationshipExec(t, database.Pool, `grant `+quotedRole+` to current_user with set true;
				grant usage on schema public to `+quotedRole+`; grant select on all tables in schema public to `+quotedRole)
			if limited {
				graphRelationshipExec(t, database.Pool, `grant `+LimitedReaderRole+` to `+quotedRole)
			}
			for _, relation := range names {
				query := `select coalesce(array_agg(to_jsonb(t)::text order by to_jsonb(t)::text), '{}') from ` + pgx.Identifier{"public", relation}.Sanitize() + ` t`
				var want, got []string
				if err := database.Pool.QueryRow(t.Context(), query).Scan(&want); err != nil {
					t.Fatal(err)
				}
				tx := relationshipProbeTransaction(t, database)
				graphRelationshipExec(t, tx, `set local role `+quotedRole)
				if err := tx.QueryRow(t.Context(), query).Scan(&got); err != nil || !slices.Equal(got, want) {
					t.Errorf("%s rows = %v, want %v: %v", relation, got, want, err)
				}
				_ = tx.Rollback(t.Context())
			}
		})
	}
}

func TestDeliveryViewsRequireTheirCallersSourcePrivileges(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into pull_request_heads (repo, number, head_sha, state)
		values ('acme/delivery-view', 951, 'delivery-view-head', 'open');
		insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug,
			check_suite_id, status, html_url, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (951, 951, 'acme/delivery-view', 'delivery-view-head', 'view-check', 1, 'view-app', 0,
			'in_progress', 'https://example.com/check', now(), now(), 1, 1, 'delivery-view');
		insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, received_at)
		values ('acme/delivery-view', 951, 'delivery-view-head', 'check_run', 951, '', 1, 'delivery-view', 1, 1, now());
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/delivery-view', 951, 'delivery-view-head', 'main', '{view.go}', '', now());
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ('acme/delivery-view', 951, 'delivery-view-head', '{}', '{}');
	`)
	role := "delivery_view_" + randomDatabaseSuffix(t)
	quotedRole := pgx.Identifier{role}.Sanitize()
	graphRelationshipExec(t, database.Pool, `create role `+quotedRole+` nologin nosuperuser nobypassrls`)
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, role) })
	graphRelationshipExec(t, database.Pool, `grant `+quotedRole+` to current_user with set true;
		grant usage on schema public to `+quotedRole+`; grant select on all tables in schema public to `+quotedRole)
	for _, view := range []struct{ name, source string }{
		{"ci_receipt_uncovered", "ci_receipt_debts"},
		{"ci_repair_needs", "ci_check_runs"},
		{"merge_window_current_file_lists", "pull_request_window_files"},
		{"pull_request_serving_window_checks", "pull_request_window_checks"},
	} {
		t.Run(view.name, func(t *testing.T) {
			query := `select count(*) from ` + pgx.Identifier{"public", view.name}.Sanitize() + ` where repo = 'acme/delivery-view'`
			var count int
			if err := database.Pool.QueryRow(t.Context(), query).Scan(&count); err != nil || count != 1 {
				t.Fatalf("owner view control returned %d rows, want one: %v", count, err)
			}
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `set local role `+quotedRole)
			if err := tx.QueryRow(t.Context(), query).Scan(&count); err != nil || count != 1 {
				t.Fatalf("granted view caller returned %d rows, want one: %v", count, err)
			}
			graphRelationshipExec(t, tx, `reset role`)
			graphRelationshipExec(t, tx, `revoke select on `+pgx.Identifier{"public", view.source}.Sanitize()+` from `+quotedRole)
			graphRelationshipExec(t, tx, `set local role `+quotedRole)
			if err := tx.QueryRow(t.Context(), query).Scan(&count); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("view without source privilege answered %v, want SQLSTATE 42501", err)
			}
		})
	}
}

func TestDeliveryMaintenanceTriggersKeepRequestWritesAndPrivateStorage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email) values ('delivery-maintainer');
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Maintenance', 'delivery-maintainer');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SURFACE-951', 'SURFACE', 951, 'Maintained', '{"kind":"user","id":"delivery-maintainer"}', 'a');
	`)
	for _, test := range []struct {
		name, function, destination, statement string
	}{
		{"facts", "issue_facts_changed", "delivery_changes_pending",
			`insert into issue_facts (project_key, issue_key) values ('SURFACE', 'SURFACE-951')`},
		{"filings", "issue_filings_changed", "delivery_changes_pending",
			`insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
			 values ('SURFACE', 'SURFACE-951', now(), 'controller', 'by_the_controller')`},
		{"prefixes", "merge_bot_index_staging_prefixes", "merge_bot_staging_prefixes",
			`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha)
			 values ('acme/maintenance', '00000000-0000-4000-8000-000000000955',
			 '00000000-0000-4000-8000-000000000956', 'base',
			 '[{"number":951,"head":"maintenance-head"}]', '[]', 'built')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, control := range []bool{false, true} {
				name := "owner-trigger"
				if control {
					name = "invoker-control"
				}
				t.Run(name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					relationshipGrantRequestRights(t, tx, test.destination)
					if control {
						graphRelationshipExec(t, tx, `alter function public.`+test.function+`() security invoker`)
					}
					var before int
					if err := tx.QueryRow(t.Context(), `select count(*) from public.`+test.destination).Scan(&before); err != nil {
						t.Fatal(err)
					}
					relationshipSetViewer(t, tx, relationshipPolicyCase{person: "delivery-maintainer", open: true})
					if _, err := tx.Exec(t.Context(), test.statement); control {
						if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
							t.Fatalf("invoker trigger write = %v, want SQLSTATE 42501", err)
						}
						return
					} else if err != nil {
						t.Fatalf("permitted source write failed: %v", err)
					}
					var role string
					var rows int
					if err := tx.QueryRow(t.Context(), `select current_user::text, (select count(*) from public.`+
						test.destination+`)`).Scan(&role, &rows); err != nil || role != RequestRole || rows != 0 {
						t.Fatalf("request after maintenance: role=%q rows=%d error=%v", role, rows, err)
					}
					graphRelationshipExec(t, tx, `reset role`)
					if err := tx.QueryRow(t.Context(), `select count(*) from public.`+test.destination).Scan(&rows); err != nil || rows != before+1 {
						t.Fatalf("maintenance rows=%d, want %d: %v", rows, before+1, err)
					}
					for _, signature := range []string{
						test.function + "()",
						"delivery_change_log_pending(text,text,text,text,timestamptz,timestamptz)",
					} {
						var requestCanCall, readerCanCall bool
						if err := tx.QueryRow(t.Context(), `select has_function_privilege('dispatch_app', $1, 'execute'),
							has_function_privilege($2, $1, 'execute')`, "public."+signature, LimitedReaderRole).
							Scan(&requestCanCall, &readerCanCall); err != nil || requestCanCall || readerCanCall {
							t.Fatalf("%s executable by request=%t read-login=%t: %v", signature, requestCanCall, readerCanCall, err)
						}
					}
				})
			}
		})
	}
}
