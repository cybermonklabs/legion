package texttreefill

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A recorded other build determines the bound; without one, retention keeps two table versions.
// The two table versions are read per partition, and a partition with no row counts as no version:
// envoy-dispatch migrate or a step-off boot makes the next version's partition before any row
// exists, and counting it would move the bound past a version the rule keeps.
func TestRetentionUsesBuildVersions(t *testing.T) {
	type build struct {
		commit  string
		version int
	}
	for _, tc := range []struct {
		name    string
		builds  []build
		running string
		version int
		trees   []int
		empty   []int
		want    map[int]int
	}{
		{name: "same version", builds: []build{{"A", 8}, {"B", 8}}, running: "B", version: 8, trees: []int{7, 8}, want: map[int]int{8: 1}},
		{name: "rolling older build", builds: []build{{"A", 8}, {"B", 9}}, running: "A", version: 8, trees: []int{7, 8, 9}, want: map[int]int{8: 1, 9: 1}},
		{name: "rolling newer build", builds: []build{{"A", 8}, {"B", 9}}, running: "B", version: 9, trees: []int{7, 8, 9}, want: map[int]int{8: 1, 9: 1}},
		{name: "no other build", builds: []build{{"B", 8}}, running: "B", version: 8, trees: []int{6, 7, 8}, want: map[int]int{7: 1, 8: 1}},
		{name: "future version", builds: []build{{"B", 8}}, running: "B", version: 8, trees: []int{7, 8, 9}, want: map[int]int{8: 1, 9: 1}},
		{name: "newest other build", builds: []build{{"old", 7}, {"previous", 8}, {"current", 9}}, running: "current", version: 9, trees: []int{7, 8, 9}, want: map[int]int{8: 1, 9: 1}},
		{name: "an empty partition counts as no version", builds: []build{{"B", 8}}, running: "B", version: 8, trees: []int{7, 8}, empty: []int{9}, want: map[int]int{7: 1, 8: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			database, fill := openFill(t)
			for _, version := range tc.trees {
				seedTrees(t, database, version, 1)
			}
			for _, version := range tc.empty {
				if err := store.EnsureTextTreePartition(ctx, database.Pool, database.TextTreeVersions(), version); err != nil {
					t.Fatal(err)
				}
			}
			for i, build := range tc.builds {
				_, err := database.Pool.Exec(ctx, `insert into text_tree_builds (build_commit, version, last_started) values ($1, $2, '2026-01-01'::timestamptz + $3 * interval '1 second')`, build.commit, build.version, i)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := retain(ctx, fill, tc.version, tc.running); err != nil {
				t.Fatal(err)
			}
			if got := versionCounts(t, database); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("retention left %v, want %v", got, tc.want)
			}
		})
	}
}

// textTreesLegacyCheckVersion is the first of the migrations that partition text_trees by
// display-tree version (20261221081300_text_trees_legacy_check).
const textTreesLegacyCheckVersion = 20261221081300

// versionBefore is the highest version of the embedded migration set below version.
func versionBefore(t *testing.T, version int) int {
	t.Helper()
	names, err := fs.Glob(store.Migrations(), "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	before := 0
	for _, name := range names {
		digits, _, _ := strings.Cut(path.Base(name), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if number < version {
			before = max(before, number)
		}
	}
	return before
}

// A legacy partition that holds two versions - a database where the partitioning migrations ran
// over rows of several - gives the fallback both, as the rows gave today's rule: the second newest
// version is the bound, and its cursor stays. The database is migrated from empty to the release
// before the partitioning, given trees and finished cursors at versions 8 and 9, and migrated
// forward, so its legacy partition holds both, below 10.
func TestRetentionReadsTheTwoNewestVersionsOfALegacyPartitionThatHoldsTwo(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open an empty database: %v", err)
	}
	storetest.WithTestDeadline(t, database)
	t.Cleanup(database.Pool.Close)
	if err := database.MigrateThrough(ctx, versionBefore(t, textTreesLegacyCheckVersion)); err != nil {
		t.Fatalf("migrate to the release before the partitioning: %v", err)
	}
	for _, version := range []int{8, 9} {
		seed(t, database, fmt.Sprintf(`insert into text_trees (sum, mode, version, tree) values (sha256('legacy/%d'), 0, %d, '\x7b7d')`, version, version),
			fmt.Sprintf(`insert into text_tree_rebuild (version, through, done) values (%d, now(), true)`, version))
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate forward over versions 8 and 9: %v", err)
	}
	partitions, err := store.TextTreePartitions(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(partitions) != 1 || partitions[0].Name != "text_trees_legacy" || partitions[0].To != 10 {
		t.Fatalf("control: after the migrations text_trees holds %+v, want text_trees_legacy alone, below 10", partitions)
	}
	opened, err := fillPurpose(t, database).Open()
	if err != nil {
		t.Fatal(err)
	}
	fill := store.NewPool(opened, store.WithSameDecorators(database.Pool))
	done, err := retain(ctx, fill, 9, "B")
	if err != nil {
		t.Fatal(err)
	}
	if done.keptFrom != 8 || len(done.dropped) != 0 {
		t.Errorf("the retention kept from %d and dropped %v, want 8 and nothing", done.keptFrom, done.dropped)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("the cursors left are %v, want %v", got, want)
	}
	if got, want := versionCounts(t, database), (map[int]int{8: 1, 9: 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("the table holds %v, want %v", got, want)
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
	if _, err := retain(ctx, fill, 9, "C"); err != nil {
		t.Fatal(err)
	}
	if got, want := versionCounts(t, database), (map[int]int{8: 1, 9: 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("after rollback and deploy retention left %v, want %v", got, want)
	}
}

// versionsEightAndNine is a table with two trees and a finished cursor at each of versions 8 and 9,
// read by a process at version 9.
func versionsEightAndNine(t *testing.T) *store.Store {
	t.Helper()
	database, _ := openFill(t)
	t.Cleanup(pmdoc.SetDisplayTreeVersionForTest(9))
	seedTrees(t, database, 8, 2)
	seedTrees(t, database, 9, 2)
	return database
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
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, started_at, owner_lock_protocol)
		values (gen_random_uuid(), 'rolled-back', now() - make_interval(secs => %f), %d)`, ago.Seconds(), store.OwnerLockProtocol))
}

// afterRollbackToAnUnrecordedBuild is the table after N1, the first release at version 9, recorded
// itself and finished its fill, and a rollback started a build that reads version 8 and records no
// version, as every release before text_tree_builds: two trees and a finished cursor at each of 8
// and 9, N1's row of text_tree_builds, and N2, the next release at 9, recorded as it boots. The
// caller writes the server_processes rows the fleet holds.
func afterRollbackToAnUnrecordedBuild(t *testing.T) *store.Store {
	t.Helper()
	database := versionsEightAndNine(t)
	bootBuild(t, database, "N1", 24*time.Hour)
	bootBuild(t, database, "N2", 0)
	return database
}

// afterTheRolledBackBuildStopped is the table after N1 at 9 recorded itself, a rollback started
// rolled-back, a build that records no version and reads 8, two hours ago, N2 at 9 booted an hour
// ago while rolled-back still served, and rolled-back's processes then stopped and deleted their
// rows of server_processes. N2's boot saw rolled-back in the fleet and recorded it with no version.
func afterTheRolledBackBuildStopped(t *testing.T) *store.Store {
	t.Helper()
	database := versionsEightAndNine(t)
	bootBuild(t, database, "N1", 3*time.Hour)
	serveUnrecorded(t, database, 2*time.Hour)
	bootBuild(t, database, "N2", time.Hour)
	seed(t, database, `delete from server_processes where commit = 'rolled-back'`)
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
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'rolled-back', %d)`,
		store.OwnerLockProtocol))

	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the cursors left are %v, want %v", got, want)
	}
}

// The rolled-back build, which records no version and reads 8, is the build that served before
// N2, and its version stays unknown after its processes stop: N2's boot recorded it with no
// version while it served. N2's pass runs the retention after those processes are gone, and
// version 8 and its cursor stay, because the build before N2 is not known.
func TestRetentionKeepsTheVersionOfAnUnknownBuildAfterItsProcessesStop(t *testing.T) {
	database := afterTheRolledBackBuildStopped(t)

	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the unknown build before N2 stopped the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with the unknown build before N2 stopped the cursors left are %v, want %v", got, want)
	}
}

// Version 8 stays while the build before the one that runs the retention is the unknown one, and
// goes once a recorded version-9 build is: N2's pass keeps it, and then N3 at 9 boots and its pass
// deletes version 8 and its cursor, since the build before N3 is N2 at 9. A process of another
// unrecorded build, long-gone, last heartbeated a minute before store.OwnerLockLegacyWindow, so it
// is not in the fleet and N3's boot records no row of it.
func TestRetentionDropsTheVersionBelowOnceTheBuildBeforeItIsRecorded(t *testing.T) {
	database := afterTheRolledBackBuildStopped(t)
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, started_at, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'long-gone', now() - interval '30 minutes', now() - make_interval(secs => %f) - interval '1 minute', %d)`,
		store.OwnerLockLegacyWindow.Seconds(), store.OwnerLockProtocol))

	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the build before N2 unknown the retention left %v, want %v", got, want)
	}

	bootBuild(t, database, "N3", 0)
	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N3")
	if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with N2 at 9 the build before N3 the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
		t.Errorf("with N2 at 9 the build before N3 the cursors left are %v, want %v", got, want)
	}
}

// A build of unknown version still in the fleet keeps its version even when a recorded build
// started after it: rolled-back served before N1, N1 recorded itself and rolled while
// rolled-back still served, and N2 boots before N1's roll ends. The build before N2 is N1 at 9,
// but rolled-back's processes still read 8, so N2's pass keeps version 8 and its cursor.
func TestRetentionKeepsTheVersionOfAnUnknownBuildStillInTheFleetBehindANewerBuild(t *testing.T) {
	database := versionsEightAndNine(t)
	serveUnrecorded(t, database, 24*time.Hour)
	bootBuild(t, database, "N1", time.Hour)
	bootBuild(t, database, "N2", 0)

	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with an unknown build in the fleet behind N1 the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with an unknown build in the fleet behind N1 the cursors left are %v, want %v", got, want)
	}
}

// announce writes the row of server_build_announcements that a fleet serving commit alone writes
// (internal/dispatch/startup's announcer), announced ago before now.
func announce(t *testing.T, database *store.Store, commit string, ago time.Duration) {
	t.Helper()
	seed(t, database, fmt.Sprintf(`insert into server_build_announcements (commit, announced_at)
		values ('%s', now() - make_interval(secs => %f))`, commit, ago.Seconds()))
}

// A build that records no version is the build before N2 even when none of its processes runs
// beside N2, because its fleet announced it while it served alone. Two paths start N2 with no
// process of the build before it in server_processes: a one-pod stack, which the component rolls
// with Recreate, and a forward recovery through the stop path at zero replicas. On each, the build
// rolled back to, rolled-back, reads 8, records no version and was announced after N1, its
// processes are gone, and N2's pass keeps version 8 and its cursor. N2 is announced in its turn,
// and the pass of N3, the next recorded build at 9, deletes version 8 and its cursor: an
// announcement of a build that records its version keeps nothing.
func TestRetentionKeepsTheVersionOfAnAnnouncedBuildNoProcessOfWhichRuns(t *testing.T) {
	for _, path := range []struct {
		name   string
		served func(t *testing.T, database *store.Store)
	}{
		{"one pod rolled with Recreate", func(t *testing.T, database *store.Store) {
			bootBuild(t, database, "N1", 3*time.Hour)
			announce(t, database, "N1", 3*time.Hour-time.Minute)
			announce(t, database, "rolled-back", 2*time.Hour)
		}},
		{"a forward recovery through the stop path", func(t *testing.T, database *store.Store) {
			announce(t, database, "rolled-back", 48*time.Hour)
			bootBuild(t, database, "N1", 3*time.Hour)
			announce(t, database, "N1", 3*time.Hour-5*time.Minute)
			announce(t, database, "rolled-back", 2*time.Hour)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := context.Background()
			database := versionsEightAndNine(t)
			path.served(t, database)
			bootBuild(t, database, "N2", time.Hour)

			pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
			if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
				t.Errorf("with the announced build before N2 unknown the retention left %v, want %v", got, want)
			}
			if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
				t.Errorf("with the announced build before N2 unknown the cursors left are %v, want %v", got, want)
			}

			announce(t, database, "N2", 50*time.Minute)
			bootBuild(t, database, "N3", 0)
			pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N3")
			if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
				t.Errorf("with N2 at 9 the build before N3 the retention left %v, want %v", got, want)
			}
			if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
				t.Errorf("with N2 at 9 the build before N3 the cursors left are %v, want %v", got, want)
			}
		})
	}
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

// N1 never becomes fleet-wide, so rollback to the still-latest announced old build emits no new
// announcement. N2 keeps its version, including after N2 itself is announced. N3 can drop it
// because the build announced before N3 is N2, whose version is recorded.
func TestRetentionKeepsThePreviousUnknownAnnouncementAfterThisBuildIsAnnounced(t *testing.T) {
	ctx := context.Background()
	database := versionsEightAndNine(t)
	announce(t, database, "rolled-back", 4*time.Hour)
	bootBuild(t, database, "N1", 3*time.Hour)
	// A stop-path rollback runs rolled-back again; its announcer writes no duplicate row.
	bootBuild(t, database, "N2", time.Hour)

	pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the last announcement unknown the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with the last announcement unknown the cursors left are %v, want %v", got, want)
	}
	if t.Failed() {
		return
	}

	announce(t, database, "N2", 30*time.Minute)
	pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("after recorded N2 is announced the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("after recorded N2 is announced the cursors left are %v, want %v", got, want)
	}
	if t.Failed() {
		return
	}

	bootBuild(t, database, "N3", 0)
	pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N3")
	if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with N2 the last other announcement, N3's retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
		t.Errorf("with N2 the last other announcement, N3's cursors left are %v, want %v", got, want)
	}
}

// A stalled N1 roll is undone without restarting the old pods. N2's boot sees them, but they
// stop before N2 is announced. The newest announcement of another build remains the unknown
// old build, so N2's retention must still keep its version and cursor after N2 is announced.
func TestRetentionKeepsTheUnknownBuildAfterAStalledRollIsUndone(t *testing.T) {
	ctx := context.Background()
	database := versionsEightAndNine(t)
	announce(t, database, "rolled-back", 4*time.Hour)
	serveUnrecorded(t, database, 4*time.Hour)
	bootBuild(t, database, "N1", 3*time.Hour)
	bootBuild(t, database, "N2", time.Hour)
	seed(t, database, `delete from server_processes where commit = 'rolled-back'`)
	announce(t, database, "N2", 30*time.Minute)

	pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("after a stalled roll is undone the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("after a stalled roll is undone the cursors left are %v, want %v", got, want)
	}
}

// partitionCalled is the partition of text_trees named name, and whether there is one.
func partitionCalled(t *testing.T, database *store.Store, name string) (store.TextTreePartition, bool) {
	t.Helper()
	partitions, err := store.TextTreePartitions(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == name {
			return p, true
		}
	}
	return store.TextTreePartition{}, false
}

// A newer build at version N+1 was retiring version N when its detach stopped partway, leaving
// text_trees_v<N> pending, and a rollback brought back a build at N. That build's first pass stores
// at N - its fill's ensure finishes the pending detach and attaches the same table again - and the
// rows the partition held stay. Were the ensure to refuse, every pass's fill would fail at its first
// store and never reach the retention, the only other step that attaches the partition again.
func TestARollbackToAVersionANewerBuildLeftPendingStoresAtItOnItsFirstPass(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	for _, version := range []int{now, now + 1} {
		if err := store.EnsureTextTreePartition(ctx, database.Pool, database.TextTreeVersions(), version); err != nil {
			t.Fatalf("make the partition of version %d: %v", version, err)
		}
	}
	seed(t, database, fmt.Sprintf(`insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to('kept/' || n, 'UTF8')), 0, %d, '\x7b7d'::bytea from generate_series(1, 5) n`, now))
	bootBuild(t, database, "newer", time.Hour)
	seed(t, database, fmt.Sprintf(`update text_tree_builds set version = %d where build_commit = 'newer'`, now+1))
	bodies := seedBroadcasts(t, database, 3)
	partition := fmt.Sprintf("text_trees_v%d", now)
	storetest.LeaveTextTreePartitionPending(t, database, partition)

	pass(ctx, database.Pool, database.TextTreeVersions(), fillPurpose(t, database), unpaced(), "current")
	if p, found := partitionCalled(t, database, partition); !found || p.DetachPending || p.From != now || p.To != now+1 {
		t.Fatalf("%s is %+v (found %t) after the first pass, want it attached from %d to %d", partition, p, found, now, now+1)
	}
	if got := versionCounts(t, database)[now]; got != 5+len(bodies) {
		t.Errorf("text_trees holds %d rows at version %d after the first pass, want the 5 it held and a tree of each of the %d texts", got, now, len(bodies))
	}
	for _, body := range bodies {
		if _, held := storedTreeOf(t, fill, pmdoc.DisplayBody, body); !held {
			t.Errorf("no tree of %q at version %d after the first pass", body, now)
		}
	}
}

// passLog runs one pass on database and answers the lines it logged, each decoded.
func passLog(t *testing.T, database *store.Store) []map[string]any {
	t.Helper()
	var logs logtest.Buffer
	pace := unpaced()
	pace.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	pass(context.Background(), database.Pool, database.TextTreeVersions(), fillPurpose(t, database), pace, "current")
	return logtest.JSONLines(t, logs.String())
}

// A fill pass whose version only a detach-pending partition covers, while another process holds
// the partition key to repair it, skips its pass and logs that at INFO, not ERROR: the other
// process repairs the partition, and the next pass tries again. The control is a real failure,
// logged at ERROR by the same capture: a pass whose ensure times out on a lock on text_trees.
func TestAFillPassBesideAnotherProcesssRepairLogsTheSkipAtInfo(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, database.TextTreeVersions(), now); err != nil {
		t.Fatalf("make the partition of version %d: %v", now, err)
	}
	storetest.LeaveTextTreePartitionPending(t, database, fmt.Sprintf("text_trees_v%d", now))
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, store.TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	lines := passLog(t, database)
	skips := 0
	for _, line := range lines {
		msg, _ := line["msg"].(string)
		switch {
		case line["level"] == "ERROR":
			t.Errorf("the pass beside another process's repair logged %q at ERROR, want its skip at INFO", msg)
		case line["level"] == "INFO" && strings.Contains(msg, "skipped its pass"):
			skips++
		}
	}
	if skips != 1 {
		t.Errorf("the pass beside another process's repair logged %d skips at INFO, want 1: %v", skips, lines)
	}

	control, _ := openFill(t)
	locker, err := pgx.ConnectConfig(ctx, control.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	held, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `lock table only public.text_trees in share update exclusive mode`); err != nil {
		t.Fatalf("control: hold text_trees: %v", err)
	}
	failed := 0
	for _, line := range passLog(t, control) {
		if line["level"] == "ERROR" {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("control: a pass whose ensure timed out on a lock on text_trees logged %d lines at ERROR, want 1", failed)
	}
	_ = held.Rollback(ctx)
}

// The retention bound's fallback, the two newest versions text_trees holds, reads through the
// parent, which a partition whose detach is pending is no longer part of: with rows at 9, 10 and 11
// and no other build recorded, a build at 11 keeps from 10, and from 9 once text_trees_v11 is
// pending.
func TestTheRetentionBoundsFallbackLeavesOutAPartitionWhoseDetachIsPending(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	for _, version := range []int{9, 10, 11} {
		if err := store.EnsureTextTreePartition(ctx, database.Pool, database.TextTreeVersions(), version); err != nil {
			t.Fatalf("make the partition of version %d: %v", version, err)
		}
		seed(t, database, fmt.Sprintf(`insert into text_trees (sum, mode, version, tree)
			select sha256(convert_to('%d/' || n, 'UTF8')), 0, %d, '\x7b7d'::bytea from generate_series(1, 2) n`, version, version))
	}
	bound := func() int {
		t.Helper()
		var keptFrom int
		if err := fill.QueryRow(ctx, retainBoundQuery, 11, "current", store.OwnerLockLegacyWindow.Seconds()).Scan(&keptFrom); err != nil {
			t.Fatalf("read the retention bound: %v", err)
		}
		return keptFrom
	}
	if got := bound(); got != 10 {
		t.Errorf("with rows at 9, 10 and 11 the bound of a build at 11 is %d, want 10", got)
	}
	storetest.LeaveTextTreePartitionPending(t, database, "text_trees_v11")
	if got := bound(); got != 9 {
		t.Errorf("with text_trees_v11 pending the bound of a build at 11 is %d, want 9", got)
	}
}
