package indexupkeep

import (
	"context"
	"io/fs"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACleanupVacuumGivesWayToAMigration: while a CleanupVacuum call's VACUUM runs on a partition,
// slowed by its database's vacuum_cost_delay so that it would run for tens of seconds, a migration
// that adds a column to the partitioned table, run by a store opened with WithGiveWay as a server
// opens its own, applies inside its own 5 s lock_timeout: its lock watch cancelled the call's
// backend, which holds UPKP and is named dispatch-maintenance:cleanup, and told Gave of it. The call
// answers GaveWay, and its end is logged cancelled. A store opened without the give-way waits
// instead, which is the control of store's TestTheMigrationRunnerGivesWay.
func TestACleanupVacuumGivesWayToAMigration(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.exec(`create table gw_parts (id int, body text) partition by range (id)`)
	h.exec(`create table gw_part partition of gw_parts for values from (0) to (1000000) with (autovacuum_enabled = false)`)
	h.exec(`insert into gw_parts select g, md5(g::text) from generate_series(1, 20000) g`)
	h.exec(`delete from gw_parts where id % 5 = 0`)
	var database string
	if err := h.db.Pool.QueryRow(h.ctx, `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	// A database's settings reach each session opened after them, the call's own connection among
	// them: each page the VACUUM reads then sleeps at least 100 ms.
	h.exec(`alter database ` + pgx.Identifier{database}.Sanitize() + ` set vacuum_cost_delay = 100`)
	h.exec(`alter database ` + pgx.Identifier{database}.Sanitize() + ` set vacuum_cost_limit = 1`)

	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	done := make(chan called, 1)
	go func() {
		result, err := h.upkeep.CleanupVacuum(ctx, "public.gw_part")
		done <- called{result, err}
	}()
	pid := testwait.Until(t, "the call's VACUUM to run on gw_part", func() (uint32, bool) {
		var pid uint32
		err := h.db.Pool.QueryRow(h.ctx, `select a.pid from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1 and a.state = 'active'
			  and a.query ilike 'vacuum%' and l.granted and l.mode = 'ShareUpdateExclusiveLock'
			  and l.relation = 'public.gw_part'::regclass`, store.MaintenanceCleanupApplication).Scan(&pid)
		if err != nil {
			select {
			case answer := <-done:
				t.Fatalf("the call answered %+v, %v before its VACUUM was seen running", answer.result, answer.err)
			default:
			}
		}
		return pid, err == nil
	})

	var mu sync.Mutex
	var gave []pgmigrate.GaveWay
	giving, err := store.Open(h.ctx, h.db.Pool.Config().ConnString(), store.WithGiveWay(pgmigrate.GiveWay{
		Namespace: KeyNamespace, Key: 0, ApplicationPrefix: store.MaintenanceApplicationPrefix,
		Gave: func(w pgmigrate.GaveWay) {
			mu.Lock()
			defer mu.Unlock()
			gave = append(gave, w)
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the migrating store's pool to come back, so the pool closes", giving.Pool.Close)
	})
	set := fstest.MapFS{}
	if err := fs.WalkDir(store.Migrations(), "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(store.Migrations(), path)
		set[path] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const migration = "99991231235959_gw_parts_c.up.sql"
	set["migrations/"+migration] = &fstest.MapFile{Data: []byte(`alter table public.gw_parts add column c int`)}
	// A migration that waits for the VACUUM instead waits out its retries, so the wait is bounded
	// here rather than at the test's deadline.
	migrating, stop := context.WithTimeout(h.ctx, 20*time.Second)
	defer stop()
	began := time.Now()
	err = giving.MigrateSet(migrating, set)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("the migration beside the cleanup vacuum answered %v after %v, want it applied", err, took)
	}
	if took > pgmigrate.LockTimeout {
		t.Errorf("the migration took %v beside the cleanup vacuum, want at most its lock_timeout %v", took, pgmigrate.LockTimeout)
	}

	answer := testwait.Receive(t, "the call's answer", done)
	if answer.err != nil || answer.result.Outcome != GaveWay {
		t.Fatalf("the call answered %+v, %v, want %s", answer.result, answer.err, GaveWay)
	}
	if outcome := h.field(h.line(LineCleanup), "outcome"); outcome != "cancelled" {
		t.Errorf("the call's end logs the outcome %q, want cancelled", outcome)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gave) != 1 || gave[0].PID != pid || gave[0].Application != store.MaintenanceCleanupApplication || gave[0].Waiter != migration {
		t.Fatalf("Gave was told of %+v, want the call's backend %d, named %s, once, for %s", gave, pid, store.MaintenanceCleanupApplication, migration)
	}
}
