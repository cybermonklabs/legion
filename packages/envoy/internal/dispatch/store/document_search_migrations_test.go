package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issueSessionsTable is 20261204124950_issue_sessions, the migration that creates the
// issue_sessions derived table.
const issueSessionsTable = 20261204124950

// What each migration of the document-search table, of session_titles' and issue_sessions'
// triggers and fills, and of the typed histories locks above ACCESS SHARE, as
// pgmigrate.TouchedTables reads it from the text. Each trigger's migration touches the table it is
// created on alone (the function's own write is its body, which runs on later writes and not in
// the migration). Each progress row's migration names nothing but its own table, because its fill
// reads its source outside every migration. A history's table and its fill touch the history
// alone: the fill reads events inside its migration, and a read takes ACCESS SHARE.
func TestTheTriggerMigrationsTouchOnlyWhatTheyMustLock(t *testing.T) {
	t.Parallel()
	for _, migration := range []struct {
		name  string
		files string
		want  []string
	}{
		{"20261101182447, the table and its index", "20261101182447_document_search.up.sql", []string{"document_search"}},
		{"20261101182454, the function and the trigger", "20261101182454_artifact_versions_document_search_trigger.up.sql", []string{"artifact_versions"}},
		{"20261101182501, the fill's progress row", "20261101182501_document_search_backfill.up.sql", []string{"document_search_backfill"}},
		{"20261117100015, the function and the trigger", "20261117100015_events_session_titles.up.sql", []string{"events"}},
		{"20261117100016, the fill's progress row", "20261117100016_session_titles_backfill.up.sql", []string{"session_titles_backfill"}},
		{"20261204124950, the issue_sessions table", "20261204124950_issue_sessions.up.sql", nil},
		{"20261204124951, the issue_sessions functions and triggers", "20261204124951_events_issue_sessions.up.sql", []string{"events"}},
		{"20261204124952, the issue_sessions fill's progress row", "20261204124952_issue_sessions_fill.up.sql", []string{"issue_sessions_fill"}},
		{"20261214100001, the issues history table and its indexes", "20261214100001_issues_history.up.sql", []string{"issues_history"}},
		{"20261214100002, the issue_links history table and its index", "20261214100002_issue_links_history.up.sql", []string{"issue_links_history"}},
		{"20261214100003, the issue_external_links history table and its index", "20261214100003_issue_external_links_history.up.sql", []string{"issue_external_links_history"}},
		{"20261214100004, the issue_components history table and its index", "20261214100004_issue_components_history.up.sql", []string{"issue_components_history"}},
		{"20261214100005, the projects history table and its indexes", "20261214100005_projects_history.up.sql", []string{"projects_history"}},
		{"20261214100006, the asks history table and its indexes", "20261214100006_asks_history.up.sql", []string{"asks_history"}},
		{"20261214100007, the ask_followers history table and its indexes", "20261214100007_ask_followers_history.up.sql", []string{"ask_followers_history"}},
		{"20261214100008, the comments history table and its index", "20261214100008_comments_history.up.sql", []string{"comments_history"}},
		{"20261214100009, the messages history table and its index", "20261214100009_messages_history.up.sql", []string{"messages_history"}},
		{"20261214100010, the comment deliveries history table and its index", "20261214100010_comment_deliveries_history.up.sql", []string{"comment_deliveries_history"}},
		{"20261214100011, the message deliveries history table and its index", "20261214100011_message_deliveries_history.up.sql", []string{"message_deliveries_history"}},
		{"20261214100012, the artifacts history table and its indexes", "20261214100012_artifacts_history.up.sql", []string{"artifacts_history"}},
		{"20261214100101, the issues history function and trigger", "20261214100101_issues_history_trigger.up.sql", []string{"events"}},
		{"20261214100102, the issue_links history function and trigger", "20261214100102_issue_links_history_trigger.up.sql", []string{"events"}},
		{"20261214100103, the issue_external_links history function and trigger", "20261214100103_issue_external_links_history_trigger.up.sql", []string{"events"}},
		{"20261214100104, the issue_components history function and trigger", "20261214100104_issue_components_history_trigger.up.sql", []string{"events"}},
		{"20261214100105, the projects history function and trigger", "20261214100105_projects_history_trigger.up.sql", []string{"events"}},
		{"20261214100106, the asks history function and trigger", "20261214100106_asks_history_trigger.up.sql", []string{"events"}},
		{"20261214100107, the ask_followers history function and trigger", "20261214100107_ask_followers_history_trigger.up.sql", []string{"events"}},
		{"20261214100108, the comments history function and trigger", "20261214100108_comments_history_trigger.up.sql", []string{"events"}},
		{"20261214100109, the messages history function and trigger", "20261214100109_messages_history_trigger.up.sql", []string{"events"}},
		{"20261214100110, the comment deliveries history function and trigger", "20261214100110_comment_deliveries_history_trigger.up.sql", []string{"events"}},
		{"20261214100111, the message deliveries history function and trigger", "20261214100111_message_deliveries_history_trigger.up.sql", []string{"events"}},
		{"20261214100112, the artifacts history function and trigger", "20261214100112_artifacts_history_trigger.up.sql", []string{"events"}},
		{"20261214100201, the issues history fill", "20261214100201_issues_history_fill.up.sql", []string{"issues_history"}},
		{"20261214100202, the issue_links history fill", "20261214100202_issue_links_history_fill.up.sql", []string{"issue_links_history"}},
		{"20261214100203, the issue_external_links history fill", "20261214100203_issue_external_links_history_fill.up.sql", []string{"issue_external_links_history"}},
		{"20261214100204, the issue_components history fill", "20261214100204_issue_components_history_fill.up.sql", []string{"issue_components_history"}},
		{"20261214100205, the projects history fill", "20261214100205_projects_history_fill.up.sql", []string{"projects_history"}},
		{"20261214100206, the asks history fill", "20261214100206_asks_history_fill.up.sql", []string{"asks_history"}},
		{"20261214100207, the ask_followers history fill", "20261214100207_ask_followers_history_fill.up.sql", []string{"ask_followers_history"}},
		{"20261214100208, the comments history fill", "20261214100208_comments_history_fill.up.sql", []string{"comments_history"}},
		{"20261214100209, the messages history fill", "20261214100209_messages_history_fill.up.sql", []string{"messages_history"}},
		{"20261214100210, the comment deliveries history fill", "20261214100210_comment_deliveries_history_fill.up.sql", []string{"comment_deliveries_history"}},
		{"20261214100211, the message deliveries history fill", "20261214100211_message_deliveries_history_fill.up.sql", []string{"message_deliveries_history"}},
		{"20261214100212, the artifacts history fill", "20261214100212_artifacts_history_fill.up.sql", []string{"artifacts_history"}},
	} {
		t.Run(migration.name, func(t *testing.T) {
			sql, err := migrationFiles.ReadFile("migrations/" + migration.files)
			if err != nil {
				t.Fatalf("read %s: %v", migration.files, err)
			}
			if touched := pgmigrate.TouchedTables(string(sql)); !slices.Equal(touched, migration.want) {
				t.Fatalf("%s touches %v, want %v", migration.files, touched, migration.want)
			}
		})
	}
}
