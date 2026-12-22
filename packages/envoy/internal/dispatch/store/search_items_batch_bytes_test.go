package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// batchWords is the vocabulary batchMarkdown draws from: syllables joined into words, so a text's
// lexemes are many and mostly distinct, as a long document's are.
var batchWords = func() []string {
	syllables := []string{"ka", "lo", "mi", "ner", "sto", "vu", "dra", "pel", "ti", "gon", "ash", "rem", "qui", "bel", "tor", "sa"}
	words := make([]string, 0, 4096)
	for _, a := range syllables {
		for _, b := range syllables {
			for _, c := range syllables {
				words = append(words, a+b+c)
			}
		}
	}
	return words
}()

// batchMarkdown is a markdown document of size bytes, sections of paragraphs of batchWords, the
// same for the same item and stream.
func batchMarkdown(size int, item, stream uint64) string {
	random := rand.New(rand.NewPCG(item, stream))
	var text strings.Builder
	text.Grow(size + 64)
	for text.Len() < size {
		fmt.Fprintf(&text, "\n## Section %d\n\n", random.IntN(1000))
		for range 60 {
			text.WriteString(batchWords[random.IntN(len(batchWords))])
			text.WriteByte(' ')
		}
		text.WriteString("\n")
	}
	return text.String()[:size]
}

// seedChangedDocuments stores n documents of project SRCH whose markdown is size bytes, writes
// their rows through worker's batches, then stores a second version of each, which marks it changed
// with marker and queues it again, and analyzes the tables a batch reads.
func seedChangedDocuments(t *testing.T, db, worker *Store, n, size int, marker string) {
	t.Helper()
	seedSearchItemsProject(t, db)
	documents := make([]string, n)
	for i := range n {
		documents[i] = seedSearchItemsRow(t, db, "a long document", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('SRCH', $1, $2, 'doc', $3) returning id::text`,
			fmt.Sprintf("design-note-%d-md", i), fmt.Sprintf("design-note-%d.md", i), searchItemsAlice)
		seedSearchItemsVersion(t, db, documents[i], 1, batchMarkdown(size, uint64(i), 1))
	}
	drainEverySearchItem(t, worker)
	for i, document := range documents {
		seedSearchItemsVersion(t, db, document, 2, marker+"\n"+batchMarkdown(size-len(marker)-1, uint64(i), 2))
	}
	seedSearchItemsExec(t, db, "the tables' statistics", `vacuum (analyze) search_items, search_items_queue, artifacts, artifact_versions, document_search`)
}

// drainEverySearchItem runs the worker's batches until one leaves nothing queued.
func drainEverySearchItem(t *testing.T, db *Store) {
	t.Helper()
	for range 1000 {
		batch, err := db.drainSearchItemsQueue(context.Background(), versions.HeadForm, SearchItemsBatchBytes)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if !batch.more {
			return
		}
	}
	t.Fatal("the search items queue was not empty after 1000 batches")
}

// pageCharge is what production's storage takes to read one page: a batch's time there is its
// elapsed time with every page it read from storage charged at this on top, the rule
// SearchItemsBatchBytes was set by.
const pageCharge = 687 * time.Microsecond

// workerStore is a store over one connection of db's, with db's attach bounds, closed when t ends,
// as the worker's batches run on a pooled connection that lives across them: chargedBatch counts its
// backend's pages read.
func workerStore(t *testing.T, db *Store) *Store {
	t.Helper()
	config := db.Pool.Config()
	config.MinConns, config.MaxConns = 0, 1
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(pool.Close)
	return &Store{Pool: NewPool(pool), meaningAttachBounds: db.meaningAttachBounds}
}

// chargedBatch runs one batch of the worker at budget on worker (workerStore) as
// SearchItemsBatchBytes was measured: once the server's shared buffers are emptied
// (pg_buffercache_evict_all), so every page the batch needs is read again. It answers the batch,
// its elapsed time, and the pages worker's backend read into shared buffers over it, from that
// backend's I/O statistics, which a forced flush makes current before each read of them.
func chargedBatch(t *testing.T, db, worker *Store, budget int64) (searchItemsDrain, time.Duration, int64) {
	t.Helper()
	ctx := context.Background()
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := worker.Pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the batch backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := worker.Pool.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the batch backend's pages read: %v", err)
		}
		return pid, pages
	}
	seedSearchItemsExec(t, db, "pg_buffercache", `create extension if not exists pg_buffercache`)
	before, readBefore := backendReads()
	seedSearchItemsExec(t, db, "an emptied shared buffer cache", `select pg_buffercache_evict_all()`)
	started := time.Now()
	batch, err := worker.drainSearchItemsQueue(ctx, versions.HeadForm, budget)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("a worker batch: %v", err)
	}
	after, readAfter := backendReads()
	if after != before {
		t.Fatalf("the batch's backend changed from %d to %d, so its pages read are not counted", before, after)
	}
	return batch, elapsed, readAfter - readBefore
}

// A burst of 500 changed documents of 12 KB, 6 MB of text, which one batch of every queued row
// would write in one transaction for far past 5 s, drains in more than one batch: each keeps its
// items' text within SearchItemsBatchBytes and stays under 1.5 s, its elapsed time with every page
// it read from storage charged at pageCharge (chargedBatch), and every document's row then holds its
// second version.
func TestABurstOfLongChangedItemsDrainsInBatchesWithinTheirByteBudget(t *testing.T) {
	// Not parallel: it times each batch and empties the server's shared buffers before each
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openMigratedTestStore(t, latestVersion)
	worker := workerStore(t, db)
	const marker = "zqxrevision"
	seedChangedDocuments(t, db, worker, 500, 12<<10, marker)
	var batches []searchItemsDrain
	for range 1000 {
		batch, took, pages := chargedBatch(t, db, worker, SearchItemsBatchBytes)
		charged := took + time.Duration(pages)*pageCharge
		t.Logf("batch %d: %d queue rows, %d items, %d bytes of text, %v elapsed, %d pages read, %v charged", len(batches)+1, batch.taken, batch.items, batch.bytes, took, pages, charged)
		if batch.items > 1 && batch.bytes > SearchItemsBatchBytes {
			t.Errorf("batch %d wrote %d items of %d bytes, past its budget of %d", len(batches)+1, batch.items, batch.bytes, SearchItemsBatchBytes)
		}
		if charged >= 1500*time.Millisecond {
			t.Errorf("batch %d of %d bytes took %v and read %d pages, %v charged, want under 1.5 s", len(batches)+1, batch.bytes, took, pages, charged)
		}
		batches = append(batches, batch)
		if !batch.more {
			break
		}
	}
	if len(batches) < 2 {
		t.Errorf("the burst drained in %d batch, want more than one", len(batches))
	}
	var rewritten int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from search_items where kind = 'document' and text like '%' || $1 || '%'`, marker).Scan(&rewritten); err != nil {
		t.Fatal(err)
	}
	if rewritten != 500 {
		t.Errorf("%d of the 500 documents' rows hold their second version", rewritten)
	}
}

// A document whose text alone passes SearchItemsBatchBytes is written by a batch of its own, the
// worker's first item whatever its size; the items queued after it wait for the next batch, which
// the worker runs at once.
func TestAnItemPastTheByteBudgetIsWrittenAlone(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	document := seedSearchItemsRow(t, db, "the largest document", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', 'large-md', 'large.md', 'doc', $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, db, document, 1, batchMarkdown(contracts.MarkdownDocumentMaxBytes-1024, 1, 1))
	issue := seedSearchItemsIssue(t, db, 1, "A short issue")
	for i := range 3 {
		seedSearchItemsExec(t, db, "a comment", `insert into comments (issue_key, author, body) values ($1, $2, $3)`, issue, searchItemsBob, fmt.Sprintf("A short comment %d.", i))
	}
	first, err := db.drainSearchItemsQueue(context.Background(), versions.HeadForm, SearchItemsBatchBytes)
	if err != nil {
		t.Fatal(err)
	}
	if first.items != 1 || first.bytes <= SearchItemsBatchBytes || !first.more {
		t.Fatalf("the first batch wrote %d items of %d bytes (more %t), want the document alone past %d bytes and more queued", first.items, first.bytes, first.more, SearchItemsBatchBytes)
	}
	var written int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from search_items where kind = 'document' and id = $1`, document).Scan(&written); err != nil || written != 1 {
		t.Fatalf("the document's row: %d, %v", written, err)
	}
	second, err := db.drainSearchItemsQueue(context.Background(), versions.HeadForm, SearchItemsBatchBytes)
	if err != nil {
		t.Fatal(err)
	}
	if second.items != 4 || second.more {
		t.Fatalf("the second batch wrote %d items (more %t), want the issue and its three comments and nothing left", second.items, second.more)
	}
}
