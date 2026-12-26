package store

import (
	"io/fs"
	"maps"
	"slices"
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
			name:   "session-member",
			path:   "migrations/20261226062633_delivery_session_member_row_security.up.sql",
			render: func() (string, error) { return RowSecuritySessionMemberSQL(sessionMemberMigrationRegistry) },
		},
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
			held, err := fs.ReadFile(Migrations(), stage.path)
			if err != nil {
				t.Fatal(err)
			}
			if string(held) != rendered {
				t.Fatalf("the fixed %s migration differs from the canonical renderer", stage.name)
			}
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
		{"session-member", func() (string, error) { return RowSecuritySessionMemberSQL(sessionMemberMigrationRegistry) }},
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

func TestDeliveryRowSecurityRendererActivatesOnlySettledRelations(t *testing.T) {
	t.Parallel()
	classes := cloneRowSecurityClasses(deliveryMigrationRegistry)
	activateDeliveryRowSecurity(classes)
	for name, table := range classes {
		if table.Surface == "relationships" {
			settled := slices.Contains(graphRowSecurityRelations, name) || slices.Contains(deliveryRowSecurityRelations, name)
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
		"delivery_changes_pending", "delivery_session_groups", "delivery_settings", "merge_bot_judgements",
		"merge_bot_marks", "merge_bot_outcome_claims", "merge_bot_staging_claims", "merge_bot_staging_prefixes",
		"merge_bot_tree_claims", "merge_window_passes", "merge_window_queues", "pull_request_deploys", "pull_request_texts",
	}
	relationshipSeed(t, database, names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			relation := pgx.Identifier{"public", name}.Sanitize()
			var row []byte
			var first string
			var privileges bool
			if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(t),
				(select attname::text from pg_attribute where attrelid = $1::regclass and attnum > 0 and not attisdropped order by attnum limit 1),
				has_table_privilege('dispatch_app', $1, 'SELECT') and has_table_privilege('dispatch_app', $1, 'INSERT')
				and has_table_privilege('dispatch_app', $1, 'UPDATE') and has_table_privilege('dispatch_app', $1, 'DELETE')
				from `+relation+` t limit 1`, "public."+name).Scan(&row, &first, &privileges); err != nil {
				t.Fatal(err)
			}
			if !privileges {
				t.Fatal("the request role lacks table privileges, so a refusal would not prove row security")
			}
			for _, viewer := range []relationshipPolicyCase{
				{name: "full", person: "reader", open: true},
				{name: "limited", person: "party"},
				{name: "unset", unset: true},
			} {
				t.Run(viewer.name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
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

func TestDeliverySessionGroupMembersFollowCanonicalSessionProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full'), ('delivery-other', 'full');
		insert into projects (key, name, default_assignee) values
			('SURFACE', 'Visible', 'delivery-party'), ('SECRET', 'Hidden', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by) values
			('00000000-0000-4000-8000-000000000951', 'Session protection', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}'),
			('00000000-0000-4000-8000-000000000952', 'Replacement group', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	for _, session := range []string{"delivery-unplaced", "delivery-visible", "delivery-hidden"} {
		use := SessionUse{Session: session, Person: "delivery-party"}
		if session != "delivery-unplaced" {
			use.Project, use.Broker = "SURFACE", true
			if session == "delivery-hidden" {
				use.Project = "SECRET"
			}
		}
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
		graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
			values ($1, '00000000-0000-4000-8000-000000000951')`, session)
	}
	for _, viewer := range []struct {
		name, person string
		open         bool
		want         []string
	}{
		{"full", "delivery-other", true, []string{"delivery-unplaced", "delivery-visible"}},
		{"source-party", "delivery-party", false, []string{"delivery-unplaced", "delivery-visible"}},
		{"nonparty", "delivery-other", false, []string{"delivery-visible"}},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: viewer.person, open: viewer.open})
			rows, err := tx.Query(t.Context(), `select session_id from delivery_session_group_members order by session_id`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, viewer.want) {
				t.Fatalf("members = %v, want %v: %v", got, viewer.want, err)
			}
			tag, err := tx.Exec(t.Context(), `update delivery_session_group_members
				set group_id = '00000000-0000-4000-8000-000000000952'`)
			if err != nil || tag.RowsAffected() != int64(len(viewer.want)) {
				t.Fatalf("member update affected %d rows, want %d: %v", tag.RowsAffected(), len(viewer.want), err)
			}
			tag, err = tx.Exec(t.Context(), `delete from delivery_session_group_members`)
			if err != nil || tag.RowsAffected() != int64(len(viewer.want)) {
				t.Fatalf("member delete affected %d rows, want %d: %v", tag.RowsAffected(), len(viewer.want), err)
			}
		})
	}
	for _, test := range []struct {
		name, person, session string
		open, allowed         bool
	}{
		{"full-projectless", "delivery-other", "delivery-unplaced", true, true},
		{"party-projectless", "delivery-party", "delivery-unplaced", false, true},
		{"nonparty-projectless", "delivery-other", "delivery-unplaced", false, false},
		{"visible-project", "delivery-other", "delivery-visible", false, true},
		{"hidden-project-full", "delivery-other", "delivery-hidden", true, false},
		{"hidden-project-party", "delivery-party", "delivery-hidden", false, false},
	} {
		t.Run("insert/"+test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `delete from delivery_session_group_members where session_id = $1`, test.session)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: test.person, open: test.open})
			_, err := tx.Exec(t.Context(), `insert into delivery_session_group_members (session_id, group_id)
				values ($1, '00000000-0000-4000-8000-000000000951')`, test.session)
			if test.allowed {
				if err != nil {
					t.Fatal(err)
				}
			} else if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("member insert answered %v, want SQLSTATE 42501", err)
			}
		})
	}
}

func TestDeliverySessionPlacementPreservesContentAndGraphPropagation(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full'), ('delivery-other', 'full');
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Visible', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000953', 'Placement', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	const session = "delivery-placement"
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "delivery-party"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, database.Pool, `
		insert into delivery_session_group_members (session_id, group_id) values ('delivery-placement', '00000000-0000-4000-8000-000000000953');
		insert into session_owners (session_id, login) values ('delivery-placement', 'delivery-party');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('session', 'delivery-placement', 'session', 'project', 'live', now(), '{"kind":"user","id":"delivery-party"}', 0);
	`)
	check := func(project, owner string, parties []string) {
		t.Helper()
		for _, source := range []struct{ relation, key, where string }{
			{"delivery_session_group_members", "project_key", "session_id = 'delivery-placement'"},
			{"session_owners", "project_key", "session_id = 'delivery-placement'"},
			{"graph_nodes", "subject_project", "kind = 'session' and id = 'delivery-placement'"},
		} {
			partyColumn := "parties"
			if source.relation == "graph_nodes" {
				partyColumn = "subject_parties"
			}
			var gotProject, gotOwner string
			var gotParties []string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+source.key+`, ''), coalesce(owner, ''), `+partyColumn+
				` from `+source.relation+` where `+source.where).Scan(&gotProject, &gotOwner, &gotParties); err != nil {
				t.Fatal(err)
			}
			if gotProject != project || gotOwner != owner || !slices.Equal(gotParties, parties) {
				t.Errorf("%s protection = (%q, %q, %v), want (%q, %q, %v)", source.relation, gotProject, gotOwner, gotParties, project, owner, parties)
			}
		}
	}
	check("", "session:delivery-placement", []string{"person:delivery-party"})
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "delivery-other"}); err != nil {
		t.Fatal(err)
	}
	check("", "session:delivery-placement", []string{})
	if settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Project: "SURFACE", Broker: true}); err != nil || !settled {
		t.Fatalf("session placement settled=%t: %v", settled, err)
	}
	check("SURFACE", "", nil)
	tx := relationshipProbeTransaction(t, database)
	if err := CopyKeys(t.Context(), tx, "agent_sessions", map[string]any{"id": session}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("SURFACE", "", nil)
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

func TestDeliverySessionGroupMemberSourceReplacementCannotBypassProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full');
		insert into projects (key, name, default_assignee) values
			('SURFACE', 'Visible', 'delivery-party'), ('SECRET', 'Hidden', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000954', 'Source replacement', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	for _, use := range []SessionUse{
		{Session: "delivery-source", Project: "SURFACE", Broker: true},
		{Session: "delivery-replacement-visible", Project: "SURFACE", Broker: true},
		{Session: "delivery-replacement-hidden", Project: "SECRET", Broker: true},
		{Session: "delivery-replacement-owned", Person: "delivery-party"},
	} {
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
		values ('delivery-source', '00000000-0000-4000-8000-000000000954')`)
	for _, test := range []struct {
		name, person, session, project, owner string
		allowed                               bool
	}{
		{"visible", "delivery-other", "delivery-replacement-visible", "SURFACE", "", true},
		{"hidden", "delivery-party", "delivery-replacement-hidden", "", "", false},
		{"source-party", "delivery-party", "delivery-replacement-owned", "", "session:delivery-replacement-owned", true},
		{"source-nonparty", "delivery-other", "delivery-replacement-owned", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: test.person})
			var project, owner string
			err := tx.QueryRow(t.Context(), `update delivery_session_group_members set session_id = $1
				where session_id = 'delivery-source' returning coalesce(project_key, ''), coalesce(owner, '')`, test.session).Scan(&project, &owner)
			if !test.allowed {
				if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("source replacement answered %v, want SQLSTATE 42501", err)
				}
				return
			}
			if err != nil || project != test.project || owner != test.owner {
				t.Fatalf("replacement protection = (%q, %q), want (%q, %q): %v", project, owner, test.project, test.owner, err)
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
