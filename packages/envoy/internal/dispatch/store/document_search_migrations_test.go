package store

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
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
// reads its source outside every migration: a typed history's progress row reads the newest id of
// events, and a read takes ACCESS SHARE. A history's table touches the history alone.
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
		{"20261218191510, the issues history fill's progress row", "20261218191510_issues_history_fill.up.sql", []string{"issues_history_fill"}},
		{"20261218191511, the issue_links history fill's progress row", "20261218191511_issue_links_history_fill.up.sql", []string{"issue_links_history_fill"}},
		{"20261218191512, the issue_external_links history fill's progress row", "20261218191512_issue_external_links_history_fill.up.sql", []string{"issue_external_links_history_fill"}},
		{"20261218191513, the issue_components history fill's progress row", "20261218191513_issue_components_history_fill.up.sql", []string{"issue_components_history_fill"}},
		{"20261218191514, the projects history fill's progress row", "20261218191514_projects_history_fill.up.sql", []string{"projects_history_fill"}},
		{"20261218191515, the asks history fill's progress row", "20261218191515_asks_history_fill.up.sql", []string{"asks_history_fill"}},
		{"20261218191516, the ask_followers history fill's progress row", "20261218191516_ask_followers_history_fill.up.sql", []string{"ask_followers_history_fill"}},
		{"20261218191517, the comments history fill's progress row", "20261218191517_comments_history_fill.up.sql", []string{"comments_history_fill"}},
		{"20261218191518, the messages history fill's progress row", "20261218191518_messages_history_fill.up.sql", []string{"messages_history_fill"}},
		{"20261218191519, the comment deliveries history fill's progress row", "20261218191519_comment_deliveries_history_fill.up.sql", []string{"comment_deliveries_history_fill"}},
		{"20261218191520, the message deliveries history fill's progress row", "20261218191520_message_deliveries_history_fill.up.sql", []string{"message_deliveries_history_fill"}},
		{"20261218191521, the artifacts history fill's progress row", "20261218191521_artifacts_history_fill.up.sql", []string{"artifacts_history_fill"}},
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

// historyCreated finds the table a create table statement names, read as pgmigratetest reads the
// tables a migration set creates, and also a quoted name.
var historyCreated = regexp.MustCompile(`(?is)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:public\.)?("(?:[^"]|"")+"|[a-z_][a-z0-9_]*)`)

// createdName is a name historyCreated finds, as pgmigrate names a table: an unquoted name folded to
// lower case, and a quoted one decoded where PostgreSQL needs no quotes for it.
func createdName(raw string) string {
	if !strings.HasPrefix(raw, `"`) {
		return strings.ToLower(raw)
	}
	if name := strings.ReplaceAll(raw[1:len(raw)-1], `""`, `"`); plainTableName.MatchString(name) {
		return name
	}
	return raw
}

var plainTableName = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

// isHistory reports whether table, as pgmigrate names it, is a *_history table: its name without the
// quotes pgmigrate keeps ends in _history, so "Snapshot_history" is one.
func isHistory(table string) bool {
	return strings.HasSuffix(strings.TrimSuffix(table, `"`), "_history")
}

// A history's rows come from its trigger and from its fill, which runs in the background and never
// in a migration, so no deploy waits on a copy of the event log. So no migration writes a row of a
// *_history table (pgmigrate.RowWrittenTables: an insert, an update, a delete, a merge or a copy,
// or the table created from a query), the one that creates it included, one migration creates
// each, and no other names it among the tables it touches (pgmigrate.TouchedTables), as an index on
// it does. The forward text of every file (Migration.SQL) is read for a row write, a baseline's
// included; a baseline creates and indexes each table the files it covers create, so it is left
// out of the creators and the touches (Migration.Baseline). A rollback script (Migration.Down) is
// no migration a runner applies, and is not read. Both readers match statement forms in the text of
// the statements pgmigrate's readMigration gives, so a write spelled in a form they do not match,
// written in a literal readMigration leaves empty or run as dynamic SQL is the reviewer's to find.
func TestNoMigrationWritesAHistoryTable(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		for _, table := range pgmigrate.RowWrittenTables(migration.SQL) {
			if isHistory(table) {
				t.Errorf("%s writes rows of %s: a history's rows come from its trigger and its background fill, never from a migration",
					migration.Name, table)
			}
		}
	}
	migrations = slices.DeleteFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Baseline != nil })
	creators := map[string]string{}
	for _, migration := range migrations {
		for _, match := range historyCreated.FindAllStringSubmatch(pgmigrate.WithoutComments(migration.SQL), -1) {
			table := createdName(match[1])
			if !isHistory(table) {
				continue
			}
			if creator, created := creators[table]; created {
				t.Errorf("%s creates %s, which %s already creates: one migration creates each history", migration.Name, table, creator)
				continue
			}
			creators[table] = migration.Name
		}
	}
	for _, entity := range HistoryEntities {
		if _, created := creators[entity+"_history"]; !created {
			t.Errorf("no migration creates %s_history, so this test reads none of its writers", entity)
		}
	}
	for _, migration := range migrations {
		for _, table := range pgmigrate.TouchedTables(migration.SQL) {
			if !isHistory(table) {
				continue
			}
			if creator := creators[table]; creator != migration.Name {
				t.Errorf("%s touches %s, which %s creates: no migration but its creator locks a history",
					migration.Name, table, cmp.Or(creator, "no migration"))
			}
		}
	}
}
