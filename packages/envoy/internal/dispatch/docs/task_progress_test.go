package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// seedUncountedIssues seeds TP-1 to TP-<len(markdowns)>, each one's version 1 the markdown at its
// place, and answers their keys.
func seedUncountedIssues(t *testing.T, database *store.Store, markdowns ...string) []string {
	t.Helper()
	keys := make([]string, len(markdowns))
	for index, markdown := range markdowns {
		keys[index] = seedUncountedIssue(t, database, index+1, markdown)
	}
	return keys
}

// The task lists the rows seed, with the counts this build's reader takes of them: oneOfTwo
// holds two items with one checked, twoOfThree three with two.
const (
	oneOfTwo   = "- [x] a\n- [ ] b\n"
	twoOfThree = "- [x] a\n- [x] b\n- [ ] c\n"
	threeOfAll = "- [x] a\n- [x] b\n- [x] c\n"
)

// headingBox is a task list whose first item is a heading that opens with a box. This build's
// reader reads the heading as text (TaskProgressRule), so it counts one of two items; a reader
// that took a box at the start of any block of an item counted the heading as a third, checked:
// two of three.
const headingBox = "- # [x] words\n- [x] a\n- [ ] b\n"

// primaryDocumentOf is the id of issue key's primary document.
func primaryDocumentOf(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var artifactID string
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&artifactID); err != nil {
		t.Fatalf("read the primary document of %s: %v", key, err)
	}
	return artifactID
}

// storeCount stores done of total at version as issue key's count, and stamps nothing: the count
// an earlier build, or one of an earlier reading rule, writes.
func storeCount(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set tasks_done = $2, tasks_total = $3, tasks_version = $4 where key = $1
	`, key, done, total, version); err != nil {
		t.Fatalf("store the count of %s: %v", key, err)
	}
}

// stampCount stamps issue key's count with version and rule, in place of any stamp it had.
func stampCount(t *testing.T, database *store.Store, key string, version int, rule string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issue_task_progress_rules (issue_key, counted_version, rule) values ($1, $2, $3)
		on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule
	`, key, version, rule); err != nil {
		t.Fatalf("stamp the count of %s: %v", key, err)
	}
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

// taskStamp reads the stamp of an issue's count: the version and the rule it names, -1 and the
// empty rule while it has none.
func taskStamp(t *testing.T, database *store.Store, key string) (version int, rule string) {
	t.Helper()
	version = -1
	err := database.Pool.QueryRow(context.Background(),
		`select counted_version, rule from issue_task_progress_rules where issue_key = $1`, key).Scan(&version, &rule)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the stamp of %s: %v", key, err)
	}
	return version, rule
}

// taskDrift is whether issue key's count is TaskProgressDrift.
func taskDrift(t *testing.T, database *store.Store, key string) bool {
	t.Helper()
	var drifted bool
	if err := database.Pool.QueryRow(context.Background(),
		`select `+TaskProgressDrift+` from issues i where i.key = $1`, key).Scan(&drifted); err != nil {
		t.Fatalf("read whether the count of %s is drift: %v", key, err)
	}
	return drifted
}

// taskTreeOf is markdown's rendering (pmdoc.ParseRendering), the tree a read of a version
// stored as that markdown renders, for a test that writes a version row itself and records the
// count of its tree as the seed hook does.
func taskTreeOf(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("render %q: %v", markdown, err)
	}
	return tree
}

// requireCounted fails unless issue key's stored count is done of total at version, stamped with
// that version and TaskProgressRule, and so not drift.
func requireCounted(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	gotDone, gotTotal, gotVersion := taskCount(t, database, key)
	stamped, rule := taskStamp(t, database, key)
	if gotDone != done || gotTotal != total || gotVersion != version || stamped != version || rule != TaskProgressRule {
		t.Fatalf("%s counted %d/%d at version %d, stamped %d by %q; want %d/%d at version %d, stamped %d by %q",
			key, gotDone, gotTotal, gotVersion, stamped, rule, done, total, version, version, TaskProgressRule)
	}
	if taskDrift(t, database, key) {
		t.Fatalf("%s's current count is still drift", key)
	}
}

// taskOwedKeys is every issue key task_progress_owed holds, each once, in key order.
func taskOwedKeys(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct issue_key from task_progress_owed order by issue_key`)
	if err != nil {
		t.Fatalf("read the owed issues: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owed issues: %v", err)
	}
	return keys
}

// requireTaskOwed fails unless the issues task_progress_owed owes are exactly keys, in key order,
// however many rows owe each.
func requireTaskOwed(t *testing.T, database *store.Store, what string, keys ...string) {
	t.Helper()
	if got := taskOwedKeys(t, database); !slices.Equal(got, keys) {
		t.Fatalf("%s task_progress_owed owes %v, want %v", what, got, keys)
	}
}

// taskOwedRowsOf is the id of every row of task_progress_owed that owes issue key, in id order.
func taskOwedRowsOf(ctx context.Context, database *store.Store, key string) ([]int64, error) {
	rows, err := database.Pool.Query(ctx, `select id from task_progress_owed where issue_key = $1 order by id`, key)
	if err != nil {
		return nil, fmt.Errorf("read the owed rows of %s: %w", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the owed rows of %s: %w", key, err)
	}
	return ids, nil
}

// oweAgain appends a row to task_progress_owed that owes issue key, as an owing trigger, the
// migration that owed the drift standing before them, or another process's step that owes the
// stamps of another rule writes one, and answers its id.
func oweAgain(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(),
		`insert into task_progress_owed (issue_key) values ($1) returning id`, key).Scan(&id); err != nil {
		t.Fatalf("owe %s again: %v", key, err)
	}
	return id
}

// seedCountedIssues commits issues TP-1 to TP-<n> in one transaction, each with a primary document
// whose version 1 is oneOfTwo, counted 1 of 2 at that version and stamped by this build's rule, so
// none is drift and the commit owes none, and reads the statistics of the tables the reconciliation
// reads, as a database that has served a while holds them. It answers the keys.
func seedCountedIssues(t *testing.T, database *store.Store, n int) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"create the project", `insert into projects (key, name, default_assignee) values ('TP', 'Task progress', 'alice') on conflict (key) do nothing`, nil},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank, tasks_done, tasks_total, tasks_version)
			select 'TP-' || g, 'TP', g, 'Issue', '{"kind":"user","id":"alice"}', 'U', 1, 2, 1 from generate_series(1, $1::int) g`, []any{n}},
		{"create their primary documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'TP-' || g, 'TP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from generate_series(1, $1::int) g`, []any{n}},
		{"write version 1 of each", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, $1, '[]' from artifacts a where a.project_key = 'TP' and a.is_primary`, []any{oneOfTwo}},
		{"stamp each count", `
			insert into issue_task_progress_rules (issue_key, counted_version, rule)
			select 'TP-' || g, 1, $2 from generate_series(1, $1::int) g`, []any{n, TaskProgressRule}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the counted issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts, artifact_versions, issue_task_progress_rules`); err != nil {
		t.Fatalf("read the statistics of the counted issues: %v", err)
	}
	keys := make([]string, n)
	for index := range keys {
		keys[index] = fmt.Sprintf("TP-%d", index+1)
	}
	return keys
}

// rowXmin is the transaction that last wrote the row of table whose column holds key.
func rowXmin(t *testing.T, database *store.Store, table, column, key string) string {
	t.Helper()
	var xmin string
	if err := database.Pool.QueryRow(context.Background(),
		`select xmin::text from `+pgx.Identifier{table}.Sanitize()+` where `+pgx.Identifier{column}.Sanitize()+` = $1`, key).Scan(&xmin); err != nil {
		t.Fatalf("read the transaction that last wrote %s's row of %s: %v", key, table, err)
	}
	return xmin
}

// reconcilePass runs one pass of service (ReconcileTaskProgress) on a goroutine of its own, on a
// context the test's cleanup cancels, and answers what it returned. Its one bound is the test
// binary's deadline less testwait's margin.
func reconcilePass(t *testing.T, service *Service) (driftLeft bool) {
	t.Helper()
	return testwait.Receive(t, "the task progress reconciliation pass to return", reconcileInTheBackground(t, service))
}

// reconcileInTheBackground starts one pass of service and answers the channel that carries what it
// returned.
func reconcileInTheBackground(t *testing.T, service *Service) <-chan bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan bool, 1)
	go func() { returned <- service.ReconcileTaskProgress(ctx) }()
	return returned
}

// taskProgressService is a document service on database whose lines go to a log of its own.
func taskProgressService(t *testing.T, database *store.Store) (*Service, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, logs
}

// taskProgressWakes registers the loop's two wakes on hub, as cmd/dispatch's configureWakes
// registers them on the process's hub before it runs.
func taskProgressWakes(hub *hubtest.Hub) (owed, membership <-chan struct{}) {
	return hub.Wake(TaskProgressOwedChannel), hub.Wake(processes.MembershipChannel)
}

// runServedTaskProgress starts service's loop as the server starts it
// (RunTaskProgressReconciliation) on owed and membership, the wakes of a listener hub
// (taskProgressWakes), and stops it when the test ends.
func runServedTaskProgress(t *testing.T, service *Service, owed, membership <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunTaskProgressReconciliation(ctx, owed, membership)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
}

// loopWait is one wait of a loop (duty.WokenLoop.Waiting): the moment its timer is armed for and
// whether it armed one, a rest where it did not, and how many rounds its worker had ended by then.
type loopWait struct {
	at     time.Time
	ok     bool
	rounds int
}

// awaitRest receives the loop's waits until one is a rest, and answers it.
func awaitRest(t *testing.T, waits <-chan loopWait, what string) loopWait {
	t.Helper()
	for {
		if wait := testwait.Receive(t, what, waits); !wait.ok {
			return wait
		}
	}
}

// An issue whose count already names its spec's latest version is counted again where no stamp
// vouches for that count by this build's rule: the count an earlier build took of a heading that
// opens with a box, with no stamp, and a count stamped by an earlier rule. The pass writes no
// version: the versions of every issue keep their count and their latest number, and each version
// its number and its bytes, by their length and digest in order. The control, an ordinary task
// list counted and stamped by this build, is not written at all.
func TestTaskProgressRecountsAnAlreadyCountedVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, headingBox, twoOfThree, oneOfTwo)
	missing, earlier, control := keys[0], keys[1], keys[2]
	// The earlier build's count of the heading's box, at the latest version, with no stamp.
	storeCount(t, database, missing, 2, 3, 1)
	// A count of the latest version that an earlier rule took and stamped.
	storeCount(t, database, earlier, 9, 9, 1)
	stampCount(t, database, earlier, 1, "an-earlier-rule")
	// The control, counted and stamped as this build counts it.
	storeCount(t, database, control, 1, 2, 1)
	stampCount(t, database, control, 1, TaskProgressRule)
	for _, key := range []string{missing, earlier} {
		if !taskDrift(t, database, key) {
			t.Fatalf("%s, whose count names its latest version with no stamp of this rule, is not drift", key)
		}
	}
	if taskDrift(t, database, control) {
		t.Fatalf("the control %s, counted and stamped by this build, is drift", control)
	}
	versions := func() string {
		t.Helper()
		var summary string
		if err := database.Pool.QueryRow(context.Background(), `
			select string_agg(a.issue_key || ':' || n.versions || ':' || n.latest || ':' || n.bytes, ' ' order by a.issue_key)
			from artifacts a
			cross join lateral (
				select count(*) as versions, max(v.number) as latest,
				       string_agg(v.number || '=' || octet_length(v.markdown) || '/' || md5(v.markdown), ',' order by v.number) as bytes
				from artifact_versions v where v.artifact_id = a.id) n
		`).Scan(&summary); err != nil {
			t.Fatalf("read the versions: %v", err)
		}
		return summary
	}
	versionsBefore := versions()
	controlIssue := rowXmin(t, database, "issues", "key", control)
	controlStamp := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control)
	service, _ := taskProgressService(t, database)

	if reconcilePass(t, service) {
		t.Fatal("the pass left drift with nothing held")
	}

	requireCounted(t, database, missing, 1, 2, 1)
	requireCounted(t, database, earlier, 2, 3, 1)
	requireCounted(t, database, control, 1, 2, 1)
	if after := rowXmin(t, database, "issues", "key", control); after != controlIssue {
		t.Errorf("the control's issue row was written again (xmin %s, was %s): a current count needs no write", after, controlIssue)
	}
	if after := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control); after != controlStamp {
		t.Errorf("the control's stamp was written again (xmin %s, was %s)", after, controlStamp)
	}
	if after := versions(); after != versionsBefore {
		t.Errorf("the versions are %s after the pass, want them as they were, %s: a recount writes no version", after, versionsBefore)
	}
}

// A count the snapshot took is discarded where, by the publish, the issue's version moved under
// a writer that counted it or another writer counted the version the snapshot read: the publish
// writes neither issue, and leaves each count and stamp as its writer wrote it.
func TestTaskProgressDiscardsACountForAChangedVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	moved, recounted := keys[0], keys[1]
	service, _ := taskProgressService(t, database)
	count := newParkOnce(t)
	var mu sync.Mutex
	var publishes []taskProgressTransaction
	service.taskProgressTest = &taskProgressTest{
		inCount: func(context.Context, []string) { count.park(0) },
		afterTransaction: func(record taskProgressTransaction) {
			if record.phase == "publish" {
				mu.Lock()
				publishes = append(publishes, record)
				mu.Unlock()
			}
		},
	}
	// A writer of this build: a version or a count of one, and the count, in one transaction
	// under the issue's owner lock.
	write := func(key string, version int, markdown string) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
			t.Fatalf("lock %s: %v", key, err)
		}
		spec := primaryDocumentOf(t, database, key)
		if version > 1 {
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`, spec, version, markdown); err != nil {
				t.Fatalf("write version %d of %s: %v", version, key, err)
			}
		}
		if err := RecordTaskProgress(ctx, tx, spec, taskTreeOf(t, markdown)); err != nil {
			t.Fatalf("record the count of %s: %v", key, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	returned := reconcileInTheBackground(t, service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	write(moved, 2, threeOfAll)
	write(recounted, 1, twoOfThree)
	writers := map[string][2]string{}
	for _, key := range keys {
		writers[key] = [2]string{
			rowXmin(t, database, "issues", "key", key),
			rowXmin(t, database, "issue_task_progress_rules", "issue_key", key),
		}
	}
	count.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift once both writers had counted")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(publishes) != 1 || publishes[0].err != nil {
		t.Fatalf("the pass published %+v, want one successful publish", publishes)
	}
	requireCounted(t, database, moved, 3, 3, 2)
	requireCounted(t, database, recounted, 2, 3, 1)
	for _, key := range keys {
		after := [2]string{
			rowXmin(t, database, "issues", "key", key),
			rowXmin(t, database, "issue_task_progress_rules", "issue_key", key),
		}
		if after != writers[key] {
			t.Errorf("%s's issue row and stamp were last written by %v, want its writer's %v", key, after, writers[key])
		}
	}
}
