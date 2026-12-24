//go:build spellingjob

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// respellReads is a pool tracer that keeps the start of each read of the texts recorded for a
// version's respell candidates, the first of the respell reads (refs' respelledBlocks).
type respellReads struct {
	mu     sync.Mutex
	starts []time.Time
}

func (r *respellReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "join document_block_texts t on t.artifact_id = $1 and t.block_id = c.id") {
		r.mu.Lock()
		r.starts = append(r.starts, time.Now())
		r.mu.Unlock()
	}
	return ctx
}

func (r *respellReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers and forgets the starts kept so far.
func (r *respellReads) take() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	starts := r.starts
	r.starts = nil
	return starts
}

// holdsWithReads is how many of holds a read of starts began in.
func holdsWithReads(holds []jobHold, starts []time.Time) int {
	count := 0
	for _, hold := range holds {
		for _, start := range starts {
			if !start.Before(hold.start) && !start.After(hold.end) {
				count++
				break
			}
		}
	}
	return count
}

// renderer12Paragraphs is how many paragraphs the renderer-12 row's document holds: at the full
// size, with the inserted block, as many blocks as a write indexes in its own request
// (deferBlockIndexBlocks), since a larger version leaves its blocks, and the respell reads with
// them, to the block-index reconciliation, outside the lock.
func renderer12Paragraphs() int {
	return jobInt("SPELLINGJOB_RENDERER12_PARAGRAPHS", jobSize(deferBlockIndexBlocks-1, 200))
}

// renderer12Markdown is paragraphs paragraphs, each with one emphasised word.
func renderer12Markdown(paragraphs int) string {
	var b strings.Builder
	for index := range paragraphs {
		fmt.Fprintf(&b, "Paragraph %d holds *emphasis* and plain words.\n\n", index+1)
	}
	return b.String()
}

// storeAtRenderer12 makes the document read as renderer version 12 stored it: each version stamped
// 12, and each version's markdown, each recorded block text and each block's sum of the text
// recorded at its changed version respelled with the other emphasis delimiter, which reads as the
// same tree. It answers how many blocks' sums it respelled.
func storeAtRenderer12(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var number int
	var stored string
	if err := tx.QueryRow(ctx, `select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&number, &stored); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	from, to := "*emphasis*", "_emphasis_"
	if !strings.Contains(stored, from) {
		from, to = to, from
	}
	if !strings.Contains(stored, from) {
		t.Fatal("the stored version holds no emphasised word to respell")
	}
	respelled := strings.ReplaceAll(stored, from, to)
	got, err := pmdoc.ParseRendering(respelled)
	if err != nil {
		t.Fatalf("read the respelled version: %v", err)
	}
	want, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("read the stored version: %v", err)
	}
	if !got.Equal(want) {
		t.Fatal("the respelled version reads as another tree")
	}
	if _, err := tx.Exec(ctx, `update artifact_versions set markdown = replace(markdown, $2, $3), renderer_version = 12 where artifact_id = $1`, artifactID, from, to); err != nil {
		t.Fatalf("store the versions as renderer 12 spelled them: %v", err)
	}
	if _, err := tx.Exec(ctx, `update document_block_texts set text = replace(text, $2, $3) where artifact_id = $1 and strpos(text, $2) > 0`, artifactID, from, to); err != nil {
		t.Fatalf("respell the recorded texts: %v", err)
	}
	tag, err := tx.Exec(ctx, `
		update document_blocks b set text_sha256 = encode(sha256(convert_to(t.text, 'UTF8')), 'hex')
		from document_block_texts t
		where b.artifact_id = $1 and t.artifact_id = b.artifact_id and t.block_id = b.block_id and t.version = b.changed_version and strpos(t.text, $2) > 0
	`, artifactID, to)
	if err != nil {
		t.Fatalf("respell the blocks' sums: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return int(tag.RowsAffected())
}

// The first head write to a document that renderer version 12 stored, before this build: a
// document of paragraphs, each with one emphasised word, whose stored version spells each
// emphasis with the other delimiter, as another renderer may, stamped 12. An edit request inserts
// one block; the version it writes changes every paragraph's stored text, each block stamped by
// renderer 12, so the respell reads run under the owner lock. The request holds its lock, summed
// over every hold, at most main's hold for the same write and 250 ms (SPELLINGJOB_MAIN_HOLDS, key
// renderer-12/<paragraphs>), and the row counts the holds in which a respell read started.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowAFirstWriteToADocumentStoredAtRenderer12(t *testing.T) {
	record := recordJob(t)
	reads := &respellReads{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Tracer = reads })
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOnTo(t, database, slog.New(slog.DiscardHandler))
	service.settle = time.Hour
	holdRoomsResident(t, service)
	paragraphs := renderer12Paragraphs()
	seedServiceText(t, service, artifactID, renderer12Markdown(paragraphs))
	settleBrowserWrite(t, service, artifactID)
	respelled := storeAtRenderer12(t, service, artifactID)
	main := mainHold(t, fmt.Sprintf("renderer-12/%d", paragraphs))
	record.take()
	reads.take()
	started := time.Now()
	editRequest(t, service, artifactID, insertOneBlock, nil)
	took := time.Since(started)
	holds, spellings := record.take()
	starts := reads.take()
	with := holdsWithReads(holds, starts)
	w := jobWrite{path: "edit", took: took, holds: holds, spellings: spellings}
	printRow("renderer-12/first-write", w, fmt.Sprintf("paragraphs=%d blocks_at_12=%d respell_reads=%d holds_with_respell_reads=%d main_hold_ms=%.1f", paragraphs, respelled, len(starts), with, float64(main.Microseconds())/1000))
	if respelled != paragraphs {
		t.Fatalf("the stored version holds %d respelled blocks, want the %d paragraphs", respelled, paragraphs)
	}
	if !strings.Contains(latestVersionMarkdown(t, service, artifactID), "Inserted.") {
		t.Fatal("the request did not store its inserted block")
	}
	if with == 0 {
		t.Fatalf("no respell read started in any of the request's %d holds (%d reads in all)", len(holds), len(starts))
	}
	if held := summed(holds); held > main+250*time.Millisecond {
		t.Fatalf("the request held its owner lock %s in all, past main's %s and 250 ms", held, main)
	}
}
