package storeshape

import (
	"strings"
	"testing"
)

func TestAShapeLeavesOutOnlyTheTwoSyncSettingsOfAFixture(t *testing.T) {
	t.Parallel()
	for create, want := range map[string]string{
		"CREATE TABLE events.a (`x` UInt8) ENGINE = MergeTree ORDER BY x SETTINGS index_granularity = 8192, fsync_after_insert = 1, fsync_part_directory = 1 COMMENT 'a'": "CREATE TABLE events.a (`x` UInt8) ENGINE = MergeTree ORDER BY x SETTINGS index_granularity = 8192 COMMENT 'a'",
		"CREATE TABLE events.b (`x` UInt8) ENGINE = MergeTree ORDER BY x SETTINGS fsync_after_insert = 0, fsync_part_directory = 0":                                       "CREATE TABLE events.b (`x` UInt8) ENGINE = MergeTree ORDER BY x",
		"CREATE TABLE events.c (`x` UInt8) ENGINE = MergeTree ORDER BY x SETTINGS old_parts_lifetime = 481, fsync_after_insert = 0":                                       "CREATE TABLE events.c (`x` UInt8) ENGINE = MergeTree ORDER BY x SETTINGS old_parts_lifetime = 481",
		"CREATE VIEW events.d AS SELECT 1": "CREATE VIEW events.d AS SELECT 1",
	} {
		if got := withoutSyncSettings(create); got != want {
			t.Errorf("withoutSyncSettings(%q) = %q, want %q", create, got, want)
		}
	}
}

func TestAShapeComparesTheSetOfSnapshotContents(t *testing.T) {
	t.Parallel()
	twice := snapshotContents("s1\tr1\t2\ns1\tr2\t2\ns2\tr2\t2\ns2\tr1\t2")
	once := snapshotContents("s3\tr2\t2\ns3\tr1\t2")
	if twice != once {
		t.Errorf("two snapshots of the same rows read %q, one reads %q", twice, once)
	}
	if other := snapshotContents("s1\tr1\t2\ns1\tr2\t2\ns2\tr3\t1"); other == once {
		t.Errorf("a snapshot of other rows was not seen: %q", other)
	}
}

func TestDifferencesNameEachItemMissingOrUnequalOnEitherSide(t *testing.T) {
	t.Parallel()
	got := map[string]string{"same": "1", "unequal": "2", "only here": "3"}
	want := map[string]string{"same": "1", "unequal": "4", "only fresh": "5"}
	differences := Differences(got, want)
	if len(differences) != 3 {
		t.Fatalf("%d differences, want 3: %q", len(differences), differences)
	}
	for i, key := range []string{"only fresh", "unequal", "only here"} {
		if !strings.HasPrefix(differences[i], key+" differs") {
			t.Errorf("difference %d is %q, want one of %q", i, differences[i], key)
		}
	}
}
