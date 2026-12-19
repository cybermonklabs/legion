package store

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestAppliedChecksumMismatchesReportsDeletedExpectedVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	files := craftedSet(map[string]string{"0001_a.up.sql": "create table a (id integer);", "0002_b.up.sql": "create table b (id integer);"})
	if err := store.migrate(ctx, files); err != nil {
		t.Fatal(err)
	}
	applied := map[int]appliedFile{
		1: {name: "0001_a.up.sql", checksum: pgmigrate.Checksum([]byte("create table a (id integer);"))},
		2: {name: "0002_b.up.sql", checksum: pgmigrate.Checksum([]byte("create table b (id integer);"))},
	}
	const database = "the deleted-history regression database"
	if mismatches := appliedChecksumMismatches(t, ctx, store, database, applied); len(mismatches) != 0 {
		t.Fatal(mismatches)
	}
	for _, version := range []int{1, 2} {
		if _, err := store.Pool.Exec(ctx, "delete from schema_migrations where version = $1", version); err != nil {
			t.Fatal(err)
		}
		mismatches := appliedChecksumMismatches(t, ctx, store, database, applied)
		if len(mismatches) != version {
			t.Fatalf("after deleting %d expected rows: %v", version, mismatches)
		}
		for _, text := range []string{database, applied[version].name, "version " + strconv.Itoa(version)} {
			if !strings.Contains(mismatches[version-1], text) {
				t.Errorf("missing-version diagnostic %q omits %q", mismatches[version-1], text)
			}
		}
	}
}
