package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTitleLexemesFillEveryStoredTitleAndFollowEveryRetitle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 87)
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name) values ('CORE', 'Core')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	for key, title := range map[string]string{
		"CORE-1": "Calibrate the astrolabes",
		"CORE-2": "the and of",
		"CORE-3": "Core 3 notes",
		"CORE-4": "see /srv/a_b_c_d_e_f_g_h_i_j_k_l_m_n_o_p_q_r.txt",
	} {
		if _, err := store.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', substr($1, 6)::int, $2, '{"kind":"user","id":"alice"}', $1)`, key, title); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	searchBefore := issueSearchVectors(t, ctx, store)

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply 0088-0089: %v", err)
	}

	if searchAfter := issueSearchVectors(t, ctx, store); len(searchAfter) != len(searchBefore) {
		t.Fatalf("search vectors: %d before, %d after", len(searchBefore), len(searchAfter))
	} else {
		for key, vector := range searchBefore {
			if searchAfter[key] != vector {
				t.Errorf("%s: the backfill changed search", key)
			}
		}
	}
	for key, want := range map[string]string{
		"CORE-1": "{astrolab,calibr}",
		"CORE-2": "{}",
		"CORE-3": "{3,core,note}",
	} {
		var got string
		if err := store.Pool.QueryRow(ctx, `select title_lexemes::text from issues where key = $1`, key).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if got != want {
			t.Errorf("%s title_lexemes = %s, want %s", key, got, want)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-5', 'CORE', 5, $1, '{"kind":"user","id":"alice"}', 'CORE-5'),
		       ('CORE-6', 'CORE', 6, 'Launch window settlement', '{"kind":"user","id":"alice"}', 'CORE-6')`,
		searchtest.DistinctWords(100_000, "\n")); err != nil {
		t.Fatalf("insert after the migration: %v", err)
	}
	var opening bool
	if err := store.Pool.QueryRow(ctx, `select 'w000001' = any(title_lexemes) and not 'w099999' = any(title_lexemes) from issues where key = 'CORE-5'`).Scan(&opening); err != nil {
		t.Fatalf("read CORE-5: %v", err)
	}
	if !opening {
		t.Error("CORE-5's title_lexemes are not the opening its bounded vector indexes")
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Recalibrated windows' where key = 'CORE-1'`); err != nil {
		t.Fatalf("retitle: %v", err)
	}
	if tag, err := store.Pool.Exec(ctx, `update issues set title_lexemes = '{}'::text[] where key = 'CORE-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("empty CORE-1's lexemes after retitle: rows=%d err=%v", tag.RowsAffected(), err)
	}
	var stale []string
	rows, err := store.Pool.Query(ctx, `
		select key from issues
		 where title_lexemes is distinct from title_lexemes(title)
		 order by key`)
	if err != nil {
		t.Fatalf("compare title_lexemes with the titles: %v", err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan: %v", err)
		}
		stale = append(stale, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("compare title_lexemes with the titles: %v", err)
	}
	if len(stale) != 0 {
		t.Errorf("title_lexemes do not hold their titles' lexemes on %v", stale)
	}
}

func TestMigrate0089WaitsForAReparentWithoutDeadlockingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 88)
	if _, err := store.Pool.Exec(ctx, `
		insert into people (email) values ('alice@d.example');
		insert into projects (key, name) values ('CORE', 'Core');
		insert into issues (key, project_key, number, title, created_by, rank, assignee)
		select 'CORE-' || n, 'CORE', n, 'Calibration window ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 3, '0'), 'alice@d.example'
		  from generate_series(1, 10) as n;`); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	reparent, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reparent: %v", err)
	}
	defer reparent.Rollback(ctx)
	lock := func(key string) error {
		_, err := reparent.Exec(ctx, `select project_key from issues where key = $1 for no key update nowait`, key)
		return err
	}
	if err := lock("CORE-10"); err != nil {
		t.Fatalf("lock CORE-10: %v", err)
	}

	set := migrationsThrough(t, latestVersion)
	const backfill = "migrations/0089_issues_title_lexemes_backfill.up.sql"
	set[backfill].Data = append([]byte("select key from issues where key = 'CORE-9' for no key update;\n"), set[backfill].Data...)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	migrated := make(chan error, 1)
	go func() { migrated <- store.MigrateSet(runCtx, set) }()
	waitForQueuedLock(t, store, migrationLockKey, "issues", "ExclusiveLock")
	if err := lock("CORE-9"); err != nil {
		t.Fatalf("lock CORE-9 while 0089 waited for the reparent: %v", err)
	}
	if _, err := reparent.Exec(ctx, `update issues set parent_key = 'CORE-10' where key = 'CORE-9'`); err != nil {
		t.Fatalf("reparent CORE-9: %v", err)
	}
	if err := reparent.Commit(ctx); err != nil {
		t.Fatalf("commit the reparent: %v", err)
	}
	if err := testwait.Receive(t, "Migrate, which applies 0089 first, to return once the reparent committed", migrated); err != nil {
		t.Fatalf("0089 failed while a reparent held an issue's row: %v", err)
	}
}

func issueSearchVectors(t *testing.T, ctx context.Context, store *Store) map[string]string {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `select key, search::text from issues`)
	if err != nil {
		t.Fatalf("read search vectors: %v", err)
	}
	defer rows.Close()
	vectors := map[string]string{}
	for rows.Next() {
		var key, vector string
		if err := rows.Scan(&key, &vector); err != nil {
			t.Fatalf("scan search vector: %v", err)
		}
		vectors[key] = vector
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search vectors: %v", err)
	}
	return vectors
}
