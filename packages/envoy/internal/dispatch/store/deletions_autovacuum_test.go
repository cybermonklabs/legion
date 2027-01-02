//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The autovacuum is one that PostgreSQL starts itself: only such a worker ends for a session that waits for its lock.
func TestTheDownFileOfTheNodeKeyOutwaitsARoutineAutovacuum(t *testing.T) {
	t.Parallel()
	const name = "20270102100200_drop_ask_followers_node_key.down.sql"
	const firstLock = "lock table public.graph_nodes, public.ask_followers in share update exclusive mode;\n"
	database := openMigratedTestStore(t, migrationBefore(t, 20270102100300))
	conn := connectForTest(t, t.Context(), database)
	var naptime string
	if err := conn.QueryRow(t.Context(), "show autovacuum_naptime").Scan(&naptime); err != nil {
		t.Fatal(err)
	}
	if naptime != "1s" {
		testdb.SkipOutsideCI(t, "autovacuum_naptime is %s: run this on a server that starts it with 1s, as store_autovacuum_test does", naptime)
	}
	for _, statement := range []string{
		"set session_replication_role = replica",
		"alter table graph_nodes set (fillfactor = 10)",
		`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'issue', 'PAD-' || n, 'issue', 'project', 'live', now(), jsonb_build_object('pad', repeat('x', 800)), 0 from generate_series(1, 400) n`,
		`alter table graph_nodes set (autovacuum_vacuum_insert_threshold = 0, autovacuum_vacuum_insert_scale_factor = 0,
			autovacuum_vacuum_cost_delay = 20, autovacuum_vacuum_cost_limit = 1)`,
		"set session_replication_role = origin",
		"select pg_stat_force_next_flush()",
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	autovacuum := func() (pid int) {
		t.Helper()
		if err := conn.QueryRow(t.Context(), `select coalesce(max(v.pid), 0) from pg_stat_progress_vacuum v join pg_stat_activity a using (pid)
			where v.datname = current_database() and v.relid = 'graph_nodes'::regclass and a.backend_type = 'autovacuum worker'`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}

	text := readMigrationText(t, name)
	impatient := strings.Replace(text, firstLock, "", 1)
	if impatient == text {
		t.Fatal("the down file has no first lock where this test takes it away")
	}
	worker := testwait.Until(t, "an autovacuum of graph_nodes", func() (int, bool) {
		pid := autovacuum()
		return pid, pid != 0
	})
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(t.Context(), impatient)
	if rolled := tx.Rollback(context.WithoutCancel(t.Context())); rolled != nil {
		t.Fatal(rolled)
	}
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("control: without its first lock the down file answers %v, want it to give up on a lock", err)
	}
	if now := autovacuum(); now != worker {
		t.Fatalf("the autovacuum %d ended before the down file ran beside it: %d is there now", worker, now)
	}

	if err := runDownFile(t.Context(), conn, name, text); err != nil {
		t.Fatalf("the down file does not get past an autovacuum: %v", err)
	}
	var back bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_constraint where conname = 'ask_followers_node')`).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if !back {
		t.Error("the down file ended without an error and left the key away")
	}
}
