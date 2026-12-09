package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// seedUncountedIssue commits issue TP-<number> whose primary document's version 1 is markdown,
// with no task count stored, as the migration that added the count left every row.
func seedUncountedIssue(t *testing.T, database *store.Store, number int, markdown string) string {
	t.Helper()
	ctx := context.Background()
	key := fmt.Sprintf("TP-%d", number)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TP', 'Task progress', 'alice') on conflict (key) do nothing`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TP', $2, 'Issue', '{"kind":"user","id":"alice"}', 'U')
	`, key, number); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'TP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`, key).Scan(&artifactID); err != nil {
		t.Fatalf("create the primary document of %s: %v", key, err)
	}
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, artifactID, markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return key
}

// taskCount reads an issue's stored task count; version is -1 while none is stored.
func taskCount(t *testing.T, database *store.Store, key string) (done, total, version int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(tasks_done, -1), coalesce(tasks_total, -1), coalesce(tasks_version, -1) from issues where key = $1
	`, key).Scan(&done, &total, &version); err != nil {
		t.Fatalf("read the task count of %s: %v", key, err)
	}
	return done, total, version
}

// runTaskProgress runs RunTaskProgressReconciliation until it returns or the test ends, and
// returns a channel closed when it returns.
func runTaskProgress(t *testing.T, service *Service) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunTaskProgressReconciliation(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
	return done
}

// The reconciliation counts every uncounted issue once at start and then returns: every version
// write counts its own, so it keeps no timer and makes no statement after the boot pass.
func TestTaskProgressIsCountedAtStartAndThenNothingRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := []string{
		seedUncountedIssue(t, database, 1, "- [x] a\n- [ ] b\n"),
		seedUncountedIssue(t, database, 2, "- [x] a\n- [x] b\n- [ ] c\n"),
	}
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	service := New(Deps{Store: counted, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })

	done := runTaskProgress(t, service)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the reconciliation did not return after its boot pass found every row counted")
	}
	for index, want := range [][3]int{{1, 2, 1}, {2, 3, 1}} {
		if tasksDone, total, version := taskCount(t, database, keys[index]); [3]int{tasksDone, total, version} != want {
			t.Fatalf("%s counted %d/%d at version %d; want %d/%d at version %d", keys[index], tasksDone, total, version, want[0], want[1], want[2])
		}
	}
	storetest.RequireNoStatements(t, counter, time.Second, "task progress after its boot pass")
}

// A row another writer holds through the whole boot pass - its own retries included - is left
// to the retries after it, and the first of those after the writer lets go counts it; the
// reconciliation then returns.
func TestTaskProgressLockedThroughTheBootPassIsCountedByARetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	free := seedUncountedIssue(t, database, 1, "- [x] a\n- [ ] b\n")
	held := seedUncountedIssue(t, database, 2, "- [x] a\n- [x] b\n- [ ] c\n")
	logs, logger := testLogger(slog.LevelInfo)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	// The pass tries each issue's owner lock rather than its row (store.TryLockOwners), so a
	// writer holds an issue out of a pass by holding that lock, as every writer of the issue does.
	if err := store.LockOwner(ctx, writer, store.IssueOwner(held)); err != nil {
		t.Fatalf("hold %s: %v", held, err)
	}
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })

	done := runTaskProgress(t, service)
	waitFor(t, 20*time.Second, "the boot pass to give up on the held row", func() bool {
		return strings.Contains(logs.String(), "issue task progress reconciliation pass left drift")
	})
	if tasksDone, total, version := taskCount(t, database, free); tasksDone != 1 || total != 2 || version != 1 {
		t.Fatalf("%s counted %d/%d at version %d by the boot pass; want 1/2 at version 1", free, tasksDone, total, version)
	}
	if _, _, version := taskCount(t, database, held); version != -1 {
		t.Fatalf("%s counted at version %d while held; want no count", held, version)
	}
	select {
	case <-done:
		t.Fatal("the reconciliation returned with a held row still uncounted")
	default:
	}

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	waitFor(t, 10*time.Second, "a retry to count the released row", func() bool {
		_, _, version := taskCount(t, database, held)
		return version == 1
	})
	if tasksDone, total, _ := taskCount(t, database, held); tasksDone != 2 || total != 3 {
		t.Fatalf("%s counted %d/%d; want 2/3", held, tasksDone, total)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the reconciliation did not return once no drift was left")
	}
}

// A write without a shared read-back counts by the stamp of the row it queues. The reconciliation
// must then find the same tasks in those bytes, even on a build with the other creation policy.
func TestWrittenAndReconciledTaskProgressUseTheStoredStampOnEitherBuild(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const markdown = "$$\n- [ ] x\n- [x] y\n$$\n"
	base, math := 4, 100
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer pmdoc.CreateStagedForTest()()
			}
			database := storetest.Open(t)
			service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
			testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
			ctx := t.Context()
			for index, row := range []struct {
				name  string
				stamp *int
				want  [3]int
			}{
				{"unstamped", nil, [3]int{1, 2, 2}},
				{"base", &base, [3]int{1, 2, 2}},
				{"math", &math, [3]int{0, 0, 2}},
			} {
				t.Run(row.name, func(t *testing.T) {
					key := seedUncountedIssue(t, database, index+1, "Before.\n")
					var artifactID string
					if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&artifactID); err != nil {
						t.Fatal(err)
					}
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
						t.Fatal(err)
					}
					joined, ledger := service.Join(ctx, tx)
					defer ledger.Discard()
					if _, err := queueVersionInsert(joined, tx, artifactID, markdown, nil, false, nil, nil, RenderStamp{Renderer: row.stamp}); err != nil {
						t.Fatal(err)
					}
					if err := RecordWrittenTaskProgress(joined, tx, artifactID, nil, markdown, row.stamp); err != nil {
						t.Fatal(err)
					}
					if err := ledger.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if done, total, version := taskCount(t, database, key); [3]int{done, total, version} != row.want {
						t.Fatalf("write counted %d/%d at version %d, want %v", done, total, version, row.want)
					}
					// The schema keeps the three count columns null together
					// (issues_task_progress_complete), so the test clears the whole count, as on a
					// row the migration found: the issue is then drift (TaskProgressDrift), and the
					// count read after the reconciliation is the one it wrote.
					if _, err := database.Pool.Exec(ctx, `update issues set tasks_done = null, tasks_total = null, tasks_version = null where key = $1`, key); err != nil {
						t.Fatalf("clear the count of %s: %v", key, err)
					}
					if counted, remaining, err := service.reconcileTaskProgressBatch(ctx); err != nil || counted != 1 || remaining {
						t.Fatalf("reconciliation counted %d, remaining=%t, error=%v", counted, remaining, err)
					}
					if done, total, version := taskCount(t, database, key); [3]int{done, total, version} != row.want {
						t.Fatalf("reconciliation counted %d/%d at version %d, want %v", done, total, version, row.want)
					}
				})
			}
		})
	}
}
