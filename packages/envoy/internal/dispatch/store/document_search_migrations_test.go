package store

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const issueSessionsTable = 20261204124950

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
		{"20261224090108, the issue_folds table, its triggers and its fill", "20261224090108_issue_folds.up.sql", []string{"issue_folds", "issues"}},
		{"20261224163837, the issues_never_appended table, its triggers and its fill", "20261224163837_issues_never_appended.up.sql", []string{"issues", "issues_never_appended"}},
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
