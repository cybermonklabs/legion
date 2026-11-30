package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// pullRequestTextsRepositoryIDsVersion is the migration that adds GitHub's repository ids to
// pull_request_texts, the one before pullRequestHeadsOneSpellingVersion.
const pullRequestTextsRepositoryIDsVersion = 20261130033605

// pullRequestHeadsOneSpellingVersion is the migration that merges the head rows of one pull
// request stored under two spellings of its repository's name into one (INFRA-6535).
const pullRequestHeadsOneSpellingVersion = 20261130035126

// TestMigrationMergesTheHeadRowsOfOnePullRequestUnderTwoSpellings: before the migration, pull
// request #77 of a repository GitHub spells with capitals has two head rows, one under
// Acme/Widgets that an event wrote and one under acme/widgets that a read of GitHub wrote, each
// with its texts, and so does #78, whose two rows no read of GitHub wrote. After it, each has one
// row: the one a reader reads first, the row a read of GitHub wrote, else the one of the later
// event, with its own facts and texts; the other goes with its texts. #79, stored once, and
// acme/gadgets#77, another repository's pull request of the same number, keep their rows. The
// control is the set through the migration before, where both rows of #77 and of #78 stay.
func TestMigrationMergesTheHeadRowsOfOnePullRequestUnderTwoSpellings(t *testing.T) {
	for _, through := range []int{pullRequestTextsRepositoryIDsVersion, pullRequestHeadsOneSpellingVersion} {
		after := through == pullRequestHeadsOneSpellingVersion
		t.Run(map[bool]string{false: "before", true: "after"}[after], func(t *testing.T) {
			ctx := context.Background()
			store := openEmptyTestStore(t)
			if err := store.migrate(ctx, migrationsThrough(t, pullRequestTextsRepositoryIDsVersion)); err != nil {
				t.Fatalf("migrate to %d: %v", pullRequestTextsRepositoryIDsVersion, err)
			}
			earlier := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
			later := earlier.Add(time.Hour)
			for _, row := range []struct {
				repo       string
				number     int
				head       string
				eventAt    time.Time
				githubRead *time.Time
			}{
				{"Acme/Widgets", 77, "e77", later, nil},
				{"acme/widgets", 77, "r77", earlier, &earlier},
				{"Acme/Widgets", 78, "late", later, nil},
				{"acme/widgets", 78, "early", earlier, nil},
				{"acme/widgets", 79, "only", earlier, nil},
				{"acme/gadgets", 77, "gadget", earlier, nil},
			} {
				if _, err := store.Pool.Exec(ctx, `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, github_read_at)
					values ($1, $2, $3, 'topic', 'main', 'open', 'work', $4, $5, $6)
				`, row.repo, row.number, row.head, fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number), row.eventAt, row.githubRead); err != nil {
					t.Fatalf("store the head row of %s#%d: %v", row.repo, row.number, err)
				}
				if _, err := store.Pool.Exec(ctx, `
					insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body, updated_at)
					values ($1, $2, $3, 'topic', $1, 'main', 'work', '', $4)
				`, row.repo, row.number, row.head, row.eventAt); err != nil {
					t.Fatalf("store the texts of %s#%d: %v", row.repo, row.number, err)
				}
			}
			if after {
				if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsOneSpellingVersion)); err != nil {
					t.Fatalf("migrate to %d: %v", pullRequestHeadsOneSpellingVersion, err)
				}
			}
			stored := func(table string) []string {
				t.Helper()
				rows, err := store.Pool.Query(ctx, `select repo || '#' || number || ' ' || head_sha from `+table+` order by number, repo collate "C"`)
				if err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				defer rows.Close()
				var got []string
				for rows.Next() {
					var row string
					if err := rows.Scan(&row); err != nil {
						t.Fatalf("read %s: %v", table, err)
					}
					got = append(got, row)
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				return got
			}
			want := []string{"Acme/Widgets#77 e77", "acme/gadgets#77 gadget", "acme/widgets#77 r77", "Acme/Widgets#78 late", "acme/widgets#78 early", "acme/widgets#79 only"}
			if after {
				want = []string{"acme/gadgets#77 gadget", "acme/widgets#77 r77", "Acme/Widgets#78 late", "acme/widgets#79 only"}
			}
			for _, table := range []string{"pull_request_heads", "pull_request_texts"} {
				got := stored(table)
				t.Logf("through %d, %s: %v", through, table, got)
				if !slices.Equal(got, want) {
					t.Errorf("through %d, %s holds %s, want %s", through, table, fmt.Sprint(got), fmt.Sprint(want))
				}
			}
		})
	}
}
