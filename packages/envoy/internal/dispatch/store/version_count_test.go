package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// versionCountQuerier is what the version count checks read through: the pool, or a transaction.
type versionCountQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// versionCountRow reads an artifact's row of artifact_version_counts, nil where it has none,
// alongside its live count(*) from artifact_versions.
func versionCountRow(t *testing.T, ctx context.Context, q versionCountQuerier, artifactID string) (kept *int, live int) {
	t.Helper()
	if err := q.QueryRow(ctx, `
		select (select kept.version_count from artifact_version_counts kept where kept.artifact_id = a.id),
		       (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
		from artifacts a
		where a.id = $1::uuid
	`, artifactID).Scan(&kept, &live); err != nil {
		t.Fatalf("read the stored version count and live count for %s: %v", artifactID, err)
	}
	return kept, live
}

// requireVersionCountEqualsLive holds the artifact to a row of artifact_version_counts equal to
// its live count(*), and that count to want.
func requireVersionCountEqualsLive(t *testing.T, ctx context.Context, q versionCountQuerier, artifactID, what string, want int) {
	t.Helper()
	kept, live := versionCountRow(t, ctx, q, artifactID)
	if live != want {
		t.Fatalf("%s: live count(*) = %d, want %d", what, live, want)
	}
	if kept == nil {
		t.Fatalf("%s: artifact_version_counts holds no row, want %d (live count(*))", what, live)
	}
	if *kept != live {
		t.Fatalf("%s: artifact_version_counts.version_count = %d, want %d (live count(*))", what, *kept, live)
	}
}

// requireNoVersionCountRow holds the artifact to no row of artifact_version_counts, a count not
// stored yet that every reader counts with count(*), and that count to want.
func requireNoVersionCountRow(t *testing.T, ctx context.Context, q versionCountQuerier, artifactID, what string, want int) {
	t.Helper()
	kept, live := versionCountRow(t, ctx, q, artifactID)
	if live != want {
		t.Fatalf("%s: live count(*) = %d, want %d", what, live, want)
	}
	if kept != nil {
		t.Fatalf("%s: artifact_version_counts.version_count = %d, want no row, a count not stored yet (live count(*) %d)", what, *kept, live)
	}
}

// deleteVersionCountRow deletes the artifact's row of artifact_version_counts, which leaves it as
// an artifact whose versions were all written before the triggers existed and that the boot fill
// has not reached.
func deleteVersionCountRow(t *testing.T, ctx context.Context, s *Store, artifactID string) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `delete from artifact_version_counts where artifact_id = $1::uuid`, artifactID); err != nil {
		t.Fatalf("delete the row of artifact_version_counts of %s: %v", artifactID, err)
	}
}

// requireNoStoredVersionCountMissesAVersion holds every artifact of s, those of each earlier write
// among them, to no row of artifact_version_counts, a count not stored yet that every reader reads
// as count(*), or a row equal to count(*), and answers how many of them hold a row.
func requireNoStoredVersionCountMissesAVersion(t *testing.T, ctx context.Context, s *Store, what string) int {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		select a.slug, kept.version_count,
		       (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
		from artifacts a
		left join artifact_version_counts kept on kept.artifact_id = a.id
		order by a.slug
	`)
	if err != nil {
		t.Fatalf("%s: read every artifact's stored version count and count(*): %v", what, err)
	}
	defer rows.Close()
	stored := 0
	var wrong []string
	for rows.Next() {
		var slug string
		var kept *int
		var live int
		if err := rows.Scan(&slug, &kept, &live); err != nil {
			t.Fatalf("%s: scan an artifact's stored version count: %v", what, err)
		}
		if kept == nil {
			continue
		}
		stored++
		if *kept != live {
			wrong = append(wrong, fmt.Sprintf("%s: version_count=%d live=%d", slug, *kept, live))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: iterate every artifact's stored version count: %v", what, err)
	}
	if len(wrong) > 0 {
		t.Fatalf("%s: %d artifacts hold a row of artifact_version_counts that is not their count(*):\n%s", what, len(wrong), strings.Join(wrong, "\n"))
	}
	return stored
}

func seedVersionCountIssue(t *testing.T, ctx context.Context, s *Store, project, key string, number int) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
		on conflict (key) do nothing
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	if _, err := s.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}'::jsonb, 'U')
	`, key, project, number, "Issue "+key); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
}

func seedVersionCountArtifact(t *testing.T, ctx context.Context, s *Store, project, issueKey, slug, kind string, primary bool) string {
	t.Helper()
	var id string
	if err := s.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $3, $4, $5, '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text
	`, issueKey, project, slug, kind, primary).Scan(&id); err != nil {
		t.Fatalf("seed artifact %s/%s: %v", issueKey, slug, err)
	}
	return id
}

// insertFileVersion writes version $2 of the file $1 with no markdown. No row trigger of
// artifact_versions that writes a row per document fires for a version with no markdown (the
// document_search, block index, reference and issue search triggers name `new.markdown is not
// null`), so a second writer of the file waits on nothing but the file's row of
// artifact_version_counts.
const insertFileVersion = `
	insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
	values ($1::uuid, $2, '\x00'::bytea, 'application/octet-stream', 1, repeat('f', 64), '[]'::jsonb)`

// TestTheVersionCountEqualsTheLiveCountAfterEveryWriter holds P7 over every writer of
// artifact_versions: after each writer's SQL runs, the artifact's row of artifact_version_counts
// equals count(*), including updates that must leave the count unchanged, an artifact with no row
// filled by the boot fill, and a version written or deleted on an artifact with versions and no
// row. It holds the count to count(*) where two first writes of one artifact race, in each order
// their transactions can end in, where the boot fill races a write's first row both ways round,
// where the boot fill races the removal of an artifact of its batch both ways round, where a
// write of two artifacts, the later id first, closes a cycle of waits with the boot fill, and
// where a delete meets another writer's first row that is not committed yet; and the removal of an
// artifact to leaving no row. At each stop of the deploy between the count's two migrations
// (20261203071000 and 20261203071001), it writes documents and versions and holds every
// artifact's count to no row or count(*), and after the boot fill every artifact's row to
// count(*).
func TestTheVersionCountEqualsTheLiveCountAfterEveryWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, latestVersion)
	const project = "VCNT"
	const issueKey = "VCNT-1"
	seedVersionCountIssue(t, ctx, s, project, issueKey, 1)

	insertDocVersion := func(t *testing.T, artifactID string, number int, named bool, summary *string, docUpdateVersion *int64) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, named, summary, doc_update_version)
			values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]'::jsonb, $4, $5, $6)
		`, artifactID, number, fmt.Sprintf("# Version %d\n", number), named, summary, docUpdateVersion); err != nil {
			t.Fatalf("insert doc version %d: %v", number, err)
		}
	}
	// fileWithNoRow seeds a file of slug with versions 1 to versions, and deletes its row of
	// artifact_version_counts, as a file whose versions were all written before the triggers.
	fileWithNoRow := func(t *testing.T, slug string, versions int) string {
		t.Helper()
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, slug, "file", false)
		for number := 1; number <= versions; number++ {
			if _, err := s.Pool.Exec(ctx, insertFileVersion, id, number); err != nil {
				t.Fatalf("seed version %d of %s: %v", number, slug, err)
			}
		}
		deleteVersionCountRow(t, ctx, s, id)
		requireNoVersionCountRow(t, ctx, s.Pool, id, slug+" before the race", versions)
		return id
	}
	// startBehind runs sql on tx, the transaction of backend pid, in a goroutine, and waits until
	// that backend waits for a lock, failing t where the statement returns first. When t ends, it
	// ends the statement's context and waits for the goroutine. It answers the channel the
	// statement's error comes on.
	startBehind := func(t *testing.T, tx pgx.Tx, pid int32, what, sql string, args ...any) chan error {
		t.Helper()
		raceCtx, cancel := context.WithCancel(testwait.Context(t))
		var wg sync.WaitGroup
		t.Cleanup(func() {
			cancel()
			wg.Wait()
		})
		done := make(chan error, 1)
		wg.Go(func() {
			_, err := tx.Exec(raceCtx, sql, args...)
			done <- err
		})
		if returned := testwait.Until(t, what+" to wait for a lock", func() (bool, bool) {
			if len(done) == 1 {
				return true, true
			}
			return false, waitsForALock(t, s, pid)
		}); returned {
			t.Fatalf("%s returned before it waited for a lock: %v", what, <-done)
		}
		return done
	}
	// startFill runs FillVersionCounts in a goroutine and waits until a backend of the test's
	// database waits for a lock, failing t where the fill returns first: the fill reads through
	// the pool, so no pid names its backend. what names the lock the fill waits on. When t ends,
	// it ends the fill's context and waits for the goroutine. It answers the channel the fill's
	// error comes on.
	startFill := func(t *testing.T, what string) chan error {
		t.Helper()
		fillCtx, cancel := context.WithCancel(testwait.Context(t))
		var wg sync.WaitGroup
		t.Cleanup(func() {
			cancel()
			wg.Wait()
		})
		filled := make(chan error, 1)
		wg.Go(func() {
			_, err := FillVersionCounts(fillCtx, s.Pool)
			filled <- err
		})
		if ended := testwait.Until(t, "the fill's insert to wait on "+what, func() (bool, bool) {
			if len(filled) == 1 {
				return true, true
			}
			var waits bool
			if err := s.Pool.QueryRow(ctx, `
				select exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
				               where not l.granted and a.datname = current_database())
			`).Scan(&waits); err != nil {
				t.Fatalf("read whether a backend waits for a lock: %v", err)
			}
			return false, waits
		}); ended {
			t.Fatalf("FillVersionCounts ended before it waited on %s: %v", what, <-filled)
		}
		return filled
	}
	// endWrite commits tx where commit is true, else rolls it back.
	endWrite := func(t *testing.T, tx pgx.Tx, what string, commit bool) {
		t.Helper()
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", what, err)
			}
		} else if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back %s: %v", what, err)
		}
	}
	// requireRemovedLeavesNoRow holds the removed artifact id to no row of
	// artifact_version_counts: the delete of its artifacts row takes its row with it.
	requireRemovedLeavesNoRow := func(t *testing.T, id string) {
		t.Helper()
		var left bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from artifact_version_counts where artifact_id = $1::uuid)`, id).Scan(&left); err != nil {
			t.Fatalf("read whether the removed artifact's row is left: %v", err)
		}
		if left {
			t.Fatal("the removed artifact's row of artifact_version_counts is left, want it deleted with the artifact")
		}
	}

	t.Run("document upload", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "doc-upload", "doc", false)
		insertDocVersion(t, id, 1, true, new("Initial upload"), new(int64(1)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after first upload", 1)
		insertDocVersion(t, id, 2, true, new("Second upload"), new(int64(2)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after second upload", 2)
	})

	t.Run("edit settlement", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "edit-settle", "doc", false)
		insertDocVersion(t, id, 1, true, new("Base"), new(int64(1)))
		insertDocVersion(t, id, 2, false, nil, new(int64(4)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after edit settlement", 2)
	})

	t.Run("named version", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "named-ver", "doc", false)
		insertDocVersion(t, id, 1, true, new("Draft"), new(int64(1)))
		insertDocVersion(t, id, 2, true, new("Milestone"), new(int64(2)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after named version", 2)
	})

	t.Run("snapshot", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "snapshot-ver", "doc", false)
		insertDocVersion(t, id, 1, true, new("Base"), new(int64(1)))
		insertDocVersion(t, id, 2, true, new("Snapshot"), new(int64(3)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after snapshot", 2)
	})

	t.Run("new document", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "new-doc", "doc", false)
		requireNoVersionCountRow(t, ctx, s.Pool, id, "new document before first version", 0)
		insertDocVersion(t, id, 1, true, new("First"), new(int64(1)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "new document after first version", 1)
	})

	t.Run("issue create with spec", func(t *testing.T) {
		const specIssue = "VCNT-2"
		seedVersionCountIssue(t, ctx, s, project, specIssue, 2)
		id := seedVersionCountArtifact(t, ctx, s, project, specIssue, "spec", "doc", true)
		insertDocVersion(t, id, 1, true, new("Initial spec"), new(int64(1)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "issue create with spec", 1)
	})

	t.Run("file upload", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "file-upload", "file", false)
		for number := 1; number <= 2; number++ {
			if _, err := s.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
				values ($1::uuid, $2, $3, 'application/octet-stream', $4, $5, '[{"kind":"user","id":"alice"}]'::jsonb, true, $6, now())
			`, id, number, []byte("file-bytes"), 10, strings.Repeat("a", 64), fmt.Sprintf("File v%d", number)); err != nil {
				t.Fatalf("insert file version %d: %v", number, err)
			}
			requireVersionCountEqualsLive(t, ctx, s.Pool, id, fmt.Sprintf("after file upload v%d", number), number)
		}
	})

	// The removal's own statements (api's artifactRemovalClears, whose first deletes the versions,
	// then the delete of the artifact's row) remove a document that has versions and a row: the
	// delete of the versions stores the row's 0, and the delete of the artifact's row takes the row
	// with it (on delete cascade).
	t.Run("artifact removal", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "removal", "doc", false)
		for number := 1; number <= 3; number++ {
			insertDocVersion(t, id, number, number == 1, nil, new(int64(number)))
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "before removal", 3)
		if _, err := s.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1::uuid and number = 2`, id); err != nil {
			t.Fatalf("delete single version: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after single version delete", 2)
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the removal: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `delete from artifact_versions where artifact_id = $1::uuid`, id); err != nil {
			t.Fatalf("artifactRemovalClears delete: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, tx, id, "after artifactRemovalClears delete", 0)
		if _, err := tx.Exec(ctx, `delete from artifacts where id = $1::uuid`, id); err != nil {
			t.Fatalf("delete the removed artifact's row: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the removal: %v", err)
		}
		requireRemovedLeavesNoRow(t, id)
	})

	t.Run("COPY", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "copy-doc", "doc", false)
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin COPY tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		now := time.Now().UTC()
		rows := make([][]any, 0, 5)
		for number := 1; number <= 5; number++ {
			rows = append(rows, []any{
				uuid.New(), id, number, fmt.Sprintf("# Copy v%d\n", number), "[]", number == 1,
				now.Add(time.Duration(number) * time.Second),
			})
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artifact_versions"},
			[]string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at"},
			pgx.CopyFromRows(rows)); err != nil {
			t.Fatalf("CopyFrom artifact_versions: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit COPY tx: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after COPY", 5)
	})

	t.Run("multi-row insert", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "multi-row", "doc", false)
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named)
			select $1::uuid, v, '# Multi ' || v, 'text/markdown', '[{"kind":"user","id":"alice"}]'::jsonb, 'Version ' || v, v = 1
			from generate_series(1, 7) v
		`, id); err != nil {
			t.Fatalf("multi-row insert: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after multi-row insert", 7)
	})

	t.Run("update accepted_from", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "upd-accepted", "doc", false)
		insertDocVersion(t, id, 1, true, new("Accepted"), new(int64(1)))
		var commentID string
		if err := s.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}'::jsonb, 'Suggestion')
			returning id::text
		`, issueKey).Scan(&commentID); err != nil {
			t.Fatalf("seed comment: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `
			update artifact_versions set accepted_from = $3::uuid where artifact_id = $1::uuid and number = $2
		`, id, 1, commentID); err != nil {
			t.Fatalf("update accepted_from: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after update accepted_from", 1)
	})

	t.Run("update summary", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "upd-summary", "doc", false)
		insertDocVersion(t, id, 1, true, new("Before"), new(int64(1)))
		var commentID string
		if err := s.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}'::jsonb, 'Deleted suggestion')
			returning id::text
		`, issueKey).Scan(&commentID); err != nil {
			t.Fatalf("seed comment: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `
			update artifact_versions set summary = $3, renamed_by_delete = $4::uuid where artifact_id = $1::uuid and number = $2
		`, id, 1, "After delete", commentID); err != nil {
			t.Fatalf("update summary: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after update summary", 1)
	})

	t.Run("update content", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "upd-content", "file", false)
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named)
			values ($1::uuid, 1, '\x010203'::bytea, 'application/octet-stream', 3, $2, '[]'::jsonb, true)
		`, id, strings.Repeat("b", 64)); err != nil {
			t.Fatalf("insert file version: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `
			update artifact_versions set content = null where artifact_id = $1::uuid and number = 1
		`, id); err != nil {
			t.Fatalf("update content: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after update content", 1)
	})

	t.Run("an artifact with versions and no row filled by the boot fill", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "no-row-filled", "doc", false)
		for number := 1; number <= 3; number++ {
			insertDocVersion(t, id, number, number == 1, nil, new(int64(number)))
		}
		deleteVersionCountRow(t, ctx, s, id)
		if _, err := FillVersionCounts(ctx, s.Pool); err != nil {
			t.Fatalf("FillVersionCounts: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after fill", 3)
	})

	// An artifact with 3 versions and no row gets one more version, and its row stores 4, the
	// whole count(*), never the write's delta; then, its row deleted again, a delete of one
	// version stores 3.
	//
	// Negative control: artifact_versions_version_count with `delta` in place of the coalesce of
	// the value its insert stores fails this row with "after a version written to an artifact with
	// versions and no row: artifact_version_counts.version_count = 1, want 4 (live count(*))".
	t.Run("a first write of an artifact with versions and no row stores its whole count", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "first-write", "doc", false)
		for number := 1; number <= 3; number++ {
			insertDocVersion(t, id, number, number == 1, nil, new(int64(number)))
		}
		deleteVersionCountRow(t, ctx, s, id)
		requireNoVersionCountRow(t, ctx, s.Pool, id, "before the first write", 3)
		insertDocVersion(t, id, 4, false, nil, new(int64(4)))
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after a version written to an artifact with versions and no row", 4)
		deleteVersionCountRow(t, ctx, s, id)
		if _, err := s.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1::uuid and number = 4`, id); err != nil {
			t.Fatalf("delete version 4: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after a version deleted from an artifact with versions and no row", 3)
	})

	// Two first writes of a file with 2 versions and no row: the first inserts version 3 and holds
	// its transaction open, its trigger holding the row it stored, 3; the second inserts version 4,
	// and its trigger's insert waits on the first's row. The second's insert returns only once the
	// first has ended, so the first ends first, by its commit or its rollback, and the second then
	// ends by its own. Where the first commits, the second adds its 1 to the first's row; where the
	// first rolls back, the second stores its own count(*), which its statement read without the
	// first's version.
	for _, race := range []struct {
		name, slug                  string
		firstCommits, secondCommits bool
		want                        int
	}{
		{"two first writes: the first commits, then the second", "race-commit-commit", true, true, 4},
		{"two first writes: the first commits, then the second rolls back", "race-commit-rollback", true, false, 3},
		{"two first writes: the first rolls back, then the second commits", "race-rollback-commit", false, true, 3},
	} {
		t.Run(race.name, func(t *testing.T) {
			id := fileWithNoRow(t, race.slug, 2)
			first, _ := beginTitlesWrite(t, s, "the first write")
			if _, err := first.Exec(ctx, insertFileVersion, id, 3); err != nil {
				t.Fatalf("the first write's version 3: %v", err)
			}
			second, secondPID := beginTitlesWrite(t, s, "the second write")
			inserted := startBehind(t, second, secondPID, "the second write's version 4", insertFileVersion, id, 4)
			endWrite(t, first, "the first write", race.firstCommits)
			if err := testwait.Receive(t, "the second write's version 4", inserted); err != nil {
				t.Fatalf("the second write's version 4: %v", err)
			}
			endWrite(t, second, "the second write", race.secondCommits)
			requireVersionCountEqualsLive(t, ctx, s.Pool, id, race.name, race.want)
		})
	}

	// The boot fill meets a write's first row that is not committed yet: the write inserts version
	// 3 of a file with 2 versions and no row, its trigger holding the row it stored, 3, and the
	// fill's insert waits on that row. Where the write commits the fill then does nothing, and
	// where it rolls back the fill stores its own count, 2. The other file of the batch, which no
	// write holds, is filled.
	for _, race := range []struct {
		name   string
		commit bool
		want   int
	}{
		{"the fill waits on a write's first row, which commits", true, 3},
		{"the fill waits on a write's first row, which rolls back", false, 2},
	} {
		t.Run(race.name, func(t *testing.T) {
			suffix := "commits"
			if !race.commit {
				suffix = "rolls-back"
			}
			id := fileWithNoRow(t, "fill-waits-"+suffix, 2)
			other := fileWithNoRow(t, "fill-other-"+suffix, 1)
			writer, _ := beginTitlesWrite(t, s, "the version write")
			if _, err := writer.Exec(ctx, insertFileVersion, id, 3); err != nil {
				t.Fatalf("the write's version 3: %v", err)
			}
			filled := startFill(t, "the write's row")
			endWrite(t, writer, "the version write", race.commit)
			if err := testwait.Receive(t, "FillVersionCounts", filled); err != nil {
				t.Fatalf("FillVersionCounts: %v", err)
			}
			requireVersionCountEqualsLive(t, ctx, s.Pool, id, race.name, race.want)
			requireVersionCountEqualsLive(t, ctx, s.Pool, other, "the other file of the batch", 1)
		})
	}

	// The boot fill meets the removal of an artifact of its batch, open while the fill's insert
	// waits on it: the removal deletes the artifact's versions and then the artifact, as api's
	// removal does (artifactRemovalClears, whose first deletes the versions, then the delete of the
	// artifact's row), and then commits. Where the artifact has no version and no row, the delete
	// of its versions stores no row, the removal has deleted the artifact before the fill starts,
	// and the fill's insert waits on the artifact's row. Where it is a file with 2 versions and no
	// row, the delete of its versions stores its row, 0, the fill's insert waits on that row, and
	// the removal deletes the artifact while the insert waits. Once the removal commits, the
	// foreign key refuses the insert's row of the removed artifact, and the fill runs the batch
	// again: the removed artifact has no row, the other file of the batch is filled, and every
	// artifact's row equals its count(*).
	//
	// Negative control: FillVersionCounts with no retry of a batch the foreign key refuses fails
	// both rows with "FillVersionCounts: fill a batch of artifact_version_counts: ERROR: insert or
	// update on table "artifact_version_counts" violates foreign key constraint
	// "artifact_version_counts_artifact_id_fkey" (SQLSTATE 23503)".
	for _, race := range []struct {
		name, slug   string
		versions     int
		removedFirst bool
		waitsOn      string
	}{
		{"the fill waits on a removed artifact with no row", "fill-removed-no-row", 0, true, "the removed artifact's row"},
		{"the fill waits on the 0 row a removal's delete of the versions stored", "fill-removed-zero-row", 2, false, "the removal's 0 row"},
	} {
		t.Run(race.name, func(t *testing.T) {
			removed := fileWithNoRow(t, race.slug, race.versions)
			other := fileWithNoRow(t, race.slug+"-other", 1)
			removal, _ := beginTitlesWrite(t, s, "the removal")
			if _, err := removal.Exec(ctx, `delete from artifact_versions where artifact_id = $1::uuid`, removed); err != nil {
				t.Fatalf("the removal's delete of the versions: %v", err)
			}
			deleteArtifact := func() {
				t.Helper()
				if _, err := removal.Exec(ctx, `delete from artifacts where id = $1::uuid`, removed); err != nil {
					t.Fatalf("the removal's delete of the artifact: %v", err)
				}
			}
			if race.removedFirst {
				deleteArtifact()
			}
			filled := startFill(t, race.waitsOn)
			if !race.removedFirst {
				deleteArtifact()
			}
			endWrite(t, removal, "the removal", true)
			if err := testwait.Receive(t, "FillVersionCounts", filled); err != nil {
				t.Fatalf("FillVersionCounts: %v", err)
			}
			requireRemovedLeavesNoRow(t, removed)
			requireVersionCountEqualsLive(t, ctx, s.Pool, other, "the other file of the batch", 1)
			assertNoWrongVersionCount(t, ctx, s, race.name)
		})
	}

	// The boot fill meets a write of two files with no row that writes the later id first, as the
	// decisions step's conversion writes two documents in one transaction. The write inserts
	// version 2 of the later file, its trigger holding that file's row, and a third write holds
	// the row of a file between the two. The fill's insert stores the earlier file's row and waits
	// on the middle one's; the write then inserts version 2 of the earlier file, and its trigger
	// waits on the fill's row; the third write commits, and the fill's insert, which does nothing
	// for the middle file, waits on the later file's row the write holds. Each waits on the other,
	// and Postgres ends the fill's statement: the write's insert then goes on. The fill runs the
	// batch again once the write has committed, does nothing for the rows the writes stored, and
	// every row equals its count(*). A file of the batch that no write holds gets its row only from
	// the batch run again, since Postgres rolls back the ended statement whole.
	//
	// Postgres checks a waiter for a deadlock once, deadlock_timeout after its wait began, and
	// ends the statement of the first waiter whose check finds the cycle. So the fill's wait is
	// the one that closes the cycle, and the write's check must not find it: where the fill waited
	// first, its one check would run before a write slow to ask had closed the cycle, and the
	// write's check would then end the write. A role that may set deadlock_timeout (a superuser,
	// as CI's and Bazel's login is, and the pods' legion_test, which legion-testpg grants SET on
	// it) sets the write's to the longest Postgres takes, for its transaction alone, so the
	// write's check never runs while the test does. A role that may not, such as a pod's before
	// its test server restarts with that grant, commits the third write only once the write's
	// wait has lasted twice its deadlock_timeout on the server's clock, the second as a margin for
	// the write's backend to run its check: that path rests on the margin, the other on nothing.
	// Before the third write commits, a fourth transaction queues for a share lock on
	// artifact_version_counts, and the insert of the batch the fill runs again queues behind it,
	// so that batch goes on only once the write has committed: one that went on while the write's
	// insert had not yet stored the earlier file's row would store it first and close the cycle
	// again, with the fill waiting first.
	//
	// Negative controls: FillVersionCounts with no retry of a batch ended by a deadlock fails with
	// "FillVersionCounts: fill a batch of artifact_version_counts: ERROR: deadlock detected
	// (SQLSTATE 40P01)"; one that returns nil on that deadlock leaves the other file of the batch
	// with no row.
	t.Run("the fill deadlocked by a write of two files, the later id first, runs its batch again", func(t *testing.T) {
		ids := []string{
			fileWithNoRow(t, "fill-cycle-one", 1),
			fileWithNoRow(t, "fill-cycle-two", 1),
			fileWithNoRow(t, "fill-cycle-three", 1),
		}
		slices.Sort(ids)
		earlier, middle, later := ids[0], ids[1], ids[2]
		other := fileWithNoRow(t, "fill-cycle-other", 1)
		writer, writerPID := beginTitlesWrite(t, s, "the write of two files")
		var maySetDeadlockTimeout bool
		var writerDeadlockTimeout string
		if err := writer.QueryRow(ctx, `select has_parameter_privilege('deadlock_timeout', 'SET'), current_setting('deadlock_timeout')`).Scan(&maySetDeadlockTimeout, &writerDeadlockTimeout); err != nil {
			t.Fatalf("read whether the write may set its deadlock_timeout: %v", err)
		}
		if maySetDeadlockTimeout {
			if _, err := writer.Exec(ctx, `select set_config('deadlock_timeout', '2147483647ms', true)`); err != nil {
				t.Fatalf("set the write's deadlock_timeout: %v", err)
			}
		}
		if _, err := writer.Exec(ctx, insertFileVersion, later, 2); err != nil {
			t.Fatalf("the write's version 2 of the later file: %v", err)
		}
		third, _ := beginTitlesWrite(t, s, "the write of the middle file")
		if _, err := third.Exec(ctx, insertFileVersion, middle, 2); err != nil {
			t.Fatalf("the third write's version 2 of the middle file: %v", err)
		}
		filled := startFill(t, "the third write's row of the middle file")
		inserted := startBehind(t, writer, writerPID, "the write's version 2 of the earlier file", insertFileVersion, earlier, 2)
		if !maySetDeadlockTimeout {
			testwait.Until(t, "the write's wait to last twice its deadlock_timeout ("+writerDeadlockTimeout+")", func() (bool, bool) {
				if len(inserted) == 1 {
					t.Fatalf("the write's version 2 of the earlier file returned while the third write held the fill: %v", <-inserted)
				}
				var lasted bool
				if err := s.Pool.QueryRow(ctx, `
					select coalesce(bool_or(clock_timestamp() - waitstart > 2 * $2::interval), false)
					  from pg_locks
					 where pid = $1 and not granted
				`, writerPID, writerDeadlockTimeout).Scan(&lasted); err != nil {
					t.Fatalf("read how long the write has waited: %v", err)
				}
				return lasted, lasted
			})
		}
		holder, holderPID := beginTitlesWrite(t, s, "the hold of the batch the fill runs again")
		held := startBehind(t, holder, holderPID, "the share lock on artifact_version_counts", `lock table artifact_version_counts in share mode`)
		endWrite(t, third, "the write of the middle file", true)
		if err := testwait.Receive(t, "the write's version 2 of the earlier file", inserted); err != nil {
			t.Fatalf("the write's version 2 of the earlier file: %v; want the fill's statement, whose wait closed the cycle, ended in its place", err)
		}
		endWrite(t, writer, "the write of two files", true)
		if err := testwait.Receive(t, "the share lock on artifact_version_counts", held); err != nil {
			t.Fatalf("the share lock on artifact_version_counts: %v", err)
		}
		endWrite(t, holder, "the hold of the batch the fill runs again", false)
		if err := testwait.Receive(t, "FillVersionCounts", filled); err != nil {
			t.Fatalf("FillVersionCounts: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, earlier, "the earlier file of the cycle", 2)
		requireVersionCountEqualsLive(t, ctx, s.Pool, middle, "the middle file the third write held", 2)
		requireVersionCountEqualsLive(t, ctx, s.Pool, later, "the later file of the cycle", 2)
		requireVersionCountEqualsLive(t, ctx, s.Pool, other, "the other file of the batch, which only the batch run again stores", 1)
		assertNoWrongVersionCount(t, ctx, s, "after the fill's batch ran again")
	})

	// A write's first insert meets the boot fill's row that is not committed yet: the fill's own
	// statement, in a transaction held open, stores 2 for a file with 2 versions and no row; the
	// write inserts version 3, and its trigger's insert waits on the fill's row, then adds its 1
	// to it once the fill commits.
	t.Run("a write's first insert waits on the fill's row", func(t *testing.T) {
		id := fileWithNoRow(t, "write-waits-on-fill", 2)
		fill, _ := beginTitlesWrite(t, s, "the fill's batch")
		if _, err := fill.Exec(ctx, versionCountFillStatement, []string{id}); err != nil {
			t.Fatalf("the fill's insert: %v", err)
		}
		writer, writerPID := beginTitlesWrite(t, s, "the version write")
		inserted := startBehind(t, writer, writerPID, "the write's version 3", insertFileVersion, id, 3)
		endWrite(t, fill, "the fill's batch", true)
		if err := testwait.Receive(t, "the write's version 3", inserted); err != nil {
			t.Fatalf("the write's version 3: %v", err)
		}
		endWrite(t, writer, "the version write", true)
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "a write's first insert that waited on the fill's row", 3)
	})

	// A delete of version 1 of a file with 3 versions and no row, while another write's first
	// insert, of version 4, holds the row it stored, 4: the delete's trigger, which read no row,
	// inserts too, waits on the write's row, and takes its 1 away from it once the write commits.
	// An update in its place would have found no row, and the count would keep the deleted
	// version.
	t.Run("a delete beside another write's first row", func(t *testing.T) {
		id := fileWithNoRow(t, "delete-beside-first-row", 3)
		writer, _ := beginTitlesWrite(t, s, "the version write")
		if _, err := writer.Exec(ctx, insertFileVersion, id, 4); err != nil {
			t.Fatalf("the write's version 4: %v", err)
		}
		deleter, deleterPID := beginTitlesWrite(t, s, "the version delete")
		deleted := startBehind(t, deleter, deleterPID, "the delete of version 1",
			`delete from artifact_versions where artifact_id = $1::uuid and number = 1`, id)
		endWrite(t, writer, "the version write", true)
		if err := testwait.Receive(t, "the delete of version 1", deleted); err != nil {
			t.Fatalf("the delete of version 1: %v", err)
		}
		endWrite(t, deleter, "the version delete", true)
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "a delete beside another write's first row", 3)
	})

	// These rows run on a database of their own, moved through the count's migrations one at a
	// time, as the runner commits them while the release before serves. Each stop writes on the
	// schema as it stands there, and each check reads every artifact, the earlier stop's too.
	t.Run("every stop of the deploy", func(t *testing.T) {
		d := openMigratedTestStore(t, versionCountTableVersion)
		const stopProject = "VSTOP"
		const stopIssue = "VSTOP-1"
		seedVersionCountIssue(t, ctx, d, stopProject, stopIssue, 1)
		insertVersion := func(t *testing.T, artifactID string, number int) {
			t.Helper()
			if _, err := d.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1::uuid, $2, $3, '[]'::jsonb)
			`, artifactID, number, fmt.Sprintf("# Version %d\n", number)); err != nil {
				t.Fatalf("insert version %d of %s: %v", number, artifactID, err)
			}
		}
		deleteVersion := func(t *testing.T, artifactID string, number int) {
			t.Helper()
			if _, err := d.Pool.Exec(ctx, `
				delete from artifact_versions where artifact_id = $1::uuid and number = $2
			`, artifactID, number); err != nil {
				t.Fatalf("delete version %d of %s: %v", number, artifactID, err)
			}
		}

		var written, deleted, untouched string
		if !t.Run("after 20261203071000 alone no write stores a row", func(t *testing.T) {
			written = seedVersionCountArtifact(t, ctx, d, stopProject, stopIssue, "table-written", "doc", false)
			deleted = seedVersionCountArtifact(t, ctx, d, stopProject, stopIssue, "table-deleted", "doc", false)
			untouched = seedVersionCountArtifact(t, ctx, d, stopProject, stopIssue, "table-untouched", "doc", false)
			for number := 1; number <= 3; number++ {
				insertVersion(t, written, number)
				insertVersion(t, deleted, number)
				insertVersion(t, untouched, number)
			}
			deleteVersion(t, written, 2)
			if stored := requireNoStoredVersionCountMissesAVersion(t, ctx, d, "after 20261203071000"); stored != 0 {
				t.Fatalf("after 20261203071000 alone %d artifacts hold a row of artifact_version_counts, want none, so every reader counts with count(*)", stored)
			}
		}) {
			return
		}

		if !t.Run("after 20261203071001 a version write stores the whole count and adds to a row", func(t *testing.T) {
			migrateAbove(t, d, versionCountTableVersion, versionCountTriggersVersion)
			triggered := seedVersionCountArtifact(t, ctx, d, stopProject, stopIssue, "triggers-new", "doc", false)
			requireNoVersionCountRow(t, ctx, d.Pool, triggered, "a new artifact after 20261203071001", 0)
			insertVersion(t, triggered, 1)
			insertVersion(t, triggered, 2)
			requireVersionCountEqualsLive(t, ctx, d.Pool, triggered, "the versions of a new artifact after 20261203071001", 2)
			deleteVersion(t, triggered, 1)
			requireVersionCountEqualsLive(t, ctx, d.Pool, triggered, "a version deleted from a row after 20261203071001", 1)
			insertVersion(t, written, 4)
			requireVersionCountEqualsLive(t, ctx, d.Pool, written, "a version written to an artifact with no row after 20261203071001", 3)
			deleteVersion(t, deleted, 3)
			requireVersionCountEqualsLive(t, ctx, d.Pool, deleted, "a version deleted from an artifact with no row after 20261203071001", 2)
			requireNoVersionCountRow(t, ctx, d.Pool, untouched, "an artifact no write has counted after 20261203071001", 3)
			requireNoStoredVersionCountMissesAVersion(t, ctx, d, "after 20261203071001")
		}) {
			return
		}

		if _, err := FillVersionCounts(ctx, d.Pool); err != nil {
			t.Fatalf("FillVersionCounts after 20261203071001: %v", err)
		}
		assertNoWrongVersionCount(t, ctx, d, "after the boot fill")
	})
}

// assertNoWrongVersionCount holds every artifact of s to a row of artifact_version_counts equal to
// its count(*).
func assertNoWrongVersionCount(t *testing.T, ctx context.Context, s *Store, what string) {
	t.Helper()
	var total int
	if err := s.Pool.QueryRow(ctx, `select count(*) from artifacts`).Scan(&total); err != nil {
		t.Fatalf("%s: count artifacts: %v", what, err)
	}
	if total == 0 {
		t.Fatalf("%s: loaded 0 artifacts, want at least 1", what)
	}
	rows, err := s.Pool.Query(ctx, `
		select a.id::text, a.slug, kept.version_count,
		       (select count(*)::integer from artifact_versions v where v.artifact_id = a.id) as live
		from artifacts a
		left join artifact_version_counts kept on kept.artifact_id = a.id
		where kept.version_count is distinct from (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
		order by a.id
		limit 10
	`)
	if err != nil {
		t.Fatalf("%s: check artifact_version_counts against count(*): %v", what, err)
	}
	defer rows.Close()
	var bad []string
	for rows.Next() {
		var id, slug string
		var kept *int
		var live int
		if err := rows.Scan(&id, &slug, &kept, &live); err != nil {
			t.Fatalf("%s: scan mismatched row: %v", what, err)
		}
		keptText := "no row"
		if kept != nil {
			keptText = fmt.Sprintf("%d", *kept)
		}
		bad = append(bad, fmt.Sprintf("%s (%s): version_count=%s live=%d", id, slug, keptText, live))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: iterate mismatched rows: %v", what, err)
	}
	if len(bad) > 0 {
		t.Fatalf("%s: %d of %d artifacts have no row of artifact_version_counts or a wrong one (showing up to 10):\n%s",
			what, len(bad), total, strings.Join(bad, "\n"))
	}
}

// TestNoArtifactIsLeftWithAWrongVersionCount holds P7 across the boot fill and every trigger-off
// SQL loader in the repository (asof_corpus_derive.test.sql and coverage_corpus.sql): after each
// finishes, every artifact has a row of artifact_version_counts equal to count(*) (never
// missing, never 0 when versions exist, and never stale).
func TestNoArtifactIsLeftWithAWrongVersionCount(t *testing.T) {
	t.Parallel()

	t.Run("boot fill", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s := openMigratedTestStore(t, latestVersion)
		seedVersionCountIssue(t, ctx, s, "BOOTF", "BOOTF-1", 1)

		empty := seedVersionCountArtifact(t, ctx, s, "BOOTF", "BOOTF-1", "empty", "doc", false)
		single := seedVersionCountArtifact(t, ctx, s, "BOOTF", "BOOTF-1", "single", "doc", false)
		five := seedVersionCountArtifact(t, ctx, s, "BOOTF", "BOOTF-1", "five", "doc", false)
		sparse := seedVersionCountArtifact(t, ctx, s, "BOOTF", "BOOTF-1", "sparse", "doc", false)

		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 1, '# single', '[]'::jsonb)
		`, single); err != nil {
			t.Fatalf("seed single: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select $1::uuid, n, '# v' || n, '[]'::jsonb from generate_series(1, 5) n
		`, five); err != nil {
			t.Fatalf("seed five: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 1, '# v1', '[]'::jsonb), ($1::uuid, 3, '# v3', '[]'::jsonb)
		`, sparse); err != nil {
			t.Fatalf("seed sparse: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `delete from artifact_version_counts where artifact_id = any($1::uuid[])`,
			[]string{empty, single, five, sparse}); err != nil {
			t.Fatalf("delete the rows of artifact_version_counts for the boot fill: %v", err)
		}
		if _, err := FillVersionCounts(ctx, s.Pool); err != nil {
			t.Fatalf("FillVersionCounts: %v", err)
		}
		assertNoWrongVersionCount(t, ctx, s, "boot fill")
	})

	t.Run("asof_corpus_derive.test.sql", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s := openMigratedTestStore(t, latestVersion)
		script, err := os.ReadFile(filepath.Join("..", "api", "testdata", "asof_corpus_derive.test.sql"))
		if err != nil {
			t.Fatalf("read asof_corpus_derive.test.sql: %v", err)
		}

		// Seed a minimal corpus.events covering a primary spec (version 1), a sparse document
		// (versions 1 and 3 -> count 2), and an artifact with no versions (count 0).
		specID := uuid.NewString()
		sparseID := uuid.NewString()
		emptyID := uuid.NewString()
		t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
		if _, err := s.Pool.Exec(ctx, `
			create schema corpus;
			create table corpus.events (
				id bigint primary key,
				issue_key text,
				artifact_id uuid,
				project text,
				seq integer,
				type text not null,
				actor jsonb not null,
				payload jsonb not null,
				created_at timestamptz not null
			);
		`); err != nil {
			t.Fatalf("create corpus.events: %v", err)
		}
		for _, event := range []struct {
			id         int64
			issueKey   *string
			artifactID *string
			project    string
			seq        int
			typ        string
			payload    string
			at         time.Time
		}{
			{1, nil, nil, "CORP", 1, "project.created", `{"key":"CORP","name":"Corpus"}`, t0},
			{2, new("CORP-1"), nil, "CORP", 1, "issue.created",
				fmt.Sprintf(`{"key":"CORP-1","title":"Corpus issue","status":"open","primary_artifact_id":%q}`, specID), t0.Add(time.Second)},
			{3, new("CORP-1"), nil, "CORP", 2, "artifact.created",
				fmt.Sprintf(`{"artifact":{"id":%q,"issue_key":"CORP-1","project":"CORP","slug":"sparse","name":"sparse.md","kind":"doc","versions":[{"number":1,"mime":"text/markdown"}]}}`, sparseID), t0.Add(2 * time.Second)},
			{4, new("CORP-1"), nil, "CORP", 3, "artifact.version",
				fmt.Sprintf(`{"artifact_id":%q,"name":"sparse.md","version":{"number":3,"mime":"text/markdown"}}`, sparseID), t0.Add(3 * time.Second)},
			{5, new("CORP-1"), nil, "CORP", 4, "artifact.created",
				fmt.Sprintf(`{"artifact":{"id":%q,"issue_key":"CORP-1","project":"CORP","slug":"empty","name":"empty.md","kind":"doc","versions":[]}}`, emptyID), t0.Add(4 * time.Second)},
		} {
			if _, err := s.Pool.Exec(ctx, `
				insert into corpus.events (id, issue_key, artifact_id, project, seq, type, actor, payload, created_at)
				values ($1, $2, $3::uuid, $4, $5, $6, '{"kind":"user","id":"alice"}'::jsonb, $7::jsonb, $8)
			`, event.id, event.issueKey, event.artifactID, event.project, event.seq, event.typ, event.payload, event.at); err != nil {
				t.Fatalf("seed corpus event %d: %v", event.id, err)
			}
		}

		if _, err := s.Pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("run asof_corpus_derive.test.sql: %v", err)
		}
		assertNoWrongVersionCount(t, ctx, s, "asof_corpus_derive.test.sql")
	})

	t.Run("coverage_corpus.sql", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		s := openMigratedTestStore(t, latestVersion)
		script, err := os.ReadFile(filepath.Join("..", "embedqueue", "testdata", "coverage_corpus.sql"))
		if err != nil {
			t.Fatalf("read coverage_corpus.sql: %v", err)
		}

		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection for coverage_corpus.sql: %v", err)
		}
		defer conn.Release()

		if _, err := conn.Exec(ctx, `
			select set_config('coverage_corpus.scale', '0.001', false),
			       set_config('coverage_corpus.identity', 'test:embed-v1', false),
			       set_config('coverage_corpus.foreign_identity', 'test:embed-v0', false)
		`); err != nil {
			t.Fatalf("configure coverage_corpus settings: %v", err)
		}
		if _, err := conn.Exec(ctx, `create temp table coverage_corpus_prose (n bigint, line text)`); err != nil {
			t.Fatalf("create coverage_corpus_prose: %v", err)
		}
		proseRows := make([][]any, 0, 3000)
		for line := 1; line <= 3000; line++ {
			proseRows = append(proseRows, []any{
				int64(line),
				fmt.Sprintf("Synthetic prose line %04d describing Dispatch issue reads, document versions, and coverage metrics cleanly.", line),
			})
		}
		if _, err := conn.CopyFrom(ctx, pgx.Identifier{"coverage_corpus_prose"}, []string{"n", "line"}, pgx.CopyFromRows(proseRows)); err != nil {
			t.Fatalf("populate coverage_corpus_prose: %v", err)
		}
		if _, err := conn.Conn().PgConn().Exec(ctx, string(script)).ReadAll(); err != nil {
			t.Fatalf("run coverage_corpus.sql: %v", err)
		}
		assertNoWrongVersionCount(t, ctx, s, "coverage_corpus.sql")
	})
}
