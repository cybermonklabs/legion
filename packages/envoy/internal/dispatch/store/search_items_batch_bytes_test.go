package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
// their rows through the worker, then stores a second version of each, which marks it changed
// with marker and queues it again, and analyzes the tables a batch reads.
func seedChangedDocuments(t *testing.T, db *Store, n, size int, marker string) {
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
	drainEverySearchItem(t, db)
	for i, document := range documents {
		seedSearchItemsVersion(t, db, document, 2, marker+"\n"+batchMarkdown(size-len(marker)-1, uint64(i), 2))
	}
	seedSearchItemsExec(t, db, "the tables' statistics", `vacuum (analyze) search_items, search_items_bm25_counts, search_items_queue, artifacts, artifact_versions, document_search`)
}

// drainEverySearchItem runs the worker's batches until one leaves nothing queued.
func drainEverySearchItem(t *testing.T, db *Store) {
	t.Helper()
	for range 1000 {
		batch, err := db.drainSearchItemsQueue(context.Background(), SearchItemsBatchBytes)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if !batch.more {
			return
		}
	}
	t.Fatal("the search items queue was not empty after 1000 batches")
}

// A burst of 500 changed documents of 12 KB, whose 6 MB of text one batch of 500 queue rows wrote
// in one transaction past 5 s before the worker's batch had a byte budget, drains in more than one
// batch: each keeps its items' text within SearchItemsBatchBytes and commits within 1.5 s, the
// time the budget was set for, and every document's row then holds its second version. Not
// parallel: it times each batch.
func TestABurstOfLongChangedItemsDrainsInBatchesWithinTheirByteBudget(t *testing.T) {
	db := openMigratedTestStore(t, latestVersion)
	const marker = "zqxrevision"
	seedChangedDocuments(t, db, 500, 12<<10, marker)
	var batches []searchItemsDrain
	for range 1000 {
		started := time.Now()
		batch, err := db.drainSearchItemsQueue(context.Background(), SearchItemsBatchBytes)
		took := time.Since(started)
		if err != nil {
			t.Fatalf("a worker batch: %v", err)
		}
		t.Logf("batch %d: %d queue rows, %d items, %d bytes of text, %v", len(batches)+1, batch.taken, batch.items, batch.bytes, took)
		if batch.items > 1 && batch.bytes > SearchItemsBatchBytes {
			t.Errorf("batch %d wrote %d items of %d bytes, past its budget of %d", len(batches)+1, batch.items, batch.bytes, SearchItemsBatchBytes)
		}
		if took >= 1500*time.Millisecond {
			t.Errorf("batch %d of %d bytes took %v, want under 1.5 s", len(batches)+1, batch.bytes, took)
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
	first, err := db.drainSearchItemsQueue(context.Background(), SearchItemsBatchBytes)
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
	second, err := db.drainSearchItemsQueue(context.Background(), SearchItemsBatchBytes)
	if err != nil {
		t.Fatal(err)
	}
	if second.items != 4 || second.more {
		t.Fatalf("the second batch wrote %d items (more %t), want the issue and its three comments and nothing left", second.items, second.more)
	}
}
