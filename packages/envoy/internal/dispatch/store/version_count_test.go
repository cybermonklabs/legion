package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type versionCountQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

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

func deleteVersionCountRow(t *testing.T, ctx context.Context, s *Store, artifactID string) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `delete from artifact_version_counts where artifact_id = $1::uuid`, artifactID); err != nil {
		t.Fatalf("delete the row of artifact_version_counts of %s: %v", artifactID, err)
	}
}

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

const insertFileVersion = `
	insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
	values ($1::uuid, $2, '\x00'::bytea, 'application/octet-stream', 1, repeat('f', 64), '[]'::jsonb)`

func TestTheVersionCountEqualsTheLiveCountAfterEveryWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, s.Pool)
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

		t.Run("after 20261203071001 a version write stores the whole count and adds to a row", func(t *testing.T) {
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
		})
	})
}
