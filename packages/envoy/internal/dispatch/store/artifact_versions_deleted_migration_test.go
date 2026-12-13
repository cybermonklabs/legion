package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// artifactVersionDeletionsVersion is the migration that keeps a deleted version's mark in
// artifact_version_deletions, with the trigger that holds a marked version to no bytes and no hash.
const artifactVersionDeletionsVersion = 20261213072232

// TestFileDeleteARowHoldsNoBytesOnceDeleted: two versions of a file stored before the migration,
// one holding its bytes in its row and one whose bytes are in the bucket, read live after it. A
// tombstone's write, the bytes and the hash cleared and the mark inserted in one statement, is
// taken, and the row keeps its number, its size and its type. Each write that would give a marked
// row bytes or a hash is refused by the trigger artifact_versions_deletion_holds_no_bytes (SQLSTATE
// 23514), whichever build sends it: the exact write an earlier build's backfill-files --restore
// makes of the bytes it read into a row whose content is null, and a hash written back. A mark
// with no time or no actor is refused by the table's not-null columns (SQLSTATE 23502). No refused
// write changed either row, and the earlier restore still fills the unmarked row, the control.

func TestFileDeleteARowHoldsNoBytesOnceDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, artifactVersionDeletionsVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FILES', 'Files', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('FILES-1', 'FILES', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
	`); err != nil {
		t.Fatalf("seed an issue: %v", err)
	}
	var artifactID string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('FILES-1', 'FILES', 'report-pdf', 'report.pdf', 'file', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the issue's file: %v", err)
	}
	// inRow holds its bytes in its row, as an upload with no bucket writes it; inBucket holds its
	// hash alone, as an upload to the bucket or the backfill leaves it.
	var inRow, inBucket string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1, 1, '\x255044462d31'::bytea, 'application/pdf', 6, encode(sha256('\x255044462d31'::bytea), 'hex'))
		returning id::text
	`, artifactID).Scan(&inRow); err != nil {
		t.Fatalf("seed version 1, its bytes in its row: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, mime, size, sha256)
		values ($1, 2, 'application/pdf', 7, encode(sha256('\x255044462d312e'::bytea), 'hex'))
		returning id::text
	`, artifactID).Scan(&inBucket); err != nil {
		t.Fatalf("seed version 2, its bytes in the bucket: %v", err)
	}

	if err := store.migrate(ctx, migrationsThrough(t, artifactVersionDeletionsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", artifactVersionDeletionsVersion, err)
	}
	var live int
	if err := store.Pool.QueryRow(ctx, `
		select count(*) from artifact_versions v where v.artifact_id = $1
			and not exists (select from artifact_version_deletions d where d.version_id = v.id)
	`, artifactID).Scan(&live); err != nil {
		t.Fatalf("count the live versions: %v", err)
	}
	if live != 2 {
		t.Fatalf("%d of the 2 versions stored before the migration read live after it, want both", live)
	}

	if _, err := store.Pool.Exec(ctx, `
		with cleared as (
			update artifact_versions set content = null, sha256 = null where id = $1 returning id
		)
		insert into artifact_version_deletions (version_id, deleted_at, deleted_by)
		select id, '2026-12-13T07:00:00Z'::timestamptz, '{"kind":"user","id":"alice"}'::jsonb from cleared
	`, inRow); err != nil {
		t.Fatalf("write version 1's tombstone: %v", err)
	}
	type row struct {
		number, size  int
		mime          string
		bytes, hashed bool
		deleted       bool
	}
	read := func(id string) row {
		t.Helper()
		var r row
		if err := store.Pool.QueryRow(ctx, `
			select v.number, v.size, v.mime, v.content is not null, v.sha256 is not null,
				coalesce(d.deleted_at = '2026-12-13T07:00:00Z'::timestamptz
					and d.deleted_by = '{"kind":"user","id":"alice"}'::jsonb, false)
			from artifact_versions v left join artifact_version_deletions d on d.version_id = v.id where v.id = $1
		`, id).Scan(&r.number, &r.size, &r.mime, &r.bytes, &r.hashed, &r.deleted); err != nil {
			t.Fatalf("read version %s: %v", id, err)
		}
		return r
	}
	tombstone, liveVersion := row{number: 1, size: 6, mime: "application/pdf", deleted: true}, row{number: 2, size: 7, mime: "application/pdf", hashed: true}
	if got := read(inRow); got != tombstone {
		t.Fatalf("version 1 after its tombstone = %+v, want %+v: its number, size and type kept, no bytes, no hash, the mark set", got, tombstone)
	}

	for _, refused := range []struct {
		what, statement string
		arguments       []any
	}{
		{
			what:      "an earlier build's backfill-files --restore of the bytes it read before the delete",
			statement: `update artifact_versions set content = $2 where id = $1 and content is null`,
			arguments: []any{inRow, []byte("%PDF-1")},
		},
		{
			what:      "a hash written back into the deleted version",
			statement: `update artifact_versions set sha256 = encode(sha256('\x255044462d31'::bytea), 'hex') where id = $1`,
			arguments: []any{inRow},
		},
	} {
		_, err := store.Pool.Exec(ctx, refused.statement, refused.arguments...)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23514" {
			t.Errorf("%s: %v, want SQLSTATE 23514", refused.what, err)
		}
	}
	if got := read(inRow); got != tombstone {
		t.Errorf("version 1 after the refused writes = %+v, want its tombstone %+v", got, tombstone)
	}
	if got := read(inBucket); got != liveVersion {
		t.Errorf("version 2 after the refused writes = %+v, want it live with its hash, %+v", got, liveVersion)
	}

	for _, refused := range []struct {
		what, statement string
		arguments       []any
	}{
		{
			what:      "deleted_at without deleted_by",
			statement: `insert into artifact_version_deletions (version_id, deleted_at) values ($1, now())`,
			arguments: []any{inBucket},
		},
		{
			what:      "deleted_by without deleted_at",
			statement: `insert into artifact_version_deletions (version_id, deleted_by) values ($1, '{"kind":"user","id":"alice"}')`,
			arguments: []any{inBucket},
		},
		{
			what:      "a deleted version's deleted_at cleared and its deleted_by kept",
			statement: `update artifact_version_deletions set deleted_at = null where version_id = $1`,
			arguments: []any{inRow},
		},
	} {
		_, err := store.Pool.Exec(ctx, refused.statement, refused.arguments...)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23502" {
			t.Errorf("%s: %v, want SQLSTATE 23502", refused.what, err)
		}
	}
	if got := read(inRow); got != tombstone {
		t.Errorf("version 1 after the refused mark writes = %+v, want its tombstone %+v", got, tombstone)
	}
	restored, err := store.Pool.Exec(ctx, `update artifact_versions set content = $2 where id = $1 and content is null`,
		inBucket, []byte("%PDF-1."))
	if err != nil || restored.RowsAffected() != 1 {
		t.Fatalf("an earlier build's restore of an unmarked row: %v (%d rows), want one restored row", err, restored.RowsAffected())
	}
	liveVersion.bytes = true
	if got := read(inBucket); got != liveVersion {
		t.Errorf("version 2 after the unmarked restore = %+v, want %+v", got, liveVersion)
	}
}
