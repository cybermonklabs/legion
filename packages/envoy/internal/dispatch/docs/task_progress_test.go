package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service, logs
}

func newTaskProgressServiceOn(t *testing.T, database *store.Store) (*Service, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service, fake
}

// taskProgressLoop is a reconciliation loop (RunTaskProgressReconciliation) whose wakes are the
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
		service.RunTaskProgressReconciliation(ctx, loop.owed, loop.membership)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	return loop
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

// awaitRounds waits until the worker has ended n rounds.
func (l *taskProgressLoop) awaitRounds(t *testing.T, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (readOrError[int], bool) {
		state, err := l.service.ReadTaskProgressWorker()
		return readOrError[int]{Read: state.Rounds, Err: err}, err == nil && state.Rounds >= n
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

// The reconciliation counts on boot. Drift written after that must survive both a ten-minute
// jump on the injected clock and the first minute of Go time: the old worker used a real
// time.NewTicker and would recount both issues. Run the worker inside synctest so that ticker
// would still fire, without waiting a minute on the wall clock.
func TestTaskProgressRunsNoRoundAfterItsBootRound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	late := seedUncountedIssue(t, database, 1, oneOfTwo)
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}

	// Open the first traced connection outside the bubble. The pool lazily initializes its
	// cancellation channel on the first connection, and its cleanup closes it outside.
	if conn, err := traced.Pool.Acquire(context.Background()); err != nil {
		t.Fatalf("open the traced connection: %v", err)
	} else {
		conn.Release()
	}

	synctest.Test(t, func(t *testing.T) {
		service, fake := newTaskProgressServiceOn(t, traced)
		var waited, armed bool
		// A boot batch a bound ended would wait out its retry on the fake clock, which the row moves
		// only once the boot round has ended (publishBoundsOff).
		service.taskProgressTest = &taskProgressTest{bounds: publishBoundsOff(), waiting: func(_ time.Time, ok bool) {
			// RunWoken arms an immediate timer to start the boot pass. Observe only later waits.
			if state, _ := service.ReadTaskProgressWorker(); state.Rounds == 0 {
				return
			}
			waited = true
			armed = armed || ok
		}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go service.RunTaskProgressReconciliation(ctx, nil, nil)
		synctest.Wait()
		requireCounted(t, database, late, 1, 2, 1)

		appendSpecVersion(t, database, late, 2, headingBox)
		storeCount(t, database, late, 2, 3, 2)
		unstamped := seedUncountedIssue(t, database, 2, headingBox)
		storeCount(t, database, unstamped, 2, 3, 1)
		for _, key := range []string{late, unstamped} {
			if !taskDrift(t, database, key) {
				t.Fatalf("%s's count, which no stamp of this rule vouches for, is not drift", key)
			}
		}

		before := counter.Count()
		fake.Advance(10 * time.Minute)
		// This sleep advances only synctest's clock. Wait again so a round woken by
		// a stray ticker has finished its writes before we check the stored counts.
		time.Sleep(time.Minute + 5*time.Second)
		synctest.Wait()
		if made := counter.Count() - before; made != 0 {
			t.Errorf("the reconciliation made %d statements after its boot round, want none", made)
		}
		if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
			t.Errorf("after the span the worker reads %s, want %s: a round ran after the boot round", got, want)
		}
		if !waited || armed {
			t.Errorf("after the boot round the worker waited=%t, armed a timer=%t; want a wait with no timer", waited, armed)
		}
		for _, count := range []struct {
			key                  string
			done, total, version int
		}{{late, 2, 3, 2}, {unstamped, 2, 3, 1}} {
			if done, total, version := taskCount(t, database, count.key); [3]int{done, total, version} != [3]int{count.done, count.total, count.version} {
				t.Errorf("%s counted %d/%d at version %d after the span, want the drift as written, %d/%d at version %d",
					count.key, done, total, version, count.done, count.total, count.version)
			}
			if !taskDrift(t, database, count.key) {
				t.Errorf("%s is no longer drift after the span: a round counted it again", count.key)
			}
		}
	})
}

// Every production writer of a count writes its stamp in the same statement, so the version, the
// count and the stamp commit together, and a transaction that rolls back commits none of them: an
// upload's or a create's write of a document's text, queued after its version (WriteDocumentText,
// RecordTaskProgress of the tree it stored); a settlement's version (writeVersionTx,
// RecordTaskProgress); and the count a caller records in a transaction of its own after inserting
// the version row itself (RecordTaskProgress of that version's tree, as the seed hook records it).
// A document that is no issue's primary records nothing.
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

	// A caller that inserts the version row itself and records the count of its tree, in one
	// transaction under the issue's owner lock: rolled back, then committed.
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
		if err := RecordTaskProgress(ctx, tx, spec, taskTreeOf(t, threeOfAll)); err != nil {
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
	if err := RecordTaskProgress(ctx, tx, other, taskTreeOf(t, threeOfAll)); err != nil {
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
	rig.test.bounds = publishBoundsOff()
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
	rig.requireFirstPublishCommitted(t)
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

// publishBoundsOff is taskProgressLimits with the idle bound off and the statement bound at the
// transaction bound, as in the bounds' own rows (task_progress_bounds_test.go), for a row that
// needs a publish to commit and tests neither bound: at 500 ms and 1 s, a runner that stalls the
// worker between a publish's statements, or stretches one, ends that publish, and its batch is
// counted again before any publish has written. The transaction and lock bounds stay the
// product's.
func publishBoundsOff() *taskProgressBounds {
	bounds := taskProgressLimits
	bounds.idle = 0
	bounds.statement = bounds.transaction
	return &bounds
}

// requireFirstPublishCommitted fails, naming what ended it, unless the first publish the rig
// recorded committed: where a bound ended it, the batch that runs next is the same batch, counted
// again from its start, and the row would judge the issues of a publish that never wrote.
func (r *lifetimeRig) requireFirstPublishCommitted(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range r.records {
		if record.phase == "publish" {
			if record.err != nil {
				t.Fatalf("the first publish ended with %v, want it committed", record.err)
			}
			return
		}
	}
	t.Fatal("the worker recorded no publish before its next batch")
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
		// The row wants exactly one publish, which must commit (publishBoundsOff).
		bounds:  publishBoundsOff(),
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
