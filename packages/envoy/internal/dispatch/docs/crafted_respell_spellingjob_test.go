//go:build spellingjob

package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// heldStatements keeps queries reported by pgx.QueryTracer, not statements sent through SendBatch:
// when each query started, on which connection, its first six words, and which respell read it
// is (respelledBlocks): 1 for the texts recorded for a version's respell candidates, 2 for the
// stored markdown of versions by number (versions.Form.Texts), which no other step of the row's
// write sends, 0 for any other. Where plant is set, the control run's, it waits that long before
// the first read of kind 1 starts, inside the hold that read runs in.
type heldStatements struct {
	mu         sync.Mutex
	conns      map[*pgx.Conn]int
	statements []heldStatement
	plant      time.Duration
}

// heldStatement is one QueryTracer query heldStatements kept, with the wait the control made before it.
type heldStatement struct {
	at      time.Time
	conn    int
	head    string
	read    int
	planted time.Duration
}

func (h *heldStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read := 0
	switch {
	case strings.Contains(data.SQL, "join document_block_texts t on t.artifact_id = $1 and t.block_id = c.id"):
		read = 1
	case strings.Contains(data.SQL, "from artifact_versions v") && strings.Contains(data.SQL, "v.number = any($2::int[])"):
		read = 2
	}
	h.mu.Lock()
	var planted time.Duration
	if read == 1 {
		planted, h.plant = h.plant, 0
	}
	h.mu.Unlock()
	time.Sleep(planted)
	words := strings.Fields(data.SQL)
	head := strings.Join(words[:min(len(words), 6)], " ")
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns == nil {
		h.conns = map[*pgx.Conn]int{}
	}
	id, known := h.conns[conn]
	if !known {
		id = len(h.conns) + 1
		h.conns[conn] = id
	}
	h.statements = append(h.statements, heldStatement{at: time.Now(), conn: id, head: head, read: read, planted: planted})
	return ctx
}

func (h *heldStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers and forgets the queries kept so far.
func (h *heldStatements) take() []heldStatement {
	h.mu.Lock()
	defer h.mu.Unlock()
	statements := h.statements
	h.statements = nil
	return statements
}

// respellCounts is how many reads of each respell kind started in a write's holds, and in how many
// of its holds one did.
type respellCounts struct{ first, second, holds int }

// listHolds prints row's hold listing: each of holds, with every QueryTracer query of statements
// that started in it.
func listHolds(row string, holds []jobHold, statements []heldStatement) respellCounts {
	var counts respellCounts
	for index, hold := range holds {
		var kinds [3]int
		var in []heldStatement
		for _, statement := range statements {
			if !statement.at.Before(hold.start) && !statement.at.After(hold.end) {
				in = append(in, statement)
				kinds[statement.read]++
			}
		}
		fmt.Printf("JOBHOLD %s hold=%d hold_ms=%.1f statements=%d respell_first=%d respell_second=%d\n",
			row, index+1, float64(hold.end.Sub(hold.start).Microseconds())/1000, len(in), kinds[1], kinds[2])
		for _, statement := range in {
			fmt.Printf("JOBSTMT %s hold=%d at_ms=%.1f conn=%d respell_read=%d planted_ms=%.1f sql=%q\n",
				row, index+1, float64(statement.at.Sub(hold.start).Microseconds())/1000, statement.conn, statement.read,
				float64(statement.planted.Microseconds())/1000, statement.head)
		}
		counts.first += kinds[1]
		counts.second += kinds[2]
		if kinds[1]+kinds[2] > 0 {
			counts.holds++
		}
	}
	return counts
}

// renderer12Paragraphs is how many paragraphs the renderer-12 row's document holds: at the full
// size, fewer than the blocks a settlement indexes in its own transaction (deferBlockIndexBlocks),
// since the settlement that stores the document leaves a larger version's blocks to the
// block-index reconciliation, and the timed edit would then find no row stamped 12 to respell. The
// edit indexes its own blocks in its request at any size (SnapshotVersion).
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

// stampAtRenderer12 makes the document's stored versions read as renderer version 12 wrote them:
// it checks that the latest version holds the bytes that release writes of its tree
// (pmdoc.BaseBytes), the bytes main's renderer stores, and stamps every version 12. It answers the
// latest version's sha256 and how many of the document's blocks last changed in a version stamped
// 12.
func stampAtRenderer12(t *testing.T, service *Service, artifactID string) (string, int) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var stored string
	if err := tx.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&stored); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("read the stored version: %v", err)
	}
	if base, err := pmdoc.BaseBytes(tree); err != nil || base != stored {
		t.Fatalf("the stored version is not the bytes renderer 12 writes of its tree (%d bytes, renderer 12's %d): %v", len(stored), len(base), err)
	}
	if _, err := tx.Exec(ctx, `update artifact_versions set renderer_version = 12 where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("stamp the versions 12: %v", err)
	}
	var stamped int
	if err := tx.QueryRow(ctx, `
		select count(*) from document_blocks b
		join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1 and v.renderer_version = 12
	`, artifactID).Scan(&stamped); err != nil {
		t.Fatalf("count the blocks stamped 12: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return markdownSum(stored), stamped
}

// editEveryParagraph appends " Edited." to every paragraph of the document's room, as a browser's
// edits that no settlement has versioned yet.
func editEveryParagraph(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			if block.Type == "paragraph" && len(block.Children) > 0 {
				block.Children[len(block.Children)-1].Text += " Edited."
			}
		}
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
}

// writtenVersion is the document's latest version's markdown and how many block texts that
// version recorded (document_block_texts).
func writtenVersion(t *testing.T, service *Service, artifactID string) (string, int) {
	t.Helper()
	markdown := latestVersionMarkdown(t, service, artifactID)
	var texts int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from document_block_texts
		where artifact_id = $1 and version = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID).Scan(&texts); err != nil {
		t.Fatalf("count the latest version's block texts: %v", err)
	}
	return markdown, texts
}

func markdownSum(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:])
}

// The first head write to a document that renderer version 12 stored, before this build: a
// document of paragraphs, each with one emphasised word, stored in the bytes main's renderer
// writes and stamped 12, whose room then changes every paragraph, as edits no settlement has
// versioned yet. An edit request inserts one block; the version it writes changes every paragraph,
// each block stamped by renderer 12, so the head runs the respell reads under the owner lock for
// each changed block, which main does not, and both builds record the same block texts: main's
// harness writes the same document and edit and prints the same stored and written sha256s and
// counts. The request holds its lock, summed over every hold, at most main's hold for the same
// write and 250 ms (SPELLINGJOB_MAIN_HOLDS, key renderer-12/<paragraphs>). The row prints its hold
// listing and counts the holds in which a respell read started. SPELLINGJOB_RENDERER12_PLANT_MS,
// the control run's alone, waits that long before the first respell read, which must fail the row.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob: SpellingsForTest, OwnerLockHoldsForTest), which a test beside it would add its own to.
func TestJobRowAFirstWriteToADocumentStoredAtRenderer12(t *testing.T) {
	record := recordJob(t)
	statements := &heldStatements{plant: time.Duration(jobInt("SPELLINGJOB_RENDERER12_PLANT_MS", 0)) * time.Millisecond}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements })
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOnTo(t, database, slog.New(slog.DiscardHandler))
	service.settle = time.Hour
	holdRoomsResident(t, service)
	paragraphs := renderer12Paragraphs()
	seedServiceText(t, service, artifactID, renderer12Markdown(paragraphs))
	settleBrowserWrite(t, service, artifactID)
	stored, stamped := stampAtRenderer12(t, service, artifactID)
	editEveryParagraph(t, service, artifactID)
	main := mainHold(t, fmt.Sprintf("renderer-12/%d", paragraphs))
	record.take()
	statements.take()
	started := time.Now()
	editRequest(t, service, artifactID, insertOneBlock, nil)
	took := time.Since(started)
	holds, spellings := record.take()
	kept := statements.take()
	if len(holds) == 0 {
		t.Fatal("the request recorded no owner-lock hold")
	}
	written, texts := writtenVersion(t, service, artifactID)
	counts := listHolds("renderer-12/first-write", holds, kept)
	w := jobWrite{path: "edit", took: took, holds: holds, spellings: spellings}
	printRow("renderer-12/first-write", w, fmt.Sprintf("paragraphs=%d blocks_at_12=%d stored_sha256=%s written_sha256=%s texts_written=%d respell_first=%d respell_second=%d holds_with_respell_reads=%d main_hold_ms=%.1f",
		paragraphs, stamped, stored, markdownSum(written), texts, counts.first, counts.second, counts.holds, float64(main.Microseconds())/1000))
	if stamped != paragraphs {
		t.Fatalf("%d of the document's blocks last changed in a version stamped 12, want the %d paragraphs", stamped, paragraphs)
	}
	if !strings.Contains(written, "Inserted.") || strings.Count(written, " Edited.") != paragraphs {
		t.Fatalf("the request stored %d edited paragraphs and the inserted block %t, want %d and true", strings.Count(written, " Edited."), strings.Contains(written, "Inserted."), paragraphs)
	}
	if texts != paragraphs+1 {
		t.Fatalf("the version recorded %d block texts, want the %d changed paragraphs and the inserted block", texts, paragraphs)
	}
	if counts.first == 0 {
		t.Fatalf("no respell read started in any of the request's %d holds", len(holds))
	}
	if held := summed(holds); held > main+250*time.Millisecond {
		t.Fatalf("the request held its owner lock %s in all, past main's %s and 250 ms", held, main)
	}
}
