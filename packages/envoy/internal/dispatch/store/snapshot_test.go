package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestASnapshotRefusesEveryNonReadBeforeSendingIt(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trips })
	ctx := t.Context()
	for _, shape := range []string{"transaction", "savepoint", "imported"} {
		t.Run(shape, func(t *testing.T) {
			tx, err := database.Pool.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if shape == "savepoint" {
				tx, err = tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
			}
			if shape == "imported" {
				exporter, err := database.Pool.Snapshot(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer exporter.Rollback(ctx)
				var id string
				if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				if err := ImportSnapshot(ctx, tx, id); err != nil {
					t.Fatal(err)
				}
			}
			for _, row := range []struct{ name, sql string }{
				{"Write", `delete from projects where false`},
				{"Bookkeeping", `delete from request_keys where false`},
				{"owner Lock", `select public.owner_lock('exclusive', 1, array['snapshot'], 2.0, 3.0)`},
				{"text Lock", `select * from projects for share`},
				{"COPY", `copy projects from stdin`},
				{"setting", `set transaction read write`},
				{"import setting", `set transaction snapshot 'invalid'`},
				{"RESET", `reset transaction_read_only`},
				{"isolation", `set local transaction_isolation = 'read committed'`},
				{"quoted isolation", `set "TRANSACTION_ISOLATION" = 'read committed'`},
			} {
				for _, way := range []string{"Exec", "Query", "QueryRow", "batch"} {
					t.Run(row.name+"/"+way, func(t *testing.T) {
						trips.take()
						var err error
						switch way {
						case "Exec":
							_, err = tx.Exec(ctx, row.sql)
						case "Query":
							var rows pgx.Rows
							rows, err = tx.Query(ctx, row.sql)
							if rows != nil {
								rows.Close()
							}
						case "QueryRow":
							err = tx.QueryRow(ctx, row.sql).Scan()
						case "batch":
							var batch pgx.Batch
							batch.Queue(`select 1`)
							batch.Queue(row.sql)
							err = tx.SendBatch(ctx, &batch).Close()
						}
						var refused *SnapshotError
						if !errors.As(err, &refused) {
							t.Errorf("answered %v, want SnapshotError", err)
						}
						if sent := trips.take(); len(sent) != 0 {
							t.Errorf("sent %q, want nothing", sent)
						}
					})
				}
			}
			trips.take()
			var refused *SnapshotError
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"projects"}, []string{"key"}, pgx.CopyFromRows(nil)); !errors.As(err, &refused) || refused.Class != Copy {
				t.Errorf("CopyFrom answered %v, want SnapshotError of Copy", err)
			}
			if sent := trips.take(); len(sent) != 0 {
				t.Errorf("CopyFrom sent %q", sent)
			}
			var one int
			if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil || one != 1 {
				t.Fatalf("read after the refusals: %d, %v", one, err)
			}
		})
	}
}

func TestReadSnapshotJudgesItsFirstMiddleAndLastBatch(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trips })
	ctx := t.Context()
	for _, sql := range []string{`delete from projects where false`, `select * from projects for update`, `copy projects from stdin`, `set transaction read write`, `commit`, `begin read write`} {
		for _, stage := range []string{"first", "middle", "last"} {
			t.Run(stage+"/"+sql, func(t *testing.T) {
				var batch pgx.Batch
				batch.Queue(`select 1`)
				batch.Queue(sql)
				var err error
				if stage == "first" {
					trips.take()
					_, err = database.Pool.ReadSnapshot(ctx, &batch)
				} else {
					read, opened := database.Pool.ReadSnapshot(ctx, &pgx.Batch{})
					if opened != nil {
						t.Fatal(opened)
					}
					defer read.Rollback(ctx)
					trips.take()
					if stage == "middle" {
						err = read.Transaction().SendBatch(ctx, &batch).Close()
					} else {
						err = read.Commit(ctx, &batch)
					}
				}
				var refused *SnapshotError
				var control *TransactionControlError
				if !errors.As(err, &refused) && !errors.As(err, &control) {
					t.Errorf("answered %v, want a pre-send refusal", err)
				}
				for _, sent := range trips.take() {
					if sent != "query: rollback" {
						t.Errorf("sent %q, want no item of the batch", sent)
					}
				}
			})
		}
	}
}

func TestAnImportedSnapshotReadsTheExportersView(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create table snapshot_import_rows (id int)`); err != nil {
		t.Fatal(err)
	}
	exporter, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Rollback(ctx)
	var id string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into snapshot_import_rows values (1)`); err != nil {
		t.Fatal(err)
	}
	importer, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer importer.Rollback(ctx)
	if err := ImportSnapshot(ctx, importer, id); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := importer.QueryRow(ctx, `select count(*) from snapshot_import_rows`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("imported view: %d rows, %v; want 0", count, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from snapshot_import_rows`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("present view: %d rows, %v; want 1", count, err)
	}
}
