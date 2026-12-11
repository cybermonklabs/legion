package texttreefill

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A retention bound is determined by builds, not by the versions present in text_trees.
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
		}{{"B", 8}}, "B", 8, []int{7, 8}, map[int]int{8: 1}},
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
				_, err := database.Pool.Exec(ctx, `insert into text_tree_builds (build_commit, version, first_seen) values ($1, $2, '2026-01-01'::timestamptz + $3 * interval '1 second')`, build.commit, build.version, i)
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

func TestRecordBuildKeepsItsFirstVersionAndTime(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	restore := pmdoc.SetDisplayTreeVersionForTest(8)
	if err := RecordBuild(ctx, database.Pool, "A"); err != nil {
		t.Fatal(err)
	}
	restore()
	var first time.Time
	if err := database.Pool.QueryRow(ctx, `select first_seen from text_tree_builds where build_commit = 'A'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	restore = pmdoc.SetDisplayTreeVersionForTest(9)
	if err := RecordBuild(ctx, database.Pool, "A"); err != nil {
		t.Fatal(err)
	}
	restore()
	var version int
	var again time.Time
	if err := database.Pool.QueryRow(ctx, `select version, first_seen from text_tree_builds where build_commit = 'A'`).Scan(&version, &again); err != nil {
		t.Fatal(err)
	}
	if version != 8 || !again.Equal(first) {
		t.Errorf("build A recorded version %d at %v, want version 8 at %v", version, again, first)
	}
}
