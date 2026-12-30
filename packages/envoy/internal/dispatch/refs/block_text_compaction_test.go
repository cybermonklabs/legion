package refs

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestBlockTextCompactionKeepsTheRuleAndReadsEveryOriginalByte(t *testing.T) {
	t.Parallel()
	for _, delta := range []bool{false, true} {
		t.Run(fmt.Sprintf("delta=%v", delta), func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			createReferenceProject(t, tx, "WIND")
			createReferenceIssue(t, tx, "WIND-1", "WIND")
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
			type block struct {
				id, text string
				shorten  bool
				later    bool
			}
			blocks := []block{
				{"long", strings.Repeat("日本語 café 🦊\r\n", 400), true, true},
				{"boundary", strings.Repeat("b", 4096), true, true},
				{"short", strings.Repeat("s", 4095), false, true},
				{"newest", strings.Repeat("n", 5000), false, false},
				{"missing", strings.Repeat("missing", 800), false, true},
				{"removed", strings.Repeat("r", 5000), true, true},
				{"restored", strings.Repeat("back", 1250), true, true},
				{"now-typed", strings.Repeat("plain", 1000), true, true},
			}
			for _, kind := range []string{"check", "requirement", "decision", "ask", "plan_task"} {
				blocks = append(blocks, block{kind, "::::" + kind + "{#long}\n" + strings.Repeat(kind, 1500) + "\n::::", kind == "plan_task", true})
			}
			var markdown strings.Builder
			markdown.WriteString("# Préface 🦊\n\n")
			for _, b := range blocks {
				if b.id != "missing" {
					markdown.WriteString(b.text + "\n\n")
				}
			}
			whole := markdown.String()
			for version := 1; version <= 3; version++ {
				if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
					values ($1, $2, $3, '[]', now() - interval '13 hours')`, artifact, version, whole); err != nil {
					t.Fatal(err)
				}
			}
			if delta {
				encoded, _ := json.Marshal([]any{[]int{0, len(whole)}})
				if _, err := tx.Exec(ctx, `with form as (
					insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
					select id, 2, 2, $2::jsonb, sha256(convert_to(markdown, 'UTF8')), octet_length(markdown)
					from artifact_versions where artifact_id = $1 and number = 1 returning version_id)
					update artifact_versions v set markdown = null from form f where v.id = f.version_id`, artifact, string(encoded)); err != nil {
					t.Fatal(err)
				}
			}
			for _, b := range blocks {
				if _, err := tx.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
					values ($1, $2, 1, $3)`, artifact, b.id, b.text); err != nil {
					t.Fatal(err)
				}
				if b.later {
					var next *string
					if b.id != "removed" && b.id != "restored" && b.id != "check" {
						next = new(":::check{#" + b.id + "}\nnew\n:::")
					}
					if _, err := tx.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
						values ($1, $2, 2, $3)`, artifact, b.id, next); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := tx.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
				select artifact_id, block_id, 3, kept_text from document_block_text_store where artifact_id = $1 and block_id = 'restored' and version = 1`, artifact); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			paused, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
			if err != nil || !paused.Paused || paused.Shortened != 0 {
				t.Fatalf("default pause: %+v, %v", paused, err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = false`); err != nil {
				t.Fatal(err)
			}
			var cursor BlockTextCompactionCursor
			shortened := int64(0)
			for batches := 0; ; batches++ {
				if batches > 100 {
					t.Fatal("compaction did not reach the end")
				}
				batch, err := CompactBlockTextsBatch(ctx, database.Pool, cursor)
				if err != nil {
					t.Fatal(err)
				}
				shortened += batch.Shortened
				if batch.VersionBytes > blockTextCompactionDefaults.versionBytes {
					t.Errorf("batch rebuilt %d bytes, limit %d", batch.VersionBytes, blockTextCompactionDefaults.versionBytes)
				}
				cursor = batch.Next
				if batch.Done {
					break
				}
			}
			wantShortened := int64(0)
			for _, b := range blocks {
				var kept *string
				var marked, present bool
				var got, hash, opening string
				if err := database.Pool.QueryRow(ctx, `select b.kept_text, b.shortened_version is not null,
					h.present, h.text, h.text_sha256, h.opening from document_block_texts b
					join document_block_history h using (artifact_id, block_id, version)
					where b.artifact_id = $1 and b.block_id = $2 and b.version = 1`, artifact, b.id).
					Scan(&kept, &marked, &present, &got, &hash, &opening); err != nil {
					t.Fatal(err)
				}
				if b.shorten {
					wantShortened++
				}
				if (kept == nil) != b.shorten || marked != b.shorten || !present || got != b.text ||
					hash != fmt.Sprintf("%x", sha256.Sum256([]byte(b.text))) || opening != string([]rune(b.text)[:min(300, len([]rune(b.text)))]) {
					t.Errorf("%s: kept=%v marked=%v present=%v bytes=%d, want shorten=%v and %d original bytes", b.id, kept != nil, marked, present, len(got), b.shorten, len(b.text))
				}
			}
			if shortened != wantShortened {
				t.Errorf("shortened %d rows, want %d", shortened, wantShortened)
			}
			var removals int
			var returned bool
			if err := database.Pool.QueryRow(ctx, `select count(*) filter (where h.version = 2 and not h.present and h.text is null),
				coalesce(bool_or(h.version = 3 and h.text = repeat('back', 1250) and b.kept_text = h.text), false)
				from document_block_history h join document_block_texts b using (artifact_id, block_id, version)
				where h.artifact_id = $1 and h.block_id in ('removed', 'restored')`, artifact).Scan(&removals, &returned); err != nil || removals != 2 || !returned {
				t.Errorf("after the pass %d of the two removals read as removed and the restored text stands whole=%v, %v", removals, returned, err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_text_compaction set paused = true`); err != nil {
				t.Fatal(err)
			}
			batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
			if err != nil || !batch.Paused || batch.Shortened != 0 {
				t.Errorf("pause after work: %+v, %v", batch, err)
			}
		})
	}
}
