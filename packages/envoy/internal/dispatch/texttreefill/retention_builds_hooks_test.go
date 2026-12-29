//go:build testhooks

package texttreefill

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
