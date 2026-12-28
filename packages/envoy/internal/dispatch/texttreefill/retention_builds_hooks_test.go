//go:build testhooks

package texttreefill

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

// A rolled-back build that records no version serves version 8 while N2 deploys: its processes
// are in server_processes, and the only other build text_tree_builds holds is N1 at 9. N2's first
// pass finds the version-9 fill finished and runs the retention, which keeps the two newest table
// versions while a process of an unrecorded build is in the fleet, so version 8 and its cursor
// stay for the build that reads them.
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

// The rolled-back build, which records no version and reads 8, is the build that served before
// N2, and its version stays unknown after its processes stop: N2's boot recorded it with no
// version while it served. N2's pass runs the retention after those processes are gone, and
// version 8 and its cursor stay, because the build before N2 is not known.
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

// A build of unknown version still in the fleet keeps its version even when a recorded build
// started after it: rolled-back served before N1, N1 recorded itself and rolled while
// rolled-back still served, and N2 boots before N1's roll ends. The build before N2 is N1 at 9,
// but rolled-back's processes still read 8, so N2's pass keeps version 8 and its cursor.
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

	pass(ctx, database.Pool, unpaced(), "N2")
	if got, want := versionCounts(t, database), (map[int]int{8: 2, 9: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("after a stalled roll is undone the retention left %v, want %v", got, want)
	}
	if got, want := cursorVersions(t, database), []int{8, 9}; !slices.Equal(got, want) {
		t.Errorf("after a stalled roll is undone the cursors left are %v, want %v", got, want)
	}
}
