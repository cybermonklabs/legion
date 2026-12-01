package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// artifactVersionsDeletedVersion is the migration that gives a file's version its tombstone:
// deleted_at, deleted_by, and the checks that hold a deleted version to both and to no bytes and
// no hash (INFRA-4892).
const artifactVersionsDeletedVersion = 20261201174845

// TestFileDeleteARowHoldsNoBytesOnceDeleted: two versions of a file stored before the migration,
// one holding its bytes in its row and one whose bytes are in the bucket, read live after it, and
// its census counts none. A tombstone's write, the bytes and the hash cleared in the statement
// that sets the mark, is taken, and the row keeps its number, its size and its type. Each write
// that would leave a deleted row holding bytes or a hash is refused by
// artifact_versions_deleted_holds_no_bytes (SQLSTATE 23514), whichever build sends it: the write
// an earlier build's backfill-files --restore makes of the bytes it read into a row whose content
// is null, a hash written back, a mark set on a version that keeps its hash, and an insert of a
// deleted version that holds bytes. A mark of one column without the other is refused by
// artifact_versions_deleted_together. No refused write changed either row.
func TestFileDeleteARowHoldsNoBytesOnceDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, artifactVersionsDeletedVersion-1)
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

	if got := censusCount(t, store, artifactVersionsDeletedVersion); got != 0 {
		t.Fatalf("census = %d, want 0: both columns are added null, so no stored version breaks either check", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, artifactVersionsDeletedVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", artifactVersionsDeletedVersion, err)
	}
	var live int
	if err := store.Pool.QueryRow(ctx, `
		select count(*) from artifact_versions where artifact_id = $1 and deleted_at is null and deleted_by is null
	`, artifactID).Scan(&live); err != nil {
		t.Fatalf("count the live versions: %v", err)
	}
	if live != 2 {
		t.Fatalf("%d of the 2 versions stored before the migration read live after it, want both", live)
	}

	// The tombstone of version 1: the bytes and the hash cleared where the mark is set.
	if _, err := store.Pool.Exec(ctx, `
		update artifact_versions set content = null, sha256 = null, deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		where id = $1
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
			select number, size, mime, content is not null, sha256 is not null, deleted_at is not null and deleted_by->>'id' = 'alice'
			from artifact_versions where id = $1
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
		what, statement, constraint string
		arguments                   []any
	}{
		{
			what:       "an earlier build's backfill-files --restore of the bytes it read before the delete",
			statement:  `update artifact_versions set content = $2 where id = $1 and content is null`,
			arguments:  []any{inRow, []byte("%PDF-1")},
			constraint: "artifact_versions_deleted_holds_no_bytes",
		},
		{
			what:       "a hash written back into the deleted version",
			statement:  `update artifact_versions set sha256 = encode(sha256('\x255044462d31'::bytea), 'hex') where id = $1`,
			arguments:  []any{inRow},
			constraint: "artifact_versions_deleted_holds_no_bytes",
		},
		{
			what:       "a mark set on a version that keeps its hash",
			statement:  `update artifact_versions set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`,
			arguments:  []any{inBucket},
			constraint: "artifact_versions_deleted_holds_no_bytes",
		},
		{
			what: "an insert of a deleted version that holds bytes",
			statement: `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, deleted_at, deleted_by)
				values ($1, 3, '\x00'::bytea, 'application/pdf', 1, encode(sha256('\x00'::bytea), 'hex'), now(), '{"kind":"user","id":"alice"}')`,
			arguments:  []any{artifactID},
			constraint: "artifact_versions_deleted_holds_no_bytes",
		},
		{
			what:       "deleted_at without deleted_by",
			statement:  `update artifact_versions set sha256 = null, deleted_at = now() where id = $1`,
			arguments:  []any{inBucket},
			constraint: "artifact_versions_deleted_together",
		},
		{
			what:       "deleted_by without deleted_at",
			statement:  `update artifact_versions set sha256 = null, deleted_by = '{"kind":"user","id":"alice"}' where id = $1`,
			arguments:  []any{inBucket},
			constraint: "artifact_versions_deleted_together",
		},
		{
			what:       "a deleted version's deleted_at cleared and its deleted_by kept",
			statement:  `update artifact_versions set deleted_at = null where id = $1`,
			arguments:  []any{inRow},
			constraint: "artifact_versions_deleted_together",
		},
	} {
		_, err := store.Pool.Exec(ctx, refused.statement, refused.arguments...)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23514" || refusal.ConstraintName != refused.constraint {
			t.Errorf("%s: %v, want SQLSTATE 23514 from %s", refused.what, err, refused.constraint)
		}
	}
	if got := read(inRow); got != tombstone {
		t.Errorf("version 1 after the refused writes = %+v, want its tombstone %+v", got, tombstone)
	}
	if got := read(inBucket); got != liveVersion {
		t.Errorf("version 2 after the refused writes = %+v, want it live with its hash, %+v", got, liveVersion)
	}
}
