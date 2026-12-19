package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// mergeWindowBaseCodeOwnersVersion adds merge_window_base_code_owners, the merge window's last read
// of each base branch's CODEOWNERS file, and copies each repository's read of its default branch's
// file from merge_window_code_owners into it.
const mergeWindowBaseCodeOwnersVersion = 20261219185157

// TestMigrationCopiesEachDefaultBranchsCodeOwners runs the shipped files: each read of
// merge_window_code_owners whose repository has a merge_window_repositories row becomes that
// repository's default branch's row, whole or unread as it was, at the head and time it was read,
// and one with no repository row, whose default branch no read gave, is not copied. The release
// before's statements of merge_window_code_owners (delivery's readCodeOwners and
// readWindowCodeOwners) still write and read that table, which the migration leaves as it was.
func TestMigrationCopiesEachDefaultBranchsCodeOwners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, mergeWindowBaseCodeOwnersVersion-1)
	read := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, seed := range []string{`
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'b2', '{}', $1), ('acme/gadgets', 'trunk', 't1', '{}', $1)`, `
		insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ('acme/widgets', 'b1', '.github/CODEOWNERS', 'skills/ @alice', '', $1),
			('acme/gadgets', 't1', '', '', 'GitHub answered no commit t1', $1),
			('acme/orphan', 'o1', 'CODEOWNERS', '* @bob', '', $1)`,
	} {
		if _, err := store.Pool.Exec(ctx, seed, read); err != nil {
			t.Fatalf("seed the reads: %v", err)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, mergeWindowBaseCodeOwnersVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", mergeWindowBaseCodeOwnersVersion, err)
	}
	rows, err := store.Pool.Query(ctx, `
		select concat_ws(' ', repo, base_ref, base_sha, path, content, unread) from merge_window_base_code_owners
		where read_at = $1 order by repo`, read)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := []string{"acme/gadgets trunk t1   GitHub answered no commit t1", "acme/widgets main b1 .github/CODEOWNERS skills/ @alice "}
	if err != nil || !slices.Equal(copied, want) {
		t.Fatalf("the rows copied are %q (%v); want %q", copied, err, want)
	}

	// The release before's own statements (delivery/window_code_owners.go).
	if _, err := store.Pool.Exec(ctx, `
		insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ('acme/widgets', 'b2', 'CODEOWNERS', '* @carol', '', clock_timestamp())
		on conflict (repo) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content,
			unread = excluded.unread, read_at = excluded.read_at
		where not (excluded.unread <> '' and merge_window_code_owners.unread = '' and merge_window_code_owners.base_sha = excluded.base_sha)`); err != nil {
		t.Fatalf("the release before's write: %v", err)
	}
	var path, content, unread string
	if err := store.Pool.QueryRow(ctx, `select path, content, unread from merge_window_code_owners where repo = 'acme/widgets'`).
		Scan(&path, &content, &unread); err != nil || path != "CODEOWNERS" || content != "* @carol" || unread != "" {
		t.Fatalf("the release before's read: %q %q unread %q (%v); want its write", path, content, unread, err)
	}
}
