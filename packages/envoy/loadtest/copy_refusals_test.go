package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyRefusesATableNoRuleNames adds a table no copy rule names to a migrated database, and
// a project's partition of meaning_vectors, which the server makes at run time
// (store.EnsureMeaningVectorPartitions) and whose rows its partitioned table's rule covers, on a
// database seed-finish has finished, which holds the load test's own commit-time table
// (commit-trigger.sql) and the replay's id tables that replay-prepare moves into public
// (replayIDsDDL). The copy names the first alone, and refuses before it scrubs or multiplies
// anything.
func TestTheCopyRefusesATableNoRuleNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RUL", 1)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' partitions of meaning_vectors: %v", err)
	}
	var partition string
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name('RUL')`).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	var made bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.' || quote_ident($1)) is not null`, partition).Scan(&made); err != nil || !made {
		t.Fatalf("the server made no partition %s of meaning_vectors (err %v), so the test reads none", partition, err)
	}
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatalf("install the commit-time trigger as seed-finish does: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, replayIDsDDL); err != nil {
		t.Fatalf("make the tables of ids that the replay seed carries: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `create table copy_unruled_widgets (id integer primary key, name text)`); err != nil {
		t.Fatal(err)
	}

	unruled, err := copyCatalogRuleFailures(ctx, database.Pool, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unruled, []string{`table "copy_unruled_widgets" has no copy rule`}) {
		t.Errorf("the tables no rule names are %v, want only copy_unruled_widgets (the partition %s takes meaning_vectors' rule)", unruled, partition)
	}

	_, err = copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err == nil || !strings.Contains(err.Error(), "copy_unruled_widgets") || strings.Contains(err.Error(), partition) {
		t.Fatalf("the copy of a database holding a table no rule names answered %v, want a refusal naming copy_unruled_widgets and not %s", err, partition)
	}
	var steps int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where step <> $1`, copyStepCensus).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if steps != 0 || countTable(t, ctx, database.Pool, "issues") != 1 {
		t.Errorf("the refused copy recorded %d steps past its census and left %d issues, want none and the source's 1", steps, countTable(t, ctx, database.Pool, "issues"))
	}
}

func TestTheCopyRefusesUnclassifiedLiveColumnsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, image := range []bool{false, true} {
		t.Run(fmt.Sprintf("image_migrated=%t", image), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "COL", 1)
			opts := copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if image {
				applyCopyBehaviorMigration(t, database)
				installSupportedCopyLedger(t, database, 0)
				opts = imageMigratedCopyOptions(t, database.Pool.Config().ConnString())
				opts.Multiple = 2
				opts.AfterCopyFills = []string{"search_items"}
			}
			if _, err := database.Pool.Exec(ctx, `alter table issues add column unclassified_private_words text;
				alter table issues add column unclassified_private_uuid uuid;
				alter table issues add column unclassified_private_key integer`); err != nil {
				t.Fatal(err)
			}
			_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			for _, column := range []string{"unclassified_private_words", "unclassified_private_uuid", "unclassified_private_key"} {
				if err == nil || !strings.Contains(err.Error(), `"issues"`) || !strings.Contains(err.Error(), `"`+column+`"`) {
					t.Errorf("live column %s was not refused by table and name: %v", column, err)
				}
			}
			var progress bool
			if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&progress); err != nil {
				t.Fatal(err)
			}
			var steps int
			if progress {
				if err := database.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where step <> $1`, copyStepCensus).Scan(&steps); err != nil {
					t.Fatal(err)
				}
			}
			if image && progress || steps != 0 || countTable(t, ctx, database.Pool, "issues") != 1 {
				t.Errorf("the schema refusal wrote progress=%t and %d steps past its census, or changed the source's issue count", progress, steps)
			}
		})
	}
}

// TestTheCopyOfASourceNoRestoreLoadedNeedsItsSnapshotTime copies a database no restore loaded
// with no recovery point: the source records no snapshot, and taking the copy's own start as one
// would read as a source made at the run's start, so the copy refuses, naming -recovery-point,
// before it writes anything.
func TestTheCopyOfASourceNoRestoreLoadedNeedsItsSnapshotTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true,
	})
	if err == nil || !strings.Contains(err.Error(), "-recovery-point is required") {
		t.Fatalf("the copy of a source no restore loaded, with no recovery point, answered %v, want a refusal naming -recovery-point", err)
	}
	var progress *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != nil {
		t.Errorf("the refused copy made %s, want nothing written", *progress)
	}
}

// TestTheCopyRefusesABuildThatStarts25HoursAfterItsSnapshot: on a database no restore loaded the
// run gives the copy's build start beside its snapshot. A build 25 hours after the snapshot is
// refused, naming both times, before the copy writes anything; one 24 hours after is taken. A
// seed's build starts at its snapshot unless the run gives another start, and a database outside
// the pod, whose creation only the run knows, is refused without one.
func TestTheCopyRefusesABuildThatStarts25HoursAfterItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	snapshot := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	late := snapshot.Add(25 * time.Hour)
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: snapshot, BuildStart: late,
	})
	if err == nil || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339Nano)) || !strings.Contains(err.Error(), late.Format(time.RFC3339Nano)) {
		t.Fatalf("a copy whose build starts 25 hours after its snapshot answered %v, want a refusal naming both times", err)
	}
	var progress *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	if progress != nil {
		t.Errorf("the refused copy made %s, want nothing written", *progress)
	}

	seed := newStoreTestCopyTarget(t, database)
	src, err := readCopySource(ctx, database, seed, snapshot, snapshot.Add(24*time.Hour))
	if err != nil || !src.BuildStartedAt.Equal(snapshot.Add(24*time.Hour)) {
		t.Errorf("a build 24 hours after the snapshot: %+v, %v; want it taken with that start", src, err)
	}
	if src, err := readCopySource(ctx, database, seed, snapshot, time.Time{}); err != nil || src.Kind != copySourceSeed || !src.BuildStartedAt.Equal(snapshot) {
		t.Errorf("a seed with no build start: %+v, %v; want its build started at its snapshot %s", src, err, snapshot)
	}
	if _, err := readCopySource(ctx, database, cloudSQLCopyTarget{}, snapshot, time.Time{}); err == nil || !strings.Contains(err.Error(), "-build-start") {
		t.Errorf("a database outside the pod with no build start answered %v, want a refusal naming -build-start", err)
	}
}

// TestACopyBelowAFloorItsMultipleWasChosenForIsRefused holds checkCopyFloors to R1's floors: a
// copy whose multiple the floors chose is refused for each kind it holds below its floor, naming
// the kind, its count and its floor; one that reaches every floor passes; and a multiple the run
// gives promises no floor.
func TestACopyBelowAFloorItsMultipleWasChosenForIsRefused(t *testing.T) {
	t.Parallel()
	floors := map[string]int64{}
	reached := map[string]int64{}
	for i, kind := range copyFloorKinds {
		floors[kind] = int64(100 * (i + 1))
		reached[kind] = int64(100 * (i + 1))
	}
	short := map[string]int64{}
	for kind, n := range reached {
		short[kind] = n
	}
	short[copyKindAsks] = floors[copyKindAsks] - 1
	short[copyKindSearchWindows] = 0

	if err := checkCopyFloors(copyMultipleRule{Rule: copyRuleSmallestMultiple, Floors: floors, CopyCounts: reached}); err != nil {
		t.Errorf("a copy at every floor was refused: %v", err)
	}
	err := checkCopyFloors(copyMultipleRule{Rule: copyRuleSmallestMultiple, Floors: floors, CopyCounts: short})
	for _, want := range []string{"asks 599, below its floor of 600", "search_windows 0, below its floor of 800"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a copy short of two floors answered %v, want a refusal naming %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), copyKindIssues+" ") {
		t.Errorf("the refusal names issues, which reach their floor: %v", err)
	}
	if err := checkCopyFloors(copyMultipleRule{Rule: copyRuleGivenMultiple, Floors: floors, CopyCounts: short}); err != nil {
		t.Errorf("a copy at a multiple the run gave was held to the floors: %v", err)
	}
}
