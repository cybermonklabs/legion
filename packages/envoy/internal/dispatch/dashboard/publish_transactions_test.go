//go:build unix

package dashboard

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockHolder is the backend of this test's database that holds the dashboard assets' lock in its
// shared session form, 0 while none does. A single-key advisory lock shows its key's low 32 bits
// as objid, which is hashtext's int4 read as an oid.
func lockHolder(t *testing.T, pool *store.Pool) uint32 {
	t.Helper()
	var pid uint32
	if err := pool.QueryRow(context.Background(), `
		select coalesce((select pid from pg_locks
			where locktype = 'advisory' and mode = 'ShareLock' and granted and objsubid = 1
			  and database = (select oid from pg_database where datname = current_database())
			  and objid = hashtext($1)::oid
			limit 1), 0)`, lockName).Scan(&pid); err != nil {
		t.Fatalf("read the holder of the dashboard assets' lock: %v", err)
	}
	return pid
}

// A first publish holds the dashboard assets' lock on its connection's session for its whole length
// and keeps no transaction open across any of it. Here its first two files, exactly
// assetBatchBytes together, fill a batch that is written before it reads its third, a pipe no
// writer has opened yet, so the read waits. While it waits, the publish's backend is in no
// transaction, the batch's two files are stored and neither the build's row nor any link of it is,
// and both forms of prune queue behind the publish's lock: this build's (Prune, which takes the lock
// on its session before its transaction) and an earlier build's, which takes it inside its
// transaction (pg_advisory_xact_lock). Once the pipe is written the publish stores the third file
// and records the build linked to all three, then gives the lock back, and the earlier build's
// prune is granted it, then this build's, which keeps the build and every file of it.
//
// pg_stat_activity is read through the pool, each read a transaction of its own, since one
// transaction reads one snapshot of it for as long as it is open.
func TestAPublishHoldsNoTransactionAcrossAFileReadOrBetweenBatchesAndExcludesBothPrunes(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	half := bytes.Repeat([]byte("/"), assetBatchBytes/2)
	otherHalf := bytes.Repeat([]byte("/"), assetBatchBytes-len(half))
	third := []byte("export const third = 3;\n")
	dist := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/a-first.js", "first"),
		"assets/a-first.js":  half,
		"assets/b-second.js": otherHalf,
	})
	pipe := filepath.Join(dist, "assets", "c-third.js")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatalf("make the pipe the third file is read from: %v", err)
	}
	// A test that fails before it writes the pipe ends the publish's read with an empty file, so
	// the publish gives its connection back and the pool closes. With no reader the open fails, and
	// there is nothing to end.
	t.Cleanup(func() {
		if unblock, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = unblock.Close()
		}
	})
	build, _, err := BuildID(dist)
	if err != nil {
		t.Fatal(err)
	}
	type publishResult struct {
		published Published
		err       error
	}
	published := make(chan publishResult, 1)
	go func() {
		result, err := Publish(ctx, pool, dist, "")
		published <- publishResult{result, err}
	}()

	holder := testwait.Until(t, "the publish to hold the dashboard assets' lock and store its first batch", func() (uint32, bool) {
		pid := lockHolder(t, pool)
		return pid, pid != 0 && count(t, pool, `select count(*) from dashboard_assets where path in ('assets/a-first.js', 'assets/b-second.js')`) == 2
	})
	var state string
	var inTransaction bool
	if err := pool.QueryRow(ctx, `select state, xact_start is not null from pg_stat_activity where pid = $1`, holder).Scan(&state, &inTransaction); err != nil {
		t.Fatalf("read the publish's backend: %v", err)
	}
	if inTransaction || state != "idle" {
		t.Fatalf("while the publish reads a file its backend is %q, in a transaction %t; want idle in none", state, inTransaction)
	}
	if rows := count(t, pool, `select count(*) from dashboard_builds where build = $1`, build); rows != 0 {
		t.Fatalf("the build's row is stored before every file of it is: %d rows", rows)
	}
	if links := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, build); links != 0 {
		t.Fatalf("%d links of the build are stored before every file of it is", links)
	}

	earlier, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = earlier.Rollback(ctx) }()
	var earlierPID uint32
	if err := earlier.QueryRow(ctx, `select pg_backend_pid()`).Scan(&earlierPID); err != nil {
		t.Fatal(err)
	}
	earlierLocked := make(chan error, 1)
	go func() {
		_, err := earlier.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, lockName)
		earlierLocked <- err
	}()
	pruned := make(chan error, 1)
	go func() {
		_, err := Prune(ctx, pool, nil)
		pruned <- err
	}()
	testwait.Until(t, "an earlier build's prune and this build's to queue behind the publish's lock", func() (int, bool) {
		var earlierQueued, pruneQueued bool
		if err := pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where pid = $2 and $1::int = any(pg_blocking_pids(pid))),
			       exists (select 1 from pg_stat_activity
			               where datname = current_database() and pid not in ($1, $2) and $1::int = any(pg_blocking_pids(pid)))`,
			holder, earlierPID).Scan(&earlierQueued, &pruneQueued); err != nil {
			t.Fatalf("read the backends queued behind the publish: %v", err)
		}
		queued := 0
		if earlierQueued {
			queued++
		}
		if pruneQueued {
			queued++
		}
		return queued, queued == 2
	})
	select {
	case err := <-earlierLocked:
		t.Fatalf("an earlier build's prune took the lock while the publish held it (%v)", err)
	case err := <-pruned:
		t.Fatalf("this build's prune ran while the publish held the lock (%v)", err)
	default:
	}

	writer, err := os.OpenFile(pipe, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open the pipe for the publish's read: %v", err)
	}
	if _, err := writer.Write(third); err != nil {
		t.Fatalf("write the third file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the publish to end once its third file is read", published)
	if result.err != nil {
		t.Fatalf("publish: %v", result.err)
	}
	if result.published.Written != 3 {
		t.Errorf("the publish wrote %d files, want 3", result.published.Written)
	}
	if err := testwait.Receive(t, "an earlier build's prune to take the lock the publish gave back", earlierLocked); err != nil {
		t.Fatalf("an earlier build's prune's lock: %v", err)
	}
	if links := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, build); links != 3 {
		t.Errorf("the build is linked to %d files once its publish ended, want all 3", links)
	}
	if err := earlier.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "this build's prune to run once the earlier build's has ended", pruned); err != nil {
		t.Fatalf("prune: %v", err)
	}
	assets := NewStore(pool)
	requireAsset(t, assets, "assets/a-first.js", half)
	requireAsset(t, assets, "assets/b-second.js", otherHalf)
	requireAsset(t, assets, "assets/c-third.js", third)
}

// The rows a publish stores share an xmin exactly when one transaction inserted them, so their xmin
// groups are the publish's transactions as the database recorded them. Every transaction that
// stores more than one file stores at most assetBatchBytes of them, and a file larger than
// assetBatchBytes, which a batch still takes, is the only file of its transaction. Two files each
// just over half the bound would share a transaction past it were the bound checked only after a
// file joined its batch.
func TestAPublishStoresNoTransactionOfFilesPastTheBatchBound(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	overHalf := bytes.Repeat([]byte("/"), assetBatchBytes/2+1)
	files := map[string][]byte{
		"assets/a-over-half.js": overHalf,
		"assets/b-over-half.js": overHalf,
		"assets/c-larger.js":    bytes.Repeat([]byte("/"), assetBatchBytes+1),
		"assets/d-small.js":     []byte("export const d = 4;\n"),
		"assets/e-small.js":     []byte("export const e = 5;\n"),
	}
	keys := make([]string, 0, len(files))
	dist := map[string][]byte{"index.html": page("/assets/d-small.js", "bound")}
	for key, content := range files {
		keys = append(keys, key)
		dist[key] = content
	}
	published, err := Publish(ctx, pool, writeDist(t, dist), "")
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if published.Written != len(files) {
		t.Errorf("the publish wrote %d files, want %d", published.Written, len(files))
	}

	rows, err := pool.Query(ctx, `
		select array_agg(path order by path), sum(octet_length(content)), max(octet_length(content))
		from dashboard_assets where path = any($1)
		group by xmin::text`, keys)
	if err != nil {
		t.Fatalf("read the stored files' transactions: %v", err)
	}
	defer rows.Close()
	stored := 0
	for rows.Next() {
		var paths []string
		var size, largest int64
		if err := rows.Scan(&paths, &size, &largest); err != nil {
			t.Fatalf("read the stored files' transactions: %v", err)
		}
		stored += len(paths)
		if len(paths) > 1 && size > assetBatchBytes {
			t.Errorf("one transaction stored %v, %d bytes, past the %d-byte batch bound", paths, size, assetBatchBytes)
		}
		if largest > assetBatchBytes && len(paths) != 1 {
			t.Errorf("a file of %d bytes, past the batch bound, was stored in one transaction with others: %v", largest, paths)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored files' transactions: %v", err)
	}
	if stored != len(files) {
		t.Errorf("%d of the build's %d files are stored", stored, len(files))
	}
	assets := NewStore(pool)
	for key, content := range files {
		requireAsset(t, assets, key, content)
	}
}
