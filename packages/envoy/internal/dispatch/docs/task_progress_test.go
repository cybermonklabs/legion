package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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
// holds two items with one checked, twoOfThree three with two, noneOfOne one unchecked.
const (
	oneOfTwo   = "- [x] a\n- [ ] b\n"
	twoOfThree = "- [x] a\n- [x] b\n- [ ] c\n"
	noneOfOne  = "- [ ] a\n"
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

// appendSpecVersion writes version number of issue key's primary document, holding markdown, and
// nothing else: the version write of a build that records no count, or an earlier build's.
func appendSpecVersion(t *testing.T, database *store.Store, key string, number int, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, $2, $3, '[]' from artifacts where issue_key = $1 and is_primary
	`, key, number, markdown); err != nil {
		t.Fatalf("write version %d of %s: %v", number, key, err)
	}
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

// awaitCounted waits until issue key holds a count at version, then requires it is done of total
// at that version (requireCounted).
func awaitCounted(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	testwait.Until(t, key+" to be counted", func() (int, bool) {
		_, _, counted := taskCount(t, database, key)
		return counted, counted == version
	})
	requireCounted(t, database, key, done, total, version)
}

// requireUncounted fails unless issue key holds no count and is drift.
func requireUncounted(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if done, total, version := taskCount(t, database, key); version != -1 {
		t.Fatalf("%s counted %d/%d at version %d; want no count", key, done, total, version)
	}
	if !taskDrift(t, database, key) {
		t.Fatalf("%s holds no count and is not drift", key)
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

// taskProgressLoop is a reconciliation loop (runTaskProgressReconciliation) whose wakes are the
// test's own channels, so no notification of the database reaches it: it runs a round at its boot,
// when the test wakes it, and at each due time a pass of it asked for. The test hooks' worker counts
// the rounds it has ended.
type taskProgressLoop struct {
	service    *Service
	owed       chan struct{}
	membership chan struct{}
	cancel     context.CancelFunc
	done       chan struct{}
}

// runTaskProgressLoop starts service's loop and stops it when the test ends.
func runTaskProgressLoop(t *testing.T, service *Service) *taskProgressLoop {
	t.Helper()
	return runTaskProgressLoopIn(t, context.Background(), service)
}

// runTaskProgressLoopIn is runTaskProgressLoop on a context of parent, whose values every
// statement the loop sends carries.
func runTaskProgressLoopIn(t *testing.T, parent context.Context, service *Service) *taskProgressLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	loop := &taskProgressLoop{
		service: service, owed: make(chan struct{}, 1), membership: make(chan struct{}, 1),
		cancel: cancel, done: make(chan struct{}),
	}
	go func() {
		defer close(loop.done)
		service.runTaskProgressReconciliation(ctx, loop.owed, loop.membership)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	return loop
}

// runServedTaskProgress starts service's loop as the server starts it
// (RunTaskProgressReconciliation), on the wakes of its store's listener hub, and stops it when the
// test ends.
func runServedTaskProgress(t *testing.T, service *Service) {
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
}

// awaitRounds waits until the worker has ended n rounds.
func (l *taskProgressLoop) awaitRounds(t *testing.T, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		rounds := readWorker(t, l.service).Rounds
		return rounds, rounds >= n
	})
}

// wake signals the loop's owed wake, as a notification on TaskProgressOwedChannel does.
func (l *taskProgressLoop) wake() {
	select {
	case l.owed <- struct{}{}:
	default:
	}
}

// stop cancels the loop's context and waits for it to return.
func (l *taskProgressLoop) stop(t *testing.T) {
	t.Helper()
	l.cancel()
	testwait.Receive(t, "the loop to return once its context ended", l.done)
}

// loopWait is one wait of a loop (duty.WokenLoop.Waiting): the moment its timer is armed for and
// whether it armed one, a rest where it did not, and how many rounds its worker had ended by then.
type loopWait struct {
	at     time.Time
	ok     bool
	rounds int
}

// recordWaits is a taskProgressTest.waiting for service's loop that sends each of its waits on
// waits without blocking the loop: a wait the full channel has no room for is dropped.
func recordWaits(service *Service, waits chan<- loopWait) func(time.Time, bool) {
	return func(at time.Time, ok bool) {
		state, _ := service.ReadTaskProgressWorker()
		select {
		case waits <- loopWait{at: at, ok: ok, rounds: state.Rounds}:
		default:
		}
	}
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

// A count an earlier build writes late - of the latest version, which it wrote with no count, after
// this build had counted and stamped the version before it - leaves the stamp on that earlier
// version, so the count is drift although it names the latest version. The version's commit owed
// the issue, and the earlier build's count leaves it owed: the loop, at rest until it is woken,
// counts it again on its wake and deletes the owed row.
func TestTaskProgressCountsALateOldCountOnItsWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round")
	requireCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "after the boot round,")

	// The earlier build writes version 2 with no count, and its boot pass counts it by its own
	// reading, writing no stamp.
	appendSpecVersion(t, database, key, 2, headingBox)
	storeCount(t, database, key, 2, 3, 2)
	if !taskDrift(t, database, key) {
		t.Fatal("a count of the latest version whose stamp names the version before it is not drift")
	}
	requireTaskOwed(t, database, "after the earlier build's version and its late count,", key)
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("the loop ended %d rounds with no wake, want one", rounds)
	}
	loop.wake()
	loop.awaitRounds(t, 2, "the loop to end the round its wake ran")
	requireCounted(t, database, key, 1, 2, 2)
	requireTaskOwed(t, database, "after the round the wake ran,")
}

// Every production writer of a count writes its stamp in the same statement, so the version, the
// count and the stamp commit together, and a transaction that rolls back commits none of them: an
// upload's or a create's write of a document's text, queued after its version (WriteDocumentText,
// RecordWrittenTaskProgress); a settlement's version (writeVersionTx, RecordTaskProgress); and the
// count a caller records in a transaction of its own after inserting the version row itself
// (RecordTaskProgressMarkdown). A document that is no issue's primary records nothing.
func TestTaskProgressCountsAndRuleCommitTogether(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	artifactID := createIssueDocument(t, database, 1, noneOfOne)
	if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = true where id = $1`, artifactID); err != nil {
		t.Fatalf("make the document DOC-1's spec: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, noneOfOne)
	latest := func() int {
		t.Helper()
		var number int
		if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
			t.Fatalf("read the spec's latest version: %v", err)
		}
		return number
	}

	// The write of a document's text, which queues the count after its own version.
	var written WrittenText
	precondition := liveDocumentToken(t, service, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, twoOfThree, alice, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("write the spec's text: %v", err)
	}
	if written.Version.Number != latest() {
		t.Fatalf("the write stored version %d, and the spec's latest is %d", written.Version.Number, latest())
	}
	requireCounted(t, database, "DOC-1", 2, 3, written.Version.Number)

	// The same write rolled back: no version, and the count and its stamp as they were.
	errAbandoned := errors.New("the test abandons the write")
	precondition = liveDocumentToken(t, service, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := WriteDocumentText(ctx, service, artifactID, noneOfOne, alice, nil, false, precondition); err != nil {
			return err
		}
		return errAbandoned
	}); !errors.Is(err, errAbandoned) {
		t.Fatalf("the abandoned write answered %v, want the test's own error", err)
	}
	if number := latest(); number != written.Version.Number {
		t.Fatalf("the abandoned write left version %d, want %d", number, written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 2, 3, written.Version.Number)

	// A settlement's version, with a box the edit adds.
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [x] d\n"}}, alice, nil); err != nil {
		t.Fatalf("add a task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	settled := latest()
	if settled <= written.Version.Number {
		t.Fatalf("the settlement wrote no version past %d", written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)

	// A settlement that fails after its version write rolls the version, the count and the
	// stamp back together.
	var abandoned atomic.Bool
	service.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && abandoned.CompareAndSwap(false, true) {
			return errAbandoned
		}
		return nil
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [ ] e\n"}}, alice, nil); err != nil {
		t.Fatalf("add another task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if !abandoned.Load() {
		t.Fatal("the settlement never reached the window after its version write")
	}
	if number := latest(); number != settled {
		t.Fatalf("the abandoned settlement left version %d, want %d", number, settled)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)
	service.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireCounted(t, database, "DOC-1", 3, 5, latest())

	// A caller that inserts the version row itself and records the count from its markdown, in
	// one transaction under the issue's owner lock: rolled back, then committed.
	key := seedUncountedIssue(t, database, 1, noneOfOne)
	spec := primaryDocumentOf(t, database, key)
	record := func(commit bool) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
			t.Fatalf("lock %s: %v", key, err)
		}
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')`, spec, threeOfAll); err != nil {
			t.Fatalf("write version 2 of %s: %v", key, err)
		}
		if err := RecordTaskProgressMarkdown(ctx, tx, spec, threeOfAll); err != nil {
			t.Fatalf("record the count of %s: %v", key, err)
		}
		var inside string
		if err := tx.QueryRow(ctx, `
			select i.tasks_done || '/' || i.tasks_total || '@' || i.tasks_version || ' ' || r.counted_version || ' ' || r.rule
			from issues i join issue_task_progress_rules r on r.issue_key = i.key where i.key = $1
		`, key).Scan(&inside); err != nil {
			t.Fatalf("read the count inside its transaction: %v", err)
		}
		if want := "3/3@2 2 " + TaskProgressRule; inside != want {
			t.Fatalf("inside its transaction %s counts %q, want %q", key, inside, want)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(false)
	requireUncounted(t, database, key)
	if stamped, rule := taskStamp(t, database, key); stamped != -1 {
		t.Fatalf("a rolled back count left a stamp of version %d by %q", stamped, rule)
	}
	record(true)
	requireCounted(t, database, key, 3, 3, 2)

	// A document that is no issue's primary owns no issue row: its count records nothing.
	other := createIssueDocument(t, database, 2, threeOfAll)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := RecordTaskProgressMarkdown(ctx, tx, other, threeOfAll); err != nil {
		t.Fatalf("record the count of a document that is no spec: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if done, total, version := taskCount(t, database, "DOC-2"); version != -1 {
		t.Fatalf("DOC-2, whose document is no spec, counted %d/%d at version %d", done, total, version)
	}
	if stamped, _ := taskStamp(t, database, "DOC-2"); stamped != -1 {
		t.Fatalf("DOC-2, whose document is no spec, holds a stamp of version %d", stamped)
	}
}

// An owed issue whose owner lock a writer holds through the boot round - its pass's own retries
// included - stays owed, and the round ends with drift left and a due time. The writer then lets
// go and writes nothing, which no notification announces: the pass at that due time counts the
// issue and deletes its owed row, with no wake. The loop then rests and runs on: it returns only
// when its context ends, since it runs for the life of the service.
func TestAnOwedIssueAWriterHoldsIsCountedOnceItsLockFrees(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	free := seedUncountedIssue(t, database, 1, oneOfTwo)
	held := seedUncountedIssue(t, database, 2, twoOfThree)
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
	service, _ := hookedTaskProgressService(t, database, Deps{})

	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the boot round to end with the held issue left")
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:drift left"; got != want {
		t.Fatalf("after the boot round the worker reads %s, want %s", got, want)
	}
	requireCounted(t, database, free, 1, 2, 1)
	requireUncounted(t, database, held)
	requireTaskOwed(t, database, "while the writer holds it,", held)

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	awaitCounted(t, database, held, 2, 3, 1)
	requireTaskOwed(t, database, "once the held issue is counted,")
	loop.awaitRounds(t, 2, "the loop to end the round its due time ran")
	loop.stop(t)
}

// A batch's count phase holds nothing: while it counts - parked there, as a parse that takes long
// would hold it - its backends hold no transaction and no advisory lock. A version written in the
// meanwhile makes the count it took stale, and the publish discards it: the issue's count stays
// drift, and the pass counts the new version.
func TestTaskProgressParsingHoldsNoTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	moved, kept := keys[0], keys[1]
	rig := newLifetimeRig(t, database)
	count, nextCount := newParkOnce(t), newParkOnce(t)
	calls := 0
	rig.test.inCount = func(context.Context, []string) {
		calls++
		switch calls {
		case 1:
			count.park(0)
		case 2:
			nextCount.park(0)
		}
	}

	returned := reconcileInTheBackground(t, rig.service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	var open, advisory int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pg_stat_activity
		        where datname = current_database() and application_name = $1 and xact_start is not null),
		       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		        where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
		          and a.application_name = $1)
	`, workerApplication).Scan(&open, &advisory); err != nil {
		t.Fatalf("read what the worker holds while it counts: %v", err)
	}
	if open != 0 || advisory != 0 {
		t.Fatalf("while it counts the worker holds %d transactions and %d advisory locks, want none", open, advisory)
	}
	appendSpecVersion(t, database, moved, 2, threeOfAll)
	count.free()
	testwait.Receive(t, "the next batch to park after the first publish", nextCount.parked)
	requireUncounted(t, database, moved)
	requireCounted(t, database, kept, 2, 3, 1)
	nextCount.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift once nothing was held")
	}

	rig.requireEndedInTime(t, "a parked count")
	requireCounted(t, database, moved, 3, 3, 2)
	requireCounted(t, database, kept, 2, 3, 1)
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
		if err := RecordTaskProgressMarkdown(ctx, tx, spec, markdown); err != nil {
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

// Every wait of the loop ends with its context, and none of them holds a transaction or an owner
// lock: the wait for the retry of an issue a writer held - an hour here, past any bound of the
// test - and the rest after a round that left nothing owed.
func TestTaskProgressCancellationReleasesItsWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	held := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: keys[0] + "'s owner lock"}, store.IssueOwner(keys[0]))
	rig := newLifetimeRig(t, database)
	requireHoldsNothing := func(what string) {
		t.Helper()
		var open, locks int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from pg_stat_activity
			        where datname = current_database() and application_name = $1 and xact_start is not null),
			       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
			        where l.database = (select oid from pg_database where datname = current_database())
			          and a.application_name = $1 and l.locktype = 'advisory')
		`, workerApplication).Scan(&open, &locks); err != nil {
			t.Fatalf("read what the worker holds %s: %v", what, err)
		}
		if open != 0 || locks != 0 {
			t.Fatalf("%s the worker holds %d transactions and %d advisory locks, want none", what, open, locks)
		}
	}

	rig.test.firstRetry = time.Hour
	retrying := runTaskProgressLoop(t, rig.service)
	retrying.awaitRounds(t, 1, "the boot round to give up on the held issue")
	requireHoldsNothing("while the loop waits for its retry")
	retrying.stop(t)
	requireUncounted(t, database, keys[0])
	requireCounted(t, database, keys[1], 2, 3, 1)

	held.Release()
	resting := runTaskProgressLoop(t, rig.service)
	resting.awaitRounds(t, 2, "the second loop to end its boot round")
	requireCounted(t, database, keys[0], 1, 2, 1)
	requireHoldsNothing("while the loop rests")
	resting.stop(t)
	rig.requireEndedInTime(t, "a cancelled retry wait and a cancelled rest")
}

// A version an older build writes with no count - by SQL here, as a build that records none writes
// it - owes its issue at the version's commit: the row is in task_progress_owed once the insert
// commits, while the worker is held at rest. Once resumed, the loop, woken by the trigger's
// notification on TaskProgressOwedChannel, counts and stamps the version and deletes the row in the
// transaction that writes the count. The loop runs as the server runs it
// (RunTaskProgressReconciliation), on the test store's own listener hub.
func TestAVersionAnOlderBuildWritesUncountedIsCountedOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	runServedTaskProgress(t, service)
	awaitCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "once the boot round has counted the seeded issue,")

	pauseWorker(t, service)
	appendSpecVersion(t, database, key, 2, twoOfThree)
	requireTaskOwed(t, database, "once a version with no count has committed,", key)
	if _, _, version := taskCount(t, database, key); version != 1 {
		t.Fatalf("%s counted at version %d while the worker is held, want its count of version 1", key, version)
	}
	resumeWorker(t, service)
	awaitCounted(t, database, key, 2, 3, 2)
	requireTaskOwed(t, database, "once the version is counted,")
}

// A write of this build owes nothing: every writer of a version records its count and stamp in the
// version's own transaction, so the version's trigger finds the count current at the commit. A
// document write through the service, a settlement's version, and an issue created as the create
// route makes one - the issue, its spec, the spec's version and the count in one transaction - each
// leave task_progress_owed empty. The control, the same create with no count, owes its issue.
func TestAVersionThisBuildCountsOwesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	artifactID := createIssueDocument(t, database, 1, noneOfOne)
	if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = true where id = $1`, artifactID); err != nil {
		t.Fatalf("make the document DOC-1's spec: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, noneOfOne)
	// The fixture's issue was inserted with no count and no spec, which owes it; the writes below
	// are the ones under test.
	if _, err := database.Pool.Exec(ctx, `delete from task_progress_owed`); err != nil {
		t.Fatalf("empty the owed issues the fixture left: %v", err)
	}

	precondition := liveDocumentToken(t, service, artifactID)
	var written WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, twoOfThree, alice, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("write the spec's text: %v", err)
	}
	requireCounted(t, database, "DOC-1", 2, 3, written.Version.Number)
	requireTaskOwed(t, database, "after a document write through the service,")

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [x] d\n"}}, alice, nil); err != nil {
		t.Fatalf("add a task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	var settled int
	if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&settled); err != nil {
		t.Fatalf("read the spec's latest version: %v", err)
	}
	if settled <= written.Version.Number {
		t.Fatalf("the settlement wrote no version past %d", written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)
	requireTaskOwed(t, database, "after a settlement's version,")

	create := func(number int, count bool) string {
		t.Helper()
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
		var spec string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, 'TP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text
		`, key).Scan(&spec); err != nil {
			t.Fatalf("create the spec of %s: %v", key, err)
		}
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, spec, oneOfTwo); err != nil {
			t.Fatalf("write version 1 of %s: %v", key, err)
		}
		if count {
			if err := RecordTaskProgressMarkdown(ctx, tx, spec, oneOfTwo); err != nil {
				t.Fatalf("record the count of %s: %v", key, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return key
	}
	counted := create(1, true)
	requireCounted(t, database, counted, 1, 2, 1)
	requireTaskOwed(t, database, "after an issue's creation with its count,")
	uncounted := create(2, false)
	requireTaskOwed(t, database, "after an issue's creation with no count,", uncounted)
}

// loopMark marks the context of a loop whose statements a loopTracer keeps.
type loopMark struct{}

// explainingMark marks the context of a statement a loopTracer sends itself, which it neither
// keeps nor explains.
type explainingMark struct{}

// loopStatement is one statement a loopTracer kept: its SQL and the arguments it was sent with.
type loopStatement struct {
	sql  string
	args []any
}

// explainedStatement is a statement a loopTracer explained: its SQL and its plan as it ran.
type explainedStatement struct {
	sql  string
	plan explainedPlan
}

// loopTracer is a pgx tracer that keeps each statement whose context carries loopMark, with its
// arguments, in the order they started; and, once armed, first runs `explain (analyze, buffers)` of
// each such statement on the connection that is about to send it, inside a savepoint it rolls back
// where that connection is in a transaction, or in a transaction it rolls back where it is not. So
// each plan reads exactly the state the statement then runs on, the rows its own transaction wrote
// and deleted included, and leaves nothing of its own behind. It skips the statements of control,
// those that open and end a transaction.
type loopTracer struct {
	control map[string]bool
	armed   atomic.Bool

	mu        sync.Mutex
	sent      []loopStatement
	explained []explainedStatement
	failures  []error
}

func (l *loopTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(loopMark{}) == nil || ctx.Value(explainingMark{}) != nil {
		return ctx
	}
	statement := loopStatement{sql: data.SQL, args: slices.Clone(data.Args)}
	l.mu.Lock()
	l.sent = append(l.sent, statement)
	l.mu.Unlock()
	if !l.armed.Load() || l.control[data.SQL] {
		return ctx
	}
	plan, err := explainOn(context.WithValue(ctx, explainingMark{}, true), conn, statement)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.failures = append(l.failures, fmt.Errorf("explain %q: %w", statement.sql, err))
	} else {
		l.explained = append(l.explained, explainedStatement{sql: statement.sql, plan: plan})
	}
	return ctx
}

func (l *loopTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *loopTracer) statements() []loopStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sent)
}

// since answers what the tracer explained from the first'th statement it explained on, and the
// failures of its explains.
func (l *loopTracer) since(first int) ([]explainedStatement, []error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.explained[first:]), slices.Clone(l.failures)
}

// count is how many statements the tracer has explained.
func (l *loopTracer) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.explained)
}

// explainOn runs statement under `explain (analyze, buffers, format json)` on conn, with the
// arguments it is about to be sent with, inside a savepoint it rolls back where conn is in a
// transaction, or in a transaction it rolls back where conn is in none, so the statement runs as it
// is about to and nothing of it stays.
func explainOn(ctx context.Context, conn *pgx.Conn, statement loopStatement) (explainedPlan, error) {
	open, undo := "savepoint loop_explain", "rollback to savepoint loop_explain; release savepoint loop_explain"
	switch conn.PgConn().TxStatus() {
	case 'I':
		open, undo = "begin", "rollback"
	case 'T':
	default:
		return explainedPlan{}, errors.New("the connection's transaction has failed")
	}
	if _, err := conn.Exec(ctx, open, pgx.QueryExecModeSimpleProtocol); err != nil {
		return explainedPlan{}, err
	}
	var plan explainedPlan
	err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement.sql, statement.args...).Scan(&plan.text)
	if _, undone := conn.Exec(context.WithoutCancel(ctx), undo, pgx.QueryExecModeSimpleProtocol); undone != nil && err == nil {
		err = undone
	}
	if err != nil {
		return explainedPlan{}, err
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan.text), &explained); err != nil || len(explained) != 1 {
		return explainedPlan{}, fmt.Errorf("read the plan: %v: %s", err, plan.text)
	}
	plan.root = explained[0].Plan
	return plan, nil
}

// rowsRead is how many rows of table every scan of it in the plan examined as it ran, each scan's
// rows answered and removed by its filter and its recheck, over every loop of it, and the scans
// that read them by their node types.
func (p explainedPlan) rowsRead(table string) (rows float64, scans []string) {
	p.hasNode(func(node planNode) bool {
		if node.RelationName == table && strings.HasSuffix(node.NodeType, "Scan") {
			rows += (node.ActualRows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.ActualLoops
			scans = append(scans, node.NodeType)
		}
		return false
	})
	return rows, scans
}

// relationsRead is every relation a node that ran at least once scanned.
func (p explainedPlan) relationsRead() []string {
	var relations []string
	p.hasNode(func(node planNode) bool {
		if node.RelationName != "" && node.ActualLoops > 0 && !slices.Contains(relations, node.RelationName) {
			relations = append(relations, node.RelationName)
		}
		return false
	})
	slices.Sort(relations)
	return relations
}

// No pass reads every issue, whether the loop rests or is woken.
//
// A thousand issues are counted and stamped before the loop starts. After its boot round, the
// loop makes no statement and ends no round over an hour of its clock and more than a minute of
// the real clock: the loop runs on a fake clock (Deps.Clock), so the hour passes when the test
// moves it, and a timer of the real clock, as the minute's tick of the reconciliation before the
// owed table was, is reached only by holding the real clock past it. Its pool's tracer keeps each
// statement whose context carries the loop's mark, so what it keeps is what the loop sent.
//
// Then three of the issues are owed, by versions written with no count, and the loop is woken.
// Each statement the woken pass sends runs first under `explain (analyze)` on its own connection,
// in a savepoint rolled back before it runs (loopTracer), so each plan reads the state the
// statement runs on, the owed rows its transaction has not yet deleted included. Every scan of
// issues in those plans examines at most the three owed issues' rows. A wake with nothing owed
// then sends one statement, which reads task_progress_owed alone.
//
// Control: a statement in the publish, before its write, that counts every issue while
// task_progress_owed holds a row, fails this test on its scan of issues.
func TestNoPassReadsEveryIssueWhileNothingIsOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedCountedIssues(t, database, 1000)
	requireTaskOwed(t, database, "once the counted issues have committed,")

	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake,
		NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	started := time.Now()
	loop := runTaskProgressLoopIn(t, context.WithValue(context.Background(), loopMark{}, true), service)
	var booted loopWait
	for booted.rounds < 1 {
		booted = testwait.Receive(t, "the loop's wait after its boot round", waits)
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("after its boot round the worker reads %s, want %s", got, want)
	}
	boot := len(tracer.statements())
	if boot == 0 {
		t.Fatal("the tracer kept no statement of the boot round, so it would keep none the hour sent either")
	}

	end := fake.Now().Add(time.Hour)
	fake.Advance(time.Hour)
	if booted.ok && !booted.at.After(end) {
		testwait.Receive(t, "the loop's wait after the pass its timer ran", waits)
	}
	testwait.Span(t, time.Until(started.Add(time.Minute+5*time.Second)),
		"a loop at rest leaves no state to wait on; a timer of the real clock, which neither Deps.Clock "+
			"nor synctest.Wait reaches, the loop talking to Postgres, fires only once its minute has passed; "+
			"and no later action of the test shows a round it was not woken for")
	if sent := tracer.statements()[boot:]; len(sent) != 0 {
		t.Fatalf("an hour of the loop's clock and %s of the real one sent %d statements, want none: %v",
			time.Since(started).Round(time.Second), len(sent), sent)
	}
	if booted.ok {
		t.Fatalf("after its boot round the loop waits for a timer at %s, want a rest with none", booted.at.Format(time.RFC3339))
	}
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("an hour of the loop's clock and %s of the real one ran %d rounds after its boot round, want none",
			time.Since(started).Round(time.Second), rounds-1)
	}

	owed := keys[:3]
	for _, key := range owed {
		appendSpecVersion(t, database, key, 2, twoOfThree)
	}
	requireTaskOwed(t, database, "once three versions with no count have committed,", owed...)
	tracer.armed.Store(true)
	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round its wake ran"); rested.rounds != 2 {
		t.Fatalf("once woken the loop rested after %d rounds, want its boot round and the woken one", rested.rounds)
	}
	for _, key := range owed {
		requireCounted(t, database, key, 2, 3, 2)
	}
	woken, failures := tracer.since(0)
	if len(failures) > 0 {
		t.Fatalf("explaining the woken pass's statements failed: %v", failures)
	}
	if len(woken) == 0 {
		t.Fatal("the tracer explained no statement of the woken pass")
	}
	for _, statement := range woken {
		if read, scans := statement.plan.rowsRead("issues"); read > float64(len(owed)) {
			t.Errorf("a statement of the woken pass examined %v rows of issues through %v, want at most the %d owed: %s\n%s",
				read, scans, len(owed), statement.sql, statement.plan.text)
		}
	}

	first := tracer.count()
	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round a wake with nothing owed ran"); rested.rounds != 3 {
		t.Fatalf("woken with nothing owed the loop rested after %d rounds, want 3", rested.rounds)
	}
	idle, failures := tracer.since(first)
	if len(failures) > 0 {
		t.Fatalf("explaining the statements of the wake with nothing owed failed: %v", failures)
	}
	if len(idle) != 1 {
		t.Fatalf("a wake with nothing owed sent %d statements besides its begin and commit, want the owed table's read alone: %v", len(idle), idle)
	}
	if read := idle[0].plan.relationsRead(); !slices.Equal(read, []string{"task_progress_owed"}) {
		t.Errorf("a wake with nothing owed read %v, want task_progress_owed alone: %s\n%s", read, idle[0].sql, idle[0].plan.text)
	}
}

// A pass reads the owed rows a page at a time: with a backlog of many pages, each statement of the
// pass examines at most one page of task_progress_owed's rows (taskProgressBatch), on its first
// page and on each later one. Two hundred counted issues are owed three rows each, twelve pages of
// rows, and analyzed. Each statement the pass sends runs first under `explain (analyze)` on its own
// connection (loopTracer), against the state it runs on. The pass deletes every row, since every
// issue is current.
func TestAPassReadsTheOwedRowsAPageAtATime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedCountedIssues(t, database, 200)
	if _, err := database.Pool.Exec(ctx, `insert into task_progress_owed (issue_key) select k from unnest($1::text[]) k, generate_series(1, 3)`, keys); err != nil {
		t.Fatalf("owe each issue three rows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze task_progress_owed`); err != nil {
		t.Fatalf("read the owed rows' statistics: %v", err)
	}
	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	service, _ := taskProgressService(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer }))
	tracer.armed.Store(true)
	passed := make(chan bool, 1)
	go func() { passed <- service.ReconcileTaskProgress(context.WithValue(ctx, loopMark{}, true)) }()
	if testwait.Receive(t, "the pass to return", passed) {
		t.Fatal("the pass left drift with nothing held")
	}
	requireTaskOwed(t, database, "once the pass has ended,")
	explained, failures := tracer.since(0)
	if len(failures) > 0 {
		t.Fatalf("explaining the pass's statements failed: %v", failures)
	}
	snapshots := 0
	for _, statement := range explained {
		if statement.sql == taskProgressSnapshot {
			snapshots++
		}
		if read, scans := statement.plan.rowsRead("task_progress_owed"); read > taskProgressBatch {
			t.Errorf("a statement of the pass examined %v owed rows through %v, want at most a page of %d: %s\n%s",
				read, scans, taskProgressBatch, statement.sql, statement.plan.text)
		}
	}
	if want := 3 * len(keys) / taskProgressBatch; snapshots < want {
		t.Errorf("the pass read %d pages, want at least the %d its %d owed rows fill", snapshots, want, 3*len(keys))
	}
}

// A count a stamp of another rule vouches for is owed at the loop's boot: no trigger follows a
// stamp, so nothing owes it before, and the boot round counts it again by this build's rule. The
// control, an issue counted and stamped by this build, is not written.
func TestAStampOfAnotherRuleIsOwedAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, headingBox, oneOfTwo)
	stale, control := keys[0], keys[1]
	counter, _ := taskProgressService(t, database)
	if reconcilePass(t, counter) {
		t.Fatal("the pass left drift with nothing held")
	}
	// The count an earlier rule took of the heading's box, stamped by that rule.
	storeCount(t, database, stale, 2, 3, 1)
	stampCount(t, database, stale, 1, "old-rule")
	requireTaskOwed(t, database, "after a stamp of another rule,")
	controlStamp := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control)

	service, _ := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round")
	requireCounted(t, database, stale, 1, 2, 1)
	requireCounted(t, database, control, 1, 2, 1)
	if after := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control); after != controlStamp {
		t.Errorf("the control's stamp was written again (xmin %s, was %s)", after, controlStamp)
	}
	requireTaskOwed(t, database, "after the boot round,")
}

// A count a stamp of another rule vouches for, written after the loop's boot, is owed once a
// process leaves the registry, as a process of another build, which stamps by its own rule, leaves
// it at the end of a roll. The loop runs as the server runs it (RunTaskProgressReconciliation). The
// test holds the listener hub's first dial until the boot round has ended, so the signal the
// membership wake takes after the hub's LISTEN comes after the boot and owes the stamps once more;
// once the loop has owed them twice, the test writes the stamp, so only a change of membership
// after that can owe it. The delete of a registry row notifies processes.MembershipChannel at its
// commit (migration 20261217042200).
func TestAStampOfAnotherRuleIsOwedWhenAProcessLeaves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	key := seedUncountedIssue(t, database, 1, headingBox)
	var instance string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), '{fingerprint}', $1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process: %v", err)
	}
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	var owed atomic.Int64
	service.taskProgressTest = &taskProgressTest{rulesOwed: func() { owed.Add(1) }}
	listen := storetest.HoldListenerHubDial(t, database)
	runServedTaskProgress(t, service)
	awaitCounted(t, database, key, 1, 2, 1)
	loop := testwait.Until(t, "the loop to end its boot round", func() (TaskProgressWorkerState, bool) {
		state := readWorker(t, service)
		return state, state.Rounds >= 1
	})
	if steps := owed.Load(); steps != 1 || loop.Rounds != 1 {
		t.Fatalf("before the hub listened the loop had ended %d rounds and owed the other rules' stamps %d times, want its boot round and its one owe step", loop.Rounds, steps)
	}
	listen()
	testwait.Until(t, "the loop to owe the other rules' stamps on its membership wake's signal after the hub's LISTEN", func() (int64, bool) {
		steps := owed.Load()
		return steps, steps >= 2
	})

	storeCount(t, database, key, 2, 3, 1)
	stampCount(t, database, key, 1, "old-rule")
	requireTaskOwed(t, database, "after a stamp of another rule,")
	if steps := owed.Load(); steps != 2 {
		t.Fatalf("the loop owed the other rules' stamps %d times with no change of membership, want 2", steps)
	}
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("deregister the process: %v", err)
	}
	testwait.Until(t, "the stamp of another rule to be counted again", func() (string, bool) {
		_, rule := taskStamp(t, database, key)
		return rule, rule == TaskProgressRule
	})
	requireCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "once the stamp is counted again,")
}

// The stamps of another rule are owed in batches, each owed and committed in a transaction of its
// own, until a batch finds fewer stamps than it may take: a boot whose stamps of another rule
// outnumber a batch owes every one of them, no transaction owing more than a batch, and an issue
// that is owed already gets no second row. Its round then counts each issue again by this build's
// rule. The batch is three here (taskProgressTest.oweBatch), and seven issues hold a stamp of
// another rule, one of them owed before the loop starts. The test reads how many rows
// task_progress_owed holds as each owe transaction ends: nothing else writes it during the step.
func TestTheStampsOfAnotherRuleAreOwedInBatchesUntilNoneIsLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const batch = 3
	keys := seedUncountedIssues(t, database, oneOfTwo, oneOfTwo, oneOfTwo, oneOfTwo, oneOfTwo, oneOfTwo, oneOfTwo)
	counter, _ := taskProgressService(t, database)
	if reconcilePass(t, counter) {
		t.Fatal("the pass left drift with nothing held")
	}
	for _, key := range keys {
		storeCount(t, database, key, 2, 2, 1)
		stampCount(t, database, key, 1, "an-earlier-rule")
	}
	requireTaskOwed(t, database, "after the stamps of another rule,")
	oweAgain(t, database, keys[0])
	service, _ := hookedTaskProgressService(t, database, Deps{})
	var mu sync.Mutex
	var owedAfter []int
	var failures []error
	service.taskProgressTest = &taskProgressTest{
		oweBatch: batch,
		afterTransaction: func(record taskProgressTransaction) {
			if record.phase != "owe" {
				return
			}
			var owed int
			err := database.Pool.QueryRow(context.Background(), `select count(*) from task_progress_owed`).Scan(&owed)
			mu.Lock()
			defer mu.Unlock()
			if err := errors.Join(record.err, err); err != nil {
				failures = append(failures, err)
				return
			}
			owedAfter = append(owedAfter, owed)
		},
	}
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the boot round to end")
	mu.Lock()
	defer mu.Unlock()
	if len(failures) > 0 {
		t.Fatalf("the owe transactions failed: %v", failures)
	}
	before := 1
	for index, owed := range owedAfter {
		if owed-before > batch {
			t.Errorf("owe transaction %d of %d owed %d issues, want at most a batch of %d", index+1, len(owedAfter), owed-before, batch)
		}
		before = owed
	}
	if before != len(keys) {
		t.Errorf("the owe transactions left %d rows owed (%v after each), want one for each of the %d issues a stamp of another rule vouches for, the one owed before among them",
			before, owedAfter, len(keys))
	}
	for _, key := range keys {
		requireCounted(t, database, key, 1, 2, 1)
	}
	requireTaskOwed(t, database, "after the boot round,")
}

// planNode is a node of a plan as `explain (format json)` writes it, with what `analyze` adds:
// the rows it answered and its loops, and the rows its filter and its recheck removed, each an
// average over its loops.
type planNode struct {
	NodeType                  string     `json:"Node Type"`
	RelationName              string     `json:"Relation Name"`
	IndexName                 string     `json:"Index Name"`
	ActualRows                float64    `json:"Actual Rows"`
	ActualLoops               float64    `json:"Actual Loops"`
	RowsRemovedByFilter       float64    `json:"Rows Removed by Filter"`
	RowsRemovedByIndexRecheck float64    `json:"Rows Removed by Index Recheck"`
	Plans                     []planNode `json:"Plans"`
}

// explainedPlan is the plan of one statement, as its nodes and as the text explain wrote.
type explainedPlan struct {
	text string
	root planNode
}

// hasNode is whether a node of the plan holds.
func (p explainedPlan) hasNode(holds func(planNode) bool) bool {
	nodes := []planNode{p.root}
	for len(nodes) > 0 {
		node := nodes[len(nodes)-1]
		nodes = append(nodes[:len(nodes)-1], node.Plans...)
		if holds(node) {
			return true
		}
	}
	return false
}

// scansIndex is whether the plan reads rows through index.
func (p explainedPlan) scansIndex(index string) bool {
	return p.hasNode(func(node planNode) bool {
		switch node.NodeType {
		case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
			return node.IndexName == index
		}
		return false
	})
}

// scansTable is whether the plan reads the whole of table.
func (p explainedPlan) scansTable(table string) bool {
	return p.hasNode(func(node planNode) bool { return node.NodeType == "Seq Scan" && node.RelationName == table })
}

// explainPage runs statement, with the arguments it was sent with, prepared and under `explain
// (analyze, format json)`, in a transaction of database's pool that it rolls back, under
// plan_cache_mode mode and each of settings: force_custom_plan plans it for those arguments,
// force_generic_plan for no value, as a prepared statement may run from its sixth call on. EXPLAIN
// EXECUTE takes its EXECUTE arguments as SQL expressions, not as bind parameters of the outer
// statement, so they are written in as literals. The prepared statement outlives the transaction,
// so it is deallocated before the rollback.
func explainPage(t *testing.T, database *store.Store, mode string, statement loopStatement, settings ...string) explainedPlan {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	steps := append([]string{"set local plan_cache_mode = " + mode}, settings...)
	for _, step := range append(steps, "prepare owe_page as "+statement.sql) {
		if _, err := tx.Exec(ctx, step, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	values := make([]string, len(statement.args))
	for index, arg := range statement.args {
		if text, ok := arg.(string); ok {
			values[index] = store.QuoteLiteral(text)
		} else {
			values[index] = fmt.Sprint(arg)
		}
	}
	var plan explainedPlan
	explain := "explain (analyze, format json) execute owe_page(" + strings.Join(values, ", ") + ")"
	if err := tx.QueryRow(ctx, explain, pgx.QueryExecModeSimpleProtocol).Scan(&plan.text); err != nil {
		t.Fatalf("%s under %s: %v", explain, mode, err)
	}
	if _, err := tx.Exec(ctx, "deallocate owe_page", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("deallocate the prepared statement: %v", err)
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan.text), &explained); err != nil || len(explained) != 1 {
		t.Fatalf("read the plan under %s: %v: %s", mode, err, plan.text)
	}
	plan.root = explained[0].Plan
	return plan
}

// The step that owes the stamps of another rule reads them a page at a time through the index of
// the stamps by rule and key (issue_task_progress_rules_rule, migration 20261217042205): each page
// reads at most a batch of stamps, whether their issues are owed already or not, and never the
// whole table, in each plan Postgres can run it with: the custom plan, made for the cursor and the
// batch a call binds, and the generic plan, made for no value. Of two thousand counted issues, four
// hundred are stamped by a rule below this build's and two hundred by one above it, and three
// hundred and a hundred and fifty of those are owed already. The step runs with a batch of fifty,
// its pool's tracer keeps each page it sends, and each page is then explained again with every
// issue it could owe owed. The control explains each page with every index scan turned off, which
// leaves it reading the whole table of stamps: the same check finds that read, so it can fail.
func TestTheStepThatOwesTheStampsOfAnotherRuleReadsThemThroughTheirIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const batch = 50
	seedCountedIssues(t, database, 2000)
	for _, step := range []string{
		`update issue_task_progress_rules set rule = 'an-earlier-rule' where issue_key in (select 'TP-' || g from generate_series(1, 400) g)`,
		`update issue_task_progress_rules set rule = 'zz-a-later-rule' where issue_key in (select 'TP-' || g from generate_series(401, 600) g)`,
		`insert into task_progress_owed (issue_key) select 'TP-' || g from generate_series(1, 300) g`,
		`insert into task_progress_owed (issue_key) select 'TP-' || g from generate_series(401, 550) g`,
		`analyze issue_task_progress_rules, task_progress_owed`,
	} {
		if _, err := database.Pool.Exec(ctx, step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	tracer := &loopTracer{}
	service, _ := taskProgressService(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer }))
	service.taskProgressTest = &taskProgressTest{oweBatch: batch}
	if !service.oweOtherRules(context.WithValue(ctx, loopMark{}, true)) {
		t.Fatal("the step that owes the stamps of another rule failed")
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(distinct issue_key) from task_progress_owed`).Scan(&owed); err != nil || owed != 600 {
		t.Fatalf("after the step %d issues are owed (%v), want the 600 a stamp of another rule vouches for", owed, err)
	}
	control := map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}
	var pages []loopStatement
	for _, statement := range tracer.statements() {
		if !control[statement.sql] {
			pages = append(pages, statement)
		}
	}
	if len(pages) < 4 {
		t.Fatalf("the step sent %d pages, want several: %v", len(pages), pages)
	}
	noIndex := []string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off", "set local enable_bitmapscan = off"}
	for index, page := range pages {
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			plan := explainPage(t, database, mode, page)
			if read, scans := plan.rowsRead("issue_task_progress_rules"); read > batch ||
				!plan.scansIndex("issue_task_progress_rules_rule") || plan.scansTable("issue_task_progress_rules") {
				t.Errorf("under %s page %d of %d (%v) read %v stamps through %v, want at most a batch of %d through issue_task_progress_rules_rule alone: %s\n%s",
					mode, index+1, len(pages), page.args, read, scans, batch, page.sql, plan.text)
			}
			if plan := explainPage(t, database, mode, page, noIndex...); plan.scansIndex("issue_task_progress_rules_rule") ||
				!plan.scansTable("issue_task_progress_rules") {
				t.Errorf("under %s with no index scan the control's plan of page %d still reads the stamps through issue_task_progress_rules_rule, or not the whole table, so the check cannot fail: %s",
					mode, index+1, plan.text)
			}
		}
	}
}

// A notification sent while the listener hub has no connection reaches no one, and the hub's
// signal of every wake after its next LISTEN runs the loop. The hub's connection is ended and its
// redial held (storetest.DropListenerHub) before the loop starts, so the loop's wakes are
// registered while the hub has none, and the signal after the redial's LISTEN is the first they
// can take. The loop runs as the server runs it (RunTaskProgressReconciliation), on a clock the
// test never moves, so no timer of its can run a round: it rests after its boot round; a version
// with no count, committed then by SQL as a build that records none writes it, is owed and stays
// uncounted while the redial is held; and once the hub redials, the loop counts it.
func TestAMissedNotifyIsCaughtByTheHubsReconnectWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	testwait.Receive(t, "the listener hub's first LISTEN", database.Pool.Wake(TaskProgressOwedChannel))
	release := storetest.DropListenerHub(t, database)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true,
		Clock: clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)), NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	runServedTaskProgress(t, service)
	if rested := awaitRest(t, waits, "the loop to rest after its boot round"); rested.rounds != 1 {
		t.Fatalf("the loop first rested after %d rounds, want its boot round alone", rested.rounds)
	}
	requireCounted(t, database, key, 1, 2, 1)

	appendSpecVersion(t, database, key, 2, twoOfThree)
	requireTaskOwed(t, database, "once a version with no count has committed while the hub has no connection,", key)
	if _, _, version := taskCount(t, database, key); version != 1 {
		t.Fatalf("%s counted at version %d while the hub has no connection, want its count of version 1", key, version)
	}
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("the loop ended %d rounds while the hub had no connection, want its boot round alone", rounds)
	}

	release()
	awaitRest(t, waits, "the loop to rest after the round the hub's redial ran")
	if state := readWorker(t, service); state.Rounds < 2 || state.LastRound.Cause != TaskProgressOwed || state.LastRound.DriftLeft {
		t.Fatalf("once the hub redialed the worker reads %s, want a round the redial's wake ran that left no drift", workerShape(state))
	}
	requireCounted(t, database, key, 2, 3, 2)
	requireTaskOwed(t, database, "once the version is counted,")
}

// A restore takes the owed rows back with the counts, the stamps and the versions they describe,
// so it leaves nothing settled owed and nothing owed settled. The backup is a consistent snapshot
// in which one issue is owed and its count stale, beside one counted; the loop then counts the
// stale one; the restore puts every table the drift reads back as the backup held it - the counts
// of issues, issue_task_progress_rules and task_progress_owed rewritten, the owed rows with the
// ids they held, and the artifacts and versions found as they were, since a count writes neither;
// and once the loop boots again no issue is drift and nothing is owed. The loop runs on wakes of the
// test's own that nothing signals, so its boot round alone counts what the restore owed.
func TestARestoreThatRewindsTheOwedTableLeavesNoDrift(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	stale, settled := keys[0], keys[1]
	counter, _ := taskProgressService(t, database)
	if reconcilePass(t, counter) {
		t.Fatal("the pass left drift with nothing held")
	}
	appendSpecVersion(t, database, stale, 2, threeOfAll)
	requireTaskOwed(t, database, "before the backup,", stale)
	exec := func(what string, statements ...string) {
		t.Helper()
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %s: %v", what, statement, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("take the backup",
		`create table backup_counts as select key, tasks_done, tasks_total, tasks_version from issues`,
		`create table backup_stamps as select issue_key, counted_version, rule from issue_task_progress_rules`,
		`create table backup_owed as select id, issue_key, owed_at from task_progress_owed`,
		`create table backup_artifacts as select id, issue_key, is_primary from artifacts`,
		`create table backup_versions as select artifact_id, number from artifact_versions`)

	if reconcilePass(t, counter) {
		t.Fatal("the pass left drift with nothing held")
	}
	requireCounted(t, database, stale, 3, 3, 2)
	requireTaskOwed(t, database, "once the stale issue is counted,")

	exec("restore the backup",
		`update issues i set tasks_done = b.tasks_done, tasks_total = b.tasks_total, tasks_version = b.tasks_version
		 from backup_counts b where b.key = i.key`,
		`delete from issue_task_progress_rules`,
		`insert into issue_task_progress_rules (issue_key, counted_version, rule) select issue_key, counted_version, rule from backup_stamps`,
		`delete from task_progress_owed`,
		`insert into task_progress_owed (id, issue_key, owed_at) overriding system value select id, issue_key, owed_at from backup_owed`)
	var restored int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from ((select id, issue_key, owed_at from task_progress_owed except select * from backup_owed)
		                      union all (select * from backup_owed except select id, issue_key, owed_at from task_progress_owed)) o
	`).Scan(&restored); err != nil {
		t.Fatalf("compare the owed rows with the backup: %v", err)
	}
	if restored != 0 {
		t.Fatalf("%d owed rows differ from the backup after the restore", restored)
	}
	var moved int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from ((select id, issue_key, is_primary from artifacts except select * from backup_artifacts)
		                              union all (select * from backup_artifacts except select id, issue_key, is_primary from artifacts)) a)
		     + (select count(*) from ((select artifact_id, number from artifact_versions except select * from backup_versions)
		                              union all (select * from backup_versions except select artifact_id, number from artifact_versions)) v)
	`).Scan(&moved); err != nil {
		t.Fatalf("compare the artifacts and versions with the backup: %v", err)
	}
	if moved != 0 {
		t.Fatalf("%d artifacts or versions differ from the backup: a count writes neither", moved)
	}
	requireTaskOwed(t, database, "after the restore,", stale)
	if _, _, version := taskCount(t, database, stale); version != 1 {
		t.Fatalf("after the restore %s counts version %d, want the backup's 1", stale, version)
	}

	service, _ := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round after the restore")
	var drifted int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues i where `+TaskProgressDrift).Scan(&drifted); err != nil {
		t.Fatalf("count the drifted issues: %v", err)
	}
	if drifted != 0 {
		t.Fatalf("%d issues are drift after the restore and a boot, want none", drifted)
	}
	requireCounted(t, database, stale, 3, 3, 2)
	requireCounted(t, database, settled, 2, 3, 1)
	requireTaskOwed(t, database, "after the restore and a boot,")
}

// A publish that fails keeps the owed rows of every issue it held, at either of two points: parked
// in its publish between the owner locks and the write, and parked after its write of the counts,
// the stamps and its delete of the owed rows, before its commit. At each the idle bound ends its
// session, so it commits nothing. The rows stand while it is parked and after it failed, so no
// statement outside the publish's own deleted them, and the attempt after the second failure
// counts the issues and deletes the rows in the transaction that writes their counts.
func TestAPublishThatFailsKeepsItsOwedRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	rig := newLifetimeRig(t, database)
	beforeWrite, afterWrite := newParkOnce(t), newParkOnce(t)
	rig.test.inPublish = func(_ context.Context, pid uint32) { beforeWrite.park(pid) }
	rig.test.publishWritten = func(_ context.Context, pid uint32) { afterWrite.park(pid) }
	returned := reconcileInTheBackground(t, rig.service)
	for _, point := range []struct {
		where string
		park  *parkOnce
	}{
		{"between its owner locks and its write", beforeWrite},
		{"after its write, before its commit", afterWrite},
	} {
		pid := testwait.Receive(t, "the publish to park "+point.where, point.park.parked)
		requireTaskOwed(t, database, "while the publish is parked "+point.where+",", keys...)
		awaitSessionEnded(t, database, pid, "the idle-in-transaction bound to end the session of the publish parked "+point.where)
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		requireTaskOwed(t, database, "once the session of the publish parked "+point.where+" has ended,", keys...)
		point.park.free()
	}
	if testwait.Receive(t, "the pass to return", returned) {
		t.Fatal("the pass left drift once the parked attempts failed")
	}
	requireCounted(t, database, keys[0], 1, 2, 1)
	requireCounted(t, database, keys[1], 2, 3, 1)
	requireTaskOwed(t, database, "once the retry counted the issues,")
	rig.requireEndedInTime(t, "publishes parked past the idle bound")
}
