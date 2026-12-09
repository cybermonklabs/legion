package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// searchCoverageProjectCountsVersion is the migration that keeps the search coverage counts by
// project (20261128230939_search_coverage_project_counts, plan departure 16).
const searchCoverageProjectCountsVersion = 20261128230939

// TestTheCoverageMigrationGivesEachStateRowItsIssuesProject (plan D4, the search coverage
// counters): a database at the version before the coverage migration holds an issue of PUB and
// an issue of PRIV, whose state rows (search_coverage_issues) the triggers of
// 20261124011834_search_coverage_counts wrote with no project, as production's rows are. After the
// migration each state row holds its issue's project, PRIV's PRIV, so the fill counts a private
// issue under its project and not under ”, which every open viewer reads; and the update wrote no
// delta row of the counts by project, since it ran while the trigger of the state rows was still
// the one that compares the class columns alone.
func TestTheCoverageMigrationGivesEachStateRowItsIssuesProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, searchCoverageProjectCountsVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('alice@d.example', 'full');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'PUB', 'alice@d.example', 'public'), ('PRIV', 'PRIV', 'alice@d.example', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'An issue of PUB', '{"kind":"user","id":"alice@d.example"}', 'm'),
			('PRIV-1', 'PRIV', 1, 'An issue of PRIV', '{"kind":"user","id":"alice@d.example"}', 'm');
	`); err != nil {
		t.Fatalf("seed an issue of PUB and of PRIV: %v", err)
	}
	var held int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_coverage_issues where key in ('PUB-1', 'PRIV-1')`).Scan(&held); err != nil || held != 2 {
		t.Fatalf("before the migration search_coverage_issues holds %d state rows of PUB-1 and PRIV-1 (%v), want both", held, err)
	}

	migrateAbove(t, store, searchCoverageProjectCountsVersion-1, searchCoverageProjectCountsVersion)
	rows, err := store.Pool.Query(ctx, `select key || ':' || project_key from search_coverage_issues order by key`)
	if err != nil {
		t.Fatalf("read the state rows' projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the state rows' projects: %v", err)
	}
	if got := strings.Join(projects, ", "); got != "PRIV-1:PRIV, PUB-1:PUB" {
		t.Errorf("after the migration the state rows hold %s, want PRIV-1:PRIV, PUB-1:PUB: each its issue's project", got)
	}
	var deltas int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_coverage_project_deltas`).Scan(&deltas); err != nil || deltas != 0 {
		t.Errorf("the migration left %d delta rows of the counts by project (%v), want none: its update moves no class", deltas, err)
	}
}
