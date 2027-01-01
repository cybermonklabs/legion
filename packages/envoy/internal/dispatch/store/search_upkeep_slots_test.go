package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	slotsSeededVersion     = 20261224030048
	slotsOnFirstUseVersion = 20261230073259
	slotsUnusedVersion     = 20261230073300
	slotsClosedVersion     = 20261230094000
)

const everySlot = 65536

var isolationLevels = []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead}

func openBeforeSlotsOnFirstUse(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, migrationBefore(t, slotsOnFirstUseVersion))
}

// The old writer control truncates the slots before taking either snapshot. Install only the
// table and update-only function that its two calls can see.
func openOldSlotWriterControl(t *testing.T) *Store {
	t.Helper()
	database := openEmptyTestStore(t)
	execFixture(t, t.Context(), database, "create the slot table",
		slotControlStatement(t, "20261224030000_search_upkeep_tables.up.sql", "create table public.search_upkeep_window_slots ("))
	execFixture(t, t.Context(), database, "install the old slot writer",
		slotControlStatement(t, "20261224030234_embedding_window_enqueue.up.sql", "create function public.search_upkeep_touch_slots("))
	return database
}

func slotControlStatement(t *testing.T, file, prefix string) string {
	t.Helper()
	statements := pgmigrate.Statements(readMigrationText(t, file))
	i := slices.IndexFunc(statements, func(s string) bool { return strings.HasPrefix(s, prefix) })
	if i < 0 {
		t.Fatalf("%s has no statement beginning %q", file, prefix)
	}
	return statements[i]
}

func requireOldSlotWriterControl(t *testing.T, database *Store) {
	t.Helper()
	restored := slotControlStatement(t, "20261230073259_search_upkeep_slots_on_first_use.down.sql",
		"create or replace function public.search_upkeep_touch_slots(")
	body := strings.Split(restored, "$$")
	if len(body) != 3 {
		t.Fatal("the slot rollback has no single dollar-quoted function body")
	}
	var oldFunction, emptySlots bool
	err := database.Pool.QueryRow(t.Context(), `
		select
			p.prosrc = $1 and p.prorettype = 'void'::regtype
				and p.proargnames = array['p_slots'] and p.provolatile = 'v'
				and p.proparallel = 'u' and not p.proisstrict and not p.prosecdef
				and p.proconfig is null and l.lanname = 'plpgsql',
			c.relkind = 'r' and c.relpersistence = 'p' and not c.relrowsecurity
				and c.reloptions = array['fillfactor=50']
				and array(select a.attname::text || ':' || pg_catalog.format_type(a.atttypid, a.atttypmod)
						|| ':' || a.attnotnull::text
					from pg_catalog.pg_attribute a
					where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
					order by a.attnum) = array['slot:integer:true', 'touched:bigint:true']
				and array(select pg_catalog.pg_get_constraintdef(k.oid) from pg_catalog.pg_constraint k
					where k.conrelid = c.oid and k.contype <> 'n') = array['PRIMARY KEY (slot)']
				and not exists (select from pg_catalog.pg_trigger where tgrelid = c.oid)
				and not exists (select from public.search_upkeep_window_slots)
		from pg_catalog.pg_proc p join pg_catalog.pg_language l on l.oid = p.prolang
		cross join pg_catalog.pg_class c
		where p.oid = 'public.search_upkeep_touch_slots(int[])'::regprocedure
			and c.oid = 'public.search_upkeep_window_slots'::regclass`, body[1]).Scan(&oldFunction, &emptySlots)
	if err != nil {
		t.Fatalf("read the old slot writer fixture: %v", err)
	}
	if !oldFunction || !emptySlots {
		t.Fatalf("old slot writer fixture differs from the release before: function=%t empty slots=%t", oldFunction, emptySlots)
	}
}

func beginWithSnapshot(t *testing.T, database *Store, level pgx.TxIsoLevel) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `select pg_current_snapshot()`); err != nil {
		t.Fatalf("take the transaction's snapshot: %v", err)
	}
	return tx
}

func touchSlots(tx pgx.Tx, slots ...int32) error {
	_, err := tx.Exec(context.Background(), `select public.search_upkeep_touch_slots($1)`, slots)
	return err
}

func mustTouchSlots(t *testing.T, tx pgx.Tx, slots ...int32) {
	t.Helper()
	if err := touchSlots(tx, slots...); err != nil {
		t.Fatalf("take slots %v: %v", slots, err)
	}
}

func slotRows(t *testing.T, database *Store) (rows, taken int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where touched > 0)
		from search_upkeep_window_slots`).Scan(&rows, &taken); err != nil {
		t.Fatalf("count the slots: %v", err)
	}
	return rows, taken
}

func started(run func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- run() }()
	return done
}

func requireBlockedBy(t *testing.T, database *Store, holder, waiter pgx.Tx, answered <-chan error) {
	t.Helper()
	if err, early := awaitBlockedBy(t, database, BackendPID(holder), BackendPID(waiter), answered); early {
		t.Fatalf("the call ended with %v before the holder did, want it to wait", err)
	}
}

func endedWith(err error, want string) bool {
	if want == "" {
		return err == nil
	}
	return ReadSQLState(err).Is(want)
}

// Two writers of one search upkeep slot wait for each other whether or not the slot has a row, and
// at repeatable read the second fails once the first commits past its snapshot. The control is the
// function of the release before on a slot with no row, where the second writer does not wait.
func TestTwoWritersOfOneSlotWaitForEachOther(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, level := range isolationLevels {
		for _, first := range []string{"commits", "rolls back"} {
			for _, slot := range []string{"new slot", "slot with a row", "control"} {
				t.Run(fmt.Sprintf("%s/first %s/%s", level, first, slot), func(t *testing.T) {
					t.Parallel()
					open := openTestStore
					if slot == "control" {
						open = openOldSlotWriterControl
					}
					database := open(t)
					execFixture(t, ctx, database, "empty the slots", `truncate search_upkeep_window_slots`)
					if slot == "control" {
						if t.Name() == "TestTwoWritersOfOneSlotWaitForEachOther/read_committed/first_commits/control" {
							execFixture(t, t.Context(), database, "plant the newer slot writer",
								slotControlStatement(t, "20261230073259_search_upkeep_slots_on_first_use.up.sql", "create or replace function public.search_upkeep_touch_slots("))
						}
						requireOldSlotWriterControl(t, database)
					}
					if slot == "slot with a row" {
						execFixture(t, ctx, database, "take the slot once", `select search_upkeep_touch_slots(array[7])`)
					}
					second := beginWithSnapshot(t, database, level)
					holder := beginWithSnapshot(t, database, pgx.ReadCommitted)
					mustTouchSlots(t, holder, 7, 9)
					if slot == "control" {
						mustTouchSlots(t, second, 7)
						return
					}
					taken := started(func() error { return touchSlots(second, 3, 7) })
					requireBlockedBy(t, database, holder, second, taken)
					end := holder.Commit
					if first == "rolls back" {
						end = holder.Rollback
					}
					if err := end(ctx); err != nil {
						t.Fatalf("end the first writer: %v", err)
					}
					err := testwait.Receive(t, "the second writer to take the slot", taken)
					want := ""
					if level == pgx.RepeatableRead && first == "commits" {
						want = pgerrcode.SerializationFailure
					}
					if !endedWith(err, want) {
						t.Fatalf("the second writer ended with %v, want SQLSTATE %q", err, want)
					}
				})
			}
		}
	}
}

// A call takes its slots in ascending order, new ones and stored ones alike, so a writer that waits
// for a slot holds every lower one it named and no higher one.
func TestACallTakesItsSlotsInAscendingOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	execFixture(t, ctx, database, "give slots 5 and 12 a row", `select search_upkeep_touch_slots(array[5, 12])`)
	holder := beginWithSnapshot(t, database, pgx.ReadCommitted)
	mustTouchSlots(t, holder, 9)
	waiter := beginWithSnapshot(t, database, pgx.ReadCommitted)
	taken := started(func() error { return touchSlots(waiter, 14, 12, 9, 5, 3, 3) })
	requireBlockedBy(t, database, holder, waiter, taken)
	for slot, held := range map[int32]bool{3: true, 5: true, 12: false, 14: false} {
		prober := beginWithSnapshot(t, database, pgx.ReadCommitted)
		if _, err := prober.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
			t.Fatalf("bound the probe: %v", err)
		}
		want := ""
		if held {
			want = pgerrcode.LockNotAvailable
		}
		if err := touchSlots(prober, slot); !endedWith(err, want) {
			t.Errorf("while the writer waits for slot 9, a write of slot %d ended with %v, want SQLSTATE %q", slot, err, want)
		}
		if err := prober.Rollback(ctx); err != nil {
			t.Fatalf("end the probe: %v", err)
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
	if err := testwait.Receive(t, "the writer to take its slots", taken); err != nil {
		t.Fatalf("take the slots in turn: %v", err)
	}
	if err := waiter.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	writes := transactionWrites(t, database, func(tx pgx.Tx) {
		mustTouchSlots(t, tx, 20, 5)
		mustTouchSlots(t, tx, 5, 20)
	})
	if got := writes["search_upkeep_window_slots"]; got != [3]int64{1, 1, 0} {
		t.Errorf("a transaction that took slots 5 and 20 twice inserted, updated and deleted %v rows, want one insert and one update", got)
	}
}

// A try takes the slots that no other transaction holds and waits for none: not for one whose row
// another writer changed, nor for one whose row another writer is about to commit. It leaves the
// transaction's lock_timeout as it was. The control is a write of the same slots, which waits.
func TestATryOfSlotsTakesTheFreeOnesWithoutWaiting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	execFixture(t, ctx, database, "give slots 10 and 11 a row", `select search_upkeep_touch_slots(array[10, 11])`)
	holder := beginWithSnapshot(t, database, pgx.ReadCommitted)
	mustTouchSlots(t, holder, 10, 20)
	try := func(tx pgx.Tx, slots ...int32) []int32 {
		t.Helper()
		if _, err := tx.Exec(ctx, `set local lock_timeout = '7s'`); err != nil {
			t.Fatalf("set the transaction's lock timeout: %v", err)
		}
		var taken []int32
		if err := tx.QueryRow(ctx, `select public.search_upkeep_try_slots($1)`, slots).Scan(&taken); err != nil {
			t.Fatalf("try slots %v: %v", slots, err)
		}
		var timeout string
		if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&timeout); err != nil || timeout != "7s" {
			t.Fatalf("after the try the lock timeout is %q, %v, want 7s", timeout, err)
		}
		return taken
	}
	for _, tc := range []struct {
		name          string
		slots, wanted []int32
	}{
		{"one held, one free", []int32{11, 10, 11}, []int32{11}},
		{"one held, one with no row", []int32{21, 10}, []int32{21}},
		{"one another writer creates, one free", []int32{20, 11}, []int32{11}},
		{"one another writer creates, two with no row", []int32{22, 20, 19}, []int32{19, 22}},
		{"every one held", []int32{10, 20}, []int32{}},
		{"none", []int32{}, []int32{}},
	} {
		tx := beginWithSnapshot(t, database, pgx.ReadCommitted)
		taken := try(tx, tc.slots...)
		if !slices.Equal(taken, tc.wanted) {
			t.Errorf("%s: the try of %v took %v, want %v", tc.name, tc.slots, taken, tc.wanted)
		}
		if len(taken) != 0 {
			writer := beginWithSnapshot(t, database, pgx.ReadCommitted)
			waiting := started(func() error { return touchSlots(writer, taken...) })
			requireBlockedBy(t, database, tx, writer, waiting)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the try: %v", err)
			}
			if err := testwait.Receive(t, "a writer to take the tried slots", waiting); err != nil {
				t.Fatalf("take the tried slots: %v", err)
			}
			tx = writer
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("end the transaction: %v", err)
		}
	}

	control := beginWithSnapshot(t, database, pgx.ReadCommitted)
	waiting := started(func() error { return touchSlots(control, 10, 11) })
	requireBlockedBy(t, database, holder, control, waiting)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
	if err := testwait.Receive(t, "the control to take its slots", waiting); err != nil {
		t.Fatalf("take the control's slots: %v", err)
	}
	if err := control.Commit(ctx); err != nil {
		t.Fatalf("commit the control: %v", err)
	}
	last := beginWithSnapshot(t, database, pgx.ReadCommitted)
	var taken []int32
	if err := last.QueryRow(ctx, `select public.search_upkeep_try_slots(array[21, 20, 11, 10])`).Scan(&taken); err != nil || !slices.Equal(taken, []int32{10, 11, 20, 21}) {
		t.Errorf("with no holder left the try took %v, %v, want every slot", taken, err)
	}
}

// A truncate of the versions waits for every writer that holds a slot, and a later writer waits for
// it. At repeatable read it fails instead where a writer committed past its snapshot, also one whose
// slot was new. The control is the release before's trigger with the slots' rows gone.
func TestATruncateOfVersionsWaitsForEveryWriterOfASlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	truncate := func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `truncate artifact_versions cascade`)
		return err
	}
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%t", control), func(t *testing.T) {
			t.Parallel()
			open := openTestStore
			if control {
				open = openBeforeSlotsOnFirstUse
			}
			database := open(t)
			execFixture(t, ctx, database, "empty the slots", `truncate search_upkeep_window_slots`)
			writer := beginWithSnapshot(t, database, pgx.ReadCommitted)
			mustTouchSlots(t, writer, 40000)
			truncater := beginWithSnapshot(t, database, pgx.ReadCommitted)
			if control {
				if err := truncate(truncater); err != nil {
					t.Fatalf("truncate beside a writer: %v", err)
				}
				return
			}
			truncated := started(func() error { return truncate(truncater) })
			requireBlockedBy(t, database, writer, truncater, truncated)
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the writer: %v", err)
			}
			if err := testwait.Receive(t, "the truncate to pass the writer", truncated); err != nil {
				t.Fatalf("truncate behind a writer: %v", err)
			}
			later := beginWithSnapshot(t, database, pgx.ReadCommitted)
			taken := started(func() error { return touchSlots(later, 5) })
			requireBlockedBy(t, database, truncater, later, taken)
			if err := truncater.Commit(ctx); err != nil {
				t.Fatalf("commit the truncate: %v", err)
			}
			if err := testwait.Receive(t, "the later writer to pass the truncate", taken); err != nil {
				t.Fatalf("take a slot behind a truncate: %v", err)
			}
			if err := later.Commit(ctx); err != nil {
				t.Fatalf("commit the later writer: %v", err)
			}
			if rows, _ := slotRows(t, database); rows != 2 {
				t.Errorf("the slots hold %d rows after two writers and a truncate, want the writers' 2", rows)
			}

			repeatable := beginWithSnapshot(t, database, pgx.RepeatableRead)
			execFixture(t, ctx, database, "take a new slot past the snapshot", `select search_upkeep_touch_slots(array[50000])`)
			if err := truncate(repeatable); !endedWith(err, pgerrcode.SerializationFailure) {
				t.Errorf("a repeatable read truncate past a committed writer ended with %v, want SQLSTATE %s", err, pgerrcode.SerializationFailure)
			}
		})
	}
}

// The migrations give every slot a row only where an issue exists. Then they empty the slots where no
// writer has taken one, and leave every row where one has, also where that writer commits while the
// migration waits for it.
func TestTheMigrationsKeepSlotRowsOnlyWhereAWriterTookOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nothing := func(*testing.T, *Store) func() { return func() {} }
	for _, tc := range []struct {
		name    string
		noIssue bool
		write   func(t *testing.T, database *Store) (whileMigrating func())
		rows    int
		taken   int
	}{
		{name: "no issue", noIssue: true, write: nothing},
		{name: "no slot taken", write: nothing},
		{name: "a slot taken", write: func(t *testing.T, database *Store) func() {
			execFixture(t, ctx, database, "take a slot", `select search_upkeep_touch_slots(array[7])`)
			return nothing(t, database)
		}, rows: everySlot, taken: 1},
		{name: "a slot taken while the migration waits", write: func(t *testing.T, database *Store) func() {
			writer := beginWithSnapshot(t, database, pgx.ReadCommitted)
			mustTouchSlots(t, writer, 7)
			return func() {
				waitForQueuedLock(t, database, migrationLockKey, "public.search_upkeep_window_slots", "AccessExclusiveLock")
				if err := writer.Commit(ctx); err != nil {
					t.Errorf("commit the writer: %v", err)
				}
			}
		}, rows: everySlot, taken: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, migrationBefore(t, slotsSeededVersion))
			seeded := 0
			if !tc.noIssue {
				seeded = everySlot
				execFixture(t, ctx, database, "write an issue before the slots", `
					insert into projects (key, name, default_assignee) values ('SLOT', 'Slots', 'alice');
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('SLOT-1', 'SLOT', 1, 'An issue', '{"kind":"user","id":"alice"}', 'A')`)
			}
			if err := database.MigrateThrough(ctx, migrationBefore(t, slotsOnFirstUseVersion)); err != nil {
				t.Fatalf("migrate to the release before: %v", err)
			}
			if rows, taken := slotRows(t, database); rows != seeded || taken != 0 {
				t.Fatalf("the slots hold %d rows, %d of them taken, before a writer takes one, want %d and 0", rows, taken, seeded)
			}
			whileMigrating := tc.write(t, database)
			migrated := started(func() error { return database.Migrate(ctx) })
			whileMigrating()
			if err := testwait.Receive(t, "the migrations to end", migrated); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if rows, taken := slotRows(t, database); rows != tc.rows || taken != tc.taken {
				t.Errorf("the slots hold %d rows, %d of them taken, want %d and %d", rows, taken, tc.rows, tc.taken)
			}
		})
	}
}

// The functions of the release before update a slot's row and never create one. So the down files
// must give every slot a row also where no issue stood when the slots were first seeded.
func TestTheSlotDownFilesKeepTwoWritersApartWhereNoIssueStood(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, migrationBefore(t, slotsSeededVersion))
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	migrations, err := pgmigrate.LoadBuilt(Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, database)
	for _, migration := range slices.Backward(migrations) {
		if !slices.Contains([]int{slotsOnFirstUseVersion, slotsUnusedVersion, slotsClosedVersion, searchUpkeepClosedVersion, searchUpkeepOwnersVersion}, migration.Version) {
			continue
		}
		if err := runDownFile(ctx, conn, migration.DownName, migration.Down); err != nil {
			t.Fatalf("run %s: %v", migration.DownName, err)
		}
	}

	first, second := beginWithSnapshot(t, database, pgx.ReadCommitted), beginWithSnapshot(t, database, pgx.ReadCommitted)
	mustTouchSlots(t, first, 7)
	answered := started(func() error { return touchSlots(second, 7) })
	requireBlockedBy(t, database, first, second, answered)
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second writer to take the slot", answered); err != nil {
		t.Fatal(err)
	}
	if err := second.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
	if rows, taken := slotRows(t, database); rows != 0 || taken != 0 {
		t.Errorf("the slots hold %d rows, %d of them taken, after the next upgrade, want none", rows, taken)
	}
}
