package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (c scrubRulesCopy) state() string {
	c.Helper()
	var schema string
	if err := c.database.Pool.QueryRow(c.Context(), `select string_agg(line, E'\n' order by line) from (
		select attrelid::regclass::text || '.' || attname from pg_attribute where attnum > 0 and not attisdropped
		union all select pg_get_indexdef(indexrelid) from pg_index
		union all select conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) || ' ' || convalidated from pg_constraint
		union all select tgrelid::regclass::text || ' ' || tgname || ' ' || tgenabled::text from pg_trigger
		union all select s.setconfig::text from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase where d.datname = current_database()
	) schema (line)`).Scan(&schema); err != nil {
		c.Fatal(err)
	}
	return c.dump() + schema
}

func (c scrubRulesCopy) holdsPrivateComment() bool {
	c.Helper()
	var held bool
	if err := c.database.Pool.QueryRow(c.Context(), `select exists (select from comments
		where issue_key = 'PRVA-1' and body = 'A comment on the copied issue.')`).Scan(&held); err != nil {
		c.Fatal(err)
	}
	return held
}

// TestAnotherCopyIDCannotChangeAHeldDatabase stops a copy after its census, after its time shift and
// in its multiply, and finishes one. Another copy id, given or drawn from the snapshot, is refused
// with both ids and what to do, before it applies the migration that the database lacks and before it
// changes a row, the progress and the scrubbed comments among them, an index, a constraint or a
// trigger. The held id then goes on to its end: it applies the migration, each step it had recorded
// stands as it was, and the constraint it dropped is back.
func TestAnotherCopyIDCannotChangeAHeldDatabase(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"census", "shift", "multiply", "finished"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), scrubRulesOptions()
			database, ctx := c.database, t.Context()
			opts.CopyID, opts.SkipMigrate = "held-copy", false
			c.exec(`alter table public.graph_tuples add constraint loadtest_identity_tuple unique (seq, kind)`)
			switch state {
			case "census", "shift":
				if err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).ensure(ctx); err != nil {
					t.Fatal(err)
				}
				step := copyStepOwed
				if state == "shift" {
					step = copyStepSeed
				}
				c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_identity_stop check (step <> ` + store.QuoteLiteral(step) + `)`)
				if err := c.run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_identity_stop") {
					t.Fatalf("copy did not stop before step %s: %v", step, err)
				}
				c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_identity_stop`)
			case "multiply":
				opts.StopAfterSteps = 1
				if err := c.run(opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("copy did not stop during multiplication: %v", err)
				}
			case "finished":
				opts.Multiple = 1
				if err := c.run(opts); err != nil {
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
			if held := c.holdsPrivateComment(); held != (state == "census") {
				t.Fatalf("stop %s holds the private comment as it was written: %t", state, held)
			}
			var heldSteps string
			if err := database.Pool.QueryRow(ctx, `select jsonb_agg(case when step = 'census' then to_jsonb(p) - 'record' else to_jsonb(p) end order by step, table_name, replica)::text
				from public.loadtest_copy_progress p where copy_id = $1`, opts.CopyID).Scan(&heldSteps); err != nil {
				t.Fatal(err)
			}
			c.exec(`alter table merge_bot_stagings add column first_failure jsonb`)
			c.exec(`delete from schema_migrations where version = 20261224115352`)
			before := c.state()
			for _, id := range []string{"second-copy", ""} {
				other := opts
				other.CopyID, other.StopAfterSteps = id, 0
				if id == "" {
					id = copyIDFor(opts.RecoveryPoint, other.Multiple)
				}
				err := c.run(other)
				if err == nil {
					t.Errorf("another copy ID, %s, was accepted", id)
				} else {
					for _, want := range []string{opts.CopyID, id, "-copy-id", "restore", "afresh"} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("refusal omits %q: %v", want, err)
						}
					}
				}
				if c.state() != before {
					t.Fatalf("another copy ID, %s, changed the database", id)
				}
			}
			opts.StopAfterSteps = 0
			record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			if err != nil {
				t.Fatalf("held copy ID could not resume: %v", err)
			}
			if record.CopyID != opts.CopyID || countTable(t, ctx, database.Pool, "issues") != int64(3*opts.Multiple) {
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
			var restored, migrated bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_constraint
				where conrelid = 'public.graph_tuples'::regclass and conname = 'loadtest_identity_tuple'),
				exists (select from schema_migrations where version = 20261224115352)`).Scan(&restored, &migrated); err != nil || !restored || !migrated {
				t.Errorf("resume left the dropped constraint restored=%t and the migration applied=%t, %v", restored, migrated, err)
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
	c := scrubRulesCopy{t, database}
	before := c.state()
	err := c.run(copyOptions{CopyID: "second-copy", Multiple: 1, RecoveryPoint: time.Now().UTC()})
	if err == nil || !strings.Contains(err.Error(), "the scrub of another copy id has written this database") {
		t.Errorf("a copy of a database that another id scrubbed ended with %v, want the scrub's own refusal", err)
	}
	if c.state() != before {
		t.Error("the refused copy changed the database")
	}
}

// TestADatabaseThatHoldsTwoCensusesRefusesBothCopies finishes a copy, which -check-complete then
// takes, and adds the census of a second. Neither copy finds advice to go on with either id, since
// one copy may have written over what the other recorded, and -check-complete refuses the finished
// one in the same words.
func TestADatabaseThatHoldsTwoCensusesRefusesBothCopies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "TWICE", 1)
	c, ids := scrubRulesCopy{t, database}, []string{"first-copy", "second-copy"}
	if err := c.run(copyOptions{CopyID: ids[0], Multiple: 1, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	check := copyOptions{CopyID: ids[0], CheckComplete: true}
	if err := c.run(check); err != nil {
		t.Fatalf("-check-complete refused a finished copy that is alone: %v", err)
	}
	if err := (copyProgress{pool: database.Pool, copyID: ids[1]}).mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: ids[1], Multiple: 1}); err != nil {
		t.Fatal(err)
	}
	before := c.state()
	for name, opts := range map[string]copyOptions{
		"copy " + ids[0]:            {CopyID: ids[0], Multiple: 1, RecoveryPoint: time.Now().UTC()},
		"copy " + ids[1]:            {CopyID: ids[1], Multiple: 1, RecoveryPoint: time.Now().UTC()},
		"-check-complete " + ids[0]: check,
	} {
		err := c.run(opts)
		if err == nil || !strings.Contains(err.Error(), ids[0]) || !strings.Contains(err.Error(), ids[1]) || !strings.Contains(err.Error(), "restore the dump afresh") || strings.Contains(err.Error(), "-copy-id") {
			t.Errorf("%s with two censuses returned %v, want both IDs and a fresh restore", name, err)
		} else {
			t.Errorf("SHOWN %s: %v", name, err)
		}
		if c.state() != before {
			t.Fatalf("%s changed the database", name)
		}
	}
}

// TestARefusedCopyLeavesTheDatabaseAsItWas finds the copy's refusals of its source's age, of a
// multiple that its disk was not sized for and of a column that no rule classifies, over a raw
// restore and over a copy that stopped once its scrub had replaced its names.
func TestARefusedCopyLeavesTheDatabaseAsItWas(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"raw restore", "stopped in its scrub"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), scrubRulesOptions()
			opts.SkipMigrate = false
			if state == "raw restore" {
				if err := (copyProgress{pool: c.database.Pool, copyID: opts.CopyID}).ensure(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				c.stopAt("people", opts)
			}
			if held := c.holdsPrivateComment(); held != (state == "raw restore") {
				t.Fatalf("%s holds the private comment as it was written: %t", state, held)
			}
			refused := func(says string, changed copyOptions) {
				t.Helper()
				before := c.state()
				if err := c.run(changed); err == nil || !strings.Contains(err.Error(), says) {
					t.Errorf("the copy ended with %v, want a refusal that says %q", err, says)
				}
				if c.state() != before {
					t.Errorf("the copy to be refused with %q changed the database", says)
				}
			}
			old := opts
			old.BuildStart = old.RecoveryPoint.Add(25 * time.Hour)
			refused("before the copy's build started", old)
			if state == "raw restore" {
				large := opts
				large.MaxMultiple = 1
				refused("-max-multiple", large)
			}
			c.exec(`alter table comments add column without_a_rule text`)
			refused(`"without_a_rule"`, opts)
		})
	}
}
