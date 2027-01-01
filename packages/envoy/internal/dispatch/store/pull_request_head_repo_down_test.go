package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The down files of 20270101233006_pull_request_head_repo, 20270101233007_ci_repair_needs_fork_heads,
// 20270101233008_check_states_owe_fork_heads and 20270101233009_pull_request_head_in_repo_head_repository
// each put back the schema that stood before their up file, and each up file applies again after its
// down file: the walk of every down file (checkDownFiles) over these four alone, so a change to them is
// checked without the whole walk.
func TestThePullRequestHeadRepositoryDownFilesRestoreTheSchema(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	index := func(version int) int {
		t.Helper()
		i := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version })
		if i < 0 {
			t.Fatalf("the set holds no migration %d", version)
		}
		return i
	}
	first, last := index(20270101233006), index(20270101233009)
	want := []string{
		"20270101233006_pull_request_head_repo.down.sql",
		"20270101233007_ci_repair_needs_fork_heads.down.sql",
		"20270101233008_check_states_owe_fork_heads.down.sql",
		"20270101233009_pull_request_head_in_repo_head_repository.down.sql",
	}
	if got := downNames(migrations[first : last+1]); !slices.Equal(got, want) {
		t.Fatalf("the migrations %d to %d hold the down files %v, want %v", migrations[first].Version, migrations[last].Version, got, want)
	}
	walks := walkDownRanges(t, migrations, []downRange{{start: first, last: last, end: last + 1}})
	if ran := walks[0].ran; !slices.Equal(ran, want) {
		t.Errorf("the walk ran the down files %v, want %v", ran, want)
	}
}
