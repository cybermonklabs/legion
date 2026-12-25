package pgmigratetest

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// SupersedeDatabase is a runner and its isolated database.
type SupersedeDatabase struct {
	Database
	Migrate Migrate
	Connect func(context.Context) (*pgx.Conn, error)
}

// RunSupersedeChecks exercises the record and skip through a store's real runner.
func RunSupersedeChecks(t *testing.T, table string, fresh func(*testing.T) SupersedeDatabase) {
	t.Helper()
	const oldName, newName = "0002_landed.up.sql", "0003_new.up.sql"
	const setup = "create table supersede_t (id integer not null); insert into supersede_t values (1);"
	const ordinaryOld = "create table supersede_l (); alter table supersede_t add column old_value integer;"
	const ordinaryNew = "create table supersede_n ();"
	concurrent := "-- pgmigrate:non-transactional\n"
	for _, tc := range []struct {
		name, old, newer                        string
		appliedOld, fail, nOnly, skipOnly, lock bool
	}{
		{name: "transactional L takes no lock", old: ordinaryOld, newer: ordinaryNew, lock: true},
		{name: "concurrent L is not built", old: concurrent + "create index concurrently if not exists supersede_old_idx on supersede_t(id);", newer: ordinaryNew},
		{name: "concurrent N records both", old: ordinaryOld, newer: concurrent + "create index concurrently if not exists supersede_new_idx on supersede_t(id);"},
		{name: "applied L is preserved", old: ordinaryOld, newer: ordinaryNew, appliedOld: true},
		{name: "failed concurrent N records neither", old: ordinaryOld, newer: concurrent + "create index concurrently if not exists supersede_new_idx on absent_supersede_table(id);", fail: true},
		{name: "failed transactional N records neither", old: ordinaryOld, newer: "create table supersede_n (); select missing_supersede_function();", fail: true},
		{name: "recorded N repairs missing L", old: ordinaryOld, newer: ordinaryNew, nOnly: true},
		{name: "skip without N reruns N", old: ordinaryOld, newer: ordinaryNew, skipOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := fresh(t)
			files := map[string]string{"0001_setup.up.sql": setup, oldName: tc.old}
			oldID := identity(oldName, tc.old)
			newSQL := "-- pgmigrate:supersedes " + oldID.String() + "\n" + tc.newer
			if strings.HasPrefix(tc.newer, concurrent) {
				newSQL = concurrent + "-- pgmigrate:supersedes " + oldID.String() + "\n" + strings.TrimPrefix(tc.newer, concurrent)
			}
			if err := rig.Migrate(ctx, identitySet(map[string]string{"0001_setup.up.sql": setup})); err != nil {
				t.Fatal(err)
			}
			var before []pgmigrate.Recorded
			var stamp time.Time
			if tc.appliedOld {
				if err := rig.Migrate(ctx, identitySet(files)); err != nil {
					t.Fatal(err)
				}
				var err error
				before, err = pgmigrate.ReadRecorded(ctx, rig, table)
				if err != nil {
					t.Fatal(err)
				}
				if err := rig.QueryRow(ctx, "select applied_at from "+table+" where version=2").Scan(&stamp); err != nil {
					t.Fatal(err)
				}
			}
			files[newName] = newSQL
			if tc.nOnly || tc.skipOnly {
				if _, err := rig.Exec(ctx, ordinaryNew); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.Exec(ctx, "insert into "+table+" (version,name,checksum,applied_checksum) values (3,$1,$2,$2)", newName, sum(newSQL)); err != nil {
					t.Fatal(err)
				}
				if tc.skipOnly {
					if _, err := rig.Exec(ctx, "insert into "+table+" (version,name,checksum,applied_checksum) values (2,$1,$2,$3);", oldName, oldID.Checksum, sum(newSQL)); err != nil {
						t.Fatal(err)
					}
					if _, err := rig.Exec(ctx, "delete from "+table+" where version=3; drop table supersede_n"); err != nil {
						t.Fatal(err)
					}
					if _, err := rig.Exec(ctx, "update "+table+" set applied_at='2003-01-01 UTC' where version=2"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.lock {
				conn, err := rig.Connect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close(context.WithoutCancel(ctx))
				tx, err := conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(ctx))
				if _, err := tx.Exec(ctx, "select * from supersede_t for update"); err != nil {
					t.Fatal(err)
				}
			}
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			start := time.Now()
			err := rig.Migrate(ctx, identitySet(files))
			elapsed := time.Since(start)
			rows, readErr := pgmigrate.ReadRecorded(ctx, rig, table)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.fail {
				if err == nil || len(rows) != 1 {
					t.Fatalf("failed N: err=%v rows=%+v", err, rows)
				}
				if strings.Contains(logs.String(), "skipped a superseded") {
					t.Fatalf("failed N logged a skip: %s", logs.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.lock && elapsed >= pgmigrate.LockTimeout {
				t.Fatalf("skip took %s, not less than lock timeout %s", elapsed, pgmigrate.LockTimeout)
			}
			if len(rows) != 3 || rows[1].Identity != oldID || rows[2].Applied != sum(newSQL) {
				t.Fatalf("version rows=%+v", rows)
			}
			var newObject bool
			if err := rig.QueryRow(ctx, "select to_regclass('supersede_n') is not null or exists (select from pg_index where indexrelid=to_regclass('supersede_new_idx') and indisvalid)").Scan(&newObject); err != nil || !newObject {
				t.Fatalf("N did not run: object=%t err=%v", newObject, err)
			}
			if tc.appliedOld {
				var after time.Time
				if err := rig.QueryRow(ctx, "select applied_at from "+table+" where version=2").Scan(&after); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(rows[1], before[1]) || !after.Equal(stamp) {
					t.Fatalf("L changed: before=%+v %s after=%+v %s", before[1], stamp, rows[1], after)
				}
			} else {
				if rows[1].Applied != rows[2].Applied {
					t.Fatalf("skip applied text=%s; N=%s", rows[1].Applied, rows[2].Applied)
				}
				var oldObject bool
				if err := rig.QueryRow(ctx, "select to_regclass('supersede_l') is not null or to_regclass('supersede_old_idx') is not null").Scan(&oldObject); err != nil || oldObject {
					t.Fatalf("L ran: object=%t err=%v", oldObject, err)
				}
				line := logs.Lines(oldName)
				if !strings.Contains(line, newName) || strings.Count(line, "skipped a superseded migration") != 1 {
					t.Fatalf("want one log line naming both: %s", logs.String())
				}
				if tc.skipOnly {
					var preserved bool
					if err := rig.QueryRow(ctx, "select applied_at='2003-01-01 UTC' from "+table+" where version=2").Scan(&preserved); err != nil || !preserved {
						t.Fatalf("skip row timestamp preserved=%t err=%v", preserved, err)
					}
				}
			}
			if err := rig.Migrate(ctx, identitySet(files)); err != nil {
				t.Fatalf("rerun: %v", err)
			}
			after, err := pgmigrate.ReadRecorded(ctx, rig, table)
			if err != nil || !reflect.DeepEqual(after, rows) {
				t.Fatalf("rerun changed rows: %+v => %+v: %v", rows, after, err)
			}
			t.Logf("%s: applied L=%t, rows=%+v", tc.name, tc.appliedOld, rows)
		})
	}
	t.Run("another process applies L after planning before concurrent N records", func(t *testing.T) {
		ctx := testwait.Context(t)
		rig := fresh(t)
		if err := rig.Migrate(ctx, identitySet(map[string]string{"0001_setup.up.sql": setup})); err != nil {
			t.Fatal(err)
		}
		conn, err := rig.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.WithoutCancel(ctx))
		writer, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(context.WithoutCancel(ctx))
		if _, err := writer.Exec(ctx, "insert into supersede_t values (2)"); err != nil {
			t.Fatal(err)
		}
		const raceOld = "create table supersede_l ();"
		newSQL := concurrent + "-- pgmigrate:supersedes " + identity(oldName, raceOld).String() + "\ncreate index concurrently if not exists supersede_new_idx on supersede_t(id);"
		files := identitySet(map[string]string{"0001_setup.up.sql": setup, oldName: raceOld, newName: newSQL})
		done := make(chan error, 1)
		go func() { done <- rig.Migrate(ctx, files) }()
		testwait.Until(t, "N's concurrent build has begun", func() (bool, bool) {
			var exists bool
			err := rig.QueryRow(ctx, "select to_regclass('supersede_new_idx') is not null").Scan(&exists)
			return exists, err == nil && exists
		})
		if _, err := writer.Exec(ctx, "create table supersede_l ()"); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(ctx, "insert into "+table+" (version,name,checksum,applied_checksum,applied_at) values (2,$1,$2,$2,'2001-01-01 UTC')", oldName, sum(raceOld)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "concurrent N completes", done); err != nil {
			t.Fatal(err)
		}
		var checksum string
		var preserved bool
		if err := rig.QueryRow(ctx, "select applied_checksum, applied_at='2001-01-01 UTC' from "+table+" where version=2").Scan(&checksum, &preserved); err != nil || checksum != sum(raceOld) || !preserved {
			t.Fatalf("L race checksum=%s timestamp preserved=%t err=%v", checksum, preserved, err)
		}
	})
}
