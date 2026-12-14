package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issueSessionsTable is 20261204124950_issue_sessions, the migration that creates the
// issue_sessions derived table.
const issueSessionsTable = 20261204124950

// What each migration of the document-search table, of session_titles' trigger and fill, and of
// issue_last_event locks above ACCESS SHARE, as pgmigrate.TouchedTables reads it from the text.
// issue_last_event's references issues, whose rows it is keyed on and goes with, so it locks issues
// for its short transaction. Each trigger's migration touches the table it is created on alone (the
// function's own write is its body, which runs on later writes and not in the migration); each
// fill's progress table names nothing but itself, because each fill reads its source outside every
// migration.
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
		{"20261203094524, the issue_last_event table and its indexes", "20261203094524_issue_last_event.up.sql", []string{"issue_last_event", "issues"}},
		{"20261203094525, the functions and the triggers", "20261203094525_events_issue_last_event.up.sql", []string{"events"}},
		{"20261204124950, the issue_sessions table", "20261204124950_issue_sessions.up.sql", nil},
		{"20261204124951, the issue_sessions functions and triggers", "20261204124951_events_issue_sessions.up.sql", []string{"events"}},
		{"20261204124952, the issue_sessions fill's progress row", "20261204124952_issue_sessions_fill.up.sql", []string{"issue_sessions_fill"}},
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
