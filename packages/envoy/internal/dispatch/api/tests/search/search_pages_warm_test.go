//go:build testhooks

package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func searchPagesOf(t *testing.T) (database *store.Store, started time.Time, blocks int64) {
	t.Helper()
	ctx := testwait.Context(t)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', 'long', now(), 'comment', 'long', w.text, to_tsvector('english', w.text)
		  from (select string_agg(md5(n::text), ' ') as text from generate_series(1, 4000) n) w`); err != nil {
		t.Fatalf("write a row whose text is kept apart from the table: %v", err)
	}
	started, err := store.ReadServerStart(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select (pg_relation_size(c.oid) + pg_relation_size('search_items_search') + pg_relation_size(c.reltoastrelid)
		       + (select sum(pg_relation_size(i.indexrelid)) from pg_index i where i.indrelid = c.reltoastrelid))::bigint / 8192
		  from pg_class c where c.oid = 'search_items'::regclass and pg_relation_size(c.reltoastrelid) > 0`).Scan(&blocks); err != nil {
		t.Fatalf("read the pages of the table, its index by words, its long texts and their index: %v", err)
	}
	return database, started, blocks
}

// The first pass after a start of the database server reads every page of the table, of its index by words, of its long texts and of their index.
// A later pass for the same start reads none, and the first one after another start reads them all again.
//
// Negative control: a pass that is not recorded under the server's start reads the pages each time.
func TestTheSearchPagesAreReadOnceForEachStartOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	for _, pass := range []struct {
		name    string
		started time.Time
		want    int64
	}{
		{"the first pass", started, blocks},
		{"a second pass for the same start", started, 0},
		{"the first pass after a later start", started.Add(time.Second), blocks},
	} {
		if done, read := search.WarmSearchPagesForTest(ctx, clock.Real(), database, pass.started); !done || read != pass.want {
			t.Errorf("%s: done %t with %d pages read, want true with %d", pass.name, done, read, pass.want)
		}
	}
}

// A pass whose process stops leaves the start of the server unserved, and the next one reads every page.
//
// Negative control: a pass that is recorded before it has read the pages leaves the next one nothing to read.
func TestAPassOverTheSearchPagesCutShortIsLeftToTheNext(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, started, blocks := searchPagesOf(t)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	passing, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan bool, 1)
	go func() {
		done, _ := search.WarmSearchPagesForTest(passing, clock.Real(), database, started)
		ended <- done
	}()
	testwait.Until(t, "the pass to wait for the lock of search_items", func() (int, bool) {
		var waiting int
		if err := gate.QueryRow(ctx, `select count(*) from pg_locks where relation = 'search_items'::regclass and not granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	stop()
	if <-ended {
		t.Error("the pass that was stopped counts as done")
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if read := testwait.Until(t, "the next pass to run once the session of the stopped one has freed the lease", func() (int64, bool) {
		done, read := search.WarmSearchPagesForTest(ctx, clock.Real(), database, started)
		return read, done
	}); read != blocks {
		t.Errorf("the pass after the one that was stopped read %d pages, want %d", read, blocks)
	}
}

// Where the relations together exceed effective_cache_size, the pass leaves out the last ones.
//
// Negative control: a list without the limit names all four.
func TestTheSearchPagesStayWithinTheCacheOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _, blocks := searchPagesOf(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, limit := range []struct {
		blocks int64
		want   int
	}{{blocks, 4}, {blocks - 1, 3}} {
		if _, err := tx.Exec(ctx, `select set_config('effective_cache_size', $1::bigint::text, true)`, limit.blocks); err != nil {
			t.Fatal(err)
		}
		pages, err := store.ReadSearchPages(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != limit.want {
			t.Errorf("with a cache of %d pages the pass reads %v, want %d relations", limit.blocks, pages, limit.want)
		}
	}
}
