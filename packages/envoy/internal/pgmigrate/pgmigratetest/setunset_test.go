package pgmigratetest

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// CheckCensusNamesTheMigrationsItReads and auditMigrationLocks, whose only change is testdbcost's
// measurement of each migration they apply by their own code, do the same database work with the
// recorder set and unset (packages/envoy/testdbcost/setunset): the same values and errors, and the
// same statements in the same order. In each copy of the binary the scenario runs the census check
// over a set of two migrations and a census on a database of its own, audits the locks of two
// migrations and one that fails, and runs the census check over a set whose migration fails. It
// prints each answer.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "pgmigrate_setunset"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			set := fstest.MapFS{
				"migrations/0001_probe.up.sql":      {Data: []byte("create table census_probe (n int)")},
				"migrations/0002_insert.up.sql":     {Data: []byte("insert into census_probe values (1)")},
				"migrations/0002_insert.census.sql": {Data: []byte("-- 0001_probe ships in an earlier release.\nselect count(*)::bigint from census_probe")},
			}
			err = CheckCensusNamesTheMigrationsItReads(ctx, conn, set, "migrations", 1)
			setunset.Value(t, "CheckCensusNamesTheMigrationsItReads: %v", err)
			if err != nil {
				t.Fatal(err)
			}
			// An empty census_probe reads as sum 0, a value both copies print, rather than a NULL
			// the scan refuses, which would end the copy before the comparison.
			var sum int
			err = conn.QueryRow(ctx, "select coalesce(sum(n), 0) from census_probe").Scan(&sum)
			setunset.Value(t, "the census set's rows: %d, %v", sum, err)
			if err != nil {
				t.Fatal(err)
			}
			for _, migration := range []pgmigrate.Migration{
				{Version: 3, Name: "0003_audit.up.sql", SQL: "create table audit_probe (n int)"},
				{Version: 4, Name: "0004_audit.up.sql", SQL: "insert into audit_probe values (2)"},
				{Version: 5, Name: "0005_refused.up.sql", SQL: "select 1 / 0"},
			} {
				err := auditMigrationLocks(ctx, conn, migration)
				setunset.Value(t, "auditMigrationLocks %s: %v", migration.Name, err)
			}
			bad := fstest.MapFS{"migrations/0006_refused.up.sql": {Data: []byte("select 1 / 0")}}
			setunset.Value(t, "CheckCensusNamesTheMigrationsItReads of refused SQL: %v", CheckCensusNamesTheMigrationsItReads(ctx, conn, bad, "migrations", 1))
		},
	})
}
