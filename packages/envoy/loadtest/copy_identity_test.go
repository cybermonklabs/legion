package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnotherCopyIDCannotChangeAHeldDatabase stops a copy after its census, after its time shift and
// in its multiply, and finishes one. Another copy id, given or drawn from the snapshot, is refused
// before it changes a row, with both ids and what to do. The held id then goes on to its end: each
// step it had recorded stands as it was, and the constraint it dropped is back.
func TestAnotherCopyIDCannotChangeAHeldDatabase(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"census", "shift", "multiply", "finished"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "HELD", 1)
			if _, err := database.Pool.Exec(ctx, `alter table public.graph_tuples add constraint loadtest_identity_tuple unique (seq, kind)`); err != nil {
				t.Fatal(err)
			}
			opts := copyOptions{CopyID: "held-copy", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
			progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
			switch state {
			case "census", "shift":
				if err := progress.ensure(ctx); err != nil {
					t.Fatal(err)
				}
				step := copyStepOwed
				if state == "shift" {
					step = copyStepSeed
				}
				if _, err := database.Pool.Exec(ctx, `alter table public.loadtest_copy_progress add constraint loadtest_identity_stop check (step <> `+store.QuoteLiteral(step)+`) not valid`); err != nil {
					t.Fatal(err)
				}
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "loadtest_identity_stop") {
					t.Fatalf("copy did not stop before step %s: %v", step, err)
				}
				if _, err := database.Pool.Exec(ctx, `alter table public.loadtest_copy_progress drop constraint loadtest_identity_stop`); err != nil {
					t.Fatal(err)
				}
			case "multiply":
				opts.StopAfterSteps = 1
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("copy did not stop during multiplication: %v", err)
				}
			case "finished":
				opts.Multiple = 1
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
					t.Fatal(err)
				}
			}
			var census, shifted, paused bool
			if err := database.Pool.QueryRow(ctx, `select
				exists (select from public.loadtest_copy_progress where copy_id = $1 and step = 'census'),
				exists (select from public.loadtest_copy_progress where copy_id = $1 and step = 'shift'),
				exists (select from public.loadtest_copy_progress where copy_id = $1 and step = 'pause triggers')`, opts.CopyID).Scan(&census, &shifted, &paused); err != nil {
				t.Fatal(err)
			}
			if !census || shifted != (state != "census") || paused != (state == "multiply") {
				t.Fatalf("stop %s records census=%t shift=%t pause=%t", state, census, shifted, paused)
			}
			var heldSteps string
			if err := database.Pool.QueryRow(ctx, `select jsonb_agg(case when step = 'census' then to_jsonb(p) - 'record' else to_jsonb(p) end order by step, table_name, replica)::text
				from public.loadtest_copy_progress p where copy_id = $1`, opts.CopyID).Scan(&heldSteps); err != nil {
				t.Fatal(err)
			}
			before := dumpDataAsCopy(t, ctx, database)
			for _, id := range []string{"second-copy", ""} {
				other := opts
				other.CopyID, other.StopAfterSteps = id, 0
				if id == "" {
					id = copyIDFor(opts.RecoveryPoint, other.Multiple)
				}
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), other)
				if err == nil {
					t.Error("another copy ID was accepted")
				} else {
					for _, want := range []string{opts.CopyID, id, "-copy-id", "restore", "afresh"} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("refusal omits %q: %v", want, err)
						}
					}
				}
				if dumpDataAsCopy(t, ctx, database) != before {
					t.Fatal("another copy ID changed the database's rows")
				}
			}
			opts.StopAfterSteps = 0
			record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			if err != nil {
				t.Fatalf("held copy ID could not resume: %v", err)
			}
			if record.CopyID != opts.CopyID || countTable(t, ctx, database.Pool, "issues") != int64(opts.Multiple) {
				t.Fatal("resume did not retain the held census and its multiple")
			}
			var retained string
			if err := database.Pool.QueryRow(ctx, `select jsonb_agg(case when p.step = 'census' then to_jsonb(p) - 'record' else to_jsonb(p) end order by p.step, p.table_name, p.replica)::text
				from public.loadtest_copy_progress p join jsonb_to_recordset($2::jsonb) h
					(step text, table_name text, replica integer)
					on (p.step, p.table_name, p.replica) = (h.step, h.table_name, h.replica)
				where p.copy_id = $1`, opts.CopyID, heldSteps).Scan(&retained); err != nil {
				t.Fatal(err)
			}
			if retained != heldSteps {
				t.Error("resume changed a previously committed progress record")
			}
			var restored bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_constraint
				where conrelid = 'public.graph_tuples'::regclass and conname = 'loadtest_identity_tuple')`).Scan(&restored); err != nil || !restored {
				t.Errorf("resume did not restore the dropped constraint: %t, %v", restored, err)
			}
		})
	}
}

// TestACopyStartsWithoutAHeldCensus copies a raw restore, one whose progress table is empty, and one
// whose progress belongs to no copy that counted it.
func TestACopyStartsWithoutAHeldCensus(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"raw restore", "empty progress", "other progress"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "FRESH", 1)
			var present bool
			if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&present); err != nil || present {
				t.Fatalf("raw restore already holds progress: %t, %v", present, err)
			}
			if state != "raw restore" {
				progress := copyProgress{pool: database.Pool, copyID: "seed-or-probe"}
				if err := progress.ensure(ctx); err != nil {
					t.Fatal(err)
				}
				if state == "other progress" {
					if err := progress.mark(ctx, database.Pool, "mix-target-family", "workflow_nodes:source", 0, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			opts := copyOptions{CopyID: "fresh-copy", Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("a database with no census refused its first copy: %v", err)
			}
			if countTable(t, ctx, database.Pool, "issues") != 1 {
				t.Error("the first copy changed its requested multiple")
			}
		})
	}
}

// TestAScrubWithoutItsCensusIsRefusedByTheScrubsGuard finds the refusal of requireScrubIdentity where
// another id has scrubbed the database and no census says so.
func TestAScrubWithoutItsCensusIsRefusedByTheScrubsGuard(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	progress := copyProgress{pool: database.Pool, copyID: "first-copy"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepScrubStage, "issues", 0, nil); err != nil {
		t.Fatal(err)
	}
	before := dumpDataAsCopy(t, ctx, database)
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "second-copy", Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err == nil || !strings.Contains(err.Error(), "the scrub of another copy id has written this database") {
		t.Errorf("a copy of a database that another id scrubbed ended with %v, want the scrub's own refusal", err)
	}
	if dumpDataAsCopy(t, ctx, database) != before {
		t.Error("the refused copy changed the database's rows")
	}
}

// TestADatabaseThatHoldsTwoCensusesRefusesBothCopies finds no advice to go on with either id, since
// one copy may have written over what the other recorded.
func TestADatabaseThatHoldsTwoCensusesRefusesBothCopies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	ids := []string{"first-copy", "second-copy"}
	for _, id := range ids {
		progress := copyProgress{pool: database.Pool, copyID: id}
		if err := progress.ensure(ctx); err != nil {
			t.Fatal(err)
		}
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: id, Multiple: 1}); err != nil {
			t.Fatal(err)
		}
	}
	before := dumpDataAsCopy(t, ctx, database)
	for _, id := range ids {
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
			CopyID: id, Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
		})
		if err == nil || !strings.Contains(err.Error(), ids[0]) || !strings.Contains(err.Error(), ids[1]) || !strings.Contains(err.Error(), "restore the dump afresh") || strings.Contains(err.Error(), "-copy-id") {
			t.Errorf("copy %s with two censuses returned %v, want both IDs and a fresh restore", id, err)
		}
		if dumpDataAsCopy(t, ctx, database) != before {
			t.Fatalf("copy %s changed the database's rows", id)
		}
	}
}
