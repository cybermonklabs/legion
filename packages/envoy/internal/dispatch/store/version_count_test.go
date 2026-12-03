package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// fillVersionCounts is the boot fill Task 2 adds as store.FillVersionCounts(ctx, pool).
// Task 2 wires this package-level seam to FillVersionCounts.
var fillVersionCounts = func(ctx context.Context, pool *Pool) (int64, error) {
	return 0, errors.New("store.FillVersionCounts is not implemented yet")
}

// versionCountRow reads an artifact's kept version_count alongside its live count(*) from
// artifact_versions.
func versionCountRow(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, artifactID string) (kept *int, live int) {
	t.Helper()
	if err := q.QueryRow(ctx, `
		select a.version_count,
		       (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
		from artifacts a
		where a.id = $1::uuid
	`, artifactID).Scan(&kept, &live); err != nil {
		t.Fatalf("read version_count and live count for %s: %v", artifactID, err)
	}
	return kept, live
}

func requireVersionCountEqualsLive(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, artifactID, what string, want int) {
	t.Helper()
	kept, live := versionCountRow(t, ctx, q, artifactID)
	if live != want {
		t.Fatalf("%s: live count(*) = %d, want %d", what, live, want)
	}
	if kept == nil {
		t.Fatalf("%s: artifacts.version_count is null, want %d (live count(*))", what, live)
	}
	if *kept != live {
		t.Fatalf("%s: artifacts.version_count = %d, want %d (live count(*))", what, *kept, live)
	}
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

// TestTheVersionCountEqualsTheLiveCountAfterEveryWriter holds P7 over every writer of
// artifact_versions: after each writer's SQL runs, artifacts.version_count equals count(*),
// including updates that must leave the count unchanged, a pre-migration document filled by the
// boot fill, a trigger-off sparse import (versions 1 and 3 => count 2, not 3), and a trigger-off
// load adding a first version to an artifact created with triggers on.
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
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "new document before first version", 0)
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
		if _, err := s.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1::uuid`, id); err != nil {
			t.Fatalf("artifactRemovalClears delete: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after artifactRemovalClears delete", 0)
	})

	t.Run("COPY", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "copy-doc", "doc", false)
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin COPY tx: %v", err)
		}
		defer tx.Rollback(ctx)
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

	t.Run("pre-migration document filled", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "pre-mig", "doc", false)
		for number := 1; number <= 3; number++ {
			insertDocVersion(t, id, number, number == 1, nil, new(int64(number)))
		}
		if _, err := s.Pool.Exec(ctx, `update artifacts set version_count = null where id = $1::uuid`, id); err != nil {
			t.Fatalf("set version_count null as pre-migration state: %v", err)
		}
		// Inserting a version while version_count is null keeps it null until the fill runs.
		insertDocVersion(t, id, 4, false, nil, new(int64(4)))
		keptBefore, liveBefore := versionCountRow(t, ctx, s.Pool, id)
		if liveBefore != 4 || keptBefore != nil {
			t.Fatalf("before fill: kept=%v live=%d, want kept=nil live=4", keptBefore, liveBefore)
		}
		if _, err := fillVersionCounts(ctx, s.Pool); err != nil {
			t.Fatalf("fillVersionCounts: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after fill", 4)
	})

	t.Run("trigger-off sparse import", func(t *testing.T) {
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin sparse import: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `alter table artifacts disable trigger user`); err != nil {
			t.Fatalf("disable artifacts triggers: %v", err)
		}
		if _, err := tx.Exec(ctx, `alter table artifact_versions disable trigger user`); err != nil {
			t.Fatalf("disable artifact_versions triggers: %v", err)
		}
		var id string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by, ref_key)
			values ($1, $2, 'sparse-import', 'sparse-import.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb, $1 || '/sparse-import')
			returning id::text
		`, issueKey, project).Scan(&id); err != nil {
			t.Fatalf("insert sparse artifact: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, named)
			values ($1::uuid, 1, '# v1', '[]'::jsonb, true),
			       ($1::uuid, 3, '# v3', '[]'::jsonb, false)
		`, id); err != nil {
			t.Fatalf("insert sparse versions 1 and 3: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			update artifacts a
			set version_count = (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
			where a.id = $1::uuid
		`, id); err != nil {
			t.Fatalf("set closing count on sparse import: %v", err)
		}
		if _, err := tx.Exec(ctx, `alter table artifact_versions enable trigger user`); err != nil {
			t.Fatalf("enable artifact_versions triggers: %v", err)
		}
		if _, err := tx.Exec(ctx, `alter table artifacts enable trigger user`); err != nil {
			t.Fatalf("enable artifacts triggers: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit sparse import: %v", err)
		}
		// Count must be 2 (the row count), never 3 (the newest version number).
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after trigger-off sparse import (1 and 3)", 2)
	})

	t.Run("trigger-off first version on trigger-on artifact", func(t *testing.T) {
		id := seedVersionCountArtifact(t, ctx, s, project, issueKey, "trig-on-then-off", "doc", false)
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "newly created with triggers on", 0)

		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin trigger-off version load: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `alter table artifact_versions disable trigger user`); err != nil {
			t.Fatalf("disable artifact_versions triggers: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, named)
			values ($1::uuid, 1, '# loaded with triggers off', '[]'::jsonb, true)
		`, id); err != nil {
			t.Fatalf("insert first version with triggers off: %v", err)
		}
		// Before the closing count update, stored version_count is still 0 while live count(*) is 1.
		keptMid, liveMid := versionCountRow(t, ctx, tx, id)
		if keptMid == nil || *keptMid != 0 || liveMid != 1 {
			t.Fatalf("mid-load before closing count: kept=%v live=%d, want kept=0 live=1", keptMid, liveMid)
		}
		if _, err := tx.Exec(ctx, `
			update artifacts a
			set version_count = (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
			where a.id = $1::uuid
		`, id); err != nil {
			t.Fatalf("closing count update: %v", err)
		}
		if _, err := tx.Exec(ctx, `alter table artifact_versions enable trigger user`); err != nil {
			t.Fatalf("enable artifact_versions triggers: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit trigger-off version load: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "after trigger-off load closing count", 1)
	})
}

// TestAVersionWrittenDuringTheFillIsCountedOnce holds the concurrency invariant between the boot
// fill (store.FillVersionCounts) and concurrent version inserts on an unfilled (version_count is
// null) artifact: whether the insert's trigger fires before the fill locks the row or waits behind
// the fill's lock, the final version_count equals count(*) (counted once, neither missed nor
// doubled).
func TestAVersionWrittenDuringTheFillIsCountedOnce(t *testing.T) {
	t.Parallel()

	t.Run("insert trigger before fill lock", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		s := openMigratedTestStore(t, latestVersion)
		seedVersionCountIssue(t, ctx, s, "FILLB", "FILLB-1", 1)
		locked := seedVersionCountArtifact(t, ctx, s, "FILLB", "FILLB-1", "locked-doc", "doc", false)
		other := seedVersionCountArtifact(t, ctx, s, "FILLB", "FILLB-1", "other-doc", "doc", false)
		for number := 1; number <= 2; number++ {
			if _, err := s.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1::uuid, $2, '# v', '[]'::jsonb)
			`, locked, number); err != nil {
				t.Fatalf("seed version %d: %v", number, err)
			}
		}
		if _, err := s.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 1, '# other', '[]'::jsonb)
		`, other); err != nil {
			t.Fatalf("seed other version: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `update artifacts set version_count = null where id = any($1::uuid[])`, []string{locked, other}); err != nil {
			t.Fatalf("clear version_count to pre-migration null: %v", err)
		}

		// Writer inserts version 3 first (trigger updates artifacts row keeping version_count null
		// and holding its row lock across the fill's first batch).
		writer, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin writer: %v", err)
		}
		defer writer.Rollback(context.Background())
		if _, err := writer.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 3, '# v3', '[]'::jsonb)
		`, locked); err != nil {
			t.Fatalf("writer insert version 3: %v", err)
		}

		fillDone := make(chan error, 1)
		var wg sync.WaitGroup
		t.Cleanup(wg.Wait)
		wg.Go(func() {
			_, err := fillVersionCounts(ctx, s.Pool)
			fillDone <- err
		})

		// Wait until the fill's first batch has committed `other` (skipping `locked`), or until the
		// fill returns an error (such as at main before the fill exists).
		testwait.Until(t, "fill to process unlocked sibling or return", func() (string, bool) {
			if len(fillDone) == 1 {
				return "", true
			}
			var count *int
			if err := s.Pool.QueryRow(ctx, `select version_count from artifacts where id = $1::uuid`, other).Scan(&count); err != nil {
				return fmt.Sprintf("query sibling version_count: %v", err), true
			}
			if count != nil && *count == 1 {
				return "", true
			}
			return fmt.Sprintf("sibling version_count = %v, waiting for fill batch", count), false
		})

		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit writer: %v", err)
		}
		if err := testwait.Receive(t, "fillVersionCounts", fillDone); err != nil {
			t.Fatalf("fillVersionCounts: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, locked, "insert trigger before fill lock", 3)
		requireVersionCountEqualsLive(t, ctx, s.Pool, other, "sibling after fill", 1)
	})

	t.Run("insert trigger after fill lock", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		var wg sync.WaitGroup
		t.Cleanup(func() {
			cancel()
			wg.Wait()
		})
		s := openMigratedTestStore(t, latestVersion)
		seedVersionCountIssue(t, ctx, s, "FILLA", "FILLA-1", 1)
		id := seedVersionCountArtifact(t, ctx, s, "FILLA", "FILLA-1", "raced-doc", "doc", false)
		for number := 1; number <= 2; number++ {
			if _, err := s.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1::uuid, $2, '# v', '[]'::jsonb)
			`, id, number); err != nil {
				t.Fatalf("seed version %d: %v", number, err)
			}
		}
		if _, err := s.Pool.Exec(ctx, `update artifacts set version_count = null where id = $1::uuid`, id); err != nil {
			t.Fatalf("clear version_count to pre-migration null: %v", err)
		}

		// Fill transaction locks the null row FOR NO KEY UPDATE SKIP LOCKED and writes the count
		// as of its snapshot (2), holding the lock uncommitted.
		fillTx, _ := beginTitlesWrite(t, s, "fill batch")
		var lockedID string
		if err := fillTx.QueryRow(ctx, `
			select id::text from artifacts where id = $1::uuid and version_count is null for no key update skip locked
		`, id).Scan(&lockedID); err != nil {
			t.Fatalf("fill lock row: %v", err)
		}
		if _, err := fillTx.Exec(ctx, `
			update artifacts a
			set version_count = (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
			where a.id = $1::uuid
		`, id); err != nil {
			t.Fatalf("fill update version_count: %v", err)
		}

		// Concurrent writer inserts version 3; its trigger must block on fillTx's row lock on
		// artifacts even though version_count was null in the writer's snapshot before commit.
		writerTx, writerPid := beginTitlesWrite(t, s, "concurrent version writer")
		inserted := make(chan error, 1)
		wg.Go(func() {
			_, err := writerTx.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1::uuid, 3, '# v3', '[]'::jsonb)
			`, id)
			inserted <- err
		})
		testwait.Until(t, "writer trigger to wait on fill lock or return", func() (string, bool) {
			if len(inserted) == 1 || waitsForALock(t, s, writerPid) {
				return "", true
			}
			return fmt.Sprintf("backend %d is neither waiting on a lock nor done", writerPid), false
		})

		if err := fillTx.Commit(ctx); err != nil {
			t.Fatalf("commit fill batch: %v", err)
		}
		if err := testwait.Receive(t, "concurrent version insert", inserted); err != nil {
			t.Fatalf("concurrent version insert: %v", err)
		}
		if err := writerTx.Commit(ctx); err != nil {
			t.Fatalf("commit concurrent version writer: %v", err)
		}
		requireVersionCountEqualsLive(t, ctx, s.Pool, id, "insert trigger after fill lock", 3)
	})
}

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
		select a.id::text, a.slug, a.version_count,
		       (select count(*)::integer from artifact_versions v where v.artifact_id = a.id) as live
		from artifacts a
		where a.version_count is distinct from (select count(*)::integer from artifact_versions v where v.artifact_id = a.id)
		order by a.id
		limit 10
	`)
	if err != nil {
		t.Fatalf("%s: check artifacts.version_count against count(*): %v", what, err)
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
		keptText := "NULL"
		if kept != nil {
			keptText = fmt.Sprintf("%d", *kept)
		}
		bad = append(bad, fmt.Sprintf("%s (%s): version_count=%s live=%d", id, slug, keptText, live))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: iterate mismatched rows: %v", what, err)
	}
	if len(bad) > 0 {
		t.Fatalf("%s: %d of %d artifacts have wrong or null version_count (showing up to 10):\n%s",
			what, len(bad), total, strings.Join(bad, "\n"))
	}
}

// TestNoArtifactIsLeftWithAWrongVersionCount holds P7 across the boot fill and every trigger-off
// SQL loader in the repository (asof_corpus_derive.test.sql and coverage_corpus.sql): after each
// finishes, every row of artifacts has version_count equal to count(*) (never null, never 0 when
// versions exist, and never stale).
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
		if _, err := s.Pool.Exec(ctx, `update artifacts set version_count = null where id = any($1::uuid[])`,
			[]string{empty, single, five, sparse}); err != nil {
			t.Fatalf("clear version_count for boot fill: %v", err)
		}
		if _, err := fillVersionCounts(ctx, s.Pool); err != nil {
			t.Fatalf("fillVersionCounts: %v", err)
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
