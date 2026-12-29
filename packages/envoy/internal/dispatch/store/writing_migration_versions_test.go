package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestARunRefusesARowChangedBetweenItsSteps changes rows after one step finishes and checks
// the next step's verdict and whether it needed to read all rows. The rollback case recreates
// the rolled-back row from another session so a premature fingerprint would still match.
func TestARunRefusesARowChangedBetweenItsSteps(t *testing.T) {
	// Not parallel: each case reads its run counters from the default logger.
	texts := map[int]string{
		5:  "create table between_steps_5 (id int)",
		10: "create table between_steps_10 (id int)",
		15: "create table between_steps_15 (id int)",
		20: "create table between_steps_20 (id int)",
		40: "create table between_steps_40 (id int)",
	}
	name := func(version int) string { return fmt.Sprintf("%04d_step_%d.up.sql", version, version) }
	sum := func(version int) string { return pgmigrate.Checksum([]byte(texts[version])) }
	other := pgmigrate.Checksum([]byte("another text"))
	insert := func(version int, name, checksum string) string {
		return fmt.Sprintf("insert into schema_migrations (version, name, checksum, applied_checksum) values (%d, '%s', '%s', '%s')", version, name, checksum, checksum)
	}
	for _, tc := range []struct {
		name    string
		change  string
		refused int
	}{
		{"no change, the control", "select 1", 0},
		{"a judged row updated in place to the identity of the pending step 40", fmt.Sprintf("update schema_migrations set name = '%s', checksum = '%s' where version = 20", name(40), sum(40)), 20},
		{"a row inserted below every step under another identity", insert(5, name(5), other), 5},
		{"a judged row deleted and inserted again under another identity", "delete from schema_migrations where version = 20; " + insert(20, name(20), other), 20},
		{"a row inserted with the name and checksum of an applied file", insert(15, name(20), sum(20)), 15},
		{"a row inserted under a renamed file", insert(15, "0015_renamed.up.sql", sum(15)), 15},
		{"a row inserted with a moved checksum", insert(15, name(15), other), 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			set := fstest.MapFS{"migrations/" + name(30): {Data: []byte(tc.change)}}
			for version, text := range texts {
				set["migrations/"+name(version)] = &fstest.MapFile{Data: []byte(text)}
			}
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			st, logs := openFingerprintStore(t)
			_, err = st.applyPending(ctx, migrations, func(version int) bool { return version != 5 && version != 15 })
			switch {
			case tc.refused == 0 && err != nil:
				t.Fatalf("the run that changes no row: %v", err)
			case tc.refused != 0 && !pgmigrate.IsRefusal(err):
				t.Fatalf("the run answered %v, want a refusal of version %d", err, tc.refused)
			case tc.refused != 0 && !strings.Contains(err.Error(), fmt.Sprintf("version %d is recorded as", tc.refused)):
				t.Errorf("the refusal does not name version %d: %v", tc.refused, err)
			}
			if tc.refused == 0 {
				checkVersionRechecks(t, logs, 3, 1)
			} else {
				checkVersionRechecks(t, logs, 2, 2)
			}
			rows, err := st.Pool.Query(ctx, "select version from schema_migrations order by version")
			if err != nil {
				t.Fatal(err)
			}
			versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(versions, 30) {
				t.Fatalf("schema_migrations records %v: step 30, which writes the change, did not run, so the case proves nothing", versions)
			}
			var made bool
			if err := st.Pool.QueryRow(ctx, "select to_regclass('between_steps_40') is not null").Scan(&made); err != nil {
				t.Fatal(err)
			}
			if ran := slices.Contains(versions, 40); ran != (tc.refused == 0) || made != (tc.refused == 0) {
				t.Errorf("step 40 recorded: %t, its table made: %t (schema_migrations records %v); want both %t", ran, made, versions, tc.refused == 0)
			}
		})
	}
	runFingerprintCases(t)
}

func checkVersionRechecks(t *testing.T, logs *logtest.Recorder, fast, full int64) {
	t.Helper()
	record := oneLine(t, logs, "pgmigrate: rechecked the recorded versions")
	got := map[string]int64{}
	record.Attrs(func(attr slog.Attr) bool {
		got[attr.Key] = attr.Value.Int64()
		return true
	})
	if got["fingerprint_matches"] != fast || got["full_checks"] != full {
		t.Errorf("rechecks = %d fingerprint matches, %d full checks; want %d and %d", got["fingerprint_matches"], got["full_checks"], fast, full)
	}
}

func runFingerprintCases(t *testing.T) {
	t.Run("a different session changes a row between steps", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		other := fingerprintWriter(t, st)
		st.beforeStep = func(ctx context.Context, m pgmigrate.Migration) error {
			if m.Version != 20 {
				return nil
			}
			tag, err := other.Exec(ctx, `update schema_migrations set applied_checksum = 'different' where version = 10`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("changed %d rows between steps: %v", tag.RowsAffected(), err)
			}
			return nil
		}
		set := fingerprintMigrations(t, map[int]string{10: "select 1", 20: "create table step_twenty(id int)"})
		applied, err := st.applyPending(t.Context(), set, func(int) bool { return true })
		if !pgmigrate.IsRefusal(err) || !strings.Contains(err.Error(), "version 10 is recorded as") || !slices.Equal(applied, []int{10}) {
			t.Fatalf("run applied %v and answered %v, want only step 10 and a refusal naming that version", applied, err)
		}
		checkVersionRechecks(t, logs, 0, 2)
		checkVersionRows(t, st, []int{10})
	})

	t.Run("a different session records a running concurrent step", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		ctx := t.Context()
		other := fingerprintWriter(t, st)
		set := fingerprintMigrations(t, map[int]string{
			10: "create table race_index (id int)",
			20: "-- pgmigrate:non-transactional\ncreate index concurrently if not exists race_index_id on race_index (id)",
			30: "select 1",
		})
		st.afterNonTransactionalStatement = func(ctx context.Context, runner *pgx.Conn) error {
			if runner.PgConn().PID() == other.PgConn().PID() {
				t.Fatal("the writer and runner use the same backend")
			}
			return pgmigrate.Record(ctx, other, versionTable, set[1])
		}
		applied, err := st.applyPending(ctx, set, func(int) bool { return true })
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" || !slices.Equal(applied, []int{10}) {
			t.Fatalf("run applied %v and answered %v, want only step 10 and a unique violation at step 20", applied, err)
		}
		checkVersionRows(t, st, []int{10, 20})
		var valid bool
		if err := other.QueryRow(ctx, `select indisvalid from pg_index where indexrelid = 'race_index_id'::regclass`).Scan(&valid); err != nil || !valid {
			t.Fatalf("concurrent statement before the conflict left a valid index = %t, error %v", valid, err)
		}
		checkVersionRechecks(t, logs, 1, 1)
	})

	t.Run("a failed commit discards the staged version record", func(t *testing.T) {
		st := openEmptyTestStore(t)
		ctx := t.Context()
		set := fingerprintMigrations(t, map[int]string{10: "select 1", 20: "create table rolled_back (id int)", 30: "select 3"})
		if _, err := st.prepareVersionTable(ctx, set); err != nil {
			t.Fatal(err)
		}
		other := fingerprintWriter(t, st)
		if _, err := other.Exec(ctx, `
			create function fail_record_commit() returns trigger language plpgsql as $$
			begin
				raise exception 'version % reached commit', new.version;
			end $$;
			create constraint trigger fail_record_commit after insert on schema_migrations
				deferrable initially deferred for each row when (new.version = 20) execute function fail_record_commit();
		`); err != nil {
			t.Fatal(err)
		}
		var fingerprint pgmigrate.RecordedFingerprint
		locking := st.locking.ForRun()
		if ran, err := st.applyMigrationWith(ctx, locking, set, set[0], &fingerprint); err != nil || !ran {
			t.Fatalf("first step ran = %t, error %v", ran, err)
		}
		if ran, err := st.applyMigrationWith(ctx, locking, set, set[1], &fingerprint); ran || err == nil || !strings.Contains(err.Error(), "version 20 reached commit") {
			t.Fatalf("step 20 ran = %t, error %v, want refusal from the deferred commit trigger", ran, err)
		}
		checkVersionRows(t, st, []int{10})
		var made bool
		if err := other.QueryRow(ctx, `select to_regclass('rolled_back') is not null`).Scan(&made); err != nil || made {
			t.Fatalf("rolled-back step made its table = %t, error %v", made, err)
		}
		if _, err := other.Exec(ctx, `drop trigger fail_record_commit on schema_migrations`); err != nil {
			t.Fatal(err)
		}
		if err := pgmigrate.Record(ctx, other, versionTable, set[1]); err != nil {
			t.Fatal(err)
		}
		if ran, err := st.applyMigrationWith(ctx, locking, set, set[2], &fingerprint); err != nil || !ran {
			t.Fatalf("step after rollback ran = %t, error %v", ran, err)
		}
		if fast, full := fingerprint.Rechecks(); fast != 1 || full != 2 {
			t.Errorf("rechecks = %d fingerprint matches, %d full checks; want 1 and 2 after rollback", fast, full)
		}
		checkVersionRows(t, st, []int{10, 20, 30})
	})

	t.Run("recording below the highest version", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		set := fingerprintMigrations(t, map[int]string{10: "select 10", 20: "select 20", 30: "select 30", 40: "select 40"})
		if _, err := st.prepareVersionTable(t.Context(), set); err != nil {
			t.Fatal(err)
		}
		if err := pgmigrate.Record(t.Context(), st.Pool, versionTable, set[1]); err != nil {
			t.Fatal(err)
		}
		applied, err := st.applyPending(t.Context(), set, func(int) bool { return true })
		if err != nil || !slices.Equal(applied, []int{10, 30, 40}) {
			t.Fatalf("run applied %v and answered %v, want 10, 30 and 40", applied, err)
		}
		checkVersionRows(t, st, []int{10, 20, 30, 40})
		checkVersionRechecks(t, logs, 1, 2)
	})

	t.Run("backfill and record use the values the server returns", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		set := fingerprintMigrations(t, map[int]string{
			10: `insert into schema_migrations (version) values (5);
				create function rewrite_version_record() returns trigger language plpgsql as $$
				begin
					new.applied_checksum := '';
					return new;
				end $$;
				create trigger rewrite_version_record before insert or update on schema_migrations
					for each row execute function rewrite_version_record();`,
			5: "select 5", 20: "select 20", 30: "select 30",
		})
		applied, err := st.applyPending(t.Context(), set, func(version int) bool { return version != 5 })
		if err != nil || !slices.Equal(applied, []int{10, 20, 30}) {
			t.Fatalf("run applied %v and answered %v, want 10, 20 and 30", applied, err)
		}
		var count int
		if err := st.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations where name is not null and applied_checksum = ''`).Scan(&count); err != nil || count != 4 {
			t.Fatalf("trigger rewrote %d named rows, error %v, want four", count, err)
		}
		checkVersionRechecks(t, logs, 1, 2)
	})

	t.Run("a concurrent migration records its stored row before the next step", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		set := fingerprintMigrations(t, map[int]string{
			10: "create table committed_index (id int)",
			20: "-- pgmigrate:non-transactional\ncreate index concurrently if not exists committed_index_id on committed_index (id)",
			30: "select 30",
		})
		applied, err := st.applyPending(t.Context(), set, func(int) bool { return true })
		if err != nil || !slices.Equal(applied, []int{10, 20, 30}) {
			t.Fatalf("run applied %v and answered %v, want 10, 20 and 30", applied, err)
		}
		checkVersionRows(t, st, []int{10, 20, 30})
		checkVersionRechecks(t, logs, 2, 1)
	})

	t.Run("a backfill that affects no row drops the fingerprint", func(t *testing.T) {
		st, logs := openFingerprintStore(t)
		set := fingerprintMigrations(t, map[int]string{
			10: `insert into schema_migrations (version) values (5);
				create function suppress_version_backfill() returns trigger language plpgsql as $$
				begin
					return null;
				end $$;
				create trigger suppress_version_backfill before update on schema_migrations
					for each row execute function suppress_version_backfill();`,
			5: "select 5", 20: "select 20", 30: "select 30",
		})
		applied, err := st.applyPending(t.Context(), set, func(version int) bool { return version != 5 })
		if err != nil || !slices.Equal(applied, []int{10, 20, 30}) {
			t.Fatalf("run applied %v and answered %v, want 10, 20 and 30", applied, err)
		}
		var unnamed bool
		if err := st.Pool.QueryRow(t.Context(), `select name is null from schema_migrations where version = 5`).Scan(&unnamed); err != nil || !unnamed {
			t.Fatalf("legacy row unnamed = %t, error %v", unnamed, err)
		}
		checkVersionRechecks(t, logs, 0, 3)
	})
}

func openFingerprintStore(t *testing.T) (*Store, *logtest.Recorder) {
	t.Helper()
	st := openEmptyTestStore(t)
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	return st, logs
}

func fingerprintWriter(t *testing.T, st *Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), st.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.WithoutCancel(t.Context())) })
	return conn
}

func fingerprintMigrations(t *testing.T, texts map[int]string) []pgmigrate.Migration {
	t.Helper()
	files := fstest.MapFS{}
	for version, text := range texts {
		files[fmt.Sprintf("migrations/%04d_fingerprint.up.sql", version)] = &fstest.MapFile{Data: []byte(text)}
	}
	set, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func checkVersionRows(t *testing.T, st *Store, want []int) {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), "select version from schema_migrations order by version")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("recorded versions = %v, error %v, want %v", got, err, want)
	}
}
