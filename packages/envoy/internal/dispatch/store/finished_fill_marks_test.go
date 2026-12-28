package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var finishedFillMarks = []string{
	"access_events_scrubbed", "broker_revocations", "document_search_backfill", "embeddings_project_key_backfill",
	"issue_resolved_fill", "issue_sessions_fill", "parent_status_fix", "priority_members_fields_fill", "priority_members_fill",
	"priority_members_order_fill", "search_coverage_filled", "search_items_fill", "session_titles_backfill",
}

// TestTheReleaseRunsWhereTheMarksOfFinishedFillsAreGone: another change drops these tables, and production can run it
// before the files of this release, whose numbers are lower. A database built from empty runs the files by their numbers,
// so it does not show a file that needs such a table. A function shows it only when it is called, so the test also reads
// the text of each file. The control puts one line on such a table back.
func TestTheReleaseRunsWhereTheMarksOfFinishedFillsAreGone(t *testing.T) {
	t.Parallel()
	const (
		releaseFirst = 20261225163000
		policies     = 20261225193640
	)
	mark := regexp.MustCompile(`\b(` + strings.Join(finishedFillMarks, "|") + `)\b`)
	for _, migration := range shippedMigrations(t) {
		if migration.Version >= releaseFirst {
			if named := mark.FindString(migration.SQL); named != "" {
				t.Errorf("%s names %s, which can be gone before it runs", migration.Name, named)
			}
		}
	}

	run := func(t *testing.T, added string) (*Store, error) {
		t.Helper()
		database := openMigratedTestStore(t, migrationBefore(t, releaseFirst))
		changeRow(t, database, `drop table `+strings.Join(finishedFillMarks, ", "))
		migrations := slices.Clone(shippedMigrations(t))
		at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == policies })
		if at < 0 {
			t.Fatalf("no migration has the version %d", policies)
		}
		migrations[at].SQL += added
		_, err := database.applyPending(t.Context(), migrations, pgmigrate.Through(latestVersion))
		return database, err
	}
	t.Run("the files as they stand", func(t *testing.T) {
		t.Parallel()
		database, err := run(t, "")
		if err != nil {
			t.Fatal(err)
		}
		if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
			t.Errorf("after the release: %s", strings.Join(differences, "; "))
		}
	})
	t.Run("control: a file closes one of the tables", func(t *testing.T) {
		t.Parallel()
		if _, err := run(t, "\nalter table only public.document_search_backfill enable row level security;\n"); err == nil || !strings.Contains(err.Error(), `relation "public.document_search_backfill" does not exist`) {
			t.Errorf("the release returned %v, want an error that names the table", err)
		}
	})
}
