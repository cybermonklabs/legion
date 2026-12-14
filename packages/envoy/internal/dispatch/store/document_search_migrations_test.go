package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issueSessionsTable is 20261204124950_issue_sessions, the migration that creates the
// issue_sessions derived table.
const issueSessionsTable = 20261204124950

// What each migration of the document-search table and of session_titles' trigger and fill
// locks above ACCESS SHARE, as pgmigrate.TouchedTables reads it from the text. Each trigger's
// migration touches the table it is created on alone (the function's own write is its body,
// which runs on later writes and not in the migration); each fill's progress table names nothing
// but itself, because each fill reads its source outside every migration.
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
		{"20261214100005, the projects history table and its indexes", "20261214100005_projects_history.up.sql", []string{"projects_history"}},
		{"20261214100105, the projects history function and trigger", "20261214100105_projects_history_trigger.up.sql", []string{"events"}},
		{"20261214100205, the projects history fill", "20261214100205_projects_history_fill.up.sql", []string{"projects_history"}},
		{"20261214100012, the artifacts history table and its indexes", "20261214100012_artifacts_history.up.sql", []string{"artifacts_history"}},
		{"20261214100112, the artifacts history function and trigger", "20261214100112_artifacts_history_trigger.up.sql", []string{"events"}},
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
