package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// pgErrorCode is the SQLSTATE of the PostgreSQL error err wraps, or "" where it wraps none.
func pgErrorCode(err error) string {
	var failure *pgconn.PgError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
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

// taskProgressLoop is a reconciliation loop (runTaskProgressReconciliation) a test drives: the test
// sends its wake and its tick, and reads from rests how many times it has come to rest, waiting
// for its wake or its tick with no pass under way.
type taskProgressLoop struct {
	wake   chan struct{}
	tick   chan time.Time
	rests  atomic.Int64
	cancel context.CancelFunc
	done   chan struct{}
}

// runTaskProgressLoop starts service's loop with firstRetry as its rounds' first retry wait, and
// stops it when the test ends. Its wake and its tick are unbuffered, so a send returns once the
// loop has taken it.
func runTaskProgressLoop(t *testing.T, service *Service, firstRetry time.Duration) *taskProgressLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	loop := &taskProgressLoop{wake: make(chan struct{}), tick: make(chan time.Time), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(loop.done)
		service.runTaskProgressReconciliation(ctx, loop.wake, loop.tick, taskProgressPace{
			firstRetry: firstRetry,
			resting:    func() { loop.rests.Add(1) },
		})
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	return loop
}

// awaitRests waits until the loop has come to rest n times.
func (l *taskProgressLoop) awaitRests(t *testing.T, n int64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int64, bool) {
		rests := l.rests.Load()
		return rests, rests >= n
	})
}

// send hands the loop a signal on its wake or its tick, and waits until the loop has taken it.
func (l *taskProgressLoop) send(t *testing.T, what string, signal func()) {
	t.Helper()
	taken := make(chan struct{})
	go func() {
		defer close(taken)
		signal()
	}()
	testwait.Receive(t, what, taken)
}

// wakeUp signals the loop's wake, as an event commit does.
func (l *taskProgressLoop) wakeUp(t *testing.T) {
	t.Helper()
	l.send(t, "the loop to take its wake", func() {
		select {
		case l.wake <- struct{}{}:
		case <-l.done:
		}
	})
}

// tickOnce sends the loop its maintenance tick.
func (l *taskProgressLoop) tickOnce(t *testing.T) {
	t.Helper()
	l.send(t, "the loop to take its maintenance tick", func() {
		select {
		case l.tick <- time.Now():
		case <-l.done:
		}
	})
}

// stop cancels the loop's context and waits for it to return.
func (l *taskProgressLoop) stop(t *testing.T) {
	t.Helper()
	l.cancel()
	testwait.Receive(t, "the loop to return once its context ended", l.done)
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

// A count an earlier build writes late - of the latest version, after this build had counted and
// stamped the version before it - leaves the stamp on that earlier version, so the count is
// drift although it names the latest version. The loop, at rest, counts it again at its next wake,
// as an event commit sends.
func TestTaskProgressWakeFindsALateOldCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := taskProgressService(t, database)
	loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
	loop.awaitRests(t, 1, "the loop to rest after its boot round")
	requireCounted(t, database, key, 1, 2, 1)

	// The earlier build writes version 2 with no count, and its boot pass counts it by its own
	// reading, writing no stamp.
	appendSpecVersion(t, database, key, 2, headingBox)
	storeCount(t, database, key, 2, 3, 2)
	if !taskDrift(t, database, key) {
		t.Fatal("a count of the latest version whose stamp names the version before it is not drift")
	}
	if rests := loop.rests.Load(); rests != 1 {
		t.Fatalf("the loop came to rest %d times with no wake, want once", rests)
	}
	loop.wakeUp(t)
	loop.awaitRests(t, 2, "the loop to rest after the round its wake ran")
	requireCounted(t, database, key, 1, 2, 2)
}

// A count no event announces - the boot pass of an earlier build, or the offline seed on an
// older schema, writing a count of an issue with no stamp - is found by the loop's maintenance
// tick.
func TestTaskProgressMaintenanceFindsAnEventlessOldCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counted := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := taskProgressService(t, database)
	loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
	loop.awaitRests(t, 1, "the loop to rest after its boot round")
	requireCounted(t, database, counted, 1, 2, 1)

	eventless := seedUncountedIssue(t, database, 2, headingBox)
	storeCount(t, database, eventless, 2, 3, 1)
	if !taskDrift(t, database, eventless) {
		t.Fatal("a count with no stamp is not drift")
	}
	loop.tickOnce(t)
	loop.awaitRests(t, 2, "the loop to rest after the round its tick ran")
	requireCounted(t, database, eventless, 1, 2, 1)
	requireCounted(t, database, counted, 1, 2, 1)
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

// A row another writer holds through a round's first pass - that pass's own retries included - is
// left to the round's retries after it, and the first of those after the writer lets go counts
// it. The loop then comes to rest and runs on: it returns only when its context ends, since it
// runs for the life of the service.
func TestTaskProgressLockedThroughTheBootPassIsCountedByARetry(t *testing.T) {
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
	service, logs := taskProgressService(t, database)

	loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
	waitFor(t, 20*time.Second, "the boot pass to give up on the held row", func() bool {
		return strings.Contains(logs.String(), "issue task progress reconciliation pass left drift")
	})
	requireCounted(t, database, free, 1, 2, 1)
	if _, _, version := taskCount(t, database, held); version != -1 {
		t.Fatalf("%s counted at version %d while held; want no count", held, version)
	}
	if rests := loop.rests.Load(); rests != 0 {
		t.Fatalf("the loop came to rest %d times with a held row still uncounted, want its round still retrying", rests)
	}

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	waitFor(t, 10*time.Second, "a retry to count the released row", func() bool {
		_, _, version := taskCount(t, database, held)
		return version == 1
	})
	requireCounted(t, database, held, 2, 3, 1)
	loop.awaitRests(t, 1, "the loop to rest once no drift was left")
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
	count := newParkOnce(t)
	rig.test.inCount = func(context.Context, []string) { count.park(0) }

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
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift once nothing was held")
	}

	records := rig.requireEndedInTime(t, "a parked count")
	publish := records[slices.IndexFunc(records, func(record *taskProgressTransaction) bool { return record.phase == "publish" })]
	if !slices.Equal(publish.written, []string{kept}) {
		t.Errorf("the first publish wrote %v, want %s alone: %s's version moved after the snapshot", publish.written, kept, moved)
	}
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
	if len(publishes) != 1 || publishes[0].err != nil || len(publishes[0].written) != 0 {
		t.Fatalf("the pass published %+v, want one publish that wrote nothing", publishes)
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
// lock: the wait for a round's retry, which a held issue starts - an hour here, past any bound of
// the test - and the rest between a round and the next wake or tick.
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

	retrying := runTaskProgressLoop(t, rig.service, time.Hour)
	waitFor(t, 20*time.Second, "the round's first pass to give up on the held issue", func() bool {
		return strings.Contains(rig.logs.String(), "issue task progress reconciliation pass left drift")
	})
	requireHoldsNothing("while the round waits for its retry")
	retrying.stop(t)
	requireUncounted(t, database, keys[0])
	requireCounted(t, database, keys[1], 2, 3, 1)

	held.Release()
	resting := runTaskProgressLoop(t, rig.service, time.Hour)
	resting.awaitRests(t, 1, "the loop to rest after its boot round")
	requireCounted(t, database, keys[0], 1, 2, 1)
	requireHoldsNothing("while the loop rests")
	resting.stop(t)
	rig.requireEndedInTime(t, "a cancelled retry wait and a cancelled rest")
}

// Each transaction a batch opens ends within five seconds of its start, by the worker's own begin
// and end and by pg_stat_activity, whatever holds it: no transaction waits on a lock another
// process holds longer than the lock timeout, and the statement, idle and transaction bounds end
// it on the server where the client stalls. A failed attempt writes no count and no stamp, and a
// pass after the holder lets go counts what it left.
func TestTaskProgressTransactionEndsBeforeFiveSeconds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("an issue whose owner lock another transaction holds is skipped, with no wait", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		held := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: keys[1] + "'s owner lock"}, store.IssueOwner(keys[1]))
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with an issue held")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[2], 0, 1, 1)
		requireUncounted(t, database, keys[1])
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[1], 2, 3, 1)
		rig.requireEndedInTime(t, "an owner lock held")
		rig.requireNoLockWait(t)
	})
	t.Run("the lock timeout ends the publish's wait for a table a migration holds", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		count := newParkOnce(t)
		rig.test.inCount = func(context.Context, []string) { count.park(0) }
		returned := reconcileInTheBackground(t, rig.service)
		testwait.Receive(t, "the batch to park in its count phase", count.parked)
		// Taken while the batch counts, so its snapshot has read and its publish meets the lock.
		hold := &lockstep.Hold{Name: "issue_task_progress_rules in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table issue_task_progress_rules in access exclusive mode`); err != nil {
			t.Fatalf("hold the stamps: %v", err)
		}
		count.free()
		if !testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass found no drift left, with the stamps held")
		}
		// The stamps are still held, so only the counts are read.
		for _, key := range keys {
			if done, total, version := taskCount(t, database, key); version != -1 {
				t.Fatalf("%s counted %d/%d at version %d while the stamps were held", key, done, total, version)
			}
		}
		hold.Release()
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		records := rig.requireEndedInTime(t, "the stamps held in access exclusive mode")
		requireLockTimeoutEndedThePublish(t, records)
	})
	t.Run("the lock timeout ends the publish's wait for a row held without its owner lock", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		// The first issue in key order, so every page the pass tries holds it.
		held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: keys[0] + "'s row"},
			`select 1 from issues where key = $1 for update`, keys[0])
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with a row held")
		}
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[1], 2, 3, 1)
		records := rig.requireEndedInTime(t, "a row held without its owner lock")
		requireLockTimeoutEndedThePublish(t, records)
	})
	t.Run("the idle bound ends the session of a publish parked between two statements", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		rig := newLifetimeRig(t, database)
		publish := newParkOnce(t)
		rig.test.inPublish = func(_ context.Context, pid uint32) { publish.park(pid) }
		returned := reconcileInTheBackground(t, rig.service)
		pid := testwait.Receive(t, "the publish to park between its owner locks and its write", publish.parked)
		awaitSessionEnded(t, database, pid, "the idle-in-transaction bound to end the parked publish's session")
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		publish.free()
		if testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass left drift once the parked attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[1], 2, 3, 1)
		records := rig.requireEndedInTime(t, "a publish parked past the idle bound")
		parked := requireEndedByTheServer(t, records, pid, "25P03")
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		// requireEndedByTheServer takes a failure with no SQLSTATE, as a client reads a session the
		// server closed, so the time tells the bound: the idle bound ends the session about its
		// 500 ms after the publish parks, and the transaction bound no sooner than 4 s after the
		// transaction's start (the row with no idle bound), which the five-second rule admits too.
		if lasted := sampled.ended.Sub(sampled.xactStart); lasted >= taskProgressTransactionTimeout-taskProgressIdleTimeout {
			t.Errorf("the parked publish's transaction ended %s after its start, as late as the transaction bound of %s ends one, not the idle bound of %s", lasted, taskProgressTransactionTimeout, taskProgressIdleTimeout)
		}
		t.Logf("the parked publish ended with %v, %s after its transaction's start", parked.err, sampled.ended.Sub(sampled.xactStart).Round(time.Millisecond))
	})
	t.Run("an earlier build's row lock is skipped beside an earlier build in the fleet, with no wait", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		// Registered first: its insert waits for this build's holders of the owner lock gate.
		registerEarlierBuildProcess(t, database)
		held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: keys[1] + "'s row, as the earlier build's writer holds it"},
			`select 1 from issues where key = $1 for update`, keys[1])
		rig := newLifetimeRig(t, database)
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, with a row held")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		requireCounted(t, database, keys[2], 0, 1, 1)
		requireUncounted(t, database, keys[1])
		held.Release()
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass after the release left drift")
		}
		requireCounted(t, database, keys[1], 2, 3, 1)
		rig.requireEndedInTime(t, "an earlier build's row lock beside it")
		rig.requireNoLockWait(t)
	})
	t.Run("the statement bound fails every attempt, which halves its page and writes nothing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree, noneOfOne)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.statement = time.Millisecond
		rig.test.bounds = &bounds
		// A statement the server finishes within the millisecond would pass the bound, so each
		// snapshot waits behind a lock past it: the statement bound, at 1 ms, ends the wait
		// before the lock bound's 200 ms could.
		hold := &lockstep.Hold{Name: "issue_task_progress_rules in access exclusive mode"}
		lockstep.Begin(t, database, hold)
		if _, err := hold.Tx.Exec(ctx, `lock table issue_task_progress_rules in access exclusive mode`); err != nil {
			t.Fatalf("hold the stamps: %v", err)
		}
		if !reconcilePass(t, rig.service) {
			t.Fatal("the pass found no drift left, under a statement bound of 1 ms")
		}
		hold.Release()
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		records := rig.requireEndedInTime(t, "a statement bound of 1 ms")
		var pages []int
		for _, record := range records {
			if code := pgErrorCode(record.err); code != "57014" {
				t.Errorf("the %s of page %d ended with %v (SQLSTATE %q), want the statement timeout's 57014", record.phase, record.page, record.err, code)
			}
			pages = append(pages, record.page)
		}
		if want := []int{50, 25, 12, 6, 3, 1}; !slices.Equal(pages, want) {
			t.Errorf("the attempts read pages %v, want %v: each failure halves the page, down to one issue", pages, want)
		}
		*rig.test.bounds = taskProgressLimits
		if reconcilePass(t, rig.service) {
			t.Fatal("the pass under the server's bounds left drift")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
	})
	t.Run("the transaction bound ends a publish parked past four seconds with no idle bound", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
		rig := newLifetimeRig(t, database)
		bounds := taskProgressLimits
		bounds.idle = 0
		rig.test.bounds = &bounds
		publish := newParkOnce(t)
		rig.test.inPublish = func(_ context.Context, pid uint32) { publish.park(pid) }
		returned := reconcileInTheBackground(t, rig.service)
		pid := testwait.Receive(t, "the publish to park between its owner locks and its write", publish.parked)
		parkedAt := time.Now()
		awaitSessionEnded(t, database, pid, "the transaction bound to end the parked publish's session")
		for _, key := range keys {
			requireUncounted(t, database, key)
		}
		publish.free()
		if testwait.Receive(t, "the pass to return", returned) {
			t.Fatal("the pass left drift once the parked attempt failed")
		}
		requireCounted(t, database, keys[0], 1, 2, 1)
		records := rig.requireEndedInTime(t, "a publish parked past the transaction bound")
		parked := requireEndedByTheServer(t, records, pid, "25P04")
		sampled := rig.sampledOf(pid)
		if sampled == nil {
			t.Fatalf("pg_stat_activity never showed the parked publish's backend %d", pid)
		}
		// With no idle bound, nothing ends the session before the transaction bound does.
		if lasted := sampled.ended.Sub(sampled.xactStart); lasted < taskProgressTransactionTimeout-100*time.Millisecond {
			t.Errorf("the parked publish's transaction ended %s after its start, before the transaction bound of %s", lasted, taskProgressTransactionTimeout)
		}
		rig.facts.record(t, "the publish parked %s, and ended with %v", time.Since(parkedAt).Round(time.Millisecond), parked.err)
	})
}

// requireNoLockWait fails if any transaction of the worker's that the sampler saw waited for a
// lock; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) requireNoLockWait(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, transaction := range r.sampled {
		for wait := range transaction.waits {
			if strings.HasPrefix(wait, "Lock/") {
				t.Errorf("the worker's backend %d waited for a lock (%s) in its transaction of %s", transaction.pid, wait, transaction.xactStart)
			}
		}
	}
}

// requireLockTimeoutEndedThePublish fails unless the first publish of records ended with the lock
// timeout's SQLSTATE: the 200 ms lock bound, not a later one, ended its wait.
func requireLockTimeoutEndedThePublish(t *testing.T, records []*taskProgressTransaction) {
	t.Helper()
	for _, record := range records {
		if record.phase != "publish" {
			continue
		}
		if code := pgErrorCode(record.err); code != "55P03" {
			t.Errorf("the first publish ended with %v (SQLSTATE %q), want the lock timeout's 55P03", record.err, code)
		}
		return
	}
	t.Error("the pass ran no publish")
}

// requireEndedByTheServer answers the publish of backend pid among records, and fails unless it
// ended with an error, which wraps want where it wraps the server's own error.
func requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, pid uint32, want string) *taskProgressTransaction {
	t.Helper()
	index := slices.IndexFunc(records, func(record *taskProgressTransaction) bool {
		return record.phase == "publish" && record.pid == pid
	})
	if index < 0 {
		t.Fatalf("the worker recorded no publish on backend %d", pid)
	}
	parked := records[index]
	if parked.err == nil || parked.written != nil {
		t.Fatalf("the parked publish ended with %v and wrote %v, want a failure that wrote nothing", parked.err, parked.written)
	}
	if code := pgErrorCode(parked.err); code != "" && code != want {
		t.Errorf("the parked publish ended with %v (SQLSTATE %q), want %s", parked.err, code, want)
	}
	return parked
}

// awaitSessionEnded waits until backend pid is gone from pg_stat_activity: the server ended its
// session.
func awaitSessionEnded(t *testing.T, database *store.Store, pid uint32, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var sessions int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&sessions); err != nil {
			t.Fatalf("read whether backend %d is there: %v", pid, err)
		}
		return sessions, sessions == 0
	})
}

// The large-version row: a full batch of issues whose specs are each at the 1-MiB document cap.
// Every transaction the pass opens ends within five seconds - the snapshot reading the batch's
// specs among them, whose page the statement bound halves where one statement cannot read them
// all within it - and every count and stamp converges.
func TestTaskProgressLargeVersionsUseBoundedTransactions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := make([]string, taskProgressBatch)
	for index := range keys {
		keys[index] = seedUncountedIssue(t, database, index+1, largeSpec(uint64(index), pmdoc.MaxDocumentBytes-1024))
	}
	rig := newLifetimeRig(t, database)
	if reconcilePass(t, rig.service) {
		t.Fatal("the pass left drift with nothing held")
	}
	for _, key := range keys {
		requireCounted(t, database, key, 2, 3, 1)
	}
	records := rig.requireEndedInTime(t, fmt.Sprintf("%d specs of %d bytes", len(keys), pmdoc.MaxDocumentBytes-1024))
	for _, record := range records {
		t.Logf("%s of %d issues: %s, %v", record.phase, record.page, record.ended.Sub(record.began).Round(time.Millisecond), record.err)
	}
}

// largeSpec is a spec of about size bytes: three task items, two of them checked, then a fenced
// block of pseudorandom punctuation. The task reader reads the block as code, so the count phase
// parses it quickly, and the text search parser reads it as blanks, so the triggers that index a
// version write no lexeme of it, while pglz still keeps most of its bytes: the snapshot reads
// about size bytes of each such spec.
func largeSpec(seed uint64, size int) string {
	r := rand.New(rand.NewPCG(seed, 3300))
	const marks = "!$()*,;[]^{|}"
	var b strings.Builder
	b.Grow(size)
	b.WriteString("- [x] first\n- [ ] second\n- [x] third\n\n```text\n")
	for b.Len() < size-128 {
		for range 80 {
			b.WriteByte(marks[r.IntN(len(marks))])
		}
		b.WriteByte('\n')
	}
	b.WriteString("```\n")
	return b.String()
}

// workerApplication names every connection of a lifetime row's worker (newLifetimeRig), so the
// sampler and the row's reads of pg_stat_activity and pg_locks tell its backends from the test's.
const workerApplication = "task progress worker"

// taskTransactionBound is the bound every transaction of the reconciliation keeps: five seconds
// from its start to its end.
const taskTransactionBound = 5 * time.Second

// postgresFacts is the server a lifetime row ran on: its version, and the fsync and
// synchronous_commit it ran with, which the row records with its result.
type postgresFacts struct {
	version, fsync, synchronousCommit string
}

// requirePostgres18 reads the server's facts and fails a row run on a server whose major version
// is not 18: production runs PostgreSQL 18.7, and the bounds use transaction_timeout, which no
// major before 17 has.
func requirePostgres18(t *testing.T, database *store.Store) postgresFacts {
	t.Helper()
	var number int
	var facts postgresFacts
	if err := database.Pool.QueryRow(context.Background(), `
		select current_setting('server_version_num')::int, current_setting('server_version'),
		       current_setting('fsync'), current_setting('synchronous_commit')
	`).Scan(&number, &facts.version, &facts.fsync, &facts.synchronousCommit); err != nil {
		t.Fatalf("read the server's version and settings: %v", err)
	}
	if number/10000 != 18 {
		t.Fatalf("the server is PostgreSQL %s (server_version_num %d), want major 18, the major production runs", facts.version, number)
	}
	return facts
}

// record logs what a lifetime row read, with the server's facts beside it.
func (f postgresFacts) record(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("PostgreSQL %s, fsync %s, synchronous_commit %s: "+format,
		append([]any{f.version, f.fsync, f.synchronousCommit}, args...)...)
}

// lifetimeRig is a lifetime row's worker: a document service on a second pool of the row's
// database, each connection of which names itself workerApplication, whose batches the row drives
// through test (taskProgressTest), every transaction of which it watches by the worker's own
// records and by a sampler of pg_stat_activity.
type lifetimeRig struct {
	facts   postgresFacts
	service *Service
	test    *taskProgressTest
	logs    *storetest.LockedLog

	mu      sync.Mutex
	records []*taskProgressTransaction
	sampled []*workerTransaction
	stop    func() []*workerTransaction
}

// newLifetimeRig requires PostgreSQL 18 of database (requirePostgres18) and builds the row's worker.
// A row sets the rest of test - its bounds and its parks - before it starts a pass.
func newLifetimeRig(t *testing.T, database *store.Store) *lifetimeRig {
	t.Helper()
	rig := &lifetimeRig{facts: requirePostgres18(t, database)}
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = workerApplication
	})
	logs, logger := testLogger(slog.LevelInfo)
	rig.logs = logs
	rig.service = New(Deps{Store: worker, Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = rig.service.Shutdown(context.Background()) })
	rig.test = &taskProgressTest{afterTransaction: func(record taskProgressTransaction) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.records = append(rig.records, &record)
	}}
	rig.service.taskProgressTest = rig.test
	rig.stop = sampleWorkerTransactions(t, database)
	return rig
}

// requireEndedInTime stops the sampler and fails unless every transaction the worker's batches
// opened ended within taskTransactionBound of its start: by the worker's own records, from just
// before its begin to just after its end, and by pg_stat_activity, from its xact_start to the
// first sample that no longer found it, on the database's clock. It records the server's facts
// with what it read, and answers the worker's records; the sampled transactions stay for the row
// to read (sampledOf, the lock waits).
func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	r.mu.Lock()
	records := slices.Clone(r.records)
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	for _, record := range records {
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
		if transaction.ended.IsZero() {
			t.Errorf("%s: the worker's transaction on backend %d from %s was still open when the sampler stopped", what, transaction.pid, transaction.xactStart)
			continue
		}
		lasted := transaction.ended.Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: pg_stat_activity showed the worker's transaction on backend %d from %s for %s, want under %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound)
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s",
		what, len(records), ownLongest.Round(time.Millisecond), len(sampled), sampledLongest.Round(time.Millisecond))
	return records
}

// sampledOf is the sampled transaction of backend pid that lasted longest, nil where the sampler
// saw none; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) sampledOf(pid uint32) *workerTransaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	var longest *workerTransaction
	for _, transaction := range r.sampled {
		if transaction.pid == int64(pid) && (longest == nil || transaction.ended.Sub(transaction.xactStart) > longest.ended.Sub(longest.xactStart)) {
			longest = transaction
		}
	}
	return longest
}

// workerTransaction is one transaction of the worker's as the sampler saw it: its backend, its
// xact_start, the database's clock at the first sample that no longer found it open (zero while
// none has), and each wait event a sample found its backend in, as type/event.
type workerTransaction struct {
	pid       int64
	xactStart time.Time
	ended     time.Time
	waits     map[string]bool
}

// sampleWorkerTransactions starts reading, every millisecond on a connection of its own, the
// transactions of database's backends named workerApplication, and answers stop, which takes one
// more whole sample, ends the reading and answers each transaction seen, in the order first seen.
// Each read is a statement of its own, so each reads pg_stat_activity afresh.
func sampleWorkerTransactions(t *testing.T, database *store.Store) (stop func() []*workerTransaction) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatalf("connect the worker's sampler: %v", err)
	}
	// The left join answers the clock when no backend of the worker is in a transaction.
	const query = `
		select clock_timestamp(), a.pid, a.xact_start, coalesce(a.wait_event_type, ''), coalesce(a.wait_event, '')
		from (select 1) as one
		left join pg_stat_activity a
		  on a.datname = current_database() and a.application_name = $1 and a.xact_start is not null`
	type key struct {
		pid   int64
		start time.Time
	}
	var (
		seen    []*workerTransaction
		failure error
		samples atomic.Int64
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		open := map[key]*workerTransaction{}
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := conn.Query(ctx, query, workerApplication)
			if err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			var at time.Time
			now := map[key]bool{}
			for rows.Next() {
				var pid *int64
				var start *time.Time
				var waitType, waitEvent string
				if err := rows.Scan(&at, &pid, &start, &waitType, &waitEvent); err != nil {
					rows.Close()
					if ctx.Err() == nil {
						failure = err
					}
					return
				}
				if pid == nil || start == nil {
					continue
				}
				k := key{pid: *pid, start: *start}
				now[k] = true
				transaction := open[k]
				if transaction == nil {
					transaction = &workerTransaction{pid: *pid, xactStart: *start, waits: map[string]bool{}}
					open[k] = transaction
					seen = append(seen, transaction)
				}
				if waitType != "" {
					transaction.waits[waitType+"/"+waitEvent] = true
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			for k, transaction := range open {
				if !now[k] {
					transaction.ended = at
					delete(open, k)
				}
			}
			samples.Add(1)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	end := func() {
		cancel()
		<-done
		_ = conn.Close(context.Background())
	}
	testcleanup.Add(t, func() { once.Do(end) })
	return func() []*workerTransaction {
		t.Helper()
		// Two more samples, so one began after this call: a transaction that ended before it is
		// found ended.
		from := samples.Load()
		select {
		case <-done:
		default:
			testwait.Until(t, "the worker's sampler to take one more whole sample", func() (int64, bool) {
				select {
				case <-done:
					return 0, true
				default:
				}
				taken := samples.Load()
				return taken, taken >= from+2
			})
		}
		once.Do(end)
		if failure != nil {
			t.Fatalf("sample the worker's transactions: %v", failure)
		}
		return seen
	}
}

// parkOnce parks the first call of a batch's hook until the test frees it: it sends the backend
// it was given (0 for the count phase) on parked, and waits. A later call passes. The test's
// cleanup frees it, so a row that fails leaves no batch parked.
type parkOnce struct {
	parked chan uint32
	freed  chan struct{}
	taken  atomic.Bool
	free   func()
}

func newParkOnce(t *testing.T) *parkOnce {
	t.Helper()
	p := &parkOnce{parked: make(chan uint32, 1), freed: make(chan struct{})}
	var freeOnce sync.Once
	p.free = func() { freeOnce.Do(func() { close(p.freed) }) }
	testcleanup.Add(t, p.free)
	return p
}

func (p *parkOnce) park(pid uint32) {
	if !p.taken.CompareAndSwap(false, true) {
		return
	}
	p.parked <- pid
	<-p.freed
}
