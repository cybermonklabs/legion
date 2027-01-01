//go:build testhooks

package store

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestIssueSessionsParentMigrationMatchesCanonicalSources(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			var rendered string
			var err error
			if direction == "up" {
				rendered, err = RowSecurityIssueSessionsSQL(beforeOnePlan(RowSecurityClasses))
			} else {
				rendered, err = RowSecurityIssueSessionsDownSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := "migrations/20261229080225_issue_sessions_parent." + direction + ".sql"
			stored, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != rendered {
				t.Fatalf("%s differs from the canonical issue-session maintenance builder", path)
			}
		})
	}
}

// TestTheStepForErrorAuthorsWritesNoOtherTable: no comment counts as changed and nothing is queued for the search. The
// control has the trigger function from before the step's migration, and the fill refuses what that would mark.
func TestTheStepForErrorAuthorsWritesNoOtherTable(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		name    string
		earlier bool
	}{{"the step", false}, {"control: the earlier function", true}} {
		t.Run(mark.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			plantErrorTexts(t, database, 3)
			if mark.earlier {
				function, err := RowSecurityErrorAuthorMarkDownSQL()
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, function)
			}
			before := contentOfEveryTable(t, database)
			err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, errorAuthorSteps())
			if mark.earlier {
				if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "comment_list_marks") || !strings.Contains(err.Error(), "comment_watermarks") {
					t.Errorf("the fill answers %v, want its refusal to change comment_list_marks and comment_watermarks", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var written []string
			for table, held := range contentOfEveryTable(t, database) {
				if before[table] != held {
					written = append(written, table)
				}
			}
			if slices.Sort(written); !slices.Equal(written, []string{"comment_deliveries", "key_fills", "message_deliveries"}) {
				t.Errorf("the step wrote %v, want its own two tables and key_fills", written)
			}
		})
	}
}

func TestLaterSurfaceActivationDoesNotRewriteTheContentMigration(t *testing.T) {
	t.Parallel()
	classes := maps.Clone(RowSecurityClasses)
	entry := classes["refs"]
	entry.Surface, entry.Unkeyed = "fixture-later-surface", true
	classes["refs"] = entry
	RegisterRowSecuritySurface(classes, "fixture-later-surface")
	if classes["refs"].Unkeyed {
		t.Fatal("surface registration did not activate its canonical relation")
	}
	if classes["messages"].Unkeyed != RowSecurityClasses["messages"].Unkeyed {
		t.Fatal("registering another surface changed content activation")
	}
}

func TestTextSearchMigrationsMatchTheirGenerator(t *testing.T) {
	up, err := RowSecurityTextSearchSQL(beforeDirectPosts(RowSecurityClasses))
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229080514_text_search_keys.up.sql", up)
	matchContentMigration(t, "migrations/20261229080514_text_search_keys.down.sql", RowSecurityTextSearchDownSQL())
}
