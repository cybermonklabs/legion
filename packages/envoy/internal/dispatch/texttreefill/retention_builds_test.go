package texttreefill

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A recorded other build determines the bound; without one, retention keeps two table versions.
func TestRetentionUsesBuildVersions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		builds []struct {
			commit  string
			version int
		}
		running string
		version int
		trees   []int
		want    map[int]int
	}{
		{"same version", []struct {
			commit  string
			version int
		}{{"A", 8}, {"B", 8}}, "B", 8, []int{7, 8}, map[int]int{8: 1}},
		{"rolling older build", []struct {
			commit  string
			version int
		}{{"A", 8}, {"B", 9}}, "A", 8, []int{7, 8, 9}, map[int]int{8: 1, 9: 1}},
		{"rolling newer build", []struct {
			commit  string
			version int
		}{{"A", 8}, {"B", 9}}, "B", 9, []int{7, 8, 9}, map[int]int{8: 1, 9: 1}},
		{"no other build", []struct {
			commit  string
			version int
		}{{"B", 8}}, "B", 8, []int{6, 7, 8}, map[int]int{7: 1, 8: 1}},
		{"future version", []struct {
			commit  string
			version int
		}{{"B", 8}}, "B", 8, []int{7, 8, 9}, map[int]int{8: 1, 9: 1}},
		{"newest other build", []struct {
			commit  string
			version int
		}{{"old", 7}, {"previous", 8}, {"current", 9}}, "current", 9, []int{7, 8, 9}, map[int]int{8: 1, 9: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database, fill := openFill(t)
			for _, version := range tc.trees {
				seedTrees(t, database, version, 1)
			}
			for i, build := range tc.builds {
				_, err := database.Pool.Exec(ctx, `insert into text_tree_builds (build_commit, version, last_started) values ($1, $2, '2026-01-01'::timestamptz + $3 * interval '1 second')`, build.commit, build.version, i)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := retain(ctx, fill, tc.version, tc.running, unpaced()); err != nil {
				t.Fatal(err)
			}
			if got := versionCounts(t, database); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("retention left %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRecordBuildRefreshesItsVersionAndTime(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	restore := pmdoc.SetDisplayTreeVersionForTest(8)
	t.Cleanup(restore)
	if err := RecordBuild(ctx, database.Pool, "A"); err != nil {
		t.Fatal(err)
	}
	restore()
	if _, err := database.Pool.Exec(ctx, `update text_tree_builds set last_started = '2000-01-01' where build_commit = 'A'`); err != nil {
		t.Fatal(err)
	}
	var first time.Time
	if err := database.Pool.QueryRow(ctx, `select last_started from text_tree_builds where build_commit = 'A'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	restore = pmdoc.SetDisplayTreeVersionForTest(9)
	t.Cleanup(restore)
	if err := RecordBuild(ctx, database.Pool, "A"); err != nil {
		t.Fatal(err)
	}
	restore()
	var version int
	var again time.Time
	if err := database.Pool.QueryRow(ctx, `select version, last_started from text_tree_builds where build_commit = 'A'`).Scan(&version, &again); err != nil {
		t.Fatal(err)
	}
	if version != 9 || !again.After(first) {
		t.Errorf("build A recorded version %d at %v, want version 9 and a time after %v", version, again, first)
	}
}

// A rollback starts A again after B. C must retain A's version while A still serves.
func TestRetentionKeepsTheRolledBackBuildDuringTheNextDeploy(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seedTrees(t, database, 7, 1)
	seedTrees(t, database, 8, 1)
	seedTrees(t, database, 9, 1)
	record := func(commit string, version int) {
		t.Helper()
		restore := pmdoc.SetDisplayTreeVersionForTest(version)
		defer restore()
		if err := RecordBuild(ctx, database.Pool, commit); err != nil {
			t.Fatal(err)
		}
	}
	record("A", 8)
	record("B", 9)
	if _, err := database.Pool.Exec(ctx, `update text_tree_builds set last_started = case build_commit when 'A' then '2000-01-01'::timestamptz else '2001-01-01'::timestamptz end`); err != nil {
		t.Fatal(err)
	}
	record("A", 8)
	record("C", 9)
	if _, err := retain(ctx, fill, 9, "C", unpaced()); err != nil {
		t.Fatal(err)
	}
	if got, want := versionCounts(t, database), (map[int]int{8: 1, 9: 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("after rollback and deploy retention left %v, want %v", got, want)
	}
}

// afterRollbackToAnUnrecordedBuild is the table after N1, the first release at version 9, recorded
// itself and finished its fill, and a rollback started a build that reads version 8 and records no
// version, as every release before text_tree_builds: two trees and a finished cursor at each of 8
// and 9, N1's row of text_tree_builds, and N2, the next release at 9, recorded as it boots. The
// caller writes the server_processes rows the fleet holds.
func afterRollbackToAnUnrecordedBuild(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	database, _ := openFill(t)
	t.Cleanup(pmdoc.SetDisplayTreeVersionForTest(9))
	seedTrees(t, database, 8, 2)
	seedTrees(t, database, 9, 2)
	if err := RecordBuild(ctx, database.Pool, "N1"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update text_tree_builds set last_started = now() - interval '1 day' where build_commit = 'N1'`); err != nil {
		t.Fatal(err)
	}
	if err := RecordBuild(ctx, database.Pool, "N2"); err != nil {
		t.Fatal(err)
	}
	return database
}

// cursorVersions is the versions text_tree_rebuild holds a cursor of, lowest first.
func cursorVersions(t *testing.T, database *store.Store) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select version from text_tree_rebuild order by version`)
	if err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	return versions
}

// A rolled-back build that records no version serves version 8 while N2 deploys: its processes
// are in server_processes, and the only other build text_tree_builds holds is N1 at 9. N2's first
// pass finds the version-9 fill finished and runs the retention, which keeps the two newest table
// versions while a process of an unrecorded build is in the fleet, so version 8 and its cursor
// stay for the build that reads them.
func TestRetentionKeepsTheVersionOfALiveBuildThatRecordsNoVersion(t *testing.T) {
	database := afterRollbackToAnUnrecordedBuild(t)
	seed(t, database, `insert into server_processes (instance, commit) values (gen_random_uuid(), 'rolled-back')`)

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the cursors left are %v, want %v", got, want)
	}
}

// Once every process in the fleet runs a recorded build, version 8 goes: N1's process is live, and
// the rolled-back build's row last heartbeated a minute before store.OwnerLockLegacyWindow, so it
// is no longer in the fleet. The bound is N1's version, 9.
func TestRetentionDropsTheVersionBelowOnceEveryBuildInTheFleetIsRecorded(t *testing.T) {
	database := afterRollbackToAnUnrecordedBuild(t)
	seed(t, database,
		`insert into server_processes (instance, commit) values (gen_random_uuid(), 'N1')`,
		fmt.Sprintf(`insert into server_processes (instance, commit, started_at, heartbeat_at)
			values (gen_random_uuid(), 'rolled-back', now() - interval '1 day', now() - make_interval(secs => %f) - interval '1 minute')`,
			store.OwnerLockLegacyWindow.Seconds()))

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with every build in the fleet recorded at 9 the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
		t.Errorf("with every build in the fleet recorded at 9 the cursors left are %v, want %v", got, want)
	}
}
