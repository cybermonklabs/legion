package texttreefill

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
