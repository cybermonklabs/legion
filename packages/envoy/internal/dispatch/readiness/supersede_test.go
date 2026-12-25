package readiness_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadinessRefusesASkippedMigrationWithoutWritingItsRows(t *testing.T) {
	t.Parallel()
	for _, withN := range []bool{true, false} {
		t.Run(map[bool]string{true: "N recorded", false: "N rollback removed its row"}[withN], func(t *testing.T) {
			ctx := testwait.Context(t)
			database, build := readyBuild(t)
			set, err := store.EmbeddedVersions()
			if err != nil {
				t.Fatal(err)
			}
			old := set[0]
			const newName = "99991231235959_superseder.up.sql"
			newText := pgmigrate.Checksum([]byte("superseder text"))
			exec(t, database, "update schema_migrations set applied_checksum=$1 where version=$2", newText, old.Version)
			if withN {
				exec(t, database, "insert into schema_migrations(version,name,checksum,applied_checksum) values(99991231235959,$1,$2,$2)", newName, newText)
			}
			before, err := pgmigrate.ReadRecorded(ctx, database.Pool, "schema_migrations")
			if err != nil {
				t.Fatal(err)
			}
			_, err = readiness.Check(ctx, database.Pool, build)
			if err == nil || !pgmigrate.IsRefusal(err) || !strings.Contains(err.Error(), old.Name) || !strings.Contains(err.Error(), "newest release") || (withN && !strings.Contains(err.Error(), newName)) {
				t.Fatalf("readiness refusal=%v", err)
			}
			if strings.Contains(err.Error(), "reset") || strings.Contains(err.Error(), "-- replaces:") {
				t.Fatalf("unsafe refusal=%v", err)
			}
			after, err := pgmigrate.ReadRecorded(ctx, database.Pool, "schema_migrations")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("readiness changed rows: %v", err)
			}
		})
	}
}
