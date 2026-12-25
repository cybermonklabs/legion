package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // The shared checks capture the process's default logger.
func TestASupersededMigrationIsSkipped(t *testing.T) {
	pgmigratetest.RunSupersedeChecks(t, versionTable, func(t *testing.T) pgmigratetest.SupersedeDatabase {
		s := openEmptyTestStore(t)
		return pgmigratetest.SupersedeDatabase{Database: s.Pool, Migrate: s.migrate, Connect: func(ctx context.Context) (*pgx.Conn, error) {
			return pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
		}}
	})
	const oldName, newName = "0002_landed.up.sql", "0003_new.up.sql"
	const oldSQL = "create table supersede_l ();"
	old := pgmigrate.Identity{Name: oldName, Checksum: pgmigrate.Checksum([]byte(oldSQL))}
	newSQL := "-- pgmigrate:supersedes " + old.String() + "\ncreate table supersede_n ();"
	newID := pgmigrate.Identity{Name: newName, Checksum: pgmigrate.Checksum([]byte(newSQL))}
	files := func() fstest.MapFS {
		return fstest.MapFS{"migrations/0001_first.up.sql": {Data: []byte("select 1;")}, "migrations/" + oldName: {Data: []byte(oldSQL)}, "migrations/" + newName: {Data: []byte(newSQL)}}
	}
	t.Run("recorded versions", func(t *testing.T) {
		for _, mode := range []struct {
			name             string
			nonTransactional bool
		}{
			{name: "transactional"},
			{name: "nontransactional", nonTransactional: true},
		} {
			t.Run(mode.name, func(t *testing.T) {
				for _, tc := range []struct {
					name string
					want []int
				}{
					{name: "new pair", want: []int{1, 3, 2}},
					{name: "preexisting applied L", want: []int{3}},
					{name: "N present L absent repair", want: []int{2}},
					{name: "another runner records the pair after planning"},
					{name: "failed N records nothing"},
				} {
					t.Run(tc.name, func(t *testing.T) {
						ctx := testwait.Context(t)
						s := openEmptyTestStore(t)
						set := files()
						set["migrations/0001_first.up.sql"] = &fstest.MapFile{Data: []byte("create table supersede_results (id integer);")}
						newerSQL := newSQL
						if mode.nonTransactional {
							newerSQL = "-- pgmigrate:non-transactional\n-- pgmigrate:supersedes " + old.String() +
								"\ncreate index concurrently if not exists supersede_n_idx on supersede_results (id);"
						}
						if tc.name == "failed N records nothing" {
							if mode.nonTransactional {
								newerSQL = strings.Replace(newerSQL, "on supersede_results", "on missing_supersede_results", 1)
							} else {
								newerSQL += "\nselect missing_supersede_results();"
							}
						}
						set["migrations/"+newName] = &fstest.MapFile{Data: []byte(newerSQL)}
						directory, err := fs.Sub(set, "migrations")
						if err != nil {
							t.Fatal(err)
						}
						var winner []int
						var winnerErr error
						switch tc.name {
						case "preexisting applied L":
							if _, err := s.MigrateVersions(ctx, directory, []int{1, 2}); err != nil {
								t.Fatal(err)
							}
						case "N present L absent repair":
							if _, err := s.MigrateVersions(ctx, directory, nil); err != nil {
								t.Fatal(err)
							}
							if _, err := s.Pool.Exec(ctx, "delete from schema_migrations where version = 2"); err != nil {
								t.Fatal(err)
							}
						case "another runner records the pair after planning", "failed N records nothing":
							if _, err := s.MigrateVersions(ctx, directory, []int{1}); err != nil {
								t.Fatal(err)
							}
							if tc.name == "another runner records the pair after planning" {
								other := openStoreAt(t, s.Pool.Config().ConnString())
								acquires := 0
								s = storeWithPool(t, s.Pool.Config().ConnString(), func(config *pgxpool.Config) {
									config.BeforeAcquire = func(ctx context.Context, _ *pgx.Conn) bool {
										acquires++
										if acquires == 2 {
											winner, winnerErr = other.MigrateVersions(ctx, directory, nil)
										}
										return true
									}
								})
							}
						}
						got, err := s.MigrateVersions(ctx, directory, nil)
						if tc.name == "failed N records nothing" {
							if err == nil || !strings.Contains(err.Error(), "missing_supersede_results") {
								t.Fatalf("MigrateVersions answered %v, %v; want N's statement failure", got, err)
							}
						} else if err != nil {
							t.Fatal(err)
						}
						if !slices.Equal(got, tc.want) || tc.want == nil && got != nil {
							t.Errorf("MigrateVersions answered %#v; want %#v", got, tc.want)
						}
						if tc.name == "another runner records the pair after planning" {
							if winnerErr != nil || !slices.Equal(winner, []int{3, 2}) {
								t.Errorf("other runner answered %v, %v; want [3 2], nil", winner, winnerErr)
							}
						}
						wantRecorded := []int{1, 2, 3}
						if tc.name == "failed N records nothing" {
							wantRecorded = []int{1}
						}
						if recorded := recordedVersions(t, s); !slices.Equal(recorded, wantRecorded) {
							t.Errorf("schema_migrations records %v; want %v", recorded, wantRecorded)
						}
						var oldExists bool
						if err := s.Pool.QueryRow(ctx, "select to_regclass('supersede_l') is not null").Scan(&oldExists); err != nil {
							t.Fatal(err)
						}
						if wantOld := tc.name == "preexisting applied L"; oldExists != wantOld {
							t.Errorf("L ran=%t; want %t", oldExists, wantOld)
						}
					})
				}
			})
		}
	})
	baseline := "-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) + "\n-- pgmigrate:release " + strings.Repeat("b", 40) + "\n" +
		(pgmigrate.Covered{Version: 2, Identity: old, Applied: newID.Checksum}).Line() + "\n" +
		(pgmigrate.Covered{Version: 3, Identity: newID, Applied: newID.Checksum}).Line() + "\ncreate table supersede_n ();"
	for _, name := range []string{"prefix below N", "exact list with baseline", "partial table records skip and baseline", "versions pending and skipped", "baseline from empty"} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			s := openEmptyTestStore(t)
			set := files()
			if name != "prefix below N" && name != "versions pending and skipped" {
				set["migrations/0004_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baseline)}
			}
			if name == "partial table records skip and baseline" {
				if err := s.migrate(ctx, fstest.MapFS{"migrations/0001_first.up.sql": set["migrations/0001_first.up.sql"]}); err != nil {
					t.Fatal(err)
				}
			}
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			if name == "versions pending and skipped" {
				conn, err := s.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				check, err := pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, versionTable)
				conn.Release()
				if err != nil {
					t.Fatal(err)
				}
				var report strings.Builder
				check.Write(&report)
				if !strings.Contains(report.String(), "next boot skips "+oldName) || !strings.Contains(report.String(), newName) {
					t.Fatal(report.String())
				}
			}
			switch name {
			case "prefix below N":
				err = s.migrateThrough(ctx, set, 2)
			case "exact list with baseline":
				var directory fs.FS
				directory, err = fs.Sub(set, "migrations")
				if err == nil {
					_, err = s.MigrateVersions(ctx, directory, []int{1, 2, 3, 4})
				}
			default:
				err = s.migrate(ctx, set)
			}
			if err != nil {
				t.Fatal(err)
			}
			var oldExists bool
			if err := s.Pool.QueryRow(ctx, "select to_regclass('supersede_l') is not null").Scan(&oldExists); err != nil {
				t.Fatal(err)
			}
			wantOld := name == "prefix below N" || name == "exact list with baseline"
			if oldExists != wantOld {
				t.Fatalf("L exists=%t; want %t", oldExists, wantOld)
			}
			rows, err := pgmigrate.ReadRecorded(ctx, s.Pool, versionTable)
			if err != nil {
				t.Fatal(err)
			}
			wantRows := 3
			if name == "prefix below N" {
				wantRows = 2
			}
			if name == "exact list with baseline" || name == "partial table records skip and baseline" || name == "baseline from empty" {
				wantRows = 4
			}
			if len(rows) != wantRows {
				t.Fatalf("rows=%+v; want %d versions", rows, wantRows)
			}
			for _, row := range rows {
				if row.Version == 2 && (row.Identity != old || row.Applied != map[bool]string{true: old.Checksum, false: newID.Checksum}[wantOld]) {
					t.Fatalf("L row=%+v", row)
				}
			}
			if name == "versions pending and skipped" {
				check := pgmigrate.CheckRecorded(migrations, rows)
				var report strings.Builder
				check.Write(&report)
				if !strings.Contains(report.String(), "skipped "+oldName) || !strings.Contains(report.String(), newName) {
					t.Fatal(report.String())
				}
			}
		})
	}
	t.Run("another process applies L after the plan before transactional N", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := openEmptyTestStore(t)
		set := files()
		migrations, err := pgmigrate.LoadBuilt(set, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		recorded, err := s.prepareVersionTable(ctx, migrations)
		if err != nil {
			t.Fatal(err)
		}
		plan := pgmigrate.PlanRun(migrations, recorded, pgmigrate.Through(3), pgmigrate.NormalRun)
		oldSet := files()
		delete(oldSet, "migrations/"+newName)
		if err := s.migrate(ctx, oldSet); err != nil {
			t.Fatal(err)
		}
		before, err := pgmigrate.ReadRecorded(ctx, s.Pool, versionTable)
		if err != nil {
			t.Fatal(err)
		}
		var beforeStamp string
		if err := s.Pool.QueryRow(ctx, "select applied_at::text from schema_migrations where version=2").Scan(&beforeStamp); err != nil {
			t.Fatal(err)
		}
		for _, step := range plan.Steps {
			if err := s.applyMigration(ctx, migrations, step); err != nil {
				t.Fatal(err)
			}
		}
		after, err := pgmigrate.ReadRecorded(ctx, s.Pool, versionTable)
		if err != nil || len(after) != 3 || after[1] != before[1] {
			t.Fatalf("L race changed rows: before=%+v after=%+v err=%v", before, after, err)
		}
		var unchanged bool
		if err := s.Pool.QueryRow(ctx, "select applied_at::text=$1 from schema_migrations where version=2", beforeStamp).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("L timestamp preserved=%t: %v", unchanged, err)
		}
		var newerExists bool
		if err := s.Pool.QueryRow(ctx, "select to_regclass('supersede_n') is not null").Scan(&newerExists); err != nil || !newerExists {
			t.Fatalf("N ran=%t: %v", newerExists, err)
		}
	})
	for _, deferredSuperseder := range []bool{true, false} {
		t.Run(fmt.Sprintf("deferred superseder=%t refused", deferredSuperseder), func(t *testing.T) {
			s := openEmptyTestStore(t)
			oldVersion, newVersion := 1, 20261221100612
			if !deferredSuperseder {
				oldVersion, newVersion = newVersion, newVersion+1
			}
			oldName := fmt.Sprintf("%d_old.up.sql", oldVersion)
			newName := fmt.Sprintf("%d_new.up.sql", newVersion)
			set := fstest.MapFS{"migrations/" + oldName: {Data: []byte(oldSQL)}, "migrations/" + newName: {Data: []byte("-- pgmigrate:supersedes " + oldName + " sha256:" + old.Checksum + "\nselect 2;")}}
			err := s.migrate(testwait.Context(t), set)
			if err == nil || !strings.Contains(err.Error(), "deferred") || !strings.Contains(err.Error(), oldName) || !strings.Contains(err.Error(), newName) {
				t.Fatalf("refusal=%v", err)
			}
		})
	}
}
