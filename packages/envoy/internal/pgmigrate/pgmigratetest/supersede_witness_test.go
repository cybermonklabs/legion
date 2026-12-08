package pgmigratetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func supersedeTestDatabase(t *testing.T) *pgx.Conn {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL must name the isolated test server")
	}
	database := testdb.DatabaseOn(t, server, "", "supersede_case")
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		t.Fatal("parse the isolated case database:", err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config.ConnConfig)
	if err != nil {
		t.Fatal("connect to the isolated case database:", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(context.Background(), "create table schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), "+pgmigrate.IdentityColumns+")"); err != nil {
		t.Fatal(err)
	}
	return conn
}

// Execute the example case's SQL in every declared history, using the native skip/record
// primitives. This checks case data, not old-server compatibility, which the two-build suite owns.
func checkCaseHistories(t *testing.T, base, head []pgmigrate.Migration, pair SupersedePair) {
	t.Helper()
	applied, pending, empty := pair.Histories()
	for _, row := range []struct {
		name    string
		history SupersedeHistory
	}{{"L applied", applied}, {"L pending", pending}, {"empty", empty}} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			conn := supersedeTestDatabase(t)
			seen := map[int]bool{}
			migrate := func(set []pgmigrate.Migration, through int) error {
				for _, migration := range set {
					if migration.Version > through || seen[migration.Version] {
						continue
					}
					if _, skipped, err := pgmigrate.SkipSuperseded(ctx, conn, "schema_migrations", set, migration); err != nil {
						return err
					} else if !skipped {
						if _, err := conn.Exec(ctx, migration.SQL); err != nil {
							return fmt.Errorf("%s: %w", migration.Name, err)
						}
						if err := pgmigrate.Record(ctx, conn, "schema_migrations", migration); err != nil {
							return err
						}
					}
					seen[migration.Version] = true
				}
				return nil
			}
			if err := PrepareSuperseded(ctx, row.history, SupersedeSteps{
				Through: func(_ context.Context, version int) error { return migrate(base, version) },
				Head:    func(_ context.Context) error { return migrate(head, pair.Superseding.Version) },
				Exec:    func(ctx context.Context, sql string) error { _, err := conn.Exec(ctx, sql); return err },
			}); err != nil {
				t.Fatal(err)
			}
			for _, assertion := range pair.Case.Assertions {
				if err := supersedeAssertion(ctx, conn, assertion); err != nil {
					t.Fatalf("%s: %v", assertion.Name, err)
				}
			}
			if err := supersedeConsumerSetup(ctx, conn, pair.Case.ConsumerSetup); err != nil {
				t.Fatal(err)
			}
			query := "select jsonb_build_object('label', label) from widgets where id = 'w1'"
			if pair.Landed.Name == labelsName {
				query = "select jsonb_build_object('label', label, 'uses', uses) from widget_labels where id = 'w1'"
			}
			var answer json.RawMessage
			if err := conn.QueryRow(ctx, query).Scan(&answer); err != nil {
				t.Fatal(err)
			}
			if err := SupersedeJSONMatch(pair.Case.ConsumerProbes[0].Expected, answer); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSupersedeConsumerSetupDistinguishesQuotedObjectIdentitiesAndRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := supersedeTestDatabase(t)
	if _, err := conn.Exec(ctx, `create schema "guard.a"; create schema guard;
		create table "guard.a".b (id integer primary key, "value.with.dots" text);
		insert into "guard.a".b values (1, 'original')`); err != nil {
		t.Fatal(err)
	}
	err := supersedeConsumerSetup(ctx, conn, `update "guard.a".b set "value.with.dots" = 'changed';
		alter table "guard.a".b set schema guard;
		alter table guard.b rename to "a.b"`)
	if err == nil || !strings.Contains(err.Error(), "schema objects") {
		t.Fatalf("a move/rename with the same unquoted dotted identity was accepted: %v", err)
	}
	var value string
	if err := conn.QueryRow(ctx, `select "value.with.dots" from "guard.a".b where id = 1`).Scan(&value); err != nil || value != "original" {
		t.Fatalf("the refused setup was not rolled back: value %q, %v", value, err)
	}
	var moved bool
	if err := conn.QueryRow(ctx, `select to_regclass('guard."a.b"') is not null`).Scan(&moved); err != nil || moved {
		t.Fatalf("the moved object survived rollback: %t, %v", moved, err)
	}
	if err := supersedeConsumerSetup(ctx, conn, `update "guard.a".b set "value.with.dots" = 'row-only'`); err != nil {
		t.Fatal("row-only control:", err)
	}
	if err := conn.QueryRow(ctx, `select "value.with.dots" from "guard.a".b where id = 1`).Scan(&value); err != nil || value != "row-only" {
		t.Fatalf("the permitted row update was not committed: value %q, %v", value, err)
	}
}
