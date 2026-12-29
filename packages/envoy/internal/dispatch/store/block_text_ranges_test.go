package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func blockRangeDocument(t *testing.T, s *Store, markdown string) string {
	t.Helper()
	ctx := t.Context()
	seedVersionCountIssue(t, ctx, s, "RANGE", "RANGE-1", 1)
	artifact := seedVersionCountArtifact(t, ctx, s, "RANGE", "RANGE-1", "notes", "doc", false)
	if _, err := s.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[]')`, artifact, markdown); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func markBlockRange(t *testing.T, s *Store, artifact, block, value, prefix string) {
	t.Helper()
	if _, err := s.Pool.Exec(t.Context(), `
		insert into document_block_texts (artifact_id, block_id, version, kept_text,
			shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version)
		values ($1, $2, 1, null, $3, $4, $5, left($6, 300), 1)
		on conflict (artifact_id, block_id, version) do update set
			kept_text = null, shortened_offset = excluded.shortened_offset,
			shortened_length = excluded.shortened_length, shortened_sha256 = excluded.shortened_sha256,
			shortened_opening = excluded.shortened_opening, shortened_version = excluded.shortened_version`,
		artifact, block, len(prefix)+1, len(value), fmt.Sprintf("%x", sha256.Sum256([]byte(value))), value); err != nil {
		t.Fatalf("store a shortened block: %v", err)
	}
}

func TestShortenedBlockHistoryChecksVersionBytes(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"whole", "changes"} {
		t.Run("a version stored "+form, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s := openTestStore(t)
			prefix := "# Préface 🦊\r\n\r\n"
			value := strings.Repeat("日本語, café 🦊\r\n", 400)
			artifact := blockRangeDocument(t, s, prefix+value+"\nend")
			if form == "changes" {
				storeFirstVersionAsChanges(t, s, artifact, prefix, value)
			}
			markBlockRange(t, s, artifact, "long", value, prefix)
			if _, err := s.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
				values ($1, 'removed', 1, null)`, artifact); err != nil {
				t.Fatal(err)
			}
			var present bool
			var got, hash, opening string
			if err := s.Pool.QueryRow(ctx, `select present, text, text_sha256, opening from document_block_history
				where artifact_id = $1 and block_id = 'long'`, artifact).Scan(&present, &got, &hash, &opening); err != nil {
				t.Fatal(err)
			}
			if !present || got != value || hash != fmt.Sprintf("%x", sha256.Sum256([]byte(value))) || opening != string([]rune(value)[:300]) {
				t.Errorf("shortened block: present=%v, bytes=%d, hash=%q, opening=%q; want the original bytes and metadata", present, len(got), hash, opening)
			}
			var removed *string
			if err := s.Pool.QueryRow(ctx, `select present, text from document_block_history
				where artifact_id = $1 and block_id = 'removed'`, artifact).Scan(&present, &removed); err != nil || present || removed != nil {
				t.Errorf("removed block: present=%v, text=%v, err=%v", present, removed, err)
			}
			for _, query := range []string{"select text from document_block_texts", "select t.text from document_block_texts t", "select text from document_block_text_store"} {
				if _, err := s.Pool.Exec(ctx, query); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
					t.Errorf("%s: %v, want undefined_column", query, err)
				}
			}
			if _, err := s.Pool.Exec(ctx, `update artifact_versions v set markdown = 'damaged' where v.artifact_id = $1
				and v.number = (select max(number) from artifact_versions where artifact_id = $1)`, artifact); err != nil {
				t.Fatal(err)
			}
			if err := s.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1 and block_id = 'long'`, artifact).Scan(&got); !ReadSQLState(err).Is(pgerrcode.DataCorrupted) {
				t.Errorf("read damaged version: %v, want data_corrupted", err)
			}
			if err := s.Pool.QueryRow(ctx, `select text_sha256, opening from document_block_history where artifact_id = $1 and block_id = 'long'`, artifact).Scan(&hash, &opening); err != nil {
				t.Errorf("metadata rebuilt the damaged version: %v", err)
			}
			if err := s.Pool.QueryRow(ctx, `select document_block_history_text($1, 999, 1, 1, 'wrong')`, artifact).Scan(&got); !ReadSQLState(err).Is(pgerrcode.DataCorrupted) {
				t.Errorf("read a missing version: %v, want data_corrupted", err)
			}
		})
	}
}

func storeFirstVersionAsChanges(t *testing.T, s *Store, artifact, prefix, value string) {
	t.Helper()
	next := value + "\nend"
	if _, err := s.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, $2, '[]')`, artifact, next); err != nil {
		t.Fatal(err)
	}
	tag, err := s.Pool.Exec(t.Context(), `with form as (
			insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
			select v.id, 2, 2, jsonb_build_array($2::text, jsonb_build_array(0, $3::int)),
			       sha256(convert_to(v.markdown, 'UTF8')), octet_length(v.markdown)
			from artifact_versions v where v.artifact_id = $1 and v.number = 1 returning version_id)
		update artifact_versions v set markdown = null from form f where v.id = f.version_id`, artifact, prefix, len(next))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version 1 as changes: %d rows, %v", tag.RowsAffected(), err)
	}
}

func TestPreviousBlockTextWritesClearShortening(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	value := strings.Repeat("original ", 600)
	artifact := blockRangeDocument(t, s, value)
	for _, c := range []struct {
		name string
		text *string
	}{{"new", new("replacement")}, {"same", &value}, {"removed", nil}} {
		t.Run(c.name, func(t *testing.T) {
			markBlockRange(t, s, artifact, c.name, value, "")
			if _, err := s.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
				values ($1, $2, 1, $3) on conflict (artifact_id, block_id, version)
				do update set kept_text = excluded.kept_text`, artifact, c.name, c.text); err != nil {
				t.Fatal(err)
			}
			var marked bool
			if err := s.Pool.QueryRow(ctx, `select shortened_offset is not null or shortened_length is not null
				or shortened_sha256 is not null or shortened_opening is not null or shortened_version is not null
				from document_block_texts where artifact_id = $1 and block_id = $2`, artifact, c.name).Scan(&marked); err != nil || marked {
				t.Errorf("rewrite left a mark: %v, %v", marked, err)
			}
			var present bool
			var got *string
			if err := s.Pool.QueryRow(ctx, `select present, text from document_block_history where artifact_id = $1 and block_id = $2`, artifact, c.name).Scan(&present, &got); err != nil {
				t.Fatal(err)
			}
			if present != (c.text != nil) || (got == nil) != (c.text == nil) || got != nil && *got != *c.text {
				t.Errorf("rewrite reads present=%v text=%v, want %v", present, got, c.text)
			}
		})
	}
	markBlockRange(t, s, artifact, "unrelated", value, "")
	if _, err := s.Pool.Exec(ctx, `update document_block_texts set block_id = block_id where artifact_id = $1 and block_id = 'unrelated'`, artifact); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := s.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1 and block_id = 'unrelated'`, artifact).Scan(&got); err != nil || got != value {
		t.Errorf("an update of another column removed the shortening: %v", err)
	}
}

func TestBlockTextVersionKeyProtectsOnlyNeededVersions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	artifact := blockRangeDocument(t, s, "whole")
	markBlockRange(t, s, artifact, "block", "whole", "")
	if _, err := s.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, artifact); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("delete the needed version: %v, want foreign_key_violation", err)
	}
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, artifact); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact)
		return err
	}); err != nil {
		t.Errorf("delete the versions then their document: %v", err)
	}
	var rows int
	if err := s.Pool.QueryRow(context.Background(), `select count(*) from document_block_texts where artifact_id = $1`, artifact).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("deleted document left %d block rows: %v", rows, err)
	}
}

func TestBlockTextRangesAreCompleteAndHaveNoWholeText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	artifact := blockRangeDocument(t, s, "whole")
	for mask := range 32 {
		for _, whole := range []bool{false, true} {
			values := []any{1, 5, fmt.Sprintf("%x", sha256.Sum256([]byte("whole"))), "whole", 1}
			for i := range values {
				if mask&(1<<i) == 0 {
					values[i] = nil
				}
			}
			var kept any
			if whole {
				kept = "whole"
			}
			_, err := s.Pool.Exec(ctx, `insert into document_block_texts
				(artifact_id, block_id, version, kept_text, shortened_offset, shortened_length,
				 shortened_sha256, shortened_opening, shortened_version)
				values ($1, $2, 1, $3, $4, $5, $6, $7, $8)`,
				artifact, fmt.Sprintf("%d-%v", mask, whole), kept, values[0], values[1], values[2], values[3], values[4])
			allowed := mask == 0 || mask == 31 && !whole
			if allowed && err != nil {
				t.Errorf("mask=%05b whole=%v: %v", mask, whole, err)
			}
			if !allowed && !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				t.Errorf("mask=%05b whole=%v: %v, want check_violation", mask, whole, err)
			}
		}
	}
}

func TestPreviousVersionWritesRecordWhenBlockTextsBecomeOwed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	artifact := blockRangeDocument(t, s, "first")
	var marked bool
	if err := s.Pool.QueryRow(ctx, `select coalesce(d.texts_written_at = v.created_at, false)
		from document_block_versions d join artifact_versions v on v.artifact_id = d.artifact_id
		where d.artifact_id = $1`, artifact).Scan(&marked); err != nil || !marked {
		t.Errorf("first version left no text timestamp: marked=%v, err=%v", marked, err)
	}
	if _, err := s.Pool.Exec(ctx, `update document_block_versions
		set texts_written_at = now() - interval '16 hours', windows_owed_at = now() - interval '1 day'
		where artifact_id = $1`, artifact); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, 'second', '[]')`, artifact); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select coalesce(texts_written_at = now(), false)
			and windows_owed_at < now() - interval '23 hours' and version is null
			from document_block_versions where artifact_id = $1`, artifact).Scan(&marked)
	}); err != nil || !marked {
		t.Errorf("a previous-build version write did not refresh the text timestamp and preserve the owed time: marked=%v, err=%v", marked, err)
	}
}
