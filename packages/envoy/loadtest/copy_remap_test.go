package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheRemapReadsEachSourceRowOnce copies a source whose comments, four pages of copyRemapBatch
// less one, each name an issue the remap rewrites, stops it after its maps, and runs remapTexts
// for the comments of replica 1 in a transaction of its own: the tuples of comments that
// transaction reads (pg_stat_xact_user_tables) are at most twice the rows the table holds, one
// pass over its rows, however many pages of rewritten texts the remap writes.
func TestTheRemapReadsEachSourceRowOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RMP", 2)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'RMP-1', '{"kind":"user","id":"alice"}'::jsonb, 'This one names RMP-2, item ' || g
		from generate_series(1, $1::integer) g`, 4*copyRemapBatch-1); err != nil {
		t.Fatalf("write the comments that name an issue: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "remap-once", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC(),
	}); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy ended with %v, want errCopyStopped after its maps", err)
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: database, rec: &copyRecord{Multiple: 2}, meta: meta}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var held int64
	if err := tx.QueryRow(ctx, `select count(*) from comments`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	read := func() int64 {
		t.Helper()
		var n int64
		if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
			from pg_stat_xact_user_tables where relid = 'public.comments'::regclass`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := read()
	remapped, err := mp.remapTexts(ctx, tx, meta["comments"], copyRules["comments"], 1)
	if err != nil {
		t.Fatalf("remapTexts: %v", err)
	}
	if len(remapped) == 0 {
		t.Fatal("the remap rewrote no comment, so the test counts no read of a text it rewrites")
	}
	if got := read() - before; got > 2*held {
		t.Errorf("remapTexts read %d tuples of comments, which holds %d rows: it reads the table more than once", got, held)
	}
}
