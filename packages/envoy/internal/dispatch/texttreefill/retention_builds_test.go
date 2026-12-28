package texttreefill

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

var retentionFillTemplate = storetest.Filled{
	Key: "display tree retention without baseline constraint and lens nodes",
	Fill: func(ctx context.Context, database *store.Store) error {
		_, err := database.Pool.Exec(ctx, `delete from graph_nodes where kind in ($1, $2)`, kindLensKind, kindConstraint)
		return err
	},
}

func openRetentionFill(t *testing.T) (*store.Store, *store.Pool) {
	t.Helper()
	database := storetest.OpenFilled(t, retentionFillTemplate)
	fill, err := database.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	return database, fill
}

// A step-off boot can make the next version's partition before any row exists. It must not count toward the two-version fallback.
func TestRetentionUsesBuildVersions(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			ctx := context.Background()
			database, fill := openRetentionFill(t)
			for _, version := range tc.trees {
				seedTrees(t, database, version, 1)
			}
			for _, version := range tc.empty {
				if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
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

const textTreesLegacyCheckVersion = 20261221081300

var beforeTextTreePartitioning = storetest.Built{
	Key:  "release before text tree partitioning",
	From: storetest.Template1,
	Build: func(ctx context.Context, databaseURL string) error {
		migrations, err := store.EmbeddedMigrations()
		if err != nil {
			return err
		}
		var before int
		for _, migration := range migrations {
			if migration.Version < textTreesLegacyCheckVersion {
				before = max(before, migration.Version)
			}
		}
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	},
}

// The fallback must count both versions even when they share a single legacy partition.
func TestRetentionReadsTheTwoNewestVersionsOfALegacyPartitionThatHoldsTwo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenBuilt(t, beforeTextTreePartitioning)
	storetest.WithTestDeadline(t, database)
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
	fill, err := database.Pool.TextTrees()
	if err != nil {
		t.Fatal(err)
	}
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
	database := storetest.OpenFilled(t, retentionFillTemplate)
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

func TestRetentionKeepsTheRolledBackBuildDuringTheNextDeploy(t *testing.T) {
	ctx := context.Background()
	database, fill := openRetentionFill(t)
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

var versionsEightAndNineTemplate = storetest.Filled{
	Key:  "finished text tree versions 8 and 9",
	From: &retentionFillTemplate,
	Fill: func(ctx context.Context, database *store.Store) error {
		for _, version := range []int{8, 9} {
			if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
				return fmt.Errorf("make the partition of version %d: %w", version, err)
			}
		}
		_, err := database.Pool.Exec(ctx, `
			with versions(v) as (values (8), (9)), trees as (
				insert into text_trees (sum, mode, version, tree)
				select sha256(convert_to(v || '/' || n, 'UTF8')), 0, v, '\x7b7d'::bytea
				  from versions cross join generate_series(1, 2) n
			)
			insert into text_tree_rebuild (version, through, done)
			select v, now(), true from versions
		`)
		return err
	},
}

func versionsEightAndNine(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenFilled(t, versionsEightAndNineTemplate)
	t.Cleanup(pmdoc.SetDisplayTreeVersionForTest(9))
	return database
}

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

// Builds before text_tree_builds have no version to record.
func serveUnrecorded(t *testing.T, database *store.Store, ago time.Duration) {
	t.Helper()
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, started_at, owner_lock_protocol)
		values (gen_random_uuid(), 'rolled-back', now() - make_interval(secs => %f), %d)`, ago.Seconds(), store.OwnerLockProtocol))
}

func afterRollbackToAnUnrecordedBuild(t *testing.T) *store.Store {
	t.Helper()
	database := versionsEightAndNine(t)
	bootBuild(t, database, "N1", 24*time.Hour)
	bootBuild(t, database, "N2", 0)
	return database
}

// N2 records the unknown version at boot while the rolled-back build still serves.
func afterTheRolledBackBuildStopped(t *testing.T) *store.Store {
	t.Helper()
	database := versionsEightAndNine(t)
	bootBuild(t, database, "N1", 3*time.Hour)
	serveUnrecorded(t, database, 2*time.Hour)
	bootBuild(t, database, "N2", time.Hour)
	seed(t, database, `delete from server_processes where commit = 'rolled-back'`)
	return database
}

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

// A live build outside text_tree_builds must still keep the older version it reads.
func TestRetentionKeepsTheVersionOfALiveBuildThatRecordsNoVersion(t *testing.T) {
	database := afterRollbackToAnUnrecordedBuild(t)
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'rolled-back', %d)`,
		store.OwnerLockProtocol))

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with a process of an unrecorded build in the fleet the cursors left are %v, want %v", got, want)
	}
}

func TestRetentionKeepsTheVersionOfAnUnknownBuildAfterItsProcessesStop(t *testing.T) {
	database := afterTheRolledBackBuildStopped(t)

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the unknown build before N2 stopped the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with the unknown build before N2 stopped the cursors left are %v, want %v", got, want)
	}
}

// A heartbeat older than OwnerLockLegacyWindow must not keep the older version once N2 is the previous build.
func TestRetentionDropsTheVersionBelowOnceTheBuildBeforeItIsRecorded(t *testing.T) {
	database := afterTheRolledBackBuildStopped(t)
	seed(t, database, fmt.Sprintf(`insert into server_processes (instance, commit, started_at, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'long-gone', now() - interval '30 minutes', now() - make_interval(secs => %f) - interval '1 minute', %d)`,
		store.OwnerLockLegacyWindow.Seconds(), store.OwnerLockProtocol))

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the build before N2 unknown the retention left %v, want %v", got, want)
	}

	bootBuild(t, database, "N3", 0)
	pass(context.Background(), database.Pool, unpaced(), "N3")
	if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with N2 at 9 the build before N3 the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
		t.Errorf("with N2 at 9 the build before N3 the cursors left are %v, want %v", got, want)
	}
}

// The most recent recorded build does not stand in for an older build that still serves.
func TestRetentionKeepsTheVersionOfAnUnknownBuildStillInTheFleetBehindANewerBuild(t *testing.T) {
	database := versionsEightAndNine(t)
	serveUnrecorded(t, database, 24*time.Hour)
	bootBuild(t, database, "N1", time.Hour)
	bootBuild(t, database, "N2", 0)

	pass(context.Background(), database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with an unknown build in the fleet behind N1 the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("with an unknown build in the fleet behind N1 the cursors left are %v, want %v", got, want)
	}
}

func announce(t *testing.T, database *store.Store, commit string, ago time.Duration) {
	t.Helper()
	seed(t, database, fmt.Sprintf(`insert into server_build_announcements (commit, announced_at)
		values ('%s', now() - make_interval(secs => %f))`, commit, ago.Seconds()))
}

// Recreate and stop-path recovery can both leave no old process to show which version needs keeping.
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

			pass(ctx, database.Pool, unpaced(), "N2")
			if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
				t.Errorf("with the announced build before N2 unknown the retention left %v, want %v", got, want)
			}
			if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
				t.Errorf("with the announced build before N2 unknown the cursors left are %v, want %v", got, want)
			}

			announce(t, database, "N2", 50*time.Minute)
			bootBuild(t, database, "N3", 0)
			pass(ctx, database.Pool, unpaced(), "N3")
			if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
				t.Errorf("with N2 at 9 the build before N3 the retention left %v, want %v", got, want)
			}
			if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
				t.Errorf("with N2 at 9 the build before N3 the cursors left are %v, want %v", got, want)
			}
		})
	}
}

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

func TestRecordingUnknownBuildsAgainRewritesOnlyTheRowANewerStartMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenFilled(t, retentionFillTemplate)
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

// A rollback to the latest announced build emits no new announcement.
func TestRetentionKeepsThePreviousUnknownAnnouncementAfterThisBuildIsAnnounced(t *testing.T) {
	ctx := context.Background()
	database := versionsEightAndNine(t)
	announce(t, database, "rolled-back", 4*time.Hour)
	bootBuild(t, database, "N1", 3*time.Hour)
	bootBuild(t, database, "N2", time.Hour)

	pass(ctx, database.Pool, unpaced(), "N2")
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
	pass(ctx, database.Pool, unpaced(), "N2")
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
	pass(ctx, database.Pool, unpaced(), "N3")
	if got, want := versionCounts(t, database), (map[int]int{9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with N2 the last other announcement, N3's retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{9}; !slices.Equal(got, want) {
		t.Errorf("with N2 the last other announcement, N3's cursors left are %v, want %v", got, want)
	}
}

// Undoing a stalled roll need not restart the old pods or announce their build again.
func TestRetentionKeepsTheUnknownBuildAfterAStalledRollIsUndone(t *testing.T) {
	ctx := context.Background()
	database := versionsEightAndNine(t)
	announce(t, database, "rolled-back", 4*time.Hour)
	serveUnrecorded(t, database, 4*time.Hour)
	bootBuild(t, database, "N1", 3*time.Hour)
	bootBuild(t, database, "N2", time.Hour)
	seed(t, database, `delete from server_processes where commit = 'rolled-back'`)
	announce(t, database, "N2", 30*time.Minute)

	pass(ctx, database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("after a stalled roll is undone the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("after a stalled roll is undone the cursors left are %v, want %v", got, want)
	}
}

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

// If the fill cannot repair the pending detach, it fails before it can get to retention.
func TestARollbackToAVersionANewerBuildLeftPendingStoresAtItOnItsFirstPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, fill := openRetentionFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	for _, version := range []int{now, now + 1} {
		if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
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

	pass(ctx, database.Pool, unpaced(), "current")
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

func passLog(t *testing.T, database *store.Store) []map[string]any {
	t.Helper()
	var logs logtest.Buffer
	pace := unpaced()
	pace.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	pass(context.Background(), database.Pool, pace, "current")
	return logtest.JSONLines(t, logs.String())
}

// The lock on text_trees is the control: this capture must log a failed ensure at ERROR.
func TestAFillPassBesideAnotherProcesssRepairLogsTheSkipAtInfo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenFilled(t, retentionFillTemplate)
	now := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, now); err != nil {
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

	control := storetest.OpenFilled(t, retentionFillTemplate)
	storetest.DropTextTreePartition(t, control, now)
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

// The fallback reads through the parent, which excludes a partition as soon as its detach is pending.
func TestTheRetentionBoundsFallbackLeavesOutAPartitionWhoseDetachIsPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, fill := openRetentionFill(t)
	for _, version := range []int{9, 10, 11} {
		if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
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
