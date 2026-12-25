package docs

// INFRA-7437 throwaway, never merged, on main: main's owner-lock hold for the renderer-12 row's
// write (TestJobRowAFirstWriteToADocumentStoredAtRenderer12 at the head): the same document,
// seeded, settled and stored by main's own renderer, which stamps it 12, every paragraph then
// changed in the room with no settlement, and the same insert as one edit request's try (Join,
// ApplyOps, SnapshotVersion, Commit), at the reduced and the full size. It prints what the head's
// row prints: the stored and the written version's sha256, the blocks stamped 12, the block texts
// the write recorded, and the hold listing, each statement that started from the try's first
// owner-lock take to its commit.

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type zzStatement struct {
	at   time.Time
	conn int
	head string
	read int
}

type zzStatements struct {
	mu         sync.Mutex
	conns      map[*pgx.Conn]int
	statements []zzStatement
}

func (z *zzStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read := 0
	switch {
	case strings.Contains(data.SQL, "join document_block_texts t on t.artifact_id = $1 and t.block_id = c.id"):
		read = 1
	case strings.Contains(data.SQL, "from artifact_versions v") && strings.Contains(data.SQL, "v.number = any($2::int[])"):
		read = 2
	}
	words := strings.Fields(data.SQL)
	head := strings.Join(words[:min(len(words), 6)], " ")
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.conns == nil {
		z.conns = map[*pgx.Conn]int{}
	}
	id, known := z.conns[conn]
	if !known {
		id = len(z.conns) + 1
		z.conns[conn] = id
	}
	z.statements = append(z.statements, zzStatement{at: time.Now(), conn: id, head: head, read: read})
	return ctx
}

func (z *zzStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (z *zzStatements) take() []zzStatement {
	z.mu.Lock()
	defer z.mu.Unlock()
	statements := z.statements
	z.statements = nil
	return statements
}

func zzRenderer12Markdown(paragraphs int) string {
	var b strings.Builder
	for index := range paragraphs {
		fmt.Fprintf(&b, "Paragraph %d holds *emphasis* and plain words.\n\n", index+1)
	}
	return b.String()
}

func zzSum(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:])
}

// zzStoredAt12 answers the latest version's sha256 and how many of the document's blocks last
// changed in a version stamped 12, and fails unless main's renderer stamped the latest version 12.
func zzStoredAt12(t *testing.T, service *Service, artifactID string) (string, int) {
	t.Helper()
	ctx := context.Background()
	var stored string
	var stamp *int
	if err := service.store.Pool.QueryRow(ctx, `select markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&stored, &stamp); err != nil {
		t.Fatal(err)
	}
	if stamp == nil || *stamp != 12 {
		t.Fatalf("main stamped the stored version %v, want 12", stamp)
	}
	var stamped int
	if err := service.store.Pool.QueryRow(ctx, `
		select count(*) from document_blocks b
		join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1 and v.renderer_version = 12
	`, artifactID).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	return zzSum(stored), stamped
}

// zzTimedEditTry runs ops as one try of an edit request and answers its first owner-lock take,
// its commit's end, its time and its takes.
func zzTimedEditTry(t *testing.T, service *Service, artifactID string, ops []model.EditOp) (first, ended time.Time, took time.Duration, takes int) {
	t.Helper()
	taken := &zzTakes{}
	store.ZZOwnerLocked = taken.taken
	defer func() { store.ZZOwnerLocked = nil }()
	ctx := context.Background()
	started := time.Now()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joined, artifactID, ops, actor, nil); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, actor); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	ended = time.Now()
	if taken.first.IsZero() {
		t.Fatal("the write took no owner lock")
	}
	return taken.first, ended, ended.Sub(started), taken.takes
}

func TestZZMainHoldOfTheRenderer12Row(t *testing.T) {
	for _, paragraphs := range []int{200, deferBlockIndexBlocks - 1} {
		statements := &zzStatements{}
		database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements })
		artifactID := createDocument(t, database, "# First")
		service := newTestServiceOnTo(t, database, slog.New(slog.DiscardHandler))
		service.settle = time.Hour
		holdRoomsResident(t, service)
		seedServiceText(t, service, artifactID, zzRenderer12Markdown(paragraphs))
		settleBrowserWrite(t, service, artifactID)
		stored, stamped := zzStoredAt12(t, service, artifactID)
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			for _, block := range tree.Children {
				if block.Type == "paragraph" && len(block.Children) > 0 {
					block.Children[len(block.Children)-1].Text += " Edited."
				}
			}
			return tree
		})
		waitForLandedAppends(t, service, artifactID)
		statements.take()
		first, ended, took, takes := zzTimedEditTry(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted."}})
		kept := statements.take()
		written := latestVersionMarkdown(t, service, artifactID)
		if !strings.Contains(written, "Inserted.") || strings.Count(written, " Edited.") != paragraphs {
			t.Fatal("the insert and every edited paragraph were not stored")
		}
		var texts int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from document_block_texts
			where artifact_id = $1 and version = (select max(number) from artifact_versions where artifact_id = $1)
		`, artifactID).Scan(&texts); err != nil {
			t.Fatal(err)
		}
		var in []zzStatement
		var kinds [3]int
		for _, statement := range kept {
			if !statement.at.Before(first) && !statement.at.After(ended) {
				in = append(in, statement)
				kinds[statement.read]++
			}
		}
		fmt.Printf("ZZMAIN renderer-12 paragraphs=%d blocks_at_12=%d stored_sha256=%s written_sha256=%s texts_written=%d respell_first=%d respell_second=%d hold_ms=%.1f took_ms=%.1f takes=%d\n",
			paragraphs, stamped, stored, zzSum(written), texts, kinds[1], kinds[2], ms(ended.Sub(first)), ms(took), takes)
		fmt.Printf("ZZMAIN renderer-12-hold paragraphs=%d hold=1 statements=%d respell_first=%d respell_second=%d\n", paragraphs, len(in), kinds[1], kinds[2])
		for _, statement := range in {
			fmt.Printf("ZZMAIN renderer-12-stmt paragraphs=%d hold=1 at_ms=%.1f conn=%d respell_read=%d sql=%q\n", paragraphs, ms(statement.at.Sub(first)), statement.conn, statement.read, statement.head)
		}
	}
}
