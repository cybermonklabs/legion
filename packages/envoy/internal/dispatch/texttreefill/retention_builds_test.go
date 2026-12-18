package texttreefill

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

// bootBuild records commit at version 9 as its boot does (RecordBuild), and then moves the start
// it recorded back to ago before now, so the builds of a test start in the order it names.
func bootBuild(t *testing.T, database *store.Store, commit string, ago time.Duration) {
	t.Helper()
	ctx := context.Background()
	if err := RecordBuild(ctx, database.Pool, commit); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update text_tree_builds set last_started = now() - make_interval(secs => $2) where build_commit = $1`,
		commit, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// serveUnrecorded writes a live server_processes row of rolled-back, a build that records no
// version and reads 8, started ago before now.
func serveUnrecorded(t *testing.T, database *store.Store, ago time.Duration) {
	t.Helper()
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, started_at)
		values (gen_random_uuid(), 'rolled-back', now() - make_interval(secs => %f))`, ago.Seconds()))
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

// announce writes the row of server_build_announcements that a fleet serving commit alone writes
// (internal/dispatch/startup's announcer), announced ago before now.
func announce(t *testing.T, database *store.Store, commit string, ago time.Duration) {
	t.Helper()
	seed(t, database, fmt.Sprintf(`insert into server_build_announcements (commit, announced_at)
		values ('%s', now() - make_interval(secs => %f))`, commit, ago.Seconds()))
}

// unknownBuildRowVersions is the transaction id that wrote each row of text_tree_builds (xmin), by
// its build commit: a row an upsert rewrites gets a new one.
func unknownBuildRowVersions(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select build_commit, xmin::text from text_tree_builds`)
	if err != nil {
		t.Fatalf("read the rows of text_tree_builds: %v", err)
	}
	versions := map[string]string{}
	for rows.Next() {
		var commit, xmin string
		if err := rows.Scan(&commit, &xmin); err != nil {
			t.Fatalf("read the rows of text_tree_builds: %v", err)
		}
		versions[commit] = xmin
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of text_tree_builds: %v", err)
	}
	return versions
}

// A boot and every hourly pass record the builds of unknown version again, so a recording that
// finds nothing newer rewrites no row, and a newer announcement rewrites the one row it moves
// forward, to that announcement's time.
func TestRecordingUnknownBuildsAgainRewritesOnlyTheRowANewerStartMoves(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	announce(t, database, "first", 3*time.Hour)
	announce(t, database, "second", 2*time.Hour)
	record := func() map[string]string {
		t.Helper()
		before := unknownBuildRowVersions(t, database)
		if err := recordUnknownBuilds(ctx, database.Pool); err != nil {
			t.Fatal(err)
		}
		after := unknownBuildRowVersions(t, database)
		rewritten := map[string]string{}
		for commit, xmin := range after {
			if before[commit] != xmin {
				rewritten[commit] = xmin
			}
		}
		return rewritten
	}
	if got := record(); len(got) != 2 {
		t.Fatalf("the first recording wrote the rows of %v, want first and second", got)
	}

	if got := record(); len(got) != 0 {
		t.Errorf("a recording with nothing newer rewrote the rows of %v, want none", got)
	}

	announce(t, database, "second", time.Hour)
	got := record()
	if _, moved := got["second"]; !moved || len(got) != 1 {
		t.Errorf("a recording after a newer announcement of second rewrote the rows of %v, want second's alone", got)
	}
	var latest bool
	if err := database.Pool.QueryRow(ctx, `select last_started = (select max(announced_at) from server_build_announcements where commit = 'second')
		from text_tree_builds where build_commit = 'second'`).Scan(&latest); err != nil || !latest {
		t.Errorf("second's last_started is its latest announcement: %v, %v", latest, err)
	}
}
