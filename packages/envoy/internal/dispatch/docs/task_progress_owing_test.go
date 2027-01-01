//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A version an older build writes with no count - by SQL here, as a build that records none writes
// it - owes its issue at the version's commit: the row is in task_progress_owed once the insert
// commits, while the worker is held at rest. Once resumed, the loop, woken by the trigger's
// notification on TaskProgressOwedChannel, counts and stamps the version and deletes the row in the
// transaction that writes the count. The loop runs as the server runs it
// (RunTaskProgressReconciliation), on the wakes of a listener hub of the test's own.
func TestAVersionAnOlderBuildWritesUncountedIsCountedOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	hub := hubtest.New(t, database)
	owed, membership := taskProgressWakes(hub)
	hub.Start()
	runServedTaskProgress(t, service, owed, membership)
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
			if err := RecordTaskProgress(ctx, tx, spec, taskTreeOf(t, oneOfTwo)); err != nil {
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

// A count a stamp of another rule vouches for is owed at the loop's boot: no trigger follows a
// stamp, so nothing owes it before, and the first round that leaves no drift has counted it again
// by this build's rule. That is the boot round unless a limit ended its owe step on a slow machine.
// The control, an issue counted and stamped by this build, is not written.
func TestAStampOfAnotherRuleIsOwedAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, headingBox, oneOfTwo)
	stale, control := keys[0], keys[1]
	counter, _ := taskProgressService(t, database)
	if reconcilePass(t, counter) {
		t.Fatal("the pass left drift with nothing held")
	}
	storeCount(t, database, stale, 2, 3, 1)
	stampCount(t, database, stale, 1, "old-rule")
	requireTaskOwed(t, database, "after a stamp of another rule,")
	controlStamp := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control)

	service, _ := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service)
	loop.awaitNoDriftLeft(t, "the loop to end a round with no drift left")
	requireCounted(t, database, stale, 1, 2, 1)
	requireCounted(t, database, control, 1, 2, 1)
	if after := rowXmin(t, database, "issue_task_progress_rules", "issue_key", control); after != controlStamp {
		t.Errorf("the control's stamp was written again (xmin %s, was %s)", after, controlStamp)
	}
	requireTaskOwed(t, database, "after the round with no drift left,")
}

// A count a stamp of another rule vouches for, written after the loop's boot, is owed once a
// process leaves the registry, as a process of another build, which stamps by its own rule, leaves
// it at the end of a roll, and not before. The loop runs as the server runs it
// (RunTaskProgressReconciliation), on a fake clock (Deps.Clock). The test holds the listener hub's
// first dial until the boot round has ended, so the signal the membership wake takes after the
// hub's LISTEN comes after the boot and owes the stamps once more; once the loop has owed them
// twice and come to rest, the test writes the stamp. With no change of membership the stamp stays
// unowed: the loop rests with no timer armed for a later moment, and over an hour of its clock it
// owes nothing. Only the deregistration then owes it. The delete of a registry row notifies
// processes.MembershipChannel at its commit (migration 20261222175300).
//
// Control: owing the other rules' stamps at the boot alone fails at the deregistration; owing them
// on a timer arms a wait for a later moment, and the test fails at the rest.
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
	service, fake := newTaskProgressServiceOn(t, database)
	var owed atomic.Int64
	waits := make(chan loopWait, 1024)
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{rulesOwed: func() { owed.Add(1) }, waiting: recordWaits(service, waits)}}
	hub := hubtest.New(t, database)
	listen := hub.HoldDial()
	owedWake, membershipWake := taskProgressWakes(hub)
	hub.Start()
	runServedTaskProgress(t, service, owedWake, membershipWake)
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
	for {
		wait := testwait.Receive(t, "the loop to rest after the round its membership wake's signal ran", waits)
		if wait.ok && wait.at.After(fake.Now()) {
			t.Fatalf("the loop armed a wait for %s, later than its clock's %s, with nothing owed and nothing to retry: a timer would run a pass no change asked for", wait.at, fake.Now())
		}
		if !wait.ok && wait.rounds >= 2 {
			break
		}
	}

	storeCount(t, database, key, 2, 3, 1)
	stampCount(t, database, key, 1, "old-rule")
	requireTaskOwed(t, database, "after a stamp of another rule,")
	fake.Advance(time.Hour)
	requireTaskOwed(t, database, "an hour of the loop's clock after a stamp of another rule, with no change of membership,")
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
	service.taskProgressTest = &taskProgressTest{oweBatch: batch, taskProgressSeams: taskProgressSeams{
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
	}}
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

// A notification sent while the listener hub has no connection reaches no one, and the hub's
// signal of every wake after its next LISTEN runs the loop. The test takes both wakes' signals of
// the hub's first LISTEN, then ends the hub's connection and holds its redial (Drop) before the
// loop starts, so the signal after the redial's LISTEN is the first the loop can take. The loop runs
// as the server runs it (RunTaskProgressReconciliation), on a clock the test never moves, so no
// timer of its can run a round: it rests after its boot round; a version with no count, committed
// then by SQL as a build that records none writes it, is owed and stays uncounted while the redial
// is held; and once the hub redials, the loop counts it.
func TestAMissedNotifyIsCaughtByTheHubsReconnectWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	hub := hubtest.New(t, database)
	owed, membership := taskProgressWakes(hub)
	hub.Start()
	testwait.Receive(t, "the owed wake's signal of the hub's first LISTEN", owed)
	testwait.Receive(t, "the membership wake's signal of the hub's first LISTEN", membership)
	release := hub.Drop()
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true,
		Clock: clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)), NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{waiting: recordWaits(service, waits)}}
	runServedTaskProgress(t, service, owed, membership)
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
	parkBefore, parkAfter := rig.parkUntilIdleEnds(t, beforeWrite), rig.parkUntilIdleEnds(t, afterWrite)
	var publishing *pgconn.PgConn
	rig.test.inPublish = func(_ context.Context, tx pgx.Tx) {
		publishing = store.ConnForTest(tx).PgConn()
		parkBefore(publishing)
	}
	rig.test.publishWritten = func(context.Context, uint32) { parkAfter(publishing) }
	returned := reconcileInTheBackground(t, rig.service)
	points := []struct {
		where string
		park  *parkOnce
	}{
		{"between its owner locks and its write", beforeWrite},
		{"after its write, before its commit", afterWrite},
	}
	for _, point := range points {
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
	records := rig.requireEndedInTime(t, "publishes parked past the idle bound")
	rig.requireEndedByTheIdleBound(t, records, len(points))
}
