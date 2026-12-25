package docs

// INFRA-7437 throwaway, never merged, on main: main's owner-lock hold for the renderer-12 row's
// write (TestJobRowAFirstWriteToADocumentStoredAtRenderer12 at the head), the same document seeded
// and respelled the same way, with main's own renderer stamping it 12, and the same insert as one
// edit request's try (zzEditTry), at the reduced and the full size (1,999 paragraphs: with the
// inserted block, as many blocks as a write indexes in its own request).

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func zzRenderer12Markdown(paragraphs int) string {
	var b strings.Builder
	for index := range paragraphs {
		fmt.Fprintf(&b, "Paragraph %d holds *emphasis* and plain words.\n\n", index+1)
	}
	return b.String()
}

func zzStoreAtRenderer12(t *testing.T, service *Service, artifactID string) int {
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
		t.Fatal(err)
	}
	want, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatal("the respelled version reads as another tree")
	}
	if _, err := tx.Exec(ctx, `update artifact_versions set markdown = replace(markdown, $2, $3), renderer_version = 12 where artifact_id = $1`, artifactID, from, to); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update document_block_texts set text = replace(text, $2, $3) where artifact_id = $1 and strpos(text, $2) > 0`, artifactID, from, to); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, `
		update document_blocks b set text_sha256 = encode(sha256(convert_to(t.text, 'UTF8')), 'hex')
		from document_block_texts t
		where b.artifact_id = $1 and t.artifact_id = b.artifact_id and t.block_id = b.block_id and t.version = b.changed_version and strpos(t.text, $2) > 0
	`, artifactID, to)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return int(tag.RowsAffected())
}

func TestZZMainHoldOfTheRenderer12Row(t *testing.T) {
	for _, paragraphs := range []int{200, deferBlockIndexBlocks - 1} {
		service, artifactID := zzService(t)
		holdRoomsResident(t, service)
		seedServiceText(t, service, artifactID, zzRenderer12Markdown(paragraphs))
		settleBrowserWrite(t, service, artifactID)
		respelled := zzStoreAtRenderer12(t, service, artifactID)
		hold, took, takes := zzEditTry(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted."}})
		if !strings.Contains(latestVersionMarkdown(t, service, artifactID), "Inserted.") {
			t.Fatal("the insert was not stored")
		}
		fmt.Printf("ZZMAIN renderer-12 paragraphs=%d blocks_at_12=%d hold_ms=%.1f took_ms=%.1f takes=%d\n", paragraphs, respelled, ms(hold), ms(took), takes)
	}
}
