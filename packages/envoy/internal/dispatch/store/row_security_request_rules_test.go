//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// matchRequestRules compares each migration of the request role's rules with what the registry renders, and adds the
// files of the policies to rendered.
func matchRequestRules(t *testing.T, rendered map[string]bool) {
	t.Helper()
	policies, err := RowSecurityPolicyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	relationships, err := RowSecurityRelationshipPolicyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range slices.Concat(policies, relationships) {
		path := "migrations/" + migration.Name + ".up.sql"
		rendered[path] = true
		matchContentMigration(t, path, migration.Up)
	}
	matchContentMigration(t, "migrations/20270101235057_search_records_policies.up.sql", RowSecuritySearchPoliciesSQL())
	for file, render := range map[string]func() (string, error){
		"20261229080307_check_result_supersession_keys.up":   RowSecuritySupersessionsSQL,
		"20261229080307_check_result_supersession_keys.down": RowSecuritySupersessionsDownSQL,
		"20261229080519_content_key_lookups.up":              func() (string, error) { return RowSecurityKeyLookupSQL(beforeDirectPosts(releasedRegistry)) },
		"20261229080519_content_key_lookups.down":            func() (string, error) { return RowSecurityKeyLookupDownSQL(), nil },
		"20261231190002_missing_issue_names.up":              func() (string, error) { return RowSecurityIssueNamesSQL(releasedRegistry) },
		"20261231190002_missing_issue_names.down":            func() (string, error) { return RowSecurityIssueNamesDownSQL(releasedRegistry) },
		"20270102063001_repository_lists.up":                 func() (string, error) { return repositoryListsSQL(), nil },
		"20270102063001_repository_lists.down":               func() (string, error) { return repositoryListsDownSQL(), nil },
		"20270102063004_shared_catalogue.up":                 func() (string, error) { return sharedCatalogueSQL, nil },
		"20270102063004_shared_catalogue.down":               func() (string, error) { return sharedCatalogueDownSQL, nil },
		"20270102063002_event_keys_source_rule.up":           eventKeysSourceRuleSQL,
		"20270102063002_event_keys_source_rule.down":         eventKeysSourceRuleDownSQL,
		"20270102063003_events_source_rule.up":               eventsSourceRuleSQL,
		"20270102063003_events_source_rule.down":             eventsSourceRuleDownSQL,
	} {
		sql, err := render()
		if err != nil {
			t.Fatal(err)
		}
		matchContentMigration(t, "migrations/"+file+".sql", sql)
	}
	matchOtherPolicies(t)
}

// otherPoliciesTables are the tables whose policies came after the busy ones and those of content_policy_other.
var otherPoliciesTables = []string{
	"anchor_artifact_spelling_fill",
	"duty_lease_generations",
	"issue_folds",
	"issue_last_event",
	"issues_never_appended",
	"outbox_role_undelivered_notes",
	"search_builtin_ranking",
	"workflow_run_launch_seals",
	"workflow_run_launches",
	"workflow_run_reports",
}

func matchOtherPolicies(t *testing.T) {
	t.Helper()
	classes := maps.Clone(RowSecurityClasses)
	maps.Copy(classes, droppedTables)
	for path, tables := range map[string][]string{
		"migrations/20261229080524_other_policies.up.sql":                 otherPoliciesTables,
		"migrations/20261231050000_file_text_search_owed_closed.up.sql":   {"file_text_search_owed"},
		"migrations/20261231190000_worker_tables_closed.up.sql":           {"embedding_window_membership_owed", "embedding_window_membership_repair", "meaning_vectors_stale_sweep", "task_run_starts_fill_unreadable"},
		"migrations/20261231204200_request_tables_closed.up.sql":          {"podview_metric_cache", "push_deliveries", "push_subscriptions", "session_moves"},
		"migrations/20270101080000_session_tables_closed.up.sql":          {"route_roster_session_projects", "session_projects", "session_reached_projects"},
		"migrations/20270101222820_search_tables_closed.up.sql":           {"search_term_stats", "search_term_totals", "search_upkeep_counts", "search_upkeep_issues"},
		"migrations/20270101230000_request_keys_closed.up.sql":            {"request_keys"},
		"migrations/20270101230001_request_key_steps_closed.up.sql":       {"request_key_steps"},
		"migrations/20270102040756_search_write_tables_closed.up.sql":     {"search_term_queue", "search_upkeep_mark_texts", "search_upkeep_marks", "search_upkeep_state", "search_upkeep_window_ages"},
		"migrations/20270102055001_doc_settlements_pending_closed.up.sql": {"doc_settlements_pending"},
		"migrations/20270102055002_meaning_vectors_closed.up.sql":         {"meaning_vectors", "meaning_vectors_default"},
		"migrations/20270102055003_doc_compaction_owed_closed.up.sql":     {"doc_compaction_owed"},
		"migrations/20270102055004_text_trees_legacy_closed.up.sql":       {"text_trees_legacy"},
		"migrations/20270102055005_text_trees_closed.up.sql":              {"text_trees"},
		"migrations/20270102055006_owed_tables_closed.up.sql":             {"artifact_version_pass_owed", "embedding_queue", "meaning_vectors_fill", "reference_excerpt_backoff"},
	} {
		var policies strings.Builder
		for _, table := range tables {
			policy, err := rowSecurityPolicySQL(classes, table)
			if err != nil {
				t.Fatal(err)
			}
			policies.WriteString(policy)
		}
		matchContentMigration(t, path, classes.readsStopped(contentPolicies.Wait, tables, policies.String()))
	}
}

func TestContentMigrationSkipsOnlyRetirableRelations(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	changeRow(t, database, `create table public.retention_parent (id text);
		create table public.required_content (id text)`)
	classes := RowSecurityList{
		"retention_parent": {Class: RowSecurityServer},
		"retired_content":  {Class: RowSecurityServer, Retirable: true, PartitionOf: "retention_parent"},
		"required_content": {Class: RowSecurityServer},
	}
	for _, name := range []string{"retired_content", "required_content"} {
		sql, err := rowSecurityPolicySQL(classes, name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "required_content" {
			changeRow(t, database, "drop table public.required_content")
		}
		err = runScript(ctx, database, sql)
		if name == "retired_content" && err != nil {
			t.Fatalf("retired partition prevents rollout: %v", err)
		}
		if name == "required_content" && !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			t.Fatalf("missing required table = %v, want SQLSTATE 42P01", err)
		}
	}
	changeRow(t, database, "create table public.retired_content (id text)")
	present, err := rowSecurityPolicySQL(classes, "retired_content")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, present)
	var enabled bool
	if err := database.Pool.QueryRow(ctx, `select relrowsecurity and exists (select from pg_policy where polrelid = pg_class.oid)
		from pg_class where oid = 'public.retired_content'::regclass`).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("present retirable relation enabled with policies = %t (%v), want true", enabled, err)
	}
	changeRow(t, database, "drop table public.retired_content")
	changeRow(t, database, "drop table public.retention_parent")
	sql, err := rowSecurityPolicySQL(classes, "retired_content")
	if err != nil {
		t.Fatal(err)
	}
	if err := runScript(ctx, database, sql); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Fatalf("retired partition without its required parent = %v, want SQLSTATE 42P01", err)
	}
}

func TestContentMigrationBoundariesKeepOlderWritesAndNeverBroadenReads(t *testing.T) {
	database := openMigratedTestStore(t, 20261229080301)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ('e7000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'original text')`)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ('e7000000-0000-4000-8000-000000000002', 'KEYCASE-2', '{"kind":"user","id":"dave"}', 'original text')`)
	viewers := []Viewer{{}, {Open: true, Person: "carol"}, {Person: "carol", Sees: []string{"SEEDA"}}}
	previous := make([][]string, len(viewers))
	read := func(viewer Viewer) []string {
		t.Helper()
		var visible []string
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, viewer); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `select array(
				select 'message' from messages where id = 'e7000000-0000-4000-8000-000000000001'
				union all select 'comment' from comments where id = 'e7000000-0000-4000-8000-000000000002'
				order by 1)`).Scan(&visible)
		}); err != nil {
			t.Fatal(err)
		}
		return visible
	}
	for index, viewer := range viewers {
		previous[index] = read(viewer)
	}
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261229080301 || migration.Version > 20261229080502 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into messages (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'older writer')`)
			changeRow(t, database, `insert into comments (issue_key, author, body)
				values ('KEYCASE-2', '{"kind":"user","id":"dave"}', 'older writer')`)
			changeRow(t, database, `update messages set body = body || ' updated'
				where id = 'e7000000-0000-4000-8000-000000000001'`)
			changeRow(t, database, `update comments set body = body || ' updated'
				where id = 'e7000000-0000-4000-8000-000000000002'`)
			for index, viewer := range viewers {
				visible := read(viewer)
				for _, row := range visible {
					if !slices.Contains(previous[index], row) {
						t.Errorf("viewer %+v gained %s across %s", viewer, row, migration.Name)
					}
				}
				previous[index] = visible
			}
		})
	}
	if limited := previous[2]; !slices.Equal(limited, []string{"message"}) {
		t.Errorf("after the last policy file the limited member of SEEDA reads %q, want the message of SEEDA alone", limited)
	}
}
