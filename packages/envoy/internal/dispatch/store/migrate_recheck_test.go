//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func TestARunJudgesTheVersionsAnotherBootRecordsBetweenTwoOfItsMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	otherFile := pgmigrate.Identity{Name: "0003_other.up.sql", Checksum: strings.Repeat("0", 64)}
	otherSessionAppliedAt := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, table := range []struct {
		name, create, versionType string
	}{
		{name: "the runner's own table", versionType: "bigint"},
		{name: "an integer table from before the widening", versionType: "integer",
			create: "create table schema_migrations (version integer primary key, applied_at timestamptz not null default now())"},
	} {
		for _, second := range []struct {
			mode, text, applied string
		}{
			{"transactional", "insert into rn_steps (step) values (2)", "select exists(select 1 from rn_steps where step = 2)"},
			{"non-transactional", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists rn_steps_second on rn_steps (step);",
				"select to_regclass('rn_steps_second') is not null"},
		} {
			for _, ownIdentity := range []bool{false, true} {
				label := table.name + ", " + second.mode + " 0002, version 3 recorded under another file"
				if ownIdentity {
					label = table.name + ", " + second.mode + " 0002, version 3 recorded under the set's own identity"
				}
				t.Run(label, func(t *testing.T) {
					t.Parallel()
					store := openEmptyTestStore(t)
					for _, statement := range []string{"create table rn_steps (step integer)", table.create} {
						if statement == "" {
							continue
						}
						if _, err := store.Pool.Exec(ctx, statement); err != nil {
							t.Fatalf("%s: %v", statement, err)
						}
					}
					set := fstest.MapFS{
						"migrations/0001_first.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists rn_steps_first on rn_steps (step);")},
						"migrations/0002_second.up.sql": {Data: []byte(second.text)},
						"migrations/0003_third.up.sql":  {Data: []byte("insert into rn_steps (step) values (3)")},
					}
					migrations, err := pgmigrate.Load(set, "migrations")
					if err != nil {
						t.Fatalf("load the set: %v", err)
					}
					third := migrations[2]
					recorded, wantVersions, wantThirdSteps := otherFile, []int{1, 3}, 0
					if ownIdentity {
						recorded, wantVersions, wantThirdSteps = third.RecordedIdentity(), []int{1, 2, 3}, 1
					}
					builds := 0
					store.afterNonTransactionalStatement = func(context.Context, *pgx.Conn) error {
						builds++
						if builds > 1 {
							return nil
						}
						if ownIdentity {
							if _, err := store.Pool.Exec(ctx, "insert into rn_steps (step) values (3)"); err != nil {
								return err
							}
						}
						_, err := store.Pool.Exec(ctx, "insert into schema_migrations (version, applied_at, name, checksum, applied_checksum) values (3, $1, $2, $3, $4)",
							otherSessionAppliedAt, recorded.Name, recorded.Checksum, third.Checksum)
						return err
					}

					err = store.migrate(ctx, set)
					if builds == 0 {
						t.Fatalf("migrate = %v, and no concurrent build's statement ran: the other session recorded nothing, so the row proves nothing", err)
					}
					if !ownIdentity {
						if !pgmigrate.IsRefusal(err) || !strings.Contains(err.Error(), "version 3 is recorded as "+otherFile.Name) {
							t.Errorf("migrate = %v; want a refusal of version 3, recorded as %s", err, otherFile.Name)
						}
					} else if err != nil {
						t.Fatalf("migrate: %v", err)
					}
					if got := recordedVersions(t, store); !slices.Equal(got, wantVersions) {
						t.Errorf("schema_migrations records %v; want %v", got, wantVersions)
					}
					var secondApplied bool
					if err := store.Pool.QueryRow(ctx, second.applied).Scan(&secondApplied); err != nil {
						t.Fatalf("look for what 0002 makes: %v", err)
					}
					if secondApplied != ownIdentity {
						t.Errorf("0002 applied %v; want %v", secondApplied, ownIdentity)
					}
					var thirdSteps int
					if err := store.Pool.QueryRow(ctx, "select count(*) from rn_steps where step = 3").Scan(&thirdSteps); err != nil {
						t.Fatalf("count 0003's rows: %v", err)
					}
					if thirdSteps != wantThirdSteps {
						t.Errorf("rn_steps holds %d rows of step 3; want %d, the other session's alone", thirdSteps, wantThirdSteps)
					}
					var name string
					var appliedAt time.Time
					if err := store.Pool.QueryRow(ctx, "select name, applied_at from schema_migrations where version = 3").Scan(&name, &appliedAt); err != nil {
						t.Fatalf("read version 3's row: %v", err)
					}
					if name != recorded.Name || !appliedAt.Equal(otherSessionAppliedAt) {
						t.Errorf("version 3 is recorded as %s at %s; want the other session's row, %s at %s", name, appliedAt, recorded.Name, otherSessionAppliedAt)
					}
					if got := versionColumnType(t, store); got != table.versionType {
						t.Errorf("schema_migrations.version is %s after the run; want %s", got, table.versionType)
					}
				})
			}
		}
	}
}

// TestARunJudgesEveryRowAgainWhenAnotherSessionChangesTheVersionTableBetweenTwoOfItsMigrations is
// the guarantee of pgmigrate.RecheckRecordedSince through a walk of the store's runner: right after
// the step's build of 0002 (afterNonTransactionalStatement) another session renames version 1 in
// place, which leaves as many rows up to the same version, or records version 4 under another
// file. The walk refuses before 0003, transactional or not, applies.
func TestARunJudgesEveryRowAgainWhenAnotherSessionChangesTheVersionTableBetweenTwoOfItsMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, third := range []struct {
		mode, text, applied string
	}{
		{"transactional", "create table rw_third (id integer)", "select to_regclass('rw_third') is not null"},
		{"non-transactional", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists rw_first_third on rw_first (id);",
			"select to_regclass('rw_first_third') is not null"},
	} {
		for _, change := range []struct {
			name, statement, refusal string
			versions                 []int
		}{
			{name: "control: no other session", versions: []int{1, 2, 3, 4}},
			{name: "another session renames version 1 in place", statement: "update schema_migrations set name = '0001_other.up.sql' where version = 1",
				refusal: "version 1 is recorded as 0001_other.up.sql", versions: []int{1, 2}},
			{name: "another session records version 4 under another file", statement: "insert into schema_migrations (version, name, checksum) values (4, '0004_other.up.sql', repeat('0', 64))",
				refusal: "version 4 is recorded as 0004_other.up.sql", versions: []int{1, 2, 4}},
		} {
			t.Run(third.mode+" 0003, "+change.name, func(t *testing.T) {
				t.Parallel()
				store := openEmptyTestStore(t)
				set := fstest.MapFS{
					"migrations/0001_first.up.sql":  {Data: []byte("create table rw_first (id integer)")},
					"migrations/0002_second.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists rw_first_second on rw_first (id);")},
					"migrations/0003_third.up.sql":  {Data: []byte(third.text)},
					"migrations/0004_fourth.up.sql": {Data: []byte("create table rw_fourth (id integer)")},
				}
				builds := 0
				store.afterNonTransactionalStatement = func(context.Context, *pgx.Conn) error {
					builds++
					if builds > 1 || change.statement == "" {
						return nil
					}
					_, err := store.Pool.Exec(ctx, change.statement)
					return err
				}
				err := store.migrate(ctx, set)
				if builds == 0 {
					t.Fatalf("migrate = %v, and no concurrent build's statement ran: the other session changed nothing, so the walk proves nothing", err)
				}
				if change.refusal == "" {
					if err != nil {
						t.Fatalf("migrate: %v", err)
					}
				} else if !pgmigrate.IsRefusal(err) || !strings.Contains(err.Error(), change.refusal) {
					t.Errorf("migrate = %v; want a refusal that says %q", err, change.refusal)
				}
				if got := recordedVersions(t, store); !slices.Equal(got, change.versions) {
					t.Errorf("schema_migrations records %v; want %v", got, change.versions)
				}
				var thirdApplied bool
				if err := store.Pool.QueryRow(ctx, third.applied).Scan(&thirdApplied); err != nil {
					t.Fatalf("look for what 0003 makes: %v", err)
				}
				if want := change.refusal == ""; thirdApplied != want {
					t.Errorf("0003 applied %v; want %v", thirdApplied, want)
				}
			})
		}
	}
}
